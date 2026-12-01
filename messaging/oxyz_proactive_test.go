package messaging

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestProactiveMuteFactKeepsUserWordsWithoutJudging(t *testing.T) {
	now := testReminderNow()
	got := proactiveMuteFact(store.ProactiveState{
		MuteReason: "等会不要打扰我",
		MuteAt:     now.Add(-2 * time.Hour),
	}, now)
	if !strings.Contains(got, "等会不要打扰我") || !strings.Contains(got, "2 小时前") {
		t.Fatalf("mute fact lost user words or age: %q", got)
	}
	for _, judged := range []string{"真心", "口是心非", "不发", "需要空间"} {
		if strings.Contains(got, judged) {
			t.Fatalf("mute fact must stay factual, found judgement %q in %q", judged, got)
		}
	}
}

func TestProactiveMuteFactExpiresAsStale(t *testing.T) {
	now := testReminderNow()
	if got := proactiveMuteFact(store.ProactiveState{MuteReason: "别烦我", MuteAt: now.Add(-8 * 24 * time.Hour)}, now); got != "" {
		t.Fatalf("8-day-old boundary should not be injected: %q", got)
	}
	if got := proactiveMuteFact(store.ProactiveState{MuteReason: "别烦我"}, now); got != "" {
		t.Fatalf("missing mute_at should yield nothing: %q", got)
	}
}

func TestDetectDNDMatchesAndReleases(t *testing.T) {
	if _, ok := detectDND("让我静静"); !ok {
		t.Fatal("让我静静 should be recorded as a boundary")
	}
	if _, ok := detectDND("今天好累，想早点睡"); ok {
		t.Fatal("ordinary tiredness must not be claimed as DND")
	}
}

func TestProactiveScoreStopsAfterReconcile(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := testReminderNow()
	userID := store.ScopedUserID(1, "wx-u")

	conflictAt := now.Add(-48 * time.Hour)
	if err := db.SetRelationState(1, userID, store.RelationState{LastConflictAt: conflictAt, LastReconcileAt: conflictAt.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if score, reason := proactiveScore(db, 1, userID, now, false); score != 0 || reason != "" {
		t.Fatalf("reconciled conflict still scores: %d %q", score, reason)
	}

	if err := db.SetRelationState(1, userID, store.RelationState{LastConflictAt: conflictAt}); err != nil {
		t.Fatal(err)
	}
	score, reason := proactiveScore(db, 1, userID, now, false)
	if score != 3 || !strings.Contains(reason, "争执") {
		t.Fatalf("unreconciled 48h conflict should score 3: %d %q", score, reason)
	}

	// 刚冲突不到 24h：不给求和分。
	if err := db.SetRelationState(1, userID, store.RelationState{LastConflictAt: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if score, _ := proactiveScore(db, 1, userID, now, false); score != 0 {
		t.Fatalf("fresh conflict should not score yet: %d", score)
	}
}

func TestProactiveRelationFactAndLastChat(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := testReminderNow()
	userID := store.ScopedUserID(1, "wx-u")

	relation, lastChat := proactiveRelationFact(db, 1, userID, now)
	if relation != "" || lastChat != "" {
		t.Fatalf("empty state should give no facts: %q %q", relation, lastChat)
	}

	if err := db.SetRelationState(1, userID, store.RelationState{ActiveDays: 12, StreakDays: 3, CooldownUntil: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if relation, _ := proactiveRelationFact(db, 1, userID, now); !strings.Contains(relation, "冷静期") {
		t.Fatalf("cooling relation fact = %q", relation)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{ActiveDays: 12, WarmUntil: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if relation, _ := proactiveRelationFact(db, 1, userID, now); !strings.Contains(relation, "刚和好") {
		t.Fatalf("warm relation fact = %q", relation)
	}

	base := now.Add(-3 * time.Hour)
	for i, line := range []struct{ role, text string }{
		{"user", "第一句不该出现"},
		{"assistant", "第二句"},
		{"user", "我明天有个大考好紧张"},
	} {
		if err := db.AppendArchive(1, userID, line.role, line.text, "", base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	_, lastChat = proactiveRelationFact(db, 1, userID, now)
	if strings.Contains(lastChat, "第一句") {
		t.Fatalf("should only keep the latest two lines: %q", lastChat)
	}
	if !strings.Contains(lastChat, "大考") || !strings.Contains(lastChat, "第二句") {
		t.Fatalf("last chat fact = %q", lastChat)
	}
	if strings.Index(lastChat, "第二句") > strings.Index(lastChat, "大考") {
		t.Fatalf("facts should stay chronological: %q", lastChat)
	}
}
