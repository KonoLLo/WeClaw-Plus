package messaging

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/robfig/cron/v3"
)

const (
	cronTickInterval = 30 * time.Second
	cronWorkerCount  = 4
)

// CronScheduler runs cron jobs on schedule.
type CronScheduler struct {
	store         *CronStore
	client        *ilink.Client
	targetUser    string // user ID to send cron results to
	getAgent      func(name string) agent.Agent
	resolveRoute  func(botID string) (*ilink.Client, func(name string) agent.Agent, bool)
	scopeResolver func(botID, rawUserID string) string
	cronParser    cron.Parser
	running       sync.Map // job ID -> struct{}, tracks in-flight jobs
	workers       chan CronJob
}

// NewCronScheduler creates a scheduler.
func NewCronScheduler(store *CronStore, client *ilink.Client, targetUser string, getAgent func(name string) agent.Agent) *CronScheduler {
	return &CronScheduler{
		store:      store,
		client:     client,
		targetUser: targetUser,
		getAgent:   getAgent,
		cronParser: cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow),
	}
}

// SetRouteResolver binds a job's bot account to that account's client and
// agent factory. Resolution happens at fire time because account runtimes may
// start after the scheduler.
func (s *CronScheduler) SetRouteResolver(resolve func(botID string) (*ilink.Client, func(name string) agent.Agent, bool)) {
	s.resolveRoute = resolve
}

// SetScopeResolver lets cron executions use the account-scoped user ID for the
// agent conversation and quota checks, while replies still go to the raw ID.
func (s *CronScheduler) SetScopeResolver(resolve func(botID, rawUserID string) string) {
	s.scopeResolver = resolve
}

func (s *CronScheduler) scopedUser(job CronJob, rawUserID string) string {
	if s.scopeResolver == nil || rawUserID == "" {
		return ""
	}
	return s.scopeResolver(job.BotID, rawUserID)
}

func (s *CronScheduler) route(job CronJob) (*ilink.Client, func(name string) agent.Agent, bool) {
	if job.BotID != "" {
		if s.resolveRoute == nil {
			return nil, nil, false
		}
		client, getAgent, ok := s.resolveRoute(job.BotID)
		if !ok || client == nil {
			return nil, nil, false
		}
		return client, getAgent, true
	}
	return s.client, s.getAgent, true
}

