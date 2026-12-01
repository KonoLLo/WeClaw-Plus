package store

import (
	"fmt"
	"time"
)

type UsageEvent struct {
	UserID       string
	Agent        string
	Model        string
	Kind         string
	InputTokens  int
	OutputTokens int
	ToolCalls    int
	ToolFailures int
	Success      bool
	CreatedAt    time.Time
}

type UsageModelStat struct {
	Model        string
	Requests     int
	Failures     int
	InputTokens  int
	OutputTokens int
	ToolCalls    int
	ToolFailures int
}

type UsageSummary struct {
	Requests     int
	Failures     int
	InputTokens  int
	OutputTokens int
	ToolCalls    int
	ToolFailures int
	Models       []UsageModelStat
}

func (d *DB) RecordUsage(event UsageEvent) error {
	accountID, err := scopedAccountID(event.UserID)
	if err != nil {
		return err
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now()
	}
	_, err = d.logsDB().Exec(`INSERT INTO usage_events(account_id, user_id, agent, model, kind, input_tokens, output_tokens, tool_calls, tool_failures, success, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		accountID, event.UserID, event.Agent, event.Model, event.Kind, event.InputTokens, event.OutputTokens,
		event.ToolCalls, event.ToolFailures, boolInt(event.Success), unixTime(event.CreatedAt))
	if err != nil {
		return fmt.Errorf("记录用量失败：%w", err)
	}
	return nil
}

// SubmitUsage records a usage event on the background writer. The account scope
// is resolved synchronously so an invalid user ID still surfaces as an error.
func (d *DB) SubmitUsage(event UsageEvent) error {
	accountID, err := scopedAccountID(event.UserID)
	if err != nil {
		return err
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now()
	}
	createdAt := unixTime(event.CreatedAt)
	success := boolInt(event.Success)
	d.async.Submit(d.logsDB(), func(x execer) error {
		_, err := x.Exec(`INSERT INTO usage_events(account_id, user_id, agent, model, kind, input_tokens, output_tokens, tool_calls, tool_failures, success, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			accountID, event.UserID, event.Agent, event.Model, event.Kind, event.InputTokens, event.OutputTokens,
			event.ToolCalls, event.ToolFailures, success, createdAt)
		return err
	})
	return nil
}

func (d *DB) UsageSummarySince(userID string, since time.Time) (UsageSummary, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return UsageSummary{}, err
	}
	var summary UsageSummary
	rows, err := d.logsDB().Query(`SELECT model,
		COUNT(*), SUM(CASE WHEN success=0 THEN 1 ELSE 0 END),
		SUM(input_tokens), SUM(output_tokens), SUM(tool_calls), SUM(tool_failures)
		FROM usage_events WHERE account_id=? AND user_id=? AND created_at>=?
		GROUP BY model ORDER BY COUNT(*) DESC`, accountID, userID, unixTime(since))
	if err != nil {
		return summary, fmt.Errorf("读取用量失败：%w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var stat UsageModelStat
		if err := rows.Scan(&stat.Model, &stat.Requests, &stat.Failures, &stat.InputTokens, &stat.OutputTokens, &stat.ToolCalls, &stat.ToolFailures); err != nil {
			return summary, err
		}
		summary.Models = append(summary.Models, stat)
		summary.Requests += stat.Requests
		summary.Failures += stat.Failures
		summary.InputTokens += stat.InputTokens
		summary.OutputTokens += stat.OutputTokens
		summary.ToolCalls += stat.ToolCalls
		summary.ToolFailures += stat.ToolFailures
	}
	return summary, rows.Err()
}

func (d *DB) CleanupUsage(maxAge time.Duration) (int, error) {
	cutoff := time.Now().Add(-maxAge)
	result, err := d.logsDB().Exec(`DELETE FROM usage_events WHERE created_at<?`, unixTime(cutoff))
	if err != nil {
		return 0, fmt.Errorf("清理用量历史失败：%w", err)
	}
	count, _ := result.RowsAffected()
	return int(count), nil
}
