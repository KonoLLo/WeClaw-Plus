package messaging

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// P1-38 回执如实 ＋ `/人设 重抽` 显式通道的装配针。
// 全部走 HandleMessage（别名归一 → 同一 persona 入口），不直接调内部函数。

func p138SeedOrigin(t *testing.T, db *store.DB, userID, raw, evolved string) {
	t.Helper()
	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput:        raw,
		BaseTags:        `{"base":"旧"}`,
		EvolvedTraits:   evolved,
		WorldDict:       `{}`,
		AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
}

func waitForP138Outbound(t *testing.T, probe *outboundProbe, needle string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, text := range probe.snapshot() {
			if strings.Contains(text, needle) {
				return text
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("出站文本在 %s 内没出现 %q；实际=%q", timeout, needle, probe.snapshot())
	return ""
}

// 针①：护栏拦下（persona 短于 origin 原文 1/3）时，回执必须说旧素材不会变，
// 且旧承诺句不得再出现在这条路上。
func TestP138BlockedPersonaReceiptTellsTruth(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"新"}`}
	h, db, userID := newIdentityHandler(t, stub)
	short := strings.Repeat("短", 15)
	setPersonaFixture(h, short)
	p138SeedOrigin(t, db, userID, strings.Repeat("旧", 2267), "[]")

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 "+short))

	waitForP138Outbound(t, probe, personaReceiptStaleOrigin, 2*time.Second)
	for _, text := range probe.snapshot() {
		if strings.Contains(text, "账号性格已更新") {
			t.Fatalf("护栏拦下时仍回了旧承诺：%q", text)
		}
	}
	if got := stub.calls(); got != 0 {
		t.Fatalf("护栏拦下仍触发重抽 calls=%d", got)
	}
}

// 针②：护栏未拦（persona 与 origin 逐字一致，走“已同步”早退）时，保留原语义回执；
// 新文案不得误入这一条路。
func TestP138UnblockedPersonaReceiptKeepsOldPromise(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"新"}`}
	h, db, userID := newIdentityHandler(t, stub)
	persona := strings.Repeat("同", 120)
	setPersonaFixture(h, persona)
	p138SeedOrigin(t, db, userID, persona, "[]")

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 "+persona))

	waitForP138Outbound(t, probe, personaReceiptSaved, 2*time.Second)
	for _, text := range probe.snapshot() {
		if strings.Contains(text, personaReceiptStaleOrigin) {
			t.Fatalf("护栏未拦却回了“身份素材还是旧版”：%q", text)
		}
	}
	if got := stub.calls(); got != 0 {
		t.Fatalf("等长且一致应早退，calls=%d", got)
	}
}

