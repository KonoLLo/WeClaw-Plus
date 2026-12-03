package messaging

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

type lifeJobOutput struct {
	Title       string `json:"title"`
	Kind        string `json:"kind"`
	IncomeCents int64  `json:"income_cents"`
	PaydayDay   int    `json:"payday_day"`
	WorkDays    string `json:"work_days"`
	StartMin    int    `json:"start_min"`
	EndMin      int    `json:"end_min"`
}

type lifeEconomyOutput struct {
	Currency       string `json:"currency"`
	DailyCostCents int64  `json:"daily_cost_cents"`
	RentCents      int64  `json:"rent_cents"`
	RentDay        int    `json:"rent_day"`
}

const (
	defaultLifeIncomeCents = int64(800000)
	defaultLifeDailyCost   = int64(8000)
	defaultLifeRent        = int64(250000)
	minLifeDailyCost       = int64(100)
	minLifeRent            = int64(1000)
)

func normalizeLifeJob(out *lifeJobOutput, profile store.LifeProfile) store.LifeJob {
	job := store.LifeJob{
		Title:       strings.TrimSpace(out.Title),
		Kind:        strings.ToLower(strings.TrimSpace(out.Kind)),
		IncomeCents: out.IncomeCents,
		PaydayDay:   out.PaydayDay,
		WorkDays:    normalizeLifeWorkDays(out.WorkDays),
		StartMin:    out.StartMin,
		EndMin:      out.EndMin,
		Status:      "active",
	}
	if job.Title == "" {
		job.Title = lifeProfileFirstRole(profile)
	}
	switch job.Kind {
	case "full_time", "part_time", "freelance", "duty":
	default:
		job.Kind = "duty"
	}
	if job.IncomeCents <= 0 {
		job.IncomeCents = defaultLifeIncomeCents
	}
	if job.IncomeCents > 100_000_000 {
		job.IncomeCents = 100_000_000
	}
	if job.PaydayDay < 1 || job.PaydayDay > 28 {
		job.PaydayDay = 10
	}
	if job.StartMin < 0 || job.StartMin >= 24*60 {
		job.StartMin = 9 * 60
	}
	if job.EndMin <= job.StartMin || job.EndMin > 24*60 {
		job.EndMin = 18 * 60
	}
	if job.EndMin-job.StartMin < 4*60 || job.EndMin-job.StartMin > 12*60 {
		job.StartMin, job.EndMin = 9*60, 18*60
	}
	return job
}

func normalizeLifeWorkDays(raw string) string {
	seen := map[int]bool{}
	for _, token := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == ' ' || r == '\t' || r == '\n'
	}) {
		n, err := strconv.Atoi(strings.TrimSpace(token))
		if err != nil || n < 1 || n > 7 {
			continue
		}
		seen[n] = true
	}
	if len(seen) == 0 {
		return "1,2,3,4,5"
	}
	days := make([]int, 0, len(seen))
	for day := range seen {
		days = append(days, day)
	}
	sort.Ints(days)
	parts := make([]string, 0, len(days))
	for _, day := range days {
		parts = append(parts, strconv.Itoa(day))
	}
	return strings.Join(parts, ",")
}

func lifeProfileFirstRole(profile store.LifeProfile) string {
	var roles []string
	if strings.TrimSpace(profile.RolesJSON) != "" {
		_ = json.Unmarshal([]byte(profile.RolesJSON), &roles)
	}
	for _, role := range roles {
		if strings.TrimSpace(role) != "" {
			return truncateRunes(strings.TrimSpace(role), 20)
		}
	}
	return "日常职责"
}

func normalizeLifeEconomy(out *lifeEconomyOutput, current store.LifeWallet, rentExempt bool) store.LifeWallet {
	wallet := current
	if out == nil {
		return wallet
	}
	if strings.TrimSpace(out.Currency) != "" {
		wallet.Currency = truncateRunes(strings.TrimSpace(out.Currency), 12)
	}
	wallet.DailyCostCents = out.DailyCostCents
	if wallet.DailyCostCents <= 0 {
		if current.DailyCostCents > 0 {
			wallet.DailyCostCents = current.DailyCostCents
		} else {
			wallet.DailyCostCents = defaultLifeDailyCost
		}
	}
	if wallet.DailyCostCents < minLifeDailyCost {
		wallet.DailyCostCents = minLifeDailyCost
	}
	wallet.RentCents = out.RentCents
	if wallet.RentCents < 0 {
		wallet.RentCents = 0
	}
	if wallet.RentCents == 0 && !rentExempt {
		if current.RentCents > 0 {
			wallet.RentCents = current.RentCents
		} else {
			wallet.RentCents = minLifeRent
		}
	}
	wallet.RentDay = out.RentDay
	if wallet.RentDay < 1 || wallet.RentDay > 28 {
		wallet.RentDay = 1
	}
	return wallet
}

// saveLifeJobPlan creates and locks the first job. It skips an existing active
// job; a stale job (world changed) may be replaced. A successful creation also
// runs one pre-settle so a no-job degraded marker can clear immediately.
func saveLifeJobPlan(db *store.DB, accountID int64, userID string, profile store.LifeProfile, plan zPlanOutput, now time.Time) (bool, error) {
	if db == nil {
		return false, nil
	}
	existing, hasJob, err := db.GetActiveLifeJob(accountID, userID)
	if err != nil {
		return false, err
	}
	if hasJob && existing.Status == "active" {
		return false, nil
	}
	staleExpired := hasJob && existing.Status == "stale" &&
		!existing.CreatedAt.IsZero() && now.Sub(existing.CreatedAt) > 3*24*time.Hour
	if plan.Job == nil && !staleExpired {
		return false, nil
	}
	today := now.Format("2006-01-02")
	wallet, err := db.EnsureLifeWallet(accountID, userID, profile, today)
	if err != nil {
		return false, err
	}
	if plan.Economy != nil {
		wallet = normalizeLifeEconomy(plan.Economy, wallet, lifeRentExempt(db, accountID, userID))
		if err := db.SaveLifeWallet(accountID, userID, wallet); err != nil {
			return false, err
		}
	}
	job := defaultLifeJobForWallet(wallet)
	if plan.Job != nil {
		job = normalizeLifeJob(plan.Job, profile)
	}
	if _, err := db.SaveLifeJob(accountID, userID, job); err != nil {
		return false, err
	}
	// The next pre-settle tick (<=10m) becomes productive and clears a no-job
	// degraded marker. Avoid an eager settle here so life.economy=false is
	// still honored by the nightly scheduler.
	return true, nil
}

func defaultLifeJobForWallet(wallet store.LifeWallet) store.LifeJob {
	income := defaultLifeIncomeCents
	coverage := wallet.RentCents + wallet.DailyCostCents*30
	if coverage > income {
		income = coverage
	}
	if income > 100_000_000 {
		income = 100_000_000
	}
	return store.LifeJob{
		Title:       "临时零工",
		Kind:        "duty",
		IncomeCents: income,
		PaydayDay:   10,
		WorkDays:    "1,2,3,4,5",
		StartMin:    9 * 60,
		EndMin:      17 * 60,
		Status:      "active",
	}
}
