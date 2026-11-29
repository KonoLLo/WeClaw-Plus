package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRoutingAgentRequiresApprovalBeforeFallback(t *testing.T) {
	oldDelay := httpRetryDelay
	httpRetryDelay = time.Millisecond
	defer func() { httpRetryDelay = oldDelay }()

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"fallback ok"},"finish_reason":"stop"}]}`))
	}))
	defer fallback.Close()

	primaryAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: primary.URL, Model: "gemini"})
	fallbackAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: fallback.URL, Model: "glm"})
	router := NewRoutingAgent(primaryAgent, map[string]*HTTPAgent{"glm": fallbackAgent}, []string{"glm"})

	_, err := router.Chat(context.Background(), "u", "hello")
	var fallbackErr *FallbackRequiredError
	if !errors.As(err, &fallbackErr) {
		t.Fatalf("expected FallbackRequiredError, got %v", err)
	}
	if _, ok := router.PendingFallback("u"); !ok {
		t.Fatal("fallback request was not staged")
	}
	reply, err := router.ResolveFallback(context.Background(), "u", "switch", "glm")
	if err != nil || reply != "fallback ok" {
		t.Fatalf("fallback reply=%q err=%v", reply, err)
	}
	if router.CurrentModel() != "gemini" {
		t.Fatalf("primary model was not restored: %s", router.CurrentModel())
	}
}

func TestRoutingAgentRetryUsesPrimary(t *testing.T) {
	oldDelay := httpRetryDelay
	httpRetryDelay = time.Millisecond
	defer func() { httpRetryDelay = oldDelay }()
	var calls int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"primary ok"},"finish_reason":"stop"}]}`))
	}))
	defer primary.Close()
	primaryAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: primary.URL, Model: "gemini"})
	router := NewRoutingAgent(primaryAgent, nil, nil)
	if _, err := router.Chat(context.Background(), "u", "hello"); err == nil {
		t.Fatal("expected initial failure")
	}
	reply, err := router.ResolveFallback(context.Background(), "u", "retry", "")
	if err != nil || reply != "primary ok" {
		t.Fatalf("retry reply=%q err=%v", reply, err)
	}
}

func TestRoutingAgentDoesNotFallbackOnAuthError(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid key"}}`))
	}))
	defer primary.Close()
	primaryAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: primary.URL, Model: "gemini"})
	router := NewRoutingAgent(primaryAgent, nil, nil)
	_, err := router.Chat(context.Background(), "u", "hello")
	var fallbackErr *FallbackRequiredError
	if errors.As(err, &fallbackErr) {
		t.Fatal("auth error should not enter fallback approval")
	}
}
