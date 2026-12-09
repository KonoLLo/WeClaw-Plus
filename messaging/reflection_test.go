package messaging

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestReflectionWindows(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	m := &ReflectionManager{loc: loc}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, loc) // 周三

	day := m.dayWindow(now)
	if day.key != "2026-12-01" || !day.start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("day window = %+v", day)
	}
	if !day.dueAt.Equal(time.Date(2026, 12, 2, 3, 0, 0, 0, loc)) {
		t.Fatalf("day due = %v", day.dueAt)
	}

	week := m.weekWindow(now)
	if week.key != "2026-W48" || !week.start.Equal(time.Date(2026, 11, 23, 0, 0, 0, 0, loc)) {
		t.Fatalf("week window = %+v", week)
	}
	if !week.dueAt.Equal(time.Date(2026, 11, 30, 3, 30, 0, 0, loc)) {
		t.Fatalf("week due = %v", week.dueAt)
	}

	month := m.monthWindow(now)
	if month.key != "2026-11" || !month.start.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("month window = %+v", month)
	}
	if !month.dueAt.Equal(time.Date(2026, 12, 1, 4, 0, 0, 0, loc)) {
		t.Fatalf("month due = %v", month.dueAt)
	}
}

func TestReflectionFailRetrySchedule(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := &ReflectionManager{db: db, loc: time.Local}
	user := store.ArchiveUser{AccountID: 1, UserID: "account:1/user:u1"}
	window := reflectionWindow{kind: "day", key: "2026-11-29"}
	now := time.Now()

	m.fail(user, window, "第一次", now)
	state, _, _ := db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 1 || state.NextRetryAt.Sub(now) < 9*time.Minute {
		t.Fatalf("attempt1 state = %+v", state)
	}
	m.fail(user, window, "第二次", now)
	state, _, _ = db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 2 || state.NextRetryAt.Sub(now) < 29*time.Minute {
		t.Fatalf("attempt2 state = %+v", state)
	}
	m.fail(user, window, "第三次", now)
	state, _, _ = db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 3 || state.NextRetryAt.Sub(now) < 59*time.Minute {
		t.Fatalf("attempt3 state = %+v", state)
	}
	// 三次失败后不再自动重试。
	m.runDue(user, window, now.Add(2*time.Hour))
	state, _, _ = db.GetReflectionState(1, user.UserID, "day", "2026-11-29")
	if state.Attempts != 3 {
		t.Fatalf("max attempts should stay 3, got %+v", state)
	}
}

type reflectionFakeAgent struct {
	fakeAgent
	reply   string
	err     error
	prompts []string
}

func (f *reflectionFakeAgent) ChatClean(_ context.Context, prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	return f.reply, f.err
}

func newReflectionTestManager(t *testing.T, reply string, modelErr error) (*ReflectionManager, *store.DB, string, *reflectionFakeAgent) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	readDB, err := store.OpenReadOnly(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readDB.Close() })
	memory, err := NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	ag := &reflectionFakeAgent{reply: reply, err: modelErr}
	m := NewReflectionManager(db, readDB, memory, func(int64) agent.Agent {
		return ag
	}, func(int64) string { return "" }, time.Local, 20000)
	return m, db, "account:1/user:u1", ag
}

func insertTestHighlight(t *testing.T, db *store.DB, userID string, now time.Time) {
	t.Helper()
	if _, err := db.SQL().Exec(`INSERT INTO signal_highlights(account_id, user_id, chain_id, signal, user_text, created_at, consumed)
		VALUES(1, ?, 'c1', 'heal', '快吃药', ?, 0)`, userID, now.Unix()); err != nil {
		t.Fatal(err)
	}
}

