package retention

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// LogMaxSize is the maximum size of a log file before the next write rotates it.
	LogMaxSize int64 = 20 << 20
	// LogBackups is the number of rotated log files retained in addition to the active file.
	LogBackups = 7
)

// RotateConfig customizes a RotateWriter. Zero values use the package defaults.
// Now is primarily useful for deterministic date handling; it must be safe to call
// concurrently. A writer is safe for concurrent use, but multiple writers for the
// same path require external coordination.
type RotateConfig struct {
	MaxSize    int64
	MaxBackups int
	Now        func() time.Time
}

// RotateWriter is a concurrency-safe io.Writer suitable for exec.Cmd.Stdout or
// exec.Cmd.Stderr. It rotates before a write that would exceed MaxSize, and on the
// first write of a new local date. Rotated files are named path.1 (newest) through
// path.MaxBackups (oldest). A single write larger than MaxSize is written intact to an
// empty file so that an unusually large log record is not lost. Write errors are
// returned directly; log.Logger ignores io.Writer errors and should not be used when
// error propagation is required.
type RotateWriter struct {
	mu sync.Mutex

	path       string
	maxSize    int64
	maxBackups int
	now        func() time.Time

	file    *os.File
	size    int64
	date    string
	closed  bool
	failure error
}

var _ io.Writer = (*RotateWriter)(nil)

// NewRotateWriter opens path for append, creating its parent directory if needed.
// At most one RotateConfig may be supplied.
func NewRotateWriter(path string, configs ...RotateConfig) (*RotateWriter, error) {
	if path == "" {
		return nil, errors.New("retention: log path is empty")
	}
	if len(configs) > 1 {
		return nil, errors.New("retention: at most one rotate config is allowed")
	}
	cfg := RotateConfig{}
	if len(configs) == 1 {
		cfg = configs[0]
	}
	if cfg.MaxSize <= 0 {
		cfg.MaxSize = LogMaxSize
	}
	if cfg.MaxBackups <= 0 {
		cfg.MaxBackups = LogBackups
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("retention: create log directory: %w", err)
	}
	w := &RotateWriter{
		path:       path,
		maxSize:    cfg.MaxSize,
		maxBackups: cfg.MaxBackups,
		now:        cfg.Now,
	}
	if err := w.openCurrentLocked(cfg.Now()); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotateWriter) openCurrentLocked(now time.Time) error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("retention: open log %q: %w", w.path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("retention: stat log %q: %w", w.path, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return fmt.Errorf("retention: log %q is not a regular file", w.path)
	}
	w.file = f
	w.size = info.Size()
	w.date = now.Format("20060102")
	return nil
}

// Write implements io.Writer. Rotation and write errors are returned to the caller;
// a failed rotation is sticky so subsequent writes cannot silently bypass retention.
func (w *RotateWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, os.ErrClosed
	}
	if w.failure != nil {
		return 0, w.failure
	}
	if len(p) == 0 {
		return 0, nil
	}

	now := w.now()
	date := now.Format("20060102")
	overSize := w.size > 0 && (w.size >= w.maxSize || int64(len(p)) > w.maxSize-w.size)
	if date != w.date || overSize {
		if err := w.rotateLocked(now); err != nil {
			w.failure = err
			return 0, err
		}
	}

	n, err := w.file.Write(p)
	w.size += int64(n)
	if err != nil {
		return n, fmt.Errorf("retention: write log %q: %w", w.path, err)
	}
	if n != len(p) {
		return n, fmt.Errorf("retention: write log %q: %w", w.path, io.ErrShortWrite)
	}
	return n, nil
}

func (w *RotateWriter) rotateLocked(now time.Time) error {
	if w.file != nil {
		f := w.file
		w.file = nil
		if err := f.Close(); err != nil {
			return fmt.Errorf("retention: close log before rotation: %w", err)
		}
	}
	if err := w.removeExtraBackupsLocked(); err != nil {
		return err
	}
	oldest := w.path + "." + strconv.Itoa(w.maxBackups)
	if err := os.Remove(oldest); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("retention: remove oldest log %q: %w", oldest, err)
	}
	for i := w.maxBackups - 1; i >= 1; i-- {
		src := w.path + "." + strconv.Itoa(i)
		dst := w.path + "." + strconv.Itoa(i+1)
		if err := os.Rename(src, dst); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("retention: rotate log %q to %q: %w", src, dst, err)
		}
	}
	first := w.path + ".1"
	if err := os.Rename(w.path, first); err != nil {
		return fmt.Errorf("retention: rotate log %q to %q: %w", w.path, first, err)
	}
	if err := w.openCurrentLocked(now); err != nil {
		return err
	}
	return nil
}

func (w *RotateWriter) removeExtraBackupsLocked() error {
	dir := filepath.Dir(w.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("retention: list log directory: %w", err)
	}
	prefix := filepath.Base(w.path) + "."
	var errs []error
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		suffix := strings.TrimPrefix(entry.Name(), prefix)
		if suffix == "" || strings.Trim(suffix, "0123456789") != "" || suffix[0] == '0' {
			continue
		}
		index, err := strconv.Atoi(suffix)
		if err != nil || index <= w.maxBackups {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("retention: remove excess log %q: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

// Sync flushes the active log file. It is safe to call concurrently with Write.
func (w *RotateWriter) Sync() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return os.ErrClosed
	}
	if w.failure != nil {
		return w.failure
	}
	if err := w.file.Sync(); err != nil {
		return fmt.Errorf("retention: sync log %q: %w", w.path, err)
	}
	return nil
}

// Close closes the active log file. It is idempotent and safe to call concurrently.
func (w *RotateWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	if err != nil {
		return fmt.Errorf("retention: close log %q: %w", w.path, err)
	}
	return nil
}
