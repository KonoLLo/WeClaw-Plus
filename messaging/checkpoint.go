package messaging

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/google/uuid"
)

const (
	checkpointAutoLimit = 20
	checkpointMaxBytes  = int64(500 << 20)
	checkpointMaxFiles  = 5000
)

type CheckpointManager struct {
	db           *store.DB
	dir          string
	cfgMu        sync.RWMutex
	userResolver func(string) string
	quota        func(string, int64) error
	restoreMu    sync.Mutex
}

func NewCheckpointManager(db *store.DB) *CheckpointManager {
	home, _ := os.UserHomeDir()
	return &CheckpointManager{db: db, dir: filepath.Join(home, ".weclaw", "checkpoints")}
}

func (m *CheckpointManager) SetUserResolver(resolver func(string) string) {
	m.cfgMu.Lock()
	m.userResolver = resolver
	m.cfgMu.Unlock()
}

// SetQuotaChecker rejects a snapshot when it would push the account over quota.
// Snapshots are written first and removed on rejection: a 500MB single snapshot
// is cheap to undo, while pre-estimating the workspace size would duplicate the
// whole walk.
func (m *CheckpointManager) SetQuotaChecker(fn func(userID string, bytes int64) error) {
	m.cfgMu.Lock()
	m.quota = fn
	m.cfgMu.Unlock()
}

func (m *CheckpointManager) quotaChecker() func(string, int64) error {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.quota
}

func (m *CheckpointManager) userFor(userID string) string {
	m.cfgMu.RLock()
	resolver := m.userResolver
	m.cfgMu.RUnlock()
	if resolver != nil {
		if username := resolver(userID); username != "" {
			return username
		}
	}
	return ""
}

func (m *CheckpointManager) Create(ctx context.Context, userID, root, label string, auto bool) (store.Checkpoint, error) {
	return m.create(ctx, userID, root, label, auto, "")
}

func (m *CheckpointManager) CreatePreserving(ctx context.Context, userID, root, label, keepID string, auto bool) (store.Checkpoint, error) {
	return m.create(ctx, userID, root, label, auto, keepID)
}

func (m *CheckpointManager) create(ctx context.Context, userID, root, label string, auto bool, keepID string) (store.Checkpoint, error) {
	if m == nil || m.db == nil {
		return store.Checkpoint{}, fmt.Errorf("检查点功能未启用")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return store.Checkpoint{}, err
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	id := uuid.NewString()
	checkpoint := store.Checkpoint{
		ID: id, UserID: userID, Workspace: root, Label: label, Auto: auto,
		Pinned: !auto, CreatedAt: time.Now().UTC(),
	}
	if commit, err := gitCheckpoint(ctx, root, m.userFor(userID)); err == nil && commit != "" {
		checkpoint.Kind = "git"
		checkpoint.GitCommit = commit
	} else {
		snapshotPath := filepath.Join(m.dir, checkpointDirKey(userID, root), id+".zip")
		if err := snapshotWorkspaceZip(root, snapshotPath); err != nil {
			return store.Checkpoint{}, err
		}
		if quota := m.quotaChecker(); quota != nil {
			if info, statErr := os.Stat(snapshotPath); statErr == nil {
				if quotaErr := quota(userID, info.Size()); quotaErr != nil {
					_ = os.Remove(snapshotPath)
					return store.Checkpoint{}, fmt.Errorf("检查点超出磁盘配额：%w", quotaErr)
				}
			}
		}
		if username := m.userFor(userID); username != "" {
			if err := chownWorkspacePath(snapshotPath, username); err != nil {
				_ = os.Remove(snapshotPath)
				return store.Checkpoint{}, err
			}
		}
		checkpoint.Kind = "snapshot"
		checkpoint.SnapshotPath = snapshotPath
	}
	if err := m.db.CreateCheckpoint(checkpoint); err != nil {
		if checkpoint.SnapshotPath != "" {
			_ = os.Remove(checkpoint.SnapshotPath)
		}
		return store.Checkpoint{}, err
	}
	m.cleanup(userID, root, keepID)
	return checkpoint, nil
}

func (m *CheckpointManager) List(userID, root string, limit int) ([]store.Checkpoint, error) {
	if m == nil || m.db == nil {
		return nil, fmt.Errorf("检查点功能未启用")
	}
	root, _ = filepath.Abs(root)
	return m.db.ListCheckpoints(userID, root, limit)
}

func (m *CheckpointManager) Resolve(userID, root, id string) (store.Checkpoint, bool, error) {
	items, err := m.List(userID, root, 100)
	if err != nil {
		return store.Checkpoint{}, false, err
	}
	var matched *store.Checkpoint
	for i := range items {
		if items[i].ID == id || strings.HasPrefix(items[i].ID, id) {
			if matched != nil {
				return store.Checkpoint{}, false, fmt.Errorf("检查点编号不唯一")
			}
			matched = &items[i]
		}
	}
	if matched == nil {
		return store.Checkpoint{}, false, nil
	}
	return *matched, true, nil
}

func (m *CheckpointManager) Restore(ctx context.Context, checkpoint store.Checkpoint) error {
	m.restoreMu.Lock()
	defer m.restoreMu.Unlock()
	if checkpoint.UserID == "" || checkpoint.Workspace == "" {
		return fmt.Errorf("检查点信息不完整")
	}
	switch checkpoint.Kind {
	case "git":
		if checkpoint.GitCommit == "" {
			return fmt.Errorf("检查点缺少 Git 提交号")
		}
		return gitRestore(ctx, checkpoint.Workspace, checkpoint.GitCommit, m.userFor(checkpoint.UserID))
	case "snapshot":
		return restoreWorkspaceZipAtomic(checkpoint.Workspace, checkpoint.SnapshotPath, m.userFor(checkpoint.UserID))
	default:
		return fmt.Errorf("不支持的检查点类型")
	}
}

func (m *CheckpointManager) CleanupAll() {
	if m == nil || m.db == nil {
		return
	}
	users, err := m.db.ListCheckpointUsers()
	if err != nil {
		log.Printf("[checkpoint] list users for cleanup failed: %v", err)
		return
	}
	for _, userID := range users {
		m.cleanup(userID, "", "")
	}
}

func (m *CheckpointManager) StartCleanup(ctx context.Context) {
	m.CleanupAll()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.CleanupAll()
		}
	}
}

