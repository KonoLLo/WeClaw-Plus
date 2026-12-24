package messaging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestProactiveBoundaryReliabilityAcrossDays(t *testing.T) {
	now := gateNow()
	for _, age := range []time.Duration{24 * time.Hour, 8 * 24 * time.Hour} {
		t.Run(age.String(), func(t *testing.T) {
			db, userID := newGateEnv(t, "fixture-dnd-"+age.String(), now, 7*time.Hour, true)
			if err := db.SaveProactiveState(1, userID, store.ProactiveState{Day: now.AddDate(0, 0, -1).Format("2006-01-02"), Cap: 5, Count: 2, MuteReason: "别打扰我", MuteAt: now.Add(-age)}); err != nil {
				t.Fatal(err)
			}
			r := runGateTick(t, db, now, `{"send":true,"text":"fixture"}`, nil, db.ListArchiveUsers, nil)
			if r.sendCalls != 0 || r.stub.prompt != "" {
				t.Fatalf("boundary ignored: model=%v sends=%d", r.stub.prompt != "", r.sendCalls)
			}
			state, _, err := db.GetProactiveState(1, userID)
			if err != nil || state.MuteReason != "别打扰我" || !state.MuteAt.Equal(now.Add(-age)) {
				t.Fatalf("boundary lost: %+v, %v", state, err)
			}
		})
	}
}

type boundaryArrivesAgent struct {
	proactiveStub
	record func()
}

func (a *boundaryArrivesAgent) ChatClean(_ context.Context, _ string) (string, error) {
	a.record()
	return `{"send":true,"text":"fixture"}`, nil
}

func TestProactiveBoundaryReliabilityRecheckAfterModel(t *testing.T) {
	now := gateNow()
	db, userID := newGateEnv(t, "fixture-dnd-during-model", now, 7*time.Hour, true)
	ag := &boundaryArrivesAgent{record: func() {
		if err := db.SaveProactiveState(1, userID, store.ProactiveState{Day: now.Format("2006-01-02"), Cap: 5, MuteReason: "别打扰我", MuteAt: now}); err != nil {
			t.Fatal(err)
		}
	}}
	sends := 0
	runProactiveOnceAt(db, func(int64) agent.Agent { return ag }, func(int64) string { return "" }, func(int64, string, string) error { sends++; return nil }, nil, time.Local, now, db.ListArchiveUsers, defaultProactiveLimits())
	state, _, err := db.GetProactiveState(1, userID)
	if err != nil || sends != 0 || state.MuteReason != "别打扰我" {
		t.Fatalf("boundary overwritten or send invoked: sends=%d state=%+v err=%v", sends, state, err)
	}
}

func TestProactiveBoundaryReliabilityStateReadFailureStops(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "fixture-dnd-read", now, 7*time.Hour, true)
	if _, err := db.SQL().Exec(`DROP TABLE oxyz_proactive_state`); err != nil {
		t.Fatal(err)
	}
	r := runGateTick(t, db, now, `{"send":true,"text":"fixture"}`, nil, db.ListArchiveUsers, nil)
	if r.sendCalls != 0 || r.stub.prompt != "" {
		t.Fatalf("state read failed but model or send invoked")
	}
}

