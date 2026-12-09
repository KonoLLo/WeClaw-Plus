package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func databaseFingerprint(path string) (string, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return "", err
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		db.Close()
		return "", err
	}
	if err := db.Close(); err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func databaseChangedSinceBackup(backupPath, dbPath string) (bool, error) {
	if backupPath == "" {
		_, err := os.Stat(dbPath)
		if os.IsNotExist(err) {
			return false, nil
		}
		return err == nil, err
	}
	if _, err := os.Stat(dbPath); err != nil {
		return true, err
	}
	state, err := os.ReadFile(backupPath + ".state")
	if err != nil {
		return true, fmt.Errorf("读取数据库备份指纹失败：%w", err)
	}
	after, err := databaseFingerprint(dbPath)
	if err != nil {
		return true, err
	}
	return strings.TrimSpace(string(state)) != after, nil
}

func backupDatabase() (string, error) {
	dbPath, err := store.DefaultDBPath()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	stamp := time.Now().Format("20060102-150405")
	layout := store.Layout{Split: false, Core: dbPath, Memory: dbPath, Logs: dbPath}
	if cfg, loadErr := config.Load(); loadErr == nil {
		if resolved, splitErr := store.SplitPaths(cfg.Storage.Split, cfg.Storage.Dir, dbPath); splitErr == nil {
			layout = resolved
		}
	}
	if !layout.Split {
		backupPath := filepath.Join(filepath.Dir(dbPath), fmt.Sprintf("weclaw-%s.db", stamp))
		return backupPath, backupDatabaseTo(dbPath, backupPath)
	}
	// 拆库模式：三个文件各自 VACUUM INTO 一份快照，文件名带用途后缀。
	dir := filepath.Dir(dbPath)
	coreBackup := filepath.Join(dir, fmt.Sprintf("weclaw-%s.db", stamp))
	files := []struct{ src, dst string }{
		{layout.Core, coreBackup},
		{layout.Memory, filepath.Join(dir, fmt.Sprintf("weclaw-%s.memory.db", stamp))},
		{layout.Logs, filepath.Join(dir, fmt.Sprintf("weclaw-%s.logs.db", stamp))},
	}
	for _, item := range files {
		if _, err := os.Stat(item.src); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return "", err
		}
		if err := backupDatabaseTo(item.src, item.dst); err != nil {
			return "", fmt.Errorf("备份 %s 失败：%w", item.src, err)
		}
	}
	return coreBackup, nil
}

func restoreDatabase(backupPath, dbPath string) error {
	if backupPath == "" {
		return nil
	}
	source, err := os.Open(backupPath)
	if err != nil {
		return fmt.Errorf("打开数据库备份失败：%w", err)
	}
	defer source.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dbPath), ".weclaw-restore-*.db")
	if err != nil {
		return fmt.Errorf("创建数据库恢复临时文件失败：%w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := io.Copy(tmp, source); err != nil {
		tmp.Close()
		return fmt.Errorf("复制数据库备份失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭数据库恢复临时文件失败：%w", err)
	}
	check, err := sql.Open("sqlite", tmpPath)
	if err != nil {
		return fmt.Errorf("校验数据库备份失败：%w", err)
	}
	rows, err := check.Query(`PRAGMA integrity_check`)
	if err != nil {
		check.Close()
		return fmt.Errorf("校验数据库备份失败：%w", err)
	}
	valid := false
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			rows.Close()
			check.Close()
			return fmt.Errorf("校验数据库备份失败：%w", err)
		}
		if strings.EqualFold(strings.TrimSpace(result), "ok") {
			valid = true
		}
	}
	rows.Close()
	check.Close()
	if !valid {
		return fmt.Errorf("数据库备份完整性校验失败")
	}

	stamp := time.Now().Format("20060102-150405.000000000")
	moved := make([]string, 0, 3)
	rollback := func() {
		for i := len(moved) - 1; i >= 0; i-- {
			_ = os.Rename(moved[i], strings.TrimSuffix(moved[i], ".failed-"+stamp))
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		current := dbPath + suffix
		if _, err := os.Stat(current); os.IsNotExist(err) {
			continue
		} else if err != nil {
			rollback()
			return fmt.Errorf("检查当前数据库失败：%w", err)
		}
		preserved := current + ".failed-" + stamp
		if err := os.Rename(current, preserved); err != nil {
			rollback()
			return fmt.Errorf("保留当前数据库失败：%w", err)
		}
		moved = append(moved, preserved)
	}
	if err := os.Rename(tmpPath, dbPath); err != nil {
		rollback()
		return fmt.Errorf("替换数据库失败：%w", err)
	}
	restoreSplitSiblings(backupPath, dbPath)
	return nil
}

// restoreSplitSiblings 在拆库模式下把 .memory.db/.logs.db 快照一并恢复。
// 单文件模式没有同名文件，函数直接返回。
func restoreSplitSiblings(backupPath, dbPath string) {
	cfg, err := config.Load()
	if err != nil {
		return
	}
	layout, err := store.SplitPaths(cfg.Storage.Split, cfg.Storage.Dir, dbPath)
	if err != nil || !layout.Split {
		return
	}
	base := strings.TrimSuffix(backupPath, ".db")
	for _, item := range []struct{ from, to string }{
		{base + ".memory.db", layout.Memory},
		{base + ".logs.db", layout.Logs},
	} {
		data, err := os.ReadFile(item.from)
		if err != nil {
			continue
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(item.to + suffix)
		}
		_ = os.WriteFile(item.to, data, 0o600)
	}
}

func backupDatabaseTo(dbPath, backupPath string) error {
	if _, err := os.Stat(backupPath); err == nil {
		return fmt.Errorf("备份文件已存在：%s", backupPath)
	} else if !os.IsNotExist(err) {
		return err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return fmt.Errorf("打开数据库失败：%w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return fmt.Errorf("设置数据库备份超时失败：%w", err)
	}
	if _, err := db.Exec(`VACUUM INTO ?`, backupPath); err != nil {
		db.Close()
		return fmt.Errorf("备份数据库失败：%w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("关闭数据库失败：%w", err)
	}
	fingerprint, err := databaseFingerprint(dbPath)
	if err != nil {
		return fmt.Errorf("记录数据库备份指纹失败：%w", err)
	}
	if err := os.WriteFile(backupPath+".state", []byte(fingerprint+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入数据库备份指纹失败：%w", err)
	}
	return nil
}
