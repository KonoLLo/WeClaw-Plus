package messaging

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func ensureActiveTestAccount(t *testing.T, db *store.DB, id int64) {
	t.Helper()
	now := time.Now().Unix()
	if _, err := db.SQL().Exec(`INSERT OR IGNORE INTO accounts(id,bot_id,owner_user_id,display_name,is_admin,status,created_at,updated_at)
		VALUES(?,?,?,?,0,'active',?,?)`, id, fmt.Sprintf("bot-test-%d", id), "", "test", now, now); err != nil {
		t.Fatalf("register test account %d: %v", id, err)
	}
}

// P1-21：min_gap 读的是“上次入站活动”，不是“上次主动发出”。
// 这四根针把取数对象、闸门顺序、同步写路径、异步写路径分别钉住。
func TestP121MinGapReadsInboundActivityNotLastProactiveSend(t *testing.T) {
	t.Run("last_sent_recent_but_inbound_old_passes", func(t *testing.T) {
		now := gateNow()
		db, userID := newGateEnv(t, "p121-gap-old", now, 7*time.Hour, true)
		if err := db.SaveProactiveState(1, userID, store.ProactiveState{
			Day: now.Format("2006-01-02"), Cap: 5, Count: 0, LastSent: now.Add(-2 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		// 上次主动发出只有 2h，但上次入站已 7h：min_gap 必须按入站放行。
		assertPassed(t, runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil))
	})

	t.Run("last_sent_old_but_inbound_recent_blocks", func(t *testing.T) {
		now := gateNow()
		db, userID := newGateEnv(t, "p121-gap-recent", now, time.Hour, true)
		if err := db.SaveProactiveState(1, userID, store.ProactiveState{
			Day: now.Format("2006-01-02"), Cap: 5, Count: 0, LastSent: now.Add(-7 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		// 上次主动发出已 7h，但上次入站只有 1h：min_gap 必须按入站挡住。
		assertOnlyGate(t, runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil), proactiveGateMinGap)
	})
}

// 闸门顺序：daily_cap → min_interval → min_gap → low_score；全门通过后只有一条放行路径。
func TestP121GateOrderAndSingleReleasePath(t *testing.T) {
	now := gateNow()

	t.Run("daily_cap_before_min_interval_and_min_gap", func(t *testing.T) {
		db, userID := newGateEnv(t, "p121-order-cap", now, 5*time.Hour, true)
		if err := db.SaveProactiveState(1, userID, store.ProactiveState{
			Day: now.Format("2006-01-02"), Cap: 5, Count: 5, LastSent: now.Add(-30 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		assertOnlyGate(t, runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil), proactiveGateDailyCap)
	})

	t.Run("min_interval_before_min_gap", func(t *testing.T) {
		db, userID := newGateEnv(t, "p121-order-interval", now, 5*time.Hour, true)
		if err := db.SaveProactiveState(1, userID, store.ProactiveState{
			Day: now.Format("2006-01-02"), Cap: 5, Count: 0, LastSent: now.Add(-30 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		assertOnlyGate(t, runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil), proactiveGateMinInterval)
	})

	t.Run("min_gap_before_low_score", func(t *testing.T) {
		db, _ := newGateEnv(t, "p121-order-gap", now, 5*time.Hour, false)
		assertOnlyGate(t, runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil), proactiveGateMinGap)
	})

	t.Run("all_gates_pass_has_one_release_path", func(t *testing.T) {
		db, _ := newGateEnv(t, "p121-order-pass", now, 7*time.Hour, true)
		assertPassed(t, runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil))
	})
}

// 同步写路径：入站消息必须刷新 user_activity，否则 min_gap 永远看旧值。
func TestP121InboundMessageRefreshesLastActivity(t *testing.T) {
	db := openGateDB(t)
	ensureActiveTestAccount(t, db, 7)
	h := newAgentErrorHandler(t, &proactiveStub{reply: "好"})
	h.SetUsageStore(db)
	client, _ := newOutboundClient(t)

	before := time.Now().Add(-2 * time.Second)
	h.HandleMessage(context.Background(), client, plainUserMessage("在吗"))

	seen, ok, err := db.LastActivity(7, store.ScopedUserID(7, "user"))
	if err != nil || !ok {
		t.Fatalf("入站后 user_activity 未落库：ok=%v err=%v", ok, err)
	}
	if seen.Before(before) {
		t.Fatalf("入站没有刷新 last_seen_at：seen=%v before=%v", seen, before)
	}
}

// 异步写路径：主动发出后必须落 LastSent；下一轮先被 min_interval 挡住，
// 而不是继续用旧的入站 gap 放行。
func TestP121ProactiveSendWritesLastSentAndBlocksNextTick(t *testing.T) {
	now := gateNow()
	db, userID := newGateEnv(t, "p121-write-sent", now, 7*time.Hour, true)

	first := runGateTick(t, db, now, `{"send":true,"text":"主动一句"}`, nil, db.ListArchiveUsers, nil)
	if first.sendCalls != 1 || first.report.Stats.Passed != 1 || first.report.Stats.exit(proactiveExitSent) != 1 {
		t.Fatalf("首轮放行读数不对：send=%d passed=%d sent=%d", first.sendCalls, first.report.Stats.Passed, first.report.Stats.exit(proactiveExitSent))
	}
	state, ok, err := db.GetProactiveState(1, userID)
	if err != nil || !ok || state.Count != 1 || !state.LastSent.Equal(now) {
		t.Fatalf("主动发出后 proactive_state 未落对：state=%+v ok=%v err=%v", state, ok, err)
	}

	second := runGateTick(t, db, now.Add(time.Hour), `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil)
	assertOnlyGate(t, second, proactiveGateMinInterval)
}
