package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type proactiveStub struct {
	reply  string
	prompt string
}

func (s *proactiveStub) Chat(context.Context, string, string) (string, error) { return "", nil }
func (s *proactiveStub) ResetSession(context.Context, string) (string, error) { return "", nil }
func (s *proactiveStub) Info() agent.AgentInfo                                { return agent.AgentInfo{} }
func (s *proactiveStub) SetCwd(string)                                        {}
func (s *proactiveStub) ChatClean(_ context.Context, prompt string) (string, error) {
	s.prompt = prompt
	return s.reply, nil
}

func newProactiveEnv(t *testing.T, user string, now time.Time) (*store.DB, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	userID := store.ScopedUserID(1, user)
	if err := db.AppendArchive(1, userID, "user", "今天好累", "", now.Add(-7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.TouchActivity(1, userID, now.Add(-7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: now.Format("2006-01-02"), Title: "公司临时加班", Kind: "work", Stage: "trigger", Weight: 2,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{BaseTags: `{"base":"高冷"}`}, "test"); err != nil {
		t.Fatal(err)
	}
	return db, userID
}

func TestProactiveAdvancesEventLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-event-life", now)
	stub := &proactiveStub{reply: `{"send":false}`}
	runProactiveOnceAt(db, func(int64) agent.Agent { return stub }, func(int64) string { return "bot" },
		func(int64, string, string) error { return nil }, nil, time.Local, now)
	events, err := db.ListZEvents(1, userID, now.Format("2006-01-02"))
	if err != nil || len(events) == 0 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	if events[0].Status != "active" {
		t.Fatalf("proactive did not advance lifecycle: %q", events[0].Status)
	}
}

func TestNightlyAdvancesEventLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-nightly-life", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: `{"send":false}`}
	runNightlyOnce(context.Background(), db, func(int64) agent.Agent { return stub }, time.Local, false, config.LifeConfig{})
	events, err := db.ListZEvents(1, userID, today)
	if err != nil || len(events) == 0 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	if events[0].Status != "active" {
		t.Fatalf("nightly did not advance lifecycle: %q", events[0].Status)
	}
}

func TestProactiveSendsWhenModelApproves(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-approve", now)
	stub := &proactiveStub{reply: `{"send":true,"text":"加班别硬扛，记得喝水。"}`}
	var sent []string
	runProactiveOnceAt(db, func(int64) agent.Agent { return stub }, func(int64) string { return "bot" },
		func(_ int64, to, text string) error { sent = append(sent, to+"|"+text); return nil },
		nil, time.Local, now)
	if len(sent) != 1 || !strings.Contains(sent[0], "喝水") || !strings.Contains(sent[0], userID) {
		t.Fatalf("sent=%v prompt=%q", sent, stub.prompt)
	}
	state, ok, _ := db.GetProactiveState(1, userID)
	if !ok || state.Count != 1 {
		t.Fatalf("state=%+v ok=%v", state, ok)
	}
}

func TestProactiveRespectsModelDecline(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-decline", now)
	stub := &proactiveStub{reply: `{"send":false}`}
	called := 0
	runProactiveOnceAt(db, func(int64) agent.Agent { return stub }, func(int64) string { return "bot" },
		func(int64, string, string) error { called++; return nil }, nil, time.Local, now)
	if called != 0 {
		t.Fatalf("model declined but send called %d", called)
	}
	state, _, _ := db.GetProactiveState(1, userID)
	if state.Count != 0 {
		t.Fatalf("decline must not count: %+v", state)
	}
}

func TestProactiveDNDIsFactNotHardBlock(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-dnd", now)
	if err := db.SaveProactiveState(1, userID, store.ProactiveState{
		Day: now.Format("2006-01-02"), Cap: 5, MuteReason: "让我静静", MuteAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	stub := &proactiveStub{reply: `{"send":false}`}
	runProactiveOnceAt(db, func(int64) agent.Agent { return stub }, func(int64) string { return "bot" },
		func(int64, string, string) error { t.Fatal("declined model must not send"); return nil }, nil, time.Local, now)
	if !strings.Contains(stub.prompt, "让我静静") || !strings.Contains(stub.prompt, "口是心非") {
		t.Fatalf("DND fact missing from prompt: %q", stub.prompt)
	}
}

func TestProactiveQuietHoursSkipModel(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.Local)
	db, _ := newProactiveEnv(t, "wx-quiet", now)
	stub := &proactiveStub{reply: `{"send":true,"text":"不该出现"}`}
	runProactiveOnceAt(db, func(int64) agent.Agent { return stub }, func(int64) string { return "bot" },
		func(int64, string, string) error { t.Fatal("quiet hours must not send"); return nil }, nil, time.Local, now)
	if stub.prompt != "" {
		t.Fatal("quiet hours must not call model")
	}
}
