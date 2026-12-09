package messaging

import (
	"testing"
	"time"
)

// L5：短月发薪日必须落到该月最后一天，倒计时不能拿日历上不存在的 31 号做差。
func TestDaysUntilPaydayHandlesShortMonths(t *testing.T) {
	cases := []struct {
		now    time.Time
		payday int
		want   int
	}{
		{time.Date(2026, 1, 30, 9, 0, 0, 0, time.Local), 31, 1},
		{time.Date(2026, 1, 31, 9, 0, 0, 0, time.Local), 31, 0},
		{time.Date(2026, 2, 27, 9, 0, 0, 0, time.Local), 31, 1},
		{time.Date(2026, 2, 28, 9, 0, 0, 0, time.Local), 31, 0},
		{time.Date(2026, 2, 28, 9, 0, 0, 0, time.Local), 30, 0},
		{time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local), 31, 30},
		{time.Date(2028, 2, 28, 9, 0, 0, 0, time.Local), 31, 1},
		{time.Date(2028, 2, 29, 9, 0, 0, 0, time.Local), 31, 0},
		{time.Date(2026, 12, 5, 9, 0, 0, 0, time.Local), 0, 99},
	}
	for _, tc := range cases {
		if got := daysUntilPayday(tc.now, tc.payday); got != tc.want {
			t.Errorf("daysUntilPayday(%s, %d) = %d, want %d",
				tc.now.Format("2006-01-02"), tc.payday, got, tc.want)
		}
	}
}
