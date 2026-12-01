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
	out := assembleSnapshot(parts, 300, 480)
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
	out := assembleSnapshot(parts, 300, 480)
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
