package messaging

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func checkpointRestoreRoot(root string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("解析工作区路径失败：%w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || filepath.Dir(root) == root {
		return "", fmt.Errorf("检查点目标不是可替换的工作目录")
	}
	return root, nil
}

// replaceCheckpointDirectory only uses sibling renames. Once root has been
// renamed, every failure rolls it back; the backup is never removed unless the
// replacement was installed successfully.
func replaceCheckpointDirectory(root, stage string, preserveGit bool, rename func(string, string) error) error {
	backup := stage + "-backup"
	if err := rename(root, backup); err != nil {
		return fmt.Errorf("备份检查点目标失败：%w", err)
	}
	gitMoved := false
	rollback := func(cause error) error {
		if gitMoved {
			if err := rename(filepath.Join(stage, ".git"), filepath.Join(backup, ".git")); err != nil {
				return fmt.Errorf("%w；回滚失败，原工作区保留在 %s：%v", cause, backup, err)
			}
			gitMoved = false
		}
		if err := rename(backup, root); err != nil {
			return fmt.Errorf("%w；回滚失败，原工作区保留在 %s：%v", cause, backup, err)
		}
		return cause
	}
	if preserveGit {
		if err := os.RemoveAll(filepath.Join(stage, ".git")); err != nil {
			return rollback(err)
		}
		if err := rename(filepath.Join(backup, ".git"), filepath.Join(stage, ".git")); err != nil {
			return rollback(err)
		}
		gitMoved = true
	}
	if err := rename(stage, root); err != nil {
		return rollback(err)
	}
	gitMoved = false
	// Cleanup failure must not turn a committed restore into a reported
	// failure. Leave the sibling backup for manual recovery instead.
	if err := os.RemoveAll(backup); err != nil {
		log.Printf("[checkpoint] restore completed but backup cleanup failed for %s: %v", backup, err)
	}
	return nil
}

type checkpointDirMode struct {
	name string
	mode os.FileMode
	time time.Time
}

func restoreWorkspaceZipAtomic(root, snapshot, username string) error {
	realRoot, err := checkpointRestoreRoot(root)
	if err != nil {
		return err
	}
	root = realRoot
	file, err := zip.OpenReader(snapshot)
	if err != nil {
		return fmt.Errorf("打开快照失败：%w", err)
	}
	defer file.Close()
	if err := validateCheckpointZip(root, file.File); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(root), ".weclaw-zip-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := extractCheckpointZip(root, file.File, stage, username); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := copyCheckpointExtras(root, stage, false); err != nil {
		return err
	}
	if err := chownWorkspacePath(stage, username); err != nil {
		return err
	}
	return replaceCheckpointDirectory(root, stage, false, os.Rename)
}

