package messaging

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/commandnorm"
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

// countOutbound 记录“判定出口”次数。计数是累加值：判断“刚撞过”必须用两次
// 读数差，不能只看行存在（行会一直留着）。
func (h *Handler) countOutbound(kind string) {
	if h == nil || h.usage == nil {
		return
	}
	if err := h.usage.IncrAccountCounter(time.Now().In(h.timeLocation()).Format("2006-01-02"), h.AccountID(), "outbound."+kind, 1); err != nil {
		log.Printf("[usage] account counter %q failed for account %d: %v", "outbound."+kind, h.AccountID(), err)
	}
}

func (h *Handler) blockedFeature(text string) string {
	policy := h.AccountPolicy()
	trimmed := commandnorm.Normalize(text)
	command, _ := commandnorm.Split(trimmed)
	if strings.EqualFold(command, "/vibe") {
		h.countOutbound("vibe.request")
		if !policy.CanVibe() {
			h.countOutbound("vibe.blocked")
			return "Vibe"
		}
	}
	if _, ok := detectImageRequest(textWithoutSize(trimmed)); ok {
		h.countOutbound("image.request")
		if !policy.CanImage() {
			h.countOutbound("image.blocked")
			return "生图"
		}
	}
	if _, ok := detectVideoRequest(textWithoutSize(trimmed)); ok {
		h.countOutbound("video.request")
		if !policy.CanVideo() {
			h.countOutbound("video.blocked")
			return "生视频"
		}
	}
	return ""
}

func (h *Handler) replyDisabledFeature(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, feature, clientID string) {
	_ = SendTextReply(ctx, client, msg.FromUserID, feature+featureDisabledReply, msg.ContextToken, clientID)
}
