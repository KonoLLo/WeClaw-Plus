package messaging

import (
	"context"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// P1-4b 夜间装配针：缺勤扣薪必须在同一次 runNightlyOnceAt 里落地。
// work_missed 标记由 z_plan（睡过头）或 illness 生产点写入，扣薪由
// work_missed_wage 模块在二者之后执行；金额与 ref_key 都用字面量断言。

const p14bMissedDay = "2026-12-07" // Monday

func p14bSeedWalletJob(t *testing.T, db *store.DB, userID string, balance int64) {
	t.Helper()
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{
		WorldKind: "modern_human", WealthState: "comfortable", Payday: 10, IncomeLevel: "medium",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, userID, store.LifeWallet{
		Currency: "元", BalanceCents: balance, DailyCostCents: 0,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-12-06",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, userID, store.LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 46000, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}
}

func p14bRunNightly(t *testing.T, db *store.DB, stub *proactiveStub, now time.Time) {
	t.Helper()
	runNightlyOnceAt(context.Background(), db,
		func(int64) agent.Agent { return stub },
		time.Local, false,
		func(int64) config.LifeConfig {
			return config.LifeConfig{Enabled: boolPtr(true), Economy: boolPtr(true)}
		},
		now)
}

func p14bWageMisses(t *testing.T, db *store.DB, userID string) []store.LifeTransaction {
	t.Helper()
	txs, err := db.ListLifeTransactions(1, userID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var misses []store.LifeTransaction
	for _, tx := range txs {
		if tx.Category == "wage_miss" {
			misses = append(misses, tx)
		}
	}
	return misses
}

// 针①：z_plan 的睡眠块压掉工作块后，同轮夜间必须扣一天工资。
// 摘掉 lifePostTickModules 里的 work_missed_wage ⇒ 本针红。
func TestP14bNightlySleepOverlapDocksWageOnce(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p14b-sleep", now)
	p14bSeedWalletJob(t, db, userID, 100000)
	_ = db.MarkOXYZJob(1, userID, "y_next", now.Format("2006-01-02"), "done")
	stub := &proactiveStub{reply: `{"activity":"在家","physical_energy":60,
		"profile":{"world_kind":"modern_human"},
		"schedule":[{"start":"08:00","end":"12:00","kind":"睡觉","need":"sleep","title":"睡觉"}]}`}

	p14bRunNightly(t, db, stub, now)

	if got := db.GetOXYZJobStatus(1, userID, store.LifeWorkMissedKind, p14bMissedDay); got != store.LifeWorkMissedSleep {
		t.Fatalf("睡过头未落 work_missed：%q", got)
	}
	misses := p14bWageMisses(t, db, userID)
	if len(misses) != 1 {
		t.Fatalf("wage_miss 流水数=%d, want 1（%+v）", len(misses), misses)
	}
	if misses[0].AmountCents != -2000 || misses[0].RefKey != p14bMissedDay+":wage_miss" {
		t.Fatalf("扣薪流水不对：%+v want amount=-2000 ref=%s:wage_miss", misses[0], p14bMissedDay)
	}
	if misses[0].BalanceAfterCents != 98000 {
		t.Fatalf("扣薪后余额=%d, want 98000", misses[0].BalanceAfterCents)
	}
	wallet, ok, err := db.GetLifeWallet(1, userID)
	if err != nil || !ok || wallet.BalanceCents != 98000 {
		t.Fatalf("钱包余额不对：wallet=%+v ok=%v err=%v", wallet, ok, err)
	}
	if got := db.GetOXYZJobStatus(1, userID, lifeWorkMissedPaidKind, p14bMissedDay); got != "done" {
		t.Fatalf("扣薪成功后应落 work_missed_wage=done：%q", got)
	}
}

// 针②：生病出勤日与睡过头共用同一套负账：同轮夜间扣一天工资。
// 摘掉 markIllnessWorkMissed 或 work_missed_wage ⇒ 本针红。
func TestP14bNightlyIllnessDocksWageOnce(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p14b-illness", now)
	today := now.Format("2006-01-02")
	p14bSeedWalletJob(t, db, userID, 100000)
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	seedP140HealthTrigger(t, db, userID, now)
	stub := &proactiveStub{reply: `{"send":false}`}

	p14bRunNightly(t, db, stub, now)

	state, ok, err := db.GetLifeState(1, userID)
	if err != nil || !ok || state.Illness != "fever" {
		t.Fatalf("health 事件没有产生 fever：state=%+v ok=%v err=%v", state, ok, err)
	}
	if got := db.GetOXYZJobStatus(1, userID, store.LifeWorkMissedKind, p14bMissedDay); got != store.LifeWorkMissedIllness {
		t.Fatalf("生病出勤日未落 work_missed：%q", got)
	}
	misses := p14bWageMisses(t, db, userID)
	if len(misses) != 1 {
		t.Fatalf("wage_miss 流水数=%d, want 1（%+v）", len(misses), misses)
	}
	if misses[0].AmountCents != -2000 || misses[0].RefKey != p14bMissedDay+":wage_miss" {
		t.Fatalf("扣薪流水不对：%+v want amount=-2000 ref=%s:wage_miss", misses[0], p14bMissedDay)
	}
	if misses[0].BalanceAfterCents != 98000 {
		t.Fatalf("扣薪后余额=%d, want 98000", misses[0].BalanceAfterCents)
	}
}

// 针④（负向）：economy=false 时只留缺勤标记，不得动钱包或写扣薪流水。
func TestP14bNightlyEconomyOffKeepsMarkerOnly(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p14b-economy-off", now)
	p14bSeedWalletJob(t, db, userID, 100000)
	_ = db.MarkOXYZJob(1, userID, "y_next", now.Format("2006-01-02"), "done")
	stub := &proactiveStub{reply: `{"activity":"在家","physical_energy":60,
		"profile":{"world_kind":"modern_human"},
		"schedule":[{"start":"08:00","end":"12:00","kind":"睡觉","need":"sleep","title":"睡觉"}]}`}

	runNightlyOnceAt(context.Background(), db,
		func(int64) agent.Agent { return stub },
		time.Local, false,
		func(int64) config.LifeConfig {
			return config.LifeConfig{Enabled: boolPtr(true), Economy: boolPtr(false)}
		},
		now)

	if got := db.GetOXYZJobStatus(1, userID, store.LifeWorkMissedKind, p14bMissedDay); got != store.LifeWorkMissedSleep {
		t.Fatalf("economy=false 仍应落 work_missed 标记：%q", got)
	}
	if misses := p14bWageMisses(t, db, userID); len(misses) != 0 {
		t.Fatalf("economy=false 不得写扣薪流水：%+v", misses)
	}
	wallet, ok, err := db.GetLifeWallet(1, userID)
	if err != nil || !ok || wallet.BalanceCents != 100000 {
		t.Fatalf("economy=false 不得动钱包：wallet=%+v ok=%v err=%v", wallet, ok, err)
	}
	if got := db.GetOXYZJobStatus(1, userID, lifeWorkMissedPaidKind, p14bMissedDay); got != "" {
		t.Fatalf("economy=false 不得占用扣薪键：%q", got)
	}
}

// 针③：同一缺勤日重复跑夜间不得二次扣款；余额不足时只扣到 0，不为负。
func TestP14bNightlyWageMissIsIdempotentAndClamped(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "p14b-floor", now)
	p14bSeedWalletJob(t, db, userID, 500)
	_ = db.MarkOXYZJob(1, userID, "y_next", now.Format("2006-01-02"), "done")
	stub := &proactiveStub{reply: `{"activity":"在家","physical_energy":60,
		"profile":{"world_kind":"modern_human"},
		"schedule":[{"start":"08:00","end":"12:00","kind":"睡觉","need":"sleep","title":"睡觉"}]}`}

	p14bRunNightly(t, db, stub, now)
	p14bRunNightly(t, db, stub, now)

	misses := p14bWageMisses(t, db, userID)
	if len(misses) != 1 {
		t.Fatalf("重复夜间后 wage_miss 流水数=%d, want 1（%+v）", len(misses), misses)
	}
	if misses[0].AmountCents != -500 || misses[0].BalanceAfterCents != 0 {
		t.Fatalf("余额下限未生效：%+v want amount=-500 balance_after=0", misses[0])
	}
	wallet, ok, err := db.GetLifeWallet(1, userID)
	if err != nil || !ok || wallet.BalanceCents != 0 {
		t.Fatalf("余额不得为负：wallet=%+v ok=%v err=%v", wallet, ok, err)
	}
	if got := db.GetOXYZJobStatus(1, userID, lifeWorkMissedPaidKind, p14bMissedDay); got != "done" {
		t.Fatalf("扣薪键未落 done：%q", got)
	}
}
