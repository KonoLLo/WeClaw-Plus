package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSplitRejectsUnsupportedClassifiedStructureBeforeCopy(t *testing.T) {
	for _, location := range []string{"core", "memory", "logs", "partial"} {
		t.Run(location, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "core.db")
			layout, err := SplitPaths(true, filepath.Join(dir, "split"), source)
			if err != nil {
				t.Fatal(err)
			}
			db, err := Open(source)
			if err != nil {
				t.Fatal(err)
			}
			u := ScopedUserID(1, "fixture")
			session, err := db.CreateChatSession(1, u, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			if err = db.AppendChatSessionMessage(1, session.ID, "user", "fixture-before"); err != nil {
				t.Fatal(err)
			}
			if location == "core" {
				if err = prepareClassifiedHistorySchema(db.SQL()); err != nil {
					t.Fatal(err)
				}
			} else if location == "partial" {
				if _, err = db.SQL().Exec(`CREATE TABLE classified_chat_sessions(id TEXT PRIMARY KEY)`); err != nil {
					t.Fatal(err)
				}
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if location == "memory" || location == "logs" {
				other, err := OpenSplit(layout.Core, layout.Memory, layout.Logs)
				if err != nil {
					t.Fatal(err)
				}
				target := other.memDB()
				if location == "logs" {
					target = other.logsDB()
				}
				if err = prepareClassifiedHistorySchema(target); err != nil {
					t.Fatal(err)
				}
				if err = other.Close(); err != nil {
					t.Fatal(err)
				}
			}
			report, err := SplitDatabase(SplitOptions{Source: source, Dir: filepath.Join(dir, "split")})
			if report != nil || !errors.Is(err, errClassifiedSplitUnsupported) {
				t.Fatal("unsupported candidate structure should stop splitting")
			}
			// Source and target user data must not change during refusal.
			check, err := OpenReadOnly(source)
			if err != nil {
				t.Fatal(err)
			}
			var markerCount int
			if err = check.SQL().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='split_migration_state'`).Scan(&markerCount); err != nil || markerCount != 0 {
				t.Fatal("split checkpoint should not exist")
			}
			var count int
			if err = check.SQL().QueryRow(`SELECT COUNT(*) FROM chat_session_messages WHERE session_id=?`, session.ID).Scan(&count); err != nil || count != 1 {
				t.Fatal("source history changed")
			}
			if err = check.Close(); err != nil {
				t.Fatal(err)
			}
			if location == "core" || location == "partial" {
				for _, path := range []string{layout.Memory, layout.Logs} {
					if _, err = os.Stat(path); !os.IsNotExist(err) {
						t.Fatal("unsupported source should not create destination")
					}
				}
			} else {
				// Existing target layout was present before guard; no history
				// may have been copied into the memory DB during this refusal.
				target, err := sql.Open("sqlite", layout.Memory)
				if err != nil {
					t.Fatal(err)
				}
				if err = target.QueryRow("SELECT COUNT(*) FROM chat_session_messages").Scan(&count); err != nil || count != 0 {
					t.Fatal("history copied before guard")
				}
				target.Close()
			}
		})
	}
}
