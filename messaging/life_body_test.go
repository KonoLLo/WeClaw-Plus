package messaging

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestAccelerateIllnessOneDayPerHeal(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-illness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeState(1, "u1", store.LifeState{
		Illness: "fever", IllnessUntilDay: "2026-12-05", Hydration: 80, Health: 60, Fatigue: 40,
	}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	h.accelerateIllness(1, "u1", now)
	state, ok, _ := db.GetLifeState(1, "u1")
	if !ok || state.IllnessUntilDay != "2026-12-04" {
		t.Fatalf("after first heal: %#v", state)
	}
	now = time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	h.accelerateIllness(1, "u1", now)
	state, _, _ = db.GetLifeState(1, "u1")
	if state.Illness != "none" || state.IllnessUntilDay != "" {
		t.Fatalf("illness should clear on last day: %#v", state)
	}
}

func TestLifePickDramaIncludesIllnessPhysicalFact(t *testing.T) {
	profile := store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}
	state := store.LifeState{Health: 60, Fatigue: 40, Illness: "fever", IllnessUntilDay: "2026-12-05"}
	h := NewHandler(nil, nil)
	drama := h.lifePickDrama(1, "u1", profile, state, store.LifeBlock{Title: "自由活动"}, true, lifeSocialView{}, time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC), false)
	if drama.Kind != "illness" || !strings.Contains(drama.Text, "还发着烧") {
		t.Fatalf("illness fact missing: %#v", drama)
	}
	fact := lifeFactForDrama(drama)
	if !fact.Physical {
		t.Fatalf("illness must be physical: %#v", fact)
	}
}

func TestAccelerateIllnessThrottledPerDay(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-illness-throttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeState(1, "u1", store.LifeState{
		Illness: "fever", IllnessUntilDay: "2026-12-07", Hydration: 80, Health: 60, Fatigue: 40,
	}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	h.accelerateIllness(1, "u1", now)
	h.accelerateIllness(1, "u1", now.Add(10*time.Minute))
	state, _, _ := db.GetLifeState(1, "u1")
	if state.IllnessUntilDay != "2026-12-06" {
		t.Fatalf("same-day repeated heal advanced twice: %#v", state)
	}
	h.accelerateIllness(1, "u1", now.AddDate(0, 0, 1))
	state, _, _ = db.GetLifeState(1, "u1")
	if state.IllnessUntilDay != "2026-12-05" {
		t.Fatalf("next-day heal should advance once: %#v", state)
	}
}

// R-6：病程缩短也必须“写库成功后才落 done”；失败清占位并可当天重试。
func TestAccelerateIllnessFailureClearsClaimAndRetries(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-illness-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeState(1, "u1", store.LifeState{
		Illness: "fever", IllnessUntilDay: "2026-12-07", Hydration: 80, Health: 60, Fatigue: 40,
	}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)

	oldHook := lifeIllnessAccelSaveHook
	lifeIllnessAccelSaveHook = func(int64, string, store.LifeState) error { return errors.New("save failed") }
	t.Cleanup(func() { lifeIllnessAccelSaveHook = oldHook })

	if err := h.accelerateIllness(1, "u1", now); err == nil {
		t.Fatal("写库失败应返回错误")
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeIllnessAccelKind, "2026-12-03"); got != "" {
		t.Fatalf("写库失败后不得留 done/pending：%q", got)
	}
	state, _, _ := db.GetLifeState(1, "u1")
	if state.IllnessUntilDay != "2026-12-07" {
		t.Fatalf("写库失败却改了病程：%+v", state)
	}

	lifeIllnessAccelSaveHook = nil
	if err := h.accelerateIllness(1, "u1", now); err != nil {
		t.Fatalf("重试应成功：%v", err)
	}
	state, _, _ = db.GetLifeState(1, "u1")
	if state.IllnessUntilDay != "2026-12-06" {
		t.Fatalf("重试没有缩短病程：%+v", state)
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeIllnessAccelKind, "2026-12-03"); got != "done" {
		t.Fatalf("重试成功后应为 done：%q", got)
	}
}

func TestAccelerateIllnessSkipsEmptyUntilDay(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-illness-empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeState(1, "u1", store.LifeState{Illness: "fever", IllnessUntilDay: ""}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	h.accelerateIllness(1, "u1", now)
	state, _, _ := db.GetLifeState(1, "u1")
	if state.Illness != "fever" || state.IllnessUntilDay != "" {
		t.Fatalf("empty until day changed state: %#v", state)
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeIllnessAccelKind, "2026-12-03"); got != "" {
		t.Fatalf("empty until day should not consume throttle: %q", got)
	}
}

func TestAdvanceLifeKeepsIllnessWithEmptyUntilDay(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-illness-advance.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeState(1, "u1", store.LifeState{Illness: "cold", IllnessUntilDay: ""}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	h.advanceLife(1, "u1", time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC), false)
	state, _, _ := db.GetLifeState(1, "u1")
	if state.Illness != "cold" || state.IllnessUntilDay != "" {
		t.Fatalf("advanceLife must not clear malformed illness date: %#v", state)
	}
}

func TestLifePickDramaSuppressesWorkOnIllnessDay(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-illness-work.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable", Payday: 1}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{Title: "白班", Kind: "duty", IncomeCents: 800000,
		PaydayDay: 10, WorkDays: "1", StartMin: 540, EndMin: 1080}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	state := store.LifeState{Illness: "fever", IllnessUntilDay: "2026-12-07"}
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC) // Monday
	drama := h.lifePickDrama(1, "u1", profile, state, store.LifeBlock{Kind: "work", Title: "白班"}, true, lifeSocialView{}, now, false)
	if drama.Kind != "illness" {
		t.Fatalf("illness should win on work day: %#v", drama)
	}
	if strings.Contains(drama.Text, "白班") || strings.Contains(drama.Text, "下班") {
		t.Fatalf("work shift leaked into illness fact: %q", drama.Text)
	}
	if !strings.Contains(drama.Text, "本来要去上班") || !strings.Contains(drama.Text, "还发着烧") {
		t.Fatalf("neutral work + illness text missing: %q", drama.Text)
	}
}

func TestLifeStateIllnessSchemaMigrates(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-illness-schema.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, err := db.GetLifeState(1, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeState(1, "u1", store.LifeState{Illness: "cold", IllnessUntilDay: "2026-12-05"}); err != nil {
		t.Fatal(err)
	}
	state, ok, err := db.GetLifeState(1, "u1")
	if err != nil || !ok || state.Illness != "cold" {
		t.Fatalf("illness=%#v ok=%v err=%v", state, ok, err)
	}
}
