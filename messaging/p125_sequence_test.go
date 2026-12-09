package messaging

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

// P1-25 残留复现：按真实 tick 链跑「路由不可用」→ RetryExecution 递增 Attempts
// → 耗尽分支，确认一次性任务最终从 store 摘除（不是预置 Attempts=3 的一跳）。
func TestP125RouteUnavailableRetrySequenceRemovesOneShot(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{
		ID: "rm-seq", Name: "提醒：喝水", Enabled: true,
		Schedule: "at:2026-12-06T09:00:00", Message: "喝水", UserID: "u", BotID: "ghost", Direct: true,
		State: JobState{
			DeleteAfter:      true,
			NextRunAt:        time.Now().Add(-time.Minute),
			PendingExecution: &CronExecution{ID: "rm-seq@t0"},
		},
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	s.SetRouteResolver(func(string) (*ilink.Client, func(string) agent.Agent, bool) {
		return nil, nil, false
	})

	cur := job
	for round := 0; round < 8; round++ {
		s.executeJob(context.Background(), cur)
		got, ok := store.Get("rm-seq")
		if !ok {
			return // 已摘除：通过
		}
		if got.State.PendingExecution == nil {
			t.Fatalf("job 仍在但 pending 已被清空（终态未摘除）：%+v", got.State)
		}
		// 模拟下一次 tick：把重试时间拨到过去，再按 store 快照重派。
		state := got.State
		state.PendingExecution.RetryAfter = time.Now().Add(-time.Second)
		if err := store.UpdateState("rm-seq", state); err != nil {
			t.Fatal(err)
		}
		reloaded, ok := store.Get("rm-seq")
		if !ok {
			return
		}
		cur = reloaded
	}
	t.Fatalf("重试耗尽后一次性任务仍残留：%+v", cur.State)
}
