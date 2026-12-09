package messaging

import (
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	lifeIllnessStartKind    = "illness_start"
	lifeIllnessDurationDays = 2
)

// maybeStartIllnessFromHealthEvents 是 illness 的唯一生产入口：只消费现有
// z_event_pool 的 kind=health / stage=trigger 事件，不新建事件类型。
// 同一天用 oxyz_job_state 的 illness_start 键原子占位；已有未愈疾病时不叠加。
func maybeStartIllnessFromHealthEvents(db *store.DB, accountID int64, userID string, now time.Time) {
	if db == nil {
		return
	}
	day := now.Format("2006-01-02")
	events, err := db.ListZEvents(accountID, userID, day, "trigger")
	if err != nil {
		log.Printf("[life] illness source read failed account_id=%d: %v", accountID, err)
		return
	}
	var source *store.ZEvent
	for i := range events {
		if strings.EqualFold(strings.TrimSpace(events[i].Kind), "health") && zEventActive(events[i], now) {
			source = &events[i]
			break
		}
	}
	if source == nil {
		return
	}

	lock := lifeLock(accountID, userID)
	lock.Lock()
	defer lock.Unlock()

	state, ok, err := db.GetLifeState(accountID, userID)
	if err != nil {
		log.Printf("[life] illness state read failed account_id=%d: %v", accountID, err)
		return
	}
	if !ok {
		state = store.LifeState{Hydration: 80, Health: 100, Fatigue: 20, LastTick: now}
	}
	if lifeIllnessActive(state) {
		return
	}
	claimed, err := db.RunClaimedOXYZJobAt(accountID, userID, lifeIllnessStartKind, day, now, func() error {
		state.Illness = illnessKindForHealthEvent(*source)
		state.IllnessUntilDay = now.AddDate(0, 0, lifeIllnessDurationDays).Format("2006-01-02")
		return db.SaveLifeState(accountID, userID, state)
	})
	if err != nil {
		log.Printf("[life] illness start failed account_id=%d: %v", accountID, err)
		return
	}
	if !claimed {
		return
	}
	log.Printf("[life] illness started account_id=%d kind=%s until=%s source=health_event",
		accountID, state.Illness, state.IllnessUntilDay)
}

func illnessKindForHealthEvent(event store.ZEvent) string {
	text := strings.TrimSpace(event.Title + " " + event.Detail)
	switch {
	case containsAny(text, []string{"发烧", "发热", "高烧"}):
		return "fever"
	case containsAny(text, []string{"胃", "肚子", "腹"}):
		return "stomach"
	case containsAny(text, []string{"伤", "摔", "扭", "碰"}):
		return "injury"
	case containsAny(text, []string{"感冒", "着凉", "咳嗽", "嗓子", "鼻"}):
		return "cold"
	default:
		// 表外病因不得冒充 cold；原标题仍会留在当天 Z:今天 的 health 事件里。
		return "other"
	}
}
