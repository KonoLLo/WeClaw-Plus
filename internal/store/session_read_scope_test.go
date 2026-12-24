package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/datadomain"
)

func TestLegacySessionReadScope(t *testing.T) {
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
			user := ScopedUserID(1, "fixture-a")
			session, err := db.CreateChatSession(1, user, "fixture first")
			if err != nil {
				t.Fatal(err)
			}
			for _, msg := range []struct{ role, text string }{{"user", "fixture first"}, {"assistant", "fixture second"}, {"user", "fixture third"}} {
				if err = db.AppendChatSessionMessage(1, session.ID, msg.role, msg.text); err != nil {
					t.Fatal(err)
				}
			}
			messages, err := db.ChatSessionMessages(1, user, session.ID, 2)
			if err != nil || len(messages) != 2 || messages[0].Text != "fixture second" ||
				messages[1].Text != "fixture third" || messages[0].ID >= messages[1].ID {
				t.Fatal("owned session ordering or limit changed")
			}
			for _, tc := range []struct {
				name          string
				accountID     int64
				user, session string
			}{
				{"unclassified", 1, "", session.ID},
				{"unscoped historical identity", 1, "fixture-a", session.ID},
				{"different owner", 1, ScopedUserID(1, "fixture-b"), session.ID},
				{"different account", 2, ScopedUserID(2, "fixture-a"), session.ID},
				{"inconsistent account", 2, user, session.ID},
				{"missing session", 1, user, "fixture-not-found"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rows, err := db.ChatSessionMessages(tc.accountID, tc.user, tc.session, 2)
					if !errors.Is(err, ErrSessionUnavailable) || len(rows) != 0 {
						t.Fatal("out-of-scope or unavailable session should not return data")
					}
				})
			}
			owner, err := datadomain.NewOwner(1, "fixture-a")
			if err != nil {
				t.Fatal(err)
			}
			for _, domain := range []datadomain.Domain{datadomain.Companion, datadomain.Work} {
				scoped, err := datadomain.NewScope(owner, domain)
				if err != nil {
					t.Fatal(err)
				}
				key, err := datadomain.NewSession(scoped, session.ID)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := db.readLegacySessionMessages(key, 2)
				if !errors.Is(err, ErrSessionUnavailable) || len(rows) != 0 {
					t.Fatal("legacy read must not be reclassified as active mode")
				}
			}
			empty, err := db.CreateChatSession(1, user, "")
			if err != nil {
				t.Fatal(err)
			}
			rows, err := db.ChatSessionMessages(1, user, empty.ID, 2)
			if err != nil || len(rows) != 0 {
				t.Fatal("an owned empty session must remain readable")
			}
			// A read is not a migration or write: existing messages remain intact.
			rows, err = db.ChatSessionMessages(1, user, session.ID, 0)
			if err != nil || len(rows) != 3 {
				t.Fatal("scope validation changed persisted history")
			}
		})
	}
}
