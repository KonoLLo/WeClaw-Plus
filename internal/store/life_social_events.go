package store

import (
	"strings"
	"time"
)

// 权威源声明：life_social_events 只记录“她和某人之间发生的具体事件”；
// life_social_ties 负责关系属性/待办，memory_entries 负责用户视角的回忆。
// 同一事件不得再写进 memory_entries，避免双写漂移。

type LifeSocialEvent struct {
	Day       string
	TieName   string
	Kind      string
	Summary   string
	Source    string
	CreatedAt time.Time
}

// RecordLifeSocialEvent 幂等：同一天、同一人、同一类、同一句话只落一行。
func (d *DB) RecordLifeSocialEvent(accountID int64, userID, day, tieName, kind, summary, source string, now time.Time) (bool, error) {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return false, nil
	}
	result, err := d.memDB().Exec(`INSERT OR IGNORE INTO life_social_events(
		account_id, user_id, day, tie_name, kind, summary, source, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		accountID, userID, day, strings.TrimSpace(tieName), strings.TrimSpace(kind),
		truncateLifeRunes(summary, 80), strings.TrimSpace(source), now.Unix())
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected > 0, err
}

// LifeSocialEventSummaryExists 给 learn 侧做“同一事实不双写”的闸门：
// 当天已有同 summary 的社交事件时，自动记忆不再存第二份。
func (d *DB) LifeSocialEventSummaryExists(accountID int64, userID, day, summary string) (bool, error) {
	summary = truncateLifeRunes(strings.TrimSpace(summary), 80)
	if summary == "" {
		return false, nil
	}
	var n int
	err := d.memDB().QueryRow(`SELECT COUNT(*) FROM life_social_events
		WHERE account_id=? AND user_id=? AND day=? AND summary=?`,
		accountID, userID, day, summary).Scan(&n)
	return n > 0, err
}

func (d *DB) ListLifeSocialEventsBetween(accountID int64, userID, fromDay, toDay string, limit int) ([]LifeSocialEvent, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := d.memDB().Query(`SELECT day, tie_name, kind, summary, source, created_at
		FROM life_social_events WHERE account_id=? AND user_id=? AND day>=? AND day<=?
		ORDER BY day DESC, created_at DESC LIMIT ?`, accountID, userID, fromDay, toDay, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []LifeSocialEvent
	for rows.Next() {
		var event LifeSocialEvent
		var created int64
		if err := rows.Scan(&event.Day, &event.TieName, &event.Kind, &event.Summary, &event.Source, &created); err != nil {
			return nil, err
		}
		event.CreatedAt = fromUnix(created)
		events = append(events, event)
	}
	return events, rows.Err()
}