// Start runs the scheduler loop.
func (s *CronScheduler) Start(ctx context.Context) {
	log.Println("[cron] scheduler started")
	ticker := time.NewTicker(cronTickInterval)
	defer ticker.Stop()

	s.initNextRuns()
	s.workers = make(chan CronJob, cronWorkerCount)
	defer close(s.workers)
	for i := 0; i < cronWorkerCount; i++ {
		go func() {
			for job := range s.workers {
				s.executeJob(ctx, job)
				s.running.Delete(job.ID)
			}
		}()
	}

	// A pending ledger entry means the previous process may have crashed
	// before recording the result. Replay that exact execution once.
	s.recoverPending(ctx)

	for {
		select {
		case <-ctx.Done():
			log.Println("[cron] scheduler stopped")
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

func (s *CronScheduler) initNextRuns() {
	now := time.Now()
	for _, job := range s.store.List() {
		if !job.Enabled || !job.State.NextRunAt.IsZero() {
			continue
		}
		next, err := s.computeNextRun(job.Schedule, now)
		if err != nil {
			log.Printf("[cron] invalid schedule for job %q, disabling: %v", job.Name, err)
			_ = s.store.SetEnabled(job.ID, false)
			continue
		}
		state := job.State
		state.NextRunAt = next
		if err := s.store.UpdateState(job.ID, state); err != nil {
			log.Printf("[cron] failed to initialize next run for job %q: %v", job.Name, err)
		}
	}
}

func cronExecutionID(jobID string, scheduledAt time.Time) string {
	return fmt.Sprintf("%s@%s", jobID, scheduledAt.UTC().Format(time.RFC3339Nano))
}

func (s *CronScheduler) dispatch(ctx context.Context, job CronJob) {
	if s.workers != nil {
		select {
		case s.workers <- job:
		default:
			// Keep the pending ledger entry so a later tick can retry dispatch.
			s.running.Delete(job.ID)
			log.Printf("[cron] worker queue full for job %q; pending execution %s retained", job.Name, job.State.PendingExecution.ID)
		}
		return
	}
	go func(j CronJob) {
		defer s.running.Delete(j.ID)
		s.executeJob(ctx, j)
	}(job)
}

// recoverPending requeues durable executions without advancing their schedule.
func (s *CronScheduler) recoverPending(ctx context.Context) {
	for _, job := range s.store.List() {
		if !job.Enabled || job.State.PendingExecution == nil {
			continue
		}
		if _, loaded := s.running.LoadOrStore(job.ID, struct{}{}); loaded {
			continue
		}
		log.Printf("[cron] recovering pending execution %s for job %q", job.State.PendingExecution.ID, job.Name)
		s.dispatch(ctx, job)
	}
}

func (s *CronScheduler) tick(ctx context.Context) {
	now := time.Now()
	for _, job := range s.store.List() {
		if !job.Enabled {
			continue
		}
		if _, loaded := s.running.LoadOrStore(job.ID, struct{}{}); loaded {
			continue
		}
		if pending := job.State.PendingExecution; pending != nil {
			if pending.RetryAfter.After(now) {
				s.running.Delete(job.ID)
				continue
			}
			// Includes dispatch retries after a full worker queue.
			s.dispatch(ctx, job)
			continue
		}
		if job.State.NextRunAt.IsZero() || now.Before(job.State.NextRunAt) {
			s.running.Delete(job.ID)
			continue
		}

		scheduledAt := job.State.NextRunAt
		next, err := s.computeNextRun(job.Schedule, now)
		if err != nil {
			next = now.Add(cronTickInterval * 2)
		}
		execution := CronExecution{ID: cronExecutionID(job.ID, scheduledAt), ScheduledAt: scheduledAt}
		claimed, ok, err := s.store.ClaimExecution(job.ID, execution, next)
		if err != nil {
			s.running.Delete(job.ID)
			log.Printf("[cron] failed to persist execution for job %q: %v", job.Name, err)
			continue
		}
		if !ok {
			s.running.Delete(job.ID)
			continue
		}
		s.dispatch(ctx, claimed)
	}
}

func (s *CronScheduler) executeJob(ctx context.Context, job CronJob) {
	log.Printf("[cron] executing job %q (%s)", job.Name, job.ID)

	userID := job.UserID
	if userID == "" {
		userID = s.targetUser
	}
	client, getAgent, routed := s.route(job)
	if !routed {
		log.Printf("[cron] route unavailable for job %q (bot=%s), will retry", job.Name, job.BotID)
		s.retryExecution(job)
		return
	}

	if job.Direct {
		s.executeReminderJob(ctx, job, userID, client, getAgent)
		return
	}

	if getAgent == nil {
		log.Printf("[cron] no agent factory for job %q, will retry", job.Name)
		s.retryExecution(job)
		return
	}
	ag := getAgent(job.Agent)
	if ag == nil {
		log.Printf("[cron] no agent available for job %q, will retry", job.Name)
		// Reschedule for next tick instead of recording an error,
		// so one-shot (DeleteAfter) jobs are not permanently lost.
		s.retryExecution(job)
		return
	}

	scopedUserID := s.scopedUser(job, userID)
	conversationID := scopedUserID
	if conversationID == "" {
		conversationID = fmt.Sprintf("cron:%s", job.ID)
	}
	prompt := fmt.Sprintf("【定时任务：%s】\n%s", job.Name, job.Message)

	runCtx := ctx
	if scopedUserID != "" {
		runCtx = agent.WithQuotaUserID(ctx, scopedUserID)
	}
	reply, err := ag.Chat(runCtx, conversationID, prompt)
	if err != nil {
		log.Printf("[cron] agent error for job %q: %v", job.Name, err)
		s.recordResult(job, "error", err.Error())
		return
	}

	reply = strings.TrimSpace(reply)
	if reply != "" && client != nil && userID != "" {
		text := fmt.Sprintf("【定时任务：%s】%s", job.Name, reply)
		if err := SendTextReply(ctx, client, userID, text, "", ""); err != nil {
			log.Printf("[cron] failed to send reply for job %q: %v", job.Name, err)
			s.recordResult(job, "error", "发送失败："+err.Error())
			return
		}
	}

	s.recordResult(job, "ok", "")
}

// executeReminderJob triggers a chat-style reminder. If the agent is
// unavailable, a deterministic one-line message is used instead.
func (s *CronScheduler) executeReminderJob(ctx context.Context, job CronJob, userID string, client *ilink.Client, getAgent func(name string) agent.Agent) {
	text := strings.TrimSpace(job.Message)
	if text == "" {
		text = strings.TrimSpace(strings.TrimPrefix(job.Name, "提醒："))
	}
	if client == nil || userID == "" {
		log.Printf("[cron] reminder %q has no send target", job.Name)
		s.recordResult(job, "error", "没有可用的发送对象")
		return
	}
	message, err := s.reminderMessage(ctx, job, userID, text, getAgent)
	if err != nil {
		log.Printf("[cron] reminder text generation failed for %q, will retry: %v", job.Name, err)
		s.retryExecution(job)
		return
	}
	if err := SendTextReply(ctx, client, userID, message, "", ""); err != nil {
		log.Printf("[cron] failed to send reminder %q: %v", job.Name, err)
		if qerr := EnqueuePendingNotification(client.BotID(), userID, message); qerr != nil {
			log.Printf("[cron] failed to queue reminder %q: %v", job.Name, qerr)
			s.recordResult(job, "error", "发送失败："+err.Error())
			return
		}
		log.Printf("[cron] reminder %q queued for %s", job.Name, userID)
	}
	s.recordResult(job, "ok", "")
}

func (s *CronScheduler) reminderMessage(ctx context.Context, job CronJob, userID, text string, getAgent func(name string) agent.Agent) (string, error) {
	if getAgent == nil || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("提醒缺少可用模型或内容")
	}
	ag := getAgent(job.Agent)
	if ag == nil {
		return "", fmt.Errorf("提醒目标模型不可用")
	}
	conversationID := s.scopedUser(job, userID)
	runCtx := ctx
	if conversationID != "" {
		runCtx = agent.WithQuotaUserID(ctx, conversationID)
	} else {
		conversationID = userID
	}
	reply, err := ag.Chat(runCtx, conversationID, reminderChatPrompt(text))
	if err != nil {
		return "", fmt.Errorf("提醒文案生成失败：%w", err)
	}
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return "", fmt.Errorf("提醒文案生成结果为空")
	}
	return reply, nil
}

func (s *CronScheduler) retryExecution(job CronJob) {
	if job.State.PendingExecution == nil {
		return
	}
	if err := s.store.RetryExecution(job.ID, job.State.PendingExecution.ID, time.Now().Add(cronTickInterval)); err != nil {
		log.Printf("[cron] failed to persist retry for job %q (%s): %v", job.Name, job.State.PendingExecution.ID, err)
	}
}

func (s *CronScheduler) recordResult(job CronJob, status, errMsg string) {
	executionID := ""
	if job.State.PendingExecution != nil {
		executionID = job.State.PendingExecution.ID
	}
	next, err := s.computeNextRun(job.Schedule, time.Now())
	disable := job.State.DeleteAfter || err != nil
	if err != nil && !job.State.DeleteAfter {
		log.Printf("[cron] cannot compute next run for %q, disabling: %v", job.Name, err)
	}
	matched, err := s.store.FinishExecution(job.ID, executionID, status, errMsg, time.Now(), next, disable)
	if err != nil {
		log.Printf("[cron] failed to record result for job %q (%s): %v", job.Name, executionID, err)
		return
	}
	if !matched {
		log.Printf("[cron] ignored stale result for job %q (%s)", job.Name, executionID)
		return
	}
	// 一次性任务按设计应在成功后从列表移除，而不是留一个“已停用”的残影。
	if job.State.DeleteAfter && status == "ok" {
		if err := s.store.Delete(job.ID); err != nil {
			log.Printf("[cron] failed to delete one-shot job %q: %v", job.Name, err)
		}
	}
}

// computeNextRun calculates the next run time for a schedule string.
func (s *CronScheduler) computeNextRun(schedule string, after time.Time) (time.Time, error) {
	schedule = strings.TrimSpace(schedule)

	// One-shot: "at:2026-04-01T09:00:00"
	if strings.HasPrefix(schedule, "at:") {
		t, err := time.Parse(time.RFC3339, strings.TrimPrefix(schedule, "at:"))
		if err != nil {
			t, err = time.ParseInLocation("2006-01-02T15:04:05", strings.TrimPrefix(schedule, "at:"), time.Local)
			if err != nil {
				return time.Time{}, fmt.Errorf("指定的执行时间无效：%w", err)
			}
		}
		if t.Before(after) {
			return time.Time{}, fmt.Errorf("指定的时间 %s 已经过去了", t)
		}
		return t, nil
	}

	// Interval: "every:5m"
	if strings.HasPrefix(schedule, "every:") {
		d, err := time.ParseDuration(strings.TrimPrefix(schedule, "every:"))
		if err != nil {
			return time.Time{}, fmt.Errorf("循环间隔无效：%w", err)
		}
		if d < time.Minute {
			return time.Time{}, fmt.Errorf("循环间隔不能小于 1 分钟")
		}
		return after.Add(d), nil
	}

	// Cron expression
	sched, err := s.cronParser.Parse(schedule)
	if err != nil {
		return time.Time{}, fmt.Errorf("cron 表达式无效：%w", err)
	}
	return sched.Next(after), nil
}

// ComputeNextRun is exported for testing.
func (s *CronScheduler) ComputeNextRun(schedule string, after time.Time) (time.Time, error) {
	return s.computeNextRun(schedule, after)
}
