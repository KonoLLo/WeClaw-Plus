package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func readPromptDumpRecords(t *testing.T, dir string) []promptDumpRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "prompt-dump.jsonl"))
	if err != nil {
		t.Fatalf("读 dump 失败: %v", err)
	}
	var records []promptDumpRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record promptDumpRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("解析 dump 行失败: %v", err)
		}
		records = append(records, record)
	}
	return records
}

// 针 (A)：dump 必须拿到"实际发出去的那串字符"，且估算串与发送串字节相等。
// B6 起 dump 点在 doComplete（真正发出那一刻），本测试直接调同一生产者。
func TestPromptDumpRecordsActualOutboundString(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()
	resetDumpCountersForTest()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她", MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	ag.history["u"] = []ChatMessage{{Role: "user", Content: "昨天"}, {Role: "assistant", Content: "嗯"}}

	assembly := assembleChatForTest(t, ag, "u", "今天")
	messages := assembly.Messages
	estimate := assembly.SystemText
	body := []byte(`{"model":"test","messages":[]}`)
	ag.dumpSentRequest(dumpSentMeta{ConversationID: "u", Exit: "tool_loop", Round: 2, Messages: messages, EstimateSystem: estimate}, body)
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump 记录数 = %d, want 1", len(records))
	}
	record := records[0]

	if record.Exit != "tool_loop" || record.Round != 2 {
		t.Fatalf("出口/轮次不符: exit=%q round=%d", record.Exit, record.Round)
	}
	if record.BodySHA256 != dumpSHA256(string(body)) || record.BodyBytes != len(body) {
		t.Fatalf("实发 bytes 指纹不符: sha=%s bytes=%d", record.BodySHA256, record.BodyBytes)
	}

	// 段结构：角色顺序 + 字节数 + 估算 token + 原文，逐段与实际 messages 一致。
	if record.SegmentCount != len(messages) || len(record.Segments) != len(messages) {
		t.Fatalf("段数不一致: dump=%d messages=%d", record.SegmentCount, len(messages))
	}
	for i, message := range messages {
		segment := record.Segments[i]
		text := dumpContentString(message.Content)
		if segment.Index != i || segment.Role != message.Role {
			t.Fatalf("段 %d 角色/序号不符: %+v", i, segment)
		}
		if segment.Bytes != len(text) || segment.Text != text {
			t.Fatalf("段 %d 字节/原文不符", i)
		}
		if segment.EstTokens != estimateContentTokens(message.Content) {
			t.Fatalf("段 %d 估算 token 不符: %d", i, segment.EstTokens)
		}
		if segment.SHA256 != dumpSHA256(text) {
			t.Fatalf("段 %d sha 不符", i)
		}
	}

	// 整串 sha 必须等于按同一规范函数重算的值。
	if record.WholeSHA256 != dumpSHA256(outboundCanonical(messages)) {
		t.Fatalf("整串 sha 不符: %s", record.WholeSHA256)
	}
	if record.WholeBytes != len(outboundCanonical(messages)) {
		t.Fatalf("整串字节数不符: %d", record.WholeBytes)
	}

	// 核心断言：估算用的 system 串与实际发送的 system 串必须字节相等。
	// 若把估算改成另一条 system 串（例如历史 legacy 形状），这里立刻红 —— 批5b §1.3 的 682 token 白扣根因。
	if !record.EstimateEqualsSent || record.EstimateSystemSHA != record.SentSystemSHA {
		t.Fatalf("估算串与发送串分叉: estimate=%s sent=%s equal=%v",
			record.EstimateSystemSHA, record.SentSystemSHA, record.EstimateEqualsSent)
	}

	// 不落用户标识：只写会话 sha。
	if record.ConversationSHA256 != dumpSHA256("u") || strings.Contains(record.ConversationSHA256, "u") {
		t.Fatalf("会话标识未做 sha: %q", record.ConversationSHA256)
	}
}

