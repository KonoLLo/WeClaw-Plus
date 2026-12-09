package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// lifeTickOutcome is tri-state: OK=false is a real failure; OK=true with
// Productive=false means a deliberate skip (no job / invalid cost) that must
// not clear a degraded marker.
type lifeTickOutcome struct {
	OK         bool
	Productive bool
}

// lifeTickModule is the v2 extension point. Economy runs in the pre-settle
// phase so z_plan can read today's wallet; future modules run after y_next.
type lifeTickModule struct {
	name string
	run  func(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time) (bool, error)
}

var lifePreSettleModules = []lifeTickModule{
	{name: "ledger_replay", run: runLifeLedgerReplay},
	{name: "economy", run: runLifeEconomyTick},
}

var lifePostTickModules = []lifeTickModule{
	{name: "work_missed_wage", run: runLifeWorkMissedWage},
	{name: "post_tick", run: runLifePostTickSettle},
}

// lifePostTickSettleHook is nil in production; tests use it to force a failed
// settlement without corrupting the ledger.
var lifePostTickSettleHook func(accountID int64, userID, day string) error

// runLifePostTickSettle 是每天的收尾补跑：先占住当天 post_tick 键，再补一次
// 经济结算；只有结算成功才把键落成 done，失败会清掉占位，当天仍可重试。
func runLifePostTickSettle(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time) (bool, error) {
	if db == nil {
		return false, nil
	}
	day := now.Format("2006-01-02")
	return db.RunClaimedOXYZJobAt(accountID, userID, "post_tick", day, now, func() error {
		if lifePostTickSettleHook != nil {
			return lifePostTickSettleHook(accountID, userID, day)
		}
		_, err := runLifeEconomyTick(ctx, db, cfg, accountID, userID, now)
		return err
	})
}

func runLifePreSettle(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time) lifeTickOutcome {
	return runLifeModules(ctx, db, cfg, accountID, userID, now, lifePreSettleModules)
}

func runLifePostTick(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time) lifeTickOutcome {
	return runLifeModules(ctx, db, cfg, accountID, userID, now, lifePostTickModules)
}

func runLifeModules(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time, modules []lifeTickModule) lifeTickOutcome {
	outcome := lifeTickOutcome{OK: true}
	if db == nil {
		return outcome
	}
	for _, module := range modules {
		// A future module (goals/social/body) must not take down the whole
		// nightly task; recover per module and continue with the rest.
		func(module lifeTickModule) {
			defer func() {
				if recovered := recover(); recovered != nil {
					outcome.OK = false
					log.Printf("[life-tick] %s panic for account:%d/user:%s: %v\n%s",
						module.name, accountID, userID, recovered, debug.Stack())
				}
			}()
			productive, err := module.run(ctx, db, cfg, accountID, userID, now)
			if err != nil {
				outcome.OK = false
				log.Printf("[life-tick] %s failed for account:%d/user:%s: %v", module.name, accountID, userID, err)
				return
			}
			if productive {
				outcome.Productive = true
			}
		}(module)
	}
	return outcome
}

// runLifeLedgerReplay clears failed immediate ledger entries before the nightly
// settlement reads today's wallet. It is deliberately not "productive": a
// replay success must not clear the economy degraded marker.
func runLifeLedgerReplay(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time) (bool, error) {
	if db == nil || !cfg.EconomyEnabled() {
		return false, nil
	}
	done, alerts, err := db.ReplayLifeDeadletters(ctx, accountID, userID, 50)
	if err != nil {
		return false, err
	}
	if done > 0 || alerts > 0 {
		log.Printf("[life-ledger] replay account:%d/user:%s done=%d alert=%d", accountID, userID, done, alerts)
	}
	return false, nil
}

const (
	lifeCareMedicineKind    = "care_medicine"
	lifeCareMedicineCents   = int64(2000) // 20 元/次
	lifeCareLedgerTimeout   = 5 * time.Second
	lifeCareMedicineRefPref = ":care:medicine"
)

