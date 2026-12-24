package messaging

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

// ---------- P1-25：提醒重试耗尽必须让用户知道，一次性任务失败也不留残影 ----------

func exhaustedReminderJob(id, content string) CronJob {
	return CronJob{
		ID: id, Name: reminderJobName(content), Enabled: true,
		Schedule: "at:2026-12-06T09:00:00", Message: content, UserID: "u", BotID: "bot",
		Direct: true,
		State: JobState{
			DeleteAfter:      true,
			NextRunAt:        time.Now().Add(-time.Minute),
			PendingExecution: &CronExecution{ID: id + "@test", Attempts: cronMaxRetryAttempts},
		},
	}
}

func TestP125ReminderExhaustionNotifiesAndRemovesOneShot(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := exhaustedReminderJob("rm125", "喝水")
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	s := NewCronScheduler(store, nil, "", nil)
	// Model failures now fall back to the original reminder instead of
	// exhausting retries. Exercise the actual exhausted-retry handler.
	s.retryExecution(context.Background(), job, client, job.UserID, "fixture terminal failure")

	texts := probe.snapshot()
	if len(texts) != 1 {
		t.Fatalf("失败提示出站条数 = %d，want 1：%v", len(texts), texts)
	}
	if !strings.Contains(texts[0], "原本要提醒你的是：喝水") || !strings.Contains(texts[0], "要我现在补上吗") {
		t.Fatalf("失败提示缺原计划内容或补发询问：%q", texts[0])
	}
	if _, ok := store.Get("rm125"); ok {
		t.Fatal("一次性提醒失败后仍残留在 jobs.json")
	}
}

func TestP125RouteUnavailableOneShotIsRemoved(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := exhaustedReminderJob("rm126", "取快递")
	job.BotID = "ghost"
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	s := NewCronScheduler(store, nil, "", nil)
	s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) {
		return nil, nil, false
	})

	s.executeJob(context.Background(), job)

	if texts := probe.snapshot(); len(texts) != 0 {
		t.Fatalf("没有可用路由时不应对着别的 bot 发消息：%v", texts)
	}
	if _, ok := store.Get("rm126"); ok {
		t.Fatal("一次性提醒路由失败耗尽后仍残留在 jobs.json")
	}
	_ = client
}

func TestP125ReminderSuccessPathUnchanged(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := exhaustedReminderJob("rm127", "喝水")
	job.State.PendingExecution = nil
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	ag := &stubReminderAgent{reply: "该喝水啦，忙完记得补口水。"}
	s := NewCronScheduler(store, nil, "", func(string) agent.Agent { return ag })
	s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) {
		return client, func(string) agent.Agent { return ag }, true
	})

	s.executeJob(context.Background(), job)

	texts := probe.snapshot()
	if len(texts) != 1 || texts[0] != "该喝水啦，忙完记得补口水。" {
		t.Fatalf("成功路径出站 = %v，want 单条模型文案", texts)
	}
	if strings.Contains(texts[0], "没送到") {
		t.Fatalf("成功路径误发失败提示：%q", texts[0])
	}
	if _, ok := store.Get("rm127"); ok {
		t.Fatal("成功的一次性提醒没有删除")
	}
}

// P1-25 必修：用户可见文案只说人话；原始错误只进日志；终态失败日志必须带 job ID/user。
func TestP125FailureNoticeHidesRawErrorButLogsJobID(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := exhaustedReminderJob("rm128", "喝水")
	job.UserID = "o9-user"
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	raw := `Post "https://generativelanguage.googleapis.com/v1beta/models/gemini:generateContent": 429 Too Many Requests bot=bdf0c1740e0c@im.bot`
	s := NewCronScheduler(store, nil, "", nil)

	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	s.retryExecution(context.Background(), job, client, job.UserID, raw)

	texts := probe.snapshot()
	if len(texts) != 1 {
		t.Fatalf("失败提示出站条数 = %d，want 1：%v", len(texts), texts)
	}
	text := texts[0]
	for _, leaked := range []string{"http", "429", "503", "bot=", "generativelanguage"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("失败提示泄漏内部错误子串 %q：%q", leaked, text)
		}
	}
	if !strings.Contains(text, "原本要提醒你的是：喝水") || !strings.Contains(text, "要我现在补上吗") {
		t.Fatalf("失败提示缺原计划内容或补发询问：%q", text)
	}

	lg := logs.String()
	for _, line := range strings.Split(lg, "\n") {
		if strings.Contains(line, "exhausted") {
			if !strings.Contains(line, "rm128") || !strings.Contains(line, "user=o9-user") {
				t.Fatalf("exhausted 日志行缺 job ID 或 user：%q", line)
			}
		}
		if strings.Contains(line, "failure notice sent") {
			if !strings.Contains(line, "rm128") || !strings.Contains(line, "user=o9-user") {
				t.Fatalf("失败提示日志行缺 job ID 或 user：%q", line)
			}
		}
	}
	if !strings.Contains(lg, "exhausted") {
		t.Fatalf("没有 exhausted 终态失败日志：%q", lg)
	}
	if !strings.Contains(lg, raw) {
		t.Fatalf("原始 reason 没有进日志：%q", lg)
	}
}

func TestP125ExhaustedOldModelRetriesStillDeliverOriginalReminder(t *testing.T) {
	setupNotificationQueueTest(t)
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := exhaustedReminderJob("rm129", "喝水")
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	ag := &stubReminderAgent{err: errors.New("fixture offline")}
	s := NewCronScheduler(store, nil, "", nil)
	s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) {
		return client, func(string) agent.Agent { return ag }, true
	})
	s.executeJob(context.Background(), job)
	if got := probe.snapshot(); len(got) != 1 || got[0] != "喝水" {
		t.Fatalf("expected original reminder, not failure notice: %q", got)
	}
	if _, ok := store.Get(job.ID); ok {
		t.Fatal("completed one-shot reminder was not removed")
	}
}
