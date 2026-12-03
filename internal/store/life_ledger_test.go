package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func openLifeLedgerDB(t *testing.T, name string) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.SaveLifeProfile(1, "u1", LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, "u1", LifeWallet{
		Currency: "元", BalanceCents: 10000, DailyCostCents: 1000,
		RentCents: 3000, RentDay: 1, LastSettledDay: "2026-12-01",
	}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestApplyLifeLedgerCreditAndDebit(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger.db")
	ctx := context.Background()
	if wallet, applied, err := db.ApplyLifeLedger(ctx, 1, "u1", LifeLedgerEntry{
		Day: "2026-12-03", AmountCents: 5000, Category: "salary", RefKey: "credit",
	}); err != nil || !applied || wallet.BalanceCents != 15000 {
		t.Fatalf("credit wallet=%#v applied=%v err=%v", wallet, applied, err)
	}
	if wallet, applied, err := db.ApplyLifeLedger(ctx, 1, "u1", LifeLedgerEntry{
		Day: "2026-12-03", AmountCents: -2000, Category: "purchase", RefKey: "debit",
	}); err != nil || !applied || wallet.BalanceCents != 13000 {
		t.Fatalf("debit wallet=%#v applied=%v err=%v", wallet, applied, err)
	}
	if txs, err := db.ListLifeTransactions(1, "u1", 10); err != nil || len(txs) != 2 {
		t.Fatalf("transactions=%#v err=%v", txs, err)
	}
}

func TestApplyLifeLedgerDuplicateRefIdempotent(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-duplicate.db")
	ctx := context.Background()
	entry := LifeLedgerEntry{Day: "2026-12-03", AmountCents: -2000, Category: "medicine", RefKey: "same", StrictDebit: true}
	if _, applied, err := db.ApplyLifeLedger(ctx, 1, "u1", entry); err != nil || !applied {
		t.Fatalf("first applied=%v err=%v", applied, err)
	}
	if wallet, applied, err := db.ApplyLifeLedger(ctx, 1, "u1", entry); err != nil || applied || wallet.BalanceCents != 8000 {
		t.Fatalf("duplicate wallet=%#v applied=%v err=%v", wallet, applied, err)
	}
	if txs, _ := db.ListLifeTransactions(1, "u1", 10); len(txs) != 1 {
		t.Fatalf("duplicate produced %d transactions", len(txs))
	}
}

func TestApplyLifeLedgerConcurrentNoLostUpdate(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-concurrent.db")
	ctx := context.Background()
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := db.ApplyLifeLedger(ctx, 1, "u1", LifeLedgerEntry{
				Day: "2026-12-03", AmountCents: 100, Category: "test",
				RefKey: "concurrent-" + string(rune('a'+i)),
			})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 10800 {
		t.Fatalf("lost update: balance=%d", wallet.BalanceCents)
	}
}

func TestApplyLifeLedgerStrictDebitInsufficient(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-strict.db")
	_, applied, err := db.ApplyLifeLedger(context.Background(), 1, "u1", LifeLedgerEntry{
		Day: "2026-12-03", AmountCents: -20000, Category: "purchase",
		RefKey: "too-expensive", StrictDebit: true,
	})
	if !errors.Is(err, ErrLifeLedgerInsufficient) || applied {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 10000 {
		t.Fatalf("strict debit partially charged: %d", wallet.BalanceCents)
	}
	if txs, _ := db.ListLifeTransactions(1, "u1", 10); len(txs) != 0 {
		t.Fatalf("insufficient debit wrote transaction: %#v", txs)
	}
}

func TestApplyLifeLedgerGiftZeroTrace(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-gift.db")
	wallet, applied, err := db.ApplyLifeLedger(context.Background(), 1, "u1", LifeLedgerEntry{
		Day: "2026-12-03", AmountCents: 0, Category: "gift",
		RefKey: "gift-1", AllowZero: true,
	})
	if err != nil || !applied || wallet.BalanceCents != 10000 {
		t.Fatalf("gift wallet=%#v applied=%v err=%v", wallet, applied, err)
	}
	if txs, _ := db.ListLifeTransactions(1, "u1", 10); len(txs) != 1 || txs[0].Category != "gift" {
		t.Fatalf("gift trace missing: %#v", txs)
	}
}

func TestDeadletterExhaustedThenReplay(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-deadletter.db")
	ctx := context.Background()
	lifeLedgerCASFailHook = func(int) bool { return true }
	entry := LifeLedgerEntry{Day: "2026-12-03", AmountCents: -2000, Category: "medicine", RefKey: "care", StrictDebit: true}
	if _, _, err := db.ApplyLifeLedger(ctx, 1, "u1", entry); err == nil {
		t.Fatal("expected CAS exhaustion")
	}
	lifeLedgerCASFailHook = nil
	if err := db.EnqueueLifeDeadletter(ctx, 1, "u1", entry, "cas exhausted"); err != nil {
		t.Fatal(err)
	}
	if pending, alerts, err := db.CountLifeDeadletters(1, "u1"); err != nil || pending != 1 || alerts != 0 {
		t.Fatalf("pending=%d alerts=%d err=%v", pending, alerts, err)
	}
	done, alerts, err := db.ReplayLifeDeadletters(ctx, 1, "u1", 50)
	if err != nil || done != 1 || alerts != 0 {
		t.Fatalf("done=%d alerts=%d err=%v", done, alerts, err)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 8000 {
		t.Fatalf("replay balance=%d", wallet.BalanceCents)
	}
	if pending, alerts, _ := db.CountLifeDeadletters(1, "u1"); pending != 0 || alerts != 0 {
		t.Fatalf("after replay pending=%d alerts=%d", pending, alerts)
	}
}

func TestReplayLifeDeadlettersBatch(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-batch.db")
	ctx := context.Background()
	for _, entry := range []LifeLedgerEntry{
		{Day: "2026-12-03", AmountCents: 1000, Category: "test", RefKey: "batch-1"},
		{Day: "2026-12-03", AmountCents: 2000, Category: "test", RefKey: "batch-2"},
		{Day: "2026-12-03", AmountCents: -500, Category: "test", RefKey: "batch-3"},
	} {
		if err := db.EnqueueLifeDeadletter(ctx, 1, "u1", entry, "test"); err != nil {
			t.Fatal(err)
		}
	}
	done, alerts, err := db.ReplayLifeDeadletters(ctx, 1, "u1", 50)
	if err != nil || done != 3 || alerts != 0 {
		t.Fatalf("done=%d alerts=%d err=%v", done, alerts, err)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 12500 {
		t.Fatalf("batch balance=%d", wallet.BalanceCents)
	}
}

func TestReplayStrictDebitInsufficientBecomesAlert(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-alert.db")
	ctx := context.Background()
	entry := LifeLedgerEntry{Day: "2026-12-03", AmountCents: -20000, Category: "medicine",
		RefKey: "medicine", StrictDebit: true}
	if err := db.EnqueueLifeDeadletter(ctx, 1, "u1", entry, "cas exhausted"); err != nil {
		t.Fatal(err)
	}
	done, alerts, err := db.ReplayLifeDeadletters(ctx, 1, "u1", 50)
	if err != nil || done != 0 || alerts != 1 {
		t.Fatalf("done=%d alerts=%d err=%v", done, alerts, err)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 10000 {
		t.Fatalf("alert partially charged: %d", wallet.BalanceCents)
	}
	if pending, alerts, _ := db.CountLifeDeadletters(1, "u1"); pending != 0 || alerts != 1 {
		t.Fatalf("counts pending=%d alerts=%d", pending, alerts)
	}

	if err := db.SaveLifeWallet(1, "u1", LifeWallet{Currency: "元", BalanceCents: 30000,
		DailyCostCents: 1000, RentCents: 3000, RentDay: 1, LastSettledDay: "2026-12-01"}); err != nil {
		t.Fatal(err)
	}
	done, alerts, err = db.ReplayLifeDeadletters(ctx, 1, "u1", 50)
	if err != nil || done != 1 || alerts != 0 {
		t.Fatalf("recovery done=%d alerts=%d err=%v", done, alerts, err)
	}
	wallet, _, _ = db.GetLifeWallet(1, "u1")
	if wallet.BalanceCents != 10000 {
		t.Fatalf("recovery balance=%d", wallet.BalanceCents)
	}
}

func TestDeadletterRefUnique(t *testing.T) {
	db := openLifeLedgerDB(t, "ledger-deadletter-unique.db")
	ctx := context.Background()
	entry := LifeLedgerEntry{AmountCents: -100, Category: "test", RefKey: "same"}
	for i := 0; i < 3; i++ {
		if err := db.EnqueueLifeDeadletter(ctx, 1, "u1", entry, "retry"); err != nil {
			t.Fatal(err)
		}
	}
	pending, _, err := db.CountLifeDeadletters(1, "u1")
	if err != nil || pending != 1 {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
}
