package messaging

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestReflectionWindows(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	m := &ReflectionManager{loc: loc}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, loc) // 周三

	day := m.dayWindow(now)
	if day.key != "2026-12-01" || !day.start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("day window = %+v", day)
	}
	if !day.dueAt.Equal(time.Date(2026, 12, 2, 3, 0, 0, 0, loc)) {
		t.Fatalf("day due = %v", day.dueAt)
	}

	week := m.weekWindow(now)
	if week.key != "2026-W48" || !week.start.Equal(time.Date(2026, 11, 23, 0, 0, 0, 0, loc)) {
		t.Fatalf("week window = %+v", week)
	}
	if !week.dueAt.Equal(time.Date(2026, 11, 30, 3, 30, 0, 0, loc)) {
		t.Fatalf("week due = %v", week.dueAt)
	}

	month := m.monthWindow(now)
	if month.key != "2026-11" || !month.start.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("month window = %+v", month)
	}
	if !month.dueAt.Equal(time.Date(2026, 12, 1, 4, 0, 0, 0, loc)) {
		t.Fatalf("month due = %v", month.dueAt)
	}
}

func TestReflectionFailRetrySchedule(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := &ReflectionManager{db: db, loc: time.Local}
	user := store.ArchiveUser{AccountID: 1, UserID: "account:1/user:u1"}
	window := reflectionWindow{kind: "day", key: "2026-11-29"}
	now := time.Now()

	m.fail(user, window, "第一次", now)
	state, _, _ := db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 1 || state.NextRetryAt.Sub(now) < 9*time.Minute {
		t.Fatalf("attempt1 state = %+v", state)
	}
	m.fail(user, window, "第二次", now)
	state, _, _ = db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 2 || state.NextRetryAt.Sub(now) < 29*time.Minute {
		t.Fatalf("attempt2 state = %+v", state)
	}
	m.fail(user, window, "第三次", now)
	state, _, _ = db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 3 || state.NextRetryAt.Sub(now) < 59*time.Minute {
		t.Fatalf("attempt3 state = %+v", state)
	}
	// 三次失败后不再自动重试。
	m.runDue(user, window, now.Add(2*time.Hour))
	state, _, _ = db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 3 {
		t.Fatalf("max attempts should stay 3, got %+v", state)
	}
}

type reflectionFakeAgent struct {
	fakeAgent
	reply string
}

func (f *reflectionFakeAgent) ChatClean(context.Context, string) (string, error) {
	return f.reply, nil
}

func TestReflectionExecuteWritesMemories(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	readDB, err := store.OpenReadOnly(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer readDB.Close()
	memory, err := NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	userID := "account:1/user:u1"
	if err := db.AppendArchive(1, userID, "user", "我好喜欢草莓冰淇淋啊", "", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	reply := `{"memories":[{"text":"用户喜欢草莓冰淇淋","category":"profile","layer":"profile","basis":"explicit","confidence":0.85,"occurrences":1}]}`
	m := NewReflectionManager(db, readDB, memory, func(int64) agent.Agent {
		return &reflectionFakeAgent{reply: reply}
	}, func(int64) string { return "" }, time.Local, 20000)

	now := time.Now().In(time.Local)
	window := reflectionWindow{
		kind:  "day",
		key:   now.AddDate(0, 0, -1).Format("2006-01-02"),
		start: now.AddDate(0, 0, -1),
		end:   now,
		dueAt: now.Add(-time.Hour),
	}
	m.execute(store.ArchiveUser{AccountID: 1, UserID: userID}, window)

	list := memory.List(userID)
	if len(list) != 1 || list[0].Text != "用户喜欢草莓冰淇淋" || list[0].Layer != "profile" {
		t.Fatalf("reflection did not write memory: %+v", list)
	}
	state, ok, err := db.GetReflectionState(1, userID, "day", window.key)
	if err != nil || !ok || state.Status != "done" {
		t.Fatalf("reflection state = %+v ok=%v err=%v", state, ok, err)
	}
}
