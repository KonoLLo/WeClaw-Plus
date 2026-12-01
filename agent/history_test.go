package agent

import (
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
	messages := make([]ChatMessage, 0, 100)
	for i := 0; i < 100; i++ {
		messages = append(messages, ChatMessage{Role: "user", Content: "m"})
	}
	a.RestoreHistory("u1", messages)
	if len(a.SnapshotHistory("u1")) > a.maxHistory*2 {
		t.Fatal("restore must respect maxHistory")
	}
}
