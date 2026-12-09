package messaging

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// T11 夜间装配针：从 runNightlyOnceAt 的真实循环进入，而不是直接调 saveLifePlan /
// runLifePostTickSettle。摘掉夜间装配顺序中的对应一段，这三根针各自变红。

func runT11NightlyOnce(t *testing.T, db *store.DB, stub *proactiveStub, now time.Time) {
	t.Helper()
	runNightlyOnceAt(context.Background(), db,
		func(int64) agent.Agent { return stub },
		time.Local, false,
		func(int64) config.LifeConfig { return config.LifeConfig{Economy: boolPtr(false)} },
		now)
}

func t11SocialHomeReply(today string) string {
	return fmt.Sprintf(`{
		"activity":"在家","physical_energy":60,
		"profile":{"world_kind":"modern_human","home":"海边的旧公寓","items":["搪瓷杯","小台灯"]},
		"social_ties":[{"name":"小鱼","role":"朋友","closeness":60,"obligation":"陪她去市集","obligation_at":"%s 20:00","visibility":"public"}],
		"social_events":[{"tie":"阿岚","kind":"help","summary":"帮她搬了花盆"}]
	}`, today)
}

// 针①：夜间循环必须把 social_ties/social_events 落进 life_social_events。
// 摘掉 messaging/life_plan.go 里两段 RecordLifeSocialEvent 调用 ⇒ 本针红。
func TestT11NightlyWritesSocialEvents(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "t11-nightly-social", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: t11SocialHomeReply(today)}

	runT11NightlyOnce(t, db, stub, now)

	events, err := db.ListLifeSocialEventsBetween(1, userID, today, today, 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, event := range events {
		seen[event.Summary] = true
	}
	if !seen["陪她去市集"] || !seen["帮她搬了花盆"] {
		t.Fatalf("夜间循环没有把社会事件落进 life_social_events：%#v", events)
	}
}

// 针②：夜间循环必须把 profile.home / profile.items 落进 life_profile。
// 摘掉 messaging/life_plan.go 里 MergeLifeHome / MergeLifeItems 两段 ⇒ 本针红。
func TestT11NightlyWritesHomeAndItems(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "t11-nightly-home", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: t11SocialHomeReply(today)}

	runT11NightlyOnce(t, db, stub, now)

	profile, ok, err := db.GetLifeProfile(1, userID)
	if err != nil || !ok {
		t.Fatalf("profile 没有落库：ok=%v err=%v", ok, err)
	}
	if home := store.DecodeLifeHome(profile.HomeJSON); home.Place != "海边的旧公寓" {
		t.Fatalf("home 没有落进 life_profile：%q", profile.HomeJSON)
	}
	if items := store.DecodeLifeItems(profile.ItemsJSON); len(items) != 2 {
		t.Fatalf("items 没有落进 life_profile：%q", profile.ItemsJSON)
	}
}

// 针③：夜间循环必须走到 post-tick 的当天幂等占位。
// 摘掉 runNightlyOnceAt 里的 runLifePostTick 调用（或 lifePostTickModules 表项）⇒ 本针红。
func TestT11NightlyClaimsPostTickForTheDay(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "t11-nightly-posttick", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: `{"send":false}`}

	runT11NightlyOnce(t, db, stub, now)

	if got := db.GetOXYZJobStatus(1, userID, "post_tick", today); got != "done" {
		t.Fatalf("夜间循环没有占住 post_tick/%s：status=%q", today, got)
	}
}
