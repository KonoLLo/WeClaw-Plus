package store

import (
	"fmt"
	"time"
)

// MigrateAutoSearchDefaultOff applies the new opt-in default once. The marker
// keeps a later /search on choice from being overwritten on every restart.
func (d *DB) MigrateAutoSearchDefaultOff() error {
	var done string
	if err := d.db.QueryRow(`SELECT value FROM schema_meta WHERE key='auto_search_default_off'`).Scan(&done); err == nil && done == "1" {
		return nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("关闭旧账号自动联网失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	if _, err := tx.Exec(`UPDATE account_settings SET auto_search=0, updated_at=? WHERE auto_search<>0`, unixTime(time.Now().UTC())); err != nil {
		return fmt.Errorf("关闭旧账号自动联网失败：%w", err)
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_meta(key,value) VALUES('auto_search_default_off','1')`); err != nil {
		return fmt.Errorf("记录自动联网默认关闭失败：%w", err)
	}
	return tx.Commit()
}