func (m *CheckpointManager) cleanup(userID, root, keepID string) {
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	// Page through the oldest entries: a single LIMIT used to leave everything
	// past the newest 1000 unreachable.
	for pass := 0; pass < 20; pass++ {
		items, err := m.db.ListCheckpointsOldest(userID, 1000)
		if err != nil || len(items) == 0 {
			return
		}
		autoCount := 0
		deleted := 0
		for _, item := range items {
			if item.ID == keepID || !item.Auto || item.Pinned {
				continue
			}
			autoCount++
			if autoCount <= checkpointAutoLimit && item.CreatedAt.After(cutoff) {
				continue
			}
			// Remove the file before the row: a failed delete keeps the record so
			// the next pass retries instead of leaking an orphaned snapshot.
			if item.SnapshotPath != "" {
				if err := os.Remove(item.SnapshotPath); err != nil && !os.IsNotExist(err) {
					log.Printf("[checkpoint] failed to remove snapshot %s: %v", item.SnapshotPath, err)
					continue
				}
			}
			if err := m.db.DeleteCheckpoint(userID, item.ID); err != nil {
				continue
			}
			deleted++
		}
		if deleted == 0 {
			return
		}
	}
}

func checkpointDirKey(userID, root string) string {
	sum := sha256.Sum256([]byte(userID + "\x00" + root))
	return fmt.Sprintf("%x", sum[:8])
}

