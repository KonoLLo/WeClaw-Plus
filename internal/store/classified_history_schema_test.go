package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func fixtureObjectCount(t *testing.T, conn *sql.DB) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('classified_chat_sessions','classified_chat_messages','classified_chat_messages_scope')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestExplicitClassifiedHistorySchemaCompatibility(t *testing.T) {
	for _, split := range []bool{false, true} {
		name := "single"
		if split {
			name = "split"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			open := func() *DB {
				var d *DB
				var err error
				if split {
					d, err = OpenSplit(filepath.Join(dir, "core.db"), filepath.Join(dir, "memory.db"), filepath.Join(dir, "logs.db"))
				} else {
					d, err = Open(filepath.Join(dir, "single.db"))
				}
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			d := open()
			defer func() { d.Close() }()
			beforeVersion, beforeExists, err := readSchemaVersion(d.memDB())
			if err != nil {
				t.Fatal(err)
			}
			if fixtureObjectCount(t, d.memDB()) != 0 {
				t.Fatal("normal open unexpectedly enabled candidate structure")
			}
			user := ScopedUserID(1, "fixture-a")
			legacy, err := d.CreateChatSession(1, user, "fixture-history")
			if err != nil {
				t.Fatal(err)
			}
			if err = d.AppendChatSessionMessage(1, legacy.ID, "user", "fixture-old"); err != nil {
				t.Fatal(err)
			}

			if err = prepareClassifiedHistorySchema(d.memDB()); err != nil {
				t.Fatal(err)
			}
			if err = prepareClassifiedHistorySchema(d.memDB()); err != nil {
				t.Fatal("repeat preparation failed", err)
			}
			afterVersion, afterExists, err := readSchemaVersion(d.memDB())
			if err != nil || beforeVersion != afterVersion || beforeExists != afterExists {
				t.Fatal("explicit candidate preparation changed existing schema marker")
			}
			if fixtureObjectCount(t, d.memDB()) != 3 {
				t.Fatal("candidate objects missing")
			}
			if split && (fixtureObjectCount(t, d.db) != 0 || fixtureObjectCount(t, d.logsDB()) != 0) {
				t.Fatal("candidate structure escaped memory layout")
			}
			// Deliberately only seed the candidate namespaces using opaque
			// synthetic data; no persistence API or runtime routing is enabled.
			for _, domain := range []string{"companion", "work"} {
				if _, err = d.memDB().Exec(`INSERT INTO classified_chat_sessions(account_id,user_id,domain,id,created_at,updated_at)
					VALUES(1,?,?,?,1,1)`, user, domain, "fixture-session"); err != nil {
					t.Fatal(err)
				}
			}
			if err = d.Close(); err != nil {
				t.Fatal(err)
			}
			d = open()
			if err = prepareClassifiedHistorySchema(d.memDB()); err != nil {
				t.Fatal("reopen preparation failed", err)
			}
			var n int
			if err = d.memDB().QueryRow("SELECT COUNT(*) FROM classified_chat_sessions").Scan(&n); err != nil || n != 2 {
				t.Fatal("candidate data changed on reopen")
			}
			rows, err := d.ChatSessionMessages(1, user, legacy.ID, 10)
			if err != nil || len(rows) != 1 || rows[0].Text != "fixture-old" {
				t.Fatal("legacy history changed on reopen")
			}
			list, err := d.ListChatSessions(1, user, 10)
			if err != nil || len(list) != 1 || list[0].ID != legacy.ID {
				t.Fatal("candidate records appeared in legacy inventory")
			}
		})
	}
}

func TestExplicitClassifiedHistorySchemaRejectsPartialOrUnexpectedObjects(t *testing.T) {
	for _, stmt := range []string{
		classifiedHistoryObjects[0].ddl, // an exact but incomplete candidate is also refused
		"CREATE TABLE classified_chat_sessions(wrong TEXT)",
		"CREATE VIEW classified_chat_messages AS SELECT 1",
		"CREATE TABLE classified_chat_messages_scope(wrong TEXT)",
	} {
		d := openTestDB(t)
		if _, err := d.memDB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
		if err := prepareClassifiedHistorySchema(d.memDB()); err == nil {
			t.Fatal("unexpected schema should fail closed")
		}
		if fixtureObjectCount(t, d.memDB()) != 1 {
			t.Fatal("partial preparation changed schema")
		}
	}
}
