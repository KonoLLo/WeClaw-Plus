package store

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

// MigrateCapabilityOverrides 把"显式值"搬进三态列一次（P2-1）。
// 旧列是 NOT NULL，无法区分"用户设成默认值"与"从没设过"；迁移规则：
// 旧值 == 身份默认 ⇒ 三态列留 NULL（未设置），否则保留旧值。
// ⇒ 生效值逐项不变（迁移不变式的构造性保证），同时把 NULL 语义还给资料行。
func (d *DB) MigrateCapabilityOverrides() error {
	return migrateCapabilityOverrides(d.db)
}

// migrateCapabilityOverrides 是"补四列 + 三态回填"的唯一实现。
// 补列必须在版本早退之前跑：升到 currentSchemaVersion 的老库不会再进
// migrateAccountRegistry，历史 bug 就是四列 ALTER 写在早退之后（P0-10）。
// 补列幂等；回填仍靠 capability_overrides_v1 marker 只做一次，
// 但若这次真的新补了列（added），即使 marker 已在也强制回填一遍。
func migrateCapabilityOverrides(conn *sql.DB) error {
	if !tableExists(conn, "account_settings") {
		return nil
	}
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("迁移能力开关三态失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)

	added := false
	for _, column := range []string{"image_override", "video_override", "vibe_override", "shell_override"} {
		if hasColumn(tx, "account_settings", column) {
			continue
		}
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE account_settings ADD COLUMN %s INTEGER CHECK (%s IN (0, 1))`, column, column)); err != nil {
			return fmt.Errorf("为账号设置添加 %s 失败：%w", column, err)
		}
		added = true
	}
	if added {
		log.Printf("[store] account_settings 补齐三态列 image/video/vibe/shell_override")
	}

	var done string
	marked := tx.QueryRow(`SELECT value FROM schema_meta WHERE key='capability_overrides_v1'`).Scan(&done) == nil && done == "1"
	if marked && !added {
		return nil
	}

	// P2-8b：回填 CASE 依赖旧三列；缺列时跳过并留一条 Warning，绝不让 Open 失败。
	// 不写 marker ⇒ 下次 Open（结构补齐后）会重试。
	for _, column := range []string{"image_enabled", "video_enabled", "vibe_enabled"} {
		if !hasColumn(tx, "account_settings", column) {
			log.Printf("[store] 跳过三态回填：account_settings 缺旧列 %s（结构补齐后仍缺）", column)
			return nil
		}
	}

	const update = `UPDATE account_settings SET
		image_override = CASE WHEN image_enabled = %d THEN NULL ELSE image_enabled END,
		video_override = CASE WHEN video_enabled = %d THEN NULL ELSE video_enabled END,
		vibe_override = CASE WHEN vibe_enabled = %d THEN NULL ELSE vibe_enabled END,
		updated_at = ?
		WHERE account_id = ?`
	rows, err := tx.Query(`SELECT account_id FROM account_settings`)
	if err != nil {
		return fmt.Errorf("迁移能力开关三态失败：%w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("迁移能力开关三态失败：%w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) == 0 {
		// 空表不写 marker：否则之后才出现的旧列数据（迁移演练/测试造数）永远不再回填。
		return nil
	}
	now := unixTime(time.Now().UTC())
	for _, id := range ids {
		isAdmin, err := accountIsAdminTx(tx, id)
		if err != nil {
			return fmt.Errorf("迁移能力开关三态失败：%w", err)
		}
		def := 0
		if isAdmin {
			def = 1
		}
		if _, err := tx.Exec(fmt.Sprintf(update, def, def, def), now, id); err != nil {
			return fmt.Errorf("迁移能力开关三态失败：%w", err)
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_meta(key,value) VALUES('capability_overrides_v1','1')`); err != nil {
		return fmt.Errorf("记录能力开关三态迁移失败：%w", err)
	}
	return tx.Commit()
}

// accountIsAdminTx 与 DB.accountIsAdmin 同语义：查不到账号按非管理员。
func accountIsAdminTx(tx *sql.Tx, accountID int64) (bool, error) {
	var isAdmin int
	err := tx.QueryRow(`SELECT is_admin FROM accounts WHERE id=?`, accountID).Scan(&isAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return isAdmin == 1, nil
}
