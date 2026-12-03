package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// LifeLedgerEntry is one wallet change. AmountCents is positive for credit and
// negative for debit; RefKey is mandatory because every ledger write must be
// idempotent across retries and nightly replays.
type LifeLedgerEntry struct {
	Day         string `json:"day"`
	AmountCents int64  `json:"amount_cents"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Source      string `json:"source"`
	RefKey      string `json:"ref_key"`
	AllowZero   bool   `json:"allow_zero"`
	// StrictDebit refuses an insufficient purchase/medicine instead of
	// partially charging it to zero.
	StrictDebit bool `json:"strict_debit"`
}

var (
	ErrLifeLedgerInsufficient = errors.New("life ledger insufficient balance")
	errLifeLedgerCASConflict  = errors.New("life ledger cas conflict")
)

const lifeLedgerMaxAttempts = 3

// lifeLedgerWriteMu serializes in-process ledger writers. SQLite has one
// writer anyway; this prevents our own CAS retries from burning all three
// attempts on SQLITE_BUSY during concurrent chat turns.
var lifeLedgerWriteMu sync.Mutex

// lifeLedgerCASFailHook is nil in production; tests use it to force conflicts.
var lifeLedgerCASFailHook func(attempt int) bool

// ApplyLifeLedger changes the wallet through a CAS retry loop. A duplicate
// RefKey is a successful no-op, so callers can safely retry.
func (d *DB) ApplyLifeLedger(ctx context.Context, accountID int64, userID string, entry LifeLedgerEntry) (LifeWallet, bool, error) {
	if entry.RefKey == "" {
		return LifeWallet{}, false, fmt.Errorf("账本流水缺少 ref_key")
	}
	if entry.Source == "" {
		entry.Source = "immediate"
	}
	lifeLedgerWriteMu.Lock()
	defer lifeLedgerWriteMu.Unlock()
	var lastErr error
	for attempt := 1; attempt <= lifeLedgerMaxAttempts; attempt++ {
		if lifeLedgerCASFailHook != nil && lifeLedgerCASFailHook(attempt) {
			lastErr = errLifeLedgerCASConflict
			continue
		}
		wallet, applied, err := d.applyLifeLedgerAttempt(ctx, accountID, userID, entry)
		if err == nil {
			return wallet, applied, nil
		}
		if errors.Is(err, errLifeLedgerCASConflict) {
			lastErr = err
			continue
		}
		if lifeLedgerRetryable(err) {
			lastErr = err
			continue
		}
		return wallet, false, err
	}
	return LifeWallet{}, false, fmt.Errorf("账本 CAS 重试耗尽：%w", lastErr)
}

// A deferred read-then-write transaction can lose the upgrade race and return
// SQLITE_BUSY even with busy_timeout; treat it like a CAS conflict and retry.
func lifeLedgerRetryable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "database is locked")
}

func (d *DB) applyLifeLedgerAttempt(ctx context.Context, accountID int64, userID string, entry LifeLedgerEntry) (LifeWallet, bool, error) {
	tx, err := d.memDB().BeginTx(ctx, nil)
	if err != nil {
		return LifeWallet{}, false, err
	}
	defer tx.Rollback()
	wallet, applied, err := d.applyLifeLedgerTx(ctx, tx, accountID, userID, entry, true)
	if err != nil {
		return wallet, false, err
	}
	if !applied {
		return wallet, false, nil
	}
	if err := tx.Commit(); err != nil {
		return wallet, false, err
	}
	return wallet, true, nil
}

// applyLifeLedgerTx runs one ledger change inside an existing transaction.
// checkBalance=true performs the optimistic CAS; the batch replay path uses
// false because it already holds the single SQLite writer lock.
func (d *DB) applyLifeLedgerTx(ctx context.Context, tx *sql.Tx, accountID int64, userID string, entry LifeLedgerEntry, checkBalance bool) (LifeWallet, bool, error) {
	if err := ctx.Err(); err != nil {
		return LifeWallet{}, false, err
	}
	var wallet LifeWallet
	var updated int64
	err := tx.QueryRow(`SELECT currency, balance_cents, daily_cost_cents, rent_cents,
		rent_day, last_settled_day, updated_at FROM life_wallet
		WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&wallet.Currency, &wallet.BalanceCents, &wallet.DailyCostCents, &wallet.RentCents,
			&wallet.RentDay, &wallet.LastSettledDay, &updated)
	if err == sql.ErrNoRows {
		return LifeWallet{}, false, nil
	}
	if err != nil {
		return LifeWallet{}, false, err
	}
	wallet.UpdatedAt = fromUnix(updated)

	if checkBalance {
		res, err := tx.Exec(`UPDATE life_wallet SET updated_at=updated_at
			WHERE account_id=? AND user_id=? AND balance_cents=?`,
			accountID, userID, wallet.BalanceCents)
		if err != nil {
			return wallet, false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return wallet, false, errLifeLedgerCASConflict
		}
	}

	amount := entry.AmountCents
	if amount < 0 && wallet.BalanceCents+amount < 0 {
		if entry.StrictDebit {
			return wallet, false, ErrLifeLedgerInsufficient
		}
		amount = -wallet.BalanceCents
	}
	if amount == 0 && !entry.AllowZero {
		return wallet, false, nil
	}

	day := entry.Day
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	newBalance := wallet.BalanceCents + amount
	res, err := tx.Exec(`INSERT OR IGNORE INTO life_transactions(account_id, user_id, day,
		amount_cents, balance_after_cents, category, description, source, ref_key, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		accountID, userID, day, amount, newBalance, entry.Category, entry.Description,
		entry.Source, entry.RefKey, time.Now().Unix())
	if err != nil {
		return wallet, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wallet, false, nil
	}
	res, err = tx.Exec(`UPDATE life_wallet SET balance_cents=?, updated_at=?
		WHERE account_id=? AND user_id=? AND balance_cents=?`,
		newBalance, time.Now().Unix(), accountID, userID, wallet.BalanceCents)
	if err != nil {
		return wallet, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wallet, false, errLifeLedgerCASConflict
	}
	state := DeriveLifeWealthState(newBalance, wallet.DailyCostCents, wallet.RentCents)
	if _, err := tx.Exec(`UPDATE life_profile SET wealth_state=?, updated_at=?
		WHERE account_id=? AND user_id=?`, state, time.Now().Unix(), accountID, userID); err != nil {
		return wallet, false, err
	}
	wallet.BalanceCents = newBalance
	wallet.UpdatedAt = time.Now()
	return wallet, true, nil
}

// EnqueueLifeDeadletter stores a failed ledger entry for nightly replay. The
// unique ref_key keeps retries from multiplying rows.
func (d *DB) EnqueueLifeDeadletter(ctx context.Context, accountID int64, userID string, entry LifeLedgerEntry, reason string) error {
	if entry.RefKey == "" {
		return fmt.Errorf("死信缺少 ref_key")
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	_, err = d.memDB().ExecContext(ctx, `INSERT INTO life_ledger_deadletter(account_id, user_id,
		payload_json, ref_key, status, retry_count, last_error, created_at, updated_at)
		VALUES(?, ?, ?, ?, 'pending', 0, ?, ?, ?)
		ON CONFLICT(account_id, user_id, ref_key) DO UPDATE SET
			payload_json=excluded.payload_json, last_error=excluded.last_error,
			updated_at=excluded.updated_at`,
		accountID, userID, string(payload), entry.RefKey, reason, now, now)
	return err
}

// ReplayLifeDeadletters applies pending/alert dead letters in one transaction.
// Strict debits that are still unaffordable become alert instead of being
// partially charged; alert rows are retried again on later nights.
func (d *DB) ReplayLifeDeadletters(ctx context.Context, accountID int64, userID string, limit int) (int, int, error) {
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	lifeLedgerWriteMu.Lock()
	defer lifeLedgerWriteMu.Unlock()
	rows, err := d.memDB().QueryContext(ctx, `SELECT id, payload_json, retry_count
		FROM life_ledger_deadletter
		WHERE account_id=? AND user_id=? AND status IN ('pending','alert')
		ORDER BY id LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return 0, 0, err
	}
	type row struct {
		id      int64
		payload string
		retries int
	}
	var batch []row
	for rows.Next() {
		var item row
		if err := rows.Scan(&item.id, &item.payload, &item.retries); err != nil {
			rows.Close()
			return 0, 0, err
		}
		batch = append(batch, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if len(batch) == 0 {
		return 0, 0, nil
	}

	tx, err := d.memDB().BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	// Acquire the single SQLite writer lock once for the whole batch. The
	// conditional no-op avoids touching the balance while still taking a write
	// lock, keeping a 50-row replay in the millisecond range.
	if _, err := tx.ExecContext(ctx, `UPDATE life_wallet SET updated_at=updated_at
		WHERE account_id=? AND user_id=?`, accountID, userID); err != nil {
		return 0, 0, err
	}

	done, alerts := 0, 0
	for _, item := range batch {
		var entry LifeLedgerEntry
		if err := json.Unmarshal([]byte(item.payload), &entry); err != nil {
			alerts++
			if _, err := tx.ExecContext(ctx, `UPDATE life_ledger_deadletter SET status='alert',
				retry_count=retry_count+1, last_error=?, updated_at=? WHERE id=?`,
				"payload 解析失败", time.Now().Unix(), item.id); err != nil {
				return done, alerts, err
			}
			continue
		}
		_, applied, applyErr := d.applyLifeLedgerTx(ctx, tx, accountID, userID, entry, false)
		if errors.Is(applyErr, ErrLifeLedgerInsufficient) {
			alerts++
			if _, err := tx.ExecContext(ctx, `UPDATE life_ledger_deadletter SET status='alert',
				retry_count=retry_count+1, last_error=?, updated_at=? WHERE id=?`,
				ErrLifeLedgerInsufficient.Error(), time.Now().Unix(), item.id); err != nil {
				return done, alerts, err
			}
			continue
		}
		if applyErr != nil {
			return done, alerts, applyErr
		}
		_ = applied
		done++
		if _, err := tx.ExecContext(ctx, `UPDATE life_ledger_deadletter SET status='done',
			last_error='', updated_at=? WHERE id=?`, time.Now().Unix(), item.id); err != nil {
			return done, alerts, err
		}
	}
	if err := tx.Commit(); err != nil {
		return done, alerts, err
	}
	return done, alerts, nil
}

// CountLifeDeadletters returns pending and alert counts for /诊断.
func (d *DB) CountLifeDeadletters(accountID int64, userID string) (int, int, error) {
	rows, err := d.memDB().Query(`SELECT status, COUNT(*) FROM life_ledger_deadletter
		WHERE account_id=? AND user_id=? AND status IN ('pending','alert') GROUP BY status`,
		accountID, userID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	pending, alerts := 0, 0
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return 0, 0, err
		}
		switch status {
		case "pending":
			pending = count
		case "alert":
			alerts = count
		}
	}
	return pending, alerts, rows.Err()
}
