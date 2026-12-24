package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// Seed every companion table that is read through memDB but was missing from
// the original split inventory. Use real write APIs, not a synthetic schema.
func TestSplitDatabasePreservesCompanionContinuity(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "weclaw.db")
	splitDir := filepath.Join(dir, "split")
	db, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	const accountID int64 = 1
	const userID = "account:1/user:companion-fixture"
	const day = "2026-12-24"
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(db.SaveLifeProfile(accountID, userID, LifeProfile{
		WorldKind: "modern_human", RolesJSON: `["reader"]`, ResourcesJSON: "{}", NeedsJSON: "{}",
		CalendarJSON: "[]", RoutineHints: "evening walks", WealthState: "comfortable",
		HomeJSON: `{"place":"studio","day":"2026-12-24"}`, ItemsJSON: "[]",
	}))
	check(db.ReplaceLifeSchedule(accountID, userID, day, []LifeBlock{
		{BlockID: 1, StartMin: 540, EndMin: 600, Kind: "leisure", Title: "read in the garden", Visibility: "public"},
	}))
	check(db.SaveLifeState(accountID, userID, LifeState{
		Hydration: 71, Health: 91, Fatigue: 32, CurrentBlockID: 1,
		CurrentBlockTitle: "read in the garden", LastTick: now, Illness: "none",
		DramaCooldowns: map[string]time.Time{"weather": now},
	}))
	check(db.ReplaceLifeSocialTies(accountID, userID, []LifeSocialTie{
		{Name: "fictional friend", Role: "friend", Closeness: 45, LastContact: day, UpdatedAt: now},
	}))
	_, err = db.RecordLifeSocialEvent(accountID, userID, day, "fictional friend", "visit", "shared a book", "fixture", now)
	check(err)
	check(db.ReplaceLifePrivateFacts(accountID, userID, []LifePrivateFact{
		{Text: "fictional character enjoys reading", Visibility: "familiar", CreatedAt: now},
	}))
	check(db.SaveLifeWallet(accountID, userID, LifeWallet{
		Currency: LifeCurrencyDefault, BalanceCents: 50000, DailyCostCents: 2000,
		RentCents: 5000, RentDay: 1, LastSettledDay: day,
	}))
	_, err = db.SaveLifeJob(accountID, userID, LifeJob{
		Title: "bookshop assistant", Kind: "duty", IncomeCents: 100000, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1020, CreatedAt: now,
	})
	check(err)
	_, applied, err := db.ApplyLifeLedger(ctx, accountID, userID, LifeLedgerEntry{
		Day: day, AmountCents: -500, Category: "leisure", Description: "fictional book",
		Source: "fixture", RefKey: "fixture:book",
	})
	if err != nil || !applied {
		t.Fatalf("seed ledger applied=%v err=%v", applied, err)
	}
	check(db.EnqueueLifeDeadletter(ctx, accountID, userID, LifeLedgerEntry{
		Day: day, AmountCents: 300, Category: "gift", Source: "fixture", RefKey: "fixture:pending",
	}, "fixture pending"))
	check(db.MarkOXYZJobAt(accountID, userID, "z_plan", day, "done", now))
	check(db.SaveProactiveState(accountID, userID, ProactiveState{
		LastSent: now, Day: day, Cap: 3, Count: 1, MuteReason: "let me have some quiet time", MuteAt: now,
	}))
	_, _, err = db.EnsureWeeklyGoal(accountID, userID, "2026-W52", "finish reading", now)
	check(err)
	// The expected inventory is independent of splitMemoryTables: otherwise
	// deleting an entry from that list would also delete its assertion.
	expectedTables := []string{
		"life_profile", "life_schedule", "life_state", "life_social_ties",
		"life_social_events", "life_private_facts", "life_wallet", "life_jobs",
		"life_transactions", "life_ledger_deadletter", "oxyz_job_state", "oxyz_proactive_state",
	}
	expectedRows := make(map[string][][]any, len(expectedTables))
	for _, table := range expectedTables {
		expectedRows[table] = snapshotCompanionSplitRows(t, db.SQL(), table)
		if len(expectedRows[table]) == 0 {
			t.Fatalf("fixture for %s is empty", table)
		}
	}
	check(db.Close())

	// Work only on temp databases; preserve the original tables. Read using
	// the same OpenSplit layout as a running service and verify a rerun too.
	for pass := 1; pass <= 2; pass++ {
		report, err := SplitDatabase(SplitOptions{Source: source, Dir: splitDir})
		check(err)
		if report.Purged {
			t.Fatalf("pass %d unexpectedly purged source", pass)
		}
		split, err := OpenSplit(source, filepath.Join(splitDir, "memory.db"), filepath.Join(splitDir, "logs.db"))
		check(err)
		func() {
			defer split.Close()
			for _, table := range expectedTables {
				want := expectedRows[table]
				if got := snapshotCompanionSplitRows(t, split.memDB(), table); !reflect.DeepEqual(got, want) {
					t.Errorf("pass %d %s: target content differs (rows got=%d want=%d)", pass, table, len(got), len(want))
				}
				if got := snapshotCompanionSplitRows(t, split.SQL(), table); !reflect.DeepEqual(got, want) {
					t.Errorf("pass %d %s: original content was altered", pass, table)
				}
			}
			if profile, ok, err := split.GetLifeProfile(accountID, userID); err != nil || !ok || profile.RoutineHints != "evening walks" {
				t.Errorf("pass %d life profile unavailable through runtime getter: ok=%v err=%v", pass, ok, err)
			}
			if state, ok, err := split.GetProactiveState(accountID, userID); err != nil || !ok || state.MuteReason != "let me have some quiet time" || !state.MuteAt.Equal(now) || state.Count != 1 {
				t.Errorf("pass %d proactive state differs through runtime getter: ok=%v err=%v", pass, ok, err)
			}
			if !split.OXYZJobDone(accountID, userID, "z_plan", day) {
				t.Errorf("pass %d nightly job state lost", pass)
			}
			if goal, ok, err := split.GetWeeklyGoal(accountID, userID, "2026-W52"); err != nil || !ok || goal.Title != "finish reading" {
				t.Errorf("pass %d core weekly goal lost: ok=%v err=%v", pass, ok, err)
			}
		}()
	}
}

