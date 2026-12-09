package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Account is a stable WeClaw bot binding. The ID is assigned once and never
// reused, even after an account is disabled or revoked.
type Account struct {
	ID          int64
	BotID       string
	OwnerUserID string
	DisplayName string
	IsAdmin     bool
	Status      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SyncedCredential is deliberately independent of ilink so the storage layer
// remains usable by CLI migration and login without import cycles.
type SyncedCredential struct {
	BotID       string
	OwnerUserID string
	CreatedAt   time.Time
}

// AccountAudit records registry changes without storing secret material.
type AccountAudit struct {
	ID              int64
	ActorAccountID  *int64
	ActorUserID     string
	Action          string
	TargetAccountID *int64
	Success         bool
	Detail          string
	CreatedAt       time.Time
}

// SetAccountOwnerIfEmpty 只在该账号还没绑过微信主人时落一个 openid——B4／P1-59 里
// config.allowed_users 进库的**唯一**写入口。库里已有主人 ⇒ 不覆盖、返回 false：
// 绑定关系以库为权威，微信侧或 CLI 定过的归属不许被 config.json 拽回去。
func (d *DB) SetAccountOwnerIfEmpty(accountID int64, ownerUserID string) (bool, error) {
	owner := strings.TrimSpace(ownerUserID)
	if accountID <= 0 || owner == "" {
		return false, nil
	}
	res, err := d.db.Exec(`UPDATE accounts SET owner_user_id=?, updated_at=? WHERE id=? AND TRIM(owner_user_id)=''`,
		owner, unixTime(time.Now().UTC()), accountID)
	if err != nil {
		return false, fmt.Errorf("写入账号 %d 的微信主人失败：%w", accountID, err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("确认账号 %d 的主人写入结果失败：%w", accountID, err)
	}
	return rows > 0, nil
}

func (d *DB) EnsureDefaultAccount() error {
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("初始化默认账号失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	return ensureDefaultAccountTx(tx)
}

func (d *DB) SyncAccounts(stored []SyncedCredential) error {
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("同步账号注册表失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	if err := ensureDefaultAccountTx(tx); err != nil {
		return err
	}

	ordered := append([]SyncedCredential(nil), stored...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].CreatedAt.Before(ordered[j].CreatedAt)
		}
		return ordered[i].BotID < ordered[j].BotID
	})

	var adminCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE is_admin=1`).Scan(&adminCount); err != nil {
		return fmt.Errorf("检查管理员账号失败：%w", err)
	}

	for _, item := range ordered {
		botID := strings.TrimSpace(item.BotID)
		ownerID := strings.TrimSpace(item.OwnerUserID)
		if botID == "" {
			continue
		}
		var existingID int64
		err := tx.QueryRow(`SELECT id FROM accounts WHERE bot_id=?`, botID).Scan(&existingID)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("查询账号 %s 失败：%w", botID, err)
		}

		createdAt := time.Now().UTC()
		if !item.CreatedAt.IsZero() {
			createdAt = item.CreatedAt.UTC()
		}
		var placeholderID sql.NullInt64
		var placeholderAdmin int
		err = tx.QueryRow(`SELECT id, is_admin FROM accounts WHERE bot_id='' ORDER BY id LIMIT 1`).Scan(&placeholderID, &placeholderAdmin)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("查询默认账号失败：%w", err)
		}
		if placeholderID.Valid {
			if placeholderAdmin != 1 {
				placeholderAdmin = boolInt(adminCount == 0)
			}
			if placeholderAdmin == 1 {
				adminCount = 1
			}
			if _, err := tx.Exec(`UPDATE accounts SET bot_id=?, owner_user_id=?, status='active', is_admin=?, updated_at=? WHERE id=?`,
				botID, ownerID, placeholderAdmin, unixTime(time.Now().UTC()), placeholderID.Int64); err != nil {
				return fmt.Errorf("绑定默认账号失败：%w", err)
			}
			continue
		}
		isAdmin := boolInt(adminCount == 0)
		if isAdmin == 1 {
			adminCount = 1
		}
		if _, err := tx.Exec(`INSERT INTO accounts(bot_id, owner_user_id, is_admin, status, created_at, updated_at)
			VALUES(?, ?, ?, 'active', ?, ?)`, botID, ownerID, isAdmin, unixTime(createdAt), unixTime(time.Now().UTC())); err != nil {
			return fmt.Errorf("注册账号 %s 失败：%w", botID, err)
		}
	}

	return tx.Commit()
}

func (d *DB) ListAccounts() ([]Account, error) {
	rows, err := d.db.Query(`SELECT id, bot_id, owner_user_id, display_name, is_admin, status, created_at, updated_at
		FROM accounts ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("读取账号列表失败：%w", err)
	}
	defer rows.Close()
	return scanAccounts(rows)
}

