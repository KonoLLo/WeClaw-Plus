package messaging

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
)

// P1-41：启动后必须立即跑首轮。摘掉 startProactiveLoop 里的 runOnce()，
// 本针在 ticker 永不触发时会超时变红。
func TestProactiveLoopRunsImmediatelyOnStart(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-boot", now)
	stub := &proactiveStub{reply: `{"send":true,"text":"记得喝水"}`}
	sent := make(chan string, 2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ticks := make(chan time.Time) // 永不触发：唯一可能的发送只能来自启动首轮
	done := make(chan struct{})
	go func() {
		defer close(done)
		startProactiveLoop(ctx, ticks, func() {
			runProactiveOnceAt(db, func(int64) agent.Agent { return stub }, func(int64) string { return "bot" },
				func(_ int64, to, text string) error { sent <- to + "|" + text; return nil },
				nil, time.Local, now, db.ListArchiveUsers, defaultProactiveLimits())
		})
	}()

	select {
	case got := <-sent:
		if !strings.Contains(got, userID) || !strings.Contains(got, "喝水") {
			t.Fatalf("boot send = %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("启动后未在 ticker 触发前跑首轮")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("取消后循环未退出")
	}
}

// 真实入口装配针：StartOXYZProactive 必须在 ticker 前跑一轮。
// 静默时段只落 quiet_hours 计数，非静默时段直接发送；两者任一出现即证明首轮已跑。
func TestStartOXYZProactiveBootsRoundBeforeTicker(t *testing.T) {
	now := time.Now().In(time.Local)
	db, _ := newProactiveEnv(t, "wx-boot-start", now)
	stub := &proactiveStub{reply: `{"send":true,"text":"记得喝水"}`}
	sent := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartOXYZProactive(ctx, db,
		func(int64) agent.Agent { return stub },
		func(int64) string { return "bot" },
		func(int64, string, string) error {
			select {
			case sent <- struct{}{}:
			default:
			}
			return nil
		},
		nil, time.Local, config.OXYZConfig{})

	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-sent:
			return
		case <-deadline:
			t.Fatal("StartOXYZProactive 启动后未在 ticker 触发前跑首轮")
		case <-time.After(50 * time.Millisecond):
			if n, _ := db.AccountCounter(now.Format("2006-01-02"), 0, "proactive."+proactiveGateQuietHours); n > 0 {
				return
			}
		}
	}
}