func snapshotCompanionSplitRows(t *testing.T, db *sql.DB, table string) [][]any {
	t.Helper()
	// All table names come from the fixed fixture inventory above.
	rows, err := db.Query("SELECT * FROM " + table + " ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var result [][]any
	for rows.Next() {
		values := make([]any, len(cols))
		pointers := make([]any, len(cols))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSplitDatabaseRefusesUntrackedCompanionConflict(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "weclaw.db")
	splitDir := filepath.Join(dir, "split")
	const userID = "account:1/user:companion-fixture"

	db, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeProfile(1, userID, LifeProfile{RoutineHints: "original state"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate an older split deployment that already wrote a new profile
	// directly into memory.db before the missing table was migrated.
	split, err := OpenSplit(source, filepath.Join(splitDir, "memory.db"), filepath.Join(splitDir, "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := split.SaveLifeProfile(1, userID, LifeProfile{RoutineHints: "current state"}); err != nil {
		t.Fatal(err)
	}
	if err := split.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := SplitDatabase(SplitOptions{Source: source, Dir: splitDir}); err == nil {
		t.Error("migration unexpectedly accepted an untracked populated target")
	}
	after, err := OpenSplit(source, filepath.Join(splitDir, "memory.db"), filepath.Join(splitDir, "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	if profile, ok, err := after.GetLifeProfile(1, userID); err != nil || !ok || profile.RoutineHints != "current state" {
		t.Errorf("existing target profile not preserved: ok=%v err=%v", ok, err)
	}
	var original string
	if err := after.SQL().QueryRow("SELECT routine_hints FROM life_profile WHERE account_id=1 AND user_id=?", userID).Scan(&original); err != nil || original != "original state" {
		t.Errorf("source profile not preserved: err=%v", err)
	}
}
