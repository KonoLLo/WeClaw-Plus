package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"
)

type MaintenanceResult struct {
	CheckpointBusy bool
	Fragmented     bool
	Vacuumed       bool
}

const (
	maintenancePoolSize = 4
	vacuumTimeout       = 30 * time.Second
)

// Maintain checkpoints the WAL and, when fragmentation is high, reclaims space
// on an exclusive connection. VACUUM needs the write lock; with a pool it can
// starve behind ordinary traffic, so the pool is temporarily shrunk to one
// connection before vacuuming and restored afterwards.
func (d *DB) Maintain() (MaintenanceResult, error) {
	result, err := d.maintainHandle(d.db)
	if err != nil {
		return result, err
	}
	for _, extra := range d.extraHandles() {
		if _, err := d.maintainHandle(extra); err != nil {
			log.Printf("[store] secondary database maintenance failed: %v", err)
		}
	}
	return result, nil
}

// extraHandles returns the split-mode memory/logs pools (nil in single-file mode).
func (d *DB) extraHandles() []*sql.DB {
	handles := make([]*sql.DB, 0, 2)
	if d.mem != nil && d.mem != d.db {
		handles = append(handles, d.mem)
	}
	if d.logs != nil && d.logs != d.db && d.logs != d.mem {
		handles = append(handles, d.logs)
	}
	return handles
}

func (d *DB) maintainHandle(conn *sql.DB) (MaintenanceResult, error) {
	var result MaintenanceResult
	var busy, logFrames, checkpointed int
	if err := conn.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return result, fmt.Errorf("SQLite checkpoint 失败：%w", err)
	}
	result.CheckpointBusy = busy != 0
	var pages, freePages int64
	if err := conn.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		return result, fmt.Errorf("读取 SQLite 页数失败：%w", err)
	}
	if err := conn.QueryRow(`PRAGMA freelist_count`).Scan(&freePages); err != nil {
		return result, fmt.Errorf("读取 SQLite 空闲页失败：%w", err)
	}
	if pages <= 0 || freePages*100 <= pages*20 {
		return result, nil
	}
	result.Fragmented = true

	ctx, cancel := context.WithTimeout(context.Background(), vacuumTimeout)
	defer cancel()
	err := withExclusiveConn(ctx, conn, func(conn *sql.Conn) error {
		var autoVacuum int
		if err := conn.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&autoVacuum); err != nil {
			return fmt.Errorf("读取 SQLite auto_vacuum 失败：%w", err)
		}
		if autoVacuum != 2 {
			// One-time switch to incremental mode. The initial VACUUM is unavoidable
			// but happens once; afterwards the hourly job only truncates a bounded
			// number of pages instead of holding the only connection for a full rebuild.
			if _, err := conn.ExecContext(ctx, `PRAGMA auto_vacuum=INCREMENTAL`); err != nil {
				return fmt.Errorf("启用增量回收失败：%w", err)
			}
			if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
				return fmt.Errorf("SQLite VACUUM 失败：%w", err)
			}
			return nil
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA incremental_vacuum(2000)`); err != nil {
			return fmt.Errorf("SQLite 增量回收失败：%w", err)
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	result.Vacuumed = true
	return result, nil
}

// withExclusiveConn shrinks the pool to one connection, waits for it (retrying
// so the caller's context bounds the wait), runs fn, then restores the pool.
func withExclusiveConn(ctx context.Context, conn *sql.DB, fn func(*sql.Conn) error) error {
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)
	defer func() {
		conn.SetMaxOpenConns(maintenancePoolSize)
		conn.SetMaxIdleConns(maintenancePoolSize)
	}()
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := conn.Conn(attemptCtx)
		cancel()
		if err == nil {
			defer c.Close()
			return fn(c)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("获取独占连接超时：%w", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func StartMaintenance(ctx context.Context, db *DB) {
	if db == nil {
		return
	}
	run := func() {
		result, err := db.Maintain()
		if err != nil {
			log.Printf("[store] database maintenance failed: %v", err)
			return
		}
		if result.Vacuumed {
			log.Printf("[store] database vacuumed after fragmentation exceeded 20%%")
		}
	}
	run()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
