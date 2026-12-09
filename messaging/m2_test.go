package messaging

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// M-2：当日 life_social_events 已有的同一句话，自动学习不得再写进 memory_entries；
// 其它事实照常入库（防止闸门误杀整批）。
func TestMemoryLearnSkipsDuplicateSocialEvent(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "m2-social.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem := openTestMemoryStore(t, filepath.Join(t.TempDir(), "m2-memory.db"))
	h := &Handler{memoryStore: mem, memoryLearn: newMemoryLearner(), usage: db}
	h.SetAccountID(1)
	today := time.Now().In(h.timeLocation()).Format("2006-01-02")
	if _, err := db.RecordLifeSocialEvent(1, scopedU1, today, "小鱼", "meet", "陪她去市集", "plan", time.Now()); err != nil {
		t.Fatal(err)
	}
	chatter := &fakeMemoryChatter{reply: `{"memories":[
		{"text":"陪她去市集","category":"social"},
		{"text":"用户喜欢简短回答","category":"profile"}
	]}`}
	h.runMemoryLearning(scopedU1, []string{"今天陪小鱼去市集了", "回答短一点"}, chatter)
	entries := mem.List(scopedU1)
	if len(entries) != 1 {
		t.Fatalf("want only the non-social fact, got %#v", entries)
	}
	if strings.Contains(entries[0].Text, "市集") {
		t.Fatalf("social duplicate leaked into memory: %#v", entries[0])
	}
	if !strings.Contains(entries[0].Text, "简短回答") {
		t.Fatalf("gate must not block unrelated facts: %#v", entries[0])
	}
}
