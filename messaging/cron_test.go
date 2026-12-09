package messaging

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCronStore_AddListDelete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.json")
	store := NewCronStore(path)

	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if len(store.List()) != 0 {
		t.Fatal("expected empty store")
	}

	job := CronJob{Name: "test", Enabled: true, Schedule: "every:5m", Message: "hello", UserID: "u", BotID: "b"}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}

	jobs := store.List()
	if len(jobs) != 1 {
		t.Fatalf("expected 1 job, got %d", len(jobs))
	}
	if jobs[0].Name != "test" {
		t.Fatalf("expected name 'test', got %q", jobs[0].Name)
	}
	if jobs[0].ID == "" {
		t.Fatal("expected auto-generated ID")
	}

	// Verify persistence
	store2 := NewCronStore(path)
	if err := store2.Load(); err != nil {
		t.Fatal(err)
	}
	if len(store2.List()) != 1 {
		t.Fatal("expected 1 job after reload")
	}

	// Delete
	if err := store.DeleteOwned(jobs[0].ID, "u", "b"); err != nil {
		t.Fatal(err)
	}
	if len(store.List()) != 0 {
		t.Fatal("expected 0 jobs after delete")
	}
}

func TestCronStore_EnableDisable(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	_ = store.Load()

	job := CronJob{Name: "toggle", Enabled: true, Schedule: "every:1h", Message: "test"}
	_ = store.Add(job)
	id := store.List()[0].ID

	_ = store.SetEnabled(id, false)
	j, ok := store.Get(id)
	if !ok {
		t.Fatal("job not found")
	}
	if j.Enabled {
		t.Fatal("expected disabled")
	}

	_ = store.SetEnabled(id, true)
	j, _ = store.Get(id)
	if !j.Enabled {
		t.Fatal("expected enabled")
	}
}

func TestCronStore_DeleteNotFound(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	_ = store.Load()

	if err := store.DeleteOwned("nonexistent", "u", "b"); err == nil {
		t.Fatal("expected error for nonexistent ID")
	}
}

func TestCronStore_FileNotExist(t *testing.T) {
	store := NewCronStore("/tmp/weclaw-test-nonexistent/jobs.json")
	if err := store.Load(); err != nil {
		t.Fatalf("Load should succeed for missing file, got: %v", err)
	}
	if len(store.List()) != 0 {
		t.Fatal("expected empty list")
	}
}

func TestComputeNextRun_Every(t *testing.T) {
	s := NewCronScheduler(nil, nil, "", nil)
	now := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)

	next, err := s.ComputeNextRun("every:5m", now)
	if err != nil {
		t.Fatal(err)
	}
	expected := now.Add(5 * time.Minute)
	if !next.Equal(expected) {
		t.Fatalf("expected %v, got %v", expected, next)
	}
}

func TestComputeNextRun_At(t *testing.T) {
	s := NewCronScheduler(nil, nil, "", nil)
	now := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)

	next, err := s.ComputeNextRun("at:2026-04-01T10:00:00Z", now)
	if err != nil {
		t.Fatal(err)
	}
	expected := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	if !next.Equal(expected) {
		t.Fatalf("expected %v, got %v", expected, next)
	}

	// Past time should error
	_, err = s.ComputeNextRun("at:2020-01-01T00:00:00Z", now)
	if err == nil {
		t.Fatal("expected error for past time")
	}
}

func TestComputeNextRun_CronExpr(t *testing.T) {
	s := NewCronScheduler(nil, nil, "", nil)
	now := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)

	next, err := s.ComputeNextRun("*/30 * * * *", now)
	if err != nil {
		t.Fatal(err)
	}
	expected := time.Date(2026, 4, 1, 9, 30, 0, 0, time.UTC)
	if !next.Equal(expected) {
		t.Fatalf("expected %v, got %v", expected, next)
	}
}

func TestComputeNextRun_Invalid(t *testing.T) {
	s := NewCronScheduler(nil, nil, "", nil)
	now := time.Now()

	tests := []string{"bad", "every:-1m", "at:not-a-date", "every:0s", "every:30s"}
	for _, sched := range tests {
		_, err := s.ComputeNextRun(sched, now)
		if err == nil {
			t.Errorf("expected error for schedule %q", sched)
		}
	}
}

