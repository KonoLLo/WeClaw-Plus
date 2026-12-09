package messaging

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	workspaceImportTimeout  = 5 * time.Minute
	workspaceMaxImportFiles = 5000
	workspaceMaxImportBytes = 100 << 20
)

// normalizeGitHubRepo accepts a public github.com repository URL and returns
// its canonical clone URL plus the repository name.
func normalizeGitHubRepo(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("缺少 GitHub 链接")
	}
	lower := strings.ToLower(raw)
	if !strings.Contains(lower, "://") {
		if strings.HasPrefix(lower, "github.com/") {
			raw = "https://" + raw
		} else {
			return "", "", fmt.Errorf("只支持 github.com 的公开仓库链接")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("链接格式不对")
	}
	if strings.ToLower(u.Scheme) != "https" || strings.ToLower(u.Host) != "github.com" {
		return "", "", fmt.Errorf("只支持 https://github.com/owner/repo")
	}
	if u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", fmt.Errorf("链接里不要带账号、端口、参数或锚点")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("链接要是 https://github.com/owner/repo")
	}
	owner := parts[0]
	repo := strings.TrimSuffix(parts[1], ".git")
	if !validGitHubPart(owner) || !validGitHubPart(repo) {
		return "", "", fmt.Errorf("仓库名不合法")
	}
	if repo == "" {
		return "", "", fmt.Errorf("链接里没有仓库名")
	}
	return "https://github.com/" + owner + "/" + repo, repo, nil
}

func validGitHubPart(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func cloneGitHubRepository(ctx context.Context, repoURL, target, username string) (int, int64, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return 0, 0, fmt.Errorf("服务器没有安装 git")
	}
	cloneCtx, cancel := context.WithTimeout(ctx, workspaceImportTimeout)
	defer cancel()
	cmd := exec.CommandContext(cloneCtx, git, "clone", "--depth", "1", "--filter=blob:none", "--single-branch", "--", repoURL, target)
	cmd.Dir = filepath.Dir(target)
	if strings.TrimSpace(username) != "" {
		if err := configureWorkspaceCommand(cmd, username); err != nil {
			return 0, 0, fmt.Errorf("配置仓库导入权限失败：%w", err)
		}
	} else {
		cmd.Env = importProcessEnv()
	}
	cmd.Env = gitImportEnv(cmd.Env, repoURL)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		return 0, 0, err
	}
	var exceeded atomic.Bool
	done := make(chan struct{})
	safego.SafeGoLoop("workspace_import:cloneGitHubRepository", func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-cloneCtx.Done():
				return
			case <-ticker.C:
				if size := directorySize(target); size > workspaceMaxImportBytes {
					exceeded.Store(true)
					if cmd.Cancel != nil {
						_ = cmd.Cancel()
					} else if cmd.Process != nil {
						_ = cmd.Process.Kill()
					}
					return
				}
			}
		}
	})
	err = cmd.Wait()
	close(done)
	if exceeded.Load() {
		return 0, 0, fmt.Errorf("克隆内容超过 %d MB，已中止", workspaceMaxImportBytes>>20)
	}
	if err != nil {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		if cloneCtx.Err() != nil {
			return 0, 0, fmt.Errorf("克隆超时（%s）", workspaceImportTimeout)
		}
		detail := lastNonEmptyLine(output.String())
		if detail == "" {
			detail = err.Error()
		}
		return 0, 0, fmt.Errorf("%s", truncate(detail, 300))
	}
	if size := directorySize(target); size > workspaceMaxImportBytes {
		return 0, 0, fmt.Errorf("克隆内容超过 %d MB", workspaceMaxImportBytes>>20)
	}
	return workspaceTreeStats(target)
}

func importProcessEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "COMSPEC", "PATHEXT", "TMP", "TEMP"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	env = append(env, "HOME="+os.TempDir(), "TMPDIR="+os.TempDir())
	return env
}

func gitImportEnv(base []string, repoURL string) []string {
	env := append([]string{}, base...)
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_PAGER=cat",
		"NO_COLOR=1",
		"GIT_LFS_SKIP_SMUDGE=1",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.hooksPath",
		"GIT_CONFIG_VALUE_0="+os.DevNull,
	)
	token := strings.TrimSpace(os.Getenv("WECLAW_GITHUB_TOKEN"))
	if token != "" && strings.HasPrefix(repoURL, "https://github.com/") {
		env = append(env,
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_1=http.https://github.com/.extraheader",
			"GIT_CONFIG_VALUE_1=Authorization: Bearer "+token,
		)
	}
	return env
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

