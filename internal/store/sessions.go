package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/datadomain"
)

// ChatSession is one resumable conversation for a scoped user. Message bodies
// live in chat_session_messages so a restart (or /resume) can rebuild the short
// -term context that otherwise only exists in the agent's memory.
type ChatSession struct {
	ID           string
	AccountID    int64
	UserID       string
	Title        string
	MessageCount int
	CreatedAt    time.Time
	UpdatedAt    time.Time
	EndedAt      time.Time
}

type ChatSessionMessage struct {
	ID        int64
	Role      string
	Text      string
	CreatedAt int64
}

func newChatSessionID(now time.Time) (string, error) {
	raw := make([]byte, 3)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return now.Format("20060102-150405") + "-" + hex.EncodeToString(raw), nil
}

func chatSessionTitle(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "新会话"
	}
	runes := []rune(text)
	if len(runes) > 20 {
		return string(runes[:20]) + "…"
	}
	return string(runes)
}

func (d *DB) CreateChatSession(accountID int64, userID, firstMessage string) (ChatSession, error) {
	now := time.Now()
	id, err := newChatSessionID(now)
	if err != nil {
		return ChatSession{}, err
	}
	session := ChatSession{
		ID: id, AccountID: accountID, UserID: userID,
		Title: chatSessionTitle(firstMessage), CreatedAt: now, UpdatedAt: now,
	}
	if _, err := d.memDB().Exec(`INSERT INTO chat_sessions(id, account_id, user_id, title, created_at, updated_at, ended_at)
		VALUES(?, ?, ?, ?, ?, ?, 0)`,
		session.ID, accountID, userID, session.Title, now.Unix(), now.Unix()); err != nil {
		return ChatSession{}, err
	}
	return session, nil
}

func scanChatSession(row interface{ Scan(...any) error }) (ChatSession, error) {
	var session ChatSession
	var created, updated, ended int64
	if err := row.Scan(&session.ID, &session.AccountID, &session.UserID, &session.Title,
		&session.MessageCount, &created, &updated, &ended); err != nil {
		return ChatSession{}, err
	}
	session.CreatedAt = time.Unix(created, 0)
	session.UpdatedAt = time.Unix(updated, 0)
	session.EndedAt = fromUnix(ended)
	return session, nil
}

const chatSessionColumns = `s.id, s.account_id, s.user_id, s.title,
	(SELECT COUNT(*) FROM chat_session_messages m WHERE m.session_id = s.id) AS message_count,
	s.created_at, s.updated_at, s.ended_at`

func (d *DB) CurrentChatSession(accountID int64, userID string) (ChatSession, bool, error) {
	row := d.memDB().QueryRow(`SELECT `+chatSessionColumns+` FROM chat_sessions s
		WHERE s.account_id=? AND s.user_id=? AND s.ended_at=0
		ORDER BY s.updated_at DESC LIMIT 1`, accountID, userID)
	session, err := scanChatSession(row)
	if err == sql.ErrNoRows {
		return ChatSession{}, false, nil
	}
	if err != nil {
		return ChatSession{}, false, err
	}
	return session, true, nil
}

func (d *DB) EndChatSession(accountID int64, userID, sessionID string) error {
	now := time.Now().Unix()
	_, err := d.memDB().Exec(`UPDATE chat_sessions SET ended_at=?, updated_at=?
		WHERE account_id=? AND user_id=? AND id=? AND ended_at=0`, now, now, accountID, userID, sessionID)
	return err
}

func (d *DB) ReopenChatSession(accountID int64, userID, sessionID string) error {
	now := time.Now().Unix()
	result, err := d.memDB().Exec(`UPDATE chat_sessions SET ended_at=0, updated_at=?
		WHERE account_id=? AND user_id=? AND id=?`, now, accountID, userID, sessionID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return fmt.Errorf("会话不存在")
	}
	return nil
}

