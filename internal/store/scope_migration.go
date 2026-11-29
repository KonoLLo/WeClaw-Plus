package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// legacyScopeTables hold per-user state that predates multi-account support.
var legacyScopeTables = []string{"memory_entries", "kb_documents", "tasks", "checkpoints", "artifacts", "usage_events"}

// ScopedUserID is the data key for one WeChat user under one bound bot. It
// prefixes the transport-level WeChat ID so two accounts chatting with the same
// person never share memory, tasks, or checkpoints.
func ScopedUserID(accountID int64, rawUserID string) string {
	return fmt.Sprintf("account:%d/user:%s", accountID, rawUserID)
}

// LegacyUserIDs lists the still-unscoped user IDs stored for account 1. The
// caller uses it to rename per-user directories before MigrateLegacyUserScopes
// rewrites the rows, because the rewrite erases the original IDs.
func (d *DB) LegacyUserIDs() ([]string, error) {
	seen := make(map[string]struct{})
	var out []string
	for _, table := range legacyScopeTables {
		rows, err := d.db.Query(`SELECT DISTINCT user_id FROM ` + table + `
			WHERE account_id=1 AND user_id <> '' AND user_id NOT LIKE 'account:%'`)
		if err != nil {
			return nil, fmt.Errorf("读取 %s 的历史用户失败：%w", table, err)
		}
		for rows.Next() {
			var userID string
			if err := rows.Scan(&userID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("读取 %s 的历史用户失败：%w", table, err)
			}
			if _, ok := seen[userID]; ok {
				continue
			}
			seen[userID] = struct{}{}
			out = append(out, userID)
		}
		if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
			rows.Close()
			return nil, fmt.Errorf("读取 %s 的历史用户失败：%w", table, err)
		}
		rows.Close()
	}
	return out, nil
}

// MigrateLegacyUserScopes moves pre-multi-account rows into account 1's
// scoped user namespace. Existing user IDs are WeChat opaque strings and must
// not contain the reserved prefix.
func (d *DB) MigrateLegacyUserScopes() error {
	var done string
	if err := d.db.QueryRow(`SELECT value FROM schema_meta WHERE key='user_scope_migration'`).Scan(&done); err == nil && done == "1" {
		return nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("迁移账号用户命名空间失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	for _, table := range legacyScopeTables {
		if _, err := tx.Exec(`UPDATE ` + table + `
			SET user_id='account:1/user:' || user_id
			WHERE account_id=1 AND user_id NOT LIKE 'account:%'`); err != nil {
			return fmt.Errorf("迁移 %s 用户命名空间失败：%w", table, err)
		}
	}
	if _, err := tx.Exec(`UPDATE kb_chunks_fts
		SET user_id='account:1/user:' || user_id
		WHERE account_id=1 AND user_id NOT LIKE 'account:%'`); err != nil {
		return fmt.Errorf("迁移知识库用户命名空间失败：%w", err)
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_meta(key,value) VALUES('user_scope_migration','1')`); err != nil {
		return fmt.Errorf("记录用户命名空间迁移失败：%w", err)
	}
	return tx.Commit()
}