func extractCheckpointZip(root string, items []*zip.File, stage, username string) (retErr error) {
	rootHandle, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer rootHandle.Close()
	var dirs []checkpointDirMode
	for _, item := range items {
		name := filepath.Clean(filepath.FromSlash(item.Name))
		if item.FileInfo().IsDir() {
			if err := ensureWorkspaceDirectory(rootHandle, name, username); err != nil {
				return err
			}
			dirs = append(dirs, checkpointDirMode{name, item.Mode().Perm(), item.Modified})
			continue
		}
		if err := extractCheckpointFile(rootHandle, item, username); err != nil {
			return err
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := rootHandle.Chmod(dirs[i].name, dirs[i].mode); err != nil {
			return err
		}
		if !dirs[i].time.IsZero() {
			if err := rootHandle.Chtimes(dirs[i].name, dirs[i].time, dirs[i].time); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateCheckpointZip(root string, items []*zip.File) error {
	if len(items) > checkpointMaxFiles {
		return fmt.Errorf("快照文件超过 %d 个", checkpointMaxFiles)
	}
	var total uint64
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		name := filepath.Clean(filepath.FromSlash(item.Name))
		if item.Name == "" || strings.Contains(item.Name, `\`) || name == "." || !filepath.IsLocal(name) {
			return fmt.Errorf("快照包含不安全路径")
		}
		if seen[name] {
			return fmt.Errorf("快照包含重复路径")
		}
		seen[name] = true
		if item.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("快照包含软链接，已拒绝恢复")
		}
		if !item.FileInfo().IsDir() && !item.Mode().IsRegular() {
			return fmt.Errorf("快照包含非普通文件，已拒绝恢复")
		}
		total += item.UncompressedSize64
		if total > uint64(checkpointMaxBytes) {
			return fmt.Errorf("快照超过 %dMB", checkpointMaxBytes>>20)
		}
		if err := rejectCheckpointSymlinkParents(root, name); err != nil {
			return err
		}
	}
	return nil
}

func rejectCheckpointSymlinkParents(root, name string) error {
	handle, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer handle.Close()
	for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
		info, err := handle.Lstat(parent)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("快照目标父路径不是普通目录")
		}
	}
	return nil
}

func extractCheckpointFile(root *os.Root, item *zip.File, username string) (retErr error) {
	in, err := item.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	mode := item.Mode().Perm()
	if mode == 0 {
		mode = 0o600
	}
	out, err := openWorkspaceWriteFile(root, filepath.Clean(filepath.FromSlash(item.Name)), username, mode)
	if err != nil {
		return err
	}
	defer func() {
		if err := out.Close(); retErr == nil {
			retErr = err
		}
	}()
	if _, err := io.Copy(out, io.LimitReader(in, checkpointMaxBytes+1)); err != nil {
		return err
	}
	if err := out.Chmod(mode); err != nil {
		return err
	}
	if !item.Modified.IsZero() {
		return root.Chtimes(filepath.Clean(filepath.FromSlash(item.Name)), item.Modified, item.Modified)
	}
	return nil
}

// copyCheckpointExtras overlays only paths absent from the snapshot. This keeps
// the previous restore semantics for untracked files without weakening the
// all-or-nothing directory swap. No source file is modified or hardlinked.
func copyCheckpointExtras(source, destination string, skipGit bool) (retErr error) {
	src, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer dst.Close()
	var dirs []checkpointDirMode
	retErr = filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.Clean(rel)
		if skipGit && (rel == ".git" || strings.HasPrefix(rel, ".git"+string(os.PathSeparator))) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if _, err := dst.Lstat(rel); err == nil {
			return nil // Snapshot wins, but descend into directories for extras.
		} else if !os.IsNotExist(err) {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			if err := dst.Mkdir(rel, info.Mode().Perm()); err != nil {
				return err
			}
			dirs = append(dirs, checkpointDirMode{rel, info.Mode().Perm(), info.ModTime()})
		case info.Mode()&os.ModeSymlink != 0:
			target, err := src.Readlink(rel)
			if err != nil {
				return err
			}
			return dst.Symlink(target, rel)
		case info.Mode().IsRegular():
			if err := copyCheckpointExtraFile(src, dst, rel, info); err != nil {
				return err
			}
		default:
			return fmt.Errorf("工作区包含不支持的文件：%s", rel)
		}
		return nil
	})
	if retErr != nil {
		return retErr
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := dst.Chmod(dirs[i].name, dirs[i].mode); err != nil {
			return err
		}
		if err := dst.Chtimes(dirs[i].name, dirs[i].time, dirs[i].time); err != nil {
			return err
		}
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := os.Chmod(destination, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(destination, info.ModTime(), info.ModTime())
}

func copyCheckpointExtraFile(src, dst *os.Root, rel string, info os.FileInfo) (retErr error) {
	in, err := src.Open(rel)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dst.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer func() {
		if err := out.Close(); retErr == nil {
			retErr = err
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	return dst.Chtimes(rel, info.ModTime(), info.ModTime())
}
