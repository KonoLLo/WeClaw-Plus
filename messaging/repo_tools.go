package messaging

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fastclaw-ai/weclaw/agent"
)

type vibeRepoHandler struct {
	manager *VibeManager
	task    *vibeTask
	userID  string
	root    string
}

func newVibeRepoHandler(manager *VibeManager, task *vibeTask, userID, root string) agent.RepoToolHandler {
	return &vibeRepoHandler{manager: manager, task: task, userID: userID, root: root}
}

func (h *vibeRepoHandler) WorkspaceImport(ctx context.Context, source, archivePath string) (string, error) {
	source = strings.TrimSpace(source)
	archivePath = strings.TrimSpace(archivePath)
	if source == "" && archivePath == "" && h.manager.latestZip != nil {
		archivePath, _, _ = h.manager.latestZip(h.userID)
	}
	if source == "" && archivePath == "" {
		return "", fmt.Errorf("请提供公开 GitHub 仓库地址，或先上传 ZIP")
	}
	if source == "" && !isAllowedAttachmentPath(archivePath, []string{DefaultAttachmentWorkspace(), h.root}) {
		return "", fmt.Errorf("ZIP 路径不在允许的附件目录内")
	}

	target, err := nextRepoImportDir(h.root)
	if err != nil {
		return "", err
	}
	stagingBase, cleanupStaging, err := h.manager.importStagingBase()
	if err != nil {
		return "", err
	}
	defer cleanupStaging()
	tempRoot, err := os.MkdirTemp(stagingBase, "job-")
	if err != nil {
		return "", fmt.Errorf("创建导入临时目录失败：%w", err)
	}
	defer os.RemoveAll(tempRoot)
	staging := filepath.Join(tempRoot, "repo")

	var files int
	var size int64
	if source != "" {
		repoURL, _, err := normalizeGitHubRepo(source)
		if err != nil {
			return "", err
		}
		files, size, err = cloneGitHubRepository(ctx, repoURL, staging, "")
		if err != nil {
			return "", fmt.Errorf("克隆仓库失败：%w", err)
		}
	} else {
		if !strings.EqualFold(filepath.Ext(archivePath), ".zip") {
			return "", fmt.Errorf("只能导入 ZIP 压缩包")
		}
		files, size, err = extractZipArchive(ctx, archivePath, staging, workspaceMaxImportBytes)
		if err != nil {
			return "", fmt.Errorf("解压 ZIP 失败：%w", err)
		}
		if err := flattenSingleDirectory(staging); err != nil {
			return "", fmt.Errorf("整理导入目录失败：%w", err)
		}
	}
	if err := rejectWorkspaceSymlinks(staging); err != nil {
		return "", err
	}
	files, size, err = workspaceTreeStats(staging)
	if err != nil {
		return "", err
	}
	if files == 0 || files > workspaceMaxImportFiles || size > workspaceMaxImportBytes {
		return "", fmt.Errorf("导入内容为空或超过文件数量/大小限制")
	}
	quarantined, err := scanAndQuarantineSecrets(staging, h.userID)
	if err != nil {
		return "", fmt.Errorf("凭据扫描失败：%w", err)
	}
	if err := buildRepoIndex(staging); err != nil {
		return "", fmt.Errorf("建立仓库索引失败：%w", err)
	}
	if err := chownWorkspacePath(staging, h.manager.shellUserFor(h.userID)); err != nil {
		return "", fmt.Errorf("设置导入仓库权限失败：%w", err)
	}
	if err := os.Rename(staging, target); err != nil {
		return "", fmt.Errorf("保存导入仓库失败：%w", err)
	}
	rel, _ := filepath.Rel(h.root, target)
	note := ""
	if len(quarantined) > 0 {
		note = fmt.Sprintf("\n已隔离疑似凭据文件 %d 个：%s", len(quarantined), strings.Join(quarantined, "、"))
	}
	return fmt.Sprintf("导入完成：%s\n文件数：%d\n大小：%s%s\n后续请用 repo_tree/repo_search/repo_read 分析。", filepath.ToSlash(rel), files, humanSize(size), note), nil
}