// applyLifeImmediateCare charges one medicine fee per day after a heal/close
// signal has already been applied. It first claims the day key atomically, so
// concurrent heals never reach the ledger and never manufacture CAS conflicts
// or dead letters. Any ledger error is parked in the dead-letter queue for the
// nightly replay; this never blocks or delays the reply.
func (h *Handler) applyLifeImmediateCare(accountID int64, userID string, now time.Time) {
	if h == nil || h.usage == nil || !h.lifeSettings().Economy {
		return
	}
	day := now.Format("2006-01-02")
	claimed, err := h.usage.TryMarkOXYZJobAt(accountID, userID, lifeCareMedicineKind, day, "claimed", now)
	if err != nil || !claimed {
		return
	}
	entry := store.LifeLedgerEntry{
		Day:         day,
		AmountCents: -lifeCareMedicineCents,
		Category:    "medicine",
		Description: "买药",
		Source:      "immediate",
		RefKey:      day + lifeCareMedicineRefPref,
		StrictDebit: true,
	}
	ctx, cancel := context.WithTimeout(context.Background(), lifeCareLedgerTimeout)
	defer cancel()
	if _, _, err := h.usage.ApplyLifeLedger(ctx, accountID, userID, entry); err != nil {
		if enqueueErr := h.usage.EnqueueLifeDeadletter(ctx, accountID, userID, entry, err.Error()); enqueueErr != nil {
			log.Printf("[life-ledger] deadletter enqueue failed account:%d/user:%s ref=%s: %v (ledger err: %v)",
				accountID, userID, entry.RefKey, enqueueErr, err)
		}
	}
}

// runLifeEconomyTick settles yesterday for a user who already has an active
// job and a valid cost profile. A missing job or invalid cost is a deliberate
// skip (false, nil), not a failure and not a productive settlement.
func runLifeEconomyTick(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time) (bool, error) {
	if !cfg.EconomyEnabled() {
		return false, nil
	}
	profile, ok, err := db.GetLifeProfile(accountID, userID)
	if err != nil || !ok {
		return false, err
	}
	if _, ok, err := db.GetActiveLifeJobCached(accountID, userID, 10*time.Minute); err != nil || !ok {
		return false, err
	}
	today := now.Format("2006-01-02")
	wallet, err := db.EnsureLifeWallet(accountID, userID, profile, today)
	if err != nil {
		return false, err
	}
	if !lifeWalletUsable(wallet, lifeRentExempt(db, accountID, userID)) {
		log.Printf("[life-tick] economy skipped for account:%d/user:%s: invalid cost (daily=%d rent=%d)",
			accountID, userID, wallet.DailyCostCents, wallet.RentCents)
		return false, nil
	}
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	last, days, err := db.SettleLifeThrough(ctx, accountID, userID, yesterday, 7)
	if err != nil {
		return false, err
	}
	if days > 0 {
		log.Printf("[life-tick] economy settled %d day(s) for account:%d/user:%s through %s", days, accountID, userID, last)
	}
	return true, nil
}

func lifeWalletUsable(wallet store.LifeWallet, rentExempt bool) bool {
	if wallet.DailyCostCents <= 0 {
		return false
	}
	return wallet.RentCents > 0 || rentExempt
}

// lifeRentExempt lets a world declare "no rent" without freezing its economy.
// Supported flags: has_exemption, rent_exempt, no_rent.
func lifeRentExempt(db *store.DB, accountID int64, userID string) bool {
	origin, ok, err := db.GetAgentOrigin(accountID, userID)
	if err != nil || !ok || strings.TrimSpace(origin.WorldDict) == "" {
		return false
	}
	var world map[string]any
	if json.Unmarshal([]byte(origin.WorldDict), &world) != nil {
		return false
	}
	for _, key := range []string{"has_exemption", "rent_exempt", "no_rent"} {
		if value, ok := world[key].(bool); ok && value {
			return true
		}
	}
	return false
}

const (
	lifeTickFailKind          = "life_tick_fail"
	lifeTickDegradedKind      = "life_tick_degraded"
	lifeTickDegradedSinceKind = "life_tick_degraded_since"
)

