package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestReflectionCompletionIsScopedAtomicAndIdempotent(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, other := ScopedUserID(1, "fixture-a"), ScopedUserID(1, "fixture-b")
	add := func(user string) int64 {
		t.Helper()
		result, err := db.SQL().Exec(`INSERT INTO signal_highlights(account_id,user_id,chain_id,signal,user_text,created_at,consumed) VALUES(1,?,'','fixture','synthetic',?,0)`, user, time.Now().Unix())
		if err != nil {
			t.Fatal(err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := add(first), add(other)
	if err := db.CompleteReflection(1, first, "day", "fixture-window", []int64{a, b}); err == nil {
		t.Fatal("out-of-scope highlight silently consumed")
	}
	if state, ok, err := db.GetReflectionState(1, first, "day", "fixture-window"); err != nil || ok {
		t.Fatalf("partial completion: %+v %v %v", state, ok, err)
	}
	for _, user := range []string{first, other} {
		pending, err := db.ListPendingSignalHighlights(1, user, 10)
		if err != nil || len(pending) != 1 {
			t.Fatalf("partial consumption: %+v %v", pending, err)
		}
	}
	if err := db.CompleteReflection(1, first, "day", "fixture-window", []int64{a}); err != nil {
		t.Fatal(err)
	}
	c := add(first)
	if err := db.CompleteReflection(1, first, "day", "fixture-window", []int64{c}); err != nil {
		t.Fatal(err)
	}
	pending, err := db.ListPendingSignalHighlights(1, first, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != c {
		t.Fatalf("repeated completion consumed new highlight: %+v %v", pending, err)
	}
	pending, err = db.ListPendingSignalHighlights(1, other, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != b {
		t.Fatalf("other account/user altered: %+v %v", pending, err)
	}
}
