package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"
)

// P1-56：补发通知的头部时间用错了时间源（旧码用排空时刻 time.Now()），
// 一条积压数小时的通知在微信里被标成"刚刚"。本文件的三根针都走真实出站路径
// （FlushPendingNotifications → SendTextReply → HTTP），断言打在假 iLink 网关
// p154Sender 抓回来的 request.Msg.ItemList[].TextItem.Text 上，不看内部拼装。
//
// 关于期望值：输入是"相对于 now 的 3 小时前／刚产生"，不可能写成纯静态串，
// 所以头部时间由夹具时间戳按字面布局 "01-02 15:04:05" 格式化得到（不调任何
// 生产函数算期望值）；"（积压 3h）"、正文、空行分隔、标记的有无全部是写死的
// 字面量。摘线针（把头部换回 time.Now()）证明这根针真的对时间源敏感。

const p156Layout = "01-02 15:04:05"

func p156QueueLine(t *testing.T, item pendingNotification) string {
	t.Helper()
	line, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return string(line)
}

func p156FlushAndCapture(t *testing.T, path string) (sent string, logs string) {
	t.Helper()
	client, texts := p154Sender(t)

	var buffer bytes.Buffer
	original := log.Writer()
	log.SetOutput(&buffer)
	defer log.SetOutput(original)

	FlushPendingNotifications(context.Background(), client, "user-1", "context-token")

	select {
	case sent = <-texts:
	default:
		t.Fatal("补发通知没有发出去：假网关一个请求都没收到")
	}
	return sent, buffer.String()
}

// 针 ①：积压 3 小时 ⇒ 头部是产生时刻，且带"（积压 3h）"标记。
func TestP1_56_BackloggedNotificationUsesCreationTime(t *testing.T) {
	path := setupNotificationQueueTest(t)
	created := time.Now().Add(-3 * time.Hour)
	writeNotificationQueueFixture(t, path, p156QueueLine(t, pendingNotification{
		ID:   "n-backlog",
		Time: created.Format(time.RFC3339),
		Bot:  "bot",
		To:   "user-1",
		Text: "该喝水啦。",
	}))

	sent, _ := p156FlushAndCapture(t, path)

	want := "补发通知 " + created.Format(p156Layout) + "（积压 3h）\n\n该喝水啦。"
	if sent != want {
		t.Fatalf("积压通知的出站正文不对：\n got=%q\nwant=%q", sent, want)
	}
}

// 针 ②：item.Time 非法 ⇒ 回退 time.Now()、不打积压标记、必须打一行 bad item.Time 日志。
func TestP1_56_MalformedItemTimeFallsBackToNowAndLogs(t *testing.T) {
	path := setupNotificationQueueTest(t)
	writeNotificationQueueFixture(t, path, `{"id":"n-bad","time":"不是时间","bot":"bot","to":"user-1","text":"该喝水啦。"}`)

	client, texts := p154Sender(t)

	var buffer bytes.Buffer
	original := log.Writer()
	log.SetOutput(&buffer)
	defer log.SetOutput(original)

	before := time.Now()
	FlushPendingNotifications(context.Background(), client, "user-1", "context-token")
	after := time.Now()

	var sent string
	select {
	case sent = <-texts:
	default:
		t.Fatal("时间戳非法的通知没有发出去")
	}

	if !strings.Contains(buffer.String(), "[notify_queue] bad item.Time") {
		t.Fatalf("item.Time 解析失败没有打日志：%s", buffer.String())
	}

	if !strings.HasPrefix(sent, "补发通知 ") {
		t.Fatalf("出站正文没有补发通知头：%q", sent)
	}
	rest := strings.TrimPrefix(sent, "补发通知 ")
	newline := strings.Index(rest, "\n")
	if newline < 0 {
		t.Fatalf("补发通知头后面没有换行：%q", sent)
	}
	head := rest[:newline]
	if head != before.Format(p156Layout) && head != after.Format(p156Layout) {
		t.Fatalf("回退时间不是排空时刻：head=%q before=%q after=%q", head, before.Format(p156Layout), after.Format(p156Layout))
	}
	if strings.Contains(head, "（积压") {
		t.Fatalf("回退到 now 却被标成积压：%q", head)
	}
	if sent != "补发通知 "+head+"\n\n该喝水啦。" {
		t.Fatalf("时间戳非法时的出站正文结构不对：%q", sent)
	}
}

// 针 ③：刚产生的通知 ⇒ 头部是产生时刻，积压不足 1 小时不加标记。
func TestP1_56_FreshNotificationHasNoBacklogMarker(t *testing.T) {
	path := setupNotificationQueueTest(t)
	created := time.Now()
	writeNotificationQueueFixture(t, path, p156QueueLine(t, pendingNotification{
		ID:   "n-fresh",
		Time: created.Format(time.RFC3339),
		Bot:  "bot",
		To:   "user-1",
		Text: "该喝水啦。",
	}))

	sent, _ := p156FlushAndCapture(t, path)

	want := "补发通知 " + created.Format(p156Layout) + "\n\n该喝水啦。"
	if sent != want {
		t.Fatalf("刚产生通知的出站正文不对：\n got=%q\nwant=%q", sent, want)
	}
	if strings.Contains(sent, "（积压") {
		t.Fatalf("不足 1 小时却被标成积压：%q", sent)
	}
}
