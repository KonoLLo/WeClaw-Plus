package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPAgentSerializesConversationTurns(t *testing.T) {
	var active int32
	var maxActive int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := atomic.AddInt32(&active, 1)
		for {
			previous := atomic.LoadInt32(&maxActive)
			if current <= previous || atomic.CompareAndSwapInt32(&maxActive, previous, current) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "m"})
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			if _, err := ag.Chat(context.Background(), "same-user", fmt.Sprintf("message-%d", id)); err != nil {
				t.Errorf("Chat error: %v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Fatalf("max concurrent requests = %d, want 1", got)
	}
	ag.mu.Lock()
	history := append([]ChatMessage(nil), ag.history["same-user"]...)
	ag.mu.Unlock()
	if len(history) != 4 {
		t.Fatalf("history length = %d, want 4", len(history))
	}
	for i := 0; i < len(history); i += 2 {
		if history[i].Role != "user" || history[i+1].Role != "assistant" {
			t.Fatalf("history order is broken at %d: %+v", i, history)
		}
	}
}

func TestHTTPAgentReplaceReplyChecksExpectedMessage(t *testing.T) {
	ag := NewHTTPAgent(HTTPAgentConfig{Model: "m"})
	ag.AppendHistory("u", "question", "original")
	if ag.ReplaceReply("u", "different", "replacement") {
		t.Fatal("mismatched reply should not be replaced")
	}
	ag.mu.Lock()
	got := ag.history["u"][1].Content
	ag.mu.Unlock()
	if got != "original" {
		t.Fatalf("history was changed unexpectedly: %v", got)
	}
	if !ag.ReplaceReply("u", "original", "replacement") {
		t.Fatal("matching reply was not replaced")
	}
	ag.mu.Lock()
	got = ag.history["u"][1].Content
	ag.mu.Unlock()
	if got != "replacement" {
		t.Fatalf("history = %v, want replacement", got)
	}
}
