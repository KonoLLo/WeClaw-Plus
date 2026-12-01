package messaging

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func openTestMemoryStore(t *testing.T, path string) *MemoryStore {
	t.Helper()
	s, err := NewMemoryStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestMemoryStoreAddListPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	store := openTestMemoryStore(t, path)
	first, err := store.Add(scopedU1, "喜欢喝美式")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Add(scopedU1, "对花生过敏")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID <= first.ID {
		t.Fatalf("ids should increase: %d then %d", first.ID, second.ID)
	}
	if got := len(store.List(scopedU2)); got != 0 {
		t.Fatalf("unexpected entries for other user: %d", got)
	}

	reopened := openTestMemoryStore(t, path)
	entries := reopened.List(scopedU1)
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(entries))
	}
	if entries[0].Text != "喜欢喝美式" || entries[1].Text != "对花生过敏" {
		t.Fatalf("unexpected entries: %#v", entries)
	}
	third, err := reopened.Add(scopedU1, "周末常去爬山")
	if err != nil {
		t.Fatal(err)
	}
	if third.ID != second.ID+1 {
		t.Fatalf("next id after reload = %d, want %d", third.ID, second.ID+1)
	}
}

func TestMemoryStoreForget(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	entry, err := store.Add(scopedU1, "喜欢喝美式")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Add(scopedU2, "对花生过敏"); err != nil {
		t.Fatal(err)
	}

	removed, ok, err := store.Forget(scopedU1, entry.ID)
	if err != nil || !ok || removed.Text != "喜欢喝美式" {
		t.Fatalf("forget: removed=%#v ok=%v err=%v", removed, ok, err)
	}
	if len(store.List(scopedU1)) != 0 {
		t.Fatal("entry still present after forget")
	}
	if _, ok, _ := store.Forget(scopedU1, entry.ID); ok {
		t.Fatal("forget reported success for a missing id")
	}
	if len(store.List(scopedU2)) != 1 {
		t.Fatal("forget changed another user's entries")
	}
}

func TestMemoryStoreRejectsSecretsAndOversize(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	for _, text := range []string{
		"我的密码是 abc12345",
		"api key: sk-1234567890abcdef",
		"我的身份证号 110101199001011234",
		"token：abcdef123456",
		"帮我保存 ghp_abcdefghijklmnopqrstuvwxyz123456",
	} {
		if _, err := store.Add(scopedU1, text); !errors.Is(err, ErrMemorySecret) {
			t.Fatalf("secret %q: err=%v, want ErrMemorySecret", text, err)
		}
	}
	if _, err := store.Add(scopedU1, strings.Repeat("长", memoryMaxTextRunes+1)); !errors.Is(err, ErrMemoryTooLong) {
		t.Fatalf("oversize err=%v, want ErrMemoryTooLong", err)
	}
	if _, err := store.Add(scopedU1, "   "); !errors.Is(err, ErrMemoryEmpty) {
		t.Fatalf("empty err=%v, want ErrMemoryEmpty", err)
	}
}

