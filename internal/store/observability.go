package store

import (
	"database/sql"
	"fmt"
	"time"
)

// ensureObservabilitySchema 建运行期计数表（0 行也要能答"今天吞了几条"）。
// 不 bump schema_version：与 P0-10/P2-8 同族，早退分支也必须补建，
// 否则升级到 9 的老库永远没有这张表。
func ensureObservabilitySchema(conn *sql.DB) error {
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS account_counters (
		day TEXT NOT NULL,
		account_id INTEGER NOT NULL DEFAULT 0,
		kind TEXT NOT NULL,
		count INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (day, account_id, kind)
	)`)
	if err != nil {
		return fmt.Errorf("初始化计数表失败：%w", err)
	}
	return nil
}

// IncrAccountCounter 累加一条按 (day, account_id, kind) 分桶的计数。
// account_id=0 表示整轮/全局事件，不得归到任何账号。
func (d *DB) IncrAccountCounter(day string, accountID int64, kind string, delta int) error {
	if delta == 0 {
		return nil
	}
	_, err := d.db.Exec(`INSERT INTO account_counters(day, account_id, kind, count, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(day, account_id, kind) DO UPDATE SET count=count+excluded.count, updated_at=excluded.updated_at`,
		day, accountID, kind, delta, unixTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("写入计数失败：%w", err)
	}
	return nil
}

// AccountCounter 读单个桶；不存在返回 0。
func (d *DB) AccountCounter(day string, accountID int64, kind string) (int64, error) {
	var n int64
	err := d.db.QueryRow(`SELECT count FROM account_counters WHERE day=? AND account_id=? AND kind=?`,
		day, accountID, kind).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return n, nil
}

// DisabledAccountIDs 返回 status='disabled' 的账号集合。
// 后台任务（夜间/反思）据此跳过停用账号，并把跳过条数记进计数表。
func (d *DB) DisabledAccountIDs() (map[int64]bool, error) {
	rows, err := d.db.Query(`SELECT id FROM accounts WHERE status='disabled'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
