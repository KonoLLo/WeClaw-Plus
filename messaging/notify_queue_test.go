package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func setupNotificationQueueTest(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return filepath.Join(home, ".weclaw", "pending-notifications.jsonl")
}

func writeNotificationQueueFixture(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create queue directory: %v", err)
	}
	var data strings.Builder
	for _, line := range lines {
		data.WriteString(line)
		data.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(data.String()), 0o600); err != nil {
		t.Fatalf("write queue fixture: %v", err)
	}
}

func readNotificationQueueFixture(t *testing.T, path string) []pendingNotification {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	lines := bytes.Split(trimmed, []byte{'\n'})
	items := make([]pendingNotification, 0, len(lines))
	for i, line := range lines {
		var item pendingNotification
		if err := json.Unmarshal(line, &item); err != nil {
			t.Fatalf("decode queue line %d: %v", i+1, err)
		}
		items = append(items, item)
	}
	return items
}

func TestEnqueuePendingNotification(t *testing.T) {
	path := setupNotificationQueueTest(t)

	if err := EnqueuePendingNotification("bot-1", "user-1", "hello"); err != nil {
		t.Fatalf("EnqueuePendingNotification: %v", err)
	}
	if err := EnqueuePendingNotification("bot-1", "", "ignored"); err != nil {
		t.Fatalf("EnqueuePendingNotification(empty to): %v", err)
	}

	items := readNotificationQueueFixture(t, path)
	if len(items) != 1 {
		t.Fatalf("queue length = %d, want 1: %+v", len(items), items)
	}
	if items[0].Bot != "bot-1" || items[0].To != "user-1" || items[0].Text != "hello" {
		t.Fatalf("unexpected queue item: %+v", items[0])
	}
	if items[0].ID == "" {
		t.Fatal("queued notification has no stable ID")
	}
}

func TestEnqueuePendingNotificationKeepsStableIDsAndDeduplicates(t *testing.T) {
	path := setupNotificationQueueTest(t)

	if err := EnqueuePendingNotification("bot-1", "user-1", "hello"); err != nil {
		t.Fatal(err)
	}
	first := readNotificationQueueFixture(t, path)[0]
	if err := EnqueuePendingNotification(" bot-1 ", " user-1 ", " hello "); err != nil {
		t.Fatalf("enqueue duplicate: %v", err)
	}
	if err := EnqueuePendingNotification("bot-1", "user-1", "second"); err != nil {
		t.Fatal(err)
	}
	if err := EnqueuePendingNotification("bot-1", "user-1", "hello"); err != nil {
		t.Fatalf("enqueue duplicate after second item: %v", err)
	}

	items := readNotificationQueueFixture(t, path)
	if len(items) != 2 {
		t.Fatalf("queue length = %d, want 2: %+v", len(items), items)
	}
	if items[0].ID != first.ID || items[0].Text != "hello" {
		t.Fatalf("first notification ID was not stable: before=%+v after=%+v", first, items[0])
	}
	if items[1].ID == "" || items[1].ID == items[0].ID {
		t.Fatalf("notification IDs are not unique: %+v", items)
	}
}

func TestEnqueuePendingNotificationPrunesDeduplicatesAndLimits(t *testing.T) {
	path := setupNotificationQueueTest(t)
	now := time.Now()
	lines := make([]string, 0, maxNotificationsPerBotRecipient+2)
	for i := 0; i < maxNotificationsPerBotRecipient; i++ {
		item := pendingNotification{
			ID:   fmt.Sprintf("seed-%d", i),
			Time: now.Format(time.RFC3339),
			Bot:  "bot-1",
			To:   "user-1",
			Text: fmt.Sprintf("message-%d", i),
		}
		line, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(line))
	}
	expired := pendingNotification{
		ID:   "expired",
		Time: now.Add(-notificationRetention - time.Hour).Format(time.RFC3339),
		Bot:  "bot-1",
		To:   "user-1",
		Text: "expired-message",
	}
	duplicate := pendingNotification{
		ID:   "duplicate",
		Time: now.Format(time.RFC3339),
		Bot:  "bot-1",
		To:   "user-1",
		Text: "message-0",
	}
	for _, item := range []pendingNotification{expired, duplicate} {
		line, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(line))
	}
	writeNotificationQueueFixture(t, path, lines...)

	if err := EnqueuePendingNotification("bot-1", "user-1", "over-limit"); err == nil {
		t.Fatal("EnqueuePendingNotification succeeded at the per-recipient limit")
	}
	items := readNotificationQueueFixture(t, path)
	if len(items) != maxNotificationsPerBotRecipient {
		t.Fatalf("queue length after rejected enqueue = %d, want %d", len(items), maxNotificationsPerBotRecipient)
	}
	for _, item := range items {
		if item.ID == "expired" || item.ID == "duplicate" {
			t.Fatalf("expired or duplicate record survived cleanup: %+v", item)
		}
	}

	if err := EnqueuePendingNotification("bot-1", "user-1", " message-0 "); err != nil {
		t.Fatalf("enqueue duplicate at limit: %v", err)
	}
	items = readNotificationQueueFixture(t, path)
	if len(items) != maxNotificationsPerBotRecipient || items[0].ID != "seed-0" {
		t.Fatalf("duplicate enqueue changed the queue: length=%d first=%+v", len(items), items[0])
	}

	if err := EnqueuePendingNotification("bot-2", "user-1", "other-bot"); err != nil {
		t.Fatalf("limit leaked across bots: %v", err)
	}
	if err := EnqueuePendingNotification("bot-1", "user-2", "other-recipient"); err != nil {
		t.Fatalf("limit leaked across recipients: %v", err)
	}
	items = readNotificationQueueFixture(t, path)
	if len(items) != maxNotificationsPerBotRecipient+2 {
		t.Fatalf("queue length = %d, want %d", len(items), maxNotificationsPerBotRecipient+2)
	}
}

