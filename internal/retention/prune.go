package retention

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// DatabaseBackups is the maximum number of timestamped database backups retained.
	DatabaseBackups = 5
	// DatabaseMaxAge is the maximum filename-timestamp age of a database backup.
	DatabaseMaxAge = 30 * 24 * time.Hour
	// BinaryBackups is the maximum number of timestamped binary backups retained.
	BinaryBackups = 3
	// DeploymentBackups is the maximum number of timestamped deployment backup
	// directories retained by PruneDeploymentBackups.
	DeploymentBackups = 3
	// DeploymentMaxAge is the maximum filename-timestamp age of a deployment backup.
	DeploymentMaxAge = 30 * 24 * time.Hour
	// FailedMaxAge is how long failed-restore artifacts are retained.
	FailedMaxAge = 7 * 24 * time.Hour

	backupStampLayout = "20060102-150405"
)

var (
	deploymentBackupPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)
	databaseBackupPattern   = regexp.MustCompile(`^weclaw-[0-9]{8}-[0-9]{6}\.db$`)
	binaryBackupPattern     = regexp.MustCompile(`^.+\.bak-[0-9]{8}-[0-9]{6}$`)
	failedPattern           = regexp.MustCompile(`^.+\.failed-[0-9]{8}-[0-9]{6}(?:\.[0-9]{1,9})?$`)
)

type backupCandidate struct {
	path string
	name string
	at   time.Time
}

// PruneBackups removes expired and excess backup artifacts directly inside stateDir.
// Database backups are kept by filename timestamp (newest five, none older than 30
// days), binary .bak-TIMESTAMP files by filename timestamp (newest three), and
// .failed-TIMESTAMP files older than seven days. Only exact timestamped names and
// regular files match; normal databases and configuration files are never selected.
// A deleted database's matching .state sidecar is removed with it. The returned count
// covers primary backup artifacts, not .state sidecars. All operational errors are
// joined while independent deletions continue.
func PruneBackups(stateDir string) (int, error) {
	return pruneBackupsAt(stateDir, time.Now())
}

func pruneBackupsAt(stateDir string, now time.Time) (int, error) {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return 0, fmt.Errorf("retention: read state directory %q: %w", stateDir, err)
	}

	var databases, binaries, failed []backupCandidate
	var errs []error
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, fmt.Errorf("retention: inspect %q: %w", filepath.Join(stateDir, entry.Name()), err))
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		name := entry.Name()
		var at time.Time
		var matched bool
		switch {
		case databaseBackupPattern.MatchString(name):
			at, err = time.ParseInLocation(backupStampLayout, strings.TrimSuffix(strings.TrimPrefix(name, "weclaw-"), ".db"), time.Local)
			matched = err == nil
		case binaryBackupPattern.MatchString(name):
			stamp := name[strings.LastIndex(name, ".bak-")+len(".bak-"):]
			at, err = time.ParseInLocation(backupStampLayout, stamp, time.Local)
			matched = err == nil
		case failedPattern.MatchString(name):
			stamp := name[strings.LastIndex(name, ".failed-")+len(".failed-"):]
			at, err = time.ParseInLocation(backupStampLayout, stamp, time.Local)
			matched = err == nil
		}
		if !matched {
			continue
		}
		candidate := backupCandidate{path: filepath.Join(stateDir, name), name: name, at: at}
		switch {
		case databaseBackupPattern.MatchString(name):
			databases = append(databases, candidate)
		case binaryBackupPattern.MatchString(name):
			binaries = append(binaries, candidate)
		default:
			failed = append(failed, candidate)
		}
	}

	deleted := 0
	remove := func(candidate backupCandidate, withState bool) {
		if err := removeRegularFile(candidate.path); err != nil {
			errs = append(errs, err)
			return
		}
		deleted++
		if withState {
			if err := removeStateSidecar(candidate.path + ".state"); err != nil {
				errs = append(errs, err)
			}
		}
	}

	sortNewestFirst(databases)
	for i, candidate := range databases {
		if i >= DatabaseBackups || now.Sub(candidate.at) > DatabaseMaxAge {
			remove(candidate, true)
		}
	}
	sortNewestFirst(binaries)
	for i, candidate := range binaries {
		if i >= BinaryBackups {
			remove(candidate, false)
		}
	}
	for _, candidate := range failed {
		if now.Sub(candidate.at) > FailedMaxAge {
			remove(candidate, false)
		}
	}
	return deleted, errors.Join(errs...)
}

func sortNewestFirst(candidates []backupCandidate) {
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].at.Equal(candidates[j].at) {
			return candidates[i].name > candidates[j].name
		}
		return candidates[i].at.After(candidates[j].at)
	})
}

func removeRegularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("retention: inspect backup %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("retention: refusing to remove non-regular backup %q", path)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("retention: remove backup %q: %w", path, err)
	}
	return nil
}

func removeStateSidecar(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("retention: inspect state sidecar %q: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("retention: state sidecar %q is a directory", path)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("retention: remove state sidecar %q: %w", path, err)
	}
	return nil
}

// PruneDeploymentBackups removes timestamped deployment backup directories under
// root, keeping the newest DeploymentBackups and nothing older than DeploymentMaxAge.
// Only directories named exactly YYYYMMDD-HHMMSS are considered; labeled backups
// such as pre-split-... are left untouched. A missing root is not an error.
func PruneDeploymentBackups(root string) (int, error) {
	return pruneDeploymentBackupsAt(root, time.Now())
}

func pruneDeploymentBackupsAt(root string, now time.Time) (int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("retention: read deployment backup directory %q: %w", root, err)
	}
	var candidates []backupCandidate
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !deploymentBackupPattern.MatchString(name) {
			continue
		}
		at, err := time.ParseInLocation(backupStampLayout, name, time.Local)
		if err != nil {
			continue
		}
		candidates = append(candidates, backupCandidate{path: filepath.Join(root, name), name: name, at: at})
	}
	sortNewestFirst(candidates)
	deleted := 0
	for i, candidate := range candidates {
		if i < DeploymentBackups && now.Sub(candidate.at) <= DeploymentMaxAge {
			continue
		}
		if err := os.RemoveAll(candidate.path); err != nil {
			errs = append(errs, fmt.Errorf("retention: remove deployment backup %q: %w", candidate.path, err))
			continue
		}
		deleted++
	}
	return deleted, errors.Join(errs...)
}