func (d *DB) ListChatSessions(accountID int64, userID string, limit int) ([]ChatSession, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := d.memDB().Query(`SELECT `+chatSessionColumns+` FROM chat_sessions s
		WHERE s.account_id=? AND s.user_id=?
		ORDER BY s.updated_at DESC LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := make([]ChatSession, 0, limit)
	for rows.Next() {
		session, err := scanChatSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

// FindChatSession matches by full id or by the random suffix shown to the user.
func (d *DB) FindChatSession(accountID int64, userID, reference string) (ChatSession, bool, error) {
	reference = strings.TrimPrefix(strings.TrimSpace(reference), "#")
	if reference == "" {
		return ChatSession{}, false, nil
	}
	rows, err := d.memDB().Query(`SELECT `+chatSessionColumns+` FROM chat_sessions s
		WHERE s.account_id=? AND s.user_id=? ORDER BY s.updated_at DESC LIMIT 50`, accountID, userID)
	if err != nil {
		return ChatSession{}, false, err
	}
	defer rows.Close()
	var hits []ChatSession
	for rows.Next() {
		session, err := scanChatSession(rows)
		if err != nil {
			return ChatSession{}, false, err
		}
		if session.ID == reference || strings.HasSuffix(session.ID, reference) ||
			strings.HasPrefix(session.ID, reference) {
			hits = append(hits, session)
		}
	}
	if err := rows.Err(); err != nil {
		return ChatSession{}, false, err
	}
	if len(hits) == 0 {
		return ChatSession{}, false, nil
	}
	if len(hits) > 1 {
		return ChatSession{}, false, fmt.Errorf("匹配到多个会话，请把会话号多写几位（如 /继续会话 6b1dad）")
	}
	return hits[0], true, nil
}

func (d *DB) AppendChatSessionMessage(accountID int64, sessionID, role, text string) error {
	now := time.Now().Unix()
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO chat_session_messages(account_id, session_id, role, text, created_at)
		VALUES(?, ?, ?, ?, ?)`, accountID, sessionID, role, text, now); err != nil {
		return err
	}
	title := ""
	if role == "user" {
		title = chatSessionTitle(text)
	}
	if _, err := tx.Exec(`UPDATE chat_sessions SET updated_at=?,
		title=CASE WHEN ?<>'' AND (title='' OR title='新会话') THEN ? ELSE title END
		WHERE account_id=? AND id=?`, now, title, title, accountID, sessionID); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrSessionUnavailable is deliberately identical for missing and mismatched
// session ownership. It does not identify another account or user.
var ErrSessionUnavailable = errors.New("会话不可读取")

// ChatSessionMessages reads existing, unclassified (legacy) history, requiring
// the account and canonical user scope already established by the caller. This
// is an ownership constraint, not authentication or a new mode selection.
// No persisted row is relabeled, migrated or copied.
func (d *DB) ChatSessionMessages(accountID int64, userID, sessionID string, limit int) ([]ChatSessionMessage, error) {
	parsedID, rawUserID, err := ParseScopedUserID(userID)
	if err != nil || parsedID != accountID || ScopedUserID(accountID, rawUserID) != userID {
		return nil, ErrSessionUnavailable
	}
	owner, err := datadomain.NewOwner(accountID, rawUserID)
	if err != nil {
		return nil, ErrSessionUnavailable
	}
	scope, err := datadomain.NewScope(owner, datadomain.Legacy)
	if err != nil {
		return nil, ErrSessionUnavailable
	}
	key, err := datadomain.NewSession(scope, sessionID)
	if err != nil {
		return nil, ErrSessionUnavailable
	}
	return d.readLegacySessionMessages(key, limit)
}

func (d *DB) readLegacySessionMessages(session datadomain.Session, limit int) ([]ChatSessionMessage, error) {
	scope := session.Scope()
	owner := scope.Owner()
	if scope.Domain() != datadomain.Legacy || !session.SameSession(session) {
		return nil, ErrSessionUnavailable
	}
	if limit <= 0 {
		limit = 400
	}
	// A left join distinguishes an owned, empty session from an unavailable
	// one in the same read, and constrains both rows to their established owner.
	rows, err := d.memDB().Query(`SELECT m.id, m.role, m.text, m.created_at
		FROM chat_sessions s LEFT JOIN chat_session_messages m
		ON m.session_id=s.id AND m.account_id=s.account_id
		WHERE s.account_id=? AND s.user_id=? AND s.id=?
		ORDER BY m.id DESC LIMIT ?`, owner.AccountID(), ScopedUserID(owner.AccountID(), owner.UserID()), session.ID(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]ChatSessionMessage, 0, min(limit, 400))
	seen := false
	for rows.Next() {
		seen = true
		var id, created sql.NullInt64
		var role, text sql.NullString
		if err := rows.Scan(&id, &role, &text, &created); err != nil {
			return nil, err
		}
		if id.Valid {
			if !role.Valid || !text.Valid || !created.Valid {
				return nil, ErrSessionUnavailable
			}
			messages = append(messages, ChatSessionMessage{
				ID: id.Int64, Role: role.String, Text: text.String, CreatedAt: created.Int64,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !seen {
		return nil, ErrSessionUnavailable
	}
	for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
		messages[i], messages[j] = messages[j], messages[i]
	}
	return messages, nil
}

func (d *DB) DeleteUserChatSessions(accountID int64, userID string) error {
	if _, err := d.memDB().Exec(`DELETE FROM chat_session_messages WHERE account_id=? AND session_id IN
		(SELECT id FROM chat_sessions WHERE account_id=? AND user_id=?)`, accountID, accountID, userID); err != nil {
		return err
	}
	_, err := d.memDB().Exec(`DELETE FROM chat_sessions WHERE account_id=? AND user_id=?`, accountID, userID)
	return err
}
