package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/datadomain"
)

// Unconnected candidate data operations. These have no runtime callers, do
// not prepare a schema, do not route requests, and are not authorization APIs.
// A future caller must establish account binding and permissions separately.
var (
	errCandidateSessionUnavailable = errors.New("classified session unavailable")
	errCandidateHistoryArgument    = errors.New("invalid classified history metadata")
)

type candidateHistoryKey struct {
	accountID int64
	userID    string
	domain    string
	id        string
}

func candidateKey(session datadomain.Session) (candidateHistoryKey, error) {
	scope := session.Scope()
	if !scope.IsActiveDomain() || !session.SameSession(session) {
		return candidateHistoryKey{}, errCandidateSessionUnavailable
	}
	owner := scope.Owner()
	return candidateHistoryKey{
		accountID: owner.AccountID(),
		userID:    ScopedUserID(owner.AccountID(), owner.UserID()),
		domain:    string(scope.Domain()),
		id:        session.ID(),
	}, nil
}

// createCandidateClassifiedSession creates only a new, explicitly labeled
// candidate record. Existing records are never replaced or reclassified.
func createCandidateClassifiedSession(conn *sql.DB, session datadomain.Session, title string, now time.Time) error {
	key, err := candidateKey(session)
	if err != nil || conn == nil {
		return errCandidateSessionUnavailable
	}
	if now.IsZero() || now.Unix() <= 0 {
		return errCandidateHistoryArgument
	}
	result, err := conn.Exec(`INSERT INTO classified_chat_sessions(
		account_id,user_id,domain,id,title,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, key.accountID, key.userID, key.domain, key.id, title, now.Unix(), now.Unix())
	if err != nil {
		return fmt.Errorf("candidate session creation failed: %w", err)
	}
	return requireCandidateRow(result)
}

func requireCandidateRow(result sql.Result) error {
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("candidate history write result: %w", err)
	}
	if n != 1 {
		return errCandidateSessionUnavailable
	}
	return nil
}

// appendCandidateClassifiedMessage constrains the parent and child to the
// same established tuple in a transaction, even on layouts with FK disabled.
// It cannot create a parent, reopen an ended session, or write legacy rows.
func appendCandidateClassifiedMessage(conn *sql.DB, session datadomain.Session, role, text string, now time.Time) error {
	key, err := candidateKey(session)
	if err != nil || conn == nil {
		return errCandidateSessionUnavailable
	}
	if (role != "user" && role != "assistant") || strings.TrimSpace(text) == "" ||
		now.IsZero() || now.Unix() <= 0 {
		return errCandidateHistoryArgument
	}
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("candidate history transaction: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.Exec(`INSERT INTO classified_chat_messages(
		account_id,user_id,domain,session_id,role,text,created_at)
		SELECT account_id,user_id,domain,id,?,?,?
		FROM classified_chat_sessions
		WHERE account_id=? AND user_id=? AND domain=? AND id=? AND ended_at=0`,
		role, text, now.Unix(), key.accountID, key.userID, key.domain, key.id)
	if err != nil {
		return fmt.Errorf("candidate message creation failed: %w", err)
	}
	if err := requireCandidateRow(result); err != nil {
		return err
	}
	result, err = tx.Exec(`UPDATE classified_chat_sessions
		SET updated_at=MAX(updated_at,?)
		WHERE account_id=? AND user_id=? AND domain=? AND id=? AND ended_at=0`,
		now.Unix(), key.accountID, key.userID, key.domain, key.id)
	if err != nil {
		return fmt.Errorf("candidate session timestamp update failed: %w", err)
	}
	if err := requireCandidateRow(result); err != nil {
		return err
	}
	return tx.Commit()
}

// readCandidateClassifiedMessages reads only the specified candidate tuple,
// never legacy history. An owned empty session is distinguishable from an
// unavailable one, with no other-domain fallback. This is not a permission
// decision. Limits are intentionally bounded for this isolated contract.
func readCandidateClassifiedMessages(conn *sql.DB, session datadomain.Session, limit int) ([]ChatSessionMessage, error) {
	key, err := candidateKey(session)
	if err != nil || conn == nil {
		return nil, errCandidateSessionUnavailable
	}
	if limit <= 0 || limit > 400 {
		return nil, errCandidateHistoryArgument
	}
	rows, err := conn.Query(`SELECT m.id,m.role,m.text,m.created_at
		FROM classified_chat_sessions s LEFT JOIN classified_chat_messages m
		ON m.account_id=s.account_id AND m.user_id=s.user_id
		AND m.domain=s.domain AND m.session_id=s.id
		WHERE s.account_id=? AND s.user_id=? AND s.domain=? AND s.id=?
		ORDER BY m.id DESC LIMIT ?`, key.accountID, key.userID, key.domain, key.id, limit)
	if err != nil {
		return nil, fmt.Errorf("candidate history read failed: %w", err)
	}
	defer rows.Close()
	seen := false
	messages := make([]ChatSessionMessage, 0, limit)
	for rows.Next() {
		seen = true
		var id, created sql.NullInt64
		var role, text sql.NullString
		if err := rows.Scan(&id, &role, &text, &created); err != nil {
			return nil, err
		}
		if !id.Valid {
			continue
		}
		if !role.Valid || !text.Valid || !created.Valid ||
			(role.String != "user" && role.String != "assistant") {
			return nil, errCandidateSessionUnavailable
		}
		messages = append(messages, ChatSessionMessage{
			ID: id.Int64, Role: role.String, Text: text.String, CreatedAt: created.Int64,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !seen {
		return nil, errCandidateSessionUnavailable
	}
	for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
		messages[i], messages[j] = messages[j], messages[i]
	}
	return messages, nil
}
