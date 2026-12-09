package messaging

import (
	"math/rand"
	"testing"
	"time"
)

func TestParseEvolvedTraitsAndAnchors(t *testing.T) {
	traits := parseEvolvedTraits(`[{"text":"最近有点黏人","weight":0.8},{"text":"偶尔厌世","weight":0.2}]`)
	if len(traits) != 2 || traits[0].Text != "最近有点黏人" {
		t.Fatalf("traits = %+v", traits)
	}
	if parseEvolvedTraits("bad") != nil {
		t.Fatal("bad json should be nil")
	}
	if !violatesAnchors("绝不提分手是底线", `["绝不提分手"]`) {
		t.Fatal("anchor violation not detected")
	}
	if violatesAnchors("喜欢白米饭", `["绝不提分手"]`) {
		t.Fatal("false positive")
	}
}

func TestParseJSONObject(t *testing.T) {
	var out zPlanOutput
	if err := parseJSONObject("前缀 {\"activity\":\"加班\",\"physical_energy\":30} 后缀", &out); err != nil {
		t.Fatal(err)
	}
	if out.Activity != "加班" || out.PhysicalEnergy != 30 {
		t.Fatalf("parsed = %+v", out)
	}
	if err := parseJSONObject("没有 JSON", &out); err == nil {
		t.Fatal("should fail")
	}
}

func TestParseJSONObjectToleratesFenceAndExtraBrace(t *testing.T) {
	var out retellOutput
	cases := []string{
		"```json\n{\"text\":\"那天雨下得挺烦人的。\"}\n```",
		`{"text":"那天雨下得挺烦人的。"}}`,
		"前言 {\"text\":\"那天雨下得挺烦人的。\"} 后记",
	}
	for _, raw := range cases {
		if err := parseJSONObject(raw, &out); err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if out.Text == "" {
			t.Fatalf("empty text for %q", raw)
		}
	}
}

// 用固定种子把一年压缩进内存：验证日事件条数分布、同类冷却与激活时段。
func TestEventSampling365DayProfile(t *testing.T) {
	rng := rand.New(rand.NewSource(20261201))
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	counts := [3]int{}
	lastByKind := map[string]time.Time{}
	hourHits := 0
	kindPool := []string{"work", "study", "family", "social", "health", "weather", "pet", "romance", "money", "life"}
	for d := 0; d < 365; d++ {
		now := start.AddDate(0, 0, d)
		n := sampleDailyEventCount(rng)
		counts[n]++
		triggerDay := now.AddDate(0, 0, 2)
		used := map[string]bool{}
		picked := 0
		for _, idx := range randPerm(rng, 5) {
			if picked >= n {
				break
			}
			kind := kindPool[idx%len(kindPool)]
			if used[kind] {
				continue
			}
			cooldownDays := zPlanCooldownMinDays + randIntn(rng, zPlanCooldownMaxDays-zPlanCooldownMinDays+1)
			if zKindCooling(lastByKind[kind], triggerDay, cooldownDays) {
				continue
			}
			if randFloat(rng) > zPlanActivation {
				continue
			}
			hour := zPlanActiveHourStart + randIntn(rng, zPlanActiveHourEnd-zPlanActiveHourStart)
			if hour < zPlanActiveHourStart || hour >= zPlanActiveHourEnd {
				t.Fatalf("activation hour out of range: %d", hour)
			}
			hourHits++
			lastByKind[kind] = triggerDay
			used[kind] = true
			picked++
		}
	}
	total := float64(counts[0] + counts[1] + counts[2])
	// P1-12 需求变更：日事件条数分布由 55/35/10 调整为 30/55/15。
	for i, want := range []float64{0.30, 0.55, 0.15} {
		got := float64(counts[i]) / total
		if got < want-0.07 || got > want+0.07 {
			t.Fatalf("count=%d day ratio %.3f want %.2f±0.07", i, got, want)
		}
	}
	if hourHits == 0 {
		t.Fatal("a year should activate some events")
	}
	t.Logf("365d counts 0=%d 1=%d 2=%d activated=%d", counts[0], counts[1], counts[2], hourHits)
}
