package store

import (
	"database/sql"
	"fmt"
	"time"
)

// ensureLifeGoalsSchema：每周目标表。权威源＝life_goals；快照 V: 段只读它，
// 不再把同一事实另存一份到 memory_entries（避免双写漂移）。
func ensureLifeGoalsSchema(conn *sql.DB) error {
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS life_goals (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL,
		user_id TEXT NOT NULL,
		week_key TEXT NOT NULL,
		title TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'active',
		progress INTEGER NOT NULL DEFAULT 0,
		target INTEGER NOT NULL DEFAULT 3,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		UNIQUE(account_id, user_id, week_key)
	)`)
	if err != nil {
		return fmt.Errorf("初始化每周目标表失败：%w", err)
	}
	return nil
}

type LifeGoal struct {
	AccountID int64
	UserID    string
	WeekKey   string
	Title     string
	Status    string
	Progress  int
	Target    int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// EnsureWeeklyGoal：同一周已有目标就沿用（跨天延续），没有才用 title 新建。
func (d *DB) EnsureWeeklyGoal(accountID int64, userID, weekKey, title string, now time.Time) (LifeGoal, bool, error) {
	now = now.UTC()
	res, err := d.db.Exec(`INSERT INTO life_goals(account_id, user_id, week_key, title, status, progress, target, created_at, updated_at)
		VALUES(?, ?, ?, ?, 'active', 0, 3, ?, ?)
		ON CONFLICT(account_id, user_id, week_key) DO NOTHING`,
		accountID, userID, weekKey, title, unixTime(now), unixTime(now))
	if err != nil {
		return LifeGoal{}, false, fmt.Errorf("保存每周目标失败：%w", err)
	}
	affected, _ := res.RowsAffected()
	goal, ok, err := d.GetWeeklyGoal(accountID, userID, weekKey)
	if err != nil || !ok {
		return LifeGoal{}, false, err
	}
	return goal, affected > 0, nil
}

// GetWeeklyGoal 返回该周目标（不存在时 ok=false）。
func (d *DB) GetWeeklyGoal(accountID int64, userID, weekKey string) (LifeGoal, bool, error) {
	var goal LifeGoal
	var created, updated int64
	err := d.db.QueryRow(`SELECT account_id, user_id, week_key, title, status, progress, target, created_at, updated_at
		FROM life_goals WHERE account_id=? AND user_id=? AND week_key=?`, accountID, userID, weekKey).
		Scan(&goal.AccountID, &goal.UserID, &goal.WeekKey, &goal.Title, &goal.Status, &goal.Progress, &goal.Target, &created, &updated)
	if err == sql.ErrNoRows {
		return LifeGoal{}, false, nil
	}
	if err != nil {
		return LifeGoal{}, false, err
	}
	goal.CreatedAt = fromUnix(created)
	goal.UpdatedAt = fromUnix(updated)
	return goal, true, nil
}

// SetGoalProgress 只前进不回退：重复补跑/重启不会把进度打回 0。
func (d *DB) SetGoalProgress(accountID int64, userID, weekKey string, progress int) error {
	_, err := d.db.Exec(`UPDATE life_goals SET progress=CASE WHEN ?>progress THEN ? ELSE progress END, updated_at=?
		WHERE account_id=? AND user_id=? AND week_key=?`,
		progress, progress, unixTime(time.Now().UTC()), accountID, userID, weekKey)
	if err != nil {
		return fmt.Errorf("更新目标进度失败：%w", err)
	}
	return nil
}
