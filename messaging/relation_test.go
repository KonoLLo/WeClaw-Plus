package messaging

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newRelationTestManager(t *testing.T) (*RelationManager, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewRelationManager(db, time.Local), db
}

func TestRelationConflictEntersCoolingAndApologyHeals(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	// 熟络阶段、经验值刚过门槛：一次冲突就会跌破，进入冷静期。
	if err := db.SetRelationState(1, user, store.RelationState{
		Stage: "熟络", Exp: 185, LastExp: 185, LastSeen: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "滚，别理我", true)
	state, _, _ := db.GetRelationState(1, user)
	if state.CooldownUntil.IsZero() {
		t.Fatalf("conflict should start cooling: %+v", state)
	}
	if hint := m.ToneHint(1, user); !strings.Contains(hint, "冷静期") {
		t.Fatalf("cooling tone hint = %q", hint)
	}
	m.Observe(1, user, "对不起，我错了", true)
	state, _, _ = db.GetRelationState(1, user)
	if !state.CooldownUntil.IsZero() {
		t.Fatalf("apology should clear cooling: %+v", state)
	}
	if state.Reconciliations != 1 {
		t.Fatalf("apology after conflict should count one reconciliation: %+v", state)
	}
	if hint := m.ToneHint(1, user); !strings.Contains(hint, "刚和好") {
		t.Fatalf("warm tone hint = %q", hint)
	}
}

func TestRelationOrdinaryComplaintsDoNotCost(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	if err := db.SetRelationState(1, user, store.RelationState{
		Stage: "熟络", Exp: 200, LastExp: 200, LastSeen: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"我今天有点生气", "你昨天说滚的那句很好笑", "有点烦，项目又延期了"} {
		m.Observe(1, user, text, true)
	}
	state, _, _ := db.GetRelationState(1, user)
	if state.Exp < 200 || state.Conflicts != 0 {
		t.Fatalf("ordinary complaints must not count as conflict: %+v", state)
	}
	if state.CooldownUntil.IsZero() == false {
		t.Fatalf("unexpected cooling: %+v", state)
	}
	m.Observe(1, user, "你让我很生气", true)
	state, _, _ = db.GetRelationState(1, user)
	if state.Conflicts != 1 {
		t.Fatalf("directed complaint should count as one mild conflict: %+v", state)
	}
}

func TestRelationDailyCapAndTaper(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	for i := 0; i < 40; i++ {
		m.Observe(1, user, "今天上班好累，我跟你说，老板又临时改需求了", true)
	}
	state, _, _ := db.GetRelationState(1, user)
	if state.TodayGain > relationDailyCap {
		t.Fatalf("daily gain exceeded cap: %+v", state)
	}
	if state.Exp > 60 {
		t.Fatalf("one day must not reach 认识: %+v", state)
	}
	firstHalf := state.TodayGain
	before := state.Exp
	for i := 0; i < 10; i++ {
		m.Observe(1, user, "今天上班好累，我跟你说，老板又临时改需求了", true)
	}
	state, _, _ = db.GetRelationState(1, user)
	if state.TodayGain != firstHalf || state.Exp != before {
		t.Fatalf("gain must stop at the daily cap: before=%d now=%+v", before, state)
	}
}

func TestRelationDormantDecayAndReunion(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	now := time.Now()
	if err := db.SetRelationState(1, user, store.RelationState{
		Stage: "熟络", Exp: 300, LastExp: 300, LastSeen: now.Add(-8 * 24 * time.Hour),
		LastActiveDate: now.Add(-8 * 24 * time.Hour).Format("2006-01-02"), ActiveDays: 5,
	}); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "我回来了", true)
	state, _, _ := db.GetRelationState(1, user)
	if state.Exp >= 300 {
		t.Fatalf("dormant period should decay exp: %+v", state)
	}
	if state.Exp < 250 {
		t.Fatalf("decay is capped at %v%%, got %+v", relationDormantMaxDecay*100, state)
	}
	if state.ActiveDays != 6 {
		t.Fatalf("returning should add one active day: %+v", state)
	}
}

func TestRelationStageGatesRequireTimeAndStreak(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	daily := store.RelationState{
		LastSeen: time.Now(), LastActiveDate: time.Now().Format("2006-01-02"),
	}
	// 知己门槛（15 活跃天 / 连续 4 天 / 6 次分享分布 4 天）已满足，
	// 且用户从未冲突、从未道歉、也没写过任何长文。
	daily.Stage, daily.Exp, daily.LastExp = "熟络", 520, 520
	daily.ActiveDays, daily.StreakDays, daily.Moments, daily.MomentDays = 15, 4, 6, 4
	if err := db.SetRelationState(1, user, daily); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "在干嘛", true)
	state, _, _ := db.GetRelationState(1, user)
	if state.Stage != "知己" {
		t.Fatalf("gates met without any conflict should unlock 知己: %+v", state)
	}

	// 分数够了但天数/连续/分享不足：停在知己。
	daily.Stage, daily.Exp, daily.LastExp = "知己", 820, 820
	daily.ActiveDays, daily.StreakDays, daily.Moments, daily.MomentDays = 17, 5, 8, 5
	if err := db.SetRelationState(1, user, daily); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "在干嘛", true)
	state, _, _ = db.GetRelationState(1, user)
	if state.Stage != "知己" {
		t.Fatalf("score alone must not unlock 羁绊: %+v", state)
	}

	daily.ActiveDays, daily.StreakDays, daily.Moments, daily.MomentDays = 45, 10, 20, 12
	if err := db.SetRelationState(1, user, daily); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "在干嘛", true)
	state, _, _ = db.GetRelationState(1, user)
	if state.Stage != "羁绊" {
		t.Fatalf("gates met should unlock 羁绊: %+v", state)
	}
}

