package messaging

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newLifeHandler(t *testing.T) (*Handler, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := NewHandler(nil, nil)
	h.usage = db
	h.SetAccountID(1)
	h.SetLifeConfig(config.LifeConfig{Enabled: boolPointer(true)})
	return h, db
}

func saveLifeProfile(t *testing.T, db *store.DB, userID, wealth string) {
	t.Helper()
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "deep_sea", RolesJSON: `["数据海沟值班员"]`, ResourcesJSON: `{"currency":"贝壳币"}`,
		NeedsJSON: `{"hydration":true}`, RoutineHints: "自由活动", WealthState: wealth, Payday: 5,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLifeSnapshotUsesCurrentBlock(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:life-u1"
	saveLifeProfile(t, db, userID, "comfortable")
	if err := db.ReplaceLifeSchedule(1, userID, "2026-12-01", []store.LifeBlock{
		{BlockID: 1, StartMin: 9 * 60, EndMin: 12 * 60, Kind: "work", Title: "数据海沟值班"},
		{BlockID: 2, StartMin: 12 * 60, EndMin: 13 * 60, Kind: "meal", Title: "吃白米饭"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local)
	line := h.lifeSnapshotLine(1, userID, now)
	if !strings.HasPrefix(line, "Z:09:20") || !strings.Contains(line, "数据海沟值班") {
		t.Fatalf("life line = %q", line)
	}
}

func TestLifeOfflineResetsSleepDebtAndFallsBack(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:life-u2"
	saveLifeProfile(t, db, userID, "comfortable")
	if err := db.SaveLifeState(1, userID, store.LifeState{
		SleepDebt: 90, Hydration: 30, Health: 40, Fatigue: 95,
		LastTick: time.Date(2026, 11, 28, 8, 0, 0, 0, time.Local),
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local)
	line := h.lifeSnapshotLine(1, userID, now)
	if !strings.Contains(line, "自由活动") {
		t.Fatalf("missing routine fallback: %q", line)
	}
	state, ok, err := db.GetLifeState(1, userID)
	if err != nil || !ok {
		t.Fatalf("state: %v %v", ok, err)
	}
	if state.SleepDebt != 0 || state.Hydration != 80 || state.Fatigue != 20 {
		t.Fatalf("offline should reset to baseline: %+v", state)
	}
}

func TestLifeDramaBrokeAndCooldown(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:life-u3"
	saveLifeProfile(t, db, userID, "broke")
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "deep_sea", RoutineHints: "自由活动", WealthState: "broke", Payday: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSchedule(1, userID, "2026-12-01", []store.LifeBlock{
		{BlockID: 1, StartMin: 9 * 60, EndMin: 12 * 60, Kind: "work", Title: "数据海沟值班"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local)
	first := h.lifeSnapshotLine(1, userID, now)
	if !strings.Contains(first, "钱包见底") {
		t.Fatalf("broke payday drama missing: %q", first)
	}
	second := h.lifeSnapshotLine(1, userID, now.Add(time.Minute))
	if strings.Contains(second, "钱包见底") {
		t.Fatalf("same drama must not repeat within cooldown: %q", second)
	}
}

func TestLifeIsolatedPerUser(t *testing.T) {
	h, db := newLifeHandler(t)
	userA := "account:1/user:life-a"
	userB := "account:1/user:life-b"
	saveLifeProfile(t, db, userA, "comfortable")
	now := time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local)
	if line := h.lifeSnapshotLine(1, userA, now); line == "" {
		t.Fatal("user A should have life")
	}
	if line := h.lifeSnapshotLine(1, userB, now); line != "" {
		t.Fatalf("user B must not inherit life: %q", line)
	}
}

func TestLifeDisabledReturnsNothing(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetLifeConfig(config.LifeConfig{Enabled: boolPointer(false)})
	userID := "account:1/user:life-off"
	saveLifeProfile(t, db, userID, "comfortable")
	if line := h.lifeSnapshotLine(1, userID, time.Now()); line != "" {
		t.Fatalf("disabled life must be silent: %q", line)
	}
}

func TestLifeSnapshotKeepsHardFactsUnderBudget(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:life-budget"
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		BaseTags: `{"base":"高冷","traits":["嘴硬心软"]}`, WorldDict: `{"race":"鲸鱼娘"}`,
		AbsoluteAnchors: `["绝不提分手"]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, userID, store.YState{Valence: -0.6, Energy: 50, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	saveLifeProfile(t, db, userID, "comfortable")
	day := time.Now().Format("2006-01-02")
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "work", Title: "数据海沟值班"},
	}); err != nil {
		t.Fatal(err)
	}
	snap := h.oxyzSnapshot(userID, "你记错了")
	if n := len([]rune(snap)); n > 480 {
		t.Fatalf("snapshot over budget: %d", n)
	}
	for _, want := range []string{"O:", "Y:", "数据海沟值班"} {
		if !strings.Contains(snap, want) {
			t.Fatalf("snapshot lost %q: %q", want, snap)
		}
	}
}

func TestLifeEnergyCostAppliesOncePerBlock(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:life-energy"
	saveLifeProfile(t, db, userID, "comfortable")
	day := "2026-12-01"
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 9 * 60, EndMin: 12 * 60, Kind: "work", Title: "值班", EnergyCost: -10},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local)
	if err := db.SaveLifeState(1, userID, store.LifeState{Fatigue: 40, Hydration: 80, Health: 100, LastTick: now.Add(-25 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	h.lifeSnapshotLine(1, userID, now)
	state, _, _ := db.GetLifeState(1, userID)
	if state.Fatigue > 30 {
		t.Fatalf("crossed block should apply -10: %d", state.Fatigue)
	}
	h.lifeSnapshotLine(1, userID, now.Add(time.Minute))
	state, _, _ = db.GetLifeState(1, userID)
	if state.Fatigue > 30 {
		t.Fatalf("same block must not apply cost again: %d", state.Fatigue)
	}
}

func TestLifeNeedGateDropsDisabledNeed(t *testing.T) {
	blocks := normalizeLifeSchedule([]lifeBlockOutput{
		{Start: "09:00", End: "12:00", Kind: "rest", Need: "sleep", Title: "休眠"},
		{Start: "12:00", End: "13:00", Kind: "work", Need: "work", Title: "值班"},
	}, 16, map[string]bool{"sleep": false, "work": true})
	if len(blocks) != 1 || blocks[0].Title != "值班" {
		t.Fatalf("need gate failed: %+v", blocks)
	}
}

func TestLifeFatiguePushesYPsychologyDown(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:life-y"
	saveLifeProfile(t, db, userID, "comfortable")
	day := "2026-12-01"
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, userID, store.YState{Valence: 0.5, Energy: 100, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeState(1, userID, store.LifeState{Fatigue: 90, Health: 10, Hydration: 80, LastTick: time.Date(2026, 12, 1, 8, 0, 0, 0, time.Local)}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local)
	h.lifeSnapshotLine(1, userID, now)
	yState, ok, err := db.GetYState(1, userID)
	if err != nil || !ok {
		t.Fatalf("y state: %v %v", ok, err)
	}
	if yState.Energy != 20 || yState.ActiveDefense != "回避" {
		t.Fatalf("fatigue/health should couple to Y: %+v", yState)
	}
}

func TestLifeDramaCooldownIsPerKind(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:life-multi"
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "deep_sea", RoutineHints: "自由活动", WealthState: "broke", Payday: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSchedule(1, userID, "2026-12-01", []store.LifeBlock{
		{BlockID: 1, StartMin: 9 * 60, EndMin: 12 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeState(1, userID, store.LifeState{Fatigue: 90, Hydration: 80, Health: 100, LastTick: time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local)
	first := h.lifeSnapshotLine(1, userID, now)
	if !strings.Contains(first, "钱包见底") {
		t.Fatalf("first drama = %q", first)
	}
	second := h.lifeSnapshotLine(1, userID, now.Add(time.Minute))
	if !strings.Contains(second, "眼睛发酸") {
		t.Fatalf("second kind should be allowed: %q", second)
	}
	third := h.lifeSnapshotLine(1, userID, now.Add(2*time.Minute))
	if strings.Contains(third, "钱包见底") || strings.Contains(third, "眼睛发酸") {
		t.Fatalf("both kinds should be cooling: %q", third)
	}
}

func TestMissedLifeCostSumsCrossedBlocks(t *testing.T) {
	day := []store.LifeBlock{
		{BlockID: 1, StartMin: 9 * 60, EndMin: 12 * 60, EnergyCost: 25},
		{BlockID: 2, StartMin: 12 * 60, EndMin: 13 * 60, EnergyCost: -10},
		{BlockID: 3, StartMin: 13 * 60, EndMin: 14 * 60, EnergyCost: 5},
	}
	last := time.Date(2026, 12, 1, 8, 0, 0, 0, time.Local)
	now := time.Date(2026, 12, 1, 13, 30, 0, 0, time.Local)
	if got := missedLifeCost(nil, day, last, now); got != 20 {
		t.Fatalf("missed cost = %d, want 20", got)
	}
}

func TestLifeSnapshotHasNoInstructionText(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:life-noinstr"
	saveLifeProfile(t, db, userID, "broke")
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{WorldKind: "deep_sea", RoutineHints: "自由活动", WealthState: "broke", Payday: 2}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSchedule(1, userID, "2026-12-01", []store.LifeBlock{
		{BlockID: 1, StartMin: 9 * 60, EndMin: 12 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	line := h.lifeSnapshotLine(1, userID, time.Date(2026, 12, 1, 9, 20, 0, 0, time.Local))
	for _, banned := range []string{"不必主动", "无法", "不要", "请"} {
		if strings.Contains(line, banned) {
			t.Fatalf("snapshot contains instruction-like text %q: %q", banned, line)
		}
	}
}

func TestReplaceLifeScheduleDoesNotTouchOtherUsers(t *testing.T) {
	_, db := newLifeHandler(t)
	userA := "account:1/user:schedule-a"
	userB := "account:1/user:schedule-b"
	day := "2026-12-01"
	if err := db.ReplaceLifeSchedule(1, userA, day, []store.LifeBlock{{BlockID: 1, StartMin: 540, EndMin: 720, Title: "A 值班"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSchedule(1, userB, day, []store.LifeBlock{{BlockID: 1, StartMin: 540, EndMin: 720, Title: "B 值班"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSchedule(1, userA, day, []store.LifeBlock{{BlockID: 1, StartMin: 600, EndMin: 700, Title: "A 新日程"}}); err != nil {
		t.Fatal(err)
	}
	blocksA, err := db.ListLifeSchedule(1, userA, day)
	if err != nil || len(blocksA) != 1 || blocksA[0].Title != "A 新日程" {
		t.Fatalf("A blocks = %+v err=%v", blocksA, err)
	}
	blocksB, err := db.ListLifeSchedule(1, userB, day)
	if err != nil || len(blocksB) != 1 || blocksB[0].Title != "B 值班" {
		t.Fatalf("B blocks must survive A replace: %+v err=%v", blocksB, err)
	}
	if err := db.ReplaceLifeSchedule(1, userA, day, nil); err != nil {
		t.Fatal(err)
	}
	blocksB, err = db.ListLifeSchedule(1, userB, day)
	if err != nil || len(blocksB) != 1 {
		t.Fatalf("B blocks must survive A clear: %+v err=%v", blocksB, err)
	}
}

func BenchmarkMissedLifeCostTenBlocks(b *testing.B) {
	blocks := make([]store.LifeBlock, 0, 10)
	for i := 0; i < 10; i++ {
		blocks = append(blocks, store.LifeBlock{StartMin: i * 60, EndMin: (i + 1) * 60, EnergyCost: 3})
	}
	last := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = missedLifeCost(nil, blocks, last, now)
	}
}

func TestWealthPaydayAndMonthEnd(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:wealth-u1"
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "broke", Payday: 5, WealthDay: "2026-12-04",
	}); err != nil {
		t.Fatal(err)
	}
	profile := h.advanceWealth(1, userID, store.LifeProfile{WorldKind: "deep_sea", WealthState: "broke", Payday: 5, WealthDay: "2026-12-04"}, time.Date(2026, 12, 5, 9, 0, 0, 0, time.Local))
	if profile.WealthState != "tight" || profile.WealthDay != "2026-12-05" {
		t.Fatalf("payday = %+v", profile)
	}
	// 同一天不重复升级
	profile = h.advanceWealth(1, userID, profile, time.Date(2026, 12, 5, 18, 0, 0, 0, time.Local))
	if profile.WealthState != "tight" {
		t.Fatalf("same day upgrade repeated: %+v", profile)
	}
	profile = h.advanceWealth(1, userID, store.LifeProfile{WorldKind: "deep_sea", WealthState: "comfortable", Payday: 5, WealthDay: "2026-12-30"}, time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local))
	if profile.WealthState != "tight" {
		t.Fatalf("month end = %+v", profile)
	}
}

func TestWealthNeverBelowBroke(t *testing.T) {
	if got := wealthDown("broke"); got != "broke" {
		t.Fatalf("broke down = %s", got)
	}
	if got := wealthUp("comfortable", "medium"); got != "comfortable" {
		t.Fatalf("medium comfortable up = %s", got)
	}
	if got := wealthUp("comfortable", "high"); got != "rich" {
		t.Fatalf("high comfortable up = %s", got)
	}
}

func TestPayday31FallsBackToMonthEnd(t *testing.T) {
	h, _ := newLifeHandler(t)
	// 4 月只有 30 天：31 号发薪应落到 30 号，优先于月底降级。
	profile := h.advanceWealth(1, "u", store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "tight", Payday: 31, WealthDay: "2026-04-29",
	}, time.Date(2026, 4, 30, 9, 0, 0, 0, time.Local))
	if profile.WealthState != "tight" {
		t.Fatalf("april 30 payday + month-end should net zero: %+v", profile)
	}
	// 2 月非闰年：28 号即发薪日。
	profile = h.advanceWealth(1, "u", store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "tight", Payday: 31, WealthDay: "2026-02-27",
	}, time.Date(2026, 2, 28, 9, 0, 0, 0, time.Local))
	if profile.WealthState != "tight" {
		t.Fatalf("feb 28 payday + month-end should net zero: %+v", profile)
	}
}

func TestWealthUsesConfiguredTimezone(t *testing.T) {
	h, _ := newLifeHandler(t)
	cst := time.FixedZone("CST", 8*60*60)
	h.SetTimeLocation(cst)
	// UTC 12-04 17:00 = CST 12-05 01:00，应按 CST 的 5 号发薪。
	profile := h.advanceWealth(1, "u", store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "broke", Payday: 5, WealthDay: "2026-12-04",
	}, time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC))
	if profile.WealthState != "tight" || profile.WealthDay != "2026-12-05" {
		t.Fatalf("timezone payday = %+v", profile)
	}
}

func TestBrokeTransitionPullsValenceDownOnce(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:wealth-y"
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "tight", Payday: 5, WealthDay: "2026-12-30",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, userID, store.YState{Valence: 0.5, Energy: 100, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.Local)
	h.lifeSnapshotLine(1, userID, now)
	yState, _, _ := db.GetYState(1, userID)
	if yState.Valence > 0.36 {
		t.Fatalf("broke should lower valence: %+v", yState)
	}
	// 同一天再触发不能再扣。
	h.lifeSnapshotLine(1, userID, now.Add(time.Minute))
	yState, _, _ = db.GetYState(1, userID)
	if yState.Valence < 0.34 {
		t.Fatalf("broke transition must not repeat: %+v", yState)
	}
}

func TestWealthValenceMatrix(t *testing.T) {
	cases := []struct {
		before, after string
		want          float64
	}{
		{"tight", "broke", -0.15},
		{"broke", "tight", 0.05},
		{"comfortable", "tight", -0.05},
		{"tight", "comfortable", 0},
		{"comfortable", "rich", 0.10},
		{"rich", "comfortable", 0},
		{"broke", "broke", 0},
	}
	for _, tc := range cases {
		if got := wealthValenceDelta(tc.before, tc.after); got != tc.want {
			t.Fatalf("%s→%s = %v, want %v", tc.before, tc.after, got, tc.want)
		}
	}
}

func TestActualPaydayWinsOverMonthEnd(t *testing.T) {
	h, _ := newLifeHandler(t)
	// 4 月 30 是用户明确设定的发薪日：应发薪，不按净 0 处理。
	profile := h.advanceWealth(1, "u", store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "tight", Payday: 30, WealthDay: "2026-04-29",
	}, time.Date(2026, 4, 30, 9, 0, 0, 0, time.Local))
	if profile.WealthState != "comfortable" {
		t.Fatalf("actual payday on month end = %+v", profile)
	}
	// 2 月 28 是明确发薪日（非闰年）。
	profile = h.advanceWealth(1, "u", store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "tight", Payday: 28, WealthDay: "2026-02-27",
	}, time.Date(2026, 2, 28, 9, 0, 0, 0, time.Local))
	if profile.WealthState != "comfortable" {
		t.Fatalf("actual payday on feb month end = %+v", profile)
	}
}

func TestPaydayInvalidValuesFallBackToFifteen(t *testing.T) {
	h, _ := newLifeHandler(t)
	profile := h.advanceWealth(1, "u", store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "comfortable", Payday: 0, WealthDay: "2026-12-01",
	}, time.Date(2026, 12, 2, 9, 0, 0, 0, time.Local))
	if profile.Payday != 15 {
		t.Fatalf("payday 0 = %d", profile.Payday)
	}
	profile = h.advanceWealth(1, "u", store.LifeProfile{
		WorldKind: "deep_sea", WealthState: "comfortable", Payday: 32, WealthDay: "2026-12-01",
	}, time.Date(2026, 12, 2, 9, 0, 0, 0, time.Local))
	if profile.Payday != 15 {
		t.Fatalf("payday 32 = %d", profile.Payday)
	}
}

func TestLifeSocialVisibilityByRelationStage(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:social-u1"
	saveLifeProfile(t, db, userID, "comfortable")
	if err := db.ReplaceLifeSocialTies(1, userID, []store.LifeSocialTie{
		{Name: "小磷", Role: "朋友", Closeness: 80, Obligation: "今晚陪她去礁群", ObligationAt: time.Now().Add(2 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她在担心家里的事", Visibility: "close"},
		{Text: "她有一件没说过的事", Visibility: "secret"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "陌生"}); err != nil {
		t.Fatal(err)
	}
	view := h.lifeSocialView(1, userID, time.Now())
	if view.Obligation != "" || view.Secret || view.PrivateText != "" {
		t.Fatalf("stranger leaked social facts: %+v", view)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	view = h.lifeSocialView(1, userID, time.Now())
	if view.Obligation == "" || !view.Secret || view.PrivateText != "" {
		t.Fatalf("familiar view = %+v", view)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "知己"}); err != nil {
		t.Fatal(err)
	}
	view = h.lifeSocialView(1, userID, time.Now())
	if view.PrivateText == "" {
		t.Fatalf("close fact should appear at 知己: %+v", view)
	}
}

func TestSocialAndSecretReachSnapshotWithoutSecretContent(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:social-u2"
	saveLifeProfile(t, db, userID, "comfortable")
	day := time.Now().Format("2006-01-02")
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSocialTies(1, userID, []store.LifeSocialTie{
		{Name: "小磷", Role: "朋友", Closeness: 80, Obligation: "今晚陪她去礁群", ObligationAt: time.Now().Add(2 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret"},
	}); err != nil {
		t.Fatal(err)
	}
	line := h.lifeSnapshotLine(1, userID, time.Now())
	if !strings.Contains(line, "今晚陪她去礁群") {
		t.Fatalf("social obligation missing: %q", line)
	}
	if strings.Contains(line, "欠了三个月房租") {
		t.Fatalf("secret content leaked: %q", line)
	}
}

func TestSocialReplaceDoesNotTouchOtherUsers(t *testing.T) {
	_, db := newLifeHandler(t)
	if err := db.ReplaceLifeSocialTies(1, "account:1/user:sa", []store.LifeSocialTie{{Name: "A", Role: "朋友"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSocialTies(1, "account:1/user:sb", []store.LifeSocialTie{{Name: "B", Role: "同事"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSocialTies(1, "account:1/user:sa", []store.LifeSocialTie{{Name: "A2", Role: "朋友"}}); err != nil {
		t.Fatal(err)
	}
	tiesB, err := db.ListLifeSocialTies(1, "account:1/user:sb")
	if err != nil || len(tiesB) != 1 || tiesB[0].Name != "B" {
		t.Fatalf("B ties must survive: %+v err=%v", tiesB, err)
	}
}

func TestSecretOnlyBecomesAtmosphere(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:social-u3"
	saveLifeProfile(t, db, userID, "comfortable")
	day := time.Now().Format("2006-01-02")
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret"},
	}); err != nil {
		t.Fatal(err)
	}
	line := h.lifeSnapshotLine(1, userID, time.Now())
	if !strings.Contains(line, "心里压着") {
		t.Fatalf("secret atmosphere missing: %q", line)
	}
	if strings.Contains(line, "欠了三个月房租") {
		t.Fatalf("secret content leaked: %q", line)
	}
}

func TestObligationOutsideTwelveHoursIsIgnored(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:social-window"
	saveLifeProfile(t, db, userID, "comfortable")
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSocialTies(1, userID, []store.LifeSocialTie{
		{Name: "小磷", Role: "朋友", Closeness: 80, Obligation: "去礁群", ObligationAt: time.Now().Add(-24 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if view := h.lifeSocialView(1, userID, time.Now()); view.Obligation != "" {
		t.Fatalf("stale obligation leaked: %+v", view)
	}
	if err := db.ReplaceLifeSocialTies(1, userID, []store.LifeSocialTie{
		{Name: "小磷", Role: "朋友", Closeness: 80, Obligation: "去礁群", ObligationAt: time.Now().Add(2 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if view := h.lifeSocialView(1, userID, time.Now()); view.Obligation == "" {
		t.Fatal("upcoming obligation missing")
	}
}

func TestSecretAtmosphereHasTwentyFourHourCooldown(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:social-cd"
	saveLifeProfile(t, db, userID, "comfortable")
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	if err := db.ReplaceLifeSchedule(1, userID, now.Format("2006-01-02"), []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret"},
	}); err != nil {
		t.Fatal(err)
	}
	if line := h.lifeSnapshotLine(1, userID, now); !strings.Contains(line, "心里压着") {
		t.Fatalf("first secret missing: %q", line)
	}
	if line := h.lifeSnapshotLine(1, userID, now.Add(6*time.Hour)); strings.Contains(line, "心里压着") {
		t.Fatalf("secret repeated within 24h: %q", line)
	}
	if line := h.lifeSnapshotLine(1, userID, now.Add(25*time.Hour)); !strings.Contains(line, "心里压着") {
		t.Fatalf("secret should be allowed after 24h: %q", line)
	}
}

func TestFixedHolidayOnlyForModernHumanWorld(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:holiday-u1"
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "modern_human", RoutineHints: "自由活动", WealthState: "comfortable",
	}); err != nil {
		t.Fatal(err)
	}
	day := "2026-12-25"
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "free", Title: "在家"},
	}); err != nil {
		t.Fatal(err)
	}
	line := h.lifeSnapshotLine(1, userID, time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local))
	if !strings.Contains(line, "圣诞") {
		t.Fatalf("modern human holiday missing: %q", line)
	}

	whale := "account:1/user:holiday-u2"
	if err := db.SaveLifeProfile(1, whale, store.LifeProfile{
		WorldKind: "deep_sea", RoutineHints: "自由活动", WealthState: "comfortable",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifeSchedule(1, whale, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	line = h.lifeSnapshotLine(1, whale, time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local))
	if strings.Contains(line, "圣诞") {
		t.Fatalf("non-human world must not get human holiday: %q", line)
	}
}

func TestHolidayFactSurvivesDramaCooldown(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:holiday-cd"
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "modern_human", RoutineHints: "自由活动", WealthState: "comfortable",
	}); err != nil {
		t.Fatal(err)
	}
	day := "2026-12-25"
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "free", Title: "在家"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local)
	if line := h.lifeSnapshotLine(1, userID, now); !strings.Contains(line, "圣诞") {
		t.Fatalf("first holiday missing: %q", line)
	}
	// 戏剧点冷却后，节日软事实仍然存在。
	if line := h.lifeSnapshotLine(1, userID, now.Add(2*time.Hour)); !strings.Contains(line, "圣诞") {
		t.Fatalf("holiday fact should survive cooldown: %q", line)
	}
}

func TestHolidayScoreReactsToState(t *testing.T) {
	profile := store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}
	state := store.LifeState{Fatigue: 20}
	if got := lifeHolidayScore(profile, state, lifeSocialView{}, "圣诞"); got != 22 {
		t.Fatalf("base holiday score = %d", got)
	}
	if got := lifeHolidayScore(store.LifeProfile{WealthState: "broke"}, state, lifeSocialView{}, "圣诞"); got != 45 {
		t.Fatalf("broke holiday score = %d", got)
	}
	if got := lifeHolidayScore(profile, store.LifeState{Fatigue: 90}, lifeSocialView{}, "圣诞"); got != 35 {
		t.Fatalf("fatigue holiday score = %d", got)
	}
	if got := lifeHolidayScore(profile, state, lifeSocialView{Obligation: "今晚陪同事过圣诞"}, "圣诞"); got != 40 {
		t.Fatalf("social holiday score = %d", got)
	}
}

func TestHolidayFactDoesNotDuplicateDramaText(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:holiday-dup"
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "modern_human", RoutineHints: "自由活动", WealthState: "comfortable",
	}); err != nil {
		t.Fatal(err)
	}
	day := "2026-12-25"
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 24 * 60, Kind: "free", Title: "在家"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "圣诞快乐，我在值班", Visibility: "public"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local)
	if err := db.SaveLifeState(1, userID, store.LifeState{
		Hydration: 80, Health: 100, Fatigue: 20, LastTick: now,
		DramaCooldowns: map[string]time.Time{"holiday": now},
	}); err != nil {
		t.Fatal(err)
	}
	line := h.lifeSnapshotLine(1, userID, now)
	if strings.Count(line, "圣诞") != 1 {
		t.Fatalf("holiday duplicated: %q", line)
	}
}

func TestAgentOriginWorldChangeUnlocksCalendar(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	_ = h
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "deep_sea", CalendarJSON: lifeCalendarNone,
		WealthState: "comfortable", Payday: 5, IncomeLevel: "medium",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkOXYZJob(1, userID, "calendar_missing", "2026-12-02", "missing"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		BaseTags: `{"base":"高冷"}`, WorldDict: `{"race":"猫娘","traits":["陆生"]}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	profile, _, _ := db.GetLifeProfile(1, userID)
	if profile.CalendarJSON != "" {
		t.Fatalf("world change must clear calendar: %s", profile.CalendarJSON)
	}
	count, err := db.CountOXYZJobsSince(1, userID, "calendar_missing", time.Time{})
	if err != nil || count != 0 {
		t.Fatalf("world change must clear missing count: count=%d err=%v", count, err)
	}
}

func TestAgentOriginSameWorldKeepsCalendarLock(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	_ = h
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "deep_sea", CalendarJSON: lifeCalendarNone,
		WealthState: "comfortable", Payday: 5, IncomeLevel: "medium",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkOXYZJob(1, userID, "calendar_missing", "2026-12-02", "missing"); err != nil {
		t.Fatal(err)
	}
	// 字段顺序变化不算世界观变化。
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		BaseTags: `{"base":"高冷"}`, WorldDict: `{"weakness":"缺水","race":"鲸鱼娘"}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	profile, _, _ := db.GetLifeProfile(1, userID)
	if profile.CalendarJSON != lifeCalendarNone {
		t.Fatalf("same world must keep calendar lock: %s", profile.CalendarJSON)
	}
	count, err := db.CountOXYZJobsSince(1, userID, "calendar_missing", time.Time{})
	if err != nil || count != 1 {
		t.Fatalf("same world must keep missing count: count=%d err=%v", count, err)
	}
}

func TestCustomWorldHolidayFromCalendar(t *testing.T) {
	profile := store.LifeProfile{
		WorldKind:    "deep_sea",
		CalendarJSON: `[{"date":"12-25","name":"鲸歌节"}]`,
	}
	if got := lifeHolidayFor(profile, time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local)); got != "鲸歌节" {
		t.Fatalf("custom holiday = %q, want 鲸歌节", got)
	}
	if got := lifeHolidayFor(profile, time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local)); got != "" {
		t.Fatalf("non-holiday = %q, want empty", got)
	}
	profile.CalendarJSON = "not-json"
	if got := lifeHolidayFor(profile, time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local)); got != "" {
		t.Fatalf("invalid calendar = %q, want empty", got)
	}
}

func TestFixedHolidayNewYearKey(t *testing.T) {
	if got := fixedLifeHoliday(time.Date(2026, 1, 1, 9, 0, 0, 0, time.Local)); got != "元旦" {
		t.Fatalf("01-01 = %q, want 元旦", got)
	}
}

func TestOpenEventChainsFilterAndIsolation(t *testing.T) {
	_, db := newLifeHandler(t)
	userID := "account:1/user:chain-u1"
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: "2026-12-01", Title: "淋雨", Kind: "weather", Stage: "trigger", ChainID: "c1", ChainStep: 0, ChainOpen: true, ExpiresDay: "2026-12-05"},
		{Day: "2026-12-02", Title: "嗓子疼", Kind: "health", Stage: "trigger", ChainID: "c1", ChainStep: 1, ChainOpen: true, ExpiresDay: "2026-12-05"},
		{Day: "2026-12-01", Title: "已结束", Kind: "life", Stage: "trigger", ChainID: "c2", ChainStep: 0, ChainOpen: false, ExpiresDay: "2026-12-05"},
		{Day: "2026-12-01", Title: "已过期", Kind: "life", Stage: "trigger", ChainID: "c3", ChainStep: 0, ChainOpen: true, ExpiresDay: "2026-11-30"},
	}); err != nil {
		t.Fatal(err)
	}
	chains, err := db.ListOpenEventChains(1, userID, "2026-12-01", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(chains) != 1 || chains[0].ID != "c1" || chains[0].Step != 1 {
		t.Fatalf("chains = %+v", chains)
	}
	if other, _ := db.ListOpenEventChains(1, "account:1/user:chain-u2", "2026-12-01", time.Now()); len(other) != 0 {
		t.Fatalf("other user leaked: %+v", other)
	}
}

func TestChainImpactAppliesOnceWhenActive(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:chain-impact"
	day := time.Now().Format("2006-01-02")
	if err := db.SaveZState(1, userID, store.ZState{CurrentActivity: "值班", PhysicalEnergy: 60}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, userID, store.YState{Valence: 0.5, Energy: 80, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: day, Title: "嗓子疼", Kind: "health", Stage: "trigger",
		ChainID: "c1", ChainStep: 1, ChainOpen: true, ExpiresDay: day,
	}}); err != nil {
		t.Fatal(err)
	}
	advanceZEventLifecycle(db, 1, userID, time.Now())
	zState, _, _ := db.GetZState(1, userID)
	yState, _, _ := db.GetYState(1, userID)
	if zState.PhysicalEnergy != 55 {
		t.Fatalf("chain energy = %d, want 55", zState.PhysicalEnergy)
	}
	if yState.Valence > 0.46 || yState.Valence < 0.44 {
		t.Fatalf("chain valence = %v, want ~0.45", yState.Valence)
	}
	if snap := h.oxyzSnapshot(userID, "在吗"); snap == "" {
		t.Fatal("snapshot should still render")
	}
	zState, _, _ = db.GetZState(1, userID)
	if zState.PhysicalEnergy != 55 {
		t.Fatalf("snapshot must not re-apply chain impact: %d", zState.PhysicalEnergy)
	}
	advanceZEventLifecycle(db, 1, userID, time.Now())
	zState, _, _ = db.GetZState(1, userID)
	if zState.PhysicalEnergy != 55 {
		t.Fatalf("chain impact repeated: %d", zState.PhysicalEnergy)
	}
}

func TestCloseEventChainIsScoped(t *testing.T) {
	_, db := newLifeHandler(t)
	day := "2026-12-01"
	if err := db.InsertZEvents(1, "account:1/user:close-a", []store.ZEvent{{
		Day: day, Title: "感冒", Stage: "trigger", ChainID: "c1", ChainOpen: true, ExpiresDay: day,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, "account:1/user:close-b", []store.ZEvent{{
		Day: day, Title: "感冒", Stage: "trigger", ChainID: "c1", ChainOpen: true, ExpiresDay: day,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.CloseEventChain(1, "account:1/user:close-a", "c1"); err != nil {
		t.Fatal(err)
	}
	if chains, _ := db.ListOpenEventChains(1, "account:1/user:close-a", day, time.Now()); len(chains) != 0 {
		t.Fatalf("closed chain still open: %+v", chains)
	}
	if chains, _ := db.ListOpenEventChains(1, "account:1/user:close-b", day, time.Now()); len(chains) != 1 {
		t.Fatalf("other user chain touched: %+v", chains)
	}
}

func TestLifeSnapshotSuppressesNegativeDrama(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:suppress-u1"
	saveLifeProfile(t, db, userID, "comfortable")
	now := time.Date(2026, 12, 2, 19, 30, 0, 0, time.Local)
	day := now.Format("2006-01-02")
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 8 * 60, EndMin: 18 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeState(1, userID, store.LifeState{
		Fatigue: 85, Hydration: 80, Health: 100, LastTick: now,
	}); err != nil {
		t.Fatal(err)
	}
	if line := h.lifeSnapshotLineWithSuppress(1, userID, now, true); strings.Contains(line, "眼睛发酸") {
		t.Fatalf("negative drama should be suppressed: %q", line)
	}
	if line := h.lifeSnapshotLine(1, userID, now); !strings.Contains(line, "眼睛发酸") {
		t.Fatalf("normal snapshot should keep fatigue drama: %q", line)
	}
}

func TestOXYZSnapshotSuppressesNegativeDramaOnComfort(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	h.SetLifeConfig(config.LifeConfig{Enabled: boolPointer(true)})
	saveLifeProfile(t, db, userID, "comfortable")
	if err := db.SaveLifeState(1, userID, store.LifeState{
		Fatigue: 85, Hydration: 80, Health: 100, LastTick: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	snap, _ := h.oxyzSnapshotWithEffect(userID, "别硬撑了", chainTurnEffect{suppressNegativeDrama: true}, snapshotClassDaily)
	if strings.Contains(snap, "眼睛发酸") {
		t.Fatalf("comfort turn leaked negative drama: %s", snap)
	}
	snap, _ = h.oxyzSnapshotWithEffect(userID, "别硬撑了", chainTurnEffect{}, snapshotClassDaily)
	if !strings.Contains(snap, "眼睛发酸") {
		t.Fatalf("normal turn should keep fatigue drama: %s", snap)
	}
}

func TestLifeSnapshotCoversEveningGap(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:evening-u2"
	saveLifeProfile(t, db, userID, "comfortable")
	now := time.Date(2026, 12, 2, 19, 30, 0, 0, time.Local)
	day := now.Format("2006-01-02")
	if err := db.ReplaceLifeSchedule(1, userID, day, []store.LifeBlock{
		{BlockID: 1, StartMin: 8 * 60, EndMin: 18 * 60, Kind: "work", Title: "值班"},
	}); err != nil {
		t.Fatal(err)
	}
	profile, _, _ := db.GetLifeProfile(1, userID)
	expected := eveningFallbackTitle("1:"+userID+":"+day, 18*60, profile)
	line := h.lifeSnapshotLine(1, userID, now)
	if !strings.Contains(line, "19:30 "+expected) || strings.Contains(line, "在家") {
		t.Fatalf("evening snapshot should use the stable fallback %q: %q", expected, line)
	}
}

// 批 8：lifeSettings 零值三态必须可区分且可打印。
//
// ⚠ A10 形状防御：三个状态各用一条**值断言**，不许只断 "!= nil" 或 "== true"。
// 批 9 §3 实测的缺陷：从未调 SetLifeConfig 的 handler，h.life 是零值 {Enabled:false}，
// 与「调过但显式关掉」在结构上同形 ⇒ 「没配」与「配了关掉」无法区分。
func TestLifeSettingsTriStateIsDistinguishable(t *testing.T) {
	// 状态一：未配置（从未调 SetLifeConfig）
	unset := NewHandler(nil, nil)
	src, enabled, economy, blocks := unset.LifeConfigSource()
	if src != "unset" {
		t.Fatalf("未配置来源应标 unset，实际 %q", src)
	}
	if enabled || economy || blocks != 0 {
		t.Fatalf("未配置必须是零值：enabled=%v economy=%v blocks=%d", enabled, economy, blocks)
	}

	// 状态二：显式关闭
	off := false
	disabled := NewHandler(nil, nil)
	disabled.SetLifeConfigFrom(config.LifeConfig{Enabled: &off, MaxScheduleBlock: 8}, "account")
	src, enabled, economy, blocks = disabled.LifeConfigSource()
	if src != "account" {
		t.Fatalf("显式关来源应标 account，实际 %q", src)
	}
	if enabled {
		t.Fatal("显式关必须 Enabled=false")
	}
	if blocks != 8 {
		t.Fatalf("显式关仍须保留 MaxScheduleBlock=8，实际 %d", blocks)
	}

	// 状态三：显式开启
	on := true
	enabledHandler := NewHandler(nil, nil)
	enabledHandler.SetLifeConfigFrom(config.LifeConfig{Enabled: &on, MaxScheduleBlock: 8}, "account")
	src, enabled, economy, blocks = enabledHandler.LifeConfigSource()
	if src != "account" || !enabled || blocks != 8 {
		t.Fatalf("显式开应读回 {account,true,_,8}，实际 {%s,%v,%v,%d}", src, enabled, economy, blocks)
	}

	// 三态两两可区分（这是本测试的核心：不能有两个状态读数相同）
	if src == "" {
		t.Fatal("来源标签不得为空串")
	}
}

// 批 8 补件一：配置日志必须由 LifeConfigSource() 供给（真生产读者）。
//
// ⚠ 补件前日志直接用局部 settings，而 LifeConfigSource() 只有测试在调
// ⇒ 改坏它日志照样正确（测零件不等于测装配）。本测试断言**日志内容本身**。
func TestLifeConfigLogIsFedByLifeConfigSource(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(origOut)
		log.SetFlags(origFlags)
	}()

	h := NewHandler(nil, nil)
	on := true
	h.SetLifeConfigFrom(config.LifeConfig{Enabled: &on, MaxScheduleBlock: 8}, "account")

	got := buf.String()
	const want = "[life] config applied: source=account enabled=true economy=true max_schedule_blocks=8"
	if !strings.Contains(got, want) {
		t.Fatalf("配置日志必须由 LifeConfigSource 供给，期望含 %q，实际 %q", want, got)
	}
}
