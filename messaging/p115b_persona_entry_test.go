package messaging

import (
	"context"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestP115bSetupBootstrapWritesPersonaWhenEmpty(t *testing.T) {
	h, db, userID := newIdentityHandler(t, &identityAgentStub{})
	setPersonaFixture(h, "")
	const raw = "鲸鱼娘，嘴硬心软，怕缺水。"
	origin := store.AgentOrigin{
		RawInput:        raw,
		BaseTags:        `{"base":"高冷"}`,
		EvolvedTraits:   "[]",
		WorldDict:       `{}`,
		AbsoluteAnchors: "[]",
	}
	draft := &setupDraft{step: setupStepOriginConfirm, origin: origin}
	h.saveSetupDraft(userID, draft)
	client, _ := newOutboundClient(t)
	h.advanceSetup(context.Background(), client, plainUserMessage("确认"), userID, &AccountSetup{}, draft, "确认", "client")

	if got := strings.TrimSpace(personaFixtureValue(h)); got != raw {
		t.Fatalf("bootstrap 后 persona = %q, want %q", got, raw)
	}
	if _, ok, err := db.GetAgentOrigin(7, userID); err != nil || !ok {
		t.Fatalf("setup 没有落 origin: ok=%v err=%v", ok, err)
	}
}

func TestP115bSaveOriginDoesNotOverwritePersona(t *testing.T) {
	h, _, userID := newIdentityHandler(t, &identityAgentStub{})
	setPersonaFixture(h, "太阳")
	origin := store.AgentOrigin{
		RawInput: "月亮", BaseTags: `{"base":"月"}`, EvolvedTraits: "[]", AbsoluteAnchors: "[]",
	}
	if err := h.saveOrigin(userID, origin); err != nil {
		t.Fatal(err)
	}
	if got := personaFixtureValue(h); got != "太阳" {
		t.Fatalf("saveOrigin 覆盖了 persona: %q, want 太阳", got)
	}
}

func TestP115bSaveOriginDoesNotBackfillEmptyPersona(t *testing.T) {
	h, _, userID := newIdentityHandler(t, &identityAgentStub{})
	setPersonaFixture(h, "")
	origin := store.AgentOrigin{
		RawInput: "月亮", BaseTags: `{"base":"月"}`, EvolvedTraits: "[]", AbsoluteAnchors: "[]",
	}
	if err := h.saveOrigin(userID, origin); err != nil {
		t.Fatal(err)
	}
	if got := personaFixtureValue(h); got != "" {
		t.Fatalf("saveOrigin 又把 persona 回灌了: %q", got)
	}
}

func TestP115bPersonaConflictLogsOnlyLengths(t *testing.T) {
	h, _, userID := newIdentityHandler(t, &identityAgentStub{})
	setPersonaFixture(h, "太阳")
	origin := store.AgentOrigin{
		RawInput: "月亮", BaseTags: `{"base":"月"}`, EvolvedTraits: "[]", AbsoluteAnchors: "[]",
	}
	logs := captureLogs(t)
	if err := h.saveOrigin(userID, origin); err != nil {
		t.Fatal(err)
	}
	want := "[identity] PERSONA_SOURCE_CONFLICT account_id=7 persona_runes=2 origin_runes=2"
	if !strings.Contains(logs.String(), want) {
		t.Fatalf("缺冲突告警 %q：\n%s", want, logs.String())
	}
	if strings.Contains(logs.String(), "太阳") || strings.Contains(logs.String(), "月亮") {
		t.Fatalf("冲突告警泄漏正文：\n%s", logs.String())
	}
}

func TestP115bSetupKeepsExistingPersona(t *testing.T) {
	h, _, userID := newIdentityHandler(t, &identityAgentStub{})
	setPersonaFixture(h, "已有人设")
	origin := store.AgentOrigin{
		RawInput: "另一段设定", BaseTags: `{"base":"冷"}`, EvolvedTraits: "[]", AbsoluteAnchors: "[]",
	}
	draft := &setupDraft{step: setupStepOriginConfirm, origin: origin}
	h.saveSetupDraft(userID, draft)
	client, _ := newOutboundClient(t)
	h.advanceSetup(context.Background(), client, plainUserMessage("确认"), userID, &AccountSetup{}, draft, "确认", "client")

	if got := personaFixtureValue(h); got != "已有人设" {
		t.Fatalf("setup 覆盖了已有人设: %q", got)
	}
}
