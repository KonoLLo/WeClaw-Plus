package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 人生底座 v2 P0：经济/工作的数据层与分天结算底座。
// 本文件不接夜间任务、不改用户可见行为；P1 才会把工作/身体/快照接上来。

const (
	LifeCurrencyDefault  = "元"
	lifeDailyCostDefault = int64(8000)   // 80 元
	lifeRentDefault      = int64(250000) // 2500 元/月
	lifeMaxCatchUpDays   = 7
)

type LifeWallet struct {
	Currency       string
	BalanceCents   int64
	DailyCostCents int64
	RentCents      int64
	RentDay        int
	LastSettledDay string
	UpdatedAt      time.Time
}

type LifeJob struct {
	ID          int64
	Title       string
	Kind        string
	IncomeCents int64
	PaydayDay   int
	WorkDays    string
	StartMin    int
	EndMin      int
	Status      string
	CreatedAt   time.Time
}

// 缺勤标记的 kind/status 是跨层数据契约：messaging 写入，结算读取。
const (
	LifeWorkMissedKind    = "work_missed"
	LifeWorkMissedSleep   = "sleep_overlap"
	LifeWorkMissedIllness = "illness"
)

// WorksOn 是“这一天排不排班”的唯一判据（周日记 7，与 work_days 的 1..7 对齐）。
func (job LifeJob) WorksOn(day time.Time) bool {
	weekday := int(day.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	for _, token := range strings.Split(job.WorkDays, ",") {
		if strings.TrimSpace(token) == strconv.Itoa(weekday) {
			return true
		}
	}
	return false
}

// DailyWageCents is the single wage-share formula for a missed workday:
// monthly income divided by the job's actual scheduled days in that month.
// Settlement and the immediate missed-day ledger both use it so a missed day
// cannot be docked at two different rates.
func (job LifeJob) DailyWageCents(day time.Time) int64 {
	if job.IncomeCents <= 0 {
		return 0
	}
	workDays := lifeWorkDaysInMonth(job, day)
	if workDays <= 0 {
		return 0
	}
	return job.IncomeCents / int64(workDays)
}

type LifeTransaction struct {
	Day               string
	AmountCents       int64
	BalanceAfterCents int64
	Category          string
	Description       string
	Source            string
	RefKey            string
	CreatedAt         time.Time
}

// DeriveLifeWealthState maps a balance to the v1 wealth tier using days of
// runway instead of absolute amounts, so different worlds share one rule.
func DeriveLifeWealthState(balanceCents, dailyCostCents, rentCents int64) string {
	burn := dailyCostCents
	if rentCents > 0 {
		burn += rentCents / 30
	}
	if burn <= 0 {
		// Zero-cost setups (e.g. a character who neither eats nor pays rent)
		// must not divide by zero. No burn means infinite runway once funded.
		if balanceCents <= 0 {
			return "broke"
		}
		return "rich"
	}
	runway := balanceCents / burn
	switch {
	case balanceCents <= 0 || runway < 1:
		return "broke"
	case runway < 7:
		return "tight"
	case runway < 30:
		return "comfortable"
	default:
		return "rich"
	}
}

// EnsureLifeWallet creates the wallet from the v1 wealth_state if missing.
// day is the caller's local today; a fresh wallet starts settled on that day,
// so the next nightly tick will not charge the user for time before creation.
func (d *DB) EnsureLifeWallet(accountID int64, userID string, profile LifeProfile, day string) (LifeWallet, error) {
	if wallet, ok, err := d.GetLifeWallet(accountID, userID); err != nil {
		return LifeWallet{}, err
	} else if ok {
		return wallet, nil
	}
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	currency := LifeCurrencyDefault
	if profile.WorldKind != "" && profile.WorldKind != "modern_human" {
		currency = "生活币"
	}
	days := int64(15)
	switch profile.WealthState {
	case "rich":
		days = 45
	case "comfortable":
		days = 15
	case "tight":
		days = 3
	case "broke":
		days = 0
	}
	burn := lifeDailyCostDefault + lifeRentDefault/30
	wallet := LifeWallet{
		Currency:       currency,
		BalanceCents:   days * burn,
		DailyCostCents: lifeDailyCostDefault,
		RentCents:      lifeRentDefault,
		RentDay:        1,
		LastSettledDay: day,
	}
	_, err := d.memDB().Exec(`INSERT INTO life_wallet(account_id, user_id, currency, balance_cents,
		daily_cost_cents, rent_cents, rent_day, last_settled_day, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO NOTHING`,
		accountID, userID, wallet.Currency, wallet.BalanceCents, wallet.DailyCostCents,
		wallet.RentCents, wallet.RentDay, wallet.LastSettledDay, time.Now().Unix())
	if err != nil {
		return LifeWallet{}, err
	}
	wallet, ok, err := d.GetLifeWallet(accountID, userID)
	if err != nil {
		return LifeWallet{}, err
	}
	if !ok {
		return LifeWallet{}, fmt.Errorf("钱包创建后仍无法读取")
	}
	return wallet, nil
}

func (d *DB) GetLifeWallet(accountID int64, userID string) (LifeWallet, bool, error) {
	var w LifeWallet
	var updated int64
	err := d.memDB().QueryRow(`SELECT currency, balance_cents, daily_cost_cents, rent_cents,
		rent_day, last_settled_day, updated_at FROM life_wallet
		WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&w.Currency, &w.BalanceCents, &w.DailyCostCents, &w.RentCents, &w.RentDay,
			&w.LastSettledDay, &updated)
	if err == sql.ErrNoRows {
		return LifeWallet{}, false, nil
	}
	if err != nil {
		return LifeWallet{}, false, err
	}
	w.UpdatedAt = fromUnix(updated)
	return w, true, nil
}

// SaveLifeWallet writes the wallet as-is. P1 uses it after validating
// model-generated costs; tests use it to set a deterministic last day.
func (d *DB) SaveLifeWallet(accountID int64, userID string, w LifeWallet) error {
	_, err := d.memDB().Exec(`INSERT INTO life_wallet(account_id, user_id, currency, balance_cents,
		daily_cost_cents, rent_cents, rent_day, last_settled_day, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET currency=excluded.currency,
			balance_cents=excluded.balance_cents, daily_cost_cents=excluded.daily_cost_cents,
			rent_cents=excluded.rent_cents, rent_day=excluded.rent_day,
			last_settled_day=excluded.last_settled_day, updated_at=excluded.updated_at`,
		accountID, userID, w.Currency, w.BalanceCents, w.DailyCostCents, w.RentCents,
		w.RentDay, w.LastSettledDay, time.Now().Unix())
	return err
}

// SaveLifeJob inserts a job. P1 will call this after validating model output.
func (d *DB) SaveLifeJob(accountID int64, userID string, job LifeJob) (int64, error) {
	if job.Status == "" {
		job.Status = "active"
	}
	now := time.Now().Unix()
	createdAt := job.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	res, err := d.memDB().Exec(`INSERT INTO life_jobs(account_id, user_id, title, kind, income_cents,
		payday_day, work_days, start_min, end_min, status, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		accountID, userID, job.Title, job.Kind, job.IncomeCents, job.PaydayDay, job.WorkDays,
		job.StartMin, job.EndMin, job.Status, createdAt.Unix(), now)
	if err != nil {
		return 0, err
	}
	d.invalidateLifeJobCache(accountID, userID)
	return res.LastInsertId()
}

func (d *DB) GetActiveLifeJob(accountID int64, userID string) (LifeJob, bool, error) {
	var job LifeJob
	var created int64
	err := d.memDB().QueryRow(`SELECT id, title, kind, income_cents, payday_day, work_days,
		start_min, end_min, status, created_at FROM life_jobs
		WHERE account_id=? AND user_id=? AND status IN ('active','stale') ORDER BY id DESC LIMIT 1`,
		accountID, userID).
		Scan(&job.ID, &job.Title, &job.Kind, &job.IncomeCents, &job.PaydayDay, &job.WorkDays,
			&job.StartMin, &job.EndMin, &job.Status, &created)
	if err == sql.ErrNoRows {
		return LifeJob{}, false, nil
	}
	if err != nil {
		return LifeJob{}, false, err
	}
	job.CreatedAt = fromUnix(created)
	return job, true, nil
}

type lifeJobCacheEntry struct {
	job       LifeJob
	ok        bool
	expiresAt time.Time
}

var lifeJobCache sync.Map

// GetActiveLifeJobCached caches the active/stale job for ttl. World changes,
// job saves and explicit invalidation clear the entry.
func (d *DB) GetActiveLifeJobCached(accountID int64, userID string, ttl time.Duration) (LifeJob, bool, error) {
	key := d.lifeJobCacheKey(accountID, userID)
	if raw, ok := lifeJobCache.Load(key); ok {
		entry, _ := raw.(lifeJobCacheEntry)
		if time.Now().Before(entry.expiresAt) {
			return entry.job, entry.ok, nil
		}
		lifeJobCache.Delete(key)
	}
	job, ok, err := d.GetActiveLifeJob(accountID, userID)
	if err == nil {
		lifeJobCache.Store(key, lifeJobCacheEntry{job: job, ok: ok, expiresAt: time.Now().Add(ttl)})
	}
	return job, ok, err
}

func (d *DB) lifeJobCacheKey(accountID int64, userID string) string {
	return fmt.Sprintf("%d:%d:%s", d.instance, accountID, userID)
}

func (d *DB) invalidateLifeJobCache(accountID int64, userID string) {
	lifeJobCache.Delete(d.lifeJobCacheKey(accountID, userID))
}

// MarkLifeJobsStale keeps the old cost/income usable as a transition after a
// WorldDict change, so the economy does not freeze until the next z_plan.
func (d *DB) MarkLifeJobsStale(accountID int64, userID string) error {
	if _, err := d.memDB().Exec(`UPDATE life_jobs SET status='stale', updated_at=?
		WHERE account_id=? AND user_id=? AND status='active'`, time.Now().Unix(), accountID, userID); err != nil {
		return err
	}
	d.invalidateLifeJobCache(accountID, userID)
	return nil
}

func (d *DB) RetireLifeJobs(accountID int64, userID string) error {
	if _, err := d.memDB().Exec(`UPDATE life_jobs SET status='disabled', updated_at=?
		WHERE account_id=? AND user_id=? AND status IN ('active','stale')`, time.Now().Unix(), accountID, userID); err != nil {
		return err
	}
	d.invalidateLifeJobCache(accountID, userID)
	return nil
}

func (d *DB) ListLifeTransactions(accountID int64, userID string, limit int) ([]LifeTransaction, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.memDB().Query(`SELECT day, amount_cents, balance_after_cents, category,
		description, source, ref_key, created_at FROM life_transactions
		WHERE account_id=? AND user_id=? ORDER BY id DESC LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LifeTransaction
	for rows.Next() {
		var tx LifeTransaction
		var created int64
		if err := rows.Scan(&tx.Day, &tx.AmountCents, &tx.BalanceAfterCents, &tx.Category,
			&tx.Description, &tx.Source, &tx.RefKey, &created); err != nil {
			return nil, err
		}
		tx.CreatedAt = fromUnix(created)
		out = append(out, tx)
	}
	return out, rows.Err()
}

// settleLifeDayHook is nil in production; tests use it to simulate a failed day
// without closing the database or corrupting the ledger.
var settleLifeDayHook func(accountID int64, userID, day string) error

// SettleLifeThrough settles each day after last_settled_day up to throughDay.
// It commits one day at a time; a failure stops at that day and leaves earlier
// days committed. At most maxDays (default/capped 7) are caught up.
func (d *DB) SettleLifeThrough(ctx context.Context, accountID int64, userID, throughDay string, maxDays int) (string, int, error) {
	if maxDays <= 0 || maxDays > lifeMaxCatchUpDays {
		maxDays = lifeMaxCatchUpDays
	}
	if throughDay == "" {
		throughDay = time.Now().Format("2006-01-02")
	}
	through, err := time.Parse("2006-01-02", throughDay)
	if err != nil {
		return "", 0, fmt.Errorf("结算日期无效：%w", err)
	}
	wallet, ok, err := d.GetLifeWallet(accountID, userID)
	if err != nil || !ok {
		return "", 0, err
	}
	start := through.AddDate(0, 0, -(maxDays - 1))
	last := wallet.LastSettledDay
	if wallet.LastSettledDay != "" {
		if lastTime, err := time.Parse("2006-01-02", wallet.LastSettledDay); err == nil {
			next := lastTime.AddDate(0, 0, 1)
			if next.After(start) {
				start = next
			}
		}
	}
	// If the gap exceeds maxDays (or the wallet has no cursor), skip the oldest
	// days by moving the cursor to start-1. We do not retroactively charge them.
	expected := ""
	if wallet.LastSettledDay != "" {
		if lastTime, err := time.Parse("2006-01-02", wallet.LastSettledDay); err == nil {
			expected = lastTime.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}
	if expected == "" || expected < start.Format("2006-01-02") {
		cursor := start.AddDate(0, 0, -1).Format("2006-01-02")
		if err := d.setLifeSettlementCursor(accountID, userID, wallet.LastSettledDay, cursor); err != nil {
			return last, 0, err
		}
		last = cursor
	}
	settled := 0
	for day := start; !day.After(through); day = day.AddDate(0, 0, 1) {
		if err := ctx.Err(); err != nil {
			return last, settled, err
		}
		key := day.Format("2006-01-02")
		if settleLifeDayHook != nil {
			if err := settleLifeDayHook(accountID, userID, key); err != nil {
				return last, settled, err
			}
		}
		did, err := d.settleLifeDay(ctx, accountID, userID, key)
		if err != nil {
			return last, settled, err
		}
		if did {
			settled++
			last = key
		}
	}
	return last, settled, nil
}

func (d *DB) setLifeSettlementCursor(accountID int64, userID, from, to string) error {
	_, err := d.memDB().Exec(`UPDATE life_wallet SET last_settled_day=?, updated_at=?
		WHERE account_id=? AND user_id=? AND last_settled_day=?`,
		to, time.Now().Unix(), accountID, userID, from)
	return err
}

func (d *DB) settleLifeDay(ctx context.Context, accountID int64, userID, day string) (bool, error) {
	dayTime, err := time.Parse("2006-01-02", day)
	if err != nil {
		return false, fmt.Errorf("结算日期无效：%w", err)
	}
	prev := dayTime.AddDate(0, 0, -1).Format("2006-01-02")
	tx, err := d.memDB().BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// SQLite has no row-level lock. This conditional no-op update acquires the
	// write lock and checks the optimistic guard at the same time.
	res, err := tx.Exec(`UPDATE life_wallet SET updated_at=updated_at
		WHERE account_id=? AND user_id=? AND last_settled_day=?`, accountID, userID, prev)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}

	var wallet LifeWallet
	if err := tx.QueryRow(`SELECT currency, balance_cents, daily_cost_cents, rent_cents,
		rent_day, last_settled_day FROM life_wallet WHERE account_id=? AND user_id=?`,
		accountID, userID).Scan(&wallet.Currency, &wallet.BalanceCents, &wallet.DailyCostCents,
		&wallet.RentCents, &wallet.RentDay, &wallet.LastSettledDay); err != nil {
		return false, err
	}

	type entry struct {
		amount int64
		cat    string
		desc   string
		ref    string
	}
	var entries []entry
	monthKey := dayTime.Format("2006-01")
	entries = append(entries, entry{-wallet.DailyCostCents, "food", "日常开销", day + ":food"})
	if wallet.RentDay >= 1 && wallet.RentDay <= 28 && dayTime.Day() == wallet.RentDay {
		entries = append(entries, entry{-wallet.RentCents, "rent", "房租", monthKey + ":rent"})
	}
	job, hasJob, err := getActiveLifeJobTx(tx, accountID, userID)
	if err != nil {
		return false, err
	}
	if hasJob && job.PaydayDay >= 1 && job.PaydayDay <= 28 && dayTime.Day() == job.PaydayDay && job.IncomeCents > 0 {
		entries = append(entries, entry{job.IncomeCents, "salary", "工资", monthKey + ":salary"})
	}
	if hasJob && job.IncomeCents > 0 {
		var missed string
		err := tx.QueryRow(`SELECT status FROM oxyz_job_state
			WHERE account_id=? AND user_id=? AND kind=? AND period_key=?`,
			accountID, userID, LifeWorkMissedKind, day).Scan(&missed)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
		if missed == LifeWorkMissedSleep || missed == LifeWorkMissedIllness {
			if wage := job.DailyWageCents(dayTime); wage > 0 {
				// 一天工资＝月薪 ÷ 当月排班天数；ref_key 用日粒度，
				// 与 food 的 day:food 同形，重放/改职都不会二次扣。
				entries = append(entries, entry{-wage, "wage_miss", "缺勤扣薪", day + ":wage_miss"})
			}
		}
	}

	balance := wallet.BalanceCents
	for _, e := range entries {
		amount := e.amount
		if amount < 0 && balance+amount < 0 {
			amount = -balance
		}
		if amount == 0 {
			continue
		}
		balance += amount
		res, err := tx.Exec(`INSERT OR IGNORE INTO life_transactions(account_id, user_id, day,
			amount_cents, balance_after_cents, category, description, source, ref_key, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, 'settle', ?, ?)`,
			accountID, userID, day, amount, balance, e.cat, e.desc, e.ref, time.Now().Unix())
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			// Duplicate ref_key: undo the in-memory effect and continue.
			balance -= amount
		}
	}

	if _, err := tx.Exec(`UPDATE life_wallet SET balance_cents=?, last_settled_day=?, updated_at=?
		WHERE account_id=? AND user_id=? AND last_settled_day=?`,
		balance, day, time.Now().Unix(), accountID, userID, prev); err != nil {
		return false, err
	}
	state := DeriveLifeWealthState(balance, wallet.DailyCostCents, wallet.RentCents)
	if _, err := tx.Exec(`UPDATE life_profile SET wealth_state=?, updated_at=?
		WHERE account_id=? AND user_id=?`, state, time.Now().Unix(), accountID, userID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// lifeWorkDaysInMonth 数当月实际排班天数，让“一天工资”跟着工作制走，
// 不用固定的 30 天（周末不上班的岗位不会被多扣）。
func lifeWorkDaysInMonth(job LifeJob, day time.Time) int {
	first := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, day.Location())
	lastDay := first.AddDate(0, 1, -1).Day()
	count := 0
	for d := 1; d <= lastDay; d++ {
		if job.WorksOn(time.Date(day.Year(), day.Month(), d, 0, 0, 0, 0, day.Location())) {
			count++
		}
	}
	return count
}

func getActiveLifeJobTx(tx *sql.Tx, accountID int64, userID string) (LifeJob, bool, error) {
	var job LifeJob
	err := tx.QueryRow(`SELECT id, title, kind, income_cents, payday_day, work_days,
		start_min, end_min, status FROM life_jobs
		WHERE account_id=? AND user_id=? AND status='active' ORDER BY id DESC LIMIT 1`,
		accountID, userID).
		Scan(&job.ID, &job.Title, &job.Kind, &job.IncomeCents, &job.PaydayDay, &job.WorkDays,
			&job.StartMin, &job.EndMin, &job.Status)
	if err == sql.ErrNoRows {
		return LifeJob{}, false, nil
	}
	if err != nil {
		return LifeJob{}, false, err
	}
	return job, true, nil
}
