package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openLifecycleDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "lifecycle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func eventStatus(t *testing.T, db *DB, accountID int64, userID string, id int64) string {
	t.Helper()
	events, err := db.ListZEvents(accountID, userID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.ID == id {
			return event.Status
		}
	}
	t.Fatalf("event %d not found", id)
	return ""
}

func TestAdvanceZEventLifecycleActivatesAndExpires(t *testing.T) {
	db := openLifecycleDB(t)
	day := "2026-12-03"
	if err := db.InsertZEvents(1, "u1", []ZEvent{{
		Day: day, Title: "面试", Stage: "trigger", ExpiresDay: day,
	}}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	stats, err := db.AdvanceZEventLifecycle(1, "u1", day, now)
	if err != nil || stats.Activated != 1 {
		t.Fatalf("stats=%#v err=%v", stats, err)
	}
	events, _ := db.ListZEvents(1, "u1", "")
	if events[0].Status != "active" {
		t.Fatalf("status=%q", events[0].Status)
	}
	stats, err = db.AdvanceZEventLifecycle(1, "u1", "2026-12-04", now.AddDate(0, 0, 1))
	if err != nil || stats.Done != 1 {
		t.Fatalf("expire stats=%#v err=%v", stats, err)
	}
	if got := eventStatus(t, db, 1, "u1", events[0].ID); got != "done" {
		t.Fatalf("expired status=%q", got)
	}
}

func TestAdvanceZEventLifecycleHandlesNegativeActivateAt(t *testing.T) {
	db := openLifecycleDB(t)
	day := "2026-12-03"
	if err := db.InsertZEvents(1, "u1", []ZEvent{{
		Day: day, Title: "旧事件", Stage: "trigger", ExpiresDay: "2026-12-04",
		ActivateAt: time.Time{},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE z_event_pool SET activate_at=-62135596800`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	if _, err := db.AdvanceZEventLifecycle(1, "u1", day, now); err != nil {
		t.Fatal(err)
	}
	events, _ := db.ListZEvents(1, "u1", "")
	if events[0].Status != "active" {
		t.Fatalf("negative activate_at stuck: %q", events[0].Status)
	}
}

func TestAdvanceZEventLifecycleCancelsFutureExpired(t *testing.T) {
	db := openLifecycleDB(t)
	day := "2026-12-03"
	if err := db.InsertZEvents(1, "u1", []ZEvent{{
		Day: day, Title: "未来事件", Stage: "trigger", ExpiresDay: day,
		ActivateAt: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
	}}); err != nil {
		t.Fatal(err)
	}
	stats, err := db.AdvanceZEventLifecycle(1, "u1", "2026-12-04", time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))
	if err != nil || stats.Cancelled != 1 {
		t.Fatalf("stats=%#v err=%v", stats, err)
	}
	events, _ := db.ListZEvents(1, "u1", "")
	if events[0].Status != "cancelled" {
		t.Fatalf("status=%q", events[0].Status)
	}
}

func TestAdvanceZEventLifecycleNonChainEndsAsDone(t *testing.T) {
	db := openLifecycleDB(t)
	day := "2026-12-03"
	if err := db.InsertZEvents(1, "u1", []ZEvent{{
		Day: day, Title: "自由活动", Stage: "trigger", // no chain, no expires
	}}); err != nil {
		t.Fatal(err)
	}
	stats, err := db.AdvanceZEventLifecycle(1, "u1", "2026-12-05", time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC))
	if err != nil || stats.Done != 1 {
		t.Fatalf("stats=%#v err=%v", stats, err)
	}
	events, _ := db.ListZEvents(1, "u1", "")
	if events[0].Status != "done" {
		t.Fatalf("non-chain expired status=%q", events[0].Status)
	}
}

func TestAdvanceZEventLifecycleChainEmptyExpiryWarnsNoWrite(t *testing.T) {
	db := openLifecycleDB(t)
	day := "2026-12-03"
	if err := db.InsertZEvents(1, "u1", []ZEvent{{
		Day: day, Title: "异常链", Stage: "trigger", ChainID: "c1", ChainOpen: true,
	}}); err != nil {
		t.Fatal(err)
	}
	stats, err := db.AdvanceZEventLifecycle(1, "u1", day, time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC))
	if err != nil || stats.Invalid != 1 {
		t.Fatalf("stats=%#v err=%v", stats, err)
	}
	events, _ := db.ListZEvents(1, "u1", "")
	if events[0].Status != "pending" {
		t.Fatalf("empty chain expiry changed status: %q", events[0].Status)
	}
}

func TestAdvanceChainImpactIdempotentAndClamp(t *testing.T) {
	db := openLifecycleDB(t)
	day := "2026-12-03"
	if err := db.SaveZState(1, "u1", ZState{CurrentActivity: "值班", PhysicalEnergy: 15}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, "u1", YState{Valence: 0.5, Energy: 80}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, "u1", []ZEvent{{
		Day: day, Title: "嗓子疼", Stage: "trigger", ChainID: "c1", ChainStep: 1,
		ChainOpen: true, ExpiresDay: "2026-12-04",
	}}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	if _, err := db.AdvanceZEventLifecycle(1, "u1", day, now); err != nil {
		t.Fatal(err)
	}
	zState, _, _ := db.GetZState(1, "u1")
	if zState.PhysicalEnergy != 10 {
		t.Fatalf("energy clamp=%d, want 10", zState.PhysicalEnergy)
	}
	if _, err := db.AdvanceZEventLifecycle(1, "u1", day, now); err != nil {
		t.Fatal(err)
	}
	zState, _, _ = db.GetZState(1, "u1")
	if zState.PhysicalEnergy != 10 {
		t.Fatalf("impact repeated: %d", zState.PhysicalEnergy)
	}
}

func TestCloseEventChainStatuses(t *testing.T) {
	db := openLifecycleDB(t)
	if err := db.InsertZEvents(1, "u1", []ZEvent{
		{Day: "2026-12-03", Title: "淋雨", Stage: "trigger", ChainID: "c1", ChainStep: 0, ChainOpen: true, ExpiresDay: "2026-12-08"},
		{Day: "2026-12-04", Title: "嗓子疼", Stage: "trigger", ChainID: "c1", ChainStep: 1, ChainOpen: true, ExpiresDay: "2026-12-08"},
		{Day: "2026-12-05", Title: "发烧", Stage: "trigger", ChainID: "c1", ChainStep: 2, ChainOpen: true, ExpiresDay: "2026-12-08"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdvanceZEventLifecycle(1, "u1", "2026-12-03", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := db.CloseEventChain(1, "u1", "c1"); err != nil {
		t.Fatal(err)
	}
	events, _ := db.ListZEvents(1, "u1", "")
	got := map[int]string{}
	for _, event := range events {
		got[event.ChainStep] = event.Status
	}
	if got[0] != "done" || got[1] != "cancelled" || got[2] != "cancelled" {
		t.Fatalf("statuses=%#v", got)
	}
	if chains, _ := db.ListOpenEventChains(1, "u1", "2026-12-03", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)); len(chains) != 0 {
		t.Fatalf("chain still open: %#v", chains)
	}
}

func TestListLifeEventFactsBetween(t *testing.T) {
	db := openLifecycleDB(t)
	if err := db.InsertZEvents(1, "u1", []ZEvent{
		{Day: "2026-12-05", Title: "煮了白米饭", Stage: "trigger", Status: "done"},
		{Day: "2026-12-05", Title: "刚出门", Stage: "trigger", Status: "active"},
		{Day: "2026-12-05", Title: "没去成", Stage: "trigger", Status: "cancelled"},
		{Day: "2026-12-06", Title: "不在窗口", Stage: "trigger", Status: "done"},
	}); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListLifeEventFactsBetween(1, "u1", "2026-12-05", "2026-12-06")
	if err != nil || len(events) != 2 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	for _, event := range events {
		if event.Status != "active" && event.Status != "done" {
			t.Fatalf("unexpected status in facts: %#v", event)
		}
	}
}

func TestLifeEventFactsAfterLifecycle(t *testing.T) {
	db := openLifecycleDB(t)
	if err := db.InsertZEvents(1, "u1", []ZEvent{{
		Day: "2026-12-02", Title: "煮了白米饭", Stage: "trigger",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdvanceZEventLifecycle(1, "u1", "2026-12-03", time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListLifeEventFactsBetween(1, "u1", "2026-12-02", "2026-12-03")
	if err != nil || len(events) != 1 || events[0].Title != "煮了白米饭" {
		t.Fatalf("real lifecycle fact missing: %#v err=%v", events, err)
	}
}

func TestZEventLifecycleCrossAccountIsolation(t *testing.T) {
	db := openLifecycleDB(t)
	if err := db.InsertZEvents(1, "u1", []ZEvent{{Day: "2026-12-03", Title: "a", Stage: "trigger", ExpiresDay: "2026-12-03"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(2, "u1", []ZEvent{{Day: "2026-12-03", Title: "b", Stage: "trigger", ExpiresDay: "2026-12-03"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdvanceZEventLifecycle(1, "u1", "2026-12-03", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	events2, _ := db.ListZEvents(2, "u1", "")
	if events2[0].Status != "pending" {
		t.Fatalf("account 2 touched: %q", events2[0].Status)
	}
}