func TestRelationShortLifeMessageCounts(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	m.Observe(1, user, "今天加班好累", true)
	state, _, _ := db.GetRelationState(1, user)
	if state.Moments != 1 || state.MomentDays != 1 {
		t.Fatalf("short life message should count as a moment: %+v", state)
	}
	// 同一天多条只算 1 个分享天，但次数照计。
	m.Observe(1, user, "老板又改需求", true)
	state, _, _ = db.GetRelationState(1, user)
	if state.Moments != 2 || state.MomentDays != 1 {
		t.Fatalf("moment days must count once per day: %+v", state)
	}
	// 寒暄不计数。
	m.Observe(1, user, "你好呀", true)
	state, _, _ = db.GetRelationState(1, user)
	if state.Moments != 2 {
		t.Fatalf("small talk must not count as a moment: %+v", state)
	}
}

func TestRelationStreakCountsConsecutiveDays(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	if err := db.SetRelationState(1, user, store.RelationState{
		Stage: "认识", Exp: 80, LastExp: 80, LastSeen: time.Now().Add(-20 * time.Hour),
		LastActiveDate: yesterday, ActiveDays: 3, StreakDays: 2,
	}); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "早", true)
	state, _, _ := db.GetRelationState(1, user)
	if state.StreakDays != 3 || state.ActiveDays != 4 {
		t.Fatalf("consecutive day should extend streak: %+v", state)
	}

	// 断了一天则连续天数归 1。
	if err := db.SetRelationState(1, user, store.RelationState{
		Stage: "认识", Exp: 80, LastExp: 80, LastSeen: time.Now().Add(-48 * time.Hour),
		LastActiveDate: time.Now().AddDate(0, 0, -2).Format("2006-01-02"), ActiveDays: 4, StreakDays: 3,
	}); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "早", true)
	state, _, _ = db.GetRelationState(1, user)
	if state.StreakDays != 1 {
		t.Fatalf("broken streak must reset: %+v", state)
	}
}

