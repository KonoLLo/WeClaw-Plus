package messaging

import (
	"strings"
	"testing"
	"time"
)

// L2：社交事件只落 life_social_events；同一天重复规划不重复记账。
func TestLifePlanRecordsSocialEventsIdempotently(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	now := time.Now().In(time.Local)
	day := now.Format("2006-01-02")
	userID := "account:1/user:l2-social"
	plan := zPlanOutput{
		SocialTies: []lifeSocialTieOutput{{
			Name: "小鱼", Role: "朋友", Closeness: 60,
			Obligation: "陪她去市集", ObligationAt: day + " 20:00",
		}},
		SocialEvents: []lifeSocialEventOutput{{Tie: "阿岚", Kind: "help", Summary: "帮她搬了花盆"}},
	}
	if err := saveLifePlan(db, 1, userID, day, plan, now); err != nil {
		t.Fatal(err)
	}
	if err := saveLifePlan(db, 1, userID, day, plan, now); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListLifeSocialEventsBetween(1, userID, day, day, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 deduped events, got %#v", events)
	}
	seen := map[string]bool{}
	for _, event := range events {
		seen[event.Summary] = true
	}
	if !seen["陪她去市集"] || !seen["帮她搬了花盆"] {
		t.Fatalf("missing social event: %#v", events)
	}
}

// V: 段只能引用前两天的社交事件；今天的事留给 Z:今天。
func TestRecentDoingsMentionsPastSocialEvent(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:l2-vline"
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	today := now.Format("2006-01-02")
	if _, err := db.RecordLifeSocialEvent(1, userID, yesterday, "小鱼", "meet", "一起去市集", "plan", now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordLifeSocialEvent(1, userID, today, "阿岚", "meet", "今天才发生的事", "plan", now); err != nil {
		t.Fatal(err)
	}
	line := h.recentDoingsLine(1, userID, now)
	if !strings.Contains(line, "和小鱼：一起去市集") {
		t.Fatalf("missing past social event in V: %q", line)
	}
	if strings.Contains(line, "今天才发生的事") {
		t.Fatalf("today's social event must stay out of V: %q", line)
	}
}
