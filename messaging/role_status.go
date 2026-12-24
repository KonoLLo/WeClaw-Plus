package messaging

import (
	"context"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/companion"
)

func (h *Handler) handleRoleStatusCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/role" {
		return false
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, h.buildRoleStatus(h.dataUser(msg.FromUserID)), msg.ContextToken, clientID)
	return true
}

// buildRoleStatus remains the adapter for the existing sources. The Life
// snapshot path can advance simulation state; this extraction changes only
// the view, not that existing behavior. The formatter itself is pure.
func (h *Handler) buildRoleStatus(userID string) string {
	status := companion.RoleStatus{Enabled: h.oxyzSettings().Enabled}
	if !status.Enabled {
		return companion.FormatRoleStatus(status)
	}
	accountID := h.AccountID()
	status.LifeSnapshot = h.lifeSnapshotLine(accountID, userID, time.Now())
	if h.usage != nil {
		state, ok, err := h.usage.GetYState(accountID, userID)
		if err != nil {
			status.Partial = true
		} else if ok {
			status.Mood = &companion.MoodStatus{Valence: state.Valence, Energy: state.Energy}
		}
	}
	if h.relation != nil && h.relation.db != nil {
		state, ok, err := h.relation.db.GetRelationState(accountID, userID)
		if err != nil {
			status.Partial = true
		} else if ok {
			status.Relation = &companion.RelationStatus{Stage: state.Stage, ActiveDays: state.ActiveDays}
		} else {
			status.RelationMissing = true
		}
	}
	return companion.FormatRoleStatus(status)
}
