package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func withP127BBackfillVars(t *testing.T) {
	t.Helper()
	oldCooldown := summaryBackfillCooldown
	oldMaxBatches := summaryBackfillMaxBatches
	oldBatchTokens := summaryBackfillBatchTokens
	oldStartDelay := summaryBackfillStartDelay
	oldIdleWait := summaryBackfillIdleWait
	oldTimeout := summaryBackfillTimeout
	summaryBackfillCooldown = 10 * time.Minute
	summaryBackfillMaxBatches = 3
	summaryBackfillBatchTokens = 6000
	summaryBackfillStartDelay = 0
	summaryBackfillIdleWait = 2 * time.Second
	summaryBackfillTimeout = 5 * time.Second
	t.Cleanup(func() {
		summaryBackfillCooldown = oldCooldown
		summaryBackfillMaxBatches = oldMaxBatches
		summaryBackfillBatchTokens = oldBatchTokens
		summaryBackfillStartDelay = oldStartDelay
		summaryBackfillIdleWait = oldIdleWait
		summaryBackfillTimeout = oldTimeout
	})
}

func newP127BSummaryAgent(t *testing.T, maxHistory int, handler http.HandlerFunc) (*HTTPAgent, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:            server.URL,
		Model:               "test",
		Name:                "p127b",
		MaxHistory:          maxHistory,
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
		ReserveOutputTokens: 100,
	})
	return ag, home
}

func seedP127BSummaryState(t *testing.T, ag *HTTPAgent, conversationID string, state summaryState) {
	t.Helper()
	ag.updateSummaryState(conversationID, func(latest *summaryState) {
		*latest = state
	})
}

func summaryOKHandler(calls *atomic.Int32, text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, text)
	}
}

func p127BMessages(n int, firstID int64) ([]ChatMessage, []HistoryMessageMeta) {
	history := make([]ChatMessage, 0, n)
	meta := make([]HistoryMessageMeta, 0, n)
	for i := 0; i < n; i++ {
		id := firstID + int64(i)
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		history = append(history, ChatMessage{Role: role, Content: fmt.Sprintf("历史消息-%d", id)})
		meta = append(meta, HistoryMessageMeta{ID: id, CreatedAt: 1000 + id})
	}
	return history, meta
}

func waitP127BLog(t *testing.T, buf *syncLog13H, needle string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), needle) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等不到日志 %q：\n%s", needle, buf.String())
}

func TestP127BRestoreKeepsSameSessionSummaryAndDropsOnSwitch(t *testing.T) {
	withP127BBackfillVars(t)
	ag, _ := newP127BSummaryAgent(t, 15, summaryOKHandler(nil, "不该调用"))
	conversationID := "account:1/user:u"
	history, meta := p127BMessages(4, 11)
	seedP127BSummaryState(t, ag, conversationID, summaryState{
		Text:                 "旧摘要",
		SessionID:            "sess-1",
		CoveredToMessageID:   10,
		CoveredFromMessageID: 1,
		CoveredMessages:      10,
	})

	// Restart: a new agent instance reads the same file, same session ⇒ keep.
	ag.RestoreHistoryWithMeta(conversationID, "sess-1", history, meta)
	if got := ag.loadSummary(conversationID); got != "旧摘要" {
		t.Fatalf("同会话恢复后摘要 = %q, want 旧摘要", got)
	}
	restarted := NewHTTPAgent(HTTPAgentConfig{
		Endpoint: "http://127.0.0.1:1", Model: "test", Name: "p127b", MaxHistory: 15,
	})
	restarted.RestoreHistoryWithMeta(conversationID, "sess-1", history, meta)
	if got := restarted.loadSummary(conversationID); got != "旧摘要" {
		t.Fatalf("重启后摘要 = %q, want 旧摘要", got)
	}

	// /resume to another session ⇒ clear, never carry the old session summary.
	restarted.RestoreHistoryWithMeta(conversationID, "sess-2", history, meta)
	if got := restarted.loadSummary(conversationID); got != "" {
		t.Fatalf("换会话后摘要 = %q, want empty", got)
	}
	if _, err := os.Stat(restarted.summaryPath(conversationID)); !os.IsNotExist(err) {
		t.Fatalf("换会话后摘要文件仍存在: %v", err)
	}
}

