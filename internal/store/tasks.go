package store

import (
	"database/sql"
	"fmt"
	"time"
)

type Task struct {
	ID             string
	UserID         string
	Kind           string
	Label          string
	Status         string
	Payload        string
	Error          string
	RetryOf        string
	Retryable      bool
	DeliveryStatus string
	DeliveryError  string
	Result         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	FinishedAt     *time.Time
}

func (d *DB) CreateTask(task Task) error {
	accountID, err := scopedAccountID(task.UserID)
	if err != nil {
		return err
	}
	if task.Payload == "" {
		task.Payload = "{}"
	}
	_, err = d.logsDB().Exec(`INSERT INTO tasks(account_id, id, user_id, kind, label, status, payload, error, retry_of, retryable, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		accountID, task.ID, task.UserID, task.Kind, task.Label, task.Status, task.Payload, task.Error, task.RetryOf,
		boolInt(task.Retryable), unixTime(task.CreatedAt), unixTime(task.UpdatedAt))
	if err != nil {
		return fmt.Errorf("创建任务记录失败：%w", err)
	}
	return nil
}

func (d *DB) UpdateTask(userID, id, status, taskError string, finishedAt *time.Time) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	var finished any
	if finishedAt != nil {
		finished = unixTime(*finishedAt)
	}
	result, err := d.logsDB().Exec(`UPDATE tasks SET status=?, error=?, finished_at=?, updated_at=? WHERE account_id=? AND user_id=? AND id=?`,
		status, taskError, finished, unixTime(time.Now()), accountID, userID, id)
	if err != nil {
		return fmt.Errorf("更新任务记录失败：%w", err)
	}
	return requireTaskRow(result)
}

func requireTaskRow(result sql.Result) error {
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取数据库影响行数失败：%w", err)
	}
	if count != 1 {
		return fmt.Errorf("任务或产出物记录不存在：%w", sql.ErrNoRows)
	}
	return nil
}

func (d *DB) GetTask(userID, id string) (Task, bool, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return Task{}, false, err
	}
	var task Task
	var createdAt, updatedAt int64
	var finishedAt sql.NullInt64
	err = d.logsDB().QueryRow(`SELECT id, user_id, kind, label, status, payload, error, retry_of, retryable,
		delivery_status, delivery_error, result, created_at, updated_at, finished_at FROM tasks WHERE account_id=? AND user_id=? AND id=?`, accountID, userID, id).Scan(
		&task.ID, &task.UserID, &task.Kind, &task.Label, &task.Status, &task.Payload, &task.Error, &task.RetryOf,
		&task.Retryable, &task.DeliveryStatus, &task.DeliveryError, &task.Result, &createdAt, &updatedAt, &finishedAt)
	if err == sql.ErrNoRows {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, fmt.Errorf("读取任务失败：%w", err)
	}
	task.CreatedAt = time.Unix(createdAt, 0).UTC()
	task.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	if finishedAt.Valid {
		t := time.Unix(finishedAt.Int64, 0).UTC()
		task.FinishedAt = &t
	}
	return task, true, nil
}

func (d *DB) ClaimTaskRetry(userID, id string) (bool, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return false, err
	}
	result, err := d.logsDB().Exec(`UPDATE tasks SET status='retrying', updated_at=?
		WHERE account_id=? AND user_id=? AND id=? AND retryable=1
		  AND status IN ('failed', 'interrupted', 'canceled')`, unixTime(time.Now()), accountID, userID, id)
	if err != nil {
		return false, fmt.Errorf("认领任务重试失败：%w", err)
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (d *DB) SetTaskDelivery(userID, id, status, result, deliveryError string) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	dbResult, err := d.logsDB().Exec(`UPDATE tasks SET delivery_status=?, delivery_error=?, result=?, updated_at=?
		WHERE account_id=? AND user_id=? AND id=?`, status, deliveryError, result, unixTime(time.Now()), accountID, userID, id)
	if err != nil {
		return fmt.Errorf("更新任务投递状态失败：%w", err)
	}
	return requireTaskRow(dbResult)
}

// StartTaskDelivery atomically establishes the original delivery record. A
// second caller cannot replace an existing payload or its progress.
func (d *DB) StartTaskDelivery(userID, id, payload string) (bool, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return false, err
	}
	result, err := d.logsDB().Exec(`UPDATE tasks SET delivery_status='sending', delivery_error='', result=?, updated_at=?
		WHERE account_id=? AND user_id=? AND id=? AND delivery_status=''`, payload, unixTime(time.Now()), accountID, userID, id)
	if err != nil {
		return false, fmt.Errorf("保存原始任务投递失败：%w", err)
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

// Only recover on service startup, when previous delivery workers are gone.
// An elapsed timeout alone cannot prove a sender has stopped.
func (d *DB) RecoverInterruptedTaskDeliveries() (int, error) {
	result, err := d.logsDB().Exec(`UPDATE tasks SET delivery_status='failed', delivery_error='服务重启，部分投递结果可能尚未确认', updated_at=?
		WHERE delivery_status='sending'`, unixTime(time.Now()))
	if err != nil {
		return 0, fmt.Errorf("恢复中断投递失败：%w", err)
	}
	count, err := result.RowsAffected()
	return int(count), err
}

func (d *DB) ClaimTaskDelivery(userID, id string) (bool, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return false, err
	}
	result, err := d.logsDB().Exec(`UPDATE tasks SET delivery_status='sending', delivery_error='', updated_at=?
		WHERE account_id=? AND user_id=? AND id=? AND delivery_status IN ('pending', 'failed')`,
		unixTime(time.Now()), accountID, userID, id)
	if err != nil {
		return false, fmt.Errorf("认领任务补发失败：%w", err)
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (d *DB) CompleteTaskRetry(userID, id, status, taskError string) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	result, err := d.logsDB().Exec(`UPDATE tasks SET status=?, error=?, finished_at=?, updated_at=?
		WHERE account_id=? AND user_id=? AND id=? AND status='retrying'`, status, taskError, unixTime(now), unixTime(now), accountID, userID, id)
	if err != nil {
		return fmt.Errorf("结束任务重试失败：%w", err)
	}
	_, err = result.RowsAffected()
	return err
}

func (d *DB) MarkInterruptedTasks() (int, error) {
	result, err := d.logsDB().Exec(`UPDATE tasks SET status='interrupted', error='服务重启，任务已中断', updated_at=?, finished_at=?
		WHERE status IN ('queued', 'running', 'retrying')`, unixTime(time.Now()), unixTime(time.Now()))
	if err != nil {
		return 0, fmt.Errorf("标记中断任务失败：%w", err)
	}
	count, _ := result.RowsAffected()
	return int(count), nil
}

func (d *DB) CleanupTasks(maxAge time.Duration, keepPerUser int) (int, error) {
	if keepPerUser <= 0 {
		keepPerUser = 200
	}
	now := time.Now()
	if _, err := d.logsDB().Exec(`UPDATE tasks SET status='interrupted', error='任务重试超时，未创建新任务', updated_at=?, finished_at=?
		WHERE status='retrying' AND updated_at<?`, unixTime(now), unixTime(now), unixTime(now.Add(-30*time.Minute))); err != nil {
		return 0, fmt.Errorf("回收超时任务重试失败：%w", err)
	}
	cutoff := now.Add(-maxAge)
	result, err := d.logsDB().Exec(`DELETE FROM tasks
		WHERE status NOT IN ('queued', 'running', 'retrying')
		  AND (created_at < ?
		       OR id IN (
		           SELECT id FROM (
		               SELECT id, ROW_NUMBER() OVER (PARTITION BY account_id, user_id ORDER BY created_at DESC) AS rn
		               FROM tasks WHERE status NOT IN ('queued', 'running', 'retrying')
		           ) WHERE rn > ?
		       ))`, unixTime(cutoff), keepPerUser)
	if err != nil {
		return 0, fmt.Errorf("清理任务历史失败：%w", err)
	}
	count, _ := result.RowsAffected()
	return int(count), nil
}

func (d *DB) ListTasks(userID string, limit int) ([]Task, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := d.logsDB().Query(`SELECT id, user_id, kind, label, status, payload, error, retry_of, retryable,
		delivery_status, delivery_error, result, created_at, updated_at, finished_at FROM tasks WHERE account_id=? AND user_id=? ORDER BY created_at DESC LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("读取任务列表失败：%w", err)
	}
	defer rows.Close()
	return scanTasks(rows)
}

func (d *DB) ActiveTasks() ([]Task, error) {
	rows, err := d.logsDB().Query(`SELECT id, user_id, kind, label, status, payload, error, retry_of, retryable,
		delivery_status, delivery_error, result, created_at, updated_at, finished_at FROM tasks WHERE status IN ('queued', 'running') ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("读取运行中任务失败：%w", err)
	}
	defer rows.Close()
	return scanTasks(rows)
}

func scanTasks(rows *sql.Rows) ([]Task, error) {
	var tasks []Task
	for rows.Next() {
		var task Task
		var createdAt, updatedAt int64
		var finishedAt sql.NullInt64
		if err := rows.Scan(&task.ID, &task.UserID, &task.Kind, &task.Label, &task.Status, &task.Payload, &task.Error,
			&task.RetryOf, &task.Retryable, &task.DeliveryStatus, &task.DeliveryError, &task.Result, &createdAt, &updatedAt, &finishedAt); err != nil {
			return nil, fmt.Errorf("读取任务失败：%w", err)
		}
		task.CreatedAt = time.Unix(createdAt, 0).UTC()
		task.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		if finishedAt.Valid {
			t := time.Unix(finishedAt.Int64, 0).UTC()
			task.FinishedAt = &t
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
