package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestLifeEconomySchemaAndWalletMigration(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "economy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if !hasColumnDB(db.memDB(), "life_profile", "home_json") {
		t.Fatal("life_profile missing home_json")
	}
	if !hasColumnDB(db.memDB(), "life_profile", "items_json") {
		t.Fatal("life_profile missing items_json")
	}

	wallet, err := db.EnsureLifeWallet(1, "u1", LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}, "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	burn := lifeDailyCostDefault + lifeRentDefault/30
	if wallet.BalanceCents != 15*burn {
		t.Fatalf("balance=%d, want %d", wallet.BalanceCents, 15*burn)
	}
	if wallet.LastSettledDay != "2026-12-02" {
		t.Fatalf("last settled=%q", wallet.LastSettledDay)
	}
	if wallet.Currency != LifeCurrencyDefault {
		t.Fatalf("currency=%q", wallet.Currency)
	}
}

func TestDeriveLifeWealthState(t *testing.T) {
	burn := lifeDailyCostDefault + lifeRentDefault/30
	cases := []struct {
		balance int64
		want    string
	}{
		{0, "broke"},
		{3 * burn, "tight"},
		{15 * burn, "comfortable"},
		{45 * burn, "rich"},
	}
	for _, c := range cases {
		if got := DeriveLifeWealthState(c.balance, lifeDailyCostDefault, lifeRentDefault); got != c.want {
			t.Errorf("balance %d => %s, want %s", c.balance, got, c.want)
		}
	}
	if got := DeriveLifeWealthState(0, 0, 0); got != "broke" {
		t.Errorf("zero balance with zero burn => %s, want broke", got)
	}
	if got := DeriveLifeWealthState(100, 0, 0); got != "rich" {
		t.Errorf("positive balance with zero burn => %s, want rich", got)
	}
}

func TestSettleLifeDaySalaryRentAndIdempotency(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "settle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.SaveLifeProfile(1, "u1", LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, "u1", LifeWallet{
		Currency: "元", BalanceCents: 100000, DailyCostCents: 1000,
		RentCents: 3000, RentDay: 2, LastSettledDay: "2025-12-31",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, "u1", LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 50000, PaydayDay: 2,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}

	last, days, err := db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-02", 7)
	if err != nil {
		t.Fatal(err)
	}
	if last != "2026-01-02" || days != 2 {
		t.Fatalf("last=%q days=%d", last, days)
	}
	wallet, ok, err := db.GetLifeWallet(1, "u1")
	if err != nil || !ok {
		t.Fatalf("wallet ok=%v err=%v", ok, err)
	}
	// 100000 - 1000(day1 food) - 1000(day2 food) - 3000(rent) + 50000(salary)
	if wallet.BalanceCents != 145000 {
		t.Fatalf("balance=%d, want 145000", wallet.BalanceCents)
	}
	txs, err := db.ListLifeTransactions(1, "u1", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(txs) != 4 {
		t.Fatalf("transactions=%d, want 4", len(txs))
	}

	last, days, err = db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-02", 7)
	if err != nil {
		t.Fatal(err)
	}
	if last != "2026-01-02" || days != 0 {
		t.Fatalf("second settle last=%q days=%d", last, days)
	}
	wallet, _, _ = db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 145000 {
		t.Fatalf("balance after duplicate=%d", wallet.BalanceCents)
	}
	txs, _ = db.ListLifeTransactions(1, "u1", 20)
	if len(txs) != 4 {
		t.Fatalf("transactions after duplicate=%d", len(txs))
	}
}

