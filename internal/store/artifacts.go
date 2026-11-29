package store

import (
	"database/sql"
	"fmt"
	"time"
)

type Artifact struct {
	ID        string
	UserID    string
	Name      string
	Path      string
	MIMEType  string
	Source    string
	TaskID    string
	CreatedAt time.Time
	SentAt    *time.Time
	ExpiresAt time.Time
}

func (d *DB) CreateArtifact(artifact Artifact) error {
	_, err := d.UpsertArtifact(artifact)
	return err
}

// UpsertArtifact registers the final record for an account/user/path and returns
// the persisted row, including when another registration won the race.
func (d *DB) UpsertArtifact(artifact Artifact) (Artifact, error) {
	accountID, err := scopedAccountID(artifact.UserID)
	if err != nil {
		return Artifact{}, err
	}
	var sentAt any
	if artifact.SentAt != nil {
		sentAt = unixTime(*artifact.SentAt)
	}
	var saved Artifact
	var createdAt, expiresAt int64
	var persistedSentAt sql.NullInt64
	err = d.db.QueryRow(`INSERT INTO artifacts(account_id, id, user_id, name, path, mime_type, source, task_id, created_at, sent_at, expires_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id, path) DO UPDATE SET
			id=CASE WHEN artifacts.expires_at<=strftime('%s','now') THEN excluded.id ELSE artifacts.id END,
			name=excluded.name, mime_type=excluded.mime_type,
			source=excluded.source, task_id=excluded.task_id,
			created_at=CASE WHEN artifacts.expires_at<=strftime('%s','now') THEN excluded.created_at ELSE artifacts.created_at END,
			sent_at=CASE WHEN artifacts.expires_at<=strftime('%s','now') THEN excluded.sent_at ELSE artifacts.sent_at END,
			-- Re-registering means the file was rewritten; extend its lifetime even
			-- when it has not expired yet, otherwise active files age out early.
			expires_at=excluded.expires_at
		RETURNING id, user_id, name, path, mime_type, source, task_id, created_at, sent_at, expires_at`,
		accountID, artifact.ID, artifact.UserID, artifact.Name, artifact.Path, artifact.MIMEType, artifact.Source,
		artifact.TaskID, unixTime(artifact.CreatedAt), sentAt, unixTime(artifact.ExpiresAt)).Scan(
		&saved.ID, &saved.UserID, &saved.Name, &saved.Path, &saved.MIMEType, &saved.Source,
		&saved.TaskID, &createdAt, &persistedSentAt, &expiresAt)
	if err != nil {
		return Artifact{}, fmt.Errorf("登记产出物失败：%w", err)
	}
	saved.CreatedAt = time.Unix(createdAt, 0).UTC()
	saved.ExpiresAt = time.Unix(expiresAt, 0).UTC()
	if persistedSentAt.Valid {
		sent := time.Unix(persistedSentAt.Int64, 0).UTC()
		saved.SentAt = &sent
	}
	return saved, nil
}

