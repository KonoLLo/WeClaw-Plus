package messaging

import (
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func assertEveningTitle(t *testing.T, title string, profile store.LifeProfile) {
	t.Helper()
	for _, allowed := range eveningFallbackTitles(profile) {
		if title == allowed {
			return
		}
	}
	t.Fatalf("evening title %q not in %v", title, eveningFallbackTitles(profile))
}

func TestEnsureLifeEveningCoverageFillsTailAndGaps(t *testing.T) {
	profile := store.LifeProfile{WorldKind: "modern_human"}
	tail := ensureLifeEveningCoverage([]store.LifeBlock{
		{BlockID: 1, StartMin: 9 * 60, EndMin: 12 * 60, Title: "值班"},
		{BlockID: 2, StartMin: 12 * 60, EndMin: 18 * 60, Title: "工作"},
	}, "seed:tail", profile)
	if len(tail) != 3 || tail[2].StartMin != 18*60 || tail[2].EndMin != 24*60 {
		t.Fatalf("tail coverage = %+v", tail)
	}
	assertEveningTitle(t, tail[2].Title, profile)
	gap := ensureLifeEveningCoverage([]store.LifeBlock{
		{BlockID: 1, StartMin: 8 * 60, EndMin: 18 * 60, Title: "工作"},
		{BlockID: 2, StartMin: 20 * 60, EndMin: 22 * 60, Title: "看剧"},
	}, "seed:gap", profile)
	if len(gap) != 4 || gap[1].StartMin != 18*60 || gap[1].EndMin != 20*60 || gap[3].StartMin != 22*60 || gap[3].EndMin != 24*60 {
		t.Fatalf("gap coverage = %+v", gap)
	}
	assertEveningTitle(t, gap[1].Title, profile)
	assertEveningTitle(t, gap[3].Title, profile)
	full := ensureLifeEveningCoverage([]store.LifeBlock{{StartMin: 0, EndMin: 24 * 60, Title: "自由活动"}}, "seed:full", profile)
	if len(full) != 1 {
		t.Fatalf("complete day should not be changed: %+v", full)
	}
	if first := eveningFallbackTitle("same", 18*60, profile); first != eveningFallbackTitle("same", 18*60, profile) {
		t.Fatal("fallback title must be stable for the same seed/time")
	}
}

func TestSaveLifePlanAddsEveningCoverage(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	now := time.Now().In(time.Local)
	userID := "account:1/user:evening-u1"
	day := now.Format("2006-01-02")
	if err := saveLifePlan(db, 1, userID, day, zPlanOutput{
		Schedule: []lifeBlockOutput{{Start: "09:00", End: "18:00", Kind: "work", Title: "值班"}},
	}, now); err != nil {
		t.Fatal(err)
	}
	blocks, err := db.ListLifeSchedule(1, userID, day)
	if err != nil || len(blocks) != 2 {
		t.Fatalf("blocks=%+v err=%v", blocks, err)
	}
	last := blocks[len(blocks)-1]
	if last.StartMin != 18*60 || last.EndMin != 24*60 {
		t.Fatalf("evening fallback = %+v", last)
	}
	profile, _, _ := db.GetLifeProfile(1, userID)
	expected := eveningFallbackTitle("1:"+userID+":"+day, 18*60, profile)
	if last.Title != expected {
		t.Fatalf("save path title=%q, want %q", last.Title, expected)
	}
}

func TestNormalizeLifeCalendar(t *testing.T) {
	out := normalizeLifeCalendar([]lifeHolidayOutput{
		{Date: "12-25", Name: "鲸歌节"},
		{Date: "13-01", Name: "非法月"},
		{Date: "2-14", Name: "非严格格式"},
		{Date: "12-25", Name: "重复"},
		{Date: "03-21", Name: "筑基庆"},
		{Date: "06-01", Name: "海祭"},
		{Date: "09-09", Name: "超出上限"},
	})
	if len(out) != 3 || out[0].Date != "12-25" || out[1].Date != "03-21" || out[2].Date != "06-01" {
		t.Fatalf("calendar = %+v", out)
	}
	if got := normalizeLifeCalendar([]lifeHolidayOutput{
		{Date: "02-30", Name: "不存在的日期"},
		{Date: "04-31", Name: "不存在的日期"},
	}); len(got) != 0 {
		t.Fatalf("invalid real dates must be dropped: %+v", got)
	}
}

func TestCalendarNoneSentinelBehavior(t *testing.T) {
	if !lifeCalendarEmpty("") || !lifeCalendarEmpty("[]") {
		t.Fatal("empty calendar should be considered empty")
	}
	if lifeCalendarEmpty(lifeCalendarNone) {
		t.Fatal("__none__ must be treated as locked, not empty")
	}
	if got := calendarLifeHoliday(lifeCalendarNone, time.Now()); got != "" {
		t.Fatalf("__none__ must not produce a holiday: %q", got)
	}
}

func TestLifeCalendarFallbackLocksAfterThreeMisses(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	userID := "account:1/user:calendar-fallback"
	saveLifeProfile(t, db, userID, "comfortable")
	base := time.Date(2026, 12, 2, 4, 0, 0, 0, time.Local)
	for i := 0; i < 3; i++ {
		now := base.AddDate(0, 0, i)
		if err := saveLifePlan(db, 1, userID, now.Format("2006-01-02"), zPlanOutput{
			Profile: &lifeProfileOutput{WorldKind: "deep_sea"},
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	profile, _, _ := db.GetLifeProfile(1, userID)
	if profile.CalendarJSON != lifeCalendarNone {
		t.Fatalf("calendar should lock none after 3 misses: %s", profile.CalendarJSON)
	}
	// 锁定后即使模型再给日历也不能覆盖。
	if err := saveLifePlan(db, 1, userID, "2026-12-05", zPlanOutput{
		Profile: &lifeProfileOutput{
			WorldKind: "deep_sea",
			Calendar:  []lifeHolidayOutput{{Date: "03-21", Name: "鲸歌节"}},
		},
	}, base.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	profile, _, _ = db.GetLifeProfile(1, userID)
	if profile.CalendarJSON != lifeCalendarNone {
		t.Fatalf("none sentinel must stay locked: %s", profile.CalendarJSON)
	}
}

func TestLifePlanCalendarDoesNotOverwriteExisting(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	now := time.Now().In(time.Local)
	userID := "account:1/user:calendar-lock"
	day := now.Format("2006-01-02")
	if err := saveLifePlan(db, 1, userID, day, zPlanOutput{
		Profile: &lifeProfileOutput{
			WorldKind: "deep_sea",
			Calendar:  []lifeHolidayOutput{{Date: "03-21", Name: "鲸歌节"}},
		},
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := saveLifePlan(db, 1, userID, day, zPlanOutput{
		Profile: &lifeProfileOutput{
			WorldKind: "deep_sea",
			Calendar:  []lifeHolidayOutput{{Date: "04-04", Name: "深渊节"}},
		},
	}, now); err != nil {
		t.Fatal(err)
	}
	profile, _, _ := db.GetLifeProfile(1, userID)
	if !strings.Contains(profile.CalendarJSON, "鲸歌节") || strings.Contains(profile.CalendarJSON, "深渊节") {
		t.Fatalf("calendar must not be overwritten: %s", profile.CalendarJSON)
	}
}

func TestSaveLifePlanPersistsCustomCalendar(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	now := time.Now().In(time.Local)
	userID := "account:1/user:calendar-u1"
	if err := saveLifePlan(db, 1, userID, now.Format("2006-01-02"), zPlanOutput{
		Profile: &lifeProfileOutput{
			WorldKind: "deep_sea",
			Calendar:  []lifeHolidayOutput{{Date: "03-21", Name: "鲸歌节"}},
		},
	}, now); err != nil {
		t.Fatal(err)
	}
	profile, ok, err := db.GetLifeProfile(1, userID)
	if err != nil || !ok || !strings.Contains(profile.CalendarJSON, "鲸歌节") {
		t.Fatalf("profile=%+v ok=%v err=%v", profile, ok, err)
	}
	if got := lifeHolidayFor(profile, time.Date(2026, 3, 21, 9, 0, 0, 0, time.Local)); got != "鲸歌节" {
		t.Fatalf("holiday = %q, want 鲸歌节", got)
	}
}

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
	if err != nil || len(blocks) != 2 || blocks[0].Title != "数据海沟值班" {
		t.Fatalf("blocks = %+v err=%v", blocks, err)
	}
	if blocks[1].EndMin != 24*60 {
		t.Fatalf("evening fallback = %+v", blocks[1])
	}
	assertEveningTitle(t, blocks[1].Title, profile)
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

func TestSecretUnlockCooldownDropsNewSecrets(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	now := time.Now().In(time.Local)
	userID := "account:1/user:secret-cd1"
	day := now.Format("2006-01-02")
	if err := db.MarkOXYZJob(1, userID, "secret_unlock", "last", "done"); err != nil {
		t.Fatal(err)
	}
	if err := saveLifePlan(db, 1, userID, day, zPlanOutput{
		PrivateFacts: []lifePrivateFactOutput{{Text: "刚解锁后又冒出的新秘密", Visibility: "secret"}},
	}, now); err != nil {
		t.Fatal(err)
	}
	facts, err := db.ListLifePrivateFacts(1, userID)
	if err != nil || len(facts) != 0 {
		t.Fatalf("new secret must be dropped during cooldown: %#v err=%v", facts, err)
	}
}

func TestSecretUnlockCooldownExpires(t *testing.T) {
	h, db := newLifeHandler(t)
	_ = h
	now := time.Now().In(time.Local)
	userID := "account:1/user:secret-cd2"
	day := now.Format("2006-01-02")
	if err := db.MarkOXYZJob(1, userID, "secret_unlock", "last", "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE oxyz_job_state SET updated_at=?
		WHERE account_id=? AND user_id=? AND kind='secret_unlock' AND period_key='last'`,
		now.Add(-8*24*time.Hour).Unix(), 1, userID); err != nil {
		t.Fatal(err)
	}
	if err := saveLifePlan(db, 1, userID, day, zPlanOutput{
		PrivateFacts: []lifePrivateFactOutput{{Text: "冷却结束后的新秘密", Visibility: "secret"}},
	}, now); err != nil {
		t.Fatal(err)
	}
	facts, err := db.ListLifePrivateFacts(1, userID)
	if err != nil || len(facts) != 1 || facts[0].Visibility != "secret" {
		t.Fatalf("secret should be allowed after cooldown: %#v err=%v", facts, err)
	}
}

func TestMergeLifePrivateFactsKeepsUnlockedVisibility(t *testing.T) {
	now := time.Now()
	oldFacts := []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "familiar", CreatedAt: now.Add(-time.Hour)},
	}
	newFacts := []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret", CreatedAt: now},
	}
	out := mergeLifePrivateFacts(oldFacts, newFacts, nil, now)
	if len(out) != 1 || out[0].Visibility != "familiar" {
		t.Fatalf("unlocked fact must not be re-secreted: %+v", out)
	}
}
