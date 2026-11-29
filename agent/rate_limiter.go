package agent

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
)

type tokenUse struct {
	at     time.Time
	tokens int
}

type RateLimitError struct {
	RetryAfter time.Duration
	Reason     string
}

func (e *RateLimitError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("触发模型限流，请 %.0f 秒后重试：%s", e.RetryAfter.Seconds(), e.Reason)
	}
	return "触发模型限流：" + e.Reason
}

type RateLimiter struct {
	mu          sync.Mutex
	rpm         int
	tpm         int
	rpd         int
	concurrency int
	requests    []time.Time
	tokens      []tokenUse
	day         string
	daily       int
	sem         chan struct{}
	location    *time.Location
}

func NewRateLimiter(limit config.ModelLimit) *RateLimiter {
	location, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		location = time.UTC
	}
	return &RateLimiter{
		rpm:         limit.RPM,
		tpm:         limit.TPM,
		rpd:         limit.RPD,
		concurrency: limit.MaxConcurrency,
		sem:         make(chan struct{}, max(1, limit.MaxConcurrency)),
		location:    location,
	}
}

func (l *RateLimiter) Acquire(ctx context.Context, tokens int) (func(), error) {
	if tokens < 1 {
		tokens = 1
	}
	// Wait for the rate window before taking the concurrency slot: holding the
	// slot during a 60s TPM wait blocks every other session on the same model.
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		wait, err := l.reserveLocked(tokens)
		if err != nil {
			return nil, err
		}
		if wait <= 0 {
			select {
			case l.sem <- struct{}{}:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return func() { <-l.sem }, nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (l *RateLimiter) reserveLocked(tokens int) (time.Duration, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-time.Minute)
	i := 0
	for i < len(l.requests) && l.requests[i].Before(cutoff) {
		i++
	}
	l.requests = l.requests[i:]
	j := 0
	totalTokens := 0
	for j < len(l.tokens) && l.tokens[j].at.Before(cutoff) {
		j++
	}
	l.tokens = l.tokens[j:]
	for _, use := range l.tokens {
		totalTokens += use.tokens
	}

	day := now.In(l.location).Format("2006-01-02")
	if l.day != day {
		l.day = day
		l.daily = 0
	}
	if l.rpd > 0 && l.daily >= l.rpd {
		return 0, &RateLimitError{RetryAfter: time.Until(nextMidnight(l.location, now)), Reason: "今日请求次数已用完"}
	}
	if l.rpm > 0 && len(l.requests) >= l.rpm {
		return time.Until(l.requests[0].Add(time.Minute)), nil
	}
	if l.tpm > 0 && totalTokens+tokens > l.tpm {
		if len(l.tokens) == 0 {
			return 0, &RateLimitError{Reason: fmt.Sprintf("单次请求估算 %d Token，超过 TPM %d", tokens, l.tpm)}
		}
		return time.Until(l.tokens[0].at.Add(time.Minute)), nil
	}

	l.requests = append(l.requests, now)
	l.tokens = append(l.tokens, tokenUse{at: now, tokens: tokens})
	l.daily++
	return 0, nil
}

func nextMidnight(location *time.Location, now time.Time) time.Time {
	local := now.In(location)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location)
}
