package agent

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// R-1：load→mutate→写内存→落盘必须在同一把 a.mu 内。
// mutate 探针抓“load 后提前解锁再 mutate”；写盘探针抓“落盘被挪出锁”。
func TestP128SummaryUpdateHoldsMuAcrossMutateAndWrite(t *testing.T) {
	ag, _ := newP127BSummaryAgent(t, 15, summaryOKHandler(nil, "不该调用"))
	oldWrite := writeSummaryFile
	oldMemory := writeSummaryMemory
	var mutateLocked, memoryLocked, memoryCalled, writeLocked, writeCalled bool
	writeSummaryMemory = func(ag *HTTPAgent, conversationID string, state summaryState) {
		memoryCalled = true
		if ag.mu.TryLock() {
			ag.mu.Unlock()
		} else {
			memoryLocked = true
		}
		oldMemory(ag, conversationID, state)
	}
	writeSummaryFile = func(path string, data []byte, mode os.FileMode) error {
		writeCalled = true
		if ag.mu.TryLock() {
			ag.mu.Unlock()
		} else {
			writeLocked = true
		}
		return oldWrite(path, data, mode)
	}
	t.Cleanup(func() {
		writeSummaryFile = oldWrite
		writeSummaryMemory = oldMemory
	})

	ag.updateSummaryState("lock-boundary", func(state *summaryState) {
		if ag.mu.TryLock() {
			ag.mu.Unlock()
		} else {
			mutateLocked = true
		}
		state.Text = "锁内写"
	})
	if !mutateLocked {
		t.Fatal("mutate 未在 a.mu 临界区内执行")
	}
	if !memoryCalled {
		t.Fatal("map 写入钩子未被调用")
	}
	if !memoryLocked {
		t.Fatal("map 写入未在 a.mu 临界区内执行")
	}
	if !writeCalled {
		t.Fatal("落盘钩子未被调用")
	}
	if !writeLocked {
		t.Fatal("落盘未在 a.mu 临界区内执行")
	}
	if got := ag.loadSummary("lock-boundary"); got != "锁内写" {
		t.Fatalf("落盘后摘要 = %q, want 锁内写", got)
	}
}

// R-2：外部已更新状态时，compact 喂给模型的必须是当前最新 Text，
// 不是调用方传进来的旧 existing。
func TestP128CompactFeedsLatestSummaryToModel(t *testing.T) {
	bodies := make(chan string, 1)
	ag, _ := newP127BSummaryAgent(t, 15, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- string(body)
		writeP128Summary(w, "新摘要")
	})
	const conversationID = "account:1/user:p128-model-input"
	seedP127BSummaryState(t, ag, conversationID, summaryState{Text: "最新状态"})

	if _, err := ag.compactHistory(context.Background(), conversationID,
		[]ChatMessage{{Role: "user", Content: "新对话"}}, "调用方旧值"); err != nil {
		t.Fatal(err)
	}
	var body string
	select {
	case body = <-bodies:
	default:
		t.Fatal("模型没有被调用")
	}
	if !strings.Contains(body, "最新状态") {
		t.Fatalf("模型输入没有最新摘要: %s", body)
	}
	if strings.Contains(body, "调用方旧值") {
		t.Fatalf("模型输入用了调用方旧 existing: %s", body)
	}
}
