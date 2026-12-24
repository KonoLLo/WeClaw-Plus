package ilink

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readInboundSyncFixture(t *testing.T, path string) syncData {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state syncData
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestInboundBatchClaimPersistsExclusiveState(t *testing.T) {
	m := testMonitor(t)
	m.acceptMessages("cursor", []WeixinMessage{
		textMessage(101, "user-a", "hello"),
		textMessage(102, "user-a", "/status"),
		textMessage(103, "user-a", "another note"),
	})
	batch, result, _ := m.tryTakeBatch("user-a")
	if result != batchReady || len(batch.Messages) != 1 || batch.Messages[0].Message.MessageID != 102 {
		t.Fatalf("unexpected claim: result=%v batch=%+v", result, batch)
	}
	state := readInboundSyncFixture(t, m.bufPath)
	if len(state.Pending) != 2 || state.Pending[0].Message.MessageID != 101 || state.Pending[1].Message.MessageID != 103 {
		t.Errorf("claimed message remained in persisted pending queue: %+v", state.Pending)
	}
	if len(state.InFlight) != 1 || state.InFlight[0].Messages[0].Message.MessageID != 102 {
		t.Errorf("claim missing from persisted in-flight queue: %+v", state.InFlight)
	}
	reopened := testMonitor(t)
	reopened.bufPath = m.bufPath
	reopened.loadState()
	if pending := reopened.pending["user-a"]; len(pending) != 2 || pending[0].Message.MessageID != 101 || pending[1].Message.MessageID != 103 {
		t.Errorf("reopen replayed a previously claimed message: %+v", pending)
	}
}

func TestInboundRecoveryDropsLegacyPendingInFlightOverlap(t *testing.T) {
	m := testMonitor(t)
	a := pendingMessage{Message: textMessage(111, "user-a", "unknown outcome"), ArrivedAt: time.Now().UnixMilli()}
	b := pendingMessage{Message: textMessage(112, "user-a", "unstarted"), ArrivedAt: time.Now().UnixMilli()}
	raw, err := json.Marshal(syncData{
		Pending:  []pendingMessage{a, b},
		InFlight: []inFlightBatch{{ID: "legacy", UserID: "user-a", Messages: []pendingMessage{a}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.bufPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	m.loadState()
	if pending := m.pending["user-a"]; len(pending) != 1 || pending[0].Message.MessageID != 112 {
		t.Errorf("legacy overlap replayed: %+v", pending)
	}
	if _, ok := m.seen["id:111"]; !ok {
		t.Error("uncertain message not deduplicated")
	}
}

func TestInboundFailedClaimRetainsPending(t *testing.T) {
	m := testMonitor(t)
	m.acceptMessages("cursor", []WeixinMessage{textMessage(121, "user-a", "/status")})
	goodPath := m.bufPath
	m.bufPath = filepath.Join(t.TempDir(), "blocked")
	if err := os.Mkdir(m.bufPath, 0o700); err != nil {
		t.Fatal(err)
	}
	// Renaming a file onto this directory fails without touching the good
	// persisted fixture. A batch must not be handed off without a record.
	if _, result, wait := m.tryTakeBatch("user-a"); result != batchWait || wait <= 0 {
		t.Errorf("non-durable claim dispatched: result=%v wait=%s", result, wait)
	}
	if len(m.pending["user-a"]) != 1 || len(m.inFlight) != 0 {
		t.Errorf("failed claim did not restore prior state: pending=%d in-flight=%d", len(m.pending["user-a"]), len(m.inFlight))
	}
	m.bufPath = goodPath
	if batch, result, _ := m.tryTakeBatch("user-a"); result != batchReady || len(batch.Messages) != 1 || batch.Messages[0].Message.MessageID != 121 {
		t.Errorf("pending message was not recoverable: result=%v batch=%+v", result, batch)
	}
}

func TestInboundCanceledBatchKeepsOnlyUnstartedMessages(t *testing.T) {
	m := testMonitor(t)
	m.acceptMessages("cursor", []WeixinMessage{
		textMessage(131, "user-a", "one"),
		textMessage(132, "user-a", "two"),
	})
	for i := range m.pending["user-a"] {
		m.pending["user-a"][i].ArrivedAt = time.Now().Add(-time.Minute).UnixMilli()
	}
	batch, result, _ := m.tryTakeBatch("user-a")
	if result != batchReady || len(batch.Messages) != 2 {
		t.Fatalf("unexpected batch result=%v messages=%d", result, len(batch.Messages))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	m.handler = func(_ context.Context, _ *Client, _ WeixinMessage) {
		calls++
		cancel()
	}
	m.acceptMessages("next", []WeixinMessage{textMessage(133, "user-a", "later")})
	m.processBatch(ctx, batch)
	if calls != 1 {
		t.Errorf("handler called %d times, want 1", calls)
	}
	if pending := m.pending["user-a"]; len(pending) != 2 || pending[0].Message.MessageID != 132 || pending[1].Message.MessageID != 133 {
		t.Errorf("unstarted messages not restored in order: %+v", pending)
	}
	if _, seen := m.seen["id:132"]; seen {
		t.Error("unstarted message incorrectly marked consumed")
	}
	state := readInboundSyncFixture(t, m.bufPath)
	if len(state.InFlight) != 0 || len(state.Pending) != 2 {
		t.Errorf("in-flight completion did not persist remaining messages: %+v", state)
	}
}

func TestInboundCanceledBeforeBatchHandlerRetainsAll(t *testing.T) {
	m := testMonitor(t)
	m.acceptMessages("cursor", []WeixinMessage{textMessage(141, "user-a", "/status")})
	batch, result, _ := m.tryTakeBatch("user-a")
	if result != batchReady {
		t.Fatal("expected ready batch")
	}
	called := false
	m.batchHandler = func(context.Context, *Client, []WeixinMessage) { called = true }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.processBatch(ctx, batch)
	if called || len(m.pending["user-a"]) != 1 {
		t.Errorf("canceled batch was dispatched or consumed: called=%v pending=%d", called, len(m.pending["user-a"]))
	}
}
func TestInboundHandlerPanicDoesNotReplayUncertainMessage(t *testing.T) {
	m := testMonitor(t)
	m.acceptMessages("cursor", []WeixinMessage{
		textMessage(151, "user-a", "first"), textMessage(152, "user-a", "second"),
	})
	for i := range m.pending["user-a"] {
		m.pending["user-a"][i].ArrivedAt = time.Now().Add(-time.Minute).UnixMilli()
	}
	batch, result, _ := m.tryTakeBatch("user-a")
	if result != batchReady || len(batch.Messages) != 2 {
		t.Fatal("expected ready batch")
	}
	m.handler = func(context.Context, *Client, WeixinMessage) { panic("fixture failure") }
	m.processBatch(context.Background(), batch)
	if _, ok := m.seen["id:151"]; !ok {
		t.Error("uncertain first message should not be automatically replayed")
	}
	if pending := m.pending["user-a"]; len(pending) != 1 || pending[0].Message.MessageID != 152 {
		t.Errorf("unstarted second message was not retained: %+v", pending)
	}
}

func TestInboundIdleWorkerCannotRetireWithPendingMessage(t *testing.T) {
	m := testMonitor(t)
	wake := make(chan struct{}, 1)
	m.workers["user-a"] = wake
	m.acceptMessages("cursor", []WeixinMessage{textMessage(161, "user-a", "new")})
	if m.retireIdleWorker("user-a", wake) || m.workers["user-a"] != wake {
		t.Fatal("worker retired despite newly queued message")
	}
	delete(m.pending, "user-a")
	if !m.retireIdleWorker("user-a", wake) || m.workers["user-a"] != nil {
		t.Fatal("empty worker could not retire")
	}
}