func gitCheckpoint(ctx context.Context, root string, usernames ...string) (string, error) {
	username := ""
	if len(usernames) > 0 {
		username = usernames[0]
	}
	if _, err := exec.LookPath("git"); err != nil {
		return "", err
	}
	inside, err := gitOutputAs(ctx, root, username, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(inside) != "true" {
		return "", fmt.Errorf("不是 Git 工作区")
	}
	if filters, _ := gitOutputAs(ctx, root, username, "config", "--local", "--get-regexp", `^filter\.`); strings.TrimSpace(filters) != "" {
		return "", fmt.Errorf("仓库配置了 Git 过滤器，已改用文件快照")
	}
	if _, err := gitOutputAs(ctx, root, username, "add", "-A", "--"); err != nil {
		return "", err
	}
	if _, err := gitOutputAs(ctx, root, username, "diff", "--cached", "--quiet"); err == nil {
		return gitOutputAs(ctx, root, username, "rev-parse", "HEAD")
	}
	if _, err := gitOutputAs(ctx, root, username, "-c", "core.hooksPath="+os.DevNull, "-c", "user.name=WeClaw", "-c", "user.email=weclaw@localhost", "commit", "-m", "weclaw checkpoint"); err != nil {
		return "", err
	}
	return gitOutputAs(ctx, root, username, "rev-parse", "HEAD")
}

func gitRestore(ctx context.Context, root, commit string, usernames ...string) error {
	username := ""
	if len(usernames) > 0 {
		username = usernames[0]
	}
	return gitRestoreWithRename(ctx, root, commit, username, os.Rename)
}

// gitRestoreWithRename builds the complete replacement before touching root.
// The original .git is moved through the backup, never copied over or deleted.
func gitRestoreWithRename(ctx context.Context, root, commit, username string, rename func(string, string) error) error {
	root, err := checkpointRestoreRoot(root)
	if err != nil {
		return err
	}
	if filters, _ := gitOutputAs(ctx, root, username, "config", "--local", "--get-regexp", `^filter\.`); strings.TrimSpace(filters) != "" {
		return fmt.Errorf("仓库配置了 Git 过滤器，拒绝自动恢复")
	}
	if _, err := gitOutputAs(ctx, root, username, "rev-parse", "--verify", commit+"^{commit}"); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
		return fmt.Errorf("工作区缺少 Git 元数据：%w", err)
	}
	stage, err := os.MkdirTemp(filepath.Dir(root), ".weclaw-git-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	// A shared, hardlink-free clone keeps the source repository immutable.
	if _, err := gitOutput(ctx, filepath.Dir(root), "clone", "--quiet", "--shared", "--no-hardlinks", "--no-checkout", "--", root, stage); err != nil {
		return fmt.Errorf("创建 Git 恢复副本失败：%w", err)
	}
	if _, err := gitOutput(ctx, stage, "checkout", "--quiet", "--force", commit, "--", "."); err != nil {
		return fmt.Errorf("应用 Git 检查点失败：%w", err)
	}
	if err := copyCheckpointExtras(root, stage, true); err != nil {
		return err
	}
	if err := chownWorkspacePath(stage, username); err != nil {
		return err
	}
	return replaceCheckpointDirectory(root, stage, true, rename)
}

func gitOutput(ctx context.Context, root string, args ...string) (string, error) {
	return gitOutputAs(ctx, root, "", args...)
}

func gitOutputAs(ctx context.Context, root, username string, args ...string) (string, error) {
	safeArgs := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "diff.external="}
	safeArgs = append(safeArgs, args...)
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, safeArgs...)...)
	if err := configureWorkspaceCommand(cmd, username); err != nil {
		return "", err
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(output)), fmt.Errorf("git %s 失败：%w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(output)), nil
}

func snapshotWorkspaceZip(root, output string) error {
	if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		return fmt.Errorf("创建快照目录失败：%w", err)
	}
	file, err := os.Create(output)
	if err != nil {
		return fmt.Errorf("创建快照失败：%w", err)
	}
	writer := zip.NewWriter(file)
	var total int64
	count := 0
	walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		if entry.IsDir() {
			if skipPackDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		if count >= checkpointMaxFiles {
			return fmt.Errorf("工作区文件超过 %d 个，无法创建快照", checkpointMaxFiles)
		}
		total += info.Size()
		if total > checkpointMaxBytes {
			return fmt.Errorf("工作区超过 %dMB，无法创建快照", checkpointMaxBytes>>20)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		header.Method = zip.Deflate
		out, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		count++
		return nil
	})
	if walkErr != nil {
		writer.Close()
		file.Close()
		_ = os.Remove(output)
		return fmt.Errorf("扫描工作区失败：%w", walkErr)
	}
	if err := writer.Close(); err != nil {
		file.Close()
		_ = os.Remove(output)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(output)
		return err
	}
	return nil
}

func restoreWorkspaceZip(root, snapshot, username string) error {
	return restoreWorkspaceZipAtomic(root, snapshot, username)
}
