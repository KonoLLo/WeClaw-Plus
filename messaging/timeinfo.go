package messaging

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type timeInfoKey struct{}

func withTimeInfo(ctx context.Context, info string) context.Context {
	return context.WithValue(ctx, timeInfoKey{}, info)
}

func timeInfoFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	info, _ := ctx.Value(timeInfoKey{}).(string)
	return info
}

// SetTimeLocation sets the timezone used for environment hints and reminders.
func (h *Handler) SetTimeLocation(loc *time.Location) {
	if loc == nil {
		loc = time.Local
	}
	h.mu.Lock()
	h.location = loc
	h.mu.Unlock()
}

func (h *Handler) timeLocation() *time.Location {
	h.mu.RLock()
	loc := h.location
	h.mu.RUnlock()
	if loc == nil {
		return time.Local
	}
	return loc
}

func dayPhase(hour int) string {
	switch {
	case hour >= 5 && hour < 9:
		return "清晨"
	case hour >= 9 && hour < 12:
		return "上午"
	case hour >= 12 && hour < 14:
		return "中午"
	case hour >= 14 && hour < 18:
		return "下午"
	case hour >= 18 && hour < 22:
		return "晚上"
	case hour >= 22 || hour < 2:
		return "深夜"
	default:
		return "凌晨"
	}
}

func weekdayLabel(t time.Time) string {
	return [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[int(t.Weekday())]
}

func humanGap(gap time.Duration) string {
	switch {
	case gap < 2*time.Hour:
		return "1 小时"
	case gap < 24*time.Hour:
		return fmt.Sprintf("%d 小时", int(gap.Hours()))
	case gap < 7*24*time.Hour:
		return fmt.Sprintf("%d 天", int(gap.Hours()/24))
	case gap < 30*24*time.Hour:
		return fmt.Sprintf("%d 周", int(gap.Hours()/(24*7)))
	default:
		return fmt.Sprintf("%d 个月", int(gap.Hours()/(24*30)))
	}
}

// formatEnvironment builds the hidden environment hint injected before the
// user's message. It only carries relative time and natural labels, and it must
// never be volunteered: nobody greets a friend with "today is Monday".
func formatEnvironment(now time.Time, last time.Time, hasLast bool) string {
	b := fmt.Sprintf("【环境感知：当前 %s（%s，%s）", now.Format("2006-01-02 15:04"), dayPhase(now.Hour()), weekdayLabel(now))
	if hasLast && !last.IsZero() {
		gap := now.Sub(last)
		if gap >= time.Hour {
			b += "；距上次对话 " + humanGap(gap)
			if gap >= 7*24*time.Hour {
				b += "，可以自然地问一句近况"
			}
		}
	}
	return b + "；仅供你判断语境，除非用户主动问起时间或日期，不要主动说出日期、星期或具体时刻】"
}

// 4 小时没有互动就足以让“现在几点/在做什么”影响语气；8 小时更像隔夜，过于保守。
const timeContextGap = 4 * time.Hour

var timeIntentWords = []string{
	"几点", "日期", "几号", "周几", "星期几", "当前时间", "现在时间",
	"早安", "早上好", "午安", "中午好", "下午好", "晚上好", "晚安",
	"上次聊", "好久没", "多久没", "几天没", "最近没聊",
}

// needsTimeContext decides whether this turn needs the clock at all. Most
// messages do not: injecting the time on every turn makes the model show off
// with "今天是周一下午" in unrelated small talk.
func needsTimeContext(text string, gap time.Duration) bool {
	if gap >= timeContextGap {
		return true
	}
	trimmed := strings.ToLower(strings.TrimSpace(text))
	if trimmed == "" {
		return false
	}
	for _, word := range timeIntentWords {
		if strings.Contains(trimmed, word) {
			return true
		}
	}
	return false
}
