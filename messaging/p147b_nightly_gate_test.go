package messaging

// P1-47b：夜间批次在 00:00–04:00 必须零产出（负向针）。
// 摘线口径：把 oxyz_nightly.go 的小时闸门改成 `< 0`（永不早退）⇒ 本条必红。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
)

func TestNightlyGateSkipsBefore4AM(t *testing.T) {
	now := time.Date(2026, 12, 2, 2, 30, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-nightly-gate", now)
	today := now.Format("2006-01-02")
	_, week := now.ISOWeek()
	weekKey := fmt.Sprintf("%d-W%02d", now.Year(), week)
	// 回复设成“会发消息”也不会被用上：凌晨闸门必须在装配前早退。
	stub := &proactiveStub{reply: `{"send":true,"text":"不该在凌晨发出"}`}

	runNightlyOnceAt(context.Background(), db, func(int64) agent.Agent { return stub }, time.Local, false,
		func(int64) config.LifeConfig { return config.LifeConfig{} }, now)

	if got := db.GetOXYZJobStatus(1, userID, "z_plan", today); got != "" {
		t.Fatalf("02:30 不得写 z_plan 当日状态，实得 %q", got)
	}
	if _, ok, err := db.GetWeeklyGoal(1, userID, weekKey); err != nil || ok {
		t.Fatalf("02:30 不得建周目标：ok=%v err=%v", ok, err)
	}
	events, err := db.ListZEvents(1, userID, today)
	if err != nil || len(events) == 0 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	if events[0].Status != "pending" {
		t.Fatalf("02:30 不得推进事件生命周期，status=%q", events[0].Status)
	}
	if stub.prompt != "" {
		t.Fatalf("02:30 不得调用模型，prompt=%q", stub.prompt)
	}
}