func (m *VibeManager) importStagingBase() (string, func(), error) {
	if m == nil || strings.TrimSpace(m.cfg.Root) == "" {
		dir, err := os.MkdirTemp("", "weclaw-repo-import-")
		if err != nil {
			return "", nil, err
		}
		return dir, func() { _ = os.RemoveAll(dir) }, nil
	}
	base := filepath.Join(m.cfg.Root, ".weclaw-imports")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", nil, fmt.Errorf("创建导入暂存目录失败：%w", err)
	}
	info, err := os.Lstat(base)
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", nil, fmt.Errorf("导入暂存目录不是普通目录")
	}
	if err := os.Chmod(base, 0o700); err != nil {
		return "", nil, err
	}
	return base, func() {}, nil
}

func nextRepoImportDir(root string) (string, error) {
	for i := 0; i < 100; i++ {
		name := "source"
		if i > 0 {
			name = fmt.Sprintf("source-%d", i+1)
		}
		candidate := filepath.Join(root, name)
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("导入目录过多")
}

func (h *vibeRepoHandler) RepoTree(ctx context.Context, rawPath string, depth int) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		rawPath = "."
	}
	root, err := resolveWorkspacePath(h.root, rawPath)
	if err != nil {
		return "", err
	}
	if depth <= 0 {
		depth = 3
	}
	if depth > 5 {
		depth = 5
	}
	var lines []string
	count := 0
	var walk func(string, int)
	walk = func(dir string, level int) {
		if count >= 200 || ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if count >= 200 {
				return
			}
			if entry.IsDir() && skipPackDir(entry.Name()) {
				continue
			}
			prefix := strings.Repeat("  ", level)
			if entry.IsDir() {
				lines = append(lines, prefix+entry.Name()+"/")
				count++
				if level < depth-1 {
					walk(filepath.Join(dir, entry.Name()), level+1)
				}
				continue
			}
			if isInternalRepoFile(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			lines = append(lines, fmt.Sprintf("%s%s (%s)", prefix, entry.Name(), humanSize(info.Size())))
			count++
		}
	}
	walk(root, 0)
	if len(lines) == 0 {
		return "目录为空。", nil
	}
	return fmt.Sprintf("目录：%s\n%s", filepath.ToSlash(rawPath), strings.Join(lines, "\n")), nil
}

func (h *vibeRepoHandler) RepoSearch(ctx context.Context, rawPath, query string, maxResults int) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		rawPath = "."
	}
	root, err := resolveWorkspacePath(h.root, rawPath)
	if err != nil {
		return "", err
	}
	if maxResults <= 0 {
		maxResults = 30
	}
	if maxResults > 100 {
		maxResults = 100
	}
	if output, ok := searchRepoIndex(root, query, maxResults); ok {
		return output, nil
	}
	if root == h.root {
		if output, ok := searchRepoIndex(filepath.Join(root, "source"), query, maxResults); ok {
			return output, nil
		}
	}
	if output, err := searchWithRipgrep(ctx, root, query, maxResults); err == nil {
		return output, nil
	}
	return searchWithGo(ctx, h.root, root, query, maxResults)
}

func searchWithRipgrep(ctx context.Context, root, query string, maxResults int) (string, error) {
	rg, err := exec.LookPath("rg")
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, rg, "--line-number", "--no-heading", "--color", "never", "--glob", "!.weclaw-index.json", "--max-count", fmt.Sprint(maxResults), "--", query, root)
	output, err := cmd.CombinedOutput()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return "没有找到匹配内容。", nil
		}
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) > maxResults {
		lines = lines[:maxResults]
	}
	return strings.Join(lines, "\n"), nil
}

func searchWithGo(ctx context.Context, base, root, query string, maxResults int) (string, error) {
	query = strings.ToLower(query)
	var matches []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() {
			if skipPackDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if isInternalRepoFile(entry.Name()) {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return nil
		}
		file, err := os.Open(path)
		if err != nil {
			return nil
		}
		scanner := bufio.NewScanner(file)
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := scanner.Text()
			if strings.Contains(strings.ToLower(line), query) {
				rel, _ := filepath.Rel(base, path)
				value := line
				if len([]rune(value)) > 240 {
					value = string([]rune(value)[:240]) + "…"
				}
				matches = append(matches, fmt.Sprintf("%s:%d:%s", filepath.ToSlash(rel), lineNo, value))
				if len(matches) >= maxResults {
					return errStopSearch
				}
			}
		}
		return nil
	})
	if err != nil && err != errStopSearch {
		return "", err
	}
	if len(matches) == 0 {
		return "没有找到匹配内容。", nil
	}
	return strings.Join(matches, "\n"), nil
}

