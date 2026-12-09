package messaging

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// B6-b2：截断与预算规则的四件（off-by-one／skip-continue／30 rune 门槛／标题按句截）。
const (
	b2SeedText    = "今天在鲸群边缘捡到一块会发光的贝壳她把它贴在耳边听了很久像是听见了很远的地方传来的歌声那是小时候母亲唱过的调子她攥着贝壳一路游回去打算明早带去给那个人看。"
	b2TriggerText = "傍晚在礁石上等潮水她把那条旧围巾重新系好想起去年冬天有人替她挡过一次冷风那人的手很暖她一直记着于是决定今晚早点回去把围巾洗干净晾在窗边。"
	b2DriftNote   = "明天可以自然地说起今天在潮线边捡到的贝壳她把它放在窗台上让月光照了一整夜像是在替谁守着一个小小的约定等那个人来的时候再假装不经意地提一句。"
)

func TestTruncateRunesHonorsMax(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"甲乙丙丁", 4, "甲乙丙丁"},
		{"甲乙丙丁", 3, "甲乙…"},
		{"甲乙丙丁", 1, "…"},
		{"", 3, ""},
		{"甲乙", 0, "甲乙"},
	}
	for _, c := range cases {
		got := truncateRunes(c.in, c.max)
		if got != c.want {
			t.Fatalf("truncateRunes(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
		if c.max > 0 && utf8.RuneCountInString(got) > c.max {
			t.Fatalf("truncateRunes(%q, %d) 输出 %d rune 越过上限", c.in, c.max, utf8.RuneCountInString(got))
		}
	}
	// 预算/30 门槛都靠"输出 ≤ n"；旧实现会给出 30+1。
	if got := truncateRunes(strings.Repeat("字", 100), 30); got != strings.Repeat("字", 29)+"…" {
		t.Fatalf("30 rune 截断期望字面量不符: %q", got)
	}
}

// skip-continue：装不下的大软段只丢自己，后面的小段仍要进；且截断后不足 30 rune 整段不放。
func TestAssembleSnapshotSkipsOversizeSoftPartAndKeepsLater(t *testing.T) {
	parts := []snapPart{
		{text: "O:鲸鱼娘", priority: 95, order: 10, hard: true},
		{text: strings.Repeat("乙", 100), priority: 90, order: 80},
		{text: "甲:短事实", priority: 50, order: 90},
	}
	out, _ := assembleSnapshot(parts, 30, 30)
	if !strings.Contains(out, "甲:短事实") {
		t.Fatalf("大段装不下后，后面的小段被连坐丢弃: %q", out)
	}
	if strings.Contains(out, "乙") {
		t.Fatalf("截断后不足 30 rune 的大段被放了进去: %q", out)
	}
	if n := utf8.RuneCountInString(out); n > 30 {
		t.Fatalf("输出越过 hardMax: %d > 30（%q）", n, out)
	}
	t.Logf("hardMax=30 行为读数: 输出=%q（%d rune，大段乙被丢、后段甲仍在）", out, utf8.RuneCountInString(out))
}

func zPlanReply(seed, trigger string) string {
	payload := map[string]any{
		"activity":        "在家",
		"physical_energy": 60,
		"events": []map[string]any{{
			"kind": "life", "seed": seed, "trigger": trigger, "detail": "细节", "weight": 1,
		}},
	}
	blob, _ := json.Marshal(payload)
	return string(blob)
}

// 三个 title 落点中的前两个（seed／trigger）：40→56 且改按句截。
func TestNightlySeedAndTriggerTitlesUseSentenceCap(t *testing.T) {
	now := time.Now().In(time.Local)
	db, userID := newProactiveEnv(t, "wx-b2-title", now)
	today := now.Format("2006-01-02")
	stub := &proactiveStub{reply: zPlanReply(b2SeedText, b2TriggerText)}
	inserted := false
	for seed := int64(1); seed <= 40 && !inserted; seed++ {
		rng := rand.New(rand.NewSource(seed))
		if err := runZPlanWithEvents(db, stub, 1, userID, now, today, rng, true); err != nil {
			t.Fatal(err)
		}
		events, err := db.ListZEventsSince(1, userID, today, "trigger")
		if err != nil {
			t.Fatal(err)
		}
		inserted = len(events) > 0
	}
	if !inserted {
		t.Fatal("40 个种子都没抽中事件，夹具失效")
	}
	triggers, err := db.ListZEventsSince(1, userID, today, "trigger")
	if err != nil || len(triggers) == 0 {
		t.Fatalf("trigger 事件缺失: %v", err)
	}
	seedDay := now.AddDate(0, 0, 1).Format("2006-01-02")
	seeds, err := db.ListZEventsSince(1, userID, seedDay, "seed")
	if err != nil || len(seeds) == 0 {
		t.Fatalf("seed 事件缺失: %v", err)
	}
	assertSentenceTitle(t, "trigger", triggers[0].Title)
	assertSentenceTitle(t, "seed", seeds[0].Title)
	t.Logf("trigger title=%d runes, seed title=%d runes", utf8.RuneCountInString(triggers[0].Title), utf8.RuneCountInString(seeds[0].Title))
}

// P1-8 收口：这条夹具只含逗号、没有句末标点，40/56 两个 cap 才能互斥。
// 走 runZPlanWithEvents 落库路径，断言标题是字面量 55 rune；56→40 变异必须红（读到 37）。
func TestNightlyTitleCapDiscriminates40From56(t *testing.T) {
	const longTrigger = "今天先去码头把鱼网补好，补完已经中午了，她顺手把湿透的外套拧干挂在船棚下，傍晚又绕去旧书店问有没有新到的画册，"
	if got := utf8.RuneCountInString(longTrigger); got != 55 {
		t.Fatalf("夹具 rune 数=%d，want 55", got)
	}
	now := time.Now().In(time.Local)
	db, userID := newProactiveEnv(t, "wx-b2-cap-40-56", now)
	today := now.Format("2006-01-02")
	stub := &proactiveStub{reply: zPlanReply(b2SeedText, longTrigger)}
	var triggerTitle string
	for seed := int64(1); seed <= 40 && triggerTitle == ""; seed++ {
		rng := rand.New(rand.NewSource(seed))
		if err := runZPlanWithEvents(db, stub, 1, userID, now, today, rng, true); err != nil {
			t.Fatal(err)
		}
		events, err := db.ListZEventsSince(1, userID, today, "trigger")
		if err != nil {
			t.Fatal(err)
		}
		if len(events) > 0 {
			triggerTitle = events[0].Title
		}
	}
	if triggerTitle == "" {
		t.Fatal("40 个种子都没抽中 trigger，夹具失效")
	}
	if got := utf8.RuneCountInString(triggerTitle); got != 55 {
		t.Fatalf("trigger title rune 数=%d，want 55（56→40 变异应读到 37）：%q", got, triggerTitle)
	}
}

// 第三个 title 落点（mood patch note）。
func TestODriftNoteTitleUsesSentenceCap(t *testing.T) {
	now := time.Now().In(time.Local)
	db, userID := newProactiveEnv(t, "wx-b2-drift", now)
	for i := 0; i < 6; i++ {
		if err := db.AppendArchive(1, userID, "user", fmt.Sprintf("最近有点累，第%d次加班", i+1), "", now.Add(-time.Duration(i+1)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	stub := &proactiveStub{reply: `{"add":[],"remove":[],"severity":0.9,"note":"` + b2DriftNote + `"}`}
	if err := runODrift(db, stub, 1, userID, now); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListZEventsSince(1, userID, now.Format("2006-01-02"), "seed")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Kind != "mood" {
			continue
		}
		found = true
		assertSentenceTitle(t, "mood", event.Title)
		t.Logf("mood title=%d runes", utf8.RuneCountInString(event.Title))
	}
	if !found {
		t.Fatal("severity≥0.6 时必须写入 mood seed 事件")
	}
}

// triggers cap 90→118 的独立针（联动：title 放宽但 triggers 不放宽会把 Z:今天 挤掉）。
func TestSnapshotTriggerLineCapIs118(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true), SnapshotMaxRunes: 500, SnapshotHardMaxRunes: 600})
	if err := db.SaveZState(1, userID, store.ZState{CurrentActivity: "在家"}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().In(h.timeLocation()).Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: day, Title: strings.Repeat("事件甲很长", 12), Kind: "life", Stage: "trigger", Weight: 3},
		{Day: day, Title: strings.Repeat("事件乙也长", 12), Kind: "work", Stage: "trigger", Weight: 2},
	}); err != nil {
		t.Fatal(err)
	}
	snap, _ := h.oxyzSnapshotWithEffect(userID, "在吗", chainTurnEffect{}, snapshotClassDaily)
	start := strings.Index(snap, "Z:今天")
	if start < 0 {
		t.Fatalf("快照缺 Z:今天 段: %q", snap)
	}
	rest := snap[start:]
	end := strings.IndexAny(rest, "；】")
	if end < 0 {
		t.Fatalf("Z:今天 段没有结束符: %q", rest)
	}
	line := rest[:end]
	if n := utf8.RuneCountInString(line); n != 118 {
		t.Fatalf("Z:今天 段 = %d rune, want 118（cap 未生效或 title/triggers 未同批放宽）: %q", n, line)
	}
	if !strings.Contains(line, "…") {
		t.Fatalf("长触发串应在 118 处截断: %q", line)
	}
}

