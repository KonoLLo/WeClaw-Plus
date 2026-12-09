package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestOXYZSnapshotWhitelistsPendingActiveAndHidesCancelled(t *testing.T) {
	h, db := newLifeHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:event-status"
	// oxyzSnapshot 内部用真实 now 按 day 取事件，日期必须跟着当天走；
	// 写死日历日期会让这条测试在换一天后变红。
	now := time.Now().In(h.timeLocation())
	day := now.Format("2006-01-02")
	expires := now.AddDate(0, 0, 1).Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: day, Title: "完成种子", Stage: "seed", Status: "done"},
		{Day: day, Title: "取消种子", Stage: "seed", Status: "cancelled"},
		{Day: day, Title: "完成触发", Stage: "trigger", Status: "done"},
		{Day: day, Title: "取消触发", Stage: "trigger", Status: "cancelled"},
		{Day: day, Title: "待发生触发", Stage: "trigger", Status: "pending", ExpiresDay: expires},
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

// 复盘 03:05 必须先自己推进生命周期：事件在 03:00 已到激活时刻，
// 03:05 之前没有别的入口会推进它。摘掉 reflection.go executeAt 里的
// advanceZEventLifecycle 调用 ⇒ 本针红（status 停在 pending）。
func TestReflectionAdvancesEventLifecycle(t *testing.T) {
	m, db, userID, _ := newReflectionTestManager(t, `{"memories":[]}`, nil)
	now := time.Date(2026, 12, 6, 3, 5, 0, 0, time.Local)
	day := now.Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: day, Title: "今天的面试", Stage: "trigger", ExpiresDay: day,
		ActivateAt: time.Date(2026, 12, 6, 3, 0, 0, 0, time.Local),
	}}); err != nil {
		t.Fatal(err)
	}
	window := reflectionWindow{
		kind: "day", key: now.AddDate(0, 0, -1).Format("2006-01-02"),
		start: now.AddDate(0, 0, -1), end: now, dueAt: now.Add(-time.Hour),
	}
	m.executeAt(store.ArchiveUser{AccountID: 1, UserID: userID}, window, now)
	events, err := db.ListZEvents(1, userID, day)
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	if events[0].Status != "active" {
		t.Fatalf("复盘没有推进到期事件: %q", events[0].Status)
	}
}

// 顺序针：03:05 复盘时，今天 04:00 才激活的事件还不是生活事实；
// 04:05 夜间循环推进后，同一条事实必须出现（两段共用同一个 DB）。
func TestReflectionBeforeNightlyOrdering(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	userID := store.ScopedUserID(1, "wx-order-pin")
	if err := db.AppendArchive(1, userID, "user", "昨晚的旧消息", "", time.Date(2026, 12, 5, 20, 0, 0, 0, time.Local)); err != nil {
		t.Fatal(err)
	}
	day := "2026-12-06"
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: day, Title: "今天的面试", Stage: "trigger", ExpiresDay: day,
		ActivateAt: time.Date(2026, 12, 6, 4, 0, 0, 0, time.Local),
	}}); err != nil {
		t.Fatal(err)
	}

	readDB, err := store.OpenReadOnly(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readDB.Close() })
	memory, err := NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	stub := &proactiveStub{reply: `{"memories":[]}`}
	m := NewReflectionManager(db, readDB, memory,
		func(int64) agent.Agent { return stub }, func(int64) string { return "" }, time.Local, 20000)

	at305 := time.Date(2026, 12, 6, 3, 5, 0, 0, time.Local)
	window := reflectionWindow{
		kind: "day", key: "2026-12-05",
		start: time.Date(2026, 12, 5, 0, 0, 0, 0, time.Local), end: at305, dueAt: at305.Add(-time.Hour),
	}
	m.executeAt(store.ArchiveUser{AccountID: 1, UserID: userID}, window, at305)
	if facts, err := db.ListLifeEventFactsBetween(1, userID, day, "2026-12-07"); err != nil || len(facts) != 0 {
		t.Fatalf("03:05 复盘不应提前取到今天的事实: facts=%#v err=%v", facts, err)
	}

	_ = db.MarkOXYZJob(1, userID, "z_plan", day, "done")
	_ = db.MarkOXYZJob(1, userID, "life_backfill", day, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", day, "done")
	at405 := time.Date(2026, 12, 6, 4, 5, 0, 0, time.Local)
	runNightlyOnceAt(context.Background(), db, func(int64) agent.Agent { return stub }, time.Local, false,
		func(int64) config.LifeConfig {
			return config.LifeConfig{Enabled: boolPointer(false), Economy: boolPointer(false)}
		}, at405)
	facts, err := db.ListLifeEventFactsBetween(1, userID, day, "2026-12-07")
	if err != nil || len(facts) != 1 {
		t.Fatalf("04:05 夜间循环后今天的事实应出现: facts=%#v err=%v", facts, err)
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