func TestP127BBackfillsOlderMessagesWithTraceableRange(t *testing.T) {
	withP127BBackfillVars(t)
	var calls atomic.Int32
	bodyCh := make(chan string, 1)
	ag, _ := newP127BSummaryAgent(t, 2, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		bodyCh <- string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"摘要-新"}}]}`))
	})
	logs := captureAgentLog13H(t)
	conversationID := "account:1/user:u"
	history, meta := p127BMessages(10, 100)
	seedP127BSummaryState(t, ag, conversationID, summaryState{
		Text:                 "旧摘要",
		SessionID:            "sess-1",
		CoveredFromMessageID: 1,
		CoveredFromUnix:      900,
		CoveredToMessageID:   10,
		CoveredToUnix:        1000,
		CoveredMessages:      10,
	})

	ag.RestoreHistoryWithMeta(conversationID, "sess-1", history, meta)
	waitP127BLog(t, logs, "reason=ok")
	want := "[context] summary_backfill kept=4 compacted=6 skipped=0 reason=ok attempts=1 errors=0 session=sess-1 from=100 to=105"
	if !strings.Contains(logs.String(), want) {
		t.Fatalf("缺回灌读数行 %q：\n%s", want, logs.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("摘要调用次数 = %d, want 1", got)
	}
	select {
	case body := <-bodyCh:
		if !strings.Contains(body, "旧摘要") || !strings.Contains(body, "历史消息-100") {
			t.Fatalf("摘要请求没有带上被保留的旧摘要或窗口外原文: %s", body)
		}
	default:
		t.Fatal("摘要请求体没有抓到")
	}
	state := ag.loadSummaryState(conversationID)
	if state.Text != "摘要-新" || state.SessionID != "sess-1" {
		t.Fatalf("摘要状态 = %+v", state)
	}
	if state.CoveredFromMessageID != 1 || state.CoveredToMessageID != 105 || state.CoveredMessages != 16 {
		t.Fatalf("覆盖范围 = from %d to %d count %d, want 1/105/16",
			state.CoveredFromMessageID, state.CoveredToMessageID, state.CoveredMessages)
	}
	if state.CoveredFromUnix != 900 || state.CoveredToUnix != 1105 {
		t.Fatalf("覆盖时间 = %d..%d, want 900..1105", state.CoveredFromUnix, state.CoveredToUnix)
	}
	if state.Attempts != 1 || state.ErrorCount != 0 {
		t.Fatalf("attempts/errors = %d/%d, want 1/0", state.Attempts, state.ErrorCount)
	}
}

func TestP127BBackfillFailureRecordsAttemptsAndCooldown(t *testing.T) {
	withP127BBackfillVars(t)
	var calls atomic.Int32
	ag, _ := newP127BSummaryAgent(t, 2, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "upstream down", http.StatusInternalServerError)
	})
	logs := captureAgentLog13H(t)
	conversationID := "account:1/user:u"
	history, meta := p127BMessages(10, 100)

	ag.RestoreHistoryWithMeta(conversationID, "sess-1", history, meta)
	waitP127BLog(t, logs, "reason=error")
	if !strings.Contains(logs.String(), "reason=error") ||
		!strings.Contains(logs.String(), "attempts=1 errors=1") ||
		!strings.Contains(logs.String(), "skipped=6") {
		t.Fatalf("失败读数不完整：\n%s", logs.String())
	}
	state := ag.loadSummaryState(conversationID)
	if state.Attempts != 1 || state.ErrorCount != 1 || state.LastError == "" {
		t.Fatalf("失败状态 = %+v", state)
	}
	firstCalls := calls.Load()

	ag.RestoreHistoryWithMeta(conversationID, "sess-1", history, meta)
	waitP127BLog(t, logs, "reason=cooldown")
	if got := calls.Load(); got != firstCalls {
		t.Fatalf("冷却期内又调了摘要：calls %d -> %d", firstCalls, got)
	}
	if state := ag.loadSummaryState(conversationID); state.Attempts != 1 || state.ErrorCount != 1 {
		t.Fatalf("冷却期改写了 attempts/errors: %+v", state)
	}
}

func TestP127BNoBacklogLogsMeasuredZero(t *testing.T) {
	withP127BBackfillVars(t)
	ag, _ := newP127BSummaryAgent(t, 15, summaryOKHandler(nil, "不该调用"))
	logs := captureAgentLog13H(t)
	history, meta := p127BMessages(4, 20)
	ag.RestoreHistoryWithMeta("account:1/user:u", "sess-0", history, meta)

	want := "[context] summary_backfill kept=4 compacted=0 skipped=0 reason=no_backlog attempts=0 errors=0 session=sess-0 from=0 to=0"
	if !strings.Contains(logs.String(), want) {
		t.Fatalf("缺 0 backlog 读数行 %q：\n%s", want, logs.String())
	}
}

func TestP127BBackfillDoesNotBlockRestore(t *testing.T) {
	withP127BBackfillVars(t)
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"慢摘要"}}]}`))
	})
	ag, _ := newP127BSummaryAgent(t, 2, slow)
	logs := captureAgentLog13H(t)
	history, meta := p127BMessages(10, 100)

	start := time.Now()
	ag.RestoreHistoryWithMeta("account:1/user:u", "sess-1", history, meta)
	elapsed := time.Since(start)
	t.Logf("P127B restore elapsed with 300ms summary handler = %d us", elapsed.Microseconds())
	if elapsed > 150*time.Millisecond {
		t.Fatalf("RestoreHistoryWithMeta 被摘要调用阻塞：%s", elapsed)
	}
	waitP127BLog(t, logs, "reason=ok")
}

