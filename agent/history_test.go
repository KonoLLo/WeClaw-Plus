package agent

import (
	"strings"
	"testing"
)

func newHistoryTestAgent() *HTTPAgent {
	return &HTTPAgent{
		history:    make(map[string][]ChatMessage),
		turns:      make(map[string]*conversationTurn),
		maxHistory: 20,
	}
}

func TestHTTPAgentSnapshotAndRestoreHistory(t *testing.T) {
	a := newHistoryTestAgent()
	a.AppendHistory("u1", "你好", "你好呀")
	a.AppendHistory("u1", "今天好累", "辛苦了")
	snapshot := a.SnapshotHistory("u1")
	if len(snapshot) != 4 {
		t.Fatalf("snapshot = %#v", snapshot)
	}

	a.ResetSession(t.Context(), "u1")
	if len(a.SnapshotHistory("u1")) != 0 {
		t.Fatal("reset must clear history")
	}
	a.RestoreHistory("u1", snapshot)
	restored := a.SnapshotHistory("u1")
	if len(restored) != 4 || restored[0].Content != "你好" || restored[3].Content != "辛苦了" {
		t.Fatalf("restored = %#v", restored)
	}

	// Non-text and tool turns are skipped, empty text dropped.
	a.RestoreHistory("u2", []ChatMessage{
		{Role: "system", Content: "skip"},
		{Role: "user", Content: []any{"image"}},
		{Role: "user", Content: "  "},
		{Role: "user", Content: "保留"},
	})
	got := a.SnapshotHistory("u2")
	if len(got) != 1 || got[0].Content != "保留" {
		t.Fatalf("filtered restore = %#v", got)
	}
}

func TestHTTPAgentRestoreHistoryTrims(t *testing.T) {
	a := newHistoryTestAgent()
	a.maxHistory = 15 // P1-27：与现网 config 同值，期望写字面量（cap=30）
	messages := make([]ChatMessage, 0, 100)
	for i := 0; i < 100; i++ {
		messages = append(messages, ChatMessage{Role: "user", Content: "m"})
	}
	a.RestoreHistory("u1", messages)
	if got := len(a.SnapshotHistory("u1")); got != 30 {
		t.Fatalf("kept = %d, want 30（max_history=15 ⇒ cap=30）", got)
	}
	kept, fetched, cap, maxHistory := a.HistoryStats("u1")
	if kept != 30 || fetched != 100 || cap != 30 || maxHistory != 15 {
		t.Fatalf("HistoryStats = (%d,%d,%d,%d), want (30,100,30,15)", kept, fetched, cap, maxHistory)
	}
}

// P1-27：打点必须把“抓到的”与“实际留下的”成对写出一行；摘掉该行 ⇒ 本针红。
func TestHTTPAgentRestoreHistoryLogsFetchedAndKept(t *testing.T) {
	buf := captureAgentLog13H(t)
	a := newHistoryTestAgent()
	a.maxHistory = 15
	messages := make([]ChatMessage, 0, 100)
	for i := 0; i < 100; i++ {
		messages = append(messages, ChatMessage{Role: "user", Content: "m"})
	}
	a.RestoreHistory("account:1/user:u-p127", messages)
	line := ""
	for _, candidate := range strings.Split(buf.String(), "\n") {
		if strings.Contains(candidate, "[session] restore_keep") {
			line = candidate
			break
		}
	}
	if line == "" {
		t.Fatalf("缺 restore_keep 打点行：%s", buf.String())
	}
	for _, want := range []string{"kept=30", "fetched=100", "cap=30", "max_history=15", "conversation=account:1/user:u-p127"} {
		if !strings.Contains(line, want) {
			t.Fatalf("打点缺字段 %q：%s", want, line)
		}
	}
}
