package messaging

import (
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

func fixedLifeHoliday(now time.Time) string {
	return fixedLifeHolidays[now.Format("01-02")]
}

// 节日是角色所在世界的日历事实；只有现代人类世界才套用现实公历节日。
func lifeHolidayFor(profile store.LifeProfile, now time.Time) string {
	if profile.WorldKind != "modern_human" {
		return ""
	}
	return fixedLifeHoliday(now)
}