func TestMemoryStorePerUserLimit(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	for i := 0; i < memoryMaxPerUser; i++ {
		if _, err := store.Add(scopedU1, "note "+strings.Repeat("x", i%5)); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	if _, err := store.Add(scopedU1, "one too many"); !errors.Is(err, ErrMemoryFull) {
		t.Fatalf("err=%v, want ErrMemoryFull", err)
	}
	if _, err := store.Add(scopedU2, "other user still has room"); err != nil {
		t.Fatalf("other user blocked: %v", err)
	}
}

func TestParseMemoryCommand(t *testing.T) {
	cases := []struct {
		text string
		kind memoryCommandKind
		arg  string
		ok   bool
	}{
		{"/记住 喜欢喝美式", memoryCmdRemember, "喜欢喝美式", true},
		{"/记住：对花生过敏", memoryCmdRemember, "对花生过敏", true},
		{"/记住周末常去爬山", memoryCmdRemember, "周末常去爬山", true},
		{"记住 我的生日是 5 月 1 日", 0, "", false},
		{"请记住，我不吃香菜", 0, "", false},
		{"帮我记住 我住在杭州", 0, "", false},
		{"/记忆", memoryCmdList, "", true},
		{"/记忆 2", memoryCmdList, "2", true},
		{"/memory 3", 0, "", false},
		{"/mem", memoryCmdList, "", true},
		{"/忘记 2", memoryCmdForget, "2", true},
		{"/忘记 咖啡", memoryCmdForget, "咖啡", true},
		{"/记住", memoryCmdRemember, "", true},
		{"记住了吗", 0, "", false},
		{"你记住了吗", 0, "", false},
		{"/记住了吗", 0, "", false},
		{"记住这个", 0, "", false},
	}
	for _, tc := range cases {
		cmd, ok := parseMemoryCommand(tc.text)
		if ok != tc.ok {
			t.Fatalf("%q: ok=%v, want %v", tc.text, ok, tc.ok)
		}
		if !ok {
			continue
		}
		if cmd.kind != tc.kind || cmd.arg != tc.arg {
			t.Fatalf("%q: got kind=%v arg=%q, want kind=%v arg=%q", tc.text, cmd.kind, cmd.arg, tc.kind, tc.arg)
		}
	}
}

func TestFormatMemoryPrompt(t *testing.T) {
	entries := []MemoryEntry{
		{ID: 1, Text: "用户昵称助手为小鱼"},
		{ID: 2, Text: "用户最喜欢的可乐是可口可乐"},
		{ID: 3, Text: "用户周末常去爬山"},
	}
	got, _ := formatMemoryPrompt(entries, "帮我拿一罐可乐")
	if !strings.Contains(got, "相关时使用") {
		t.Fatalf("prompt missing instruction guard: %q", got)
	}
	if !strings.Contains(got, "可乐") {
		t.Fatalf("relevant memory missing: %q", got)
	}
	if strings.Contains(got, "爬山") {
		t.Fatalf("unrelated memory should not be injected: %q", got)
	}
	if out, _ := formatMemoryPrompt(nil, ""); out != "" {
		t.Fatal("empty prompt should be empty")
	}

	// 偏好无条件注入，但无关的普通条目一条都不带。
	pref := []MemoryEntry{
		{ID: 1, Text: "用户喜欢简短直接的回答", Category: memoryCategoryProfile},
		{ID: 2, Text: "用户正在学习做饭"},
	}
	unrelated, _ := formatMemoryPrompt(pref, "写个快速排序")
	if !strings.Contains(unrelated, "简短直接") {
		t.Fatalf("profile must stay injected: %q", unrelated)
	}
	if strings.Contains(unrelated, "做饭") {
		t.Fatalf("unrelated note leaked: %q", unrelated)
	}
}

func TestFormatMemoryPromptBudgetKeepsNewest(t *testing.T) {
	var entries []MemoryEntry
	for i := 0; i < 12; i++ {
		entries = append(entries, MemoryEntry{
			ID: int64(i + 1), Text: "偏好" + strings.Repeat("记", 20),
			Category: memoryCategoryProfile,
		})
	}
	got, _ := formatMemoryPrompt(entries, "")
	if got == "" {
		t.Fatal("prompt is empty")
	}
	if utf8.RuneCountInString(got) > memoryInjectMaxRune {
		t.Fatalf("prompt too long: %d runes", utf8.RuneCountInString(got))
	}
	if strings.Count(got, "- ") > memoryProfileMaxItems {
		t.Fatalf("profile lines exceed cap: %d", strings.Count(got, "- "))
	}
}

func TestMemoryRelevanceGate(t *testing.T) {
	// 长句里只重合一个 bigram：覆盖率低且未达两次命中，应当被挡。
	longQuery := "我今天早上在公司楼下买了一杯美式咖啡然后去开会"
	hits, coverage := memoryRelevanceHits("用户喜欢喝美式", longQuery)
	if hits != 1 || memoryRelevantEnough(hits, coverage) {
		t.Fatalf("single overlap in long query should be gated: hits=%d coverage=%.2f", hits, coverage)
	}
	// 两个有效 bigram 命中时放行长句。
	query := "服务器又连不上了，是不是防火墙把端口封了"
	hits, coverage = memoryRelevanceHits("用户要求在涉及服务器操作时必须真实调用 shell 工具", query)
	if hits < 2 || !memoryRelevantEnough(hits, coverage) {
		t.Fatalf("two hits should pass the gate: hits=%d coverage=%.2f", hits, coverage)
	}
	// 短句一个命中即可（覆盖率天然高）。
	hits, coverage = memoryRelevanceHits("用户最喜欢的可乐是可口可乐", "我想喝可乐")
	if hits < 1 || !memoryRelevantEnough(hits, coverage) {
		t.Fatalf("short query should pass: hits=%d coverage=%.2f", hits, coverage)
	}
	// 停用 bigram 单独命中不算相关。
	if hits, _ := memoryRelevanceHits("用户最近想去杭州", "最近怎么样"); hits != 0 {
		t.Fatalf("stop bigram must not count: hits=%d", hits)
	}
	// 完全无关的普通消息不注入任何非偏好条目。
	entries := []MemoryEntry{{ID: 1, Text: "用户最喜欢的可乐是可口可乐", Category: memoryCategoryWork}}
	if got, _ := formatMemoryPrompt(entries, "今天好累"); got != "" {
		t.Fatalf("unrelated message should not inject memory: %q", got)
	}
}

func TestFormatMemoryListAndMatches(t *testing.T) {
	list := formatMemoryList([]MemoryEntry{{ID: 4, Text: "喜欢喝美式"}}, 1)
	if !strings.Contains(list, "4. [手动] 喜欢喝美式") || !strings.Contains(list, "/忘记") {
		t.Fatalf("unexpected list: %q", list)
	}
	if !strings.Contains(formatMemoryList(nil, 1), "/记住") {
		t.Fatal("empty list should explain how to add")
	}
	if got := formatMemoryList([]MemoryEntry{{ID: 4, Text: "喜欢喝美式"}}, 0); !strings.Contains(got, "页码从 1 开始") {
		t.Fatalf("unexpected zero-page reply: %q", got)
	}
	matches := formatMemoryMatches([]MemoryEntry{{ID: 2, Text: "喜欢喝美式"}, {ID: 5, Text: "咖啡不加糖"}})
	if !strings.Contains(matches, "/忘记 2") {
		t.Fatalf("match hint missing: %q", matches)
	}
}

func TestFormatMemoryListPagination(t *testing.T) {
	var entries []MemoryEntry
	for i := 1; i <= 23; i++ {
		entries = append(entries, MemoryEntry{ID: int64(i), Text: fmt.Sprintf("note %d", i)})
	}

	first := formatMemoryList(entries, 1)
	if !strings.Contains(first, "共 23 条，第 1/3 页") {
		t.Fatalf("unexpected first-page header: %q", first)
	}
	if !strings.Contains(first, "23. [手动] note 23") || !strings.Contains(first, "14. [手动] note 14") || strings.Contains(first, "13. note 13") {
		t.Fatalf("unexpected first-page entries: %q", first)
	}

	last := formatMemoryList(entries, 3)
	if !strings.Contains(last, "第 3/3 页") || !strings.Contains(last, "3. [手动] note 3") || !strings.Contains(last, "1. [手动] note 1") || strings.Contains(last, "4. note 4") {
		t.Fatalf("unexpected last-page entries: %q", last)
	}
	if got := formatMemoryList(entries, 4); !strings.Contains(got, "只有 3 页") {
		t.Fatalf("unexpected out-of-range reply: %q", got)
	}

	many := make([]MemoryEntry, memoryMaxPerUser)
	for i := range many {
		many[i] = MemoryEntry{ID: int64(i + 1), Text: fmt.Sprintf("note %d", i+1)}
	}
	if got := formatMemoryList(many, 1); !strings.Contains(got, fmt.Sprintf("共 %d 条，第 1/%d 页", memoryMaxPerUser, memoryMaxPerUser/memoryListPageSize)) {
		t.Fatalf("unexpected full-memory header: %q", got)
	}
}

func TestExecuteMemoryCommands(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	h := &Handler{memoryStore: store}

	reply := h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdRemember, arg: "喜欢喝美式"})
	if !strings.Contains(reply, "已记住第 1 条") || !strings.Contains(reply, "喜欢喝美式") {
		t.Fatalf("unexpected remember reply: %q", reply)
	}
	reply = h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdRemember, arg: "咖啡不加糖"})
	if !strings.Contains(reply, "第 2 条") {
		t.Fatalf("unexpected second remember reply: %q", reply)
	}

	reply = h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdList})
	if !strings.Contains(reply, "1. [手动] 喜欢喝美式") || !strings.Contains(reply, "2. [手动] 咖啡不加糖") {
		t.Fatalf("unexpected list reply: %q", reply)
	}
	if got := h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdList, arg: "2"}); !strings.Contains(got, "只有 1 页") {
		t.Fatalf("unexpected page-2 reply: %q", got)
	}
	if got := h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdList, arg: "abc"}); !strings.Contains(got, "页码要是数字") {
		t.Fatalf("unexpected invalid-page reply: %q", got)
	}

	reply = h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdForget, arg: "咖啡"})
	if !strings.Contains(reply, "已忘记第 2 条") {
		t.Fatalf("unexpected keyword forget reply: %q", reply)
	}
	reply = h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdForget, arg: "咖啡"})
	if !strings.Contains(reply, "没找到") {
		t.Fatalf("unexpected missing forget reply: %q", reply)
	}

	reply = h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdRemember, arg: "我的密码是 abc12345"})
	if !strings.Contains(reply, "不会保存") {
		t.Fatalf("unexpected secret reply: %q", reply)
	}
	reply = h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdRemember})
	if !strings.Contains(reply, "用法") {
		t.Fatalf("unexpected empty remember reply: %q", reply)
	}
}

func TestExecuteMemoryForgetAmbiguous(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	for _, text := range []string{"喜欢喝美式", "喜欢喝拿铁"} {
		if _, err := store.Add(scopedU1, text); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{memoryStore: store}
	reply := h.executeMemoryCommand(scopedU1, memoryCommand{kind: memoryCmdForget, arg: "喜欢"})
	if !strings.Contains(reply, "匹配到多条") || !strings.Contains(reply, "/忘记 1") {
		t.Fatalf("unexpected ambiguous reply: %q", reply)
	}
	if len(store.List(scopedU1)) != 2 {
		t.Fatal("ambiguous keyword should not delete anything")
	}
}