func TestNotificationQueueSkipsMalformedAndOverlongLines(t *testing.T) {
	path := setupNotificationQueueTest(t)
	longText := strings.Repeat("x", 128*1024)
	longLine, err := json.Marshal(pendingNotification{
		ID:   "long-valid",
		Time: time.Now().Format(time.RFC3339),
		Bot:  "bot-1",
		To:   "user-1",
		Text: longText,
	})
	if err != nil {
		t.Fatal(err)
	}
	keptLine := `{"id":"kept-id","time":"` + time.Now().Format(time.RFC3339) + `","bot":"bot-1","to":"user-1","text":"after-overlong"}`
	legacyLine := `{"time":"` + time.Now().Format(time.RFC3339) + `","bot":"bot-1","to":"user-1","text":"legacy"}`
	overlongLine := `{"text":"` + strings.Repeat("x", maxNotificationQueueLineBytes) + `"}`
	writeNotificationQueueFixture(t, path, legacyLine, `{not-json}`, overlongLine, string(longLine), keptLine)

	var logs bytes.Buffer
	originalLogOutput := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(originalLogOutput)

	if err := EnqueuePendingNotification("bot-1", "user-1", "new"); err != nil {
		t.Fatalf("EnqueuePendingNotification with damaged lines: %v", err)
	}
	items := readNotificationQueueFixture(t, path)
	if len(items) != 4 {
		t.Fatalf("queue length = %d, want 4", len(items))
	}
	if items[0].Text != "legacy" || items[0].ID == "" {
		t.Fatalf("legacy record was not migrated: %+v", items[0])
	}
	if items[1].Text != longText || items[1].ID != "long-valid" {
		t.Fatal("valid long line was not preserved")
	}
	if items[2].ID != "kept-id" || items[2].Text != "after-overlong" {
		t.Fatalf("record after oversized line was not preserved: %+v", items[2])
	}
	if items[3].Text != "new" || items[3].ID == "" {
		t.Fatalf("new record missing: %+v", items[3])
	}
	ids := map[string]bool{}
	for _, item := range items {
		if item.ID == "" || ids[item.ID] {
			t.Fatalf("missing or duplicate notification ID: %+v", items)
		}
		ids[item.ID] = true
	}
	if !strings.Contains(logs.String(), "malformed line 2") {
		t.Fatalf("malformed line was not logged: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "skip line 3") || !strings.Contains(logs.String(), "exceeds") {
		t.Fatalf("oversized line was not logged: %s", logs.String())
	}
}

func TestFlushPendingNotificationRetainsFailuresAndMigratesLegacyIDs(t *testing.T) {
	path := setupNotificationQueueTest(t)
	now := time.Now().Format(time.RFC3339)
	writeNotificationQueueFixture(t, path,
		`{"time":"`+now+`","bot":"bot-1","to":"user-1","text":"hello"}`,
		`{"time":"`+now+`","bot":"bot-1","to":"user-1","text":"补发通知 original\nbody"}`,
	)

	requests := make(chan ilink.SendMessageRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ilink.SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode send request: %v", err)
		}
		requests <- request
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ret":1,"errmsg":"send failed"}`)
	}))
	defer server.Close()
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot-1", BaseURL: server.URL})

	FlushPendingNotifications(context.Background(), client, "user-1", "context-token")
	first := readNotificationQueueFixture(t, path)
	if len(first) != 2 || first[0].ID == "" || first[1].ID == "" || first[0].ID == first[1].ID {
		t.Fatalf("failed notifications or stable IDs were not retained: %+v", first)
	}

	FlushPendingNotifications(context.Background(), client, "user-1", "context-token")
	second := readNotificationQueueFixture(t, path)
	if len(second) != 2 {
		t.Fatalf("queue length after second flush = %d, want 2", len(second))
	}
	for i := range first {
		if second[i].ID != first[i].ID {
			t.Fatalf("notification ID changed across flushes: before=%+v after=%+v", first[i], second[i])
		}
	}

	if len(requests) != 4 {
		t.Fatalf("send request count = %d, want 4", len(requests))
	}
	for i := 0; i < 4; i++ {
		request := <-requests
		if len(request.Msg.ItemList) != 1 || request.Msg.ItemList[0].TextItem == nil {
			t.Fatalf("unexpected send request: %+v", request)
		}
		text := request.Msg.ItemList[0].TextItem.Text
		if i%2 == 0 {
			if !strings.HasPrefix(text, "补发通知 ") || !strings.Contains(text, "\nhello") {
				t.Fatalf("legacy notification prefix changed: %q", text)
			}
		} else if text != "补发通知 original\n\nbody" {
			t.Fatalf("existing notification prefix was duplicated: %q", text)
		}
	}
}

