package messaging

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var supportedAttachmentExts = []string{
	".pdf", ".doc", ".docx", ".docm", ".xls", ".xlsx", ".xlsm", ".ppt", ".pptx",
	".zip", ".txt", ".csv",
	".png", ".jpg", ".jpeg", ".gif", ".webp",
	".mp4", ".mov",
}

func DefaultAttachmentWorkspace() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Clean(os.TempDir())
	}
	return filepath.Join(home, ".weclaw", "workspace")
}

// stripAttachmentPathLines removes standalone lines that echo inbound
// attachment paths. The model must never turn a user's own upload into a
// reply attachment.
func stripAttachmentPathLines(text string, paths []string) string {
	if len(paths) == 0 {
		return text
	}
	blocked := make(map[string]struct{}, len(paths)*2)
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		blocked[path] = struct{}{}
		blocked[filepath.Base(path)] = struct{}{}
	}
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if _, ok := blocked[strings.TrimSpace(line)]; ok {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func extractLocalAttachmentPaths(text string) []string {
	var paths []string
	seen := make(map[string]struct{})

	for _, line := range strings.Split(text, "\n") {
		candidate := strings.TrimSpace(line)
		if candidate == "" || !filepath.IsAbs(candidate) {
			continue
		}
		if !isSupportedAttachmentPath(candidate) {
			continue
		}
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		paths = append(paths, candidate)
	}

	return paths
}

func isAllowedAttachmentPath(path string, allowedRoots []string) bool {
	cleanPath, err := canonicalizePath(path, true)
	if err != nil {
		return false
	}

	for _, root := range allowedRoots {
		if root == "" {
			continue
		}
		cleanRoot, err := canonicalizePath(root, false)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(cleanRoot, cleanPath)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
			return true
		}
	}

	return false
}

// openAttachmentWithinRoots opens path only if it resolves inside one of roots.
// os.Root resolves the file relative to an already-open root directory, so a
// symlink swapped between the path check and the open cannot escape.
func openAttachmentWithinRoots(path string, roots []string) (*os.File, os.FileInfo, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(absRoot, absPath)
		if err != nil || rel == "." || filepath.IsAbs(rel) ||
			rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			continue
		}
		rootHandle, err := os.OpenRoot(absRoot)
		if err != nil {
			continue
		}
		file, err := rootHandle.Open(rel)
		rootHandle.Close()
		if err != nil {
			continue
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			file.Close()
			continue
		}
		return file, info, nil
	}
	return nil, nil, fmt.Errorf("附件不在允许的目录中")
}

func rewriteReplyWithAttachmentResults(reply string, sentPaths, failedPaths []string) string {
	// Models often shorten the absolute path to just the file name, so a line
	// matching either form is dropped from the visible reply.
	sent := make(map[string]struct{}, len(sentPaths)*2)
	for _, path := range sentPaths {
		sent[strings.TrimSpace(path)] = struct{}{}
		sent[filepath.Base(path)] = struct{}{}
	}

	lines := strings.Split(reply, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if _, ok := sent[strings.TrimSpace(line)]; ok {
			continue
		}
		kept = append(kept, line)
	}
	rewritten := strings.Join(kept, "\n")
	for strings.Contains(rewritten, "\n\n\n") {
		rewritten = strings.ReplaceAll(rewritten, "\n\n\n", "\n\n")
	}
	rewritten = strings.TrimSpace(rewritten)

	var failureLines []string
	seenFailures := make(map[string]struct{})
	for _, path := range failedPaths {
		if _, ok := seenFailures[path]; ok {
			continue
		}
		seenFailures[path] = struct{}{}
		failureLines = append(failureLines, "附件发送失败："+filepath.Base(path))
	}
	if len(failureLines) > 0 {
		if rewritten == "" {
			return strings.Join(failureLines, "\n")
		}
		rewritten += "\n" + strings.Join(failureLines, "\n")
	}
	// The model's own wording is kept; a confirmation line is only used when it
	// said nothing besides the path.
	if rewritten == "" && len(sentPaths) > 0 {
		return "已发送附件：" + filepath.Base(sentPaths[0])
	}
	return rewritten
}

func isSupportedAttachmentPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return slices.Contains(supportedAttachmentExts, ext)
}

func canonicalizePath(path string, mustExist bool) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if realPath, err := filepath.EvalSymlinks(absPath); err == nil {
		return filepath.Clean(realPath), nil
	} else if mustExist {
		return "", err
	}
	return filepath.Clean(absPath), nil
}
