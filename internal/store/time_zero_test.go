package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestUnixTimeZeroValueWritesZero(t *testing.T) {
	if got := unixTime(time.Time{}); got != 0 {
		t.Fatalf("unixTime(zero)=%d, want 0", got)
	}
	if got := unixTime(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)); got == 0 {
		t.Fatal("non-zero time must not collapse to zero")
	}
}

func TestProactiveStateZeroTimesStayZero(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "proactive-zero.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveProactiveState(1, "u1", ProactiveState{Day: "2026-12-03", Cap: 5}); err != nil {
		t.Fatal(err)
	}
	state, ok, err := db.GetProactiveState(1, "u1")
	if err != nil || !ok {
		t.Fatalf("state ok=%v err=%v", ok, err)
	}
	if !state.LastSent.IsZero() || !state.MuteAt.IsZero() {
		t.Fatalf("zero times read back as non-zero: %#v", state)
	}
}
