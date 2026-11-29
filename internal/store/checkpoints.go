package store

import (
	"database/sql"
	"fmt"
	"time"
)

type Checkpoint struct {
	ID           string
	UserID       string
	Workspace    string
	Label        string
	Kind         string
	GitCommit    string
	SnapshotPath string
	Auto         bool
	Pinned       bool
	CreatedAt    time.Time
}

func (d *DB) CreateCheckpoint(checkpoint Checkpoint) error {
	accountID, err := scopedAccountID(checkpoint.UserID)
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`INSERT INTO checkpoints(account_id, id, user_id, workspace, label, kind, git_commit, snapshot_path, auto, pinned, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		accountID, checkpoint.ID, checkpoint.UserID, checkpoint.Workspace, checkpoint.Label, checkpoint.Kind,
		checkpoint.GitCommit, checkpoint.SnapshotPath, boolInt(checkpoint.Auto), boolInt(checkpoint.Pinned),
		unixTime(checkpoint.CreatedAt))
	if err != nil {
		return fmt.Errorf("创建检查点失败：%w", err)
	}
	return nil
}

func (d *DB) ListCheckpoints(userID, workspace string, limit int) ([]Checkpoint, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	query := `SELECT id, user_id, workspace, label, kind, git_commit, snapshot_path, auto, pinned, created_at
		FROM checkpoints WHERE account_id=? AND user_id=?`
	args := []any{accountID, userID}
	if workspace != "" {
		query += ` AND workspace=?`
		args = append(args, workspace)
	}
	query += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("读取检查点失败：%w", err)
	}
	defer rows.Close()
	return scanCheckpoints(rows)
}

// ListCheckpointsOldest returns the oldest checkpoints first, so cleanup can
// page through history beyond the newest N entries.
func (d *DB) ListCheckpointsOldest(userID string, limit int) ([]Checkpoint, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 1000
	}
	rows, err := d.db.Query(`SELECT id, user_id, workspace, label, kind, git_commit, snapshot_path, auto, pinned, created_at
		FROM checkpoints WHERE account_id=? AND user_id=? ORDER BY created_at ASC LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("读取检查点失败：%w", err)
	}
	defer rows.Close()
	return scanCheckpoints(rows)
}

func (d *DB) ListCheckpointUsers() ([]string, error) {
	rows, err := d.db.Query(`SELECT DISTINCT user_id FROM checkpoints`)
	if err != nil {
		return nil, fmt.Errorf("读取检查点用户失败：%w", err)
	}
	defer rows.Close()
	var users []string
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		users = append(users, userID)
	}
	return users, rows.Err()
}

func (d *DB) GetCheckpoint(userID, id string) (Checkpoint, bool, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return Checkpoint{}, false, err
	}
	var checkpoint Checkpoint
	var createdAt int64
	err = d.db.QueryRow(`SELECT id, user_id, workspace, label, kind, git_commit, snapshot_path, auto, pinned, created_at
		FROM checkpoints WHERE account_id=? AND user_id=? AND id=?`, accountID, userID, id).Scan(
		&checkpoint.ID, &checkpoint.UserID, &checkpoint.Workspace, &checkpoint.Label, &checkpoint.Kind,
		&checkpoint.GitCommit, &checkpoint.SnapshotPath, &checkpoint.Auto, &checkpoint.Pinned, &createdAt)
	if err == sql.ErrNoRows {
		return Checkpoint{}, false, nil
	}
	if err != nil {
		return Checkpoint{}, false, fmt.Errorf("读取检查点失败：%w", err)
	}
	checkpoint.CreatedAt = time.Unix(createdAt, 0).UTC()
	return checkpoint, true, nil
}

func (d *DB) DeleteCheckpoint(userID, id string) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`DELETE FROM checkpoints WHERE account_id=? AND user_id=? AND id=?`, accountID, userID, id)
	return err
}

func scanCheckpoints(rows *sql.Rows) ([]Checkpoint, error) {
	var checkpoints []Checkpoint
	for rows.Next() {
		var checkpoint Checkpoint
		var createdAt int64
		if err := rows.Scan(&checkpoint.ID, &checkpoint.UserID, &checkpoint.Workspace, &checkpoint.Label, &checkpoint.Kind,
			&checkpoint.GitCommit, &checkpoint.SnapshotPath, &checkpoint.Auto, &checkpoint.Pinned, &createdAt); err != nil {
			return nil, fmt.Errorf("读取检查点失败：%w", err)
		}
		checkpoint.CreatedAt = time.Unix(createdAt, 0).UTC()
		checkpoints = append(checkpoints, checkpoint)
	}
	return checkpoints, rows.Err()
}
