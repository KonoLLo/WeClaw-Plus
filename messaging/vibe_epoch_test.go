package messaging

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestVibeRecoverDoesNotOverwriteNewerRun(t *testing.T) {
	m := &VibeManager{}
	task := &vibeTask{meta: vibeProjectMeta{
		ID: "p1", Status: "executing", RunEpoch: 2, WorkDir: t.TempDir(),
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	m.recoverTaskAfterExit(ctx, task, 1)
	task.mu.Lock()
	status := task.meta.Status
	task.mu.Unlock()
	if status != "executing" {
		t.Fatalf("stale run overwrote newer epoch: %q", status)
	}

	m.recoverTaskAfterExit(ctx, task, 2)
	task.mu.Lock()
	status = task.meta.Status
	task.mu.Unlock()
	if status != "interrupted" {
		t.Fatalf("current run should mark interrupted: %q", status)
	}
}

func TestVibeRunTaskRejectsConcurrentStart(t *testing.T) {
	m := &VibeManager{}
	task := &vibeTask{meta: vibeProjectMeta{
		ID: "p1", Status: "executing", WorkDir: t.TempDir(),
	}}
	atomic.StoreInt32(&task.running, 1)

	m.runTask(context.Background(), "u1", task, nil, 0)

	if got := atomic.LoadInt32(&task.running); got != 1 {
		t.Fatalf("running flag altered by rejected start: %d", got)
	}
}

func TestVibeFeatureGateDefaultsOpenAndHonorsClosure(t *testing.T) {
	m := &VibeManager{}
	if !m.vibeAllowed() {
		t.Fatal("no gate installed should allow Vibe")
	}
	m.SetFeatureGate(func() bool { return false })
	if m.vibeAllowed() {
		t.Fatal("closed gate must block Vibe")
	}
	m.SetFeatureGate(func() bool { return true })
	if !m.vibeAllowed() {
		t.Fatal("open gate must allow Vibe")
	}
}
