package messaging

// P1-70（整改方案最后一批 A）：`@某人 消息` 定向发送不得让那一轮失忆。
//
// 现网形状（2026-12-09 用户口径）：同一条会话行是 (账号, 用户) 级的，多个助手实例共用。
// `sessionRestored` 过去只按 userID 记账 ⇒ 默认实例灌过历史之后，用户改发 `@另一家 …`，
// prepareChatSession 拿同一 userID 命中旧标记直接早退，新实例一行历史都没等到
// RestoreHistory（B7–B9 台账 §四八四 同族取证：库里几十行，fetched=0）。
// B11（P1-67）只治了"切默认助手"这一族：它的处置是切换点清空标记。本批把键升级为
// （用户，实例），并把 B11 的清空保留为第二道闸——两者都要在，别回退任一。
//
// 夹具复用 p167_agent_switch_test.go 的 switchAgentStub / newSwitchHandler / seedSession：
// 期望值一律字面量（3、1 次、空串），不调生产函数现算。

import (
	"context"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
)

// registerTargetedAgent 把第二个实例挂进 h.agents，模拟"这家早就跑着"的现网形状
// （不是 /agent 新建实例，而是同账号下并存的另一家服务商）。
func registerTargetedAgent(t *testing.T, h *Handler, name string, ag agent.Agent) {
	t.Helper()
	h.mu.Lock()
	h.agents[name] = ag
	h.mu.Unlock()
}

// ---------- N-P170-01（主针）：定向发送那一轮必须真灌进历史 ----------

func TestP170TargetedSendRefillsHistoryOnOtherInstance(t *testing.T) {
	first := &switchAgentStub{name: "小美"}
	second := &switchAgentStub{name: "gemini"}
	h, db, userID := newSwitchHandler(t, first)
	registerTargetedAgent(t, h, "gemini", agent.Agent(second))
	sessionID := seedSession(t, db, userID)

	// 基线：默认实例灌过 3 行＝标记成立（这一步同时也是量具自证：针没在跑就看不到 [3]）。
	if got := h.prepareChatSession(userID, first, "最早的一条"); got != sessionID {
		t.Fatalf("夹具会话没接上：%s, want %s", got, sessionID)
	}
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("默认实例的恢复读数 = %v, want 恰 1 次 [3]", lens)
	}
	if lens := second.restoredLens(); len(lens) != 0 {
		t.Fatalf("夹具实例不该自己灌过历史：%v", lens)
	}

	client, _ := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("@gemini 我之前说过的那几件事，你还记得吗"))

	// fetched>=1 的值断言：恰 1 次 RestoreHistory、传入条数字面量 3。
	if lens := second.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("P1-70：定向发送那一轮的恢复读数 = %v, want 恰 1 次 [3]（0 次＝fetched=0 失忆）", lens)
	}
	if got := h.sessionRestoredValue(userID, second); got != sessionID {
		t.Fatalf("定向发送后没给这个实例记标记：got %q, want %q", got, sessionID)
	}
	// 会话行不许被定向发送另开一个：仍是同一条当前会话。
	if got := h.prepareChatSession(userID, second, "再说一句"); got != sessionID {
		t.Fatalf("同一用户换实例后跳出了当前会话：got %q, want %q", got, sessionID)
	}
}

// ---------- N-P170-02：标记按实例隔离（摘掉键里的实例维度必红） ----------

func TestP170RestoreMarkIsScopedToInstance(t *testing.T) {
	first := &switchAgentStub{name: "小美"}
	second := &switchAgentStub{name: "gemini"}
	h, db, userID := newSwitchHandler(t, first)
	registerTargetedAgent(t, h, "gemini", agent.Agent(second))
	sessionID := seedSession(t, db, userID)

	if got := h.prepareChatSession(userID, first, "最早的一条"); got != sessionID {
		t.Fatalf("夹具会话没接上：%s", got)
	}
	// 默认实例名下有标记，另一个实例名下必须没有——这正是失忆的根因维度。
	if got := h.sessionRestoredValue(userID, first); got != sessionID {
		t.Fatalf("默认实例标记 = %q, want %q", got, sessionID)
	}
	if got := h.sessionRestoredValue(userID, second); got != "" {
		t.Fatalf("P1-70：标记漏给了没灌过历史的实例 got %q, want 空串", got)
	}
}

// ---------- N-P170-03：同实例仍不许每回合白读一遍库 ----------

func TestP170SameInstanceIsNotRefilledEveryTurn(t *testing.T) {
	first := &switchAgentStub{name: "小美"}
	h, db, userID := newSwitchHandler(t, first)
	seedSession(t, db, userID)
	if got := h.prepareChatSession(userID, first, "最早的一条"); got == "" {
		t.Fatal("夹具没建出会话")
	}
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("首次恢复读数 = %v, want 恰 1 次 [3]", lens)
	}

	// 键升级不能退化成"每次都灌"：同实例后续回合必须命中标记早退。
	h.prepareChatSession(userID, first, "下一条")
	h.prepareChatSession(userID, first, "再下一条")
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("同实例重复灌历史：读数 = %v, want 恰 1 次 [3]", lens)
	}
}

// ---------- N-P170-04：定向发送命中同一实例时不重灌 ----------

func TestP170TargetedSendToSameInstanceKeepsMark(t *testing.T) {
	first := &switchAgentStub{name: "小美"}
	h, db, userID := newSwitchHandler(t, first)
	seedSession(t, db, userID)
	if got := h.prepareChatSession(userID, first, "最早的一条"); got == "" {
		t.Fatal("夹具没建出会话")
	}
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("基线恢复读数 = %v, want 恰 1 次 [3]", lens)
	}

	client, _ := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("@小美 接着刚才的说"))
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("定向发送命中同一实例却重灌：读数 = %v, want 恰 1 次 [3]", lens)
	}
}
