package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

type retellStub struct{ reply string }

func (s retellStub) ChatClean(context.Context, string) (string, error) { return s.reply, nil }

func TestRunRetellRewritesOldAutoMemoryOnly(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := store.ScopedUserID(1, "wx-u")
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{BaseTags: `{"base":"高冷"}`, AbsoluteAnchors: `[]`}, "test"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	entries, err := db.SyncMemoryEntries(userID, []store.MemoryEntry{
		{Text: "用户昨天说今天要早起", Source: memorySourceAuto, CreatedAt: old},
		{Text: "用户手动记下的密码提示", Source: "manual", CreatedAt: old},
		{Text: "用户今天吃了冰淇淋", Source: memorySourceAuto, CreatedAt: time.Now()},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRetell(db, retellStub{reply: `{"text":"他当时答应过要早起，我却记成了他赖床。"}`}, 1, userID, time.Now()); err != nil {
		t.Fatal(err)
	}
	traits, err := db.GetMemoryTraits(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	if got := traits[entries[0].ID]; got.RetoldText == "" || got.DistortionVersion != 1 {
		t.Fatalf("old auto memory not retold: %+v", got)
	}
	if got := traits[entries[0].ID]; !strings.Contains(got.RetoldText, "赖床") {
		t.Fatalf("retold text = %q", got.RetoldText)
	}
	if got := traits[entries[1].ID]; got.RetoldText != "" {
		t.Fatalf("manual memory must stay untouched: %+v", got)
	}
	if got := traits[entries[2].ID]; got.RetoldText != "" {
		t.Fatalf("recent memory must stay untouched: %+v", got)
	}
	records, _ := db.ListMemoryEntries()
	for _, record := range records {
		if record.Entry.ID == entries[0].ID && record.Entry.Text != "用户昨天说今天要早起" {
			t.Fatalf("original text must be preserved, got %q", record.Entry.Text)
		}
	}
}

func TestRunRetellSkipsWhenModelEchoesOriginal(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := store.ScopedUserID(1, "wx-u")
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{BaseTags: `{"base":"温柔"}`}, ""); err != nil {
		t.Fatal(err)
	}
	entries, err := db.SyncMemoryEntries(userID, []store.MemoryEntry{
		{Text: "用户喜欢喝热牛奶", Source: memorySourceAuto, CreatedAt: time.Now().Add(-31 * 24 * time.Hour)},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRetell(db, retellStub{reply: `{"text":"用户喜欢喝热牛奶"}`}, 1, userID, time.Now()); err != nil {
		t.Fatal(err)
	}
	traits, _ := db.GetMemoryTraits(1, userID)
	if got := traits[entries[0].ID]; got.RetoldText != "" || got.DistortionVersion != 0 {
		t.Fatalf("unchanged text should not be stored: %+v", got)
	}
}

func TestApplyRetoldTextPrefersNewNarration(t *testing.T) {
	entries := []MemoryEntry{
		{ID: 1, Text: "原文一"},
		{ID: 2, Text: "原文二"},
	}
	out := applyRetoldText(entries, map[int64]store.MemoryTraits{1: {RetoldText: "她记得的版本"}})
	if out[0].Text != "她记得的版本" || out[1].Text != "原文二" {
		t.Fatalf("applyRetoldText = %+v", out)
	}
	if entries[0].Text != "原文一" {
		t.Fatal("source entries must not be mutated")
	}
}
