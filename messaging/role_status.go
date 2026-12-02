package messaging

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func (h *Handler) handleRoleStatusCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/role" {
		return false
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, h.buildRoleStatus(h.dataUser(msg.FromUserID)), msg.ContextToken, clientID)
	return true
}

func (h *Handler) buildRoleStatus(userID string) string {
	if !h.oxyzSettings().Enabled {
		return "角色状态未启用。"
	}
	accountID := h.AccountID()
	now := time.Now()
	lines := make([]string, 0, 3)
	if line := strings.TrimSpace(strings.TrimPrefix(h.lifeSnapshotLine(accountID, userID, now), "Z:")); line != "" {
		lines = append(lines, "现在："+line)
	}
	if h.usage != nil {
		if state, ok, err := h.usage.GetYState(accountID, userID); err == nil && ok {
			lines = append(lines, fmt.Sprintf("心情：%s；体力：%d", roleValenceLabel(state.Valence), state.Energy))
		}
	}
	if h.relation != nil && h.relation.db != nil {
		if state, ok, err := h.relation.db.GetRelationState(accountID, userID); err == nil {
			if !ok {
				lines = append(lines, "关系：陌生，刚认识")
			} else {
				lines = append(lines, fmt.Sprintf("关系：%s，已认识 %d 天", state.Stage, state.ActiveDays))
			}
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "她现在没有特别的状态，正在安静地等你。")
	}
	return strings.Join(lines, "\n")
}

func roleValenceLabel(v float64) string {
	switch {
	case v >= 0.3:
		return "心情不错"
	case v <= -0.3:
		return "有点低落"
	default:
		return "比较平静"
	}
}
