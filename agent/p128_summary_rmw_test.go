package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func newP128ConcurrentAgent(t *testing.T, maxHistory, maxConcurrency int, handler http.HandlerFunc) (*HTTPAgent, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:            server.URL,
		Model:               fmt.Sprintf("p128-%s-%d", t.Name(), maxConcurrency),
		Name:                "p128-" + t.Name(),
		MaxHistory:          maxHistory,
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
		ReserveOutputTokens: 100,
		MaxConcurrency:      maxConcurrency,
	})
	return ag, home
}

func waitP128Signal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("等不到 %s", what)
	}
}

func waitP128Done(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s 没有结束", what)
	}
}

func writeP128Summary(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, text)
}

// P1-27 回灌/同步双写：回灌第二批模型调用期间插入一次 compact 写入，
// 回灌不得用调用前读到的旧快照把 compact 的新摘要覆盖回去。
func TestP128BackfillBatchDoesNotRevertCompactText(t *testing.T) {
	withP127BBackfillVars(t)
	summaryBackfillBatchTokens = 10
	summaryBackfillMaxBatches = 2
	conversationID := "account:1/user:p128-backfill"
	secondStarted := make(chan struct{})
	compactStarted := make(chan struct{})
	releaseSecond := make(chan struct{})
	releaseCompact := make(chan struct{})
	var calls atomic.Int32
	ag, _ := newP128ConcurrentAgent(t, 15, 2, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			writeP128Summary(w, "回灌一")
		case 2:
			close(secondStarted)
			<-releaseSecond
			writeP128Summary(w, "陈旧回灌二")
		case 3:
			close(compactStarted)
			<-releaseCompact
			writeP128Summary(w, "新鲜摘要")
		default:
			writeP128Summary(w, "多余调用")
		}
	})
	ag.setSummaryScope(conversationID, "sess-1")
	seedP127BSummaryState(t, ag, conversationID, summaryState{Text: "旧摘要"})
	older, meta := p127BMessages(2, 100)

	done := make(chan struct{})
	go func() {
		defer close(done)
		ag.runSummaryBackfill(context.Background(), conversationID, "sess-1", 0, older, meta)
	}()
	waitP128Signal(t, secondStarted, "回灌第二批开始")

	compactDone := make(chan struct{})
	go func() {
		defer close(compactDone)
		if _, err := ag.compactHistory(context.Background(), conversationID,
			[]ChatMessage{{Role: "user", Content: "新对话"}}, ""); err != nil {
			t.Errorf("compact: %v", err)
		}
	}()
	waitP128Signal(t, compactStarted, "compact 模型调用开始")

	close(releaseCompact)
	waitP128Done(t, compactDone, "compact")
	if got := ag.loadSummary(conversationID); got != "新鲜摘要" {
		t.Fatalf("compact 后摘要 = %q, want 新鲜摘要", got)
	}

	close(releaseSecond)
	waitP128Done(t, done, "回灌")

	state := ag.loadSummaryState(conversationID)
	if state.Text != "新鲜摘要" {
		t.Fatalf("回灌旧快照覆盖了新摘要: %q", state.Text)
	}
	if state.Attempts != 3 || state.ErrorCount != 0 {
		t.Fatalf("attempts/errors = %d/%d, want 3/0", state.Attempts, state.ErrorCount)
	}
	if state.CoveredFromMessageID != 100 || state.CoveredToMessageID != 101 || state.CoveredMessages != 2 {
		t.Fatalf("覆盖窗口 = %d..%d/%d, want 100..101/2",
			state.CoveredFromMessageID, state.CoveredToMessageID, state.CoveredMessages)
	}
}

