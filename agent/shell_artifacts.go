package agent

import (
	"context"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	shellArtifactTTL          = 30 * time.Minute
	shellArtifactMaxFiles     = 20
	shellArtifactMaxFileBytes = 100 << 20
	shellArtifactMaxTotal     = 200 << 20
	shellSnapshotMaxEntries   = 20000

	// Removal warnings fire when a single command deletes more than this many
	// files or bytes from the workspace.
	shellDestructiveWarnCount = 20
	shellDestructiveWarnBytes = 10 << 20
)

type ShellArtifact struct {
	Path      string
	Root      string
	createdAt time.Time
}

type shellFileState struct {
	Size    int64
	ModTime time.Time
}

var shellArtifactStore = struct {
	sync.Mutex
	items map[string][]ShellArtifact
}{items: make(map[string][]ShellArtifact)}

var shellArtifactObserver = struct {
	sync.Mutex
	fn func(string, []ShellArtifact)
}{}

func SetShellArtifactObserver(fn func(string, []ShellArtifact)) {
	shellArtifactObserver.Lock()
	shellArtifactObserver.fn = fn
	shellArtifactObserver.Unlock()
}

func snapshotShellFiles(root string) (map[string]shellFileState, error) {
	files := make(map[string]shellFileState)
	count := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		count++
		if count > shellSnapshotMaxEntries {
			return fs.SkipAll
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		files[path] = shellFileState{Size: info.Size(), ModTime: info.ModTime()}
		return nil
	})
	if err != nil && err != fs.SkipAll {
		return nil, err
	}
	return files, nil
}

func recordShellArtifacts(conversationID, root string, before, after map[string]shellFileState) {
	if conversationID == "" || root == "" || before == nil || after == nil {
		return
	}
	var found []ShellArtifact
	var total int64
	for path, state := range after {
		previous, existed := before[path]
		if existed && previous.Size == state.Size && previous.ModTime.Equal(state.ModTime) {
			continue
		}
		if isRegenerableShellPath(path) {
			continue
		}
		if state.Size > shellArtifactMaxFileBytes || state.Size <= 0 {
			continue
		}
		found = append(found, ShellArtifact{Path: path, Root: root})
		total += state.Size
		if len(found) >= shellArtifactMaxFiles || total >= shellArtifactMaxTotal {
			break
		}
	}
	if len(found) == 0 {
		return
	}
	shellArtifactStore.Lock()
	now := time.Now()
	existing := shellArtifactStore.items[conversationID]
	kept := existing[:0]
	for _, artifact := range existing {
		if now.Sub(artifact.createdAt) <= shellArtifactTTL {
			kept = append(kept, artifact)
		}
	}
	for _, artifact := range found {
		artifact.createdAt = now
		kept = append(kept, artifact)
	}
	positions := make(map[string]int, len(kept))
	deduped := kept[:0]
	for _, artifact := range kept {
		if index, ok := positions[artifact.Path]; ok {
			deduped[index] = artifact
			continue
		}
		positions[artifact.Path] = len(deduped)
		deduped = append(deduped, artifact)
	}
	kept = deduped
	if len(kept) > shellArtifactMaxFiles {
		kept = kept[len(kept)-shellArtifactMaxFiles:]
	}
	shellArtifactStore.items[conversationID] = kept
	shellArtifactStore.Unlock()
	log.Printf("[shell] registered %d artifact(s) for %s", len(found), conversationID)
	shellArtifactObserver.Lock()
	observer := shellArtifactObserver.fn
	shellArtifactObserver.Unlock()
	if observer != nil {
		observer(conversationID, append([]ShellArtifact(nil), found...))
	}
}

// ShellArtifactChange 汇总一次捕获里的破坏性变化（执行链据此决定是否告警）。
type ShellArtifactChange struct {
	Removed       int
	RemovedBytes  int64
	RemovedSample []string
}

// CaptureShellArtifacts 是 shell 执行链的唯一包裹点：快照 → run → 快照 → 登记，
// 并把"命令删掉了哪些文件"一并返回（runTracked 的 OnDestructive 告警用）。
// 快照失败时退化为只跑命令（变化记零值）。
func CaptureShellArtifacts(conversationID, workDir string, run func() error) (ShellArtifactChange, error) {
	var before map[string]shellFileState
	if conversationID != "" && workDir != "" {
		var err error
		before, err = snapshotShellFiles(workDir)
		if err != nil {
			log.Printf("[shell] artifact snapshot before command failed: %v", err)
		}
	}
	runErr := run()
	var change ShellArtifactChange
	if before != nil {
		if after, err := snapshotShellFiles(workDir); err != nil {
			log.Printf("[shell] artifact snapshot after command failed: %v", err)
		} else {
			recordShellArtifacts(conversationID, workDir, before, after)
			summary := removedShellFiles(before, after)
			change = ShellArtifactChange{Removed: summary.Count, RemovedBytes: summary.Bytes, RemovedSample: summary.Sample}
		}
	}
	return change, runErr
}

func (s *ServerShell) runTracked(ctx context.Context, cmd *exec.Cmd, conversationID, workDir string) (string, error) {
	out := &shellOutputBuffer{limit: s.MaxOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	change, runErr := CaptureShellArtifacts(conversationID, workDir, cmd.Run)
	if s.OnDestructive != nil && (change.Removed >= shellDestructiveWarnCount || change.RemovedBytes >= shellDestructiveWarnBytes) {
		log.Printf("[shell] destructive change (conversation=%s): %d file(s), %d bytes removed", conversationID, change.Removed, change.RemovedBytes)
		s.OnDestructive(change.Removed, change.RemovedBytes, change.RemovedSample)
	}
	return s.finishExecution(ctx, out, runErr)
}

type shellRemovalSummary struct {
	Count  int
	Bytes  int64
	Sample []string
}

// removedShellFiles reports workspace files that disappeared between the two
// snapshots, ignoring build/dependency directories that are expected to be
// regenerated. Byte counts use the pre-command size.
func removedShellFiles(before, after map[string]shellFileState) shellRemovalSummary {
	var summary shellRemovalSummary
	for path, state := range before {
		if _, ok := after[path]; ok {
			continue
		}
		if isRegenerableShellPath(path) {
			continue
		}
		summary.Count++
		summary.Bytes += state.Size
		if len(summary.Sample) < 5 {
			summary.Sample = append(summary.Sample, path)
		}
	}
	return summary
}

func isRegenerableShellPath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		switch part {
		case "node_modules", ".git", "__pycache__", ".venv", "venv", "dist", "build", "target", "out", "obj", ".next", ".cache", "coverage":
			return true
		}
	}
	return false
}

func TakeShellArtifacts(conversationID string) []ShellArtifact {
	shellArtifactStore.Lock()
	defer shellArtifactStore.Unlock()
	now := time.Now()
	items := shellArtifactStore.items[conversationID]
	kept := items[:0]
	for _, artifact := range items {
		if now.Sub(artifact.createdAt) <= shellArtifactTTL {
			kept = append(kept, artifact)
		}
	}
	delete(shellArtifactStore.items, conversationID)
	return append([]ShellArtifact(nil), kept...)
}

func RestoreShellArtifacts(conversationID string, artifacts []ShellArtifact) {
	if len(artifacts) == 0 {
		return
	}
	shellArtifactStore.Lock()
	defer shellArtifactStore.Unlock()
	shellArtifactStore.items[conversationID] = append(artifacts, shellArtifactStore.items[conversationID]...)
}
