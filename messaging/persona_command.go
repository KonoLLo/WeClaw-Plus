package messaging

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/safego"
)

const (
	personaReceiptSaved       = "账号性格已更新，下一条消息开始生效。"
	personaReceiptStaleOrigin = "性格已保存。但她的身份素材还是旧版，语气不会跟着变；要一起换，发 /人设 重抽。"
	personaReextractPrompt    = "这会按你现在的性格描述重写她的身份素材，语气可能明显变化；确认请发 /人设 重抽 确认。"
	personaReextractNoPending = "没有待确认的重抽，请先发 /人设 重抽。"
	personaReextractExpired   = "重抽确认已过期，请重新发 /人设 重抽。"
	personaReextractNoPersona = "当前没有性格描述，先发 /人设 <描述> 再重抽。"
	personaReextractStarted   = "正在按当前性格描述重写身份素材，完成后告诉你。"
	personaReextractFailed    = "这次重写没成功，身份素材仍是旧版；稍后再试一次 /人设 重抽。"
	// 两段式确认只在进程内保存，过期即作废；不新增表与配置。
	personaReextractConfirmTTL = 5 * time.Minute
)

func (h *Handler) handlePersonaCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text, clientID string) bool {
	if text != "/persona" && !strings.HasPrefix(text, "/persona ") {
		return false
	}
	h.mu.RLock()
	savePersona := h.savePersona
	h.mu.RUnlock()
	if savePersona == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "当前账号未启用性格设置。", msg.ContextToken, clientID)
		return true
	}

	rest := strings.TrimSpace(strings.TrimPrefix(text, "/persona"))
	// 单点判据：无参和显式只读词走同一视图；已有映射词（清空/重置/重抽）
	// 不在白名单里，仍按原语义写入。
	if rest == "" || isReadOnlyIntent(rest) {
		h.sendPersonaReadOnly(ctx, client, msg, clientID)
		return true
	}
	if rest == "原文" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "当前账号性格：\n"+h.personaRawText(), msg.ContextToken, clientID)
		return true
	}
	switch rest {
	case "重抽":
		h.stagePersonaReextract(ctx, client, msg, clientID)
		return true
	case "重抽 确认", "重抽确认":
		h.confirmPersonaReextract(ctx, client, msg, clientID)
		return true
	}
	if rest == "set" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "用法：/人设 <性格描述>；查看用 /人设；清空用 /人设 clear", msg.ContextToken, clientID)
		return true
	}
	if rest == "clear" || rest == "reset" {
		rest = ""
	} else if strings.HasPrefix(rest, "set ") {
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "set "))
	}
	if runes := []rune(rest); len(runes) > 2000 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "性格描述不能超过 2000 字。", msg.ContextToken, clientID)
		return true
	}
	if err := savePersona(rest); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "保存性格失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	userID := h.dataUser(msg.FromUserID)
	// P1-38：回执必须先知道护栏会不会拦下重抽。这里只做两个长度比较，不调模型；
	// 真正的提炼仍在 requestOriginRefresh 里异步执行。
	blocked := false
	if rest != "" {
		blocked = h.personaRefreshBlocked(userID, rest)
	}
	h.RefreshAgents()
	// 批 13B R-3：改完立刻重抽 origin，不等用户下一条消息。
	// 只 RefreshAgents 不重抽＝system 段换了、身份适配版还是老的，属于"改人设半生效"。
	h.requestOriginRefresh(msg.FromUserID)
	if rest == "" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "已清空账号性格，后续使用模型默认风格。", msg.ContextToken, clientID)
	} else if blocked {
		_ = SendTextReply(ctx, client, msg.FromUserID, personaReceiptStaleOrigin, msg.ContextToken, clientID)
	} else {
		_ = SendTextReply(ctx, client, msg.FromUserID, personaReceiptSaved, msg.ContextToken, clientID)
	}
	return true
}

