package messaging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestReminderReliabilityFallsBackOnModelFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		factory func(string) agent.Agent
	}{
		{"no factory", nil},
		{"no model", func(string) agent.Agent { return nil }},
		{"model error", func(string) agent.Agent { return &stubReminderAgent{err: errors.New("fixture offline")} }},
		{"empty output", func(string) agent.Agent { return &stubReminderAgent{reply: "  \n"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupNotificationQueueTest(t)
			client, probe := newOutboundClient(t)
			store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
			job := CronJob{ID: "reminder", Name: "提醒：喝水", Message: "喝水", Enabled: true, Schedule: "every:1h", Direct: true, UserID: "fixture-user", BotID: client.BotID(), State: JobState{PendingExecution: &CronExecution{ID: "fixture-execution"}}}
			if err := store.Add(job); err != nil {
				t.Fatal(err)
			}
			s := NewCronScheduler(store, nil, "", nil)
			s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) { return client, tc.factory, true })
			s.executeJob(context.Background(), job)
			if got := probe.snapshot(); len(got) != 1 || got[0] != "喝水" {
				t.Errorf("outbound = %q; want exactly original reminder", got)
			}
			got, _ := store.Get(job.ID)
			if got.State.LastStatus != "sent" || got.State.RunCount != 1 || got.State.PendingExecution != nil {
				t.Fatalf("incorrect final state: %+v", got.State)
			}
		})
	}
}

func TestReminderReliabilityQueueIsNotDeliverySuccess(t *testing.T) {
	path := setupNotificationQueueTest(t)
	client := newFailingOutboundClient(t)
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{ID: "reminder", Name: "提醒：喝水", Message: "喝水", Enabled: true, Schedule: "every:1h", Direct: true, UserID: "fixture-user", BotID: client.BotID(), State: JobState{PendingExecution: &CronExecution{ID: "fixture-execution"}}}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	factory := func(string) agent.Agent { return &stubReminderAgent{reply: "喝水"} }
	s := NewCronScheduler(store, nil, "", nil)
	s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) { return client, factory, true })
	s.executeJob(context.Background(), job)
	items := readNotificationQueueFixture(t, path)
	if len(items) != 1 || items[0].Text != "喝水" || items[0].Bot != job.BotID || items[0].To != job.UserID {
		t.Fatalf("queued = %+v", items)
	}
	got, _ := store.Get(job.ID)
	if got.State.LastStatus != "queued" || got.State.RunCount != 1 || got.State.PendingExecution != nil {
		t.Errorf("queue mislabeled: %+v", got.State)
	}
	if list := cronList(store, job.UserID, job.BotID); !strings.Contains(list, "待补发") {
		t.Errorf("queue state missing from list: %s", list)
	}
}

func TestReminderReliabilityRestartRespectsRetryDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	store := NewCronStore(path)
	job := CronJob{ID: "reminder", Enabled: true, Schedule: "every:1h", Direct: true, State: JobState{PendingExecution: &CronExecution{ID: "fixture-execution", RetryAfter: time.Now().Add(time.Hour)}}}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	reloaded := NewCronStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(reloaded, nil, "", nil)
	s.workers = make(chan CronJob, cronWorkerCount)
	s.recoverPending(context.Background())
	if got := len(s.workers); got != 0 {
		t.Fatalf("restart dispatched %d execution(s) before deadline", got)
	}
	if _, loaded := s.running.Load(job.ID); loaded {
		t.Fatal("future retry incorrectly marked running")
	}
	latest, _ := reloaded.Get(job.ID)
	state := latest.State
	state.PendingExecution.RetryAfter = time.Now().Add(-time.Second)
	if err := reloaded.UpdateState(job.ID, state); err != nil {
		t.Fatal(err)
	}
	s.recoverPending(context.Background())
	if got := len(s.workers); got != 1 {
		t.Fatalf("due retry dispatched %d execution(s), want 1", got)
	}
}

type cancelingReminderAgent struct {
	stubReminderAgent
	cancel context.CancelFunc
}

func (a *cancelingReminderAgent) Chat(context.Context, string, string) (string, error) {
	a.cancel()
	return "", context.Canceled
}

func TestReminderReliabilityCanceledGenerationLeavesPending(t *testing.T) {
	setupNotificationQueueTest(t)
	client, probe := newOutboundClient(t)
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{ID: "reminder", Name: "提醒：喝水", Message: "喝水", Enabled: true, Schedule: "every:1h", Direct: true, UserID: "fixture-user", BotID: client.BotID(), State: JobState{PendingExecution: &CronExecution{ID: "fixture-execution"}}}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	model := &cancelingReminderAgent{cancel: cancel}
	factory := func(string) agent.Agent { return model }
	s := NewCronScheduler(store, nil, "", nil)
	s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) { return client, factory, true })
	s.executeJob(ctx, job)
	if got := probe.snapshot(); len(got) != 0 {
		t.Fatalf("canceled reminder sent %q", got)
	}
	got, _ := store.Get(job.ID)
	if got.State.PendingExecution == nil || got.State.PendingExecution.Attempts != 0 || got.State.RunCount != 0 {
		t.Fatalf("shutdown burned a pending reminder: %+v", got.State)
	}
}

func TestReminderReliabilityQueueWriteFailureIsNotQueued(t *testing.T) {
	path := setupNotificationQueueTest(t)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	client := newFailingOutboundClient(t)
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{ID: "reminder", Name: "提醒：喝水", Message: "喝水", Enabled: true, Schedule: "every:1h", Direct: true, UserID: "fixture-user", BotID: client.BotID(), State: JobState{PendingExecution: &CronExecution{ID: "fixture-execution"}}}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) { return client, nil, true })
	s.executeJob(context.Background(), job)
	got, _ := store.Get(job.ID)
	if got.State.LastStatus != "error" || got.State.ErrorCount != 1 || got.State.PendingExecution != nil {
		t.Fatalf("rejected queue write mislabeled: %+v", got.State)
	}
}

func TestReminderReliabilityLegacyOKDoesNotClaimSent(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{ID: "legacy", Name: "提醒：喝水", Message: "喝水", Enabled: true, Direct: true, UserID: "fixture-user", BotID: "fixture-bot", State: JobState{LastStatus: "ok", LastRunAt: time.Now(), RunCount: 1}}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	list := cronList(store, job.UserID, job.BotID)
	if !strings.Contains(list, "未区分发送与入队") || strings.Contains(list, "已确认发送") {
		t.Fatalf("legacy record presented as confirmed delivery: %s", list)
	}
}

type deadlineReminderAgent struct {
	stubReminderAgent
	deadline time.Time
}

func (a *deadlineReminderAgent) Chat(ctx context.Context, _ string, _ string) (string, error) {
	a.deadline, _ = ctx.Deadline()
	return "", context.DeadlineExceeded
}

func TestReminderReliabilityModelHasCooperativeDeadline(t *testing.T) {
	model := &deadlineReminderAgent{}
	factory := func(string) agent.Agent { return model }
	s := NewCronScheduler(nil, nil, "", factory)
	started := time.Now()
	got, err := s.reminderMessage(context.Background(), CronJob{ID: "fixture"}, "fixture-user", "喝水", factory)
	if err != nil || got != "喝水" {
		t.Fatalf("timeout fallback=%q err=%v", got, err)
	}
	if model.deadline.IsZero() || model.deadline.Sub(started) > cronReminderGenerationTimeout+time.Second {
		t.Fatalf("model has no bounded reminder deadline: %s", model.deadline)
	}
}