func (d *DB) ListArtifacts(userID string, limit int) ([]Artifact, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := d.db.Query(`SELECT id, user_id, name, path, mime_type, source, task_id, created_at, sent_at, expires_at
		FROM artifacts WHERE account_id=? AND user_id=? ORDER BY created_at DESC LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("读取产出物失败：%w", err)
	}
	defer rows.Close()
	return scanArtifacts(rows)
}

func (d *DB) GetArtifact(userID, id string) (Artifact, bool, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return Artifact{}, false, err
	}
	var artifact Artifact
	var createdAt, expiresAt int64
	var sentAt sql.NullInt64
	err = d.db.QueryRow(`SELECT id, user_id, name, path, mime_type, source, task_id, created_at, sent_at, expires_at
		FROM artifacts WHERE account_id=? AND user_id=? AND id=?`, accountID, userID, id).Scan(
		&artifact.ID, &artifact.UserID, &artifact.Name, &artifact.Path, &artifact.MIMEType, &artifact.Source,
		&artifact.TaskID, &createdAt, &sentAt, &expiresAt)
	if err == sql.ErrNoRows {
		return Artifact{}, false, nil
	}
	if err != nil {
		return Artifact{}, false, fmt.Errorf("读取产出物失败：%w", err)
	}
	artifact.CreatedAt = time.Unix(createdAt, 0).UTC()
	artifact.ExpiresAt = time.Unix(expiresAt, 0).UTC()
	if sentAt.Valid {
		t := time.Unix(sentAt.Int64, 0).UTC()
		artifact.SentAt = &t
	}
	return artifact, true, nil
}

func (d *DB) FindArtifactByPath(userID, path string) (Artifact, bool, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return Artifact{}, false, err
	}
	var artifact Artifact
	var createdAt, expiresAt int64
	var sentAt sql.NullInt64
	err = d.db.QueryRow(`SELECT id, user_id, name, path, mime_type, source, task_id, created_at, sent_at, expires_at
		FROM artifacts WHERE account_id=? AND user_id=? AND path=? ORDER BY created_at DESC LIMIT 1`, accountID, userID, path).Scan(
		&artifact.ID, &artifact.UserID, &artifact.Name, &artifact.Path, &artifact.MIMEType, &artifact.Source,
		&artifact.TaskID, &createdAt, &sentAt, &expiresAt)
	if err == sql.ErrNoRows {
		return Artifact{}, false, nil
	}
	if err != nil {
		return Artifact{}, false, fmt.Errorf("读取产出物失败：%w", err)
	}
	artifact.CreatedAt = time.Unix(createdAt, 0).UTC()
	artifact.ExpiresAt = time.Unix(expiresAt, 0).UTC()
	if sentAt.Valid {
		t := time.Unix(sentAt.Int64, 0).UTC()
		artifact.SentAt = &t
	}
	return artifact, true, nil
}

func (d *DB) MarkArtifactSent(userID, id string) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	now := time.Now()
	result, err := d.db.Exec(`UPDATE artifacts SET sent_at=? WHERE account_id=? AND user_id=? AND id=?`,
		unixTime(now), accountID, userID, id)
	if err != nil {
		return fmt.Errorf("更新产出物发送状态失败：%w", err)
	}
	if count, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("读取产出物发送状态更新行数失败：%w", err)
	} else if count == 0 {
		return fmt.Errorf("产出物不存在：%s", id)
	}
	return nil
}

func (d *DB) DeleteArtifact(userID, id string) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	result, err := d.db.Exec(`DELETE FROM artifacts WHERE account_id=? AND user_id=? AND id=?`, accountID, userID, id)
	if err != nil {
		return fmt.Errorf("删除产出物失败：%w", err)
	}
	if count, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("读取产出物删除行数失败：%w", err)
	} else if count == 0 {
		return fmt.Errorf("产出物不存在：%s", id)
	}
	return nil
}

func (d *DB) DeleteExpiredArtifacts(userID string) ([]Artifact, error) {
	var accountID int64
	if userID != "" {
		var err error
		accountID, err = scopedAccountID(userID)
		if err != nil {
			return nil, err
		}
	}
	return d.deleteExpiredArtifacts(accountID, userID)
}

func (d *DB) DeleteExpiredArtifactsForAccount(accountID int64) ([]Artifact, error) {
	if accountID <= 0 {
		return nil, fmt.Errorf("账号编号无效")
	}
	return d.deleteExpiredArtifacts(accountID, "")
}

func (d *DB) deleteExpiredArtifacts(accountID int64, userID string) ([]Artifact, error) {
	now := unixTime(time.Now())
	query := `SELECT id, user_id, name, path, mime_type, source, task_id, created_at, sent_at, expires_at
		FROM artifacts WHERE expires_at<=?`
	args := []any{now}
	if accountID > 0 {
		query += ` AND account_id=?`
		args = append(args, accountID)
	}
	if userID != "" {
		query += ` AND user_id=?`
		args = append(args, userID)
	}
	tx, err := d.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("开始清理产出物事务失败：%w", err)
	}
	defer tx.Rollback()
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("读取过期产出物失败：%w", err)
	}
	artifacts, scanErr := scanArtifacts(rows)
	if scanErr != nil {
		return nil, scanErr
	}
	removed := make([]Artifact, 0, len(artifacts))
	for _, artifact := range artifacts {
		artifactAccountID, err := scopedAccountID(artifact.UserID)
		if err != nil {
			return nil, err
		}
		result, err := tx.Exec(`DELETE FROM artifacts WHERE id=? AND account_id=? AND user_id=? AND expires_at<=?`,
			artifact.ID, artifactAccountID, artifact.UserID, now)
		if err != nil {
			return nil, fmt.Errorf("清理产出物失败：%w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("读取过期产出物删除行数失败：%w", err)
		}
		if count > 0 {
			removed = append(removed, artifact)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return removed, nil
}

func scanArtifacts(rows *sql.Rows) ([]Artifact, error) {
	var artifacts []Artifact
	for rows.Next() {
		var artifact Artifact
		var createdAt, expiresAt int64
		var sentAt sql.NullInt64
		if err := rows.Scan(&artifact.ID, &artifact.UserID, &artifact.Name, &artifact.Path, &artifact.MIMEType,
			&artifact.Source, &artifact.TaskID, &createdAt, &sentAt, &expiresAt); err != nil {
			return nil, fmt.Errorf("读取产出物失败：%w", err)
		}
		artifact.CreatedAt = time.Unix(createdAt, 0).UTC()
		artifact.ExpiresAt = time.Unix(expiresAt, 0).UTC()
		if sentAt.Valid {
			t := time.Unix(sentAt.Int64, 0).UTC()
			artifact.SentAt = &t
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}