func extractZipArchive(ctx context.Context, archivePath, dest string, limit int64) (int, int64, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return 0, 0, fmt.Errorf("不是有效的 zip：%w", err)
	}
	defer zr.Close()
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return 0, 0, err
	}
	rootHandle, err := os.OpenRoot(dest)
	if err != nil {
		return 0, 0, err
	}
	defer rootHandle.Close()
	var total int64
	files := 0
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		if hasDotDotSegment(name) || strings.HasPrefix(name, "/") || filepath.IsAbs(name) || filepath.VolumeName(name) != "" {
			return 0, 0, fmt.Errorf("压缩包里有不安全路径：%s", f.Name)
		}
		clean := path.Clean(name)
		if clean == "." || clean == "" {
			continue
		}
		if skipImportPath(clean) {
			continue
		}
		if !validImportPath(clean) {
			return 0, 0, fmt.Errorf("压缩包里有不支持的路径：%s", f.Name)
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return 0, 0, fmt.Errorf("压缩包里不允许符号链接：%s", f.Name)
		}
		if !mode.IsRegular() {
			return 0, 0, fmt.Errorf("压缩包里有特殊文件：%s", f.Name)
		}
		files++
		if files > workspaceMaxImportFiles {
			return 0, 0, fmt.Errorf("文件数量超过 %d", workspaceMaxImportFiles)
		}
		rel := filepath.FromSlash(clean)
		if err := rootHandle.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			return 0, 0, err
		}
		rc, err := f.Open()
		if err != nil {
			return 0, 0, err
		}
		out, err := rootHandle.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			rc.Close()
			return 0, 0, err
		}
		limited := &io.LimitedReader{R: rc, N: limit - total + 1}
		n, copyErr := io.Copy(out, limited)
		if copyErr == nil && mode&0o111 != 0 {
			copyErr = out.Chmod(0o755)
		}
		closeErr := out.Close()
		rc.Close()
		if copyErr != nil {
			return 0, 0, copyErr
		}
		if closeErr != nil {
			return 0, 0, closeErr
		}
		total += n
		if total > limit {
			return 0, 0, fmt.Errorf("解压后超过 %d MB", limit>>20)
		}
	}
	if files == 0 {
		return 0, 0, fmt.Errorf("压缩包里没有文件")
	}
	log.Printf("[workspace] extracted %s to %s (%d files, %d bytes)", filepath.Base(archivePath), dest, files, total)
	return files, total, nil
}

func hasDotDotSegment(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func skipImportPath(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if part == ".git" || part == "__MACOSX" {
			return true
		}
	}
	return false
}

func validImportPath(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// flattenSingleDirectory turns a GitHub-style archive's single top-level folder
// into the workspace root.
func flattenSingleDirectory(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return nil
	}
	inner := filepath.Join(root, entries[0].Name())
	children, err := os.ReadDir(inner)
	if err != nil {
		return err
	}
	for _, child := range children {
		from := filepath.Join(inner, child.Name())
		to := filepath.Join(root, child.Name())
		if _, err := os.Lstat(to); err == nil {
			return fmt.Errorf("顶层目录里有重名文件：%s", child.Name())
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
	}
	return os.Remove(inner)
}

func rejectWorkspaceSymlinks(root string) error {
	return filepath.WalkDir(root, func(p string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			rel, _ := filepath.Rel(root, p)
			return fmt.Errorf("不允许符号链接：%s", filepath.ToSlash(rel))
		}
		return nil
	})
}

func workspaceTreeStats(root string) (int, int64, error) {
	files := 0
	var total int64
	err := filepath.WalkDir(root, func(p string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if p != root && entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files++
		total += info.Size()
		return nil
	})
	return files, total, err
}

func (h *Handler) latestZipUpload(userID string) (pendingIncomingFile, bool) {
	if p, ok := h.currentPendingIncomingFile(userID); ok && strings.EqualFold(filepath.Ext(p.Name), ".zip") {
		return p, true
	}
	return h.findRecentIncomingFileWithExt(userID, ".zip")
}
