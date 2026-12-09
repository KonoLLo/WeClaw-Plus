package messaging

import (
	"bytes"
	"log"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// P1-12：空窗日修复。期望值全部写字面量；概率类同时给 2000 轮分布证据。

func p112ZeroCountSeed() int64 {
	for s := int64(1); s < 100000; s++ {
		if rand.New(rand.NewSource(s)).Float64() < 0.25 {
			return s
		}
	}
	panic("P1-12：找不到首抽落 0 条区间的种子")
}

func p112Reply(kinds ...string) string {
	parts := make([]string, 0, len(kinds))
	for i, kind := range kinds {
		parts = append(parts, `{"kind":"`+kind+`","seed":"seed`+string(rune('A'+i))+`","trigger":"trigger`+string(rune('A'+i))+`","detail":"detail","weight":1}`)
	}
	return `{"activity":"上班","physical_energy":70,"events":[` + strings.Join(parts, ",") + `]}`
}

func p112Triggers(t *testing.T, db *store.DB, userID, day string) []store.ZEvent {
	t.Helper()
	events, err := db.ListZEvents(1, userID, day, "trigger")
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestP112SamplingDistribution2000(t *testing.T) {
	rng := rand.New(rand.NewSource(20261205))
	counts := [3]int{}
	for i := 0; i < 2000; i++ {
		counts[sampleDailyEventCount(rng)]++
	}
	zero := float64(counts[0]) / 2000
	one := float64(counts[1]) / 2000
	two := float64(counts[2]) / 2000
	t.Logf("P1-12 2000轮日事件条数：0=%.3f 1=%.3f 2=%.3f", zero, one, two)
	if zero < 0.26 || zero > 0.34 || one < 0.51 || one > 0.59 || two < 0.11 || two > 0.19 {
		t.Fatalf("日事件条数分布偏离 30/55/15：0=%.3f 1=%.3f 2=%.3f", zero, one, two)
	}

	accept := 0
	for i := 0; i < 2000; i++ {
		if randFloat(rng) <= zPlanActivation {
			accept++
		}
	}
	rate := float64(accept) / 2000
	t.Logf("P1-12 到日激活率 2000轮：%.3f", rate)
	if rate < 0.76 || rate > 0.84 {
		t.Fatalf("到日激活率偏离 0.80：%.3f", rate)
	}
}

// simGapRatio 用固定种子模拟 days 天：返回落在“连续 ≥2 天空窗”里的天数占比。
func simGapRatio(seed int64, days int, zero, one, activation float64) float64 {
	rng := rand.New(rand.NewSource(seed))
	empty := make([]bool, days)
	for d := 0; d < days; d++ {
		r := rng.Float64()
		n := 0
		switch {
		case r < zero:
			n = 0
		case r < zero+one:
			n = 1
		default:
			n = 2
		}
		present := false
		for i := 0; i < n; i++ {
			if rng.Float64() <= activation {
				present = true
			}
		}
		empty[d] = !present
	}
	inRun := 0
	for i := 0; i < days; {
		if !empty[i] {
			i++
			continue
		}
		j := i
		for j < days && empty[j] {
			j++
		}
		if j-i >= 2 {
			inRun += j - i
		}
		i = j
	}
	return float64(inRun) / float64(days)
}

func TestP112GapRatioImproves(t *testing.T) {
	oldRatio := simGapRatio(20261205, 2000, 0.55, 0.35, 0.65)
	newRatio := simGapRatio(20261205, 2000, 0.30, 0.55, 0.80)
	t.Logf("P1-12 连续≥2天空窗占比：改前=%.3f 改后=%.3f", oldRatio, newRatio)
	if newRatio >= oldRatio {
		t.Fatalf("空窗占比没有下降：改前=%.3f 改后=%.3f", oldRatio, newRatio)
	}
}

func TestP112CompensationFillsEmptyGap(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 5, 4, 10, 0, 0, time.Local)
	triggerDate := now.AddDate(0, 0, 2).Format("2006-01-02")
	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	if err := runZPlan(db, zPlanStub{reply: p112Reply("work", "study")}, 1, userID,
		now, now.Format("2006-01-02"), rand.New(rand.NewSource(p112ZeroCountSeed()))); err != nil {
		t.Fatal(err)
	}
	triggers := p112Triggers(t, db, userID, triggerDate)
	if len(triggers) != 1 {
		t.Fatalf("连续两天空窗时补偿没有产出 1 条：got=%d", len(triggers))
	}
	if !strings.Contains(logs.String(), "compensate=true") {
		t.Fatalf("补偿轮次没有留痕：%q", logs.String())
	}
}

func TestP112NoCompensationWithoutGap(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 5, 4, 10, 0, 0, time.Local)
	triggerDate := now.AddDate(0, 0, 2).Format("2006-01-02")
	for i := 1; i <= 2; i++ {
		day := now.AddDate(0, 0, -i).Format("2006-01-02")
		if err := db.InsertZEvents(1, userID, []store.ZEvent{{Day: day, Title: "旧事", Kind: "money", Stage: "trigger"}}); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	if err := runZPlan(db, zPlanStub{reply: p112Reply("work", "study")}, 1, userID,
		now, now.Format("2006-01-02"), rand.New(rand.NewSource(p112ZeroCountSeed()))); err != nil {
		t.Fatal(err)
	}
	if triggers := p112Triggers(t, db, userID, triggerDate); len(triggers) != 0 {
		t.Fatalf("没有连续空窗却被强制产出：%d", len(triggers))
	}
	if !strings.Contains(logs.String(), "compensate=false") {
		t.Fatalf("非补偿轮次没有留痕：%q", logs.String())
	}
}

func TestP112NoCompensationWhenTriggerDayHasRows(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 5, 4, 10, 0, 0, time.Local)
	triggerDate := now.AddDate(0, 0, 2).Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{Day: triggerDate, Title: "已排的事", Kind: "pet", Stage: "trigger"}}); err != nil {
		t.Fatal(err)
	}
	if err := runZPlan(db, zPlanStub{reply: p112Reply("work", "study")}, 1, userID,
		now, now.Format("2006-01-02"), rand.New(rand.NewSource(p112ZeroCountSeed()))); err != nil {
		t.Fatal(err)
	}
	if triggers := p112Triggers(t, db, userID, triggerDate); len(triggers) != 1 {
		t.Fatalf("目标日已有 trigger 时不应重复补偿，got=%d", len(triggers))
	}
}

