package messaging

import (
	"log"
	"strings"
)

// oxyzCheckReply 只查与 OXYZ 事实矛盾的硬错误，不查文风、不查内容尺度。
// 命中即丢弃模型输出，用状态拼一句角色化兜底（零二次模型请求）。
func (h *Handler) oxyzCheckReply(userID, userMessage, reply string) (string, bool) {
	settings := h.oxyzSettings()
	if !settings.Enabled || !settings.ConsistencyCheck || h.usage == nil {
		return reply, false
	}
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return reply, false
	}
	failed := ""

	// 1) 内部词汇泄露
	for _, token := range []string{"【O:", "【Y:", "【Z:", "状态快照", "O轴", "Y轴", "Z轴", "<thought>", "</thought>"} {
		if strings.Contains(trimmed, token) {
			failed = "internal_leak"
			break
		}
	}

	// 2) 与 Z 轴当前活动矛盾
	if failed == "" {
		if zState, ok, _ := h.usage.GetZState(h.AccountID(), userID); ok {
			activity := zState.CurrentActivity
			switch {
			case strings.Contains(activity, "睡"):
				for _, word := range []string{"在路上", "在公司", "办公室", "刚下班", "在吃饭"} {
					if strings.Contains(trimmed, word) {
						failed = "z_state_conflict"
						break
					}
				}
			case strings.Contains(activity, "上班"), strings.Contains(activity, "加班"):
				for _, word := range []string{"刚睡醒", "还在被窝", "在床上"} {
					if strings.Contains(trimmed, word) {
						failed = "z_state_conflict"
						break
					}
				}
			}
		}
	}

	// 3) 关系时间线矛盾（认识没几天却宣称多年）
	if failed == "" {
		if relation, ok, _ := h.usage.GetRelationState(h.AccountID(), userID); ok && relation.ActiveDays < 7 {
			if strings.Contains(trimmed, "在一起") || strings.Contains(trimmed, "结婚") {
				for _, word := range []string{"年", "个月"} {
					if strings.Contains(trimmed, word) {
						failed = "timeline_conflict"
						break
					}
				}
			}
		}
	}

	if failed == "" {
		return reply, false
	}
	log.Printf("[oxyz] reply rejected (%s) for %s", failed, userID)
	return h.oxyzFallbackReply(userID), true
}

// oxyzFallbackReply 用状态拼一句兜底，不做第二次模型请求。
func (h *Handler) oxyzFallbackReply(userID string) string {
	activity := ""
	energy := 60
	if h.usage != nil {
		if zState, ok, _ := h.usage.GetZState(h.AccountID(), userID); ok {
			activity = zState.CurrentActivity
			energy = zState.PhysicalEnergy
		}
	}
	lowEnergy := false
	if h.usage != nil {
		if yState, ok, _ := h.usage.GetYState(h.AccountID(), userID); ok {
			lowEnergy = yState.Energy < 20
		}
	}
	switch {
	case strings.Contains(activity, "睡"):
		return "（迷迷糊糊地）……太困了，脑子转不动，明天再说好不好。"
	case strings.Contains(activity, "上班"), strings.Contains(activity, "加班"):
		return "（压低声音）我这边正忙着，晚点回你。"
	case lowEnergy || energy < 20:
		return "（有气无力地）今天实在没力气了……让我缓一会儿。"
	default:
		return "（沉默了一拍）等我理理思路再回你。"
	}
}
