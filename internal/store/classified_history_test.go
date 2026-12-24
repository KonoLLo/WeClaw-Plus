package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/datadomain"
)

func fixtureClassifiedSession(t *testing.T, account int64, user string, domain datadomain.Domain, session string) datadomain.Session {
	t.Helper()
	owner, err := datadomain.NewOwner(account, user)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := datadomain.NewScope(owner, domain)
	if err != nil {
		t.Fatal(err)
	}
	key, err := datadomain.NewSession(scope, session)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestCandidateClassifiedHistoryScopedOperations(t *testing.T) {
	for _, layout := range []string{"single", "split"} {
		t.Run(layout, func(t *testing.T) {
			dir := t.TempDir()
			var db *DB
			var err error
			if layout == "single" {
				db, err = Open(filepath.Join(dir, "core.db"))
			} else {
				db, err = OpenSplit(filepath.Join(dir, "core.db"), filepath.Join(dir, "memory.db"), filepath.Join(dir, "logs.db"))
			}
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			conn := db.memDB()
			if err = prepareClassifiedHistorySchema(conn); err != nil {
				t.Fatal(err)
			}
			now := time.Unix(1700000000, 0).UTC()
			keys := []datadomain.Session{
				fixtureClassifiedSession(t, 1, "fixture-a", datadomain.Companion, "fixture-session"),
				fixtureClassifiedSession(t, 1, "fixture-a", datadomain.Work, "fixture-session"),
				fixtureClassifiedSession(t, 2, "fixture-a", datadomain.Companion, "fixture-session"),
				fixtureClassifiedSession(t, 1, "fixture-b", datadomain.Companion, "fixture-session"),
				fixtureClassifiedSession(t, 1, "fixture-a", datadomain.Companion, "fixture-other-session"),
			}
			for i, key := range keys {
				if err = createCandidateClassifiedSession(conn, key, "fixture", now); err != nil {
					t.Fatal(err)
				}
				if err = appendCandidateClassifiedMessage(conn, key, "user", string(rune('A'+i)), now); err != nil {
					t.Fatal(err)
				}
			}
			for i, key := range keys {
				messages, err := readCandidateClassifiedMessages(conn, key, 10)
				if err != nil || len(messages) != 1 || messages[0].Text != string(rune('A'+i)) {
					t.Fatal("synthetic ownership isolation or positive read failed")
				}
			}
			if err = createCandidateClassifiedSession(conn, keys[0], "duplicate", now); err == nil {
				t.Fatal("duplicate must not replace existing session")
			}
			if err = appendCandidateClassifiedMessage(conn, keys[0], "assistant", "fixture-second", now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			messages, err := readCandidateClassifiedMessages(conn, keys[0], 1)
			if err != nil || len(messages) != 1 || messages[0].Text != "fixture-second" {
				t.Fatal("bounded history read did not return latest")
			}
			messages, err = readCandidateClassifiedMessages(conn, keys[0], 10)
			if err != nil || len(messages) != 2 || messages[0].Text != "A" || messages[1].Text != "fixture-second" || messages[0].ID >= messages[1].ID {
				t.Fatal("owned history order or duplicate protection changed")
			}

			empty := fixtureClassifiedSession(t, 1, "fixture-a", datadomain.Companion, "fixture-empty")
			if err = createCandidateClassifiedSession(conn, empty, "", now); err != nil {
				t.Fatal(err)
			}
			if rows, err := readCandidateClassifiedMessages(conn, empty, 10); err != nil || len(rows) != 0 {
				t.Fatal("owned empty session must stay distinct from unavailable")
			}

			legacy, err := db.CreateChatSession(1, ScopedUserID(1, "fixture-a"), "legacy fixture")
			if err != nil {
				t.Fatal(err)
			}
			if err = db.AppendChatSessionMessage(1, legacy.ID, "user", "legacy-fixture"); err != nil {
				t.Fatal(err)
			}
			invalid := []datadomain.Session{
				{},
				fixtureClassifiedSession(t, 1, "fixture-a", datadomain.Legacy, legacy.ID),
				fixtureClassifiedSession(t, 1, "fixture-a", datadomain.Work, legacy.ID),
			}
			for _, key := range invalid {
				rows, err := readCandidateClassifiedMessages(conn, key, 10)
				if !errors.Is(err, errCandidateSessionUnavailable) || len(rows) != 0 {
					t.Fatal("unavailable candidate returned data")
				}
				if err = appendCandidateClassifiedMessage(conn, key, "user", "unavailable", now); !errors.Is(err, errCandidateSessionUnavailable) {
					t.Fatal("unavailable candidate accepted a message")
				}
			}
			if err = createCandidateClassifiedSession(conn, invalid[1], "legacy", now); !errors.Is(err, errCandidateSessionUnavailable) {
				t.Fatal("legacy accepted into classified schema")
			}
			if err = appendCandidateClassifiedMessage(conn, keys[0], "system", "fixture", now); err == nil {
				t.Fatal("invalid candidate history role accepted")
			}
			old, err := db.ChatSessionMessages(1, ScopedUserID(1, "fixture-a"), legacy.ID, 10)
			if err != nil || len(old) != 1 || old[0].Text != "legacy-fixture" {
				t.Fatal("candidate affected legacy history")
			}
		})
	}
}

func TestCandidateClassifiedHistoryFailureIsAtomic(t *testing.T) {
	db := openTestDB(t)
	conn := db.memDB()
	if err := prepareClassifiedHistorySchema(conn); err != nil {
		t.Fatal(err)
	}
	key := fixtureClassifiedSession(t, 1, "fixture-a", datadomain.Companion, "fixture-session")
	now := time.Unix(1700000000, 0).UTC()
	if err := createCandidateClassifiedSession(conn, key, "fixture", now); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TRIGGER fixture_fail_update BEFORE UPDATE ON classified_chat_sessions
		BEGIN SELECT RAISE(ABORT,'fixture rejected update'); END`); err != nil {
		t.Fatal(err)
	}
	if err := appendCandidateClassifiedMessage(conn, key, "user", "fixture not saved", now.Add(time.Second)); err == nil {
		t.Fatal("failed parent update must be reported")
	}
	if rows, err := readCandidateClassifiedMessages(conn, key, 10); err != nil || len(rows) != 0 {
		t.Fatal("message survived a rejected transaction")
	}
	if _, err := conn.Exec("DROP TRIGGER fixture_fail_update"); err != nil {
		t.Fatal(err)
	}
	if err := appendCandidateClassifiedMessage(conn, key, "user", "fixture-saved", now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := appendCandidateClassifiedMessage(conn, key, "assistant", "fixture-earlier", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var updated int64
	if err := conn.QueryRow(`SELECT updated_at FROM classified_chat_sessions WHERE id='fixture-session'`).Scan(&updated); err != nil || updated != now.Add(2*time.Second).Unix() {
		t.Fatal("existing timestamp regressed")
	}
	if _, err := conn.Exec(`UPDATE classified_chat_sessions SET ended_at=? WHERE id='fixture-session'`, now.Add(3*time.Second).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := appendCandidateClassifiedMessage(conn, key, "user", "fixture-rejected", now.Add(4*time.Second)); !errors.Is(err, errCandidateSessionUnavailable) {
		t.Fatal("ended session accepted candidate append")
	}
	if rows, err := readCandidateClassifiedMessages(conn, key, 10); err != nil || len(rows) != 2 {
		t.Fatal("ended history altered or unavailable")
	}
	for _, limit := range []int{-1, 0, 401} {
		if rows, err := readCandidateClassifiedMessages(conn, key, limit); !errors.Is(err, errCandidateHistoryArgument) || len(rows) != 0 {
			t.Fatal("invalid limit accepted")
		}
	}
}

func TestCandidateClassifiedHistoryDoesNotPrepareSchemaImplicitly(t *testing.T) {
	db := openTestDB(t)
	key := fixtureClassifiedSession(t, 1, "fixture", datadomain.Companion, "fixture-session")
	now := time.Unix(1700000000, 0).UTC()
	if err := createCandidateClassifiedSession(db.memDB(), key, "fixture", now); err == nil {
		t.Fatal("unprepared structure accepted")
	}
	if n := fixtureObjectCount(t, db.memDB()); n != 0 {
		t.Fatal("implicit candidate initialization occurred")
	}
}
