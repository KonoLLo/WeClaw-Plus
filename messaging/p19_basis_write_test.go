package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

type p19Chatter struct {
	reply   string
	prompts []string
}

func (c *p19Chatter) ChatClean(_ context.Context, prompt string) (string, error) {
	c.prompts = append(c.prompts, prompt)
	return c.reply, nil
}

// P1-9 写入侧：实时学习提示词必须给出第四档 assistant_only，且不能再写
// “event 一律 behavior”；关系类事实仍按用户已定口径永久保留。
func TestP19MemoryLearnPromptCarriesAssistantOnlyBasis(t *testing.T) {
	prompt := buildMemoryLearnPrompt(nil, []string{"用户说嗯"})
	for _, want := range []string{
		"assistant_only",
		"只保留 3 天",
		"关系类事实",
		"接受性回应",
		"用户没说过的事不得写成",
		"用户自己的行为或事件",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("实时学习提示词缺少 %q：%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "event 一律 behavior") {
		t.Fatalf("实时学习提示词仍写死 event 一律 behavior：%s", prompt)
	}
}

// P1-9 解析侧：四档 basis 原样透传，未知值仍回落到历史默认 explicit。
func TestP19ParseMemoryLearnKeepsFourBasisValues(t *testing.T) {
	raw := `{"memories":[
		{"text":"用户喜欢喝美式","category":"profile","basis":"explicit"},
		{"text":"用户今天去爬山了","category":"note","layer":"event","basis":"behavior"},
		{"text":"用户最近可能压力大","category":"note","basis":"inferred"},
		{"text":"她给用户留了饭团","category":"note","layer":"event","basis":"assistant_only"},
		{"text":"用户周末常去图书馆","category":"profile","basis":"bogus"}
	]}`
	facts, err := parseMemoryLearnOutput(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 5 {
		t.Fatalf("facts=%d, want 5（%+v）", len(facts), facts)
	}
	want := []string{"explicit", "behavior", "inferred", memoryAssistantOnlyBasis, "explicit"}
	for i, basis := range want {
		if facts[i].Basis != basis {
			t.Fatalf("facts[%d].Basis=%q, want %q（%+v）", i, facts[i].Basis, basis, facts[i])
		}
	}
}

// P1-9 实时学习路径：模型给出 assistant_only 时必须入库并保留该 basis。
func TestP19LiveLearnWritesAssistantOnlyBasis(t *testing.T) {
	memory := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	h := &Handler{memoryStore: memory, memoryLearn: newMemoryLearner()}
	chatter := &p19Chatter{reply: `{"memories":[{"text":"她给用户留了饭团","category":"note","layer":"event","basis":"assistant_only"}]}`}

	h.runMemoryLearning(scopedU1, []string{"用户说嗯"}, chatter)

	entries := memory.List(scopedU1)
	if len(entries) != 1 {
		t.Fatalf("实时学习未写入 assistant_only：%+v", entries)
	}
	if entries[0].Basis != memoryAssistantOnlyBasis {
		t.Fatalf("实时学习 basis=%q, want %q", entries[0].Basis, memoryAssistantOnlyBasis)
	}
}

// P1-9 复盘路径：同一条 assistant_only 规则必须真正落到复盘写入。
func TestP19ReflectionWritesAssistantOnlyBasis(t *testing.T) {
	m, db, userID, _ := newReflectionTestManager(t,
		`{"memories":[{"text":"她给用户留了饭团","category":"note","layer":"event","basis":"assistant_only"}]}`, nil)
	now := time.Now().In(time.Local)
	if err := db.AppendArchive(1, userID, "user", "今天好累", "", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	window := reflectionWindow{
		kind: "day", key: now.Format("2006-01-02"),
		start: now.Add(-2 * time.Hour), end: now.Add(time.Hour), dueAt: now.Add(-time.Hour),
	}
	m.executeAt(store.ArchiveUser{AccountID: 1, UserID: userID}, window, now)

	entries := m.memory.List(userID)
	if len(entries) != 1 {
		t.Fatalf("复盘未写入 assistant_only：%+v", entries)
	}
	if entries[0].Basis != memoryAssistantOnlyBasis {
		t.Fatalf("复盘 basis=%q, want %q", entries[0].Basis, memoryAssistantOnlyBasis)
	}
}
