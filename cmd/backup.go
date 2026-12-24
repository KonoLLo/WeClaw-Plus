package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type databaseBackupPart struct {
	name   string
	source string
	backup string
}

type databaseBackupPartState struct {
	SourceFingerprint string `json:"source_fingerprint"`
	SnapshotSHA256    string `json:"snapshot_sha256"`
}

type databaseBackupManifest struct {
	Version int                                `json:"version"`
	Layout  store.Layout                       `json:"layout"`
	Parts   map[string]databaseBackupPartState `json:"parts"`
}

func databaseBackupLayout(dbPath string) (store.Layout, error) {
	cfg, err := config.Load()
	if err != nil {
		return store.Layout{}, fmt.Errorf("读取备份所需的数据库配置失败：%w", err)
	}
	layout, err := store.SplitPaths(cfg.Storage.Split, cfg.Storage.Dir, dbPath)
	if err != nil {
		return store.Layout{}, err
	}
	// Store absolute paths to detect layout changes instead of depending on
	// the working directory from which an upgrade or recovery runs.
	for _, path := range []*string{&layout.Core, &layout.Memory, &layout.Logs} {
		*path, err = filepath.Abs(*path)
		if err != nil {
			return store.Layout{}, err
		}
	}
	if layout.Split && (layout.Core == layout.Memory || layout.Core == layout.Logs || layout.Memory == layout.Logs) {
		return store.Layout{}, fmt.Errorf("拆库路径冲突")
	}
	return layout, nil
}

func databaseBackupParts(layout store.Layout, backupPath string) []databaseBackupPart {
	parts := []databaseBackupPart{{name: "core", source: layout.Core, backup: backupPath}}
	if layout.Split {
		base := strings.TrimSuffix(backupPath, ".db")
		parts = append(parts,
			databaseBackupPart{name: "memory", source: layout.Memory, backup: base + ".memory.db"},
			databaseBackupPart{name: "logs", source: layout.Logs, backup: base + ".logs.db"},
		)
	}
	return parts
}

func fileFingerprint(path string) (string, error) {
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

// databaseFingerprint is called in maintenance mode. Never report a stable
// fingerprint if SQLite cannot checkpoint all WAL frames.
func databaseFingerprint(path string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return "", err
	}
	var busy, frames, checkpointed int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &checkpointed); err != nil {
		db.Close()
		return "", err
	}
	if err := db.Close(); err != nil {
		return "", err
	}
	if busy != 0 || (frames >= 0 && checkpointed < frames) {
		return "", fmt.Errorf("数据库 WAL 未完整 checkpoint：%s", path)
	}
	return fileFingerprint(path)
}

func readDatabaseBackupManifest(backupPath string, layout store.Layout) (*databaseBackupManifest, error) {
	data, err := os.ReadFile(backupPath + ".manifest.json")
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取数据库备份清单失败：%w", err)
	}
	var manifest databaseBackupManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("解析数据库备份清单失败：%w", err)
	}
	if manifest.Version != 1 || manifest.Layout != layout {
		return nil, fmt.Errorf("数据库备份清单版本或当前拆库布局不一致，拒绝自动判断")
	}
	parts := databaseBackupParts(layout, backupPath)
	if len(manifest.Parts) != len(parts) {
		return nil, fmt.Errorf("数据库备份清单缺少必要成员")
	}
	for _, part := range parts {
		state, ok := manifest.Parts[part.name]
		if !ok || len(state.SourceFingerprint) != sha256.Size*2 || len(state.SnapshotSHA256) != sha256.Size*2 {
			return nil, fmt.Errorf("数据库备份清单缺少 %s 指纹", part.name)
		}
	}
	return &manifest, nil
}

