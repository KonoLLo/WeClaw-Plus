package concurrency

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGateBoundsActiveAndQueuedWork(t *testing.T) {
	gate := New(1, 1)
	release, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	queued := make(chan func(), 1)
	go func() {
		release, _ := gate.Acquire(ctx)
		queued <- release
	}()
	deadline := time.Now().Add(time.Second)
	for {
		gate.mu.Lock()
		queuedCount := len(gate.waiters)
		gate.mu.Unlock()
		if queuedCount == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := gate.Acquire(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("full queue error = %v", err)
	}
	release()
	select {
	case next := <-queued:
		if next == nil {
			t.Fatal("queued acquire was not granted")
		}
		next()
	case <-ctx.Done():
		t.Fatal("queued acquire did not wake")
	}
}

func TestGateCancellationRemovesWaiter(t *testing.T) {
	gate := New(1, 1)
	release, _ := gate.Acquire(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := gate.Acquire(ctx)
		done <- err
	}()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error = %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() {
		_, _ = gate.Acquire(ctx2)
		close(done2)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		gate.mu.Lock()
		queuedCount := len(gate.waiters)
		gate.mu.Unlock()
		if queuedCount == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := gate.Acquire(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("queue slot was not reusable: %v", err)
	}
	cancel2()
	<-done2
	release()
}
