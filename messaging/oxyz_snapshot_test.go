package messaging

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestOXYZSnapshotIncludesChainCause(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true), SnapshotMaxRunes: 500, SnapshotHardMaxRunes: 600})
	now := time.Now().In(h.timeLocation())
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	today := now.Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: yesterday, Title: "淋了冷雨", Stage: "trigger", ChainID: "c1", ChainStep: 0, ChainOpen: true},
		{Day: today, Title: "嗓子疼", Stage: "trigger", ChainID: "c1", ChainStep: 1, ChainOpen: true},
	}); err != nil {
		t.Fatal(err)
	}
	snap := h.oxyzSnapshot(userID, "今天有点难受")
	if !strings.Contains(snap, "嗓子疼（因为淋了冷雨）") {
		t.Fatalf("snapshot missing chain cause: %s", snap)
	}
}

func TestOXYZSnapshotSuppressesTriggerButKeepsWeakState(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true), SnapshotMaxRunes: 500, SnapshotHardMaxRunes: 600})
	today := time.Now().In(h.timeLocation()).Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainStep: 0, ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	snap, _ := h.oxyzSnapshotWithEffect(userID, "快吃药", chainTurnEffect{
		suppressChain: true,
		stateFact:     "Z:身体状态不佳",
	}, snapshotClassForMessage("快吃药"))
	if strings.Contains(snap, "嗓子疼") {
		t.Fatalf("suppressed trigger leaked: %s", snap)
	}
	if !strings.Contains(snap, "身体状态不佳") {
		t.Fatalf("weak state fact missing: %s", snap)
	}
}

