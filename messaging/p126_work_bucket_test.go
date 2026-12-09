package messaging

import (
	"path/filepath"
	"testing"
)

// P1-26：自然语提醒被接管后只写 cron job 和回执，不得进入记忆学习链，
// 更不得在 work 桶里落一条“提醒类事件”。字面量期望：1 个 job / 0 条记忆。
func TestP126ReminderPathDoesNotEnterWorkBucket(t *testing.T) {
	h := newReminderHandler(t)
	memory := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	ensureActiveTestAccount(t, memory.db, 7)
	h.SetMemoryStore(memory)
	client, probe := newOutboundClient(t)

	text := "记得提醒我明天9点交报告"
	if ok := h.handleReminderRequest(t.Context(), client, reminderUserMessage(text), text, ""); !ok {
		t.Fatal("自然语提醒没有被接管")
	}

	jobs := h.cronStore.List()
	if len(jobs) != 1 {
		t.Fatalf("提醒 job 数=%d, want 1（%+v）", len(jobs), jobs)
	}
	if jobs[0].Message != "交报告" {
		t.Fatalf("提醒内容=%q, want 交报告", jobs[0].Message)
	}

	entries := memory.List(h.dataUser("user"))
	if len(entries) != 0 {
		work := 0
		for _, entry := range entries {
			if entry.Category == memoryCategoryWork {
				work++
			}
		}
		t.Fatalf("提醒路径写入了记忆：total=%d work=%d（%+v）", len(entries), work, entries)
	}
	if texts := probe.snapshot(); len(texts) != 1 {
		t.Fatalf("提醒回执数=%d, want 1（%v）", len(texts), texts)
	}
}
