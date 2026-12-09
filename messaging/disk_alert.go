package messaging

import (
	"context"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	diskAlertThreshold = 5 << 30
	diskAlertInterval  = 6 * time.Hour
	diskAlertThrottle  = 7 * 24 * time.Hour
)

// DiskAlertTarget is one account owner to notify about database growth.
type DiskAlertTarget struct {
	BotID  string
	UserID string
}

// StartDiskAlert watches the database size and queues a notice to each account
// owner at most once a week once the file passes 5GB. The notice is delivered
// on the owner's next message (same channel as other pending notifications).
func StartDiskAlert(ctx context.Context, db *store.DB, targets func() []DiskAlertTarget) {
	if db == nil || targets == nil {
		return
	}
	safego.SafeGoLoop("disk_alert:StartDiskAlert", func() {
		alerted := make(map[string]time.Time)
		check := func() {
			size, err := db.DatabaseBytes()
			if err != nil || size < diskAlertThreshold {
				return
			}
			now := time.Now()
			for _, target := range targets() {
				if target.BotID == "" || target.UserID == "" {
					continue
				}
				key := target.BotID + "/" + target.UserID
				if last, ok := alerted[key]; ok && now.Sub(last) < diskAlertThrottle {
					continue
				}
				text := fmt.Sprintf("⚠ 数据库已占用 %.1f GB（超过 5GB）。可发 /archive stats 查看明细；/archive purge 可清空本人原话（需二次确认）。",
					float64(size)/(1<<30))
				if err := EnqueuePendingNotification(target.BotID, target.UserID, text); err != nil {
					log.Printf("[disk] queue alert failed for %s: %v", key, err)
					continue
				}
				alerted[key] = now
				log.Printf("[disk] queued 5GB alert for %s (size=%.1f GB)", key, float64(size)/(1<<30))
			}
		}
		ticker := time.NewTicker(diskAlertInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				check()
			}
		}
	})
}