func TestProactiveBoundaryReliabilityStateWriteFailureStops(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "fixture-dnd-write", now, 7*time.Hour, true)
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_proactive_write BEFORE INSERT ON oxyz_proactive_state BEGIN SELECT RAISE(ABORT,'fixture reject'); END`); err != nil {
		t.Fatal(err)
	}
	r := runGateTick(t, db, now, `{"send":true,"text":"fixture"}`, nil, db.ListArchiveUsers, nil)
	if r.sendCalls != 0 {
		t.Fatalf("state write failed but send invoked")
	}
}

func TestProactiveBoundaryReliabilityFailedSendDoesNotQueueUnsolicitedMessage(t *testing.T) {
	path := setupNotificationQueueTest(t)
	now := gateNow()
	db, _ := newGateEnv(t, "fixture-dnd-noqueue", now, 7*time.Hour, true)
	stub := &proactiveStub{reply: `{"send":true,"text":"fixture"}`}
	runProactiveOnceAt(db, func(int64) agent.Agent { return stub }, func(int64) string { return "fixture-bot" }, func(int64, string, string) error { return errors.New("fixture failure") }, nil, time.Local, now, db.ListArchiveUsers, defaultProactiveLimits())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("failed unsolicited message was queued: %v", err)
	}
}

func TestProactiveBoundaryReliabilityDayResetPreservesLastAttempt(t *testing.T) {
	now := gateNow()
	db, userID := newGateEnv(t, "fixture-dnd-last", now, 7*time.Hour, true)
	if err := db.SaveProactiveState(1, userID, store.ProactiveState{Day: now.AddDate(0, 0, -1).Format("2006-01-02"), Cap: 5, Count: 3, LastSent: now.Add(-30 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	r := runGateTick(t, db, now, `{"send":true,"text":"fixture"}`, nil, db.ListArchiveUsers, nil)
	if r.sendCalls != 0 || r.stub.prompt != "" {
		t.Fatalf("last send lost during reset")
	}
}

func TestProactiveBoundaryReliabilityExplicitResumeOnly(t *testing.T) {
	now := gateNow()
	db, userID := newGateEnv(t, "fixture-explicit", now, 7*time.Hour, true)
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetUsageStore(db)
	h.recordDNDBoundary(userID, "别打扰我")
	h.recordDNDBoundary(userID, "普通聊天，今天还好吗")
	state, ok, err := db.GetProactiveState(1, userID)
	if err != nil || !ok || state.MuteReason != "别打扰我" {
		t.Fatalf("ordinary chat cleared boundary: %+v %v", state, err)
	}
	h.recordDNDBoundary(userID, "恢复主动消息")
	state, ok, err = db.GetProactiveState(1, userID)
	if err != nil || !ok || state.MuteReason != "" || !state.MuteAt.IsZero() {
		t.Fatalf("explicit resume did not clear boundary: %+v %v", state, err)
	}
}

func TestProactiveBoundaryReliabilityFailedBoundaryWriteRemainsSuppressed(t *testing.T) {
	now := gateNow()
	db, userID := newGateEnv(t, "fixture-write-dnd", now, 7*time.Hour, true)
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetUsageStore(db)
	key := proactiveBoundaryKey{db, 1, userID}
	t.Cleanup(func() { proactiveBoundaryUncertain.Delete(key) })
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_boundary BEFORE INSERT ON oxyz_proactive_state BEGIN SELECT RAISE(ABORT,'fixture reject boundary'); END`); err != nil {
		t.Fatal(err)
	}
	h.recordDNDBoundary(userID, "别打扰我")
	if _, err := db.SQL().Exec(`DROP TRIGGER reject_boundary`); err != nil {
		t.Fatal(err)
	}
	r := runGateTick(t, db, now, `{"send":true,"text":"fixture"}`, nil, db.ListArchiveUsers, nil)
	if r.sendCalls != 0 || r.stub.prompt != "" {
		t.Fatal("failed boundary write was ignored after database recovered")
	}
	h.recordDNDBoundary(userID, "普通聊天")
	if _, failed := proactiveBoundaryUncertain.Load(key); !failed {
		t.Fatal("normal chat cleared uncertain mute")
	}
	h.recordDNDBoundary(userID, "别打扰我")
	if _, failed := proactiveBoundaryUncertain.Load(key); failed {
		t.Fatal("successfully persisted boundary should replace transient guard")
	}
	state, _, err := db.GetProactiveState(1, userID)
	if err != nil || state.MuteReason != "别打扰我" {
		t.Fatalf("boundary not saved: %+v %v", state, err)
	}
}

func TestProactiveBoundaryReliabilityPersistsAfterReopen(t *testing.T) {
	now := gateNow()
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	userID := store.ScopedUserID(1, "fixture-restart")
	if err := db.SetProactiveBoundary(1, userID, "别打扰我", now.AddDate(0, 0, -2).Format("2006-01-02"), now.AddDate(0, 0, -2), 5); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	seedGateUser(t, reopened, "fixture-restart", now, 7*time.Hour, true)
	r := runGateTick(t, reopened, now, `{"send":true,"text":"fixture"}`, nil, reopened.ListArchiveUsers, nil)
	if r.sendCalls != 0 || r.stub.prompt != "" {
		t.Fatal("restart lost durable boundary")
	}
}

func TestProactiveBoundaryReliabilityRecordsBeforeModelReady(t *testing.T) {
	setupNotificationQueueTest(t)
	db := openGateDB(t)
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetUsageStore(db)
	h.SetAllowedUsers([]string{"user"})
	client, _ := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("别打扰我"))
	state, ok, err := db.GetProactiveState(1, store.ScopedUserID(1, "user"))
	if err != nil || !ok || state.MuteReason != "别打扰我" {
		t.Fatalf("missing ingress boundary: %+v %v", state, err)
	}
}

func TestProactiveBoundaryReliabilityIngressReportsUnsavedPreference(t *testing.T) {
	setupNotificationQueueTest(t)
	db := openGateDB(t)
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetUsageStore(db)
	h.SetAllowedUsers([]string{"user"})
	key := proactiveBoundaryKey{db, 1, store.ScopedUserID(1, "user")}
	t.Cleanup(func() { proactiveBoundaryUncertain.Delete(key) })
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_ingress_boundary BEFORE INSERT ON oxyz_proactive_state BEGIN SELECT RAISE(ABORT,'fixture private error'); END`); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("别打扰我"))
	texts := probe.snapshot()
	if len(texts) != 1 || !strings.Contains(texts[0], "未能保存") || strings.Contains(texts[0], "fixture private error") {
		t.Fatalf("incorrect notice: %q", texts)
	}
	if _, failed := proactiveBoundaryUncertain.Load(key); !failed {
		t.Fatal("unsaved preference did not suppress sending")
	}
}