func TestReflectionConsumesHighlightsAfterModelSuccess(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[]}`, nil)
	now := time.Now().In(time.Local)
	insertTestHighlight(t, db, userID, now)
	window := reflectionWindow{
		kind:  "day",
		key:   now.AddDate(0, 0, -1).Format("2006-01-02"),
		start: now.AddDate(0, 0, -1),
		end:   now,
		dueAt: now.Add(-time.Hour),
	}
	m.execute(store.ArchiveUser{AccountID: 1, UserID: userID}, window)
	if len(ag.prompts) != 1 || !strings.Contains(ag.prompts[0], "快吃药") || !strings.Contains(ag.prompts[0], "关键时刻") {
		t.Fatalf("highlight should be sent to the model: %#v", ag.prompts)
	}
	pending, err := db.ListPendingSignalHighlights(1, userID, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("successful empty extraction must consume highlights: %#v err=%v", pending, err)
	}
}

func TestReflectionKeepsHighlightsWhenModelFails(t *testing.T) {
	m, db, userID, _ := newReflectionTestManager(t, "", errors.New("timeout"))
	now := time.Now().In(time.Local)
	insertTestHighlight(t, db, userID, now)
	window := reflectionWindow{
		kind:  "day",
		key:   now.AddDate(0, 0, -1).Format("2006-01-02"),
		start: now.AddDate(0, 0, -1),
		end:   now,
		dueAt: now.Add(-time.Hour),
	}
	m.execute(store.ArchiveUser{AccountID: 1, UserID: userID}, window)
	pending, err := db.ListPendingSignalHighlights(1, userID, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("failed extraction must keep highlights pending: %#v err=%v", pending, err)
	}
	state, ok, _ := db.GetReflectionState(1, userID, "day", window.key)
	if !ok || state.Status != "failed" || state.Attempts != 1 {
		t.Fatalf("reflection state = %+v ok=%v", state, ok)
	}
}

func TestReflectionExecuteHidesExpiredAssistantOnlyMemory(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[]}`, nil)
	now := time.Now().In(time.Local)
	entry, _, err := m.memory.UpsertAuto(userID, MemoryLearnedFact{
		Text: "助手给用户留了旧饭团", Category: "note", Layer: "event", Basis: memoryAssistantOnlyBasis,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec("UPDATE memory_entries SET created_at=? WHERE id=?", now.Add(-4*24*time.Hour).Unix(), entry.ID); err != nil {
		t.Fatal(err)
	}
	m.memory.mu.Lock()
	for i := range m.memory.data.Users[userID] {
		if m.memory.data.Users[userID][i].ID == entry.ID {
			m.memory.data.Users[userID][i].CreatedAt = now.Add(-4 * 24 * time.Hour)
		}
	}
	m.memory.mu.Unlock()
	if err := db.AppendArchive(1, userID, "user", "今天好累", "", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	window := reflectionWindow{
		kind: "day", key: now.Format("2006-01-02"),
		start: now.Add(-2 * time.Hour), end: now.Add(2 * time.Hour), dueAt: now.Add(-time.Hour),
	}
	m.executeAt(store.ArchiveUser{AccountID: 1, UserID: userID}, window, now)
	if len(ag.prompts) != 1 {
		t.Fatalf("expected one reflection prompt, got %#v", ag.prompts)
	}
	if !strings.Contains(ag.prompts[0], "今天好累") {
		t.Fatalf("real archive line missing from prompt: %s", ag.prompts[0])
	}
	if strings.Contains(ag.prompts[0], "旧饭团") {
		t.Fatalf("expired assistant_only leaked into reflection existing: %s", ag.prompts[0])
	}
}

func TestReflectionPromptRequiresUserEvidenceForUserFacts(t *testing.T) {
	prompt := buildReflectionPrompt("day", "2026-12-02", "12-02 10:00 助手：都怪你把机房弄乱了\n12-02 10:01 用户：今天好累", nil, nil)
	for _, want := range []string{
		"关系类事实",
		"接受性回应视为接受",
		"与关系事件无关",
		"明确否认",
		"指责/因果归因类",
		"不构成承认",
		"单方面叙事",
		"assistant_only 只能用于这类",
		"用户做过某事的描述",
		"仅助手台词中出现时不写",
		"只保留 3 天",
		"basis=inferred",
		"不能来自助手行",
		"不得从助手的列举",
		"不受归属规则影响",
		"我帮你把机房收拾好了",
		"另起话题",
		"只说自身状态",
		"随便",
		"逐条提取",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing attribution rule %q: %s", want, prompt)
		}
	}
}

func TestReflectionPromptHandlesChainlessHighlight(t *testing.T) {
	prompt := buildReflectionPrompt("day", "2026-12-02", "聊天摘录", nil, []store.SignalHighlight{
		{ID: 1, ChainID: "", Signal: "heal", UserText: "别难过了，我陪你"},
	})
	if !strings.Contains(prompt, "也可能只是当时的低落") || !strings.Contains(prompt, "别难过了，我陪你") {
		t.Fatalf("chainless highlight prompt missing context: %s", prompt)
	}
	if strings.Contains(prompt, "关于这条链") {
		t.Fatalf("prompt must not assume a chain exists: %s", prompt)
	}
}

func TestReflectionExecuteWritesMemories(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	readDB, err := store.OpenReadOnly(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer readDB.Close()
	memory, err := NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	userID := "account:1/user:u1"
	if err := db.AppendArchive(1, userID, "user", "我好喜欢草莓冰淇淋啊", "", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	reply := `{"memories":[{"text":"用户喜欢草莓冰淇淋","category":"profile","layer":"profile","basis":"explicit","confidence":0.85,"occurrences":1}]}`
	m := NewReflectionManager(db, readDB, memory, func(int64) agent.Agent {
		return &reflectionFakeAgent{reply: reply}
	}, func(int64) string { return "" }, time.Local, 20000)

	now := time.Now().In(time.Local)
	window := reflectionWindow{
		kind:  "day",
		key:   now.AddDate(0, 0, -1).Format("2006-01-02"),
		start: now.AddDate(0, 0, -1),
		end:   now,
		dueAt: now.Add(-time.Hour),
	}
	m.execute(store.ArchiveUser{AccountID: 1, UserID: userID}, window)

	list := memory.List(userID)
	if len(list) != 1 || list[0].Text != "用户喜欢草莓冰淇淋" || list[0].Layer != "profile" {
		t.Fatalf("reflection did not write memory: %+v", list)
	}
	state, ok, err := db.GetReflectionState(1, userID, "day", window.key)
	if err != nil || !ok || state.Status != "done" {
		t.Fatalf("reflection state = %+v ok=%v err=%v", state, ok, err)
	}
}

// P1-31(a)：tick 必须补跑已经离开 dayWindow 单日候选的历史日窗。
// 这里先用 failed/attempts=3 模拟“三次失败后搁置”，再走 /复盘 retry 的真实复位，
// 断言下一轮 tickAt 能把 2026-11-20 那天跑完（不是只在当天候选里转圈）。
func TestReflectionTickReplaysHistoricalDayAfterRetryReset(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[]}`, nil)
	oldDay := time.Date(2026, 11, 20, 12, 0, 0, 0, time.Local)
	if err := db.AppendArchive(1, userID, "user", "十一月二十日留下的原话", "", oldDay); err != nil {
		t.Fatal(err)
	}
	if err := db.SetReflectionState(1, userID, "day", "2026-11-20", "failed", reflectionMaxTries, time.Time{}, "复盘模型失败：旧错"); err != nil {
		t.Fatal(err)
	}
	if count, err := db.ResetReflectionFailures(1, userID); err != nil || count != 1 {
		t.Fatalf("ResetReflectionFailures = %d, %v", count, err)
	}
	state, _, _ := db.GetReflectionState(1, userID, "day", "2026-11-20")
	if state.Status != "pending" || state.Attempts != 0 || state.LastError != "" {
		t.Fatalf("retry 复位后 state = %+v，want pending/attempts=0/last_error 清空", state)
	}

	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	m.tickAt(now)

	state, ok, err := db.GetReflectionState(1, userID, "day", "2026-11-20")
	if err != nil || !ok || state.Status != "done" {
		t.Fatalf("历史日窗没有被 tickAt 重放：state=%+v ok=%v err=%v", state, ok, err)
	}
	found := false
	for _, prompt := range ag.prompts {
		if strings.Contains(prompt, "十一月二十日留下的原话") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("重放 prompt 里没有历史原话：%#v", ag.prompts)
	}
}

// 同一宽窗也要接 pending/attempts=0 的行（不依赖 ResetReflectionFailures）。
func TestReflectionTickReplaysHistoricalPendingDay(t *testing.T) {
	m, db, userID, ag := newReflectionTestManager(t, `{"memories":[]}`, nil)
	oldDay := time.Date(2026, 11, 21, 9, 0, 0, 0, time.Local)
	if err := db.AppendArchive(1, userID, "user", "十一月二十一日留下的原话", "", oldDay); err != nil {
		t.Fatal(err)
	}
	if err := db.SetReflectionState(1, userID, "day", "2026-11-21", "pending", 0, time.Time{}, ""); err != nil {
		t.Fatal(err)
	}

	m.tickAt(time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local))

	state, ok, err := db.GetReflectionState(1, userID, "day", "2026-11-21")
	if err != nil || !ok || state.Status != "done" {
		t.Fatalf("pending 历史日窗没有被重放：state=%+v ok=%v err=%v", state, ok, err)
	}
	if len(ag.prompts) == 0 || !strings.Contains(ag.prompts[0], "十一月二十一日留下的原话") {
		t.Fatalf("pending 历史窗 prompt 不对：%#v", ag.prompts)
	}
}

func TestReflectionRetryReceiptMatchesReplayBehavior(t *testing.T) {
	if got := reflectionRetryReceipt(0); got != "没有失败中的复盘任务。" {
		t.Fatalf("0 条回执 = %q，不能让用户以为会自动重试", got)
	}
	want := "已重置 2 条失败任务，下一轮复盘会自动重跑（含历史日窗）。"
	if got := reflectionRetryReceipt(2); got != want {
		t.Fatalf("回执 = %q，want %q", got, want)
	}
}
