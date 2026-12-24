package datadomain_test

import (
	"database/sql"
	"fmt"
	"testing"

	_ "modernc.org/sqlite"
)

// TestCandidatePersistenceContract is an isolated in-memory model of the
// proposed ADR, not the application's schema, migration or store API. It
// intentionally opens no existing database and uses only synthetic data.
func TestCandidatePersistenceContract(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("foreign_keys_%t", enabled), func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			mustExec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			if enabled {
				mustExec("PRAGMA foreign_keys=ON")
			} else {
				mustExec("PRAGMA foreign_keys=OFF")
			}
			// This existing synthetic legacy table predates the candidate
			// contract; the candidate schema is deliberately separate.
			mustExec(`CREATE TABLE fixture_legacy_history (
				session_id TEXT PRIMARY KEY,
				text TEXT NOT NULL
			)`)
			mustExec(`INSERT INTO fixture_legacy_history VALUES ('fixture-session','legacy-fixture')`)
			mustExec(`CREATE TABLE fixture_classified_sessions (
				account_id INTEGER NOT NULL CHECK(account_id>0),
				user_id TEXT NOT NULL CHECK(length(user_id)>0),
				domain TEXT NOT NULL CHECK(domain IN ('companion','work')),
				session_id TEXT NOT NULL CHECK(length(session_id)>0),
				PRIMARY KEY(account_id,user_id,domain,session_id)
			)`)
			mustExec(`CREATE TABLE fixture_classified_messages (
				id INTEGER PRIMARY KEY,
				account_id INTEGER NOT NULL,
				user_id TEXT NOT NULL,
				domain TEXT NOT NULL CHECK(domain IN ('companion','work')),
				session_id TEXT NOT NULL,
				text TEXT NOT NULL,
				FOREIGN KEY(account_id,user_id,domain,session_id)
					REFERENCES fixture_classified_sessions(account_id,user_id,domain,session_id)
			)`)
			fixtures := []struct {
				account                     int64
				user, domain, session, text string
			}{
				{1, "fixture-a", "companion", "fixture-session", "fixture-1"},
				{1, "fixture-a", "work", "fixture-session", "fixture-2"},
				{1, "fixture-b", "companion", "fixture-session", "fixture-3"},
				{2, "fixture-a", "companion", "fixture-session", "fixture-4"},
				{1, "fixture-a", "companion", "fixture-other", "fixture-5"},
			}
			for i, f := range fixtures {
				mustExec(`INSERT INTO fixture_classified_sessions VALUES (?,?,?,?)`, f.account, f.user, f.domain, f.session)
				mustExec(`INSERT INTO fixture_classified_messages VALUES (?,?,?,?,?,?)`, i+1, f.account, f.user, f.domain, f.session, f.text)
			}
			for _, f := range fixtures {
				// This is only a fixture read; a matching tuple is not
				// authentication and never authorizes application access.
				rows, err := db.Query(`SELECT m.text FROM fixture_classified_sessions s
					JOIN fixture_classified_messages m
					ON s.account_id=m.account_id AND s.user_id=m.user_id
					AND s.domain=m.domain AND s.session_id=m.session_id
					WHERE s.account_id=? AND s.user_id=? AND s.domain=? AND s.session_id=?`,
					f.account, f.user, f.domain, f.session)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for rows.Next() {
					var text string
					if err := rows.Scan(&text); err != nil {
						rows.Close()
						t.Fatal(err)
					}
					got = append(got, text)
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				rows.Close()
				if len(got) != 1 || got[0] != f.text {
					t.Fatal("candidate data scope failed to preserve synthetic ownership")
				}
			}
			for _, domain := range []string{"", "unknown", "legacy"} {
				if _, err := db.Exec(`INSERT INTO fixture_classified_sessions VALUES (1,'fixture-a',?,'fixture-invalid')`, domain); err == nil {
					t.Fatal("candidate must refuse an unclassified active domain")
				}
			}
			// An absent parent never contributes to a classified read,
			// even in this model when physical foreign keys are disabled.
			_, childErr := db.Exec(`INSERT INTO fixture_classified_messages VALUES
				(100,1,'fixture-a','work','fixture-no-parent','orphan-fixture')`)
			if enabled && childErr == nil {
				t.Fatal("candidate parent constraint not enforced")
			}
			if !enabled && childErr != nil {
				t.Fatal("fixture with disabled foreign keys did not initialize")
			}
			var orphanCount int
			if err := db.QueryRow(`SELECT count(*) FROM fixture_classified_sessions s
				JOIN fixture_classified_messages m ON s.account_id=m.account_id
				AND s.user_id=m.user_id AND s.domain=m.domain AND s.session_id=m.session_id
				WHERE s.session_id='fixture-no-parent'`).Scan(&orphanCount); err != nil || orphanCount != 0 {
				t.Fatal("unowned synthetic record must remain unavailable")
			}
			var text string
			var count int
			if err := db.QueryRow("SELECT count(*),min(text) FROM fixture_legacy_history").Scan(&count, &text); err != nil || count != 1 || text != "legacy-fixture" {
				t.Fatal("candidate model changed synthetic legacy history")
			}
		})
	}
}