func TestRelationDeepDaysCountOncePerDay(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	deep := "我最近工作压力特别大，每天加班到很晚，感觉有点撑不住了，想跟你说说这些事，其实我一直在纠结要不要换个工作，换的话又担心收入不稳定"
	m.Observe(1, user, deep, true)
	m.Observe(1, user, deep+"，你说我该怎么办", true)
	state, _, _ := db.GetRelationState(1, user)
	if state.DeepTalks != 2 {
		t.Fatalf("deep talks should count each time: %+v", state)
	}
	if state.DeepDays != 1 {
		t.Fatalf("deep days must count once per day: %+v", state)
	}
}

func TestRelationRecoversWithoutApology(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	if err := db.SetRelationState(1, user, store.RelationState{
		Stage: "熟络", Exp: 185, LastExp: 185, LastSeen: time.Now(),
		LastActiveDate: time.Now().Format("2006-01-02"), ActiveDays: 10,
	}); err != nil {
		t.Fatal(err)
	}
	m.Observe(1, user, "你真是废物", true)
	state, _, _ := db.GetRelationState(1, user)
	if state.CooldownUntil.IsZero() {
		t.Fatalf("conflict should start cooling: %+v", state)
	}
	// 用户不道歉，只是过一会儿正常聊天。
	m.Observe(1, user, "算了，帮我看看这个报错", true)
	state, _, _ = db.GetRelationState(1, user)
	if !state.CooldownUntil.IsZero() {
		t.Fatalf("normal chat should end the cooling period: %+v", state)
	}
	if state.Reconciliations != 1 {
		t.Fatalf("recovery without apology should be recorded as reconciliation: %+v", state)
	}
	if hint := m.ToneHint(1, user); !strings.Contains(hint, "刚和好") {
		t.Fatalf("warm hint expected after recovery: %q", hint)
	}
}

func TestRelationApologyFarmingIsLimited(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	for i := 0; i < 5; i++ {
		m.Observe(1, user, "对不起", true)
	}
	state, _, _ := db.GetRelationState(1, user)
	if state.Exp > 15 {
		t.Fatalf("apology without conflict must not farm exp: %+v", state)
	}
	if state.Reconciliations != 0 {
		t.Fatalf("no conflict means no reconciliation: %+v", state)
	}
}

func TestRelationToneHintsAndStatus(t *testing.T) {
	m, db := newRelationTestManager(t)
	user := "account:1/user:u1"
	cases := []struct {
		stage string
		want  string
	}{
		{"陌生", "陌生"},
		{"认识", "认识"},
		{"熟络", "熟络"},
		{"知己", "知己"},
		{"羁绊", "羁绊"},
	}
	for _, c := range cases {
		if err := db.SetRelationState(1, user, store.RelationState{Stage: c.stage, Exp: 500, LastExp: 500, LastSeen: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if hint := m.ToneHint(1, user); !strings.Contains(hint, c.want) {
			t.Fatalf("stage %s hint = %q", c.stage, hint)
		}
	}
	if status := m.Status(1, user); !strings.Contains(status, "关系状态") || !strings.Contains(status, "羁绊") {
		t.Fatalf("status = %q", status)
	}
	if mood := m.MoodHint(1, user); mood != "" {
		t.Fatalf("mood hint should stay empty outside cooling: %q", mood)
	}
}

func TestRelationDisabledWritesNothing(t *testing.T) {
	m, db := newRelationTestManager(t)
	m.SetEnabled(false)
	m.Observe(1, "account:1/user:u1", "喜欢你", true)
	if _, ok, _ := db.GetRelationState(1, "account:1/user:u1"); ok {
		t.Fatal("disabled relation manager must not write state")
	}
	if hint := m.ToneHint(1, "account:1/user:u1"); hint != "" {
		t.Fatalf("disabled hint = %q", hint)
	}
}
