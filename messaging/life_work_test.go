package messaging

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestEnsureLifeWorkBlockInsertsAndTrims(t *testing.T) {
	blocks := []store.LifeBlock{
		{BlockID: 1, StartMin: 0, EndMin: 480, Kind: "sleep", Need: "sleep", Title: "睡觉"},
		{BlockID: 2, StartMin: 720, EndMin: 780, Kind: "meal", Need: "meal", Title: "午饭"},
	}
	job := store.LifeJob{Status: "active", Title: "值守员", WorkDays: "1", StartMin: 540, EndMin: 1080}
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) // Monday
	got, missed := ensureLifeWorkBlock(blocks, job, day)
	if missed {
		t.Fatal("unexpected sleep miss")
	}
	var foundWork, foundSleep bool
	for _, block := range got {
		if block.Kind == "work" {
			foundWork = true
		}
		if lifeSleepBlock(block) {
			foundSleep = true
		}
		if block.Kind == "meal" {
			t.Fatal("meal block should be trimmed by work")
		}
	}
	if !foundWork || !foundSleep || len(got) > 16 {
		t.Fatalf("work/sleep missing or cap exceeded: %#v", got)
	}
}

func TestEnsureLifeWorkBlockSkipsSleepOverlap(t *testing.T) {
	blocks := []store.LifeBlock{
		{BlockID: 1, StartMin: 480, EndMin: 720, Kind: "sleep", Need: "sleep", Title: "睡觉"},
	}
	job := store.LifeJob{Status: "active", Title: "值守员", WorkDays: "1", StartMin: 540, EndMin: 1080}
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	got, missed := ensureLifeWorkBlock(blocks, job, day)
	if !missed {
		t.Fatal("expected sleep miss")
	}
	for _, block := range got {
		if block.Kind == "work" {
			t.Fatal("work block must not replace sleep")
		}
	}
}

func TestEnsureLifeWorkBlockCapsWithoutDroppingWorkOrSleep(t *testing.T) {
	blocks := []store.LifeBlock{{BlockID: 1, StartMin: 0, EndMin: 60, Kind: "sleep", Need: "sleep", Title: "睡觉"}}
	for i := 0; i < 20; i++ {
		start := 120 + i*30
		blocks = append(blocks, store.LifeBlock{BlockID: i + 2, StartMin: start, EndMin: start + 20, Kind: "leisure", Title: "发呆"})
	}
	job := store.LifeJob{Status: "active", Title: "值守员", WorkDays: "1", StartMin: 540, EndMin: 1080}
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	got, _ := ensureLifeWorkBlock(blocks, job, day)
	if len(got) > 16 {
		t.Fatalf("blocks=%d, want <=16", len(got))
	}
	var foundWork, foundSleep bool
	for _, block := range got {
		if block.Kind == "work" {
			foundWork = true
		}
		if lifeSleepBlock(block) {
			foundSleep = true
		}
	}
	if !foundWork || !foundSleep {
		t.Fatalf("work/sleep dropped: %#v", got)
	}
}

func TestComposeLifeSnapshotDegradedBudget(t *testing.T) {
	longPhysical := lifeFact{Kind: "fever", Text: strings.Repeat("发烧因为昨天淋了冷雨", 12), Priority: 100, Physical: true}
	line := composeLifeSnapshotLine([]lifeFact{longPhysical}, true, "", time.Now())
	if strings.Contains(line, "最近生活状态有点模糊") {
		t.Fatalf("degraded must yield to hard fact: %q", line)
	}
	if !strings.Contains(line, "发烧") {
		t.Fatalf("hard fact missing: %q", line)
	}
	short := lifeFact{Kind: "work", Text: "今天白班，18:00 下班", Priority: 60, Physical: true}
	line = composeLifeSnapshotLine([]lifeFact{short}, true, "", time.Now())
	if !strings.Contains(line, "最近生活状态有点模糊") || !strings.Contains(line, "今天白班") {
		t.Fatalf("degraded+short fact missing: %q", line)
	}
}

