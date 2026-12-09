package messaging

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

// P1-54：定时提醒把模型原始输出（含 <thought> 内心独白）原样发到了用户微信。
// 本文件是这次修复的针。每根针都走真实出站路径（executeReminderJob / executeJob
// → SendTextReply → HTTP），断言的字面量全部写死在夹具里，不调生产函数算期望值。

type p154Agent struct{ reply string }

func (a *p154Agent) Chat(ctx context.Context, conversationID, message string) (string, error) {
	return a.reply, nil
}
func (a *p154Agent) ResetSession(context.Context, string) (string, error) { return "", nil }
func (a *p154Agent) Info() agent.AgentInfo                                { return agent.AgentInfo{Name: "p154", Type: "cli"} }
func (a *p154Agent) SetCwd(string)                                        {}

// p154Sender 起一个假 iLink 网关，把真正发出去的正文抓回来。
func p154Sender(t *testing.T) (*ilink.Client, chan string) {
	t.Helper()
	texts := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ilink.SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode send request: %v", err)
		}
		for _, item := range request.Msg.ItemList {
			if item.TextItem != nil {
				texts <- item.TextItem.Text
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	t.Cleanup(server.Close)
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: server.URL})
	return client, texts
}

func p154Scheduler(t *testing.T, client *ilink.Client, reply string) *CronScheduler {
	t.Helper()
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	return NewCronScheduler(store, client, "user-1", func(string) agent.Agent { return &p154Agent{reply: reply} })
}

// 针 ①：提醒路径带标签 ⇒ 出站正文无任何标签，且就是 reply 里那句话。
func TestP1_54_ReminderOutboundStripsInnerMonologue(t *testing.T) {
	client, texts := p154Sender(t)
	s := p154Scheduler(t, client, "<thought>这家伙刚才还说要干活，得按时盯着他喝水。</thought> <reply>桌上那杯水都快放凉了，赶紧拿起喝一口，别光顾着盯着屏幕敲代码。</reply>")
	job := CronJob{ID: "job-reminder", Name: "提醒：喝水", Message: "喝水", Schedule: "every:5m", UserID: "user-1", Direct: true}

	s.executeReminderJob(context.Background(), job, "user-1", client, func(string) agent.Agent {
		return &p154Agent{reply: "<thought>这家伙刚才还说要干活，得按时盯着他喝水。</thought> <reply>桌上那杯水都快放凉了，赶紧拿起喝一口，别光顾着盯着屏幕敲代码。</reply>"}
	})

	var sent string
	select {
	case sent = <-texts:
	default:
		t.Fatal("提醒路径没有发出任何消息")
	}
	for _, tag := range []string{"<thought>", "</thought>", "<reply>", "</reply>"} {
		if strings.Contains(sent, tag) {
			t.Fatalf("出站正文泄露了内部标签 %q：%q", tag, sent)
		}
	}
	if sent != "桌上那杯水都快放凉了，赶紧拿起喝一口，别光顾着盯着屏幕敲代码。" {
		t.Fatalf("出站正文不等于 reply 原句：%q", sent)
	}
}

// 针 ②：模型只吐了 <thought> 没有 <reply> ⇒ 回退提醒原文，不发空消息、不丢提醒。
func TestP1_54_ReminderFallsBackToReminderTextWhenOnlyThought(t *testing.T) {
	client, texts := p154Sender(t)
	raw := "<thought>算了，今天不提醒他了。</thought>"
	s := p154Scheduler(t, client, raw)
	job := CronJob{ID: "job-reminder", Name: "提醒：喝水", Message: "喝水", Schedule: "every:5m", UserID: "user-1", Direct: true}

	s.executeReminderJob(context.Background(), job, "user-1", client, func(string) agent.Agent { return &p154Agent{reply: raw} })

	var sent string
	select {
	case sent = <-texts:
	default:
		t.Fatal("剥完为空时提醒被整条丢掉了：没有发出任何消息")
	}
	if sent != "喝水" {
		t.Fatalf("未回退成提醒原文：%q", sent)
	}
}

// 针 ③（正对照）：无标签文本必须原样通过。
func TestP1_54_ReminderPlainTextPassesThrough(t *testing.T) {
	client, texts := p154Sender(t)
	raw := "该喝水啦，起来走两步。"
	s := p154Scheduler(t, client, raw)
	job := CronJob{ID: "job-reminder", Name: "提醒：喝水", Message: "喝水", Schedule: "every:5m", UserID: "user-1", Direct: true}

	s.executeReminderJob(context.Background(), job, "user-1", client, func(string) agent.Agent { return &p154Agent{reply: raw} })

	var sent string
	select {
	case sent = <-texts:
	default:
		t.Fatal("提醒路径没有发出任何消息")
	}
	if sent != "该喝水啦，起来走两步。" {
		t.Fatalf("无标签文本被改动了：%q", sent)
	}
}

// 针 ④：定时任务结果路径同形一根。
func TestP1_54_CronJobResultOutboundStripsInnerMonologue(t *testing.T) {
	client, texts := p154Sender(t)
	raw := "<thought>先把结论写好，别啰嗦。</thought><reply>今天的日报已经生成完毕。</reply>"
	s := p154Scheduler(t, client, raw)
	job := CronJob{ID: "job-daily", Name: "日报", Message: "生成今天的日报", Schedule: "every:5m", UserID: "user-1"}

	s.executeJob(context.Background(), job)

	var sent string
	select {
	case sent = <-texts:
	default:
		t.Fatal("定时任务路径没有发出任何消息")
	}
	for _, tag := range []string{"<thought>", "</thought>", "<reply>", "</reply>"} {
		if strings.Contains(sent, tag) {
			t.Fatalf("出站正文泄露了内部标签 %q：%q", tag, sent)
		}
	}
	if sent != "【定时任务：日报】今天的日报已经生成完毕。" {
		t.Fatalf("出站正文不等于预期字面量：%q", sent)
	}
}

// 针 ⑤：Vibe 步骤结果写进 DEVLOG 前必须剥标签（DEVLOG 会被 /vibe log 原样发回用户）。
func TestP1_54_VibeStepResultStripsInnerMonologue(t *testing.T) {
	got := vibeStepResult("<thought>先改 a.go 再跑测试。</thought><reply>已修改 a.go 并跑通测试。</reply>")
	if got != "已修改 a.go 并跑通测试。" {
		t.Fatalf("Vibe 步骤结果未剥标签：%q", got)
	}
	if plain := vibeStepResult("已修改 a.go 并跑通测试。"); plain != "已修改 a.go 并跑通测试。" {
		t.Fatalf("无标签的 Vibe 步骤结果被改动：%q", plain)
	}
}

// 针 ⑥：语音歌词（念给用户听）必须剥标签。
func TestP1_54_SongLyricsStripInnerMonologue(t *testing.T) {
	got := prepareLyrics("<thought>他今天还没喝水。</thought><reply>月亮爬上来</reply>")
	if got != "月亮爬上来" {
		t.Fatalf("歌词未剥标签：%q", got)
	}
	if plain := prepareLyrics("月亮爬上来"); plain != "月亮爬上来" {
		t.Fatalf("无标签歌词被改动：%q", plain)
	}
}
