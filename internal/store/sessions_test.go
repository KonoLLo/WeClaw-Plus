package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestChatSessionLifecycle(t *testing.T) {
	db := openTestDB(t)
	first, err := db.CreateChatSession(1, "account:1/user:u1", "今天老板又改需求了，好烦")
	if err != nil {
		t.Fatal(err)
	}
	current, found, err := db.CurrentChatSession(1, "account:1/user:u1")
	if err != nil || !found || current.ID != first.ID {
		t.Fatalf("current = %+v found=%v err=%v", current, found, err)
	}
	if err := db.AppendChatSessionMessage(1, first.ID, "user", "今天老板又改需求了，好烦"); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendChatSessionMessage(1, first.ID, "assistant", "太折腾了，先喝口水"); err != nil {
		t.Fatal(err)
	}

	if err := db.EndChatSession(1, "account:1/user:u1", first.ID); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.CurrentChatSession(1, "account:1/user:u1"); found {
		t.Fatal("ended session must not be current")
	}

	second, err := db.CreateChatSession(1, "account:1/user:u1", "换个话题")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID {
		t.Fatal("session ids must differ")
	}

	sessions, err := db.ListChatSessions(1, "account:1/user:u1", 10)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("list = %+v err=%v", sessions, err)
	}
	if sessions[0].ID != second.ID {
		t.Fatalf("latest session should come first: %+v", sessions)
	}
	if sessions[1].MessageCount != 2 {
		t.Fatalf("message count = %d", sessions[1].MessageCount)
	}

	if err := db.ReopenChatSession(1, "account:1/user:u1", first.ID); err != nil {
		t.Fatal(err)
	}
	messages, err := db.ChatSessionMessages(1, "account:1/user:u1", first.ID, 100)
	if err != nil || len(messages) != 2 || messages[0].Text == "" {
		t.Fatalf("messages = %+v err=%v", messages, err)
	}
	if messages[0].Role != "user" || messages[1].Role != "assistant" {
		t.Fatalf("message order broken: %+v", messages)
	}
	if messages[0].ID == 0 || messages[0].CreatedAt == 0 {
		t.Fatalf("message identity missing: %+v", messages[0])
	}

	suffix := first.ID[len(first.ID)-6:]
	hit, found, err := db.FindChatSession(1, "account:1/user:u1", suffix)
	if err != nil || !found || hit.ID != first.ID {
		t.Fatalf("find by suffix = %+v found=%v err=%v", hit, found, err)
	}
}

func TestChatSessionIsolationAndTitle(t *testing.T) {
	db := openTestDB(t)
	other, err := db.CreateChatSession(2, "account:2/user:u1", "另一个账号的会话")
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.CurrentChatSession(1, "account:2/user:u1"); found {
		t.Fatal("sessions must be isolated by account")
	}
	if _, found, _ := db.CurrentChatSession(2, "account:2/user:u9"); found {
		t.Fatal("sessions must be isolated by user")
	}
	if _, found, _ := db.FindChatSession(1, "account:2/user:u1", other.ID); found {
		t.Fatal("cross-account find must fail")
	}

	session, err := db.CreateChatSession(1, "account:1/user:u1", "")
	if err != nil {
		t.Fatal(err)
	}
	if session.Title != "新会话" {
		t.Fatalf("empty title = %q", session.Title)
	}
	if err := db.AppendChatSessionMessage(1, session.ID, "user", "帮我看看这个报错：connection refused"); err != nil {
		t.Fatal(err)
	}
	sessions, _ := db.ListChatSessions(1, "account:1/user:u1", 5)
	if len(sessions) != 1 || sessions[0].Title != "帮我看看这个报错：connection …" {
		t.Fatalf("title backfill = %q", sessions[0].Title)
	}

	if err := db.DeleteUserChatSessions(2, "account:2/user:u1"); err != nil {
		t.Fatal(err)
	}
	if list, _ := db.ListChatSessions(2, "account:2/user:u1", 5); len(list) != 0 {
		t.Fatalf("delete left sessions: %+v", list)
	}
	if list, _ := db.ListChatSessions(1, "account:1/user:u1", 5); len(list) != 1 {
		t.Fatal("delete leaked into another account")
	}
}

func TestRelationStateRoundTripKeepsNewFields(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().Truncate(time.Second)
	state := RelationState{
		Stage: "知己", Exp: 420, LastExp: 410, LastSeen: now,
		TodayDate: "2026-11-30", TodayGain: 22, DeepTalks: 4, DeepDays: 3,
		Moments: 9, MomentDays: 6, StreakDays: 5, Reconciliations: 2,
		ActiveDays: 18, LastActiveDate: "2026-11-30", LastDeepDate: "2026-11-29",
		LastMomentDate: "2026-11-30", WarmUntil: now.Add(time.Hour),
		LastConflictAt: now.Add(-time.Hour), LastReconcileAt: now, Conflicts: 3,
	}
	if err := db.SetRelationState(1, "account:1/user:u1", state); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.GetRelationState(1, "account:1/user:u1")
	if err != nil || !ok {
		t.Fatalf("load: ok=%v err=%v", ok, err)
	}
	if got.TodayGain != 22 || got.DeepTalks != 4 || got.DeepDays != 3 || got.Moments != 9 ||
		got.MomentDays != 6 || got.StreakDays != 5 || got.Reconciliations != 2 ||
		got.ActiveDays != 18 || got.Conflicts != 3 {
		t.Fatalf("fields lost: %+v", got)
	}
	if !got.WarmUntil.Equal(state.WarmUntil) || got.TodayDate != state.TodayDate || got.LastMomentDate != state.LastMomentDate {
		t.Fatalf("times lost: %+v", got)
	}
	if err := db.DeleteRelationState(1, "account:1/user:u1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.GetRelationState(1, "account:1/user:u1"); ok {
		t.Fatal("delete relation state failed")
	}
}