// 针③：`/人设 重抽 确认` 必须真的走到重抽入口，并且显式绕过 P0-12 的比例门槛；
// 演化特质不得被清零。
func TestP138ExplicitReextractBypassesRatioGate(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"新","traits":["先说明白"]}`}
	h, db, userID := newIdentityHandler(t, stub)
	persona := strings.Repeat("新", 15)
	setPersonaFixture(h, persona)
	evolved := `[{"text":"最近更愿意先说出自己的需要","weight":0.8}]`
	p138SeedOrigin(t, db, userID, strings.Repeat("旧", 2267), evolved)

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽"))
	waitForP138Outbound(t, probe, personaReextractPrompt, 2*time.Second)
	if got := stub.calls(); got != 0 {
		t.Fatalf("确认前不得重抽 calls=%d", got)
	}

	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽 确认"))
	success := waitForP138Outbound(t, probe, "身份素材已按当前性格重写", 3*time.Second)
	if want := fmt.Sprintf("新素材 %d 字", len([]rune(persona))); !strings.Contains(success, want) {
		t.Fatalf("成功回执没带新素材字数 %q：%q", want, success)
	}
	waitForOriginCondition(t, 3*time.Second, func() bool {
		origin, ok, _ := db.GetAgentOrigin(7, userID)
		return ok && strings.TrimSpace(origin.RawInput) == persona && stub.calls() == 1
	})
	origin, _, err := db.GetAgentOrigin(7, userID)
	if err != nil {
		t.Fatal(err)
	}
	traits := parseEvolvedTraits(origin.EvolvedTraits)
	if len(traits) != 1 || traits[0].Text != "最近更愿意先说出自己的需要" {
		t.Fatalf("显式重抽把演化特质清零了：%q", origin.EvolvedTraits)
	}
}

// 针④：没有待确认态、或确认态已过期时，都不得执行重抽。
func TestP138ReextractConfirmRequiresFreshPending(t *testing.T) {
	t.Run("unconfirmed", func(t *testing.T) {
		stub := &identityAgentStub{extractReply: `{"base":"新"}`}
		h, db, userID := newIdentityHandler(t, stub)
		setPersonaFixture(h, strings.Repeat("新", 15))
		p138SeedOrigin(t, db, userID, strings.Repeat("旧", 2267), "[]")

		client, probe := newOutboundClient(t)
		h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽 确认"))
		waitForP138Outbound(t, probe, personaReextractNoPending, 2*time.Second)
		if got := stub.calls(); got != 0 {
			t.Fatalf("未确认就执行了重抽 calls=%d", got)
		}
		origin, _, err := db.GetAgentOrigin(7, userID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(origin.RawInput) != strings.Repeat("旧", 2267) {
			t.Fatalf("未确认却改了 origin：len=%d", len([]rune(origin.RawInput)))
		}
	})

	t.Run("expired", func(t *testing.T) {
		stub := &identityAgentStub{extractReply: `{"base":"新"}`}
		h, db, userID := newIdentityHandler(t, stub)
		setPersonaFixture(h, strings.Repeat("新", 15))
		p138SeedOrigin(t, db, userID, strings.Repeat("旧", 2267), "[]")

		client, probe := newOutboundClient(t)
		h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽"))
		waitForP138Outbound(t, probe, personaReextractPrompt, 2*time.Second)
		h.personaReextractPending.Store(h.AccountID(), time.Now().Add(-time.Second))

		h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽 确认"))
		waitForP138Outbound(t, probe, personaReextractExpired, 2*time.Second)
		if got := stub.calls(); got != 0 {
			t.Fatalf("过期确认仍执行了重抽 calls=%d", got)
		}
		for _, text := range probe.snapshot() {
			if strings.Contains(text, "身份素材已按当前性格重写") {
				t.Fatalf("过期确认却回了成功：%q", text)
			}
		}
		origin, _, err := db.GetAgentOrigin(7, userID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(origin.RawInput) != strings.Repeat("旧", 2267) {
			t.Fatalf("过期确认却改了 origin：len=%d", len([]rune(origin.RawInput)))
		}
	})
}

// 显式通道可以绕过长度比例门槛，但空素材仍然拒绝，且不留下待确认态。
func TestP138ExplicitReextractRejectsEmptyPersona(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"新"}`}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, "")
	p138SeedOrigin(t, db, userID, strings.Repeat("旧", 2267), "[]")

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽"))
	waitForP138Outbound(t, probe, personaReextractNoPersona, 2*time.Second)
	if got := stub.calls(); got != 0 {
		t.Fatalf("空素材不得重抽 calls=%d", got)
	}
	if _, ok := h.personaReextractPending.Load(h.AccountID()); ok {
		t.Fatal("空素材却留下了待确认态")
	}
}

// 显式通道失败时必须说人话：不泄漏模型错误原文、不静默、不写坏 origin。
func TestP138ExplicitReextractFailureIsHuman(t *testing.T) {
	stub := &identityAgentStub{extractFail: true}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, strings.Repeat("新", 15))
	p138SeedOrigin(t, db, userID, strings.Repeat("旧", 2267), "[]")

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽"))
	waitForP138Outbound(t, probe, personaReextractPrompt, 2*time.Second)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 重抽 确认"))

	text := waitForP138Outbound(t, probe, "这次重写没成功", 3*time.Second)
	if strings.Contains(text, "模型抖动") {
		t.Fatalf("失败回执泄漏了错误原文：%q", text)
	}
	if got := stub.calls(); got != 1 {
		t.Fatalf("失败路径的提取调用数=%d，want 1", got)
	}
	origin, _, err := db.GetAgentOrigin(7, userID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(origin.RawInput) != strings.Repeat("旧", 2267) {
		t.Fatalf("失败后 origin 被改写：len=%d", len([]rune(origin.RawInput)))
	}
}
