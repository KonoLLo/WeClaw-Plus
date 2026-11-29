package messaging

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isAbsoluteWorkspacePath(raw string) bool {
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\`) {
		return true
	}
	return len(raw) >= 2 && raw[1] == ':' && ((raw[0] >= 'A' && raw[0] <= 'Z') || (raw[0] >= 'a' && raw[0] <= 'z'))
}

func resolveWorkspacePath(root, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("路径为空")
	}
	if strings.ContainsRune(raw, 0) || isAbsoluteWorkspacePath(raw) {
		return "", fmt.Errorf("路径必须是相对路径")
	}
	clean := filepath.Clean(raw)
	if clean == "." {
		return root, nil
	}
	candidate := filepath.Join(root, clean)
	if !isWithinRoot(root, candidate) {
		return "", fmt.Errorf("路径超出了工作区范围")
	}
	probe := candidate
	for {
		if _, err := os.Lstat(probe); err == nil {
			real, err := filepath.EvalSymlinks(probe)
			if err != nil {
				return "", err
			}
			if !isWithinRoot(root, real) {
				return "", fmt.Errorf("路径通过软链接跳出了工作区范围")
			}
			break
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	return candidate, nil
}

func prepareWorkspaceParent(root *os.Root, rel, username string) error {
	parent := filepath.Dir(rel)
	if parent == "." || parent == "" {
		return nil
	}
	current := ""
	for _, part := range strings.Split(parent, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		if err := root.Mkdir(current, 0o700); err != nil && !os.IsExist(err) {
			return err
		}
		info, err := root.Lstat(current)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("父路径不是普通目录")
		}
		dir, err := root.Open(current)
		if err != nil {
			return err
		}
		if strings.TrimSpace(username) != "" {
			err = chownWorkspaceFile(dir, username)
		}
		closeErr := dir.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func ensureWorkspaceDirectory(root *os.Root, rel, username string) error {
	if rel == "." || rel == "" {
		return nil
	}
	if err := prepareWorkspaceParent(root, rel, username); err != nil {
		return err
	}
	if err := root.Mkdir(rel, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := root.Lstat(rel)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("目标不是普通目录")
	}
	if strings.TrimSpace(username) == "" {
		return nil
	}
	dir, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	return chownWorkspaceFile(dir, username)
}

func openWorkspaceWriteFile(root *os.Root, rel, username string, mode os.FileMode) (*os.File, error) {
	if err := prepareWorkspaceParent(root, rel, username); err != nil {
		return nil, err
	}
	info, err := root.Lstat(rel)
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("目标是链接或非普通文件，已拒绝")
		}
		flags = os.O_WRONLY | os.O_TRUNC
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	file, err := root.OpenFile(rel, flags, mode)
	if err != nil {
		return nil, err
	}
	openedInfo, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !openedInfo.Mode().IsRegular() || (info != nil && !os.SameFile(info, openedInfo)) {
		file.Close()
		return nil, fmt.Errorf("文件在写入前发生变化，已拒绝")
	}
	if strings.TrimSpace(username) != "" {
		if err := chownWorkspaceFile(file, username); err != nil {
			file.Close()
			return nil, err
		}
	}
	return file, nil
}

func writeWorkspaceFile(root, target string, content []byte, username string, mode os.FileMode) error {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("文件路径越过工作区范围")
	}
	rootHandle, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer rootHandle.Close()
	file, err := openWorkspaceWriteFile(rootHandle, rel, username, mode)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(content)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func isGitMetadataTarget(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return true
	}
	return rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator))
}

// vibeSkipDirs are VCS, cache, dependency and build-output directories. One
// list serves scanning, packaging and the "real project files" check: separate
// copies are how build outputs (target/dist/build/obj) were missed and let an
// empty project pass verification.
var vibeSkipDirs = map[string]bool{
	".git": true, "node_modules": true, ".venv": true, "venv": true,
	"__pycache__": true, ".cache": true, "logs": true,
	"target": true, "dist": true, "build": true, "out": true, "obj": true,
	"bin": true, ".gradle": true, ".next": true, "vendor": true,
	"coverage": true, ".tox": true, ".pytest_cache": true, ".mypy_cache": true,
	".ruff_cache": true, "Pods": true, ".build": true, ".idea": true,
}

func isVibeSkipDir(name string) bool {
	return vibeSkipDirs[name]
}

func skipPackDir(name string) bool {
	return isVibeSkipDir(name)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