func TestSaveLifePlanMarksMissedWork(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-work-missed.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable", RolesJSON: `["值守员"]`}
	if err := db.SaveLifeProfile(1, "u1", profile); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{Title: "值守员", Kind: "duty", IncomeCents: 800000,
		PaydayDay: 10, WorkDays: "1", StartMin: 540, EndMin: 1080}); err != nil {
		t.Fatal(err)
	}
	day := "2026-12-07" // Monday
	now := time.Date(2026, 12, 7, 4, 5, 0, 0, time.UTC)
	plan := zPlanOutput{Schedule: []lifeBlockOutput{
		{Start: "08:00", End: "12:00", Kind: "睡觉", Need: "sleep", Title: "睡觉"},
	}}
	if err := saveLifePlan(db, 1, "u1", day, plan, now); err != nil {
		t.Fatal(err)
	}
	if got := db.GetOXYZJobStatus(1, "u1", "work_missed", day); got != "sleep_overlap" {
		t.Fatalf("work_missed=%q, want sleep_overlap", got)
	}
}

func TestLifePickDramaSkipsWorkFactWhenMissed(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-work-fact.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable", Payday: 1, RolesJSON: `["值守员"]`}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{Title: "值守员", Kind: "duty", IncomeCents: 800000,
		PaydayDay: 10, WorkDays: "1", StartMin: 540, EndMin: 1080}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC) // Monday
	drama := h.lifePickDrama(1, "u1", profile, store.LifeState{}, store.LifeBlock{Title: "自由活动"}, true, lifeSocialView{}, now, false)
	if drama.Kind != "work" {
		t.Fatalf("work fact missing before missed marker: %#v", drama)
	}
	if err := db.MarkOXYZJob(1, "u1", "work_missed", "2026-12-07", "sleep_overlap"); err != nil {
		t.Fatal(err)
	}
	drama = h.lifePickDrama(1, "u1", profile, store.LifeState{}, store.LifeBlock{Title: "自由活动"}, true, lifeSocialView{}, now, false)
	if drama.Kind == "work" || strings.Contains(drama.Text, "白班") {
		t.Fatalf("missed work day still produced work fact: %#v", drama)
	}
}

func TestLifeWorkHelpers(t *testing.T) {
	job := store.LifeJob{StartMin: 9 * 60, EndMin: 18 * 60, WorkDays: "1,3,5"}
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	if !lifeJobWorksOn(job, monday) {
		t.Fatal("Monday should be a work day")
	}
	if got := lifeWorkShiftText(job); !strings.Contains(got, "白班") || !strings.Contains(got, "18:00") {
		t.Fatalf("shift text=%q", got)
	}
}

func TestSaveLifeJobPlanStaleTimeoutUsesDefaultJob(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-stale-job.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := store.LifeProfile{WorldKind: "xianxia", WealthState: "comfortable", RolesJSON: `["修士"]`}
	if err := db.SaveLifeProfile(1, "u1", profile); err != nil {
		t.Fatal(err)
	}
	old := store.LifeJob{Title: "旧工作", Kind: "duty", IncomeCents: 1000,
		PaydayDay: 10, WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
		CreatedAt: time.Now().Add(-4 * 24 * time.Hour)}
	if _, err := db.SaveLifeJob(1, "u1", old); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkLifeJobsStale(1, "u1"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	saved, err := saveLifeJobPlan(db, 1, "u1", profile, zPlanOutput{}, now)
	if err != nil || !saved {
		t.Fatalf("stale timeout saved=%v err=%v", saved, err)
	}
	job, ok, err := db.GetActiveLifeJob(1, "u1")
	if err != nil || !ok || job.Status != "active" || job.Title != "临时零工" {
		t.Fatalf("default job=%#v ok=%v err=%v", job, ok, err)
	}
}
