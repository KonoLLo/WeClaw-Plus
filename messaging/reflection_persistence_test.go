package messaging

import (
	"os"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func reflectionPersistenceWindow(now time.Time) reflectionWindow {
	return reflectionWindow{kind: "day", key: now.Format("2006-01-02"), start: now.Add(-2 * time.Hour), end: now.Add(time.Hour), dueAt: now.Add(-time.Minute)}
}

func TestReflectionPersistenceKeepsInputsOnStorageFailure(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		wantMemory    int
	}{
		{"memory", `CREATE TRIGGER reject_fixture BEFORE INSERT ON memory_entries BEGIN SELECT RAISE(ABORT,'fixture write failed'); END`, 0},
		{"tag", `CREATE TRIGGER reject_fixture BEFORE INSERT ON memory_traits BEGIN SELECT RAISE(ABORT,'fixture write failed'); END`, 1},
		{"highlight", `CREATE TRIGGER reject_fixture BEFORE UPDATE OF consumed ON signal_highlights BEGIN SELECT RAISE(ABORT,'fixture write failed'); END`, 1},
		{"completion", `CREATE TRIGGER reject_fixture BEFORE INSERT ON reflection_state WHEN NEW.status='done' BEGIN SELECT RAISE(ABORT,'fixture write failed'); END`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, db, userID, _ := newReflectionTestManager(t, `{"memories":[{"text":"用户喜欢蓝色杯子","category":"profile","layer":"profile","basis":"explicit","confidence":0.85,"emotion_tag":"开心"}]}`, nil)
			now := time.Now().In(time.Local)
			insertTestHighlight(t, db, userID, now)
			if err := db.AppendArchive(1, userID, "user", "我喜欢蓝色杯子", "", now.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			if _, err := db.SQL().Exec(tc.trigger); err != nil {
				t.Fatal(err)
			}
			window := reflectionPersistenceWindow(now)
			user := store.ArchiveUser{AccountID: 1, UserID: userID}
			m.executeAt(user, window, now)
			state, ok, err := db.GetReflectionState(1, userID, "day", window.key)
			if err != nil || !ok || state.Status != "failed" || state.Attempts != 1 {
				t.Errorf("storage error marked complete or unrecorded: state=%+v ok=%v err=%v", state, ok, err)
			}
			pending, err := db.ListPendingSignalHighlights(1, userID, 10)
			if err != nil || len(pending) != 1 {
				t.Errorf("storage error consumed input: pending=%+v err=%v", pending, err)
			}
			if got := len(m.memory.List(userID)); got != tc.wantMemory {
				t.Errorf("memory count=%d want %d", got, tc.wantMemory)
			}
			if t.Failed() {
				return
			}
			if _, err := db.SQL().Exec(`DROP TRIGGER reject_fixture`); err != nil {
				t.Fatal(err)
			}
			m.executeAt(user, window, now.Add(time.Hour))
			state, ok, err = db.GetReflectionState(1, userID, "day", window.key)
			if err != nil || !ok || state.Status != "done" {
				t.Fatalf("retry failed: %+v %v", state, err)
			}
			pending, err = db.ListPendingSignalHighlights(1, userID, 10)
			if err != nil || len(pending) != 0 {
				t.Fatalf("successful retry did not consume: %+v %v", pending, err)
			}
			if got := m.memory.List(userID); len(got) != 1 || got[0].Text != "用户喜欢蓝色杯子" {
				t.Fatalf("retry lost or duplicated memory: %+v", got)
			}
		})
	}
}

func TestReflectionPersistenceHighlightReadFailureStopsModel(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[]}`, nil)
	now := time.Now().In(time.Local)
	if err := db.AppendArchive(1, userID, "user", "我喜欢蓝色杯子", "", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`DROP TABLE signal_highlights`); err != nil {
		t.Fatal(err)
	}
	window := reflectionPersistenceWindow(now)
	m.executeAt(store.ArchiveUser{AccountID: 1, UserID: userID}, window, now)
	if len(ag.prompts) != 0 {
		t.Error("model called despite unreadable highlights")
	}
	state, ok, err := db.GetReflectionState(1, userID, "day", window.key)
	if err != nil || !ok || state.Status != "failed" {
		t.Fatalf("read failure marked done: %+v %v", state, err)
	}
}

func TestReflectionPersistencePendingStateBeforeModel(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[]}`, nil)
	now := time.Now().In(time.Local)
	insertTestHighlight(t, db, userID, now)
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_pending_fixture BEFORE INSERT ON reflection_state WHEN NEW.status='pending' BEGIN SELECT RAISE(ABORT,'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	window := reflectionPersistenceWindow(now)
	m.runDue(store.ArchiveUser{AccountID: 1, UserID: userID}, window, now)
	if len(ag.prompts) != 0 {
		t.Fatal("model called before durable pending state")
	}
	pending, err := db.ListPendingSignalHighlights(1, userID, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending input lost: %+v %v", pending, err)
	}
}

func TestReflectionPersistenceMissingMemoryStopsModel(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[{"text":"用户喜欢蓝色杯子"}]}`, nil)
	now := time.Now().In(time.Local)
	insertTestHighlight(t, db, userID, now)
	m.memory = nil
	window := reflectionPersistenceWindow(now)
	m.executeAt(store.ArchiveUser{AccountID: 1, UserID: userID}, window, now)
	if len(ag.prompts) != 0 {
		t.Fatal("model called without memory storage")
	}
	state, ok, err := db.GetReflectionState(1, userID, "day", window.key)
	if err != nil || !ok || state.Status != "failed" {
		t.Fatalf("missing store state: %+v %v", state, err)
	}
}

func TestReflectionPersistenceAccountReadFailureStopsRound(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[]}`, nil)
	now := time.Now().In(time.Local)
	if err := db.AppendArchive(1, userID, "user", "我喜欢蓝色杯子", "", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`ALTER TABLE accounts RENAME TO fixture_unavailable_accounts`); err != nil {
		t.Fatal(err)
	}
	m.tickAt(now)
	if len(ag.prompts) != 0 {
		t.Fatal("model called while account status unavailable")
	}
}

func TestReflectionPersistenceRetryWriteFailureDoesNotClaimTerminalNotice(t *testing.T) {
	path := setupNotificationQueueTest(t)
	m, db, userID, _ := newReflectionTestManager(t, `{"memories":[]}`, nil)
	now := time.Now().In(time.Local)
	window := reflectionPersistenceWindow(now)
	if err := db.SetReflectionState(1, userID, "day", window.key, "failed", reflectionMaxTries-1, now, "fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_failure_fixture BEFORE INSERT ON reflection_state WHEN NEW.status='failed' BEGIN SELECT RAISE(ABORT,'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	m.botFor = func(int64) string { return "fixture-bot" }
	m.fail(store.ArchiveUser{AccountID: 1, UserID: userID}, window, "stored failure fixture", now)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("terminal notification queued despite failed state write: %v", err)
	}
	state, ok, err := db.GetReflectionState(1, userID, "day", window.key)
	if err != nil || !ok || state.Attempts != reflectionMaxTries-1 {
		t.Fatalf("incorrect failed write state: %+v %v", state, err)
	}
}