func TestP127BLoadsLegacyStringSummary(t *testing.T) {
	withP127BBackfillVars(t)
	ag, _ := newP127BSummaryAgent(t, 15, summaryOKHandler(nil, "不该调用"))
	path := ag.summaryPath("legacy")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`"旧格式摘要"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ag.loadSummary("legacy"); got != "旧格式摘要" {
		t.Fatalf("旧格式摘要 = %q", got)
	}
}

func TestP127BBackfillBatchesOlderMessages(t *testing.T) {
	withP127BBackfillVars(t)
	summaryBackfillBatchTokens = 10 // one message per batch
	summaryBackfillMaxBatches = 6
	var calls atomic.Int32
	ag, _ := newP127BSummaryAgent(t, 2, summaryOKHandler(&calls, "分段摘要"))
	logs := captureAgentLog13H(t)
	history, meta := p127BMessages(10, 100)

	ag.RestoreHistoryWithMeta("account:1/user:u", "sess-1", history, meta)
	waitP127BLog(t, logs, "reason=ok")
	if got := calls.Load(); got != 6 {
		t.Fatalf("分段摘要调用次数 = %d, want 6", got)
	}
	state := ag.loadSummaryState("account:1/user:u")
	if state.CoveredFromMessageID != 100 || state.CoveredToMessageID != 105 || state.CoveredMessages != 6 {
		t.Fatalf("分段覆盖 = %+v", state)
	}
	if !strings.Contains(logs.String(), "compacted=6 skipped=0 reason=ok attempts=6 errors=0") {
		t.Fatalf("分段摘要读数不完整：\n%s", logs.String())
	}
}

func TestP127BOldSessionBackfillDoesNotOverwriteNewSession(t *testing.T) {
	withP127BBackfillVars(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	ag, _ := newP127BSummaryAgent(t, 2, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"旧会话摘要"}}]}`))
	})
	logs := captureAgentLog13H(t)
	conversationID := "account:1/user:u"
	history, meta := p127BMessages(10, 100)
	ag.RestoreHistoryWithMeta(conversationID, "sess-1", history, meta)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("旧会话摘要调用没有开始")
	}

	// /resume to another session while the old backfill is in flight.
	newHistory, newMeta := p127BMessages(4, 200)
	ag.RestoreHistoryWithMeta(conversationID, "sess-2", newHistory, newMeta)
	close(release)
	waitP127BLog(t, logs, "reason=scope_changed")
	if got := ag.loadSummary(conversationID); got != "" {
		t.Fatalf("旧会话回灌覆盖了新会话摘要: %q", got)
	}
	if _, err := os.Stat(ag.summaryPath(conversationID)); !os.IsNotExist(err) {
		t.Fatalf("旧会话回灌写回了摘要文件: %v", err)
	}
}