func TestParseCronAddArgs(t *testing.T) {
	tests := []struct {
		input   string
		name    string
		sched   string
		msg     string
		wantErr bool
	}{
		{
			input: `/cron add "standup" every:24h "summarize yesterday"`,
			name:  "standup", sched: "every:24h", msg: "summarize yesterday",
		},
		{
			input: `/cron add "check" */30 * * * * "check emails"`,
			name:  "check", sched: "*/30 * * * *", msg: "check emails",
		},
		{
			input:   `/cron add missing quotes`,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		name, sched, msg, err := parseCronAddArgs(tt.input)
		if tt.wantErr {
			if err == nil {
				t.Errorf("parseCronAddArgs(%q): expected error", tt.input)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseCronAddArgs(%q): %v", tt.input, err)
			continue
		}
		if name != tt.name || sched != tt.sched || msg != tt.msg {
			t.Errorf("parseCronAddArgs(%q) = (%q,%q,%q), want (%q,%q,%q)", tt.input, name, sched, msg, tt.name, tt.sched, tt.msg)
		}
	}
}

func TestHandleCronCommand_List_Empty(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	_ = store.Load()

	reply := HandleCronCommand(store, "/cron list", "user1", "bot-1")
	if reply != "还没有配置任何定时任务。" {
		t.Fatalf("unexpected reply: %q", reply)
	}
}

func TestHandleCronCommand_AddAndList(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	_ = store.Load()

	reply := HandleCronCommand(store, `/cron add "test" every:1h "hello world"`, "user1", "bot-1")
	if !strings.Contains(reply, "已添加") {
		t.Fatalf("expected 'added' in reply: %q", reply)
	}

	// Verify userID was recorded on the job
	jobs := store.List()
	if len(jobs) != 1 || jobs[0].UserID != "user1" {
		t.Fatalf("expected UserID 'user1', got %q", jobs[0].UserID)
	}

	reply = HandleCronCommand(store, "/cron list", "user1", "bot-1")
	if !strings.Contains(reply, "test") {
		t.Fatalf("expected 'test' in list: %q", reply)
	}
}

func TestHandleCronCommand_DeleteEnableDisable(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	_ = store.Load()

	HandleCronCommand(store, `/cron add "test" every:1h "hello"`, "user1", "bot-1")
	id := store.List()[0].ID

	reply := HandleCronCommand(store, "/cron disable "+id, "user1", "bot-1")
	if !strings.Contains(reply, "已停用") {
		t.Fatalf("unexpected: %q", reply)
	}

	reply = HandleCronCommand(store, "/cron enable "+id, "user1", "bot-1")
	if !strings.Contains(reply, "已启用") {
		t.Fatalf("unexpected: %q", reply)
	}

	reply = HandleCronCommand(store, "/cron delete "+id, "user1", "bot-1")
	if !strings.Contains(reply, "已删除") {
		t.Fatalf("unexpected: %q", reply)
	}
}

func TestHandleCronCommand_Usage(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	_ = store.Load()

	reply := HandleCronCommand(store, "/cron", "user1", "bot-1")
	if !strings.Contains(reply, "用法") {
		t.Fatalf("expected usage: %q", reply)
	}
}

func TestHandleCronCommand_AccountIsolation(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	HandleCronCommand(store, `/cron add "first" every:1h "one"`, "user1", "bot-1")
	HandleCronCommand(store, `/cron add "second" every:1h "two"`, "user2", "bot-2")
	first := store.ListOwned("user1", "bot-1")[0]

	if got := HandleCronCommand(store, "/cron list", "user1", "bot-1"); strings.Contains(got, "second") || !strings.Contains(got, "first") {
		t.Fatalf("list leaked another account's job: %q", got)
	}
	if got := HandleCronCommand(store, "/cron list", "user1", "bot-2"); strings.Contains(got, "first") || strings.Contains(got, "second") {
		t.Fatalf("same user on another bot leaked jobs: %q", got)
	}
	if got := HandleCronCommand(store, "/cron disable "+first.ID, "user2", "bot-2"); !strings.Contains(got, "出错了") {
		t.Fatalf("non-owner disable = %q", got)
	}
	if got := HandleCronCommand(store, "/cron delete "+first.ID, "user2", "bot-2"); !strings.Contains(got, "出错了") {
		t.Fatalf("non-owner delete = %q", got)
	}
	if job, ok := store.Get(first.ID); !ok || !job.Enabled {
		t.Fatal("non-owner mutated the job")
	}
	if got := HandleCronCommand(store, "/cron list", "", ""); got != "还没有配置任何定时任务。" {
		t.Fatalf("empty scope should fail closed: %q", got)
	}
}

func TestCronStore_FileFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.json")
	store := NewCronStore(path)
	_ = store.Load()

	_ = store.Add(CronJob{Name: "a", Enabled: true, Schedule: "every:1h", Message: "test"})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"version": 1`) {
		t.Fatalf("file should contain version: %s", string(data))
	}
}

func TestCronStore_UpdateState(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	_ = store.Load()

	_ = store.Add(CronJob{Name: "stateful", Enabled: true, Schedule: "every:1h", Message: "test"})
	id := store.List()[0].ID

	now := time.Now()
	store.UpdateState(id, JobState{
		LastRunAt:  now,
		LastStatus: "ok",
		RunCount:   1,
	})

	j, ok := store.Get(id)
	if !ok {
		t.Fatal("job not found")
	}
	if j.State.RunCount != 1 {
		t.Fatalf("expected RunCount=1, got %d", j.State.RunCount)
	}
	if j.State.LastStatus != "ok" {
		t.Fatalf("expected LastStatus=ok, got %q", j.State.LastStatus)
	}
}

func TestCronStoreEnforcesJobQuotas(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	for i := 0; i < maxCronJobsPerOwner; i++ {
		store.jobs = append(store.jobs, CronJob{ID: fmt.Sprintf("owner-%d", i), UserID: "u", BotID: "b"})
	}
	if err := store.Add(CronJob{UserID: "u", BotID: "b"}); err == nil {
		t.Fatal("owner quota was not enforced")
	}
	store.jobs = nil
	for i := 0; i < maxCronJobsGlobal; i++ {
		store.jobs = append(store.jobs, CronJob{ID: fmt.Sprintf("global-%d", i), UserID: fmt.Sprintf("u%d", i)})
	}
	if err := store.Add(CronJob{UserID: "other"}); err == nil {
		t.Fatal("global quota was not enforced")
	}
}

func TestCronStoreMutationFailureRollsBackMemory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.json")
	store := NewCronStore(path)
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(CronJob{ID: "keep", UserID: "u", BotID: "b", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	store.path = dir
	if err := store.Add(CronJob{ID: "ghost"}); err == nil {
		t.Fatal("add should fail when persistence fails")
	}
	if err := store.DeleteOwned("keep", "u", "b"); err == nil {
		t.Fatal("delete should fail when persistence fails")
	}
	if err := store.SetEnabled("keep", false); err == nil {
		t.Fatal("set-enabled should fail when persistence fails")
	}
	if err := store.DeleteOwned("keep", "u", "b"); err == nil {
		t.Fatal("owned delete should fail when persistence fails")
	}
	if err := store.SetEnabledOwned("keep", "u", "b", false); err == nil {
		t.Fatal("owned set-enabled should fail when persistence fails")
	}
	jobs := store.List()
	if len(jobs) != 1 || jobs[0].ID != "keep" || !jobs[0].Enabled {
		t.Fatalf("failed writes changed memory: %+v", jobs)
	}
	reloaded := NewCronStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	if jobs := reloaded.List(); len(jobs) != 1 || jobs[0].ID != "keep" || !jobs[0].Enabled {
		t.Fatalf("failed writes changed disk: %+v", jobs)
	}
}

func TestCronPendingExecutionSurvivesRestartAndDuplicateTick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	store := NewCronStore(path)
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	scheduledAt := time.Now().Add(-time.Minute)
	if err := store.Add(CronJob{
		ID: "restart", Name: "restart", Enabled: true, Schedule: "every:1h",
		Message: "hello", Direct: true, UserID: "user",
		State: JobState{NextRunAt: scheduledAt},
	}); err != nil {
		t.Fatal(err)
	}

	s := NewCronScheduler(store, nil, "", nil)
	s.workers = make(chan CronJob, cronWorkerCount)
	s.tick(context.Background())
	first, ok := store.Get("restart")
	if !ok || first.State.PendingExecution == nil {
		t.Fatalf("pending execution was not persisted: %+v", first)
	}
	wantID := cronExecutionID("restart", scheduledAt)
	if first.State.PendingExecution.ID != wantID {
		t.Fatalf("execution ID = %q, want %q", first.State.PendingExecution.ID, wantID)
	}
	if !first.State.NextRunAt.After(scheduledAt) {
		t.Fatal("NextRunAt was not advanced with the ledger entry")
	}

	// The same due tick must not enqueue a second execution.
	s.tick(context.Background())
	if got := len(s.workers); got != 1 {
		t.Fatalf("duplicate tick queued %d executions, want 1", got)
	}

	// Simulate a process restart: only the JSON ledger and schedule survive.
	reloaded := NewCronStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	restarted := NewCronScheduler(reloaded, nil, "", nil)
	restarted.workers = make(chan CronJob, cronWorkerCount)
	restarted.recoverPending(context.Background())
	restarted.recoverPending(context.Background())
	if got := len(restarted.workers); got != 1 {
		t.Fatalf("restart recovery queued %d executions, want 1", got)
	}
	recovered := <-restarted.workers
	if recovered.State.PendingExecution == nil || recovered.State.PendingExecution.ID != wantID {
		t.Fatalf("recovered wrong execution: %+v", recovered.State)
	}

	// Finish the recovered execution and verify the ledger is durable too.
	restarted.executeJob(context.Background(), recovered)
	finishedStore := NewCronStore(path)
	if err := finishedStore.Load(); err != nil {
		t.Fatal(err)
	}
	finished, _ := finishedStore.Get("restart")
	if finished.State.PendingExecution != nil || finished.State.RunCount != 1 || finished.State.LastExecutionID != wantID {
		t.Fatalf("recovered execution was not accounted for: %+v", finished.State)
	}
}

func TestCronLateResultCannotOverwriteNewExecution(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(CronJob{
		ID: "late", Name: "late", Enabled: true, Schedule: "every:1h", Message: "hello",
		State: JobState{NextRunAt: time.Now().Add(-time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	s.workers = make(chan CronJob, cronWorkerCount)
	s.tick(context.Background())
	oldJob := <-s.workers
	oldID := oldJob.State.PendingExecution.ID
	s.running.Delete(oldJob.ID)
	s.recordResult(oldJob, "ok", "")

	latest, _ := store.Get(oldJob.ID)
	state := latest.State
	state.PendingExecution = nil
	state.NextRunAt = time.Now().Add(-time.Minute)
	if err := store.UpdateState(oldJob.ID, state); err != nil {
		t.Fatal(err)
	}
	s.tick(context.Background())
	newJob := <-s.workers
	newID := newJob.State.PendingExecution.ID
	if newID == oldID {
		t.Fatal("new execution reused the old execution ID")
	}

	s.recordResult(oldJob, "error", "late failure")
	got, _ := store.Get(oldJob.ID)
	if got.State.PendingExecution == nil || got.State.PendingExecution.ID != newID {
		t.Fatalf("late result replaced the new pending execution: %+v", got.State)
	}
	if got.State.RunCount != 1 || got.State.LastStatus != "ok" || got.State.ErrorCount != 0 {
		t.Fatalf("late result overwrote accounting: %+v", got.State)
	}

	s.recordResult(newJob, "ok", "")
	got, _ = store.Get(oldJob.ID)
	if got.State.PendingExecution != nil || got.State.RunCount != 2 || got.State.LastExecutionID != newID {
		t.Fatalf("new result was not accounted for: %+v", got.State)
	}
}

func TestCronRetryWaitsUntilRetryAfter(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	scheduledAt := time.Now().Add(-time.Minute)
	if err := store.Add(CronJob{ID: "retry", Enabled: true, Schedule: "every:1h", State: JobState{NextRunAt: scheduledAt}}); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	s.workers = make(chan CronJob, cronWorkerCount)
	s.tick(context.Background())
	job := <-s.workers
	s.running.Delete(job.ID)
	retryAt := time.Now().Add(time.Hour)
	if err := store.RetryExecution(job.ID, job.State.PendingExecution.ID, retryAt, "测试重试"); err != nil {
		t.Fatal(err)
	}
	s.tick(context.Background())
	if got := len(s.workers); got != 0 {
		t.Fatalf("retry dispatched before RetryAfter: %d", got)
	}
	latest, _ := store.Get(job.ID)
	latest.State.PendingExecution.RetryAfter = time.Now().Add(-time.Second)
	if err := store.UpdateState(job.ID, latest.State); err != nil {
		t.Fatal(err)
	}
	s.tick(context.Background())
	if got := len(s.workers); got != 1 {
		t.Fatalf("due retry dispatched %d executions, want 1", got)
	}
}

func TestCronTickDoesNotDispatchWhenLedgerSaveFails(t *testing.T) {
	dir := t.TempDir()
	store := NewCronStore(filepath.Join(dir, "jobs.json"))
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(CronJob{
		ID: "unsaved", Name: "unsaved", Enabled: true, Schedule: "every:1h",
		State: JobState{NextRunAt: time.Now().Add(-time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	// Writing over a directory fails, simulating an unavailable ledger.
	store.path = dir
	s := NewCronScheduler(store, nil, "", nil)
	s.workers = make(chan CronJob, cronWorkerCount)
	s.tick(context.Background())
	if got := len(s.workers); got != 0 {
		t.Fatalf("dispatched %d executions without a durable ledger", got)
	}
	got, _ := store.Get("unsaved")
	if got.State.PendingExecution != nil {
		t.Fatalf("failed save left an in-memory pending execution: %+v", got.State)
	}
	if _, running := s.running.Load("unsaved"); running {
		t.Fatal("failed claim left the job marked running")
	}
}

func TestCronStoreLoadsLegacyJobWithoutLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	legacy := `{"version":1,"jobs":[{"id":"legacy","name":"legacy","enabled":true,"schedule":"every:1h","message":"hi","state":{"next_run_at":"2026-01-01T00:00:00Z","run_count":2}}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewCronStore(path)
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	job, ok := store.Get("legacy")
	if !ok || job.State.PendingExecution != nil || job.State.LastExecutionID != "" || job.State.RunCount != 2 {
		t.Fatalf("legacy state was not preserved: %+v", job.State)
	}
}

func TestOneShotJobDeletedAfterSuccess(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{
		ID: "one-shot", Name: "提醒：喝水", Enabled: true,
		Schedule: "at:2026-11-30T22:38:36", Message: "喝水", UserID: "u", BotID: "b",
		State: JobState{
			NextRunAt:        time.Now().Add(-time.Minute),
			DeleteAfter:      true,
			PendingExecution: &CronExecution{ID: "e1"},
		},
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	s.recordResult(job, "ok", "")
	if _, ok := store.Get("one-shot"); ok {
		t.Fatal("one-shot job should be removed after a successful run")
	}
}

func TestRecurringJobKeptAfterSuccess(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{
		ID: "daily", Name: "日报", Enabled: true,
		Schedule: "0 17 * * *", Message: "写日报", UserID: "u", BotID: "b",
		State: JobState{
			NextRunAt:        time.Now().Add(-time.Minute),
			PendingExecution: &CronExecution{ID: "e2"},
		},
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	s.recordResult(job, "ok", "")
	got, ok := store.Get("daily")
	if !ok {
		t.Fatal("recurring job must stay in the list")
	}
	if got.State.NextRunAt.IsZero() {
		t.Fatal("recurring job should get a next run time")
	}
}

// F2：重试必须有限次、每次失败都落账（Attempts/ErrorCount/LastError），
// 到顶后转终态 error 并停止每 30 秒永久刷。
func TestCronRetryIsBoundedAndRecorded(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	job := CronJob{
		ID: "bounded", Name: "提醒：喝水", Enabled: true, Schedule: "every:1h",
		Message: "喝水", UserID: "u", BotID: "missing-bot", Direct: true,
		State: JobState{
			NextRunAt:        time.Now().Add(-time.Minute),
			PendingExecution: &CronExecution{ID: "e1", ScheduledAt: time.Now()},
		},
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	for i := 0; i < cronMaxRetryAttempts; i++ {
		cur, ok := store.Get("bounded")
		if !ok {
			t.Fatal("job disappeared during retry")
		}
		s.executeJob(context.Background(), cur)
	}
	cur, _ := store.Get("bounded")
	if cur.State.PendingExecution == nil || cur.State.PendingExecution.Attempts != cronMaxRetryAttempts {
		t.Fatalf("attempts=%+v, want %d", cur.State.PendingExecution, cronMaxRetryAttempts)
	}
	if cur.State.ErrorCount != cronMaxRetryAttempts || cur.State.LastStatus != "error" || cur.State.LastError == "" {
		t.Fatalf("重试期间未落账：%+v", cur.State)
	}
	s.executeJob(context.Background(), cur)
	final, _ := store.Get("bounded")
	if final.State.PendingExecution != nil {
		t.Fatalf("到顶后仍保留待重试：%+v", final.State.PendingExecution)
	}
	if final.State.LastStatus != "error" || final.State.LastError == "" {
		t.Fatalf("到顶后未转终态错误：%+v", final.State)
	}
}
