package messaging

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 只做日期固定的公历节日；农历节日每年变，不进入固定表。
var fixedLifeHolidays = map[string]string{
	"01-01": "元旦",
	"02-14": "情人节",
	"05-01": "劳动节",
	"06-01": "儿童节",
	"10-01": "国庆",
	"12-25": "圣诞",
}

const lifeCalendarNone = "__none__"

func fixedLifeHoliday(now time.Time) string {
	return fixedLifeHolidays[now.Format("01-02")]
}

// 节日是角色所在世界的日历事实：现代人类用固定公历表，
// 其他世界只用模型生成的 calendar_json，不强行套用现实节日。
func lifeHolidayFor(profile store.LifeProfile, now time.Time) string {
	if profile.WorldKind == "modern_human" {
		return fixedLifeHoliday(now)
	}
	return calendarLifeHoliday(profile.CalendarJSON, now)
}

func calendarLifeHoliday(raw string, now time.Time) string {
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == lifeCalendarNone {
		return ""
	}
	var items []lifeHolidayOutput
	if json.Unmarshal([]byte(raw), &items) != nil {
		return ""
	}
	today := now.Format("01-02")
	for _, item := range items {
		if strings.TrimSpace(item.Date) == today {
			return truncateRunes(strings.TrimSpace(item.Name), 20)
		}
	}
	return ""
}