// EstimateEqualsSent 必须是双向针：相同为 true，不同为 false。
// 只测相同会漏掉“永远写 true”的实现；这里用不同串把 false 分支钉住。
func TestPromptDumpMarksEstimateMismatch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她", MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	messages := []ChatMessage{{Role: "system", Content: "实际发送串"}, {Role: "user", Content: "问题"}}
	ag.dumpSentRequest(dumpSentMeta{ConversationID: "u", Exit: "mismatch", Messages: messages, EstimateSystem: "估算串不同"}, []byte(`{}`))
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump 记录数 = %d, want 1", len(records))
	}
	record := records[0]
	if record.EstimateEqualsSent {
		t.Fatal("估算串与发送串不同，EstimateEqualsSent 却为 true")
	}
	if record.EstimateSystemSHA == record.SentSystemSHA {
		t.Fatalf("估算/发送 sha 不得相同: %s", record.EstimateSystemSHA)
	}
}

// 没有 EstimateSystem 的出口（persona/recall/ChatClean）必须如实留缺口，
// 不得把空估算伪装成“相等”。
func TestPromptDumpEstimateMissingIsGap(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她", MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	messages := []ChatMessage{{Role: "system", Content: "只身份"}, {Role: "user", Content: "问题"}}
	ag.dumpSentRequest(dumpSentMeta{ConversationID: "u", Exit: "persona", Messages: messages}, []byte(`{}`))
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump 记录数 = %d, want 1", len(records))
	}
	record := records[0]
	if record.EstimateSystemSHA != "" || record.EstimateEqualsSent {
		t.Fatalf("无 EstimateSystem 时必须留缺口: sha=%q equal=%v", record.EstimateSystemSHA, record.EstimateEqualsSent)
	}
}

// B6 硬约束：dump **默认关**，只认显式 WECLAW_PROMPT_DUMP=1。
func TestPromptDumpSwitchDefaultsOff(t *testing.T) {
	t.Setenv("WECLAW_PROMPT_DUMP", "")
	if promptDumpEnabled() {
		t.Fatal("未设置必须默认关")
	}
	for _, off := range []string{"false", "FALSE", " off ", "0", "no", "true", "yes", "whatever"} {
		t.Setenv("WECLAW_PROMPT_DUMP", off)
		if promptDumpEnabled() {
			t.Fatalf("%q 必须关闭（只认 =1）", off)
		}
	}
	for _, on := range []string{"1", " 1 "} {
		t.Setenv("WECLAW_PROMPT_DUMP", on)
		if !promptDumpEnabled() {
			t.Fatalf("%q 必须开启", on)
		}
	}
}

func TestPromptDumpDisabledWritesNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()
	resetDumpCountersForTest()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她"})
	ag.dumpSentRequest(dumpSentMeta{ConversationID: "u", Exit: "complete", Messages: []ChatMessage{{Role: "user", Content: "今天"}}}, []byte(`{}`))
	if _, err := os.Stat(filepath.Join(dir, "prompt-dump.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("默认关（含显式 false）时不得写 dump: err=%v", err)
	}
}

// B6：开 dump 也必须有上限——单会话超限后不再落盘，并打一行 DUMP_TRUNCATED n=。
func TestPromptDumpTruncatesPerConversation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()
	resetDumpCountersForTest()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她"})
	meta := dumpSentMeta{ConversationID: "u-trunc", Exit: "tool_loop", Messages: []ChatMessage{{Role: "user", Content: "x"}}}
	for i := 0; i < dumpMaxRecordsPerConversation+5; i++ {
		ag.dumpSentRequest(meta, []byte(`{}`))
	}
	records := readPromptDumpRecords(t, dir)
	if len(records) != dumpMaxRecordsPerConversation {
		t.Fatalf("单会话记录数 = %d, want %d", len(records), dumpMaxRecordsPerConversation)
	}
	// 其它会话仍有配额。
	meta.ConversationID = "u-other"
	ag.dumpSentRequest(meta, []byte(`{}`))
	records = readPromptDumpRecords(t, dir)
	if len(records) != dumpMaxRecordsPerConversation+1 {
		t.Fatalf("截断误伤其它会话：%d", len(records))
	}
}

