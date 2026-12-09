package messaging

import (
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// L3：夜间档案里的家与物品必须真的落到 life_profile，并在日常事实里露头。
func TestLifePlanPersistsHomeAndItems(t *testing.T) {
	_, db := newLifeHandler(t)
	now := time.Now().In(time.Local)
	day := now.Format("2006-01-02")
	userID := "account:1/user:l3-home"
	plan := zPlanOutput{Profile: &lifeProfileOutput{
		WorldKind: "modern_human",
		Home:      "海边的旧公寓",
		Items:     []string{"搪瓷杯", "小台灯"},
	}}
	if err := saveLifePlan(db, 1, userID, day, plan, now); err != nil {
		t.Fatal(err)
	}
	profile, ok, err := db.GetLifeProfile(1, userID)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if home := store.DecodeLifeHome(profile.HomeJSON); home.Place != "海边的旧公寓" {
		t.Fatalf("home not persisted: %q", profile.HomeJSON)
	}
	if items := store.DecodeLifeItems(profile.ItemsJSON); len(items) != 2 {
		t.Fatalf("items not persisted: %q", profile.ItemsJSON)
	}

	// 同一天再规划一次，只重复提到搪瓷杯：不得重复计数，也不得把家抹掉。
	plan.Profile.Home = ""
	plan.Profile.Items = []string{"搪瓷杯"}
	if err := saveLifePlan(db, 1, userID, day, plan, now); err != nil {
		t.Fatal(err)
	}
	profile, _, _ = db.GetLifeProfile(1, userID)
	if items := store.DecodeLifeItems(profile.ItemsJSON); len(items) != 2 {
		t.Fatalf("duplicate item merged wrong: %q", profile.ItemsJSON)
	}
	if home := store.DecodeLifeHome(profile.HomeJSON); home.Place != "海边的旧公寓" {
		t.Fatalf("empty home overwrote old: %q", profile.HomeJSON)
	}
}

func TestHomeItemDramaUsesOwnedItem(t *testing.T) {
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	profile := store.LifeProfile{
		ItemsJSON: store.MergeLifeItems("", []string{"你送的搪瓷杯"}, "gift", "2026-12-04"),
	}
	drama, ok := lifeHomeItemDrama(profile, "15:00 自由活动", now)
	if !ok || drama.Kind != "item" || !strings.Contains(drama.Text, "搪瓷杯") {
		t.Fatalf("drama=%#v ok=%v", drama, ok)
	}
	h := &Handler{}
	picked := h.lifePickDrama(1, "u1", profile, store.LifeState{}, store.LifeBlock{}, false, lifeSocialView{}, now, false)
	if picked.Kind != "item" || !strings.Contains(picked.Text, "搪瓷杯") {
		t.Fatalf("item lost behind block: %#v", picked)
	}
	if len([]rune(picked.Text)) > lifeDramaMaxRunes {
		t.Fatalf("drama too long: %d", len([]rune(picked.Text)))
	}
}

func TestHomeItemDramaFallsBackToHome(t *testing.T) {
	now := time.Date(2026, 12, 5, 21, 0, 0, 0, time.Local)
	profile := store.LifeProfile{HomeJSON: store.MergeLifeHome("", "海边的旧公寓", "2026-12-04")}
	drama, ok := lifeHomeItemDrama(profile, "21:00 自由活动", now)
	if !ok || drama.Kind != "home" || !strings.Contains(drama.Text, "海边的旧公寓") {
		t.Fatalf("home drama=%#v ok=%v", drama, ok)
	}
}
