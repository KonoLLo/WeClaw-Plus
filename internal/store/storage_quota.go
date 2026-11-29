package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func (d *DB) GetStorageQuota(accountID int64) (int64, error) {
	if accountID <= 0 {
		return 0, fmt.Errorf("账号编号无效")
	}
	var quota int64
	err := d.db.QueryRow(`SELECT quota_bytes FROM account_storage_quotas WHERE account_id=?`, accountID).Scan(&quota)
	if err == nil {
		return quota, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return 0, fmt.Errorf("读取账号磁盘配额失败：%w", err)
}

func (d *DB) StorageFiles(accountID int64) ([]string, error) {
	if accountID <= 0 {
		return nil, fmt.Errorf("账号编号无效")
	}
	rows, err := d.db.Query(`SELECT path FROM artifacts WHERE account_id=? UNION SELECT snapshot_path FROM checkpoints WHERE account_id=? AND snapshot_path<>''`, accountID, accountID)
	if err != nil {
		return nil, fmt.Errorf("读取账号存储文件失败：%w", err)
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func (d *DB) StorageFileUsage(accountID int64) (int64, error) {
	paths, err := d.StorageFiles(accountID)
	if err != nil {
		return 0, err
	}
	seen := make(map[string]struct{}, len(paths))
	var total int64
	for _, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return 0, err
		}
		if _, ok := seen[absolute]; ok {
			continue
		}
		seen[absolute] = struct{}{}
		info, err := os.Lstat(absolute)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("读取产出物文件状态失败：%w", err)
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total, nil
}

func (d *DB) SetStorageQuota(accountID int64, quotaBytes int64) error {
	if accountID <= 0 || quotaBytes < 0 {
		return fmt.Errorf("账号编号或配额无效")
	}
	_, ok, err := d.GetAccount(accountID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("账号 %d 不存在", accountID)
	}
	_, err = d.db.Exec(`INSERT INTO account_storage_quotas(account_id, quota_bytes, updated_at) VALUES(?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET quota_bytes=excluded.quota_bytes, updated_at=excluded.updated_at`,
		accountID, quotaBytes, unixTime(time.Now()))
	if err != nil {
		return fmt.Errorf("保存账号磁盘配额失败：%w", err)
	}
	return nil
}
