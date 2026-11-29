package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
)

func TestRateLimiterRPM(t *testing.T) {
	limiter := NewRateLimiter(config.ModelLimit{RPM: 1, MaxConcurrency: 1})
	release, err := limiter.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := limiter.Acquire(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second request should wait for RPM window, got %v", err)
	}
}

func TestRateLimiterTPM(t *testing.T) {
	limiter := NewRateLimiter(config.ModelLimit{TPM: 10, MaxConcurrency: 1})
	release, err := limiter.Acquire(context.Background(), 6)
	if err != nil {
		t.Fatal(err)
	}
	release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := limiter.Acquire(ctx, 6); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second request should wait for TPM window, got %v", err)
	}
}

func TestRateLimiterRPD(t *testing.T) {
	limiter := NewRateLimiter(config.ModelLimit{RPD: 1, MaxConcurrency: 1})
	release, err := limiter.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := limiter.Acquire(ctx, 1); err == nil {
		t.Fatal("second request should fail fast when RPD is exhausted")
	} else {
		var rateErr *RateLimitError
		if !errors.As(err, &rateErr) || rateErr.RetryAfter <= 0 {
			t.Fatalf("expected RateLimitError with retry delay, got %v", err)
		}
	}
}

func TestRateLimiterConcurrency(t *testing.T) {
	limiter := NewRateLimiter(config.ModelLimit{MaxConcurrency: 1})
	release, err := limiter.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := limiter.Acquire(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second request should wait for concurrency slot, got %v", err)
	}
}
