package messaging

import (
	"path/filepath"
	"sort"
	"testing"
)

// P1-55：取消提醒只剩 DeleteOwned 一个写入口（旧 CronStore.Delete 已删）。
// 针走命令入口 HandleCronCommand → cronDelete → DeleteOwned，断言全部打在
// 从磁盘重新读回来的 jobs.json 上，不看内存态。期望值全部是字面量。

func p155SeedStore(t *testing.T, path string, jobs ...CronJob) *CronStore {
	t.Helper()
	store := NewCronStore(path)
	if err := store.Load(); err != nil {
		t.Fatalf("load empty store: %v", err)
	}
	for _, job := range jobs {
		if err := store.Add(job); err != nil {
			t.Fatalf("seed job %s: %v", job.ID, err)
		}
	}
	return store
}

// p155IDsOnDisk 用一个全新的 store 重新读盘，只认落盘结果。
func p155IDsOnDisk(t *testing.T, path string) []string {
	t.Helper()
	reloaded := NewCronStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload store: %v", err)
	}
	ids := make([]string, 0, len(reloaded.List()))
	for _, job := range reloaded.List() {
		ids = append(ids, job.ID)
	}
	sort.Strings(ids)
	return ids
}

func p155EqualIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// 针 ①：本人取消自己的提醒 ⇒ 目标 id 落盘后消失，同 bot／同 user 的其它任务、
// 别的 bot、别的 user 的任务一条都不许少。
func TestP1_55_CancelReminderDeletesOnlyOwnedJobAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	store := p155SeedStore(t, path,
		CronJob{ID: "target", Name: "提醒：喝水", Enabled: true, Schedule: "every:5m", Message: "喝水", UserID: "user-1", BotID: "bot-1"},
		CronJob{ID: "sibling", Name: "提醒：站起", Enabled: true, Schedule: "every:30m", Message: "站起来走走", UserID: "user-1", BotID: "bot-1"},
		CronJob{ID: "other-bot", Name: "另一个号", Enabled: true, Schedule: "every:5m", Message: "别的号的任务", UserID: "user-1", BotID: "bot-2"},
		CronJob{ID: "other-user", Name: "另一个用户", Enabled: true, Schedule: "every:5m", Message: "别的用户任务", UserID: "user-2", BotID: "bot-1"},
	)

	reply := HandleCronCommand(store, "/cron delete target", "user-1", "bot-1")
	if reply != "已删除定时任务 target。" {
		t.Fatalf("取消提醒的回复不是预期字面量：%q", reply)
	}

	got := p155IDsOnDisk(t, path)
	want := []string{"other-bot", "other-user", "sibling"}
	if !p155EqualIDs(got, want) {
		t.Fatalf("落盘的任务集合不对：got=%v want=%v", got, want)
	}
}

// 针 ②：所有权边界——不是自己的任务、或者调用方没带所有权，一律拒删且落盘不变。
func TestP1_55_CancelReminderRefusesForeignOrUnownedJob(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	store := p155SeedStore(t, path,
		CronJob{ID: "mine", Name: "提醒：喝水", Enabled: true, Schedule: "every:5m", Message: "喝水", UserID: "user-1", BotID: "bot-1"},
		CronJob{ID: "other-bot", Name: "另一个号", Enabled: true, Schedule: "every:5m", Message: "别的号的任务", UserID: "user-1", BotID: "bot-2"},
		CronJob{ID: "other-user", Name: "另一个用户", Enabled: true, Schedule: "every:5m", Message: "别的用户任务", UserID: "user-2", BotID: "bot-1"},
	)

	if reply := HandleCronCommand(store, "/cron delete other-bot", "user-1", "bot-1"); reply != `出错了：找不到定时任务 "other-bot"` {
		t.Fatalf("删别的 bot 的任务没有被拒：%q", reply)
	}
	if reply := HandleCronCommand(store, "/cron delete other-user", "user-1", "bot-1"); reply != `出错了：找不到定时任务 "other-user"` {
		t.Fatalf("删别的 user 的任务没有被拒：%q", reply)
	}
	if reply := HandleCronCommand(store, "/cron delete mine", "", ""); reply != `出错了：找不到定时任务 "mine"` {
		t.Fatalf("不带所有权的删除没有被拒：%q", reply)
	}

	got := p155IDsOnDisk(t, path)
	want := []string{"mine", "other-bot", "other-user"}
	if !p155EqualIDs(got, want) {
		t.Fatalf("被拒的删除改动了落盘集合：got=%v want=%v", got, want)
	}
}