func recordLifeTickResult(db *store.DB, accountID int64, userID string, outcome lifeTickOutcome, now time.Time) {
	if db == nil {
		return
	}
	if !outcome.OK {
		status := db.GetOXYZJobStatus(accountID, userID, lifeTickFailKind, "consecutive")
		count := 0
		if strings.HasPrefix(status, "fail:") {
			_, _ = fmt.Sscanf(status, "fail:%d", &count)
		}
		count++
		_ = db.MarkOXYZJobAt(accountID, userID, lifeTickFailKind, "consecutive", fmt.Sprintf("fail:%d", count), now)
		if count >= 3 {
			if db.GetOXYZJobStatus(accountID, userID, lifeTickDegradedKind, "state") != "degraded" {
				_ = db.MarkOXYZJobAt(accountID, userID, lifeTickDegradedSinceKind, "state", fmt.Sprintf("%d", now.Unix()), now)
			}
			_ = db.MarkOXYZJobAt(accountID, userID, lifeTickDegradedKind, "state", "degraded", now)
			log.Printf("[life-tick] degraded for account:%d/user:%s after %d consecutive failures", accountID, userID, count)
		}
		return
	}
	if !outcome.Productive {
		// Deliberate skip (no job / invalid cost): do not clear degraded.
		return
	}
	_ = db.MarkOXYZJobAt(accountID, userID, lifeTickFailKind, "consecutive", "ok", now)
	_ = db.MarkOXYZJobAt(accountID, userID, lifeTickDegradedKind, "state", "ok", now)
	_ = db.MarkOXYZJobAt(accountID, userID, lifeTickDegradedSinceKind, "state", "", now)
}

// lifeTickDegraded reports whether the degraded soft fact should be injected.
// A degraded state older than 7 days is cleared, so a dead scheduler cannot
// occupy the snapshot forever.
func (h *Handler) lifeTickDegraded(accountID int64, userID string, now time.Time) bool {
	if h == nil || h.usage == nil {
		return false
	}
	if h.usage.GetOXYZJobStatus(accountID, userID, lifeTickDegradedKind, "state") != "degraded" {
		return false
	}
	raw := h.usage.GetOXYZJobStatus(accountID, userID, lifeTickDegradedSinceKind, "state")
	if raw == "" {
		return true
	}
	since, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || since <= 0 {
		return true
	}
	if now.Sub(time.Unix(since, 0)) <= 7*24*time.Hour {
		return true
	}
	_ = h.usage.MarkOXYZJobAt(accountID, userID, lifeTickDegradedKind, "state", "ok", now)
	_ = h.usage.MarkOXYZJobAt(accountID, userID, lifeTickDegradedSinceKind, "state", "", now)
	log.Printf("[life-tick] degraded expired for account:%d/user:%s", accountID, userID)
	return false
}

var lifeHealInFlight sync.Map // key "accountID:userID"

// maybeHealLifeTick runs after a user's chat turn. If the nightly engine was
// degraded, retry settlement in the background and clear the marker only after
// a productive settlement. The in-flight map keeps one goroutine per user.
func (h *Handler) maybeHealLifeTick(userID string) {
	db := h.accountStore
	if db == nil {
		return
	}
	accountID := h.AccountID()
	if db.GetOXYZJobStatus(accountID, userID, lifeTickDegradedKind, "state") != "degraded" {
		return
	}
	key := fmt.Sprintf("%d:%s", accountID, userID)
	if _, loaded := lifeHealInFlight.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	safego.SafeGo("life_engine:maybeHealLifeTick", func() {
		defer lifeHealInFlight.Delete(key)
		now := time.Now().In(h.timeLocation())
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cfg := config.LifeConfig{}
		if !h.lifeSettings().Economy {
			off := false
			cfg.Economy = &off
		}
		outcome := runLifePreSettle(ctx, db, cfg, accountID, userID, now)
		recordLifeTickResult(db, accountID, userID, outcome, now)
	})
}
