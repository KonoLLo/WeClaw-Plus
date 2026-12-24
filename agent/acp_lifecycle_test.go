package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

// Inert local subprocess: responds to initialization only; never invokes tools.
func TestACPLifecycleFixtureChild(t *testing.T) {
	if os.Getenv("WECLAW_ACP_LIFECYCLE_FIXTURE") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		if req.Method == "initialize" && os.Getenv("WECLAW_ACP_FIXTURE_SILENT") != "1" {
			fmt.Fprintf(os.Stdout, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{}}\n", *req.ID)
		}
	}
	os.Exit(0)
}

func newACPLifecycleFixture(t *testing.T) *ACPAgent {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return NewACPAgent(ACPAgentConfig{Command: path, Args: []string{"-test.run=^TestACPLifecycleFixtureChild$"}, Cwd: t.TempDir(), Env: map[string]string{"WECLAW_ACP_LIFECYCLE_FIXTURE": "1"}})
}

func TestACPLifecycleStopReapsEveryGeneration(t *testing.T) {
	ag := newACPLifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for i := 0; i < 2; i++ {
		if err := ag.Start(ctx); err != nil {
			t.Fatalf("generation %d start: %v", i, err)
		}
		ag.mu.Lock()
		cmd := ag.cmd
		ag.mu.Unlock()
		ag.Stop()
		if cmd.ProcessState == nil {
			// Reap the synthetic fixture if the implementation failed to do so.
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("generation %d was not reaped by Stop", i)
		}
	}
}

func TestACPLifecycleCancellationReapsServiceStartedFixture(t *testing.T) {
	ag := newACPLifecycleFixture(t)
	serviceCtx, cancelService := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancelService()
	if err := ag.Start(serviceCtx); err != nil {
		t.Fatal(err)
	}
	ag.mu.Lock()
	run := ag.run
	ag.mu.Unlock()
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	requestCtx = ag.bindProcess(requestCtx)
	cleanup := watchACPRequestCancellation(requestCtx)
	cancelRequest()
	cleanup()
	if run.cmd.ProcessState == nil {
		t.Fatal("canceled request left process unreaped")
	}
	if ag.isStarted() {
		t.Fatal("canceled process incorrectly marked active")
	}
	if serviceCtx.Err() != nil {
		t.Fatal("canceled request should not cancel the service context")
	}
}

func TestACPLifecycleOldRequestCannotWriteToNewFixture(t *testing.T) {
	ag := newACPLifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := ag.Start(ctx); err != nil {
		t.Fatal(err)
	}
	oldCtx := ag.bindProcess(ctx)
	ag.Stop()
	if err := ag.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer ag.Stop()
	// Inert fixture only; an old generation must be rejected before any write.
	if _, err := ag.call(oldCtx, "initialize", nil); err == nil {
		t.Fatal("old request reached new process")
	}
	if !ag.isStarted() {
		t.Fatal("stale request should not stop later explicitly started fixture")
	}
}

func TestACPLifecycleCanceledInitializationIsReaped(t *testing.T) {
	ag := newACPLifecycleFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ag.Start(ctx); err == nil {
		t.Fatal("canceled Start unexpectedly succeeded")
	}
	if ag.Info().PID != 0 {
		t.Fatal("canceled Start launched a process")
	}
}

func TestACPLifecycleHandshakeTimeoutLeavesNoProcess(t *testing.T) {
	ag := newACPLifecycleFixture(t)
	ag.env["WECLAW_ACP_FIXTURE_SILENT"] = "1"
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := ag.Start(ctx); err == nil {
		t.Fatal("silent fixture must fail initialization")
	}
	if ag.Info().PID != 0 || ag.isStarted() {
		t.Fatal("failed initialization retained process state")
	}
}
