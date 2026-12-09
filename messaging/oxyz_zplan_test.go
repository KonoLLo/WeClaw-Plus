package messaging

import (
	"context"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

type zPlanStub struct {
	reply string
}

func (s zPlanStub) ChatClean(context.Context, string) (string, error) { return s.reply, nil }

func TestSampleDailyEventCountWeights(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	counts := [3]int{}
	for i := 0; i < 20000; i++ {
		n := sampleDailyEventCount(rng)
		if n < 0 || n > 2 {
			t.Fatalf("count out of range: %d", n)
		}
		counts[n]++
	}
	// P1-12 需求变更：空窗日修复把日事件条数分布由 55/35/10 调整为 30/55/15。
	zero := float64(counts[0]) / 20000
	one := float64(counts[1]) / 20000
	two := float64(counts[2]) / 20000
	if zero < 0.27 || zero > 0.33 || one < 0.52 || one > 0.58 || two < 0.12 || two > 0.18 {
		t.Fatalf("weights drifted: 0=%.3f 1=%.3f 2=%.3f", zero, one, two)
	}
}

func TestZKindCooling(t *testing.T) {
	triggerDay := time.Date(2026, 12, 3, 0, 0, 0, 0, time.Local)
	if zKindCooling(time.Time{}, triggerDay, 7) {
		t.Fatal("no history should never cool down")
	}
	if !zKindCooling(triggerDay.AddDate(0, 0, -3), triggerDay, 7) {
		t.Fatal("3 days ago should still be cooling for 7 days")
	}
	if zKindCooling(triggerDay.AddDate(0, 0, -8), triggerDay, 7) {
		t.Fatal("8 days ago should be out of cooling")
	}
}

func TestZEventActiveGating(t *testing.T) {
	now := time.Now()
	if !zEventActive(store.ZEvent{}, now) {
		t.Fatal("legacy event without activate_at should be active")
	}
	if zEventActive(store.ZEvent{ActivateAt: now.Add(time.Hour)}, now) {
		t.Fatal("future event should not be active")
	}
	if !zEventActive(store.ZEvent{ActivateAt: now.Add(-time.Minute)}, now) {
		t.Fatal("past event should be active")
	}
	if zEventActive(store.ZEvent{Status: "done"}, now) {
		t.Fatal("done event should not be active")
	}
}

func newZPlanHandler(t *testing.T) (*store.DB, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	userID := store.ScopedUserID(1, "wx-u")
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{BaseTags: `{"base":"高冷"}`, AbsoluteAnchors: `[]`}, "test"); err != nil {
		t.Fatal(err)
	}
	return db, userID
}

func TestRunZPlanBackfillSavesLifeWithoutDuplicateEvents(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 1, 19, 0, 0, 0, time.Local)
	today := now.Format("2006-01-02")
	reply := `{"activity":"上班","physical_energy":70,"events":[{"kind":"work","seed":"项目要评审","trigger":"评审被推迟","detail":"会议室里主管临时改期","weight":3}],
		"profile":{"world_kind":"deep_sea","roles":["鲸鱼娘"],"resources":{"currency":"贝壳"},"needs":{"sleep":true},"routine_hints":"白天巡游"},
		"schedule":[{"start":"09:00","end":"12:00","kind":"值班","need":"work","title":"灯塔值班","location":"灯塔","energy_cost":10}]}`
	if err := runZPlanBackfill(db, zPlanStub{reply: reply}, 1, userID, now, today, rand.New(rand.NewSource(3))); err != nil {
		t.Fatal(err)
	}
	profile, ok, err := db.GetLifeProfile(1, userID)
	if err != nil || !ok || profile.WorldKind != "deep_sea" {
		t.Fatalf("profile=%#v ok=%v err=%v", profile, ok, err)
	}
	blocks, err := db.ListLifeSchedule(1, userID, today)
	if err != nil || len(blocks) != 2 || blocks[0].Title != "灯塔值班" || blocks[1].EndMin != 24*60 {
		t.Fatalf("blocks=%#v err=%v", blocks, err)
	}
	assertEveningTitle(t, blocks[1].Title, profile)
	events, err := db.ListZEventsSince(1, userID, today)
	if err != nil || len(events) != 0 {
		t.Fatalf("backfill must not insert Z events: %#v err=%v", events, err)
	}
}

