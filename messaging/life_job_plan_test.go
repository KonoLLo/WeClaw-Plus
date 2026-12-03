package messaging

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestNormalizeLifeJobFallsBack(t *testing.T) {
	job := normalizeLifeJob(&lifeJobOutput{
		Title: "", Kind: "nonsense", IncomeCents: 0, PaydayDay: 31,
		WorkDays: "0,9,x", StartMin: 20 * 60, EndMin: 21 * 60,
	}, store.LifeProfile{RolesJSON: `["值守员"]`})
	if job.Title != "值守员" || job.Kind != "duty" {
		t.Fatalf("job title/kind=%q/%q", job.Title, job.Kind)
	}
	if job.IncomeCents != defaultLifeIncomeCents || job.PaydayDay != 10 {
		t.Fatalf("job income/payday=%d/%d", job.IncomeCents, job.PaydayDay)
	}
	if job.WorkDays != "1,2,3,4,5" || job.StartMin != 540 || job.EndMin != 1080 {
		t.Fatalf("job days/shift=%q/%d-%d", job.WorkDays, job.StartMin, job.EndMin)
	}
}

func TestNormalizeLifeWorkDays(t *testing.T) {
	if got := normalizeLifeWorkDays("1，3 5;7"); got != "1,3,5,7" {
		t.Fatalf("work days=%q", got)
	}
	if got := normalizeLifeWorkDays("0,8,abc"); got != "1,2,3,4,5" {
		t.Fatalf("invalid work days=%q", got)
	}
}

func TestSaveLifeJobPlanLocksAndClearsDegraded(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-job-plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable", RolesJSON: `["值守员"]`}
	if err := db.SaveLifeProfile(1, "u1", profile); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		recordLifeTickResult(db, 1, "u1", lifeTickOutcome{OK: false}, now)
	}
	plan := zPlanOutput{
		Job: &lifeJobOutput{Title: "值守员", Kind: "duty", IncomeCents: 800000, PaydayDay: 10,
			WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080},
		Economy: &lifeEconomyOutput{Currency: "元", DailyCostCents: 8000, RentCents: 250000, RentDay: 1},
	}
	saved, err := saveLifeJobPlan(db, 1, "u1", profile, plan, now)
	if err != nil || !saved {
		t.Fatalf("save job saved=%v err=%v", saved, err)
	}
	outcome := runLifePreSettle(context.Background(), db, config.LifeConfig{}, 1, "u1", now)
	recordLifeTickResult(db, 1, "u1", outcome, now)
	job, ok, err := db.GetActiveLifeJob(1, "u1")
	if err != nil || !ok || job.Status != "active" || job.Title != "值守员" {
		t.Fatalf("job=%#v ok=%v err=%v", job, ok, err)
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeTickDegradedKind, "state"); got != "ok" {
		t.Fatalf("degraded after job creation=%q", got)
	}
	// Second plan must not rewrite the locked job.
	plan.Job.Title = "换掉的工作"
	plan.Job.IncomeCents = 1
	saved, err = saveLifeJobPlan(db, 1, "u1", profile, plan, now)
	if err != nil || saved {
		t.Fatalf("second save saved=%v err=%v", saved, err)
	}
	job, _, _ = db.GetActiveLifeJob(1, "u1")
	if job.Title != "值守员" || job.IncomeCents != 800000 {
		t.Fatalf("locked job changed: %#v", job)
	}
}

func TestWorldChangeMarksJobStale(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-job-world.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{Title: "值守员", Kind: "duty", IncomeCents: 1000,
		PaydayDay: 10, WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentOrigin(1, "u1", store.AgentOrigin{WorldDict: `{"race":"鲸鱼娘"}`}, "first"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentOrigin(1, "u1", store.AgentOrigin{WorldDict: `{"race":"猫娘"}`}, "world change"); err != nil {
		t.Fatal(err)
	}
	job, ok, err := db.GetActiveLifeJob(1, "u1")
	if err != nil || !ok || job.Status != "stale" {
		t.Fatalf("job after world change=%#v ok=%v err=%v", job, ok, err)
	}
}
