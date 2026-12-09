package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestRunClaimedOXYZJobClearsOnFailureAndRetries(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "claim-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	calls := 0
	run := func() error {
		calls++
		if calls == 1 {
			return errors.New("side effect failed")
		}
		return nil
	}

	claimed, err := db.RunClaimedOXYZJobAt(1, "u1", "demo", "2026-12-06", now, run)
	if err == nil || !claimed {
		t.Fatalf("失败应返回错误且已占位：claimed=%v err=%v", claimed, err)
	}
	if got := db.GetOXYZJobStatus(1, "u1", "demo", "2026-12-06"); got != "" {
		t.Fatalf("失败后占位应清掉：%q", got)
	}

	claimed, err = db.RunClaimedOXYZJobAt(1, "u1", "demo", "2026-12-06", now, run)
	if err != nil || !claimed {
		t.Fatalf("同日重试应成功：claimed=%v err=%v", claimed, err)
	}
	if got := db.GetOXYZJobStatus(1, "u1", "demo", "2026-12-06"); got != "done" {
		t.Fatalf("成功后应为 done：%q", got)
	}

	claimed, err = db.RunClaimedOXYZJobAt(1, "u1", "demo", "2026-12-06", now, run)
	if err != nil || claimed {
		t.Fatalf("已 done 不应再执行：claimed=%v err=%v", claimed, err)
	}
}

func TestSettleLifeDayDocksOneWageSharePerMissedDay(t *testing.T) {
	for _, status := range []string{LifeWorkMissedSleep, LifeWorkMissedIllness} {
		t.Run(status, func(t *testing.T) {
			db, err := Open(filepath.Join(t.TempDir(), "miss-"+status+".db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			user := "u1"
			day := "2026-12-04" // Friday
			if err := db.SaveLifeProfile(1, user, LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
				t.Fatal(err)
			}
			if err := db.SaveLifeWallet(1, user, LifeWallet{
				Currency: "元", BalanceCents: 100000, DailyCostCents: 1000,
				RentCents: 0, RentDay: 1, LastSettledDay: "2026-12-03",
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.SaveLifeJob(1, user, LifeJob{
				Title: "值守", Kind: "duty", IncomeCents: 50000, PaydayDay: 10,
				WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.MarkOXYZJob(1, user, LifeWorkMissedKind, day, status); err != nil {
				t.Fatal(err)
			}

			last, days, err := db.SettleLifeThrough(context.Background(), 1, user, day, 7)
			if err != nil || last != day || days != 1 {
				t.Fatalf("settle last=%q days=%d err=%v", last, days, err)
			}
			dayTime, _ := time.Parse("2006-01-02", day)
			want := -(50000 / int64(lifeWorkDaysInMonth(LifeJob{WorkDays: "1,2,3,4,5"}, dayTime)))
			txs, err := db.ListLifeTransactions(1, user, 20)
			if err != nil {
				t.Fatal(err)
			}
			misses := 0
			for _, tx := range txs {
				if tx.Category != "wage_miss" {
					continue
				}
				misses++
				if tx.AmountCents != want || tx.RefKey != day+":wage_miss" {
					t.Fatalf("扣薪流水不对：%+v want amount=%d ref=%s", tx, want, day+":wage_miss")
				}
			}
			if misses != 1 {
				t.Fatalf("wage_miss 流水数=%d, want 1（txs=%+v）", misses, txs)
			}

			if _, days, err = db.SettleLifeThrough(context.Background(), 1, user, day, 7); err != nil || days != 0 {
				t.Fatalf("重复结算应幂等：days=%d err=%v", days, err)
			}
			txs, _ = db.ListLifeTransactions(1, user, 20)
			misses = 0
			for _, tx := range txs {
				if tx.Category == "wage_miss" {
					misses++
				}
			}
			if misses != 1 {
				t.Fatalf("重复结算后 wage_miss 流水数=%d, want 1", misses)
			}
		})
	}
}

func TestSettleLifeDayWageMissNeverGoesNegative(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "miss-negative.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user := "u1"
	day := "2026-12-04"
	if err := db.SaveLifeProfile(1, user, LifeProfile{WorldKind: "modern_human", WealthState: "broke"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, user, LifeWallet{
		Currency: "元", BalanceCents: 1000, DailyCostCents: 500,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-12-03",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, user, LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 50000, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkOXYZJob(1, user, LifeWorkMissedKind, day, LifeWorkMissedSleep); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SettleLifeThrough(context.Background(), 1, user, day, 7); err != nil {
		t.Fatal(err)
	}
	wallet, ok, err := db.GetLifeWallet(1, user)
	if err != nil || !ok {
		t.Fatalf("wallet ok=%v err=%v", ok, err)
	}
	if wallet.BalanceCents < 0 {
		t.Fatalf("扣薪把余额扣成负数：%d", wallet.BalanceCents)
	}
}
