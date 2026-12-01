package messaging

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestRecordChatUsageStoresEvent(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := NewHandler(nil, nil)
	h.SetUsageStore(db)
	h.recordChatUsage(scopedU1, agent.AgentInfo{Type: "http", Model: "m1"}, "你好", "回复内容",
		agent.ToolExecutionReport{Requested: 3, Failed: 1, Blocked: 1}, nil)
	db.CloseAsync(time.Second)
	summary, err := db.UsageSummarySince(scopedU1, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if summary.Requests != 1 || summary.Failures != 0 || summary.ToolFailures != 2 {
		t.Fatalf("summary=%#v", summary)
	}
	if summary.InputTokens == 0 || summary.OutputTokens == 0 {
		t.Fatalf("tokens not estimated: %#v", summary)
	}
}

func TestRecordChatUsageMarksFailure(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := NewHandler(nil, nil)
	h.SetUsageStore(db)
	h.recordChatUsage(scopedU1, agent.AgentInfo{Type: "http", Model: "m1"}, "你好", "", agent.ToolExecutionReport{}, errors.New("模型超时"))
	db.CloseAsync(time.Second)
	summary, _ := db.UsageSummarySince(scopedU1, time.Now().Add(-time.Hour))
	if summary.Requests != 1 || summary.Failures != 1 {
		t.Fatalf("summary=%#v", summary)
	}
}

func TestFormatTokens(t *testing.T) {
	cases := map[int]string{0: "0", 999: "999", 1500: "1.5K", 2_300_000: "2.3M"}
	for value, want := range cases {
		if got := formatTokens(value); got != want {
			t.Fatalf("formatTokens(%d)=%q, want %q", value, got, want)
		}
	}
}
