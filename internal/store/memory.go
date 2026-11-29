package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type MemoryEntry struct {
	ID        int64      `json:"id"`
	Text      string     `json:"text"`
	Source    string     `json:"source,omitempty"`
	Category  string     `json:"category,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

type MemoryRecord struct {
	UserID string
	Entry  MemoryEntry
}

func (d *DB) ListMemoryEntries() ([]MemoryRecord, error) {
	rows, err := d.db.Query(`SELECT id, user_id, text, source, category, created_at, updated_at
		FROM memory_entries ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("读取记忆失败：%w", err)
	}
	defer rows.Close()
	var records []MemoryRecord
	for rows.Next() {
		var record MemoryRecord
		var createdAt int64
		var updatedAt sql.NullInt64
		if err := rows.Scan(&record.Entry.ID, &record.UserID, &record.Entry.Text, &record.Entry.Source, &record.Entry.Category, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("读取记忆失败：%w", err)
		}
		record.Entry.CreatedAt = time.Unix(createdAt, 0).UTC()
		if updatedAt.Valid {
			t := time.Unix(updatedAt.Int64, 0).UTC()
			record.Entry.UpdatedAt = &t
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (d *DB) ReplaceMemoryEntries(userID string, entries []MemoryEntry) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("开始记忆事务失败：%w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM memory_entries WHERE account_id=? AND user_id=?`, accountID, userID); err != nil {
		return fmt.Errorf("清理旧记忆失败：%w", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO memory_entries(account_id, id, user_id, text, source, category, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("准备记忆写入失败：%w", err)
	}
	defer stmt.Close()
	for _, entry := range entries {
		var updatedAt any
		if entry.UpdatedAt != nil {
			updatedAt = unixTime(*entry.UpdatedAt)
		}
		if _, err := stmt.Exec(accountID, entry.ID, userID, entry.Text, entry.Source, entry.Category, unixTime(entry.CreatedAt), updatedAt); err != nil {
			return fmt.Errorf("写入记忆失败：%w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交记忆事务失败：%w", err)
	}
	return nil
}

// SyncMemoryEntries upserts the given entries and removes only the IDs the
// caller explicitly deleted. Replacing the whole user's set silently dropped
// notes written by another process (CLI vs. daemon) from a stale snapshot.
func (d *DB) SyncMemoryEntries(userID string, entries []MemoryEntry, removedIDs []int64) ([]MemoryEntry, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return nil, err
	}
	tx, err := d.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("开始记忆事务失败：%w", err)
	}
	defer tx.Rollback()
	saved := append([]MemoryEntry(nil), entries...)
	stmt, err := tx.Prepare(`INSERT INTO memory_entries(account_id, id, user_id, text, source, category, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET text=excluded.text, source=excluded.source,
			category=excluded.category, updated_at=excluded.updated_at
		WHERE memory_entries.account_id=excluded.account_id AND memory_entries.user_id=excluded.user_id`)
	if err != nil {
		return nil, fmt.Errorf("准备记忆写入失败：%w", err)
	}
	defer stmt.Close()
	for i := range saved {
		entry := &saved[i]
		var updatedAt any
		if entry.UpdatedAt != nil {
			updatedAt = unixTime(*entry.UpdatedAt)
		}
		if entry.ID <= 0 {
			// Let SQLite assign the ID: two processes starting from the same
			// max(id) would otherwise collide and overwrite each other's note.
			res, err := tx.Exec(`INSERT INTO memory_entries(account_id, user_id, text, source, category, created_at, updated_at)
				VALUES(?, ?, ?, ?, ?, ?, ?)`,
				accountID, userID, entry.Text, entry.Source, entry.Category, unixTime(entry.CreatedAt), updatedAt)
			if err != nil {
				return nil, fmt.Errorf("写入记忆失败：%w", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return nil, fmt.Errorf("读取记忆编号失败：%w", err)
			}
			entry.ID = id
			continue
		}
		if _, err := stmt.Exec(accountID, entry.ID, userID, entry.Text, entry.Source, entry.Category, unixTime(entry.CreatedAt), updatedAt); err != nil {
			return nil, fmt.Errorf("写入记忆失败：%w", err)
		}
	}
	for _, id := range removedIDs {
		if _, err := tx.Exec(`DELETE FROM memory_entries WHERE account_id=? AND user_id=? AND id=?`, accountID, userID, id); err != nil {
			return nil, fmt.Errorf("删除记忆失败：%w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交记忆事务失败：%w", err)
	}
	return saved, nil
}

func (d *DB) CountMemoryEntries() (int, error) {
	var count int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM memory_entries`).Scan(&count)
	return count, err
}

type legacyMemoryFile struct {
	Version int                      `json:"version"`
	Users   map[string][]MemoryEntry `json:"users"`
}

func (d *DB) MigrateMemoryJSON(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("读取旧记忆文件失败：%w", err)
	}
	if len(data) == 0 {
		return false, nil
	}
	if migrated, ok, err := d.GetMeta("memory_json_migrated"); err != nil {
		return false, err
	} else if ok && migrated == "1" {
		return false, nil
	}
	var legacy legacyMemoryFile
	if err := json.Unmarshal(data, &legacy); err != nil {
		return false, fmt.Errorf("解析旧记忆文件失败：%w", err)
	}
	backup := fmt.Sprintf("%s.bak-%s", path, time.Now().Format("20060102-150405"))
	if err := os.WriteFile(backup, data, 0o600); err != nil {
		return false, fmt.Errorf("备份旧记忆文件失败：%w", err)
	}
	tx, err := d.db.Begin()
	if err != nil {
		return false, fmt.Errorf("开始记忆迁移失败：%w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO memory_entries(account_id, id, user_id, text, source, category, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return false, fmt.Errorf("准备记忆迁移失败：%w", err)
	}
	defer stmt.Close()
	for rawUserID, entries := range legacy.Users {
		userID := ScopedUserID(1, rawUserID)
		for _, entry := range entries {
			var updatedAt any
			if entry.UpdatedAt != nil {
				updatedAt = unixTime(*entry.UpdatedAt)
			}
			if _, err := stmt.Exec(1, entry.ID, userID, entry.Text, entry.Source, entry.Category, unixTime(entry.CreatedAt), updatedAt); err != nil {
				return false, fmt.Errorf("迁移用户记忆失败：%w", err)
			}
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_meta(key, value) VALUES('memory_json_migrated', '1')`); err != nil {
		return false, fmt.Errorf("记录记忆迁移状态失败：%w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("提交记忆迁移失败：%w", err)
	}
	return true, nil
}

func DefaultDBPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".weclaw", "weclaw.db"), nil
}

func DefaultLegacyMemoryPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".weclaw", "memory.json"), nil
}