func TestP112CompensationRespectsCooldown(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 5, 4, 10, 0, 0, time.Local)
	triggerDate := now.AddDate(0, 0, 2).Format("2006-01-02")
	// 明天的 work 行落在冷却窗内（triggerDay 距今 1 天 < 最小冷却 5 天），
	// 但不落在 usedKinds/空窗判定所用的过去两天里。
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: now.AddDate(0, 0, 1).Format("2006-01-02"), Title: "刚发生的工作", Kind: "work", Stage: "trigger",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := runZPlan(db, zPlanStub{reply: p112Reply("work", "study")}, 1, userID,
		now, now.Format("2006-01-02"), rand.New(rand.NewSource(p112ZeroCountSeed()))); err != nil {
		t.Fatal(err)
	}
	triggers := p112Triggers(t, db, userID, triggerDate)
	if len(triggers) != 1 {
		t.Fatalf("补偿应产出 1 条（跳过冷却中的 work）：got=%d", len(triggers))
	}
	if triggers[0].Kind == "work" {
		t.Fatalf("补偿绕过了同类冷却：%+v", triggers[0])
	}
}

func TestP112CompensationLogsWhenNoEligibleCandidate(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 5, 4, 10, 0, 0, time.Local)
	triggerDate := now.AddDate(0, 0, 2).Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: now.AddDate(0, 0, 1).Format("2006-01-02"), Title: "刚发生的工作", Kind: "work", Stage: "trigger",
	}}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	if err := runZPlan(db, zPlanStub{reply: p112Reply("work")}, 1, userID,
		now, now.Format("2006-01-02"), rand.New(rand.NewSource(p112ZeroCountSeed()))); err != nil {
		t.Fatal(err)
	}
	if triggers := p112Triggers(t, db, userID, triggerDate); len(triggers) != 0 {
		t.Fatalf("候选全被冷却时不应硬塞事件：%d", len(triggers))
	}
	if !strings.Contains(logs.String(), "empty-day compensation skipped") {
		t.Fatalf("候选全不可用没有落可 grep 日志：%q", logs.String())
	}
}

// 装配级分布针：经 runZPlan 真实落库，统计“有事件的天数占比”。
// 修复前约 0.32–0.49，修复后应明显抬升；直接调 sampleDailyEventCount 的零件针不算数。
func TestP112NightlyAssemblyProducesMoreEvents(t *testing.T) {
	db, userID := newZPlanHandler(t)
	now := time.Date(2026, 12, 5, 4, 10, 0, 0, time.Local)
	triggerDate := now.AddDate(0, 0, 2).Format("2006-01-02")
	reply := p112Reply("work", "study", "social", "health", "pet")
	runs := 200
	produced := 0
	for seed := int64(1); seed <= int64(runs); seed++ {
		if _, err := db.SQL().Exec(`DELETE FROM z_event_pool`); err != nil {
			t.Fatal(err)
		}
		// 垫两天历史 trigger，确保本针量的是“概率改动”，不是空窗补偿。
		for i := 1; i <= 2; i++ {
			day := now.AddDate(0, 0, -i).Format("2006-01-02")
			if err := db.InsertZEvents(1, userID, []store.ZEvent{{Day: day, Title: "旧事", Kind: "money", Stage: "trigger"}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := runZPlan(db, zPlanStub{reply: reply}, 1, userID, now, now.Format("2006-01-02"), rand.New(rand.NewSource(seed))); err != nil {
			t.Fatal(err)
		}
		if len(p112Triggers(t, db, userID, triggerDate)) > 0 {
			produced++
		}
	}
	ratio := float64(produced) / float64(runs)
	t.Logf("P1-12 装配级 %d 轮有事件天数占比：%.3f", runs, ratio)
	if ratio < 0.60 || ratio > 0.72 {
		t.Fatalf("装配级有事件天数占比偏离预期：%.3f（%d/%d）", ratio, produced, runs)
	}
}
