package messaging

import "testing"

func TestSelectLifeFactsKeepsPhysicalAndCapsAtTwo(t *testing.T) {
	facts := []lifeFact{
		{Kind: "fever", Text: "还发着烧", Priority: 100, Physical: true},
		{Kind: "fatigue", Text: "因为疲劳抱怨", Priority: 60, Suppressible: true},
		{Kind: "salary", Text: "今天发工资", Priority: 80},
		{Kind: "work", Text: "今天白班", Priority: 60},
	}
	got := selectLifeFacts(facts, true, 2)
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	if got[0].Kind != "fever" || got[1].Kind != "salary" {
		t.Fatalf("unexpected facts: %#v", got)
	}
}

func TestSelectLifeFactsDropsSuppressibleDrama(t *testing.T) {
	facts := []lifeFact{
		{Kind: "fatigue", Text: "因为疲劳抱怨", Priority: 60, Suppressible: true},
		{Kind: "work", Text: "今天白班", Priority: 40},
	}
	got := selectLifeFacts(facts, true, 2)
	if len(got) != 1 || got[0].Kind != "work" {
		t.Fatalf("unexpected facts: %#v", got)
	}
}

func TestSelectLifeFactsPhysicalOverridesSuppressibleFlag(t *testing.T) {
	facts := []lifeFact{
		{Kind: "fever", Text: "还发着烧", Priority: 100, Physical: true, Suppressible: true},
	}
	got := selectLifeFacts(facts, true, 2)
	if len(got) != 1 || got[0].Kind != "fever" {
		t.Fatalf("physical fact must survive suppression: %#v", got)
	}
}

func TestSelectLifeFactsStableOrderAndLimit(t *testing.T) {
	facts := []lifeFact{
		{Kind: "a", Text: "A", Priority: 10},
		{Kind: "b", Text: "B", Priority: 20},
		{Kind: "c", Text: "C", Priority: 20},
		{Kind: "empty", Text: "", Priority: 99},
	}
	got := selectLifeFacts(facts, false, 99)
	if len(got) != 2 || got[0].Kind != "b" || got[1].Kind != "c" {
		t.Fatalf("unexpected facts: %#v", got)
	}
}

func TestLifeFactsWithFallbackWhenAllSuppressed(t *testing.T) {
	facts := []lifeFact{
		{Kind: "fatigue", Text: "因为疲劳抱怨", Priority: 60, Suppressible: true},
		{Kind: "broke", Text: "因为破产冷脸", Priority: 50, Suppressible: true},
	}
	got := lifeFactsWithFallback(facts, true, 2, lifeFact{Kind: "block", Text: "15:00 自由活动", Priority: 10})
	if len(got) != 1 || got[0].Kind != "block" || !got[0].Physical {
		t.Fatalf("fallback facts: %#v", got)
	}
}
