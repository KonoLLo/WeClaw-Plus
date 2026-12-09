package store

import (
	"database/sql"
	"fmt"
)

func tableExistsTx(tx *sql.Tx, table string) bool {
	var name string
	err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name=?`, table).Scan(&name)
	return err == nil
}

// ensureSchemaColumns 只做纯结构补齐（幂等 ADD COLUMN），不含数据回填或表重建。
// 这些列可能晚于 schema_version=9 引入；migrateAccountRegistry 只在非 current 路径跑，
// 所以"已升到 9 的老库"必须靠这里补列（P2-8）。
// 调用顺序：本函数必须排在 migrateCapabilityOverrides 之前——回填 CASE 依赖旧三列存在。
// R3 索引表重建／R4 数据回填／R7 密钥表重命名／R8 默认值仍留在 migrateAccountRegistry。
func ensureSchemaColumns(conn *sql.DB) error {
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("补齐数据库结构失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)

	for _, table := range []string{"memory_entries", "kb_documents", "tasks", "checkpoints", "artifacts", "usage_events"} {
		if !tableExistsTx(tx, table) || hasColumn(tx, table, "account_id") {
			continue
		}
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN account_id INTEGER NOT NULL DEFAULT 1`, table)); err != nil {
			return fmt.Errorf("为 %s 添加账号字段失败：%w", table, err)
		}
	}
	if !tableExistsTx(tx, "account_settings") {
		return tx.Commit()
	}
	for _, column := range []string{"image_enabled", "video_enabled", "vibe_enabled"} {
		if hasColumn(tx, "account_settings", column) {
			continue
		}
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE account_settings ADD COLUMN %s INTEGER NOT NULL DEFAULT 0`, column)); err != nil {
			return fmt.Errorf("为账号设置添加 %s 失败：%w", column, err)
		}
	}
	if !hasColumn(tx, "account_settings", "persona") {
		if _, err := tx.Exec(`ALTER TABLE account_settings ADD COLUMN persona TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("为账号设置添加性格失败：%w", err)
		}
	}
	if !hasColumn(tx, "account_settings", "persona_set") {
		if _, err := tx.Exec(`ALTER TABLE account_settings ADD COLUMN persona_set INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("为账号设置添加性格标记失败：%w", err)
		}
	}
	for _, column := range []string{"delivery_status", "delivery_error", "result"} {
		if !tableExistsTx(tx, "tasks") || hasColumn(tx, "tasks", column) {
			continue
		}
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE tasks ADD COLUMN %s TEXT NOT NULL DEFAULT ''`, column)); err != nil {
			return fmt.Errorf("为任务添加 %s 失败：%w", column, err)
		}
	}
	return tx.Commit()
}