var errStopSearch = fmt.Errorf("达到搜索结果上限")

func (h *vibeRepoHandler) RepoRead(ctx context.Context, rawPath string, startLine, endLine int) (string, error) {
	path, err := resolveWorkspacePath(h.root, rawPath)
	if err != nil {
		return "", err
	}
	if isInternalRepoFile(filepath.Base(path)) {
		return "", fmt.Errorf("内部索引文件不可读取")
	}
	rel, err := filepath.Rel(h.root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径不在项目目录中")
	}
	rootHandle, err := os.OpenRoot(h.root)
	if err != nil {
		return "", err
	}
	defer rootHandle.Close()
	file, err := rootHandle.Open(rel)
	if err != nil {
		return "", fmt.Errorf("文件不存在或无法安全打开")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("文件不存在或不是普通文件")
	}
	if info.Size() > 2<<20 {
		return "", fmt.Errorf("文件超过 2MB，请使用 repo_search 定位片段")
	}
	if startLine <= 0 {
		startLine = 1
	}
	if endLine <= 0 {
		endLine = startLine + 199
	}
	if endLine < startLine {
		return "", fmt.Errorf("结束行不能小于起始行")
	}
	if endLine-startLine > 999 {
		endLine = startLine + 999
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	var lines []string
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		if lineNo >= startLine && lineNo <= endLine {
			lines = append(lines, fmt.Sprintf("%d: %s", lineNo, scanner.Text()))
		}
		if lineNo >= endLine {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("请求的行段超出文件范围")
	}
	return fmt.Sprintf("文件：%s\n行段：%d-%d（总行数至少 %d）\n%s", filepath.ToSlash(rawPath), startLine, endLine, lineNo, strings.Join(lines, "\n")), nil
}

func (h *vibeRepoHandler) TestRun(ctx context.Context, command string) (string, error) {
	command = strings.TrimSpace(command)
	if !isSafeVibeCommand(command) {
		return "", fmt.Errorf("命令不在测试白名单内：%s", command)
	}
	shell := agent.NewServerShell(0, 0, h.manager.shellUserFor(h.userID))
	shell.WorkDir = h.root
	if err := shell.Validate(); err != nil {
		return "", err
	}
	out, err := shell.RunFor(ctx, h.userID, command)
	if err != nil {
		if strings.TrimSpace(out) == "" {
			return "", err
		}
		return "", fmt.Errorf("%s\n%w", out, err)
	}
	return out, nil
}

func (h *vibeRepoHandler) FileWrite(ctx context.Context, rawPath, content string) (string, error) {
	if len([]byte(content)) > 1<<20 {
		return "", fmt.Errorf("单次写入内容不能超过 1MB")
	}
	path, err := resolveWorkspacePath(h.root, rawPath)
	if err != nil {
		return "", err
	}
	if isGitMetadataTarget(h.root, path) {
		return "", fmt.Errorf("不允许写入 .git 元数据")
	}
	shell := agent.NewServerShell(0, 0, h.manager.shellUserFor(h.userID))
	shell.WorkDir = h.root
	if err := shell.Validate(); err != nil {
		return "", err
	}
	checkpointID, err := h.manager.checkpoint(ctx, h.userID, h.root, shell)
	if err != nil {
		return "", fmt.Errorf("写入前检查点失败：%w", err)
	}
	h.task.mu.Lock()
	h.task.meta.CheckpointID = checkpointID
	h.task.mu.Unlock()
	if err := writeWorkspaceFile(h.root, path, []byte(content), shell.User, 0o644); err != nil {
		return "", err
	}
	h.task.mu.Lock()
	h.task.meta.ModifiedFiles = appendUniqueString(h.task.meta.ModifiedFiles, filepath.ToSlash(rawPath))
	h.task.mu.Unlock()
	h.manager.saveMeta(h.task)
	return fmt.Sprintf("已写入：%s（%d 字节）", filepath.ToSlash(rawPath), len(content)), nil
}

func appendUniqueString(items []string, value string) []string {
	for _, item := range items {
		if item == value {
			return items
		}
	}
	return append(items, value)
}