func TestOXYZSnapshotAppliesImpulseOnlyWhenChainSignalOn(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	if err := db.SaveYState(1, userID, store.YState{Valence: 0.1, Energy: 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO y_impulse_state(account_id, user_id, valence, energy, until, reason, updated_at)
		VALUES(?, ?, ?, 15, ?, 'heal', ?)`, 1, userID, 0.08, now.Add(time.Hour).Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}
	on := true
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true), ChainSignal: &on})
	if snap := h.oxyzSnapshot(userID, "在吗"); !strings.Contains(snap, "心情0.2") || !strings.Contains(snap, "能量75") {
		t.Fatalf("active impulse should raise displayed mood and energy: %s", snap)
	}
	off := false
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true), ChainSignal: &off})
	if snap := h.oxyzSnapshot(userID, "在吗"); !strings.Contains(snap, "心情0.1") || !strings.Contains(snap, "能量60") || strings.Contains(snap, "心情0.2") {
		t.Fatalf("chain_signal=false must ignore existing impulse: %s", snap)
	}
}

func TestOXYZDefaultsFullyOnUnlessExplicitlyDisabled(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetOXYZConfig(config.OXYZConfig{})
	settings := h.oxyzSettings()
	if !settings.Enabled || !settings.Thought || !settings.ConsistencyCheck || !settings.Retell || !settings.Proactive || !settings.Expand || !settings.ChainSignal {
		t.Fatalf("OXYZ defaults=%#v", settings)
	}
	off := false
	h.SetOXYZConfig(config.OXYZConfig{Enabled: &off})
	if h.oxyzSettings().Enabled {
		t.Fatal("explicit enabled=false must disable OXYZ")
	}
}

func newSnapshotHandler(t *testing.T) (*Handler, *store.DB, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := NewHandler(nil, nil)
	h.usage = db
	h.SetAccountID(1)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := store.ScopedUserID(1, "wx-u")
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		BaseTags:        `{"base":"高冷","traits":["嘴硬心软"]}`,
		WorldDict:       `{"race":"鲸鱼娘","weakness":"缺水"}`,
		AbsoluteAnchors: `["绝不提分手"]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	return h, db, userID
}

func TestAssembleSnapshotSoftToHardKeepsAll(t *testing.T) {
	parts := []snapPart{
		{text: "O:鲸鱼娘", priority: 95, order: 10, hard: true},
		{text: strings.Repeat("软", 350), priority: 65, order: 80},
		{text: "纠错事实", priority: 100, order: 40, hard: true},
	}
	out, _ := assembleSnapshot(parts, 300, 480)
	n := utf8.RuneCountInString(out)
	if n <= 300 || n > 480 {
		t.Fatalf("mid-range snapshot should be complete and <=480, got %d: %q", n, out)
	}
	if !strings.Contains(out, "O:鲸鱼娘") || !strings.Contains(out, "纠错事实") || !strings.Contains(out, strings.Repeat("软", 100)) {
		t.Fatalf("all facts should survive in mid range: %q", out)
	}
}

func TestAssembleSnapshotOverHardKeepsHardAndTruncatesSoft(t *testing.T) {
	parts := []snapPart{
		{text: "O:鲸鱼娘", priority: 95, order: 10, hard: true},
		{text: strings.Repeat("乙", 160), priority: 55, order: 90},
		{text: strings.Repeat("甲", 160), priority: 65, order: 80},
		{text: "纠错事实", priority: 100, order: 40, hard: true},
	}
	out, _ := assembleSnapshot(parts, 300, 480)
	n := utf8.RuneCountInString(out)
	if n > 480 {
		t.Fatalf("snapshot over hard cap: %d", n)
	}
	if !strings.Contains(out, "O:鲸鱼娘") || !strings.Contains(out, "纠错事实") {
		t.Fatalf("hard facts must never be dropped: %q", out)
	}
	if !strings.HasSuffix(out, "】") {
		t.Fatalf("snapshot should end on a boundary: %q", out)
	}
}

func TestSnapshotStaysUnderBudgetAndKeepsKeyFacts(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	if err := db.SaveYState(1, userID, store.YState{Valence: -0.6, Energy: 60, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveZState(1, userID, store.ZState{CurrentActivity: "在公司加班赶一个很长很长的项目", PhysicalEnergy: 35, SleepWindow: "晚睡（约00:30-08:00）"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{
		ActiveDays: 40, StreakDays: 5, CooldownUntil: time.Now().Add(6 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: day, Title: strings.Repeat("被老板当众批评", 5), Kind: "life", Stage: "trigger", Weight: 2, Detail: strings.Repeat("会议室里所有人都看着你", 5)},
		{Day: day, Title: strings.Repeat("地铁又晚点", 6), Kind: "life", Stage: "trigger", Weight: 1, Detail: strings.Repeat("站台上挤满了人", 6)},
		{Day: day, Title: strings.Repeat("想起明天要交的东西", 5), Kind: "life", Stage: "seed", Weight: 1},
	}); err != nil {
		t.Fatal(err)
	}
	snap := h.oxyzSnapshot(userID, "你记错了，我说的是上周的事")
	if utf8.RuneCountInString(snap) > 480 {
		t.Fatalf("snapshot = %d runes: %q", utf8.RuneCountInString(snap), snap)
	}
	for _, want := range []string{"闷闷不乐", "冷战中", "纠正", "在公司加班"} {
		if !strings.Contains(snap, want) {
			t.Fatalf("snapshot lost key fact %q: %q", want, snap)
		}
	}
}

func TestSnapshotMoodTierOnlyAtMidLow(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	if err := db.SaveYState(1, userID, store.YState{Valence: -0.6, Energy: 60, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if snap := h.oxyzSnapshot(userID, "在忙"); !strings.Contains(snap, "闷闷不乐") {
		t.Fatalf("mid-low valence should add mood fact: %q", snap)
	}

	if err := db.SaveYState(1, userID, store.YState{Valence: -0.4, Energy: 60, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if snap := h.oxyzSnapshot(userID, "在忙"); strings.Contains(snap, "闷闷不乐") {
		t.Fatalf("normal mood must not claim low mood: %q", snap)
	}

	// 极端档仍走旧账兜底，不应再叠加“闷闷不乐”。
	if err := db.SaveYState(1, userID, store.YState{Valence: -0.9, Energy: 10, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	snap := h.oxyzSnapshot(userID, "在忙")
	if !strings.Contains(snap, "莫名低落") {
		t.Fatalf("extreme tier should keep short-circuit: %q", snap)
	}
	if strings.Contains(snap, "闷闷不乐") {
		t.Fatalf("extreme tier should not add mid-low line: %q", snap)
	}
}

// F3：过期事件不得再占用“现在”。ExpiresDay 一过即失活，哪怕状态仍是 active。
func TestZEventActiveRejectsExpiredEvent(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.Local)
	base := store.ZEvent{Status: "active", ActivateAt: now.Add(-time.Hour)}
	expired := base
	expired.ExpiresDay = "2026-12-04"
	if zEventActive(expired, now) {
		t.Fatal("过期事件仍被判为 active（F3 未修）")
	}
	today := base
	today.ExpiresDay = "2026-12-05"
	if !zEventActive(today, now) {
		t.Fatal("当日未过期事件被误判失效")
	}
	noExpiry := base
	if !zEventActive(noExpiry, now) {
		t.Fatal("无过期日事件应保持原语义")
	}
	future := base
	future.ActivateAt = now.Add(time.Hour)
	if zEventActive(future, now) {
		t.Fatal("未到激活时刻的事件不应算发生")
	}
	for _, status := range []string{"done", "cancelled"} {
		closed := base
		closed.Status = status
		if zEventActive(closed, now) {
			t.Fatalf("状态 %s 不应活跃", status)
		}
	}
}