func TestP127BLiveCompactionPreservesSummaryAuditState(t *testing.T) {
	withP127BBackfillVars(t)
	ag, _ := newP127BSummaryAgent(t, 15, summaryOKHandler(nil, "live summary"))
	conversationID := "live"
	ag.history[conversationID] = []ChatMessage{
		{Role: "user", Content: strings.Repeat("旧", 300)},
		{Role: "assistant", Content: strings.Repeat("答", 300)},
		{Role: "user", Content: strings.Repeat("旧", 300)},
		{Role: "assistant", Content: strings.Repeat("答", 300)},
		{Role: "user", Content: strings.Repeat("旧", 300)},
		{Role: "assistant", Content: strings.Repeat("答", 300)},
		{Role: "user", Content: strings.Repeat("旧", 300)},
		{Role: "assistant", Content: strings.Repeat("答", 300)},
	}
	seedP127BSummaryState(t, ag, conversationID, summaryState{
		Text:                 "旧摘要",
		SessionID:            "sess-live",
		CoveredFromMessageID: 101,
		CoveredFromUnix:      1001,
		CoveredToMessageID:   110,
		CoveredToUnix:        1010,
		CoveredMessages:      10,
		Attempts:             2,
		ErrorCount:           1,
		LastError:            "old failure",
	})
	_ = assembleChatForTest(t, ag, conversationID, "当前").Messages
	state := ag.loadSummaryState(conversationID)
	if state.SessionID != "sess-live" ||
		state.CoveredFromMessageID != 101 || state.CoveredToMessageID != 110 ||
		state.CoveredFromUnix != 1001 || state.CoveredToUnix != 1010 ||
		state.CoveredMessages != 10 {
		t.Fatalf("live 压缩擦掉了审计/覆盖字段：%+v", state)
	}
	if state.Attempts != 3 || state.ErrorCount != 1 {
		t.Fatalf("live 压缩 attempts/errors = %d/%d, want 3/1（旧账不得归零）", state.Attempts, state.ErrorCount)
	}
}

func TestP127BLiveCompactionFailureRecordsAttempts(t *testing.T) {
	withP127BBackfillVars(t)
	ag, _ := newP127BSummaryAgent(t, 15, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	})
	logs := captureAgentLog13H(t)
	history, _ := p127BMessages(4, 1)
	if _, err := ag.compactHistory(context.Background(), "live", history[:2], ""); err == nil {
		t.Fatal("want compaction error")
	}
	state := ag.loadSummaryState("live")
	if state.Attempts != 1 || state.ErrorCount != 1 || state.LastError == "" {
		t.Fatalf("同步摘要失败未记 attempts/errors：%+v", state)
	}
	if !strings.Contains(logs.String(), "[context] summary_failed") ||
		!strings.Contains(logs.String(), "attempts=1 errors=1") {
		t.Fatalf("缺 summary_failed 读数：\n%s", logs.String())
	}
}