// An older split backup has no manifest. Its sibling files still identify an
// ambiguous multi-file layout even if config.json now selects single-file.
func hasSplitBackupSiblings(backupPath string) (bool, error) {
	base := strings.TrimSuffix(backupPath, ".db")
	for _, suffix := range []string{".memory.db", ".logs.db", ".memory.db.state", ".logs.db.state"} {
		_, err := os.Stat(base + suffix)
		if err == nil {
			return true, nil
		}
		if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

func databaseChangedSinceBackup(backupPath, dbPath string) (bool, error) {
	layout, err := databaseBackupLayout(dbPath)
	if err != nil {
		return true, err
	}
	if backupPath == "" {
		for _, part := range databaseBackupParts(layout, "") {
			if _, err := os.Stat(part.source); err == nil {
				return true, nil
			} else if !os.IsNotExist(err) {
				return true, err
			}
		}
		return false, nil
	}
	manifest, err := readDatabaseBackupManifest(backupPath, layout)
	if err != nil {
		return true, err
	}
	if manifest == nil {
		siblings, err := hasSplitBackupSiblings(backupPath)
		if err != nil {
			return true, err
		}
		if layout.Split || siblings {
			return true, fmt.Errorf("缺少拆库备份清单，不能确认三库布局与数据是否未变")
		}
		// Legacy single-file backup: keep supporting its fingerprint sidecar.
		if _, err := os.Stat(backupPath); err != nil {
			return true, err
		}
		state, err := os.ReadFile(backupPath + ".state")
		if err != nil {
			return true, fmt.Errorf("读取数据库备份指纹失败：%w", err)
		}
		after, err := databaseFingerprint(layout.Core)
		if err != nil {
			return true, err
		}
		return strings.TrimSpace(string(state)) != after, nil
	}
	for _, part := range databaseBackupParts(layout, backupPath) {
		state := manifest.Parts[part.name]
		snapshot, err := fileFingerprint(part.backup)
		if err != nil || snapshot != state.SnapshotSHA256 {
			return true, fmt.Errorf("备份成员 %s 缺失或校验失败", part.name)
		}
		after, err := databaseFingerprint(part.source)
		if err != nil {
			return true, err
		}
		if state.SourceFingerprint != after {
			return true, nil
		}
	}
	return false, nil
}

func backupDatabase() (string, error) {
	dbPath, err := store.DefaultDBPath()
	if err != nil {
		return "", err
	}
	layout, err := databaseBackupLayout(dbPath)
	if err != nil {
		return "", err
	}
	stamp := time.Now().Format("20060102-150405")
	coreBackup := filepath.Join(filepath.Dir(layout.Core), fmt.Sprintf("weclaw-%s.db", stamp))
	parts := databaseBackupParts(layout, coreBackup)
	present := 0
	for _, part := range parts {
		info, err := os.Stat(part.source)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("数据库成员不是普通文件：%s", part.name)
		}
		present++
	}
	if present == 0 {
		return "", nil
	}
	if present != len(parts) {
		return "", fmt.Errorf("数据库布局不完整：存在 %d/%d 个成员，已拒绝不完整备份", present, len(parts))
	}

	manifest := databaseBackupManifest{Version: 1, Layout: layout, Parts: make(map[string]databaseBackupPartState)}
	for _, part := range parts {
		if err := backupDatabaseTo(part.source, part.backup); err != nil {
			return "", fmt.Errorf("备份 %s 失败：%w", part.name, err)
		}
		state, err := os.ReadFile(part.backup + ".state")
		if err != nil {
			return "", err
		}
		snapshot, err := fileFingerprint(part.backup)
		if err != nil {
			return "", err
		}
		manifest.Parts[part.name] = databaseBackupPartState{
			SourceFingerprint: strings.TrimSpace(string(state)), SnapshotSHA256: snapshot,
		}
	}
	// Recheck the entire set after the final snapshot as well: a write to an
	// earlier member while later members are being copied invalidates the set.
	for _, part := range parts {
		current, err := databaseFingerprint(part.source)
		if err != nil {
			return "", err
		}
		if current != manifest.Parts[part.name].SourceFingerprint {
			return "", fmt.Errorf("备份过程中数据库成员 %s 发生变化，拒绝确认整组备份", part.name)
		}
	}
	// Publish the manifest only after all members were successfully written.
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(coreBackup+".manifest.json", data, 0o600); err != nil {
		return "", fmt.Errorf("写入数据库备份清单失败：%w", err)
	}
	return coreBackup, nil
}

type stagedDatabaseRestore struct {
	part databaseBackupPart
	path string
}

func stageDatabaseRestore(part databaseBackupPart, expectedSHA string) (stagedDatabaseRestore, error) {
	source, err := os.Open(part.backup)
	if err != nil {
		return stagedDatabaseRestore{}, fmt.Errorf("打开 %s 备份失败：%w", part.name, err)
	}
	defer source.Close()
	if err := os.MkdirAll(filepath.Dir(part.source), 0o700); err != nil {
		return stagedDatabaseRestore{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(part.source), ".weclaw-restore-*.db")
	if err != nil {
		return stagedDatabaseRestore{}, fmt.Errorf("创建数据库恢复临时文件失败：%w", err)
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, source); err != nil {
		tmp.Close()
		return stagedDatabaseRestore{}, fmt.Errorf("复制数据库备份失败：%w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return stagedDatabaseRestore{}, err
	}
	if err := tmp.Close(); err != nil {
		return stagedDatabaseRestore{}, err
	}
	if expectedSHA != "" {
		hash, err := fileFingerprint(tmpPath)
		if err != nil || hash != expectedSHA {
			return stagedDatabaseRestore{}, fmt.Errorf("备份成员 %s 的快照指纹不匹配", part.name)
		}
	}

	check, err := sql.Open("sqlite", tmpPath)
	if err != nil {
		return stagedDatabaseRestore{}, err
	}
	rows, err := check.Query(`PRAGMA integrity_check`)
	if err != nil {
		check.Close()
		return stagedDatabaseRestore{}, fmt.Errorf("校验 %s 备份失败：%w", part.name, err)
	}
	valid, seen := true, false
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			rows.Close()
			check.Close()
			return stagedDatabaseRestore{}, err
		}
		seen = true
		if !strings.EqualFold(strings.TrimSpace(result), "ok") {
			valid = false
		}
	}
	rowErr := rows.Err()
	closeErr := rows.Close()
	dbErr := check.Close()
	if err := errors.Join(rowErr, closeErr, dbErr); err != nil {
		return stagedDatabaseRestore{}, err
	}
	if !valid || !seen {
		return stagedDatabaseRestore{}, fmt.Errorf("%s 数据库备份完整性校验失败", part.name)
	}
	ok = true
	return stagedDatabaseRestore{part: part, path: tmpPath}, nil
}

// restoreDatabase stages and checks every backup member before moving any
// current database files. It must only be used in a stopped-service window.
func restoreDatabase(backupPath, dbPath string) error {
	if backupPath == "" {
		return nil
	}
	layout, err := databaseBackupLayout(dbPath)
	if err != nil {
		return err
	}
	manifest, err := readDatabaseBackupManifest(backupPath, layout)
	if err != nil {
		return err
	}
	if manifest == nil && !layout.Split {
		siblings, err := hasSplitBackupSiblings(backupPath)
		if err != nil {
			return err
		}
		if siblings {
			return fmt.Errorf("当前为单库但备份含拆库成员，拒绝部分恢复")
		}
	}
	parts := databaseBackupParts(layout, backupPath)
	staged := make([]stagedDatabaseRestore, 0, len(parts))
	defer func() {
		for _, item := range staged {
			_ = os.Remove(item.path)
		}
	}()
	for _, part := range parts {
		expectedSHA := ""
		if manifest != nil {
			expectedSHA = manifest.Parts[part.name].SnapshotSHA256
		}
		item, err := stageDatabaseRestore(part, expectedSHA)
		if err != nil {
			return err
		}
		staged = append(staged, item)
	}

	stamp := time.Now().Format("20060102-150405.000000000")
	type preservedFile struct{ original, preserved string }
	moved := make([]preservedFile, 0, len(parts)*3)
	installed := make([]string, 0, len(parts))
	rollback := func(cause error) error {
		var recoveryErr error
		for i := len(installed) - 1; i >= 0; i-- {
			if err := os.Remove(installed[i]); err != nil && !os.IsNotExist(err) {
				recoveryErr = errors.Join(recoveryErr, err)
			}
		}
		for i := len(moved) - 1; i >= 0; i-- {
			item := moved[i]
			if err := os.Rename(item.preserved, item.original); err != nil {
				recoveryErr = errors.Join(recoveryErr, fmt.Errorf("恢复保留文件 %s 失败：%w", item.preserved, err))
			}
		}
		if recoveryErr != nil {
			return errors.Join(cause, fmt.Errorf("自动恢复未全部完成，请保留备份和 .failed 文件：%w", recoveryErr))
		}
		return cause
	}
	for _, item := range staged {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			current := item.part.source + suffix
			if _, err := os.Stat(current); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return rollback(fmt.Errorf("检查当前数据库失败：%w", err))
			}
			preserved := current + ".failed-" + stamp
			if err := os.Rename(current, preserved); err != nil {
				return rollback(fmt.Errorf("保留当前数据库失败：%w", err))
			}
			moved = append(moved, preservedFile{original: current, preserved: preserved})
		}
	}
	for _, item := range staged {
		if err := os.Rename(item.path, item.part.source); err != nil {
			return rollback(fmt.Errorf("替换 %s 数据库失败：%w", item.part.name, err))
		}
		installed = append(installed, item.part.source)
	}
	return nil
}

func backupDatabaseTo(dbPath, backupPath string) error {
	if _, err := os.Stat(backupPath); err == nil {
		return fmt.Errorf("备份文件已存在：%s", backupPath)
	} else if !os.IsNotExist(err) {
		return err
	}
	before, err := databaseFingerprint(dbPath)
	if err != nil {
		return fmt.Errorf("读取数据库备份前指纹失败：%w", err)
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
	if fingerprint != before {
		return fmt.Errorf("备份过程中数据库发生变化，拒绝将快照标记为已验证")
	}
	if err := os.Chmod(backupPath, 0o600); err != nil {
		return fmt.Errorf("设置数据库备份权限失败：%w", err)
	}
	if err := os.WriteFile(backupPath+".state", []byte(fingerprint+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入数据库备份指纹失败：%w", err)
	}
	return nil
}
