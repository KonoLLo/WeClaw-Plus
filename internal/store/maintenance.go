package store

import (
	"context"
	"fmt"
	"log"
	"time"
)

type MaintenanceResult struct {
	CheckpointBusy bool
	Fragmented     bool
	Vacuumed       bool
}

func (d *DB) Maintain() (MaintenanceResult, error) {
	var result MaintenanceResult
	var busy, logFrames, checkpointed int
	if err := d.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return result, fmt.Errorf("SQLite checkpoint 失败：%w", err)
	}
	result.CheckpointBusy = busy != 0
	var pages, freePages int64
	if err := d.db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		return result, fmt.Errorf("读取 SQLite 页数失败：%w", err)
	}
	if err := d.db.QueryRow(`PRAGMA freelist_count`).Scan(&freePages); err != nil {
		return result, fmt.Errorf("读取 SQLite 空闲页失败：%w", err)
	}
	if pages <= 0 || freePages*100 <= pages*20 {
		return result, nil
	}
	result.Fragmented = true
	if _, err := d.db.Exec(`VACUUM`); err != nil {
		return result, fmt.Errorf("SQLite VACUUM 失败：%w", err)
	}
	result.Vacuumed = true
	return result, nil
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
