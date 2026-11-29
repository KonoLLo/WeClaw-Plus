package retention

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// CleanupTree removes files and directory entries whose modification time is older
// than maxAge. Directories are removed as entries, including their contents; recent
// directories are traversed to clean old children. Symbolic links are never followed:
// an expired link is unlinked, while its target is untouched. Root itself is never
// removed. The returned count is the number of successfully removed entries selected
// by the walk (a removed directory counts as one). Errors are joined and cleanup of
// independent entries continues.
func CleanupTree(root string, maxAge time.Duration) (int, error) {
	return cleanupTreeAt(root, maxAge, time.Now())
}

func cleanupTreeAt(root string, maxAge time.Duration, now time.Time) (int, error) {
	if maxAge < 0 {
		return 0, errors.New("retention: maxAge must not be negative")
	}
	cleanRoot := filepath.Clean(root)
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, fmt.Errorf("retention: inspect root %q: %w", root, err)
	}
	deleted := 0
	var errs []error
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, fmt.Errorf("retention: walk %q: %w", path, err))
			return nil
		}
		if filepath.Clean(path) == cleanRoot {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, fmt.Errorf("retention: inspect %q: %w", path, err))
			return nil
		}
		if now.Sub(info.ModTime()) <= maxAge {
			return nil
		}

		switch {
		case info.IsDir():
			if err := os.RemoveAll(path); err != nil {
				errs = append(errs, fmt.Errorf("retention: remove directory %q: %w", path, err))
				return nil
			}
			deleted++
			return filepath.SkipDir
		case info.Mode().IsRegular(), info.Mode()&os.ModeSymlink != 0:
			removeErr := os.Remove(path)
			if removeErr != nil && !os.IsNotExist(removeErr) {
				errs = append(errs, fmt.Errorf("retention: remove %q: %w", path, removeErr))
				return nil
			}
			if removeErr == nil {
				deleted++
			}
		}
		return nil
	})
	if walkErr != nil {
		errs = append(errs, fmt.Errorf("retention: walk tree %q: %w", root, walkErr))
	}
	return deleted, errors.Join(errs...)
}
