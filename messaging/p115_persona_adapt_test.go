package messaging

import (
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// P1-15：人设变更即重抽；未变更不重抽；失败保留旧派生；重抽不碰会话恢复标记。

func p115SeedOrigin(t *testing.T, db *store.DB, userID, raw, baseTags, world string) {
	t.Helper()
	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput:        raw,
		BaseTags:        baseTags,
		EvolvedTraits:   "[]",
		WorldDict:       world,
		AbsoluteAnchors: "[]",
	}, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestP115PersonaChangeReextractsToNewDerivative(t *testing.T) {
	const oldPersona = "她是一只温柔的海獭，喜欢收集贝壳。"
	const newPersona = "她是一条怕打雷的白鲸，说话很短，但会记住约定。"
	stub := &identityAgentStub{extractReply: `{"base":"白鲸","traits":["说话很短"],"race":"白鲸","anchors":[]}`}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, oldPersona)
	p115SeedOrigin(t, db, userID, oldPersona, `{"base":"海獭","traits":["温柔"]}`, `{"race":"海獭"}`)

	setPersonaFixture(h, newPersona)
	h.ensureOriginFromPersona(userID)

	waitForOriginCondition(t, 3*time.Second, func() bool {
		origin, ok, _ := db.GetAgentOrigin(7, userID)
		return ok && strings.TrimSpace(origin.RawInput) == newPersona
	})
	origin, ok, err := db.GetAgentOrigin(7, userID)
	if err != nil || !ok {
		t.Fatalf("重抽后 origin 读不到: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(origin.BaseTags, `"base":"白鲸"`) {
		t.Fatalf("新派生物没有反映新人设: %q", origin.BaseTags)
	}
	text, source := h.identityForUser(userID)
	if source != identitySourceOrigin {
		t.Fatalf("身份来源 = %q, want %q", source, identitySourceOrigin)
	}
	if !strings.Contains(text, "白鲸") || strings.Contains(text, "海獭") {
		t.Fatalf("system 身份段没换成新派生物: %q", text)
	}
	if got := stub.calls(); got != 1 {
		t.Fatalf("persona 变更后的提炼次数 = %d, want 1", got)
	}
}

func TestP115UnchangedPersonaSkipsReextract(t *testing.T) {
	persona := "她是一只高冷的鲸鱼娘，嘴硬心软，怕缺水。"
	stub := &identityAgentStub{extractReply: `{"base":"高冷"}`}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, persona)
	p115SeedOrigin(t, db, userID, persona, `{"base":"高冷","traits":["嘴硬心软"]}`, `{"race":"鲸鱼娘"}`)

	before, _, err := db.GetAgentOrigin(7, userID)
	if err != nil {
		t.Fatal(err)
	}
	h.ensureOriginFromPersona(userID)
	time.Sleep(150 * time.Millisecond)

	if got := stub.calls(); got != 0 {
		t.Fatalf("persona 未变却重抽: calls=%d", got)
	}
	after, _, err := db.GetAgentOrigin(7, userID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Version != before.Version {
		t.Fatalf("persona 未变却写了 origin: version %d -> %d", before.Version, after.Version)
	}
}

func TestP115ReextractFailureKeepsOldDerivative(t *testing.T) {
	const oldPersona = "她是一只温柔的海獭，喜欢收集贝壳。"
	const newPersona = "她是一条怕打雷的白鲸，说话很短，但会记住约定。"
	stub := &identityAgentStub{extractFail: true}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, oldPersona)
	p115SeedOrigin(t, db, userID, oldPersona, `{"base":"海獭","traits":["温柔"]}`, `{"race":"海獭"}`)
	before, _, err := db.GetAgentOrigin(7, userID)
	if err != nil {
		t.Fatal(err)
	}

	setPersonaFixture(h, newPersona)
	h.ensureOriginFromPersona(userID)
	waitForOriginCondition(t, 2*time.Second, func() bool { return stub.calls() >= 1 })
	time.Sleep(50 * time.Millisecond)

	after, ok, err := db.GetAgentOrigin(7, userID)
	if err != nil || !ok {
		t.Fatalf("失败后 origin 读不到: ok=%v err=%v", ok, err)
	}
	if after.RawInput != oldPersona || after.Version != before.Version || isStaticOrigin(after) {
		t.Fatalf("重抽失败没有保留旧派生: raw=%q version=%d static=%v",
			after.RawInput, after.Version, isStaticOrigin(after))
	}
	text, source := h.identityForUser(userID)
	if source != identitySourceOrigin || strings.TrimSpace(text) == "" {
		t.Fatalf("失败后 system 身份段被吞: source=%q text=%q", source, text)
	}
	if !strings.Contains(text, "海獭") {
		t.Fatalf("失败后没有回落旧派生: %q", text)
	}
}

func TestP115ReextractDoesNotTouchSessionRestored(t *testing.T) {
	const oldPersona = "她是一只温柔的海獭，喜欢收集贝壳。"
	const newPersona = "她是一条怕打雷的白鲸，说话很短，但会记住约定。"
	stub := &identityAgentStub{extractReply: `{"base":"白鲸","traits":[],"race":"白鲸","anchors":[]}`}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, oldPersona)
	p115SeedOrigin(t, db, userID, oldPersona, `{"base":"海獭","traits":["温柔"]}`, `{"race":"海獭"}`)
	beforeAgent := h.getDefaultAgent()
	if beforeAgent == nil {
		t.Fatal("夹具没有默认 agent")
	}
	h.markSessionRestored(userID, beforeAgent, "sess-keep")

	setPersonaFixture(h, newPersona)
	h.ensureOriginFromPersona(userID)
	waitForOriginCondition(t, 3*time.Second, func() bool {
		origin, ok, _ := db.GetAgentOrigin(7, userID)
		return ok && strings.TrimSpace(origin.RawInput) == newPersona
	})

	if got := h.sessionRestoredValue(userID, beforeAgent); got != "sess-keep" {
		t.Fatalf("重抽清掉了 sessionRestored: %q, want sess-keep", got)
	}
	if h.getDefaultAgent() != beforeAgent {
		t.Fatal("重抽重建了 agent（会连带清空会话恢复标记）")
	}
}
