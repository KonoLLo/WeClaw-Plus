package messaging

import (
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestNormalizeLifeScheduleSplitsMidnightAndDropsOverlap(t *testing.T) {
	blocks := normalizeLifeSchedule([]lifeBlockOutput{
		{Start: "09:00", End: "12:00", Kind: "work", Title: "值班"},
		{Start: "11:30", End: "13:00", Kind: "meal", Title: "重叠应丢"},
		{Start: "23:00", End: "01:00", Kind: "sleep", Title: "睡觉"},
		{Start: "bad", End: "10:00", Kind: "x", Title: "非法应丢"},
	}, 16, nil)
	if len(blocks) != 3 {
		t.Fatalf("blocks = %+v", blocks)
	}
	if blocks[0].StartMin != 0 || blocks[0].EndMin != 60 {
		t.Fatalf("midnight block = %+v", blocks[0])
	}
	if blocks[2].StartMin != 23*60 || blocks[2].EndMin != 24*60 {
		t.Fatalf("late block = %+v", blocks[2])
	}
}

func TestSaveLifePlanPersistsWorldProfileAndSchedule(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	userID := "account:1/user:plan-u1"
	day := "2026-12-01"
	err := saveLifePlan(db, 1, userID, day, zPlanOutput{
		Profile: &lifeProfileOutput{
			WorldKind: "deep_sea", Roles: []string{"数据海沟值班员"},
			Resources:    map[string]string{"currency": "贝壳币"},
			Needs:        map[string]bool{"hydration": true},
			RoutineHints: "潮汐作息",
		},
		Schedule: []lifeBlockOutput{
			{Start: "09:00", End: "12:00", Kind: "work", Title: "数据海沟值班"},
		},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	profile, ok, err := db.GetLifeProfile(1, userID)
	if err != nil || !ok {
		t.Fatalf("profile: %v %v", ok, err)
	}
	if profile.WorldKind != "deep_sea" || !strings.Contains(profile.RolesJSON, "数据海沟值班员") {
		t.Fatalf("profile = %+v", profile)
	}
	blocks, err := db.ListLifeSchedule(1, userID, day)
	if err != nil || len(blocks) != 1 || blocks[0].Title != "数据海沟值班" {
		t.Fatalf("blocks = %+v err=%v", blocks, err)
	}
}

func TestLifePlanDoesNotCreateDataWithoutProfileOrSchedule(t *testing.T) {
	_, db := newLifeHandler(t)
	userID := "account:1/user:plan-u2"
	if err := saveLifePlan(db, 1, userID, "2026-12-01", zPlanOutput{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.GetLifeProfile(1, userID); ok {
		t.Fatal("empty plan must not create a profile")
	}
	var _ store.LifeBlock
}

func TestSaveLifePlanPersistsSocialAndPrivateFacts(t *testing.T) {
	_, db := newLifeHandler(t)
	userID := "account:1/user:plan-social"
	err := saveLifePlan(db, 1, userID, "2026-12-01", zPlanOutput{
		SocialTies: []lifeSocialTieOutput{
			{Name: "小磷", Role: "朋友", Closeness: 88, Obligation: "今晚去礁群", Visibility: "familiar"},
		},
		PrivateFacts: []lifePrivateFactOutput{
			{Text: "她欠了三个月房租", Visibility: "secret"},
		},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ties, err := db.ListLifeSocialTies(1, userID)
	if err != nil || len(ties) != 1 || ties[0].Name != "小磷" {
		t.Fatalf("ties = %+v err=%v", ties, err)
	}
	facts, err := db.ListLifePrivateFacts(1, userID)
	if err != nil || len(facts) != 1 || facts[0].Visibility != "secret" {
		t.Fatalf("facts = %+v err=%v", facts, err)
	}
}

func TestSaveLifePlanMergesStableRelationsAndSecret(t *testing.T) {
	_, db := newLifeHandler(t)
	userID := "account:1/user:plan-merge"
	now := time.Now()
	if err := db.ReplaceLifeSocialTies(1, userID, []store.LifeSocialTie{
		{Name: "小磷", Role: "朋友", UpdatedAt: now.Add(-6 * 24 * time.Hour)},
		{Name: "旧同事", Role: "同事", UpdatedAt: now.Add(-8 * 24 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret", CreatedAt: now.Add(-2 * 24 * time.Hour)},
		{Text: "多年以前的旧事", Visibility: "familiar", CreatedAt: now.Add(-8 * 24 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	err := saveLifePlan(db, 1, userID, "2026-12-01", zPlanOutput{
		SocialTies: []lifeSocialTieOutput{{Name: "新朋友", Role: "朋友"}},
		PrivateFacts: []lifePrivateFactOutput{
			{Text: "新的一条心事", Visibility: "familiar"},
			{Text: "新秘密", Visibility: "secret"},
		},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	ties, _ := db.ListLifeSocialTies(1, userID)
	names := map[string]bool{}
	for _, tie := range ties {
		names[tie.Name] = true
	}
	if !names["小磷"] || names["旧同事"] || !names["新朋友"] {
		t.Fatalf("ties merge = %+v", ties)
	}
	facts, _ := db.ListLifePrivateFacts(1, userID)
	secretCount := 0
	hasOldSecret, hasNewSecret, hasOldFact := false, false, false
	for _, fact := range facts {
		if fact.Visibility == "secret" {
			secretCount++
		}
		switch fact.Text {
		case "她欠了三个月房租":
			hasOldSecret = true
		case "新秘密":
			hasNewSecret = true
		case "多年以前的旧事":
			hasOldFact = true
		}
	}
	if secretCount != 1 || !hasOldSecret || hasNewSecret || hasOldFact {
		t.Fatalf("facts merge = %+v", facts)
	}
}
