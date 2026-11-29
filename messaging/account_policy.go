package messaging

import (
	"context"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
)

// AccountPolicy is the effective feature policy for one bound bot. Admin
// accounts bypass feature flags; ordinary accounts only get explicitly enabled
// capabilities.
type AccountPolicy struct {
	Admin bool
	Image bool
	Video bool
	Vibe  bool
}

func (p AccountPolicy) CanImage() bool { return p.Admin || p.Image }
func (p AccountPolicy) CanVideo() bool { return p.Admin || p.Video }
func (p AccountPolicy) CanVibe() bool  { return p.Admin || p.Vibe }

func (h *Handler) SetAccountPolicy(policy AccountPolicy) {
	h.mu.Lock()
	h.policy = policy
	h.policySet = true
	h.mu.Unlock()
}

func (h *Handler) SetAccountPolicyLoader(loader func() (AccountPolicy, bool)) {
	h.mu.Lock()
	h.policyLoader = loader
	h.mu.Unlock()
}

func (h *Handler) AccountPolicy() AccountPolicy {
	h.mu.RLock()
	loader := h.policyLoader
	h.mu.RUnlock()
	if loader != nil {
		if policy, ok := loader(); ok {
			return policy
		}
		return AccountPolicy{}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if !h.policySet {
		return AccountPolicy{Admin: true, Image: true, Video: true, Vibe: true}
	}
	return h.policy
}

func (h *Handler) blockedFeature(text string) string {
	policy := h.AccountPolicy()
	trimmed := normalizeBridgeCommand(text)
	command, _ := splitBridgeCommand(trimmed)
	if strings.EqualFold(command, "/vibe") && !policy.CanVibe() {
		return "Vibe"
	}
	if _, ok := detectImageRequest(textWithoutSize(trimmed)); ok && !policy.CanImage() {
		return "生图"
	}
	if _, ok := detectVideoRequest(textWithoutSize(trimmed)); ok && !policy.CanVideo() {
		return "生视频"
	}
	return ""
}

func (h *Handler) replyDisabledFeature(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, feature, clientID string) {
	_ = SendTextReply(ctx, client, msg.FromUserID, feature+"功能未开启，请联系管理员开启。", msg.ContextToken, clientID)
}