func TestSentPersonaSystemSkipsSummarySegment(t *testing.T) {
	messages := []ChatMessage{
		{Role: "system", Content: "人设正文"},
		{Role: "system", Content: summarySystemPrefix + "早期摘要"},
		{Role: "user", Content: "hi"},
	}
	if got := sentPersonaSystem(messages); got != "人设正文" {
		t.Fatalf("sentPersonaSystem = %q, want 人设正文", got)
	}
	onlySummary := []ChatMessage{{Role: "system", Content: summarySystemPrefix + "早期摘要"}}
	if got := sentPersonaSystem(onlySummary); got != "" {
		t.Fatalf("只有摘要段时应返回空, got %q", got)
	}
}

// 批 8：快照标识的两个纯函数（sentUserText / userTextHasSnapshot）。
//
// ⚠ A10 形状防御：夹具必须给**非空且可区分**的快照串与普通串，
// 只断 "!= nil" 或 "== true" 会在摘掉实现后仍绿。
func TestSentUserTextReturnsLastUserSegment(t *testing.T) {
	messages := []ChatMessage{
		{Role: "system", Content: "人设正文"},
		{Role: "user", Content: "历史用户消息"},
		{Role: "assistant", Content: "历史回复"},
		{Role: "user", Content: "【Y:心情0.1/能量60】\n\n今天怎么样"},
	}
	got, ok := sentUserText(messages)
	if !ok || got != "【Y:心情0.1/能量60】\n\n今天怎么样" {
		t.Fatalf("sentUserText = (%q, %v), want (最后一条 user 段, true)", got, ok)
	}
	noUser := []ChatMessage{{Role: "system", Content: "人设正文"}}
	if got, ok := sentUserText(noUser); got != "" || ok {
		t.Fatalf("没有 user 段时应返回 (\"\", false), got (%q, %v)", got, ok)
	}
	// 批 11：空文本的 user 段与「没有 user 段」必须可区分（文本同形、ok 不同）。
	emptyUser := []ChatMessage{{Role: "user", Content: ""}}
	if got, ok := sentUserText(emptyUser); got != "" || !ok {
		t.Fatalf("空文本 user 段应返回 (\"\", true), got (%q, %v)", got, ok)
	}
}

func TestUserTextHasSnapshot(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		// —— 真快照（拼在 user 段最开头）——
		{"含快照", "【Y:心情0.1/能量60；Z:今天整理了清单】\n\n今天怎么样", true},
		{"只有 Y 行", "【Y:心情0.1/能量60】\n\n今天怎么样", true},
		{"只有 O 行", "【O:鲸鱼娘 嘴硬心软】\n\n今天怎么样", true},
		// —— 无快照 ——
		{"无快照的普通消息", "今天怎么样", false},
		{"有【但无 Y/O 行", "【输出格式（本轮唯一格式要求）】\n\n今天怎么样", false},
		{"空串", "", false},
		{"只有左括号无右括号", "【Y:心情0.1", false},
		// —— 假阳边界（批 8 补件四）：正文里出现【…Y:心情…】但不在开头 ——
		// 旧判据（任意位置 Contains）会把这条判成 true；锚定开头后应为 false。
		{"正文中间出现快照形状", "今天怎么样【Y:心情0.1】", false},
		// —— 已知假阳（无法根除，写明边界）：正文自己以【Y:心情…】开头 ——
		// 这条会被判成 true。要根除必须给实发串加标记，那会改实发内容，本批不做。
		{"已知假阳-正文以快照形状开头", "【Y:心情0.1/能量60】我今天不太开心", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := userTextHasSnapshot(c.text); got != c.want {
				t.Fatalf("userTextHasSnapshot(%q) = %v, want %v", c.text, got, c.want)
			}
		})
	}
}

