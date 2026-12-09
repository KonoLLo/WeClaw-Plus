package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type p38CaptureAgent struct {
	prompt string
}

func (a *p38CaptureAgent) Chat(_ context.Context, _ string, prompt string) (string, error) {
	a.prompt = prompt
	return "好", nil
}
func (a *p38CaptureAgent) ResetSession(context.Context, string) (string, error) { return "", nil }
func (a *p38CaptureAgent) Info() agent.AgentInfo                                { return agent.AgentInfo{Name: "p38"} }
func (a *p38CaptureAgent) SetCwd(string)                                        {}

// 件 38 针：快照段与记忆段必须真的进到本轮 user 串（不是“函数被调”）。
// 摘掉 handler.go 的 snapshot 前缀 ⇒ 快照字面量缺失；摘掉 memoryPromptFor 前缀 ⇒ 记忆字面量缺失。
func TestP38OutboundCarriesSnapshotAndMemory(t *testing.T) {
	h, db, userID := newIdentityHandler(t, &identityAgentStub{})
	ensureActiveTestAccount(t, db, 7)
	setPersonaFixture(h, "P38人设素材")
	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput:        "P38人设素材",
		BaseTags:        `{"base":"P38身份字面量","traits":["稳"]}`,
		EvolvedTraits:   "[]",
		WorldDict:       `{"race":"测试鲸","weakness":""}`,
		AbsoluteAnchors: `["不作假"]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}

	today := time.Now().Format("2006-01-02")
	if err := db.InsertZEvents(7, userID, []store.ZEvent{{
		Day: today, Title: "P38快照字面量", Kind: "life", Stage: "trigger", Weight: 2,
	}}); err != nil {
		t.Fatal(err)
	}

	mem := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	ensureActiveTestAccount(t, mem.db, 7)
	if _, err := mem.Add(userID, "P38记忆字面量"); err != nil {
		t.Fatal(err)
	}
	h.SetMemoryStore(mem)

	ag := &p38CaptureAgent{}
	if _, err, _ := h.chatWithAgent(context.Background(), ag, nil, ilink.WeixinMessage{FromUserID: "user"}, "还记得 P38 吗"); err != nil {
		t.Fatalf("chatWithAgent: %v", err)
	}
	if !strings.Contains(ag.prompt, "P38快照字面量") {
		t.Fatalf("快照段没进 user 串: %q", ag.prompt)
	}
	if !strings.Contains(ag.prompt, "P38记忆字面量") {
		t.Fatalf("记忆段没进 user 串: %q", ag.prompt)
	}
	snapAt := strings.Index(ag.prompt, "P38快照字面量")
	memAt := strings.Index(ag.prompt, "P38记忆字面量")
	if snapAt < 0 || memAt < 0 || snapAt > memAt {
		t.Fatalf("快照/记忆顺序变了: snap=%d mem=%d prompt=%q", snapAt, memAt, ag.prompt)
	}
}