// P1-27 compact 侧：compact 模型调用期间外部写入新摘要，
// compact 回来时不得用调用前快照整体覆盖。
func TestP128CompactDoesNotOverwriteNewerState(t *testing.T) {
	withP127BBackfillVars(t)
	conversationID := "account:1/user:p128-compact"
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	ag, _ := newP127BSummaryAgent(t, 15, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		writeP128Summary(w, "compact 摘要")
	})
	seedP127BSummaryState(t, ag, conversationID, summaryState{Text: "旧摘要"})

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ag.compactHistory(context.Background(), conversationID,
			[]ChatMessage{{Role: "user", Content: "新对话"}}, "")
	}()
	waitP128Signal(t, started, "compact 模型调用开始")

	ag.updateSummaryState(conversationID, func(latest *summaryState) {
		latest.Text = "外部更新"
		latest.CoveredFromMessageID = 40
		latest.CoveredFromUnix = 400
		latest.CoveredToMessageID = 50
		latest.CoveredToUnix = 500
		latest.CoveredMessages = 7
		latest.Attempts++
	})
	close(release)
	waitP128Done(t, done, "compact")

	state := ag.loadSummaryState(conversationID)
	if state.Text != "外部更新" {
		t.Fatalf("compact 覆盖了外部新摘要: %q", state.Text)
	}
	if state.Attempts != 2 || state.ErrorCount != 0 {
		t.Fatalf("attempts/errors = %d/%d, want 2/0", state.Attempts, state.ErrorCount)
	}
	if state.CoveredFromMessageID != 40 || state.CoveredToMessageID != 50 || state.CoveredMessages != 7 {
		t.Fatalf("覆盖窗口 = %d..%d/%d, want 40..50/7",
			state.CoveredFromMessageID, state.CoveredToMessageID, state.CoveredMessages)
	}
}

// P1-27 计数：失败路径也必须在本批增量上累加，不得用调用前旧值覆盖。
func TestP128SummaryErrorCountAccumulatesAcrossWriters(t *testing.T) {
	withP127BBackfillVars(t)
	conversationID := "account:1/user:p128-counter"
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	ag, _ := newP127BSummaryAgent(t, 15, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		http.Error(w, "upstream down", http.StatusInternalServerError)
	})
	seedP127BSummaryState(t, ag, conversationID, summaryState{
		Text:       "旧摘要",
		Attempts:   1,
		ErrorCount: 0,
	})

	errCh := make(chan error, 1)
	go func() {
		_, err := ag.compactHistory(context.Background(), conversationID,
			[]ChatMessage{{Role: "user", Content: "新对话"}}, "")
		errCh <- err
	}()
	waitP128Signal(t, started, "失败模型调用开始")

	ag.updateSummaryState(conversationID, func(latest *summaryState) {
		latest.Attempts++
		latest.ErrorCount++
		latest.LastError = "外部失败"
	})
	close(release)
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("want compact error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("compact 没有结束")
	}

	state := ag.loadSummaryState(conversationID)
	if state.Attempts != 3 || state.ErrorCount != 2 {
		t.Fatalf("attempts/errors = %d/%d, want 3/2", state.Attempts, state.ErrorCount)
	}
	if state.LastError == "" {
		t.Fatal("LastError 被清空")
	}
}

// P1-27 覆盖率：回灌批间若外部把游标推得更远，
// 本批只能补 0 值/取 max/累加条数，不能把游标写回去。
func TestP128BackfillCoverageNeverRegresses(t *testing.T) {
	withP127BBackfillVars(t)
	summaryBackfillBatchTokens = 10
	summaryBackfillMaxBatches = 1
	conversationID := "account:1/user:p128-coverage"
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	ag, _ := newP127BSummaryAgent(t, 15, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		writeP128Summary(w, "回灌摘要")
	})
	ag.setSummaryScope(conversationID, "sess-1")
	seedP127BSummaryState(t, ag, conversationID, summaryState{Text: "旧摘要"})
	older, meta := p127BMessages(1, 100)

	done := make(chan struct{})
	go func() {
		defer close(done)
		ag.runSummaryBackfill(context.Background(), conversationID, "sess-1", 0, older, meta)
	}()
	waitP128Signal(t, started, "回灌模型调用开始")

	ag.updateSummaryState(conversationID, func(latest *summaryState) {
		latest.CoveredFromMessageID = 150
		latest.CoveredFromUnix = 1500
		latest.CoveredToMessageID = 199
		latest.CoveredToUnix = 1990
		latest.CoveredMessages = 9
	})
	close(release)
	waitP128Done(t, done, "回灌")

	state := ag.loadSummaryState(conversationID)
	if state.CoveredFromMessageID != 150 || state.CoveredToMessageID != 199 {
		t.Fatalf("覆盖窗口回退: %d..%d, want 150..199",
			state.CoveredFromMessageID, state.CoveredToMessageID)
	}
	if state.CoveredMessages != 10 {
		t.Fatalf("CoveredMessages = %d, want 10", state.CoveredMessages)
	}
	if state.Attempts != 1 || state.ErrorCount != 0 {
		t.Fatalf("attempts/errors = %d/%d, want 1/0", state.Attempts, state.ErrorCount)
	}
}
