package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// This is a deliberately unconnected, explicit candidate schema preparation
// helper for M2. Normal Open, OpenSplit and migrate must not call it. No read,
// write, migration, mode selection, or authorization API is introduced here.
type classifiedHistoryObject struct {
	name, kind, table, ddl string
}

var classifiedHistoryObjects = []classifiedHistoryObject{
	{
		name: "classified_chat_sessions", kind: "table", table: "classified_chat_sessions",
		ddl: `CREATE TABLE classified_chat_sessions (
			account_id INTEGER NOT NULL CHECK(account_id>0),
			user_id TEXT NOT NULL CHECK(length(user_id)>0),
			domain TEXT NOT NULL CHECK(domain IN ('companion','work')),
			id TEXT NOT NULL CHECK(length(id)>0),
			title TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			ended_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY(account_id,user_id,domain,id)
		)`,
	},
	{
		name: "classified_chat_messages", kind: "table", table: "classified_chat_messages",
		ddl: `CREATE TABLE classified_chat_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL CHECK(account_id>0),
			user_id TEXT NOT NULL CHECK(length(user_id)>0),
			domain TEXT NOT NULL CHECK(domain IN ('companion','work')),
			session_id TEXT NOT NULL CHECK(length(session_id)>0),
			role TEXT NOT NULL,
			text TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			FOREIGN KEY(account_id,user_id,domain,session_id)
			REFERENCES classified_chat_sessions(account_id,user_id,domain,id)
		)`,
	},
	{
		name: "classified_chat_messages_scope", kind: "index", table: "classified_chat_messages",
		ddl: `CREATE INDEX classified_chat_messages_scope
			ON classified_chat_messages(account_id,user_id,domain,session_id,id)`,
	},
}

var errClassifiedHistorySchema = errors.New("classified history schema not prepared: inconsistent structure")

// prepareClassifiedHistorySchema explicitly prepares empty candidate tables at
// the caller-selected memory connection, only when all objects are absent.
// Repeated preparation of the exact known schema is a no-op. A partial or
// unknown schema is rejected rather than overwritten. Legacy history is never
// read, copied, classified, moved or deleted. SQL foreign keys may be disabled
// on split connections: future ownership checks must not depend on them.
func prepareClassifiedHistorySchema(conn *sql.DB) error {
	if conn == nil {
		return errClassifiedHistorySchema
	}
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("prepare candidate history structure: %w", err)
	}
	defer tx.Rollback()
	present := 0
	for _, object := range classifiedHistoryObjects {
		var kind, table string
		var ddl sql.NullString
		err = tx.QueryRow(`SELECT type,tbl_name,sql FROM sqlite_master
			WHERE name=? COLLATE NOCASE`, object.name).Scan(&kind, &table, &ddl)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect candidate history structure: %w", err)
		}
		if kind != object.kind || table != object.table || !ddl.Valid ||
			normalizeClassifiedDDL(ddl.String) != normalizeClassifiedDDL(object.ddl) {
			return errClassifiedHistorySchema
		}
		present++
	}
	if present != 0 && present != len(classifiedHistoryObjects) {
		return errClassifiedHistorySchema
	}
	if present == 0 {
		for _, object := range classifiedHistoryObjects {
			if _, err := tx.Exec(object.ddl); err != nil {
				return fmt.Errorf("prepare candidate history structure: %w", err)
			}
		}
	}
	return tx.Commit()
}

func normalizeClassifiedDDL(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
