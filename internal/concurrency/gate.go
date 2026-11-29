package concurrency

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
)

var ErrBusy = errors.New("system concurrency queue is full")

type waiter struct {
	ch      chan struct{}
	granted bool
}

type Gate struct {
	mu       sync.Mutex
	max      int
	maxQueue int
	active   int
	waiters  []*waiter
}

func New(max, maxQueue int) *Gate {
	if max < 1 {
		max = 1
	}
	if maxQueue < 0 {
		maxQueue = 0
	}
	return &Gate{max: max, maxQueue: maxQueue}
}

func (g *Gate) Acquire(ctx context.Context) (func(), error) {
	g.mu.Lock()
	if g.active < g.max {
		g.active++
		g.mu.Unlock()
		return g.release, nil
	}
	if len(g.waiters) >= g.maxQueue {
		g.mu.Unlock()
		return nil, ErrBusy
	}
	w := &waiter{ch: make(chan struct{})}
	g.waiters = append(g.waiters, w)
	g.mu.Unlock()

	select {
	case <-w.ch:
		return g.release, nil
	case <-ctx.Done():
		g.mu.Lock()
		if !w.granted {
			for i, item := range g.waiters {
				if item == w {
					g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
					break
				}
			}
			g.mu.Unlock()
			return nil, ctx.Err()
		}
		g.mu.Unlock()
		return g.release, nil
	}
}

func (g *Gate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if len(g.waiters) == 0 {
		return
	}
	w := g.waiters[0]
	g.waiters = g.waiters[1:]
	w.granted = true
	g.active++
	close(w.ch)
}

func envInt(name string, fallback int) int {
	value, err := strconv.Atoi(os.Getenv(name))
	if err != nil || value < 0 {
		return fallback
	}
	return value
}

var global = New(envInt("WECLAW_MAX_CONCURRENCY", 8), envInt("WECLAW_MAX_QUEUED", 32))

func Acquire(ctx context.Context) (func(), error) { return global.Acquire(ctx) }
