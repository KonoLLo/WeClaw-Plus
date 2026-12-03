package messaging

import (
	"log"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// advanceZEventLifecycle is deliberately outside the snapshot builder: snapshot
// reads must stay side-effect free. Chat, proactive, and nightly each call it
// once before reading events.
func advanceZEventLifecycle(db *store.DB, accountID int64, userID string, now time.Time) {
	if db == nil {
		return
	}
	stats, err := db.AdvanceZEventLifecycle(accountID, userID, now.Format("2006-01-02"), now)
	if err != nil {
		log.Printf("[oxyz] event lifecycle failed for %s: %v", userID, err)
		return
	}
	if stats.Activated > 0 || stats.Done > 0 || stats.Cancelled > 0 || stats.Invalid > 0 {
		log.Printf("[oxyz] event lifecycle %s activated=%d done=%d cancelled=%d invalid=%d",
			userID, stats.Activated, stats.Done, stats.Cancelled, stats.Invalid)
	}
}
