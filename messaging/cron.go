package messaging

import (
	"context"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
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
	// Reminders should prioritize timely delivery over personalized wording.
	cronReminderGenerationTimeout = 10 * time.Second
	// 失败重试上限：到顶后落终态错误并停止重试，避免每 30 秒永久刷。
	cronMaxRetryAttempts = 3
	cronWorkerCount      = 4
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
		safego.SafeGo("cron:Start", func() {
			for job := range s.workers {
				s.executeJob(ctx, job)
				s.running.Delete(job.ID)
			}
		})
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
	safego.Run1("cron:dispatch", job, func(j CronJob) {
		defer s.running.Delete(j.ID)
		s.executeJob(ctx, j)
	})
}

// recoverPending requeues durable executions without advancing their schedule.
func (s *CronScheduler) recoverPending(ctx context.Context) {
	now := time.Now()
	for _, job := range s.store.List() {
		pending := job.State.PendingExecution
		if !job.Enabled || pending == nil || pending.RetryAfter.After(now) {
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
	if job.Direct && ctx.Err() != nil {
		return
	}
	log.Printf("[cron] executing job %q (%s)", job.Name, job.ID)

	userID := job.UserID
	if userID == "" {
		userID = s.targetUser
	}
	client, getAgent, routed := s.route(job)
	if !routed {
		log.Printf("[cron] route unavailable for job %q (bot=%s), will retry", job.Name, job.BotID)
		s.retryExecution(ctx, job, nil, userID, fmt.Sprintf("路由不可用（bot=%s）", job.BotID))
		return
	}

	if job.Direct {
		s.executeReminderJob(ctx, job, userID, client, getAgent)
		return
	}

	if getAgent == nil {
		log.Printf("[cron] no agent factory for job %q, will retry", job.Name)
		s.retryExecution(ctx, job, client, userID, "没有可用的助手工厂")
		return
	}
	ag := getAgent(job.Agent)
	if ag == nil {
		log.Printf("[cron] no agent available for job %q, will retry", job.Name)
		// 有限次重试：一次性任务不因瞬时缺助手立刻丢，但也不能永久每 30 秒刷。
		s.retryExecution(ctx, job, client, userID, "没有可用的助手")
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

	// P1-54：模型输出必须先过唯一收口再出站，否则 <thought> 会原样发到用户微信。
	visible, thought, stripped := modelOutboundText(reply)
	if stripped {
		log.Printf("[cron] job %q stripped inner monologue (%d rune) before sending", job.Name, len([]rune(thought)))
	}
	// 剥完为空（模型只吐了独白）⇒ 不发。宁可静默也不外泄独白，也不编造文案。
	reply = visible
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
	if ctx.Err() != nil {
		// Service shutdown is not a failed attempt. Leave the durable execution
		// pending; a later startup can resume the reminder.
		return
	}
	if client == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(client.BotID()) == "" {
		log.Printf("[cron] reminder %q has no send target", job.Name)
		s.recordResult(job, "error", "没有可用的发送对象")
		return
	}
	message, err := s.reminderMessage(ctx, job, userID, text, getAgent)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Printf("[cron] reminder text generation failed for %q, will retry: %v", job.Name, err)
		s.retryExecution(ctx, job, client, userID, "提醒文案生成失败："+err.Error())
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
		// The queue owns eventual delivery. Do not report a send as successful
		// merely because its notification was durably accepted for later.
		s.recordResult(job, "queued", "")
		return
	}
	s.recordResult(job, "sent", "")
}

func (s *CronScheduler) reminderMessage(ctx context.Context, job CronJob, userID, text string, getAgent func(name string) agent.Agent) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	if text == "" || strings.TrimSpace(formatOutgoingText(text)) == "" {
		return "", fmt.Errorf("提醒缺少可发送的内容")
	}
	// The user's explicit reminder is the deterministic fallback. A missing
	// model is not a reason to delay it, but cancellation must still stop work.
	if getAgent == nil {
		log.Printf("[cron] reminder %q has no model factory; using original reminder", job.Name)
		return text, nil
	}
	ag := getAgent(job.Agent)
	if ag == nil {
		log.Printf("[cron] reminder %q model unavailable; using original reminder", job.Name)
		return text, nil
	}
	conversationID := s.scopedUser(job, userID)
	runCtx := ctx
	if conversationID != "" {
		runCtx = agent.WithQuotaUserID(ctx, conversationID)
	} else {
		conversationID = userID
	}
	// Cooperative deadline: don't leave a detached agent running if it ignores
	// cancellation, but allow context-aware agents to fall back promptly.
	runCtx, cancel := context.WithTimeout(runCtx, cronReminderGenerationTimeout)
	defer cancel()
	reply, err := ag.Chat(runCtx, conversationID, reminderChatPrompt(text))
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err == nil {
		err = runCtx.Err()
	}
	if err != nil {
		log.Printf("[cron] reminder %q model failed; using original reminder: %v", job.Name, err)
		return text, nil
	}
	if strings.TrimSpace(reply) == "" {
		log.Printf("[cron] reminder %q model returned empty output; using original reminder", job.Name)
		return text, nil
	}
	// P1-54：模型输出必须先过唯一收口再出站。
	visible, thought, stripped := modelOutboundText(reply)
	if stripped {
		log.Printf("[cron] reminder %q stripped inner monologue (%d rune) before sending", job.Name, len([]rune(thought)))
	}
	if strings.TrimSpace(formatOutgoingText(visible)) == "" {
		// 模型只吐了 <thought> 没有 <reply>：回退提醒原文，绝不发空消息、也绝不把提醒整个丢掉。
		log.Printf("[cron] reminder %q model returned inner monologue only, falling back to reminder text", job.Name)
		return text, nil
	}
	return visible, nil
}

func (s *CronScheduler) retryExecution(ctx context.Context, job CronJob, client *ilink.Client, userID, reason string) {
	if job.State.PendingExecution == nil {
		return
	}
	if job.State.PendingExecution.Attempts >= cronMaxRetryAttempts {
		log.Printf("[cron] job %q (%s) user=%s exhausted %d retries, recording failure: %s",
			job.Name, job.ID, userID, job.State.PendingExecution.Attempts, reason)
		s.recordResult(job, "error", reason)
		// 耗尽重试＝终态失败，必须让用户知道；否则提醒被静默吞掉
		//（现网 12-05 残留 6852dfea 即此形状）。提示是静态句：同一故障下模型多半也调不通。
		// 原始 reason 只进日志：上游错误里带 URL/状态码/内部标识，不能上用户屏幕。
		if job.Direct && client != nil && userID != "" {
			if err := SendTextReply(ctx, client, userID, reminderFailureNotice(job), "", ""); err != nil {
				log.Printf("[cron] failed to send failure notice for job %q (%s) user=%s: %v", job.Name, job.ID, userID, err)
			} else {
				log.Printf("[cron] failure notice sent for job %q (%s) user=%s", job.Name, job.ID, userID)
			}
		}
		return
	}
	if err := s.store.RetryExecution(job.ID, job.State.PendingExecution.ID, time.Now().Add(cronTickInterval), reason); err != nil {
		log.Printf("[cron] failed to persist retry for job %q (%s): %v", job.Name, job.State.PendingExecution.ID, err)
	}
}

// reminderFailureNotice 是重试耗尽后的唯一失败出口：只说人话（没送到＋原计划＋要不要现在补）。
// 原始错误（URL/状态码/内部标识）只进日志，绝不带进用户可见文案。
func reminderFailureNotice(job CronJob) string {
	content := strings.TrimSpace(job.Message)
	if content == "" {
		content = strings.TrimSpace(strings.TrimPrefix(job.Name, "提醒："))
	}
	return fmt.Sprintf("（唔，刚才这条提醒没送到）\n\n原本要提醒你的是：%s\n\n要我现在补上吗？", content)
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
	// 一次性任务的终态摘除在 FinishExecution 内与结果同一次落盘，避免二次写窗口。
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
