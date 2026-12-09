package messaging

import (
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func proactiveIntPtr(v int) *int { return &v }

func runProactiveWithLimits(t *testing.T, db *store.DB, now time.Time, reply string, limits proactiveLimits) int {
	t.Helper()
	stub := &proactiveStub{reply: reply}
	sent := 0
	runProactiveOnceAt(db,
		func(int64) agent.Agent { return stub },
		func(int64) string { return "bot" },
		func(int64, string, string) error { sent++; return nil },
		nil, time.Local, now, db.ListArchiveUsers, limits)
	return sent
}

func TestProactiveAskScoreConfig99BlocksSend(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "proactive-ask-99", now)
	limits := proactiveLimitsFromConfig(config.OXYZConfig{ProactiveAskScore: proactiveIntPtr(99)})

	if sent := runProactiveWithLimits(t, db, now, `{"send":true,"text":"不该发出"}`, limits); sent != 0 {
		t.Fatalf("askScore=99 仍然发送了 %d 条", sent)
	}
	state, _, _ := db.GetProactiveState(1, userID)
	if state.Count != 0 {
		t.Fatalf("被低分门挡住却记了发送：%+v", state)
	}
	if n, err := db.AccountCounter(now.Format("2006-01-02"), 1, "proactive."+proactiveGateLowScore); err != nil || n != 1 {
		t.Fatalf("low_score 计数=%d err=%v, want 1", n, err)
	}
}

func TestProactiveAskScoreConfigZeroAllowsSend(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "proactive-ask-0", now)
	// 把种子事件置 done，让本轮 score=0：默认阈值 3 会挡，显式 0 才放行。
	if _, err := db.SQL().Exec(`UPDATE z_event_pool SET status='done' WHERE account_id=1 AND user_id=?`, userID); err != nil {
		t.Fatal(err)
	}
	limits := proactiveLimitsFromConfig(config.OXYZConfig{ProactiveAskScore: proactiveIntPtr(0)})

	if sent := runProactiveWithLimits(t, db, now, `{"send":true,"text":"记得喝水"}`, limits); sent != 1 {
		t.Fatalf("askScore=0 应放行，实际发送 %d 条", sent)
	}
	state, _, _ := db.GetProactiveState(1, userID)
	if state.Count != 1 {
		t.Fatalf("放行后应记一次发送：%+v", state)
	}
}

func TestProactiveMinGapConfigZeroAllowsSend(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, _ := newProactiveEnv(t, "proactive-gap-zero", now)
	if err := db.TouchActivity(1, store.ScopedUserID(1, "proactive-gap-zero"), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	limits := proactiveLimitsFromConfig(config.OXYZConfig{ProactiveMinGapMinutes: proactiveIntPtr(0)})

	if sent := runProactiveWithLimits(t, db, now, `{"send":true,"text":"记得喝水"}`, limits); sent != 1 {
		t.Fatalf("minGap=0 应放行，实际发送 %d 条", sent)
	}
}

func TestProactiveMinGapConfigBlocksSend(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, _ := newProactiveEnv(t, "proactive-gap-huge", now)
	limits := proactiveLimitsFromConfig(config.OXYZConfig{ProactiveMinGapMinutes: proactiveIntPtr(999999)})

	if sent := runProactiveWithLimits(t, db, now, `{"send":true,"text":"不该发出"}`, limits); sent != 0 {
		t.Fatalf("minGap 极大仍然发送了 %d 条", sent)
	}
	if n, err := db.AccountCounter(now.Format("2006-01-02"), 1, "proactive."+proactiveGateMinGap); err != nil || n != 1 {
		t.Fatalf("min_gap 计数=%d err=%v, want 1", n, err)
	}
}

func TestProactiveLimitsFromConfigDefaultsMatchConstants(t *testing.T) {
	got := proactiveLimitsFromConfig(config.OXYZConfig{})
	want := defaultProactiveLimits()
	if got.askScore != want.askScore || got.minGap != want.minGap {
		t.Fatalf("未配置应回落常量：got=%+v want=%+v", got, want)
	}
}
