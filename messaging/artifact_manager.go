package messaging

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/google/uuid"
)

type ArtifactManager struct {
	db           *store.DB
	storage      *storage.Manager
	mu           sync.Mutex
	accountRoots map[int64][]string
	userRoots    map[string][]string
}

// NewArtifactManager creates the registry. Allowed roots are always derived from
// an account or user ID; there is no global root set, because one shared root
// (e.g. the workspace parent) would let one account register and re-send another
// account's artifacts.
func NewArtifactManager(db *store.DB) *ArtifactManager {
	return &ArtifactManager{
		db:           db,
		accountRoots: make(map[int64][]string),
		userRoots:    make(map[string][]string),
	}
}

var artifactUUIDPrefix = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}_`)

func artifactDisplayName(name string) string {
	return artifactUUIDPrefix.ReplaceAllString(filepath.Base(name), "")
}

func (m *ArtifactManager) sendArtifact(ctx context.Context, client *ilink.Client, toUserID, path, name, contextToken string) error {
	displayName := artifactDisplayName(name)
	if displayName == "" || displayName == filepath.Base(path) {
		return SendMediaFromPath(ctx, client, toUserID, path, contextToken)
	}
	dir, err := os.MkdirTemp("", "weclaw-artifact-send-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, displayName)
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return SendMediaFromPath(ctx, client, toUserID, tmp, contextToken)
}

func artifactUserDirName(userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return fmt.Sprintf("%x", sum[:8])
}

func (m *ArtifactManager) AddRootsForAccount(accountID int64, roots ...string) {
	if m == nil || accountID <= 0 || len(roots) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.accountRoots == nil {
		m.accountRoots = make(map[int64][]string)
	}
	m.accountRoots[accountID] = append(m.accountRoots[accountID], roots...)
}

func (m *ArtifactManager) AddRootsForUser(userID string, roots ...string) {
	if m == nil || strings.TrimSpace(userID) == "" || len(roots) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.userRoots == nil {
		m.userRoots = make(map[string][]string)
	}
	m.userRoots[userID] = append(m.userRoots[userID], roots...)
}

func (m *ArtifactManager) SetStorageManager(manager *storage.Manager) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.storage = manager
	m.mu.Unlock()
}

func (m *ArtifactManager) checkQuota(userID string, bytes int64) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	manager := m.storage
	m.mu.Unlock()
	if manager == nil {
		return nil
	}
	accountID, _, err := store.ParseScopedUserID(userID)
	if err != nil {
		return wrapQuotaError(err)
	}
	return wrapQuotaError(manager.CheckWrite(accountID, bytes))
}

func (m *ArtifactManager) allowedRoots(userID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	roots := append([]string(nil), m.userRoots[userID]...)
	if accountID, _, err := store.ParseScopedUserID(userID); err == nil {
		roots = append(roots, m.accountRoots[accountID]...)
	}
	// Per-user workspace subtrees only: the workspace parent is shared by every
	// account, so allowing it would expose other accounts' artifacts.
	workspace := DefaultAttachmentWorkspace()
	roots = append(roots,
		filepath.Join(workspace, "artifacts", artifactUserDirName(userID)),
		filepath.Join(workspace, "incoming", artifactUserDirName(userID)),
	)
	return roots
}

func (m *ArtifactManager) Register(userID, filePath, source, taskID string) (store.Artifact, error) {
	if m == nil || m.db == nil {
		return store.Artifact{}, fmt.Errorf("产出物库未启用")
	}
	filePath, err := filepath.Abs(filePath)
	if err != nil {
		return store.Artifact{}, err
	}
	if !isAllowedAttachmentPath(filePath, m.allowedRoots(userID)) {
		return store.Artifact{}, fmt.Errorf("文件不在允许的产出物目录中")
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() {
		return store.Artifact{}, fmt.Errorf("产出物文件不存在或不是普通文件")
	}
	if err := m.checkQuota(userID, info.Size()); err != nil {
		return store.Artifact{}, err
	}
	artifact := store.Artifact{
		ID: uuid.NewString(), UserID: userID, Name: filepath.Base(filePath), Path: filePath,
		MIMEType: mime.TypeByExtension(strings.ToLower(filepath.Ext(filePath))), Source: source,
		TaskID: taskID, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(14 * 24 * time.Hour),
	}
	return m.db.UpsertArtifact(artifact)
}

func (m *ArtifactManager) Import(userID, filePath, source string) (store.Artifact, error) {
	if m == nil || m.db == nil {
		return store.Artifact{}, fmt.Errorf("产出物库未启用")
	}
	accountID, _, err := store.ParseScopedUserID(userID)
	if err != nil {
		return store.Artifact{}, err
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() {
		return store.Artifact{}, fmt.Errorf("待登记的产出物不存在")
	}
	if err := m.checkQuota(userID, info.Size()); err != nil {
		return store.Artifact{}, err
	}
	dir := filepath.Join(DefaultAttachmentWorkspace(), "artifacts", artifactUserDirName(userID), time.Now().Format("20060102"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return store.Artifact{}, err
	}
	name := sanitizeIncomingFileName(filepath.Base(filePath))
	if name == "" {
		name = "产出物" + filepath.Ext(filePath)
	}
	dest := filepath.Join(dir, name)
	if _, err := os.Lstat(dest); err == nil {
		ext := filepath.Ext(name)
		dest = filepath.Join(dir, strings.TrimSuffix(name, ext)+"_"+uuid.NewString()[:8]+ext)
	}
	in, err := os.Open(filePath)
	if err != nil {
		return store.Artifact{}, err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return store.Artifact{}, err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dest)
		if copyErr != nil {
			return store.Artifact{}, copyErr
		}
		return store.Artifact{}, closeErr
	}
	if err := chownGeneratedAccountFile(accountID, dest); err != nil {
		_ = os.Remove(dest)
		return store.Artifact{}, err
	}
	artifact, err := m.Register(userID, dest, source, "")
	if err != nil {
		_ = os.Remove(dest)
		return store.Artifact{}, err
	}
	return artifact, nil
}

func (m *ArtifactManager) List(userID string, limit int) ([]store.Artifact, error) {
	if m == nil || m.db == nil {
		return nil, fmt.Errorf("产出物库未启用")
	}
	return m.db.ListArtifacts(userID, limit)
}

func (m *ArtifactManager) Resolve(userID, id string) (store.Artifact, bool, error) {
	if id == "" {
		return store.Artifact{}, false, nil
	}
	if artifact, ok, err := m.db.GetArtifact(userID, id); err == nil && ok {
		return artifact, true, nil
	}
	items, err := m.List(userID, 100)
	if err != nil {
		return store.Artifact{}, false, err
	}
	var matched *store.Artifact
	for i := range items {
		if strings.HasPrefix(items[i].ID, id) {
			if matched != nil {
				return store.Artifact{}, false, fmt.Errorf("产出物编号不唯一")
			}
			matched = &items[i]
		}
	}
	if matched == nil {
		return store.Artifact{}, false, nil
	}
	return *matched, true, nil
}

func (m *ArtifactManager) MarkSent(userID, id string) error {
	return m.db.MarkArtifactSent(userID, id)
}

func (m *ArtifactManager) Clean(userID string) (int, error) {
	artifacts, err := m.db.DeleteExpiredArtifacts(userID)
	if err != nil {
		return 0, err
	}
	return m.cleanFiles(artifacts)
}

func (m *ArtifactManager) CleanAccount(accountID int64) (int, error) {
	artifacts, err := m.db.DeleteExpiredArtifactsForAccount(accountID)
	if err != nil {
		return 0, err
	}
	return m.cleanFiles(artifacts)
}

func (m *ArtifactManager) cleanFiles(artifacts []store.Artifact) (int, error) {
	managedRoot := filepath.Join(DefaultAttachmentWorkspace(), "artifacts")
	var failures []string
	for _, artifact := range artifacts {
		if !isWithinRoot(managedRoot, artifact.Path) {
			continue
		}
		if err := os.Remove(artifact.Path); err != nil && !os.IsNotExist(err) {
			failures = append(failures, fmt.Sprintf("%s: %v", artifact.Path, err))
		}
	}
	if len(failures) > 0 {
		return len(artifacts), fmt.Errorf("已删除 %d 条数据库记录，但 %d 个托管文件删除失败、仍有残留：%s",
			len(artifacts), len(failures), strings.Join(failures, "; "))
	}
	return len(artifacts), nil
}

func (h *Handler) handleArtifactsCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/artifacts" && !strings.HasPrefix(trimmed, "/artifacts ") {
		return false
	}
	if h.artifacts == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "产出物库尚未启用。", msg.ContextToken, clientID)
		return true
	}
	userID := h.dataUser(msg.FromUserID)
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/artifacts"))
	if arg == "clean" {
		count, err := h.artifacts.Clean(userID)
		if err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "清理失败："+err.Error(), msg.ContextToken, clientID)
			return true
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("已清理 %d 条过期记录。", count), msg.ContextToken, clientID)
		return true
	}
	if arg == "" || strings.EqualFold(arg, "list") {
		items, err := h.artifacts.List(userID, 20)
		if err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "读取产出物失败："+err.Error(), msg.ContextToken, clientID)
			return true
		}
		if len(items) == 0 {
			_ = SendTextReply(ctx, client, msg.FromUserID, "还没有产出物记录。", msg.ContextToken, clientID)
			return true
		}
		lines := []string{"最近产出物："}
		for _, item := range items {
			lines = append(lines, fmt.Sprintf("%s · %s · %s", shortTaskID(item.ID), item.CreatedAt.Format("01-02 15:04"), artifactDisplayName(item.Name)))
		}
		if h.AccountPolicy().Admin {
			lines = append(lines, "重发：/文件 产物 <编号>", "清理过期记录：/文件 产物 clean")
		}
		_ = SendMarkdownReply(ctx, client, msg.FromUserID, modJoin(lines), msg.ContextToken, clientID)
		return true
	}
	artifact, ok, err := h.artifacts.Resolve(userID, arg)
	if err != nil || !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "没找到这个产出物。", msg.ContextToken, clientID)
		return true
	}
	if !isAllowedAttachmentPath(artifact.Path, h.artifacts.allowedRoots(userID)) {
		_ = SendTextReply(ctx, client, msg.FromUserID, "这个文件已不在允许的目录中，不能重发。", msg.ContextToken, clientID)
		return true
	}
	if err := h.artifacts.sendArtifact(ctx, client, msg.FromUserID, artifact.Path, artifact.Name, msg.ContextToken); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "重发失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	if err := h.artifacts.MarkSent(userID, artifact.ID); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "文件已发送，但更新产出物状态失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, "已重发："+artifact.Name, msg.ContextToken, clientID)
	return true
}

// InstallShellArtifactObserver wires shell-produced files into the artifact
// index once per process. The agent layer keeps a single global observer, so
// installing it per handler would let the last started account steal every
// account's registrations.
func InstallShellArtifactObserver(manager *ArtifactManager) {
	if manager == nil {
		return
	}
	agent.SetShellArtifactObserver(func(userID string, artifacts []agent.ShellArtifact) {
		for _, artifact := range artifacts {
			if _, err := manager.Register(userID, artifact.Path, "shell", ""); err != nil {
				logArtifactWarning(artifact.Path, err)
			}
		}
	})
}

func (h *Handler) registerArtifact(userID, filePath, source string) {
	if h.artifacts == nil || strings.TrimSpace(filePath) == "" {
		return
	}
	if _, err := h.artifacts.Register(userID, filePath, source, ""); err != nil {
		logArtifactWarning(filePath, err)
	}
}

func (h *Handler) importArtifact(userID, filePath, source string) {
	if h.artifacts == nil || strings.TrimSpace(filePath) == "" {
		return
	}
	if _, err := h.artifacts.Import(userID, filePath, source); err != nil {
		logArtifactWarning(filePath, err)
	}
}

func logArtifactWarning(filePath string, err error) {
	if err != nil {
		log.Printf("[artifacts] failed to index %s: %v", filePath, err)
	}
}