func (h *Handler) sendPersonaReadOnly(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	if h.usage != nil {
		if origin, ok, err := h.usage.GetAgentOrigin(h.AccountID(), h.dataUser(msg.FromUserID)); err == nil && ok {
			if view := originReadOnlyView(origin); view != "" {
				_ = SendMarkdownReply(ctx, client, msg.FromUserID, view, msg.ContextToken, clientID)
				return
			}
		}
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, "尚未提炼成，以下是您写的原文：\n"+h.personaRawText(), msg.ContextToken, clientID)
}

// personaRawText 是 /人设 原文与未提炼兜底的唯一原文展示口。
func (h *Handler) personaRawText() string {
	persona := strings.TrimSpace(h.personaMaterial())
	if persona == "" {
		return "（空，使用模型默认风格）"
	}
	return persona
}

// personaRefreshBlocked 复用逐回合护栏的同一长度判据；只读本地库，不触发提炼。
func (h *Handler) personaRefreshBlocked(userID, persona string) bool {
	if h.usage == nil {
		return false
	}
	origin, ok, err := h.usage.GetAgentOrigin(h.AccountID(), userID)
	if err != nil || !ok {
		return false
	}
	return originRefreshBlockedByRatio(strings.TrimSpace(persona), origin, true)
}

func (h *Handler) stagePersonaReextract(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	if strings.TrimSpace(h.personaMaterial()) == "" {
		h.sendBridgeText(ctx, client, msg, personaReextractNoPersona, clientID)
		return
	}
	h.personaReextractPending.Store(h.AccountID(), time.Now().Add(personaReextractConfirmTTL))
	h.sendBridgeText(ctx, client, msg, personaReextractPrompt, clientID)
}

func (h *Handler) confirmPersonaReextract(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	value, ok := h.personaReextractPending.LoadAndDelete(h.AccountID())
	if !ok {
		h.sendBridgeText(ctx, client, msg, personaReextractNoPending, clientID)
		return
	}
	expires, _ := value.(time.Time)
	if time.Now().After(expires) {
		h.sendBridgeText(ctx, client, msg, personaReextractExpired, clientID)
		return
	}
	persona := strings.TrimSpace(h.personaMaterial())
	if persona == "" {
		h.sendBridgeText(ctx, client, msg, personaReextractNoPersona, clientID)
		return
	}
	h.sendBridgeText(ctx, client, msg, personaReextractStarted, clientID)
	h.startExplicitOriginRefresh(h.dataUser(msg.FromUserID), client, msg, clientID, persona)
}

// startExplicitOriginRefresh 是 `/人设 重抽 确认` 的唯一执行入口：显式绕过 P0-12
// 长度比例门槛，但空素材仍在调用前被拒绝；模型提炼保持异步，完成后再回一条人话。
func (h *Handler) startExplicitOriginRefresh(userID string, client *ilink.Client, msg ilink.WeixinMessage, clientID, persona string) {
	accountID := h.AccountID()
	safego.Run1("persona:explicitOriginRefresh", persona, func(text string) {
		runCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		runes, err := h.deriveOriginCore(runCtx, userID, text, false)
		if err != nil {
			log.Printf("[origin] explicit refresh failed account_id=%d persona_runes=%d: %v", accountID, len([]rune(text)), err)
			h.sendPersonaReextractResult(client, msg, clientID, false, 0)
			return
		}
		h.sendPersonaReextractResult(client, msg, clientID, true, runes)
	})
}

func (h *Handler) sendPersonaReextractResult(client *ilink.Client, msg ilink.WeixinMessage, clientID string, ok bool, runes int) {
	text := personaReextractFailed
	if ok {
		text = fmt.Sprintf("身份素材已按当前性格重写（新素材 %d 字）。", runes)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := SendTextReply(ctx, client, msg.FromUserID, text, msg.ContextToken, clientID); err != nil {
		log.Printf("[handler] failed to send persona reextract result: %v", err)
	}
}
