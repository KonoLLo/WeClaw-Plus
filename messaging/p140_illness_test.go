package messaging

import (
	"context"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func runP140NightlyOnce(t *testing.T, db *store.DB, stub *proactiveStub, now time.Time, cfg config.LifeConfig) {
	t.Helper()
	runNightlyOnceAt(context.Background(), db,
		func(int64) agent.Agent { return stub },
		time.Local, false,
		func(int64) config.LifeConfig { return cfg },
		now)
}

func seedP140HealthEvent(t *testing.T, db *store.DB, userID string, now time.Time, title string) {
	t.Helper()
	today := now.Format("2006-01-02")
	if err := db.InsertZEvents(1, userID, []store.ZEvent{{
		Day: today, Title: title, Kind: "health", Stage: "trigger",
		Status: "active", Weight: 2, ExpiresDay: today,
	}}); err != nil {
		t.Fatal(err)
	}
}

func seedP140HealthTrigger(t *testing.T, db *store.DB, userID string, now time.Time) {
	t.Helper()
	seedP140HealthEvent(t, db, userID, now, "发烧")
}

// P1-40 装配针：夜间循环必须把当天 health trigger 事件落成 life_state.illness。
func TestP140NightlyStartsIllnessFromHealthEvent(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p140-illness", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	seedP140HealthTrigger(t, db, userID, now)
	stub := &proactiveStub{reply: `{"send":false}`}

	runT11NightlyOnce(t, db, stub, now)

	state, ok, err := db.GetLifeState(1, userID)
	if err != nil || !ok {
		t.Fatalf("life_state 没有落库：ok=%v err=%v", ok, err)
	}
	if state.Illness != "fever" {
		t.Fatalf("health 事件没有产生 fever：%+v", state)
	}
	if want := now.AddDate(0, 0, lifeIllnessDurationDays).Format("2006-01-02"); state.IllnessUntilDay != want {
		t.Fatalf("illness_until_day=%q, want %q", state.IllnessUntilDay, want)
	}
	if got := db.GetOXYZJobStatus(1, userID, lifeIllnessStartKind, today); got != "done" {
		t.Fatalf("当天 illness_start 幂等键未占位：%q", got)
	}
}

// 同日清病后不得再次被同一健康事件拉起：幂等键必须挡住第二次。
func TestP140IllnessStartIsIdempotentPerDay(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p140-idem", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	seedP140HealthTrigger(t, db, userID, now)
	stub := &proactiveStub{reply: `{"send":false}`}

	runT11NightlyOnce(t, db, stub, now)
	state, _, err := db.GetLifeState(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	state.Illness = "none"
	state.IllnessUntilDay = ""
	if err := db.SaveLifeState(1, userID, state); err != nil {
		t.Fatal(err)
	}

	runT11NightlyOnce(t, db, stub, now)

	state, _, err = db.GetLifeState(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Illness != "none" || state.IllnessUntilDay != "" {
		t.Fatalf("同日已清病又被同一事件拉起：%+v", state)
	}
}

// 负对照：当天没有 health trigger 时不得凭空生病。
func TestP140NoHealthEventNoIllness(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p140-control", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: `{"send":false}`}

	runT11NightlyOnce(t, db, stub, now)

	state, _, err := db.GetLifeState(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	if lifeIllnessActive(state) {
		t.Fatalf("没有 health trigger 却生病了：%+v", state)
	}
}

// 未愈不叠加：已经有病时，新的 health 事件不得把病程往后拉。
func TestP140ActiveIllnessIsNotExtended(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p140-noextend", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	if err := db.SaveLifeState(1, userID, store.LifeState{
		Hydration: 80, Health: 60, Fatigue: 40,
		Illness: "fever", IllnessUntilDay: "2026-12-07",
	}); err != nil {
		t.Fatal(err)
	}
	seedP140HealthTrigger(t, db, userID, now)
	stub := &proactiveStub{reply: `{"send":false}`}

	runP140NightlyOnce(t, db, stub, now, config.LifeConfig{Economy: boolPtr(false)})

	state, ok, err := db.GetLifeState(1, userID)
	if err != nil || !ok {
		t.Fatalf("life_state 丢失：ok=%v err=%v", ok, err)
	}
	if state.Illness != "fever" || state.IllnessUntilDay != "2026-12-07" {
		t.Fatalf("未愈疾病被新事件延长了：%+v", state)
	}
}

// 生活引擎关闭的账号不得被 health 事件拉起疾病（Enabled 门的负向针）。
func TestP140DisabledLifeDoesNotStartIllness(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p140-disabled", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	seedP140HealthTrigger(t, db, userID, now)
	stub := &proactiveStub{reply: `{"send":false}`}

	runP140NightlyOnce(t, db, stub, now,
		config.LifeConfig{Enabled: boolPtr(false), Economy: boolPtr(false)})

	state, _, err := db.GetLifeState(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	if lifeIllnessActive(state) {
		t.Fatalf("Enabled=false 的账号不应生病：%+v", state)
	}
}

// 生病日出勤日要落 work_missed；economy=false 时只留标记、不动钱。
func TestP140IllnessMarksWorkMissedWithoutEconomy(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local) // Monday
	db, userID := newProactiveEnv(t, "p140-workmissed", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	if _, err := db.SaveLifeJob(1, userID, store.LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 44000, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}
	seedP140HealthTrigger(t, db, userID, now)
	stub := &proactiveStub{reply: `{"send":false}`}

	runP140NightlyOnce(t, db, stub, now, config.LifeConfig{Economy: boolPtr(false)})

	if got := db.GetOXYZJobStatus(1, userID, store.LifeWorkMissedKind, today); got != store.LifeWorkMissedIllness {
		t.Fatalf("生病出勤日未落 work_missed：%q", got)
	}
	if _, ok, err := db.GetLifeWallet(1, userID); err != nil || ok {
		t.Fatalf("economy=false 不应动钱包：ok=%v err=%v", ok, err)
	}
}

// 表外病因不得被代码猜成 cold；保留 other，事实标题仍在 Z 事件里。
func TestP140UnknownHealthEventStaysOther(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p140-other", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	seedP140HealthEvent(t, db, userID, now, "牙疼")
	stub := &proactiveStub{reply: `{"send":false}`}

	runP140NightlyOnce(t, db, stub, now, config.LifeConfig{Economy: boolPtr(false)})

	state, ok, err := db.GetLifeState(1, userID)
	if err != nil || !ok {
		t.Fatalf("life_state 丢失：ok=%v err=%v", ok, err)
	}
	if state.Illness != "other" {
		t.Fatalf("表外 health 事件被伪造了病因：%q", state.Illness)
	}
}