func TestSettleLifeCapsAtSevenDays(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeWallet(1, "u1", LifeWallet{
		Currency: "元", BalanceCents: 100000, DailyCostCents: 1000,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	last, days, err := db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-20", 99)
	if err != nil {
		t.Fatal(err)
	}
	if last != "2026-01-20" || days != 7 {
		t.Fatalf("last=%q days=%d, want 2026-01-20/7", last, days)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 93000 {
		t.Fatalf("balance=%d, want 93000", wallet.BalanceCents)
	}
}

func TestSettleLifeCursorAdvancesAfterCapFailure(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "cap-fail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeWallet(1, "u1", LifeWallet{
		Currency: "元", BalanceCents: 100000, DailyCostCents: 1000,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	oldHook := settleLifeDayHook
	settleLifeDayHook = func(_ int64, _ string, day string) error {
		if day == "2026-01-14" {
			return errors.New("fail first capped day")
		}
		return nil
	}
	t.Cleanup(func() { settleLifeDayHook = oldHook })

	last, days, err := db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-20", 7)
	if err == nil || days != 0 || last != "2026-01-13" {
		t.Fatalf("capped failure last=%q days=%d err=%v, want cursor 2026-01-13", last, days, err)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.LastSettledDay != "2026-01-13" {
		t.Fatalf("cursor=%q, want 2026-01-13 (throughDay-7)", wallet.LastSettledDay)
	}

	settleLifeDayHook = nil
	last, days, err = db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-20", 7)
	if err != nil || days != 7 || last != "2026-01-20" {
		t.Fatalf("resume after cap last=%q days=%d err=%v", last, days, err)
	}
}

func TestSettleLifeStopsAtFailedDayAndResumes(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "resume.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeWallet(1, "u1", LifeWallet{
		Currency: "元", BalanceCents: 10000, DailyCostCents: 1000,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	oldHook := settleLifeDayHook
	settleLifeDayHook = func(_ int64, _ string, day string) error {
		if day == "2026-01-04" {
			return errors.New("simulated day 4 failure")
		}
		return nil
	}
	t.Cleanup(func() { settleLifeDayHook = oldHook })

	last, days, err := db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-06", 7)
	if err == nil || days != 2 || last != "2026-01-03" {
		t.Fatalf("failed settle last=%q days=%d err=%v", last, days, err)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.LastSettledDay != "2026-01-03" || wallet.BalanceCents != 8000 {
		t.Fatalf("wallet after failure last=%q balance=%d", wallet.LastSettledDay, wallet.BalanceCents)
	}

	settleLifeDayHook = nil
	last, days, err = db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-06", 7)
	if err != nil || days != 3 || last != "2026-01-06" {
		t.Fatalf("resume last=%q days=%d err=%v", last, days, err)
	}
	wallet, _, _ = db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 5000 {
		t.Fatalf("balance after resume=%d, want 5000", wallet.BalanceCents)
	}
}

func TestSettleLifeClampsAtZero(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "zero.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeWallet(1, "u1", LifeWallet{
		Currency: "元", BalanceCents: 500, DailyCostCents: 1000,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-02", 7); err != nil {
		t.Fatal(err)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 0 {
		t.Fatalf("balance=%d, want 0", wallet.BalanceCents)
	}
	txs, _ := db.ListLifeTransactions(1, "u1", 5)
	if len(txs) != 1 || txs[0].AmountCents != -500 {
		t.Fatalf("unexpected transactions: %#v", txs)
	}
}

func TestLifeJobCacheInvalidatesOnSave(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "job-cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SaveLifeJob(1, "u1", LifeJob{Title: "旧工作", Kind: "duty", IncomeCents: 1000,
		PaydayDay: 10, WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080}); err != nil {
		t.Fatal(err)
	}
	job, ok, err := db.GetActiveLifeJobCached(1, "u1", time.Hour)
	if err != nil || !ok || job.Title != "旧工作" {
		t.Fatalf("first cached job=%#v ok=%v err=%v", job, ok, err)
	}
	if _, err := db.SaveLifeJob(1, "u1", LifeJob{Title: "新工作", Kind: "duty", IncomeCents: 2000,
		PaydayDay: 10, WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080}); err != nil {
		t.Fatal(err)
	}
	job, ok, err = db.GetActiveLifeJobCached(1, "u1", time.Hour)
	if err != nil || !ok || job.Title != "新工作" {
		t.Fatalf("cache did not invalidate: %#v ok=%v err=%v", job, ok, err)
	}
}

func TestActiveLifeJobCacheIsScopedPerDB(t *testing.T) {
	first, err := Open(filepath.Join(t.TempDir(), "cache-first.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(filepath.Join(t.TempDir(), "cache-second.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := first.SaveLifeJob(1, "u1", LifeJob{Title: "旧工作", Kind: "duty", IncomeCents: 1000,
		PaydayDay: 10, WorkDays: "1", StartMin: 540, EndMin: 1080}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := first.GetActiveLifeJobCached(1, "u1", time.Hour); err != nil || !ok {
		t.Fatalf("first cache seed ok=%v err=%v", ok, err)
	}
	if job, ok, err := second.GetActiveLifeJobCached(1, "u1", time.Hour); err != nil || ok {
		t.Fatalf("second DB leaked cached job: %#v ok=%v err=%v", job, ok, err)
	}
}

func TestSettleLifeKeepsAccountsIsolated(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "isolation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, account := range []int64{1, 2} {
		if err := db.SaveLifeWallet(account, "u1", LifeWallet{
			Currency: "元", BalanceCents: 10000, DailyCostCents: 1000,
			RentCents: 0, RentDay: 1, LastSettledDay: "2026-01-01",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.SettleLifeThrough(context.Background(), 1, "u1", "2026-01-02", 7); err != nil {
		t.Fatal(err)
	}
	w1, _, _ := db.GetLifeWallet(1, "u1")
	w2, _, _ := db.GetLifeWallet(2, "u1")
	if w1.BalanceCents != 9000 || w2.BalanceCents != 10000 {
		t.Fatalf("account isolation broken: acc1=%d acc2=%d", w1.BalanceCents, w2.BalanceCents)
	}
}
