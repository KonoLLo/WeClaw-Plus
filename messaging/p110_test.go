package messaging

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// P1-10：想念分支 +2 低于门槛 3，单条永不过线。改 +3 后必须能“独享过线”，
// 且 dormant（>72h 沉默）仍要把它压回线下——两根针分别钓两个形状。
func TestProactiveMissingScorePassesAlone(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	userID := store.ScopedUserID(1, "wx-p110-alone")
	// 本针只验分值；活跃形状由 F4（TestProactiveMissBonusRequiresLiveStreak）钉住。
	// 这里显式写今天，避免走“旧数据/未知”分支。
	if err := db.SetRelationState(1, userID, store.RelationState{
		StreakDays:     3,
		LastActiveDate: time.Now().Format("2006-01-02"),
	}); err != nil {
		t.Fatal(err)
	}
	// 当天无事件、非 dormant：只看“想念”这一条能否独享过线。
	score, reason := proactiveScore(db, 1, userID, time.Now(), false)
	if score != 3 {
		t.Fatalf("想念独享 score = %d, want 3（+2 会永远过不了 proactiveAskScore=3）", score)
	}
	if reason != "想找你说说话" {
		t.Fatalf("reason = %q, want 想找你说说话", reason)
	}
}

func TestProactiveMissingScoreAfterDormant(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	userID := store.ScopedUserID(1, "wx-p110-dormant")
	// 同 TestProactiveMissingScorePassesAlone：显式给今天，只验 dormant 扣分。
	if err := db.SetRelationState(1, userID, store.RelationState{
		StreakDays:     3,
		LastActiveDate: time.Now().Format("2006-01-02"),
	}); err != nil {
		t.Fatal(err)
	}
	// dormant=True：想念 +3 后仍要扣 2 ⇒ 1，不允许被其它分支凑成可发。
	score, _ := proactiveScore(db, 1, userID, time.Now(), true)
	if score != 1 {
		t.Fatalf("dormant 后想念 score = %d, want 1（3-2；dormant 惩罚必须保留）", score)
	}
}