func (d *DB) GetAccount(id int64) (Account, bool, error) {
	return d.queryAccount(`WHERE id=?`, id)
}

func (d *DB) GetAccountByBotID(botID string) (Account, bool, error) {
	return d.queryAccount(`WHERE bot_id=?`, strings.TrimSpace(botID))
}

func (d *DB) GetAdminAccount() (Account, bool, error) {
	return d.queryAccount(`WHERE is_admin=1 LIMIT 1`)
}

func (d *DB) RegisterAccount(botID, ownerUserID, displayName string, createdAt time.Time) (Account, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return Account{}, errors.New("账号 ID 不能为空")
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	tx, err := d.db.Begin()
	if err != nil {
		return Account{}, fmt.Errorf("开始账号注册事务失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	if err := ensureDefaultAccountTx(tx); err != nil {
		return Account{}, err
	}
	if existing, ok, err := queryAccountTx(tx, `WHERE bot_id=?`, botID); err != nil {
		return Account{}, err
	} else if ok {
		return existing, tx.Commit()
	}

	var placeholder sql.NullInt64
	if err := tx.QueryRow(`SELECT id FROM accounts WHERE bot_id='' ORDER BY id LIMIT 1`).Scan(&placeholder); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Account{}, fmt.Errorf("查询默认账号失败：%w", err)
	}
	now := unixTime(time.Now().UTC())
	if placeholder.Valid {
		if _, err := tx.Exec(`UPDATE accounts SET bot_id=?, owner_user_id=?, display_name=?, status='active', updated_at=? WHERE id=?`,
			botID, strings.TrimSpace(ownerUserID), strings.TrimSpace(displayName), now, placeholder.Int64); err != nil {
			return Account{}, fmt.Errorf("绑定默认账号失败：%w", err)
		}
	} else {
		var adminCount int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE is_admin=1`).Scan(&adminCount); err != nil {
			return Account{}, fmt.Errorf("检查管理员账号失败：%w", err)
		}
		isAdmin := boolInt(adminCount == 0)
		if _, err := tx.Exec(`INSERT INTO accounts(bot_id, owner_user_id, display_name, is_admin, status, created_at, updated_at)
			VALUES(?, ?, ?, ?, 'active', ?, ?)`, botID, strings.TrimSpace(ownerUserID),
			strings.TrimSpace(displayName), isAdmin, unixTime(createdAt.UTC()), now); err != nil {
			return Account{}, fmt.Errorf("注册账号失败：%w", err)
		}
	}
	account, ok, err := queryAccountTx(tx, `WHERE bot_id=?`, botID)
	if err != nil {
		return Account{}, err
	}
	if !ok {
		return Account{}, fmt.Errorf("账号 %s 注册后未找到", botID)
	}
	if err := tx.Commit(); err != nil {
		return Account{}, fmt.Errorf("提交账号注册失败：%w", err)
	}
	return account, nil
}

func (d *DB) SetAdminAccount(accountID int64, actor *AccountAudit) (Account, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return Account{}, fmt.Errorf("开始管理员任命事务失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	target, ok, err := queryAccountTx(tx, `WHERE id=?`, accountID)
	if err != nil {
		return Account{}, err
	}
	if !ok {
		return Account{}, fmt.Errorf("账号 %d 不存在", accountID)
	}
	if target.BotID == "" || target.Status == "revoked" {
		return Account{}, fmt.Errorf("账号 %d 当前不能成为管理员", accountID)
	}
	if _, err := tx.Exec(`UPDATE account_settings SET image_enabled=0, video_enabled=0, vibe_enabled=0, image_override=0, video_override=0, vibe_override=0, shell_override=0, updated_at=?
		WHERE account_id IN (SELECT id FROM accounts WHERE is_admin=1)`, unixTime(time.Now().UTC())); err != nil {
		return Account{}, fmt.Errorf("回收原管理员功能开关失败：%w", err)
	}
	if _, err := tx.Exec(`UPDATE accounts SET is_admin=0, updated_at=? WHERE is_admin=1`, unixTime(time.Now().UTC())); err != nil {
		return Account{}, fmt.Errorf("免去原管理员失败：%w", err)
	}
	if _, err := tx.Exec(`UPDATE accounts SET is_admin=1, updated_at=? WHERE id=?`, unixTime(time.Now().UTC()), accountID); err != nil {
		return Account{}, fmt.Errorf("任命新管理员失败：%w", err)
	}
	if err := writeAuditTx(tx, actor); err != nil {
		return Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return Account{}, fmt.Errorf("提交管理员任命失败：%w", err)
	}
	return target, nil
}

func (d *DB) ClearAdminAccount(accountID int64, actor *AccountAudit) error {
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("开始管理员免去事务失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	target, ok, err := queryAccountTx(tx, `WHERE id=?`, accountID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("账号 %d 不存在", accountID)
	}
	if !target.IsAdmin {
		return fmt.Errorf("账号 %d 当前不是管理员", accountID)
	}
	if _, err := tx.Exec(`UPDATE account_settings SET image_enabled=0, video_enabled=0, vibe_enabled=0, image_override=0, video_override=0, vibe_override=0, shell_override=0, updated_at=? WHERE account_id=?`,
		unixTime(time.Now().UTC()), accountID); err != nil {
		return fmt.Errorf("回收管理员功能开关失败：%w", err)
	}
	if _, err := tx.Exec(`UPDATE accounts SET is_admin=0, updated_at=? WHERE id=?`, unixTime(time.Now().UTC()), accountID); err != nil {
		return fmt.Errorf("免去管理员失败：%w", err)
	}
	if err := writeAuditTx(tx, actor); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) ListAccountAudit(limit int) ([]AccountAudit, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.db.Query(`SELECT id, actor_account_id, actor_user_id, action, target_account_id, success, detail, created_at
		FROM account_audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("读取账号审计失败：%w", err)
	}
	defer rows.Close()
	var items []AccountAudit
	for rows.Next() {
		var item AccountAudit
		var actorID sql.NullInt64
		var targetID sql.NullInt64
		var success int
		var createdAt int64
		if err := rows.Scan(&item.ID, &actorID, &item.ActorUserID, &item.Action, &targetID, &success, &item.Detail, &createdAt); err != nil {
			return nil, fmt.Errorf("读取账号审计失败：%w", err)
		}
		if actorID.Valid {
			id := actorID.Int64
			item.ActorAccountID = &id
		}
		if targetID.Valid {
			id := targetID.Int64
			item.TargetAccountID = &id
		}
		item.Success = success == 1
		item.CreatedAt = time.Unix(createdAt, 0).UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

func (d *DB) queryAccount(where string, args ...any) (Account, bool, error) {
	rows, err := d.db.Query(`SELECT id, bot_id, owner_user_id, display_name, is_admin, status, created_at, updated_at
		FROM accounts `+where, args...)
	if err != nil {
		return Account{}, false, fmt.Errorf("读取账号失败：%w", err)
	}
	defer rows.Close()
	items, err := scanAccounts(rows)
	if err != nil || len(items) == 0 {
		return Account{}, false, err
	}
	return items[0], true, nil
}

func queryAccountTx(tx *sql.Tx, where string, args ...any) (Account, bool, error) {
	rows, err := tx.Query(`SELECT id, bot_id, owner_user_id, display_name, is_admin, status, created_at, updated_at
		FROM accounts `+where, args...)
	if err != nil {
		return Account{}, false, fmt.Errorf("读取账号失败：%w", err)
	}
	defer rows.Close()
	items, err := scanAccounts(rows)
	if err != nil || len(items) == 0 {
		return Account{}, false, err
	}
	return items[0], true, nil
}

func scanAccounts(rows *sql.Rows) ([]Account, error) {
	var accounts []Account
	for rows.Next() {
		var item Account
		var admin int
		var createdAt, updatedAt int64
		if err := rows.Scan(&item.ID, &item.BotID, &item.OwnerUserID, &item.DisplayName, &admin, &item.Status, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("读取账号失败：%w", err)
		}
		item.IsAdmin = admin == 1
		item.CreatedAt = time.Unix(createdAt, 0).UTC()
		item.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		accounts = append(accounts, item)
	}
	return accounts, rows.Err()
}

func ensureDefaultAccountTx(tx *sql.Tx) error {
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&count); err != nil {
		return fmt.Errorf("检查账号数量失败：%w", err)
	}
	if count > 0 {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO accounts(id, bot_id, owner_user_id, display_name, is_admin, status, created_at, updated_at)
		VALUES(1, '', '', '默认账号', 1, 'pending_setup', ?, ?)`, unixTime(time.Now().UTC()), unixTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("创建默认账号失败：%w", err)
	}
	return nil
}

func writeAuditTx(tx *sql.Tx, audit *AccountAudit) error {
	if audit == nil {
		return nil
	}
	createdAt := audit.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	_, err := tx.Exec(`INSERT INTO account_audit(actor_account_id, actor_user_id, action, target_account_id, success, detail, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)`, audit.ActorAccountID, audit.ActorUserID, audit.Action, audit.TargetAccountID,
		boolInt(audit.Success), audit.Detail, unixTime(createdAt))
	if err != nil {
		return fmt.Errorf("写入账号审计失败：%w", err)
	}
	return nil
}

func rollbackUnlessCommitted(tx *sql.Tx) {
	_ = tx.Rollback()
}