func TestFlushPendingNotificationDeletesOnlySentIDs(t *testing.T) {
	path := setupNotificationQueueTest(t)
	for _, item := range [][3]string{
		{"bot-1", "user-1", "send-successfully"},
		{"bot-1", "user-1", "keep-on-failure"},
		{"bot-1", "other-user", "leave-other-recipient"},
	} {
		if err := EnqueuePendingNotification(item[0], item[1], item[2]); err != nil {
			t.Fatal(err)
		}
	}
	before := readNotificationQueueFixture(t, path)

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseSend := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseSend()
	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if requestCount.Add(1) == 1 {
			close(entered)
			<-release
			_, _ = fmt.Fprint(w, `{"ret":0}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ret":1,"errmsg":"send failed"}`)
	}))
	defer server.Close()
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot-1", BaseURL: server.URL})

	flushDone := make(chan struct{})
	go func() {
		FlushPendingNotifications(context.Background(), client, "user-1", "context-token")
		close(flushDone)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("flush did not start sending")
	}

	enqueueDone := make(chan error, 1)
	go func() {
		enqueueDone <- EnqueuePendingNotification("bot-1", "user-1", "enqueued-during-flush")
	}()
	select {
	case err := <-enqueueDone:
		if err != nil {
			t.Fatalf("enqueue during flush: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("enqueue blocked behind network send")
	}

	releaseSend()
	select {
	case <-flushDone:
	case <-time.After(5 * time.Second):
		t.Fatal("flush did not finish")
	}
	if got := requestCount.Load(); got != 2 {
		t.Fatalf("send request count = %d, want 2", got)
	}

	after := readNotificationQueueFixture(t, path)
	if len(after) != 3 {
		t.Fatalf("queue length after flush = %d, want 3: %+v", len(after), after)
	}
	byText := make(map[string]pendingNotification, len(after))
	for _, item := range after {
		byText[item.Text] = item
	}
	if _, exists := byText["send-successfully"]; exists {
		t.Fatal("successfully sent notification was not deleted")
	}
	failed, exists := byText["keep-on-failure"]
	if !exists || failed.ID != before[1].ID {
		t.Fatalf("failed notification was not retained with its ID: %+v", failed)
	}
	other, exists := byText["leave-other-recipient"]
	if !exists || other.ID != before[2].ID {
		t.Fatalf("other recipient's notification changed: %+v", other)
	}
	queued, exists := byText["enqueued-during-flush"]
	if !exists || queued.ID == "" || queued.ID == before[0].ID || queued.ID == before[1].ID {
		t.Fatalf("notification enqueued during flush was deleted or lost its ID: %+v", queued)
	}
}

func TestSanitizeIncomingFileName(t *testing.T) {
	cases := map[string]string{
		"report.pdf":                 "report.pdf",
		"../../.ssh/authorized_keys": "authorized_keys",
		`..\..\evil.exe`:             "evil.exe",
		"a:b?c*.txt":                 "a-b-c-.txt",
		"..":                         "",
		"  ":                         "",
	}
	for in, want := range cases {
		if got := sanitizeIncomingFileName(in); got != want {
			t.Errorf("sanitizeIncomingFileName(%q) = %q, want %q", in, got, want)
		}
	}
}
