package messaging

import (
	"math/rand"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 生产侧只走 runZPlanWithEventsAndGifts（显式传 economy 开关）；
// 下面三个只是测试便捷入口，不得在生产代码里再长出同名包装。

func runZPlan(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time, today string, rng *rand.Rand) error {
	return runZPlanWithEventsAndGifts(db, chatter, accountID, userID, now, today, rng, true, true)
}

func runZPlanBackfill(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time, today string, rng *rand.Rand) error {
	return runZPlanWithEventsAndGifts(db, chatter, accountID, userID, now, today, rng, false, false)
}

func runZPlanWithEvents(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time, today string, rng *rand.Rand, withEvents bool) error {
	return runZPlanWithEventsAndGifts(db, chatter, accountID, userID, now, today, rng, withEvents, true)
}
