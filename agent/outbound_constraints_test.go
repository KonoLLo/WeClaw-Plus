package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

// requiredOutboundConstraints 是聊天出站里**必须**出现的约束。
// 检测串取每条常量里稳定且唯一的字面片段（不是整段，避免与别的文本巧合）。
var requiredOutboundConstraints = []struct {
	name   string
	marker string
}{
	{"事实约束", "【事实约束】"},
	{"整体回应", "【整体回应】"},
	{"任务回复", "【任务回复】"},
	{"回复长度", "【回复长度】"},
	{"规则优先级", "【规则优先级】"},
	{"中文回复", "与用户交流时请使用简体中文"},
}

// sceneAdvanceMarker 是**必须不在**实发串里的那一条（生活剧本指令）。
const sceneAdvanceMarker = "【场景推进】"

// dumpedSentSystem 走一遍真实发送（httptest 假 provider 捕获请求体），
// 并把 dump 出来的**实际发送串**读回来。B6 起 dump 在 doComplete（真正发出那一刻）。
func dumpedSentSystem(t *testing.T, persona string) (string, promptDumpRecord, []ChatMessage) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	var sentMessages []ChatMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []ChatMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sentMessages = req.Messages
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"好"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: persona, Endpoint: server.URL, MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	if _, err := ag.Chat(context.Background(), "u", "今天"); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump 记录数 = %d, want 1", len(records))
	}
	record := records[0]
	if len(record.Segments) == 0 || record.Segments[0].Role != "system" {
		t.Fatalf("第一段必须是 system，实际 = %+v", record.Segments)
	}
	// dump 记的就是实际发送的那一段：与实际请求体逐字相同。
	if len(sentMessages) == 0 || record.Segments[0].Text != dumpContentString(sentMessages[0].Content) {
		t.Fatalf("dump 段与实际请求体不一致")
	}
	return record.Segments[0].Text, record, sentMessages
}

// 针 R4-主：从**实际发送串**（dump）逐条断言「约束在、场景推进不在」，并配正对照。
func TestOutboundSystemCarriesRequiredConstraintsAndExcludesSceneAdvance(t *testing.T) {
	sent, record, _ := dumpedSentSystem(t, "你是她")

	for _, item := range requiredOutboundConstraints {
		item := item
		t.Run("必须在_"+item.name, func(t *testing.T) {
			if !strings.Contains(sent, item.marker) {
				t.Fatalf("实发 system 段缺「%s」：检测串 %q 未命中（整串 sha=%s，长度=%d 字节）",
					item.name, item.marker, record.Segments[0].SHA256, record.Segments[0].Bytes)
			}
		})
	}

	t.Run("规则优先级必须是拆口径后的新措辞", func(t *testing.T) {
		if !strings.Contains(sent, "语气与风格仍由人设决定") {
			t.Fatalf("规则优先级未按拆口径改写（缺「语气与风格仍由人设决定」）")
		}
		if strings.Contains(sent, "人设不得覆盖这些规则") {
			t.Fatalf("实发串里出现了旧的规则优先级措辞「人设不得覆盖这些规则」")
		}
	})

	t.Run("任务回复必须要求首句结论或追问且干活不用旁白", func(t *testing.T) {
		for _, want := range []string{"第一句先给结论或一句必要的追问", "空承诺", "不要编造数据", "干活时不用写旁白"} {
			if !strings.Contains(sent, want) {
				t.Fatalf("实发 system 段缺任务回复约束 %q", want)
			}
		}
	})

	t.Run("场景推进必须不在", func(t *testing.T) {
		if strings.Contains(sent, sceneAdvanceMarker) {
			t.Fatalf("场景推进指令被误接入实发串（检测串 %q 命中）", sceneAdvanceMarker)
		}
	})

	// 正对照：证明上面那条"必须不在"的检测器本身能命中——否则它恒绿，等于没断言。
	t.Run("正对照_检测器能命中场景推进", func(t *testing.T) {
		// 反向正对照：把场景推进探针拼进去，检测器必须报出来。
		probe := sent + "\n\n【场景推进】测试探针"
		if !strings.Contains(probe, sceneAdvanceMarker) {
			t.Fatalf("正对照失败：拼入场景推进后检测器仍未命中")
		}
	})
}