// 批 8：dump 记录必须把快照单独标识出来（user_has_snapshot_segment / sent_user_text_sha256）。
//
// ⚠ 批 8 摘线实测：只测纯函数 userTextHasSnapshot / sentUserText 时，摘掉
// **写入 record 的那两行**测试仍绿（纯函数没被调用到）。本测试读真实 dump 记录，
// 让那两条接线可被覆盖。
func TestPromptDumpRecordsSnapshotFlag(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她", MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	// 夹具：本轮内容里带一段 OXYZ 快照（形状同 messaging assembleSnapshot 的产出）。
	const withSnapshot = "【Y:心情0.1/能量60；Z:今天整理了清单】\n\n今天怎么样"
	assembly := assembleChatForTest(t, ag, "u", withSnapshot)
	messages := assembly.Messages
	estimate := assembly.SystemText
	ag.dumpSentRequest(dumpSentMeta{ConversationID: "u", Exit: "no_tools", Messages: messages, EstimateSystem: estimate}, []byte(`{}`))
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump 记录数 = %d, want 1", len(records))
	}
	record := records[0]

	if !record.UserHasSnapshotSegment {
		t.Fatalf("带快照的 user 段必须被标识：user_has_snapshot_segment=false（record=%+v）", record)
	}
	// 批 11：原断言写的是 `SentUserTextSHA == ""`，而空串的 sha 也不是空串 ⇒ 永远绿。
	// 改成值断言：必须等于本轮 user 段文本的 sha。
	if want := dumpSHA256(withSnapshot); record.SentUserTextSHA != want {
		t.Fatalf("sent_user_text_sha256 = %q, want %q（本轮 user 段文本的 sha）", record.SentUserTextSHA, want)
	}
	if record.SentUserTextSHA == record.SentSystemSHA {
		t.Fatalf("user 段 sha 与 system 段 sha 不得相同：%q", record.SentUserTextSHA)
	}
}

// 批 11：本轮**没有 user 段**时 sent_user_text_sha256 必须是空串，
// 不得写 sha256("")（e3b0c442…）——那会把「没数据」伪装成「有值」。
//
// ⚠ 同时钉住反向边界：**有 user 段但文本为空**时必须是 sha256("")，不是空串。
// 否则「只要文本为空就写空串」这种偷懒实现会通过上面那条，两种状态仍不可区分。
func TestPromptDumpSentUserTextSHAWithoutUserSegment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她"})
	// 直接调生产写入器 dumpSentRequest：这是 dump 记录的唯一生产者。
	ag.dumpSentRequest(dumpSentMeta{ConversationID: "u", Exit: "complete", Messages: []ChatMessage{{Role: "system", Content: "人设正文"}}}, []byte(`{}`))
	ag.dumpSentRequest(dumpSentMeta{ConversationID: "u", Exit: "complete", Messages: []ChatMessage{{Role: "user", Content: ""}}}, []byte(`{}`))

	records := readPromptDumpRecords(t, dir)
	if len(records) != 2 {
		t.Fatalf("dump 记录数 = %d, want 2", len(records))
	}
	if records[0].SentUserTextSHA != "" {
		t.Fatalf("没有 user 段时 sent_user_text_sha256 必须为空串，实际 %q", records[0].SentUserTextSHA)
	}
	if want := dumpSHA256(""); records[1].SentUserTextSHA != want {
		t.Fatalf("空文本 user 段必须写 sha256(\"\")=%q，实际 %q", want, records[1].SentUserTextSHA)
	}
	if records[0].SentUserTextSHA == records[1].SentUserTextSHA {
		t.Fatalf("「没有 user 段」与「空文本 user 段」在 dump 里同形：%q", records[0].SentUserTextSHA)
	}
}

// 批 8 补件三：TestMain 必须把 dump 目录隔离到临时目录。
//
// ⚠ 摘线实测：只跑「自己设了 t.Setenv 的测试」时，摘掉 TestMain 的隔离测试仍绿
// （同形）。本测试直接断言 promptDumpDir() 不指向真实 home。
func TestPromptDumpDirIsIsolatedInTests(t *testing.T) {
	dir := promptDumpDir()
	if dir == "" {
		t.Fatal("测试环境下 promptDumpDir() 不得为空（TestMain 应已设临时目录）")
	}
	home, err := os.UserHomeDir()
	if err == nil {
		real := filepath.Join(home, ".weclaw", "prompt-dump")
		if filepath.Clean(dir) == filepath.Clean(real) {
			t.Fatalf("测试不得写真实 home：promptDumpDir()=%q 等于真实目录 %q", dir, real)
		}
	}
	t.Logf("promptDumpDir()=%q（非真实 home）", dir)
}
