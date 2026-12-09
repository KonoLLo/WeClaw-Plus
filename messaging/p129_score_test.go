package messaging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newP129DB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// P1-21④：昨天激活、今天仍在 TTL 内的 trigger 必须能提供事件分。
func TestP129ScoreUsesYesterdayActiveTrigger(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db := newP129DB(t)
	userID := store.ScopedUserID(1, "p129-yesterday")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	today := now.Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: yesterday, Title: "昨夜的雨", Kind: "life", Stage: "trigger", Status: "active",
		Weight: 2, ActivateAt: now.Add(-2 * time.Hour), ExpiresDay: today,
	}}); err != nil {
		t.Fatal(err)
	}
	score, reason := proactiveScore(db, 1, userID, now, false)
	if score != 4 || reason != "昨夜的雨" {
		t.Fatalf("score/reason = %d/%q, want 4/昨夜的雨", score, reason)
	}
}

// P1-21④：TTL 已过的同一事件不得继续给分。
func TestP129ScoreIgnoresExpiredTrigger(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db := newP129DB(t)
	userID := store.ScopedUserID(1, "p129-expired")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: yesterday, Title: "过期的雨", Kind: "life", Stage: "trigger", Status: "active",
		Weight: 2, ActivateAt: now.Add(-2 * time.Hour), ExpiresDay: yesterday,
	}}); err != nil {
		t.Fatal(err)
	}
	score, reason := proactiveScore(db, 1, userID, now, false)
	if score != 0 || reason != "" {
		t.Fatalf("expired event scored: %d/%q", score, reason)
	}
}

// P1-21④：一周聊 6 天且今天还活跃 ⇒ +3；五天没活跃 ⇒ 0（复用断连谓词）。
func TestP129ScoreUsesActiveDaysWhenStreakAlive(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db := newP129DB(t)
	userID := store.ScopedUserID(1, "p129-active-days")
	today := now.Format("2006-01-02")
	if err := db.SetRelationState(1, userID, store.RelationState{
		Stage: "熟络", ActiveDays: 6, StreakDays: 0, LastActiveDate: today,
	}); err != nil {
		t.Fatal(err)
	}
	score, reason := proactiveScore(db, 1, userID, now, false)
	if score != 3 || reason != "这几天聊得正顺，想接着说说" {
		t.Fatalf("today active days = %d/%q, want 3/这几天聊得正顺，想接着说说", score, reason)
	}

	if err := db.SetRelationState(1, userID, store.RelationState{
		Stage: "熟络", ActiveDays: 6, StreakDays: 0,
		LastActiveDate: now.AddDate(0, 0, -1).Format("2006-01-02"),
	}); err != nil {
		t.Fatal(err)
	}
	if score, reason := proactiveScore(db, 1, userID, now, false); score != 3 || reason != "这几天聊得正顺，想接着说说" {
		t.Fatalf("yesterday active days = %d/%q, want 3/这几天聊得正顺，想接着说说", score, reason)
	}

	if err := db.SetRelationState(1, userID, store.RelationState{
		Stage: "熟络", ActiveDays: 6, StreakDays: 0,
		LastActiveDate: now.AddDate(0, 0, -5).Format("2006-01-02"),
	}); err != nil {
		t.Fatal(err)
	}
	if score, reason := proactiveScore(db, 1, userID, now, false); score != 0 || reason != "" {
		t.Fatalf("stale active days scored: %d/%q", score, reason)
	}
}

// P1-21④：多条高权重事件只取最高一条，不叠加。
func TestP129ScoreDoesNotStackMultipleTriggers(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db := newP129DB(t)
	userID := store.ScopedUserID(1, "p129-no-stack")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	today := now.Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: yesterday, Title: "低权重", Kind: "life", Stage: "trigger", Status: "active",
			Weight: 2, ActivateAt: now.Add(-2 * time.Hour), ExpiresDay: today},
		{Day: yesterday, Title: "高权重", Kind: "work", Stage: "trigger", Status: "active",
			Weight: 3, ActivateAt: now.Add(-2 * time.Hour), ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	score, reason := proactiveScore(db, 1, userID, now, false)
	if score != 4 || reason != "高权重" {
		t.Fatalf("score/reason = %d/%q, want 4/高权重", score, reason)
	}
}

// P1-21④ 生成侧：示例权重与三级口径必须同时存在；改回 1 或删掉说明都要红。
func TestP129ZPlanPromptKeepsWeightGuide(t *testing.T) {
	src, err := os.ReadFile("oxyz_nightly.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	for _, needle := range []string{
		`"weight":2`,
		"1=日常小事",
		"2=值得主动提一句",
		"3=今天绕不开",
	} {
		if !strings.Contains(text, needle) {
			t.Fatalf("oxyz_nightly.go 缺少权重口径 %q", needle)
		}
	}
}

func TestP129ClampZEventWeight(t *testing.T) {
	cases := []struct {
		in   int
		want int
	}{
		{-1, 1},
		{0, 1},
		{1, 1},
		{2, 2},
		{3, 3},
		{4, 3},
		{99, 3},
	}
	for _, tc := range cases {
		if got := clampZEventWeight(tc.in); got != tc.want {
			t.Fatalf("clampZEventWeight(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