func assertSentenceTitle(t *testing.T, label, title string) {
	t.Helper()
	if n := utf8.RuneCountInString(title); n <= 56 {
		t.Fatalf("%s 标题 %d rune：仍停在旧 40 cap 或在 56 内被截，夹具或规则未生效（%q）", label, n, title)
	}
	if !strings.HasSuffix(title, "。") {
		t.Fatalf("%s 标题未停在句末: %q", label, title)
	}
	if strings.Contains(title, "…") {
		t.Fatalf("%s 标题带硬截省略号: %q", label, title)
	}
}

// b1 遗留结论入测试：真实量级（2267 rune origin 造件）下，双档仍等长且都进不了门禁窗口
// ⇒ “门禁档在现网永不触发”。将来 cap 调大把这条压红，就是该重算的时候。
func TestLargeOriginSnapshotStaysBelowGateClass(t *testing.T) {
	h, _, userID := newSnapshotHandler(t)
	unit := "深海里的歌者，声音能穿过很远的礁群，她习惯把心事藏进潮汐里。"
	base := strings.Builder{}
	for utf8.RuneCountInString(base.String()) < 2267 {
		base.WriteString(unit)
	}
	longBase := string([]rune(base.String())[:2267])
	if err := h.usage.SaveAgentOrigin(1, userID, store.AgentOrigin{
		BaseTags:        fmt.Sprintf(`{"base":%q,"traits":["嘴硬心软","认死理","怕冷"]}`, longBase),
		WorldDict:       `{"race":"鲸鱼娘","weakness":"缺水"}`,
		AbsoluteAnchors: `["绝不提分手"]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	daily, _ := h.oxyzSnapshotWithEffect(userID, "在吗", chainTurnEffect{}, snapshotClassDaily)
	gate, _ := h.oxyzSnapshotWithEffect(userID, "在吗", chainTurnEffect{}, snapshotClassGate)
	dailyRunes := utf8.RuneCountInString(daily)
	gateRunes := utf8.RuneCountInString(gate)
	t.Logf("2267 rune origin 下的快照: daily=%d runes, gate=%d runes", dailyRunes, gateRunes)
	if dailyRunes != gateRunes {
		t.Fatalf("默认 cap 下两档已分叉（daily=%d gate=%d）⇒ 需要重算“门禁档是否可达”", dailyRunes, gateRunes)
	}
	if dailyRunes >= 642 {
		t.Fatalf("快照 %d rune 已达门禁窗口 (642,662]，本结论过期，需重排预算", dailyRunes)
	}
}