func TestRunZPlanSamplingInvariants(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 1, 4, 10, 0, 0, time.Local)
	reply := `{"activity":"上班","physical_energy":70,"events":[
		{"kind":"work","seed":"项目要评审","trigger":"评审被推迟","detail":"会议室里主管临时改期","weight":3},
		{"kind":"pet","seed":"楼下猫总来","trigger":"喂了楼下的猫","detail":"小区花坛边蹲着一只橘猫","weight":2},
		{"kind":"health","seed":"有点犯困","trigger":"下午头痛","detail":"工位上趴了半小时","weight":1},
		{"kind":"social","seed":"朋友约饭","trigger":"朋友临时约饭","detail":"下班后去了南门小馆","weight":2},
		{"kind":"weather","seed":"预报说降温","trigger":"突然下起雨","detail":"没带伞淋了一段路","weight":1}]}`
	tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")
	after := now.AddDate(0, 0, 2).Format("2006-01-02")
	scheduled := 0
	for seed := int64(1); seed <= 40; seed++ {
		db.SQL().Exec(`DELETE FROM z_event_pool`)
		if err := runZPlan(db, zPlanStub{reply: reply}, 1, userID, now, now.Format("2006-01-02"), rand.New(rand.NewSource(seed))); err != nil {
			t.Fatal(err)
		}
		events, err := db.ListZEventsSince(1, userID, tomorrow)
		if err != nil {
			t.Fatal(err)
		}
		triggers, seeds := 0, 0
		kinds := map[string]bool{}
		for _, event := range events {
			switch event.Stage {
			case "trigger":
				triggers++
				if event.Day != after {
					t.Fatalf("trigger day = %s, want %s", event.Day, after)
				}
				if kinds[event.Kind] {
					t.Fatalf("duplicate kind %q on the same day", event.Kind)
				}
				kinds[event.Kind] = true
				hour := event.ActivateAt.Hour()
				if event.ActivateAt.IsZero() || hour < zPlanActiveHourStart || hour >= zPlanActiveHourEnd {
					t.Fatalf("activation hour out of range: %v", event.ActivateAt)
				}
			case "seed":
				seeds++
				if event.Day != tomorrow {
					t.Fatalf("seed day = %s, want %s", event.Day, tomorrow)
				}
			}
		}
		if triggers > 2 {
			t.Fatalf("daily cap exceeded: %d", triggers)
		}
		if seeds > triggers {
			t.Fatalf("seed without trigger: seeds=%d triggers=%d", seeds, triggers)
		}
		scheduled += triggers
	}
	if scheduled == 0 {
		t.Fatal("sampling never scheduled anything in 40 runs")
	}
}

func TestRunZPlanRespectsKindCooldown(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 1, 4, 10, 0, 0, time.Local)
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: now.AddDate(0, 0, -2).Format("2006-01-02"), Title: "刚被老板骂过", Kind: "work", Stage: "trigger", Weight: 3,
	}}); err != nil {
		t.Fatal(err)
	}
	reply := `{"activity":"上班","physical_energy":70,"events":[
		{"kind":"work","seed":"项目要评审","trigger":"评审被推迟","detail":"会议室里主管临时改期","weight":3},
		{"kind":"work","seed":"又要加班","trigger":"临时加班","detail":"办公室灯亮到很晚","weight":2}]}`
	for seed := int64(1); seed <= 30; seed++ {
		if err := runZPlan(db, zPlanStub{reply: reply}, 1, userID, now, now.Format("2006-01-02"), rand.New(rand.NewSource(seed))); err != nil {
			t.Fatal(err)
		}
	}
	events, err := db.ListZEventsSince(1, userID, now.AddDate(0, 0, 1).Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Kind == "work" && event.Day != now.AddDate(0, 0, -2).Format("2006-01-02") {
			t.Fatalf("work event reused during cooldown: %+v", event)
		}
	}
}

func TestSnapshotSkipsUnactivatedTrigger(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	day := time.Now().Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: day, Title: "傍晚才会发生的事", Kind: "life", Stage: "trigger", Weight: 2, ActivateAt: time.Now().Add(2 * time.Hour)},
		{Day: day, Title: "已经发生的事", Kind: "life", Stage: "trigger", Weight: 1, ActivateAt: time.Now().Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	snap := h.oxyzSnapshot(userID, "在忙")
	if !strings.Contains(snap, "已经发生的事") || strings.Contains(snap, "傍晚才会发生的事") {
		t.Fatalf("activation gating wrong: %q", snap)
	}
	if score, _ := proactiveScore(db, 1, userID, time.Now(), false); score != 0 {
		t.Fatalf("unactivated trigger must not add proactive score: %d", score)
	}
}
