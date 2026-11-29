package retention

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"
)

const (
	// ArchiveMaxSize rotates ARCHIVE before an append when the current file is larger
	// than 10 MiB. Exactly 10 MiB does not rotate until the following append.
	ArchiveMaxSize int64 = 10 << 20
)

// Serialize read-modify-write operations so concurrent callers cannot lose appends.
var archiveMu sync.Mutex

// AppendArchive appends text to path as UTF-8 using a synced temporary file and an
// atomic same-directory rename. If the current file is larger than 10 MiB, it is
// renamed to path.1 (replacing the single retained history file) before the new
// current file is published. The operation is safe for concurrent callers.
func AppendArchive(path string, text string) error {
	return appendArchive(path, text, ArchiveMaxSize)
}

func appendArchive(path string, text string, maxSize int64) error {
	if path == "" {
		return errors.New("retention: archive path is empty")
	}
	if maxSize <= 0 {
		return errors.New("retention: archive maxSize must be positive")
	}
	if !utf8.ValidString(text) {
		return errors.New("retention: archive text is not valid UTF-8")
	}

	archiveMu.Lock()
	defer archiveMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("retention: create archive directory: %w", err)
	}
	data, mode, err := readArchive(path)
	if err != nil {
		return err
	}
	if !utf8.Valid(data) {
		return fmt.Errorf("retention: archive %q is not valid UTF-8", path)
	}
	rotate := int64(len(data)) > maxSize
	if rotate {
		data = []byte(text)
	} else {
		data = append(data, text...)
	}

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".weclaw-archive-*")
	if err != nil {
		return fmt.Errorf("retention: create archive temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("retention: set archive permissions: %w", err)
	}
	n, err := tmp.Write(data)
	if err != nil {
		_ = tmp.Close()
		return fmt.Errorf("retention: write archive temporary file: %w", err)
	}
	if n != len(data) {
		_ = tmp.Close()
		return fmt.Errorf("retention: write archive temporary file: %w", io.ErrShortWrite)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("retention: sync archive temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("retention: close archive temporary file: %w", err)
	}

	if !rotate {
		if err := os.Rename(tmpPath, path); err != nil {
			return fmt.Errorf("retention: publish archive %q: %w", path, err)
		}
		return nil
	}

	history := path + ".1"
	if err := os.Rename(path, history); err != nil {
		return fmt.Errorf("retention: rotate archive %q to %q: %w", path, history, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		rollbackErr := os.Rename(history, path)
		if rollbackErr != nil {
			return fmt.Errorf("retention: publish archive %q: %w (rollback failed: %v)", path, err, rollbackErr)
		}
		return fmt.Errorf("retention: publish archive %q: %w", path, err)
	}
	return nil
}

func readArchive(path string) ([]byte, os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0o600, nil
		}
		return nil, 0, fmt.Errorf("retention: inspect archive %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("retention: archive %q is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("retention: read archive %q: %w", path, err)
	}
	return data, info.Mode().Perm(), nil
}
