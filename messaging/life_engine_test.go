package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestRunLifeModulesRecoversModulePanic(t *testing.T) {
	ranAfter := false
	modules := []lifeTickModule{
		{name: "panic", run: func(context.Context, *store.DB, config.LifeConfig, int64, string, time.Time) (bool, error) {
			panic("simulated module panic")
		}},
		{name: "after", run: func(context.Context, *store.DB, config.LifeConfig, int64, string, time.Time) (bool, error) {
			ranAfter = true
			return true, nil
		}},
	}
	outcome := runLifeModules(context.Background(), &store.DB{}, config.LifeConfig{}, 1, "u1", time.Now(), modules)
	if !ranAfter {
		t.Fatal("a module panic must not stop later modules")
	}
	if outcome.OK {
		t.Fatal("a module panic must mark the tick as failed")
	}
}

func TestLifeTickEconomySkipsWithoutJob(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-nojob.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	runLifePreSettle(context.Background(), db, config.LifeConfig{}, 1, "u1", now)
	if _, ok, _ := db.GetLifeWallet(1, "u1"); ok {
		t.Fatal("wallet should not be created without an active job in P0")
	}
}

func TestLifeTickEconomySettlesWithJob(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-job.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, "u1", store.LifeWallet{
		Currency: "元", BalanceCents: 10000, DailyCostCents: 1000,
		RentCents: 3000, RentDay: 1, LastSettledDay: "2026-12-01",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 0, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	runLifePreSettle(context.Background(), db, config.LifeConfig{}, 1, "u1", now)
	wallet, ok, err := db.GetLifeWallet(1, "u1")
	if err != nil || !ok {
		t.Fatalf("wallet ok=%v err=%v", ok, err)
	}
	if wallet.LastSettledDay != "2026-12-02" || wallet.BalanceCents != 9000 {
		t.Fatalf("last=%q balance=%d", wallet.LastSettledDay, wallet.BalanceCents)
	}
}

func TestLifePreSettleSkipsInvalidCost(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-invalid-cost.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, "u1", store.LifeWallet{
		Currency: "元", BalanceCents: 10000, DailyCostCents: 0,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-12-01",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 0, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	outcome := runLifePreSettle(context.Background(), db, config.LifeConfig{}, 1, "u1", now)
	if !outcome.OK || outcome.Productive {
		t.Fatalf("invalid cost should be a neutral skip, got %#v", outcome)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.LastSettledDay != "2026-12-01" || wallet.BalanceCents != 10000 {
		t.Fatalf("invalid cost changed wallet: last=%q balance=%d", wallet.LastSettledDay, wallet.BalanceCents)
	}
	if txs, _ := db.ListLifeTransactions(1, "u1", 5); len(txs) != 0 {
		t.Fatalf("invalid cost produced transactions: %#v", txs)
	}
}

func TestLifePreSettleAllowsRentExemptWorld(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-exempt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "xianxia", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentOrigin(1, "u1", store.AgentOrigin{WorldDict: `{"has_exemption":true}`}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, "u1", store.LifeWallet{
		Currency: "生活币", BalanceCents: 10000, DailyCostCents: 1000,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-12-01",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 0, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	outcome := runLifePreSettle(context.Background(), db, config.LifeConfig{}, 1, "u1", now)
	if !outcome.OK || !outcome.Productive {
		t.Fatalf("rent-exempt world should settle, got %#v", outcome)
	}
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.LastSettledDay != "2026-12-02" || wallet.BalanceCents != 9000 {
		t.Fatalf("rent-exempt settlement last=%q balance=%d", wallet.LastSettledDay, wallet.BalanceCents)
	}
}

func TestLifeTickDegradedExpiresAfterSevenDays(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-degraded-expiry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		recordLifeTickResult(db, 1, "u1", lifeTickOutcome{OK: false}, now)
	}
	h := &Handler{usage: db}
	if !h.lifeTickDegraded(1, "u1", now) {
		t.Fatal("fresh degraded state should be active")
	}
	if h.lifeTickDegraded(1, "u1", now.Add(8*24*time.Hour)) {
		t.Fatal("degraded state older than 7 days should expire")
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeTickDegradedKind, "state"); got != "ok" {
		t.Fatalf("degraded status after expiry=%q, want ok", got)
	}
}

func TestLifeSnapshotIncludesDegradedFact(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-degraded-snapshot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	h := NewHandler(nil, nil)
	h.usage = db
	h.location = time.UTC
	h.SetLifeConfig(config.LifeConfig{})
	for i := 0; i < 3; i++ {
		recordLifeTickResult(db, 1, "u1", lifeTickOutcome{OK: false}, now)
	}
	line := h.lifeSnapshotLineWithSuppress(1, "u1", now, false)
	if !strings.Contains(line, "最近生活状态有点模糊") {
		t.Fatalf("degraded fact missing: %q", line)
	}
}

func TestLifeFactsWithDramaMapping(t *testing.T) {
	physical := lifeFactForDrama(lifeDrama{Kind: "block", Text: "自由活动", Score: 10})
	if !physical.Physical || physical.Suppressible {
		t.Fatalf("block mapping: %#v", physical)
	}
	drama := lifeFactForDrama(lifeDrama{Kind: "fatigue", Text: "很累", Score: 40})
	if drama.Physical || !drama.Suppressible {
		t.Fatalf("fatigue mapping: %#v", drama)
	}
}

func TestLifeTickFailureCounterAndDegraded(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-fail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		recordLifeTickResult(db, 1, "u1", lifeTickOutcome{OK: false}, now.Add(time.Duration(i)*time.Minute))
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeTickFailKind, "consecutive"); got != "fail:3" {
		t.Fatalf("failure status=%q, want fail:3", got)
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeTickDegradedKind, "state"); got != "degraded" {
		t.Fatalf("degraded status=%q", got)
	}
	// A deliberate skip must not clear a degraded marker.
	recordLifeTickResult(db, 1, "u1", lifeTickOutcome{OK: true, Productive: false}, now.Add(4*time.Minute))
	if got := db.GetOXYZJobStatus(1, "u1", lifeTickDegradedKind, "state"); got != "degraded" {
		t.Fatalf("neutral skip cleared degraded: %q", got)
	}
	recordLifeTickResult(db, 1, "u1", lifeTickOutcome{OK: true, Productive: true}, now.Add(5*time.Minute))
	if got := db.GetOXYZJobStatus(1, "u1", lifeTickFailKind, "consecutive"); got != "ok" {
		t.Fatalf("failure status after success=%q", got)
	}
	if got := db.GetOXYZJobStatus(1, "u1", lifeTickDegradedKind, "state"); got != "ok" {
		t.Fatalf("degraded status after success=%q", got)
	}
}

func TestLifeTickEconomyHonorsExplicitOff(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "life-tick-off.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLifeProfile(1, "u1", store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, "u1", store.LifeWallet{
		Currency: "元", BalanceCents: 10000, DailyCostCents: 1000,
		RentCents: 0, RentDay: 1, LastSettledDay: "2026-12-01",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, "u1", store.LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 0, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}
	off := false
	now := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	runLifePreSettle(context.Background(), db, config.LifeConfig{Economy: &off}, 1, "u1", now)
	wallet, _, _ := db.GetLifeWallet(1, "u1")
	if wallet.LastSettledDay != "2026-12-01" || wallet.BalanceCents != 10000 {
		t.Fatalf("explicit off changed wallet: last=%q balance=%d", wallet.LastSettledDay, wallet.BalanceCents)
	}
}
