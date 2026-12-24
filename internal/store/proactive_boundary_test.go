package store

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestProactiveAttemptReservationIsExclusiveAndKeepsBoundary(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().Truncate(time.Second)
	day := now.Format("2006-01-02")
	userID := ScopedUserID(1, "fixture")
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := db.ReserveProactiveAttempt(1, userID, day, now, 5, time.Hour)
			if err != nil {
				t.Errorf("reserve: %v", err)
			}
			results <- ok
		}()
	}
	wg.Wait()
	close(results)
	count := 0
	for ok := range results {
		if ok {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("successful claims=%d, want 1", count)
	}
	if err := db.SetProactiveBoundary(1, userID, "别打扰我", day, now, 5); err != nil {
		t.Fatal(err)
	}
	next := now.AddDate(0, 0, 1)
	if ok, err := db.ReserveProactiveAttempt(1, userID, next.Format("2006-01-02"), next, 5, time.Hour); err != nil || ok {
		t.Fatalf("reservation crossed boundary: %v %v", ok, err)
	}
	state, _, err := db.GetProactiveState(1, userID)
	if err != nil || state.MuteReason != "别打扰我" || state.Count != 1 || !state.LastSent.Equal(now) {
		t.Fatalf("preference overwritten budget or vice versa: %+v %v", state, err)
	}
}
