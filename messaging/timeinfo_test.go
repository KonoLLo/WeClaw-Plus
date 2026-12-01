package messaging

import (
	"strings"
	"testing"
	"time"
)

func TestDayPhaseLabels(t *testing.T) {
	cases := map[int]string{
		3: "凌晨", 6: "清晨", 10: "上午", 12: "中午",
		15: "下午", 20: "晚上", 23: "深夜", 0: "深夜", 22: "深夜",
	}
	for hour, want := range cases {
		if got := dayPhase(hour); got != want {
			t.Fatalf("dayPhase(%d) = %q, want %q", hour, got, want)
		}
	}
}

func TestFormatEnvironment(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 11, 29, 23, 30, 0, 0, loc)

	if got := formatEnvironment(now, time.Time{}, false); !strings.HasPrefix(got, "【环境感知：当前 2026-11-29 23:30（深夜，周日）") {
		t.Fatalf("no-history hint = %q", got)
	}
	if got := formatEnvironment(now, time.Time{}, false); !strings.Contains(got, "不要主动说出日期") {
		t.Fatalf("hint must forbid volunteering time: %q", got)
	}
	hint := formatEnvironment(now, now.Add(-72*time.Hour), true)
	for _, want := range []string{"3 天", "深夜", "距上次对话"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint missing %q: %s", want, hint)
		}
	}
	if long := formatEnvironment(now, now.Add(-10*24*time.Hour), true); !strings.Contains(long, "问一句近况") {
		t.Fatalf("long gap should suggest asking about life: %s", long)
	}
	if recent := formatEnvironment(now, now.Add(-10*time.Minute), true); strings.Contains(recent, "距上次对话") {
		t.Fatalf("short gap should not mention gap: %s", recent)
	}
}

func TestHumanGapBuckets(t *testing.T) {
	cases := []struct {
		gap  time.Duration
		want string
	}{
		{90 * time.Minute, "1 小时"},
		{5 * time.Hour, "5 小时"},
		{50 * time.Hour, "2 天"},
		{10 * 24 * time.Hour, "1 周"},
		{45 * 24 * time.Hour, "1 个月"},
	}
	for _, c := range cases {
		if got := humanGap(c.gap); got != c.want {
			t.Fatalf("humanGap(%v) = %q, want %q", c.gap, got, c.want)
		}
	}
}

func TestNeedsTimeContext(t *testing.T) {
	cases := []struct {
		text string
		gap  time.Duration
		want bool
	}{
		{"你好呀，你叫什么名字", 10 * time.Minute, false},
		{"今天好累", 10 * time.Minute, false},
		{"帮我看看这个报错", 2 * time.Hour, false},
		{"现在几点了", time.Minute, true},
		{"今天几号", time.Minute, true},
		{"上次聊到哪了", time.Minute, true},
		{"晚安", time.Minute, true},
		{"在吗", 9 * time.Hour, true},                 // 久别重逢：需要知道现在是什么时段
		{"在吗", 4 * time.Hour, true},                 // 4 小时即触发
		{"在吗", 3*time.Hour + 59*time.Minute, false}, // 未到 4 小时不触发
	}
	for _, c := range cases {
		if got := needsTimeContext(c.text, c.gap); got != c.want {
			t.Fatalf("needsTimeContext(%q, %v) = %v, want %v", c.text, c.gap, got, c.want)
		}
	}
}
