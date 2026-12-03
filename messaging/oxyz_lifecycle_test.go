package messaging

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestOXYZSnapshotWhitelistsPendingActiveAndHidesCancelled(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:event-status"
	day := "2026-12-03"
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: day, Title: "完成种子", Stage: "seed", Status: "done"},
		{Day: day, Title: "取消种子", Stage: "seed", Status: "cancelled"},
		{Day: day, Title: "完成触发", Stage: "trigger", Status: "done"},
		{Day: day, Title: "取消触发", Stage: "trigger", Status: "cancelled"},
		{Day: day, Title: "待发生触发", Stage: "trigger", Status: "pending", ExpiresDay: "2026-12-04"},
	}); err != nil {
		t.Fatal(err)
	}
	line := h.oxyzSnapshot(userID, "在吗")
	for _, hidden := range []string{"完成种子", "取消种子", "完成触发", "取消触发"} {
		if strings.Contains(line, hidden) {
			t.Fatalf("snapshot leaked %q: %q", hidden, line)
		}
	}
	if !strings.Contains(line, "待发生触发") {
		t.Fatalf("pending trigger missing: %q", line)
	}
}

func TestAdvanceZEventLifecycleWiring(t *testing.T) {
	total := 0
	for _, path := range []string{"handler.go", "oxyz_proactive.go", "oxyz_nightly.go", "reflection.go"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		n := strings.Count(string(data), "advanceZEventLifecycle(")
		if n == 0 {
			t.Fatalf("%s is not wired to advanceZEventLifecycle", path)
		}
		total += n
	}
	if total < 4 {
		t.Fatalf("advanceZEventLifecycle call sites=%d, want >=4", total)
	}
}

func TestHandleMessageAdvancesEventLifecycle(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetAllowedUsers([]string{"u1"})
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	h.SetDefaultName("fake")
	h.agents["fake"] = &fakeAgent{infoName: "fake", chatReply: "好"}
	day := time.Now().Format("2006-01-02")
	if err := db.InsertZEvents(1, "account:1/user:u1", []store.ZEvent{{
		Day: day, Title: "今天的面试", Stage: "trigger", ExpiresDay: day,
	}}); err != nil {
		t.Fatal(err)
	}
	client := ilink.NewClient(&ilink.Credentials{ILinkBotID: "bot"})
	msg := ilink.WeixinMessage{
		MessageType:  ilink.MessageTypeUser,
		MessageState: ilink.MessageStateFinish,
		FromUserID:   "u1",
		ItemList:     []ilink.MessageItem{{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: "你好"}}},
	}
	h.HandleMessage(context.Background(), client, msg)
	events, err := db.ListZEvents(1, "account:1/user:u1", day)
	if err != nil || len(events) == 0 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	if events[0].Status != "active" {
		t.Fatalf("chat entry did not advance lifecycle: %q", events[0].Status)
	}
}

func TestSnapshotDoesNotAdvanceEvents(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:event-sideeffect"
	day := time.Now().Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: day, Title: "今天的面试", Stage: "trigger", ExpiresDay: day,
	}}); err != nil {
		t.Fatal(err)
	}
	_ = h.oxyzSnapshot(userID, "在吗")
	events, err := db.ListZEvents(1, userID, day)
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	if events[0].Status != "pending" {
		t.Fatalf("snapshot must not advance status: %q", events[0].Status)
	}
}