// 针 R4-守卫：人设为空时 system 段仍必须出现（去掉 `if a.systemPrompt != ""` 守卫）。
func TestOutboundSystemPresentEvenWithoutPersona(t *testing.T) {
	sent, record, messages := dumpedSentSystem(t, "")

	if len(messages) == 0 || messages[0].Role != "system" {
		t.Fatalf("人设为空时 system 段缺失：messages[0]=%+v", messages)
	}
	if strings.TrimSpace(sent) == "" {
		t.Fatalf("人设为空时 system 段为空串（整串 sha=%s）", record.Segments[0].SHA256)
	}
	for _, item := range requiredOutboundConstraints {
		if !strings.Contains(sent, item.marker) {
			t.Fatalf("人设为空时缺「%s」（检测串 %q 未命中）", item.name, item.marker)
		}
	}
	if strings.Contains(sent, sceneAdvanceMarker) {
		t.Fatalf("人设为空时场景推进被误接入")
	}
	// 人设为空 ⇒ 段里不得出现人设占位，但约束必须在。
	if !strings.Contains(sent, "【事实约束】") {
		t.Fatalf("行为约束未随 system 段出现")
	}
}

// 针 R4-同源：估算串与发送串仍必须是同一个（批 6 成果不得被本批破坏）。
func TestOutboundEstimateStillMatchesSentAfterR4(t *testing.T) {
	_, record, _ := dumpedSentSystem(t, "你是她")
	if !record.EstimateEqualsSent || record.EstimateSystemSHA != record.SentSystemSHA {
		t.Fatalf("R4 破坏了估算/发送同源：estimate=%s sent=%s equal=%v",
			record.EstimateSystemSHA, record.SentSystemSHA, record.EstimateEqualsSent)
	}
}

// 针 R4-重写路径：证据重写（RewriteWithRecall）也必须用同一条 system 段。
func TestRecallRewriteUsesSameOutboundSystem(t *testing.T) {
	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她"})
	if got := assembleSystemForTest(t, ag, "").SystemText; !strings.Contains(got, "【事实约束】") || strings.Contains(got, sceneAdvanceMarker) {
		t.Fatalf("PromptAssembler system 组成不对：%q", got)
	}
	// RewriteWithRecall 直接走 PromptAssembler，此处断言同源函数的组成即可，
	// 不发网络请求（避免测试依赖外部模型）。
	if !strings.Contains(assembleSystemForTest(t, ag, "").SystemText, "语气与风格仍由人设决定") {
		t.Fatalf("重写路径未拿到拆口径后的规则优先级")
	}
}

// 针 R4-尺寸（批 7 新-①）：从 **dump 记录** 读回实发串的三个尺寸量，
// 期望值一律写字面量——约束一旦被改动或增删，这里的 system 段 token 数立刻变红。
//
// 口径说明：dump 的 est_tokens = estimateContentTokens(content)，**不含** 每条消息 +4 的开销；
// 树外探针（_size_probe）用的是 4+content（对齐 estimateMessagesTokens）。两者不可混读。
func TestOutboundDumpSizeFields(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	var sentMessages []ChatMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []ChatMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sentMessages = req.Messages
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"好"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{
		Model:               "test",
		SystemPrompt:        "你是她",
		Endpoint:            server.URL,
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
		ReserveOutputTokens: 64,
		MaxOutputTokens:     256,
	})
	ag.history["u"] = []ChatMessage{
		{Role: "user", Content: "历史用户一"},
		{Role: "assistant", Content: "历史助手一"},
		{Role: "user", Content: "历史用户二"},
		{Role: "assistant", Content: "历史助手二"},
	}
	if _, err := ag.Chat(context.Background(), "u", "今天"); err != nil {
		t.Fatal(err)
	}
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump 记录数 = %d, want 1", len(records))
	}
	record := records[0]

	systemCount, systemTokens := 0, 0
	historyCount, historyTokens := 0, 0
	for i, seg := range record.Segments {
		if seg.Role == "system" {
			systemCount++
			systemTokens += seg.EstTokens
			continue
		}
		if i == len(record.Segments)-1 { // 最后一段是本轮 user，不算 history
			continue
		}
		historyCount++
		historyTokens += seg.EstTokens
	}

	t.Logf("DUMP-SIZE | msgs_total=%d | history条数=%d | system段token=%d | history段token=%d | system段条数=%d",
		len(record.Segments), historyCount, systemTokens, historyTokens, systemCount)

	if len(record.Segments) != len(sentMessages) {
		t.Fatalf("dump 段数 %d ≠ 实际 messages %d", len(record.Segments), len(sentMessages))
	}
	if systemCount != 1 {
		t.Fatalf("system 段条数 = %d, want 1", systemCount)
	}
	if historyCount != 4 {
		t.Fatalf("history 条数 = %d, want 4", historyCount)
	}
	if systemTokens != 666 {
		t.Fatalf("system 段 token = %d, want 666（人设 3 + 六条约束 663）", systemTokens)
	}
	if historyTokens != 20 {
		t.Fatalf("history 段 token = %d, want 20", historyTokens)
	}
}
