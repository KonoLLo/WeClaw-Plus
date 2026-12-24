package main

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// Whole-file backups must retain even synthetic classified tables that are
// not yet enabled by the application's normal schema. These are disposable
// fixtures, not a production migration or proposed DDL implementation.
func TestClassifiedFixtureWholeDatabaseBackupAndRestore(t *testing.T) {
	for _, split := range []bool{false, true} {
		name := "single"
		if split {
			name = "split"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			path, err := store.DefaultDBPath()
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultConfig()
			cfg.Storage.Split = split
			cfg.Storage.Dir = filepath.Join(home, "split")
			if err = config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			layout, err := store.SplitPaths(split, cfg.Storage.Dir, path)
			if err != nil {
				t.Fatal(err)
			}
			open := func() *store.DB {
				var d *store.DB
				var err error
				if split {
					d, err = store.OpenSplit(layout.Core, layout.Memory, layout.Logs)
				} else {
					d, err = store.Open(layout.Core)
				}
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			d := open()
			user := store.ScopedUserID(1, "fixture")
			legacy, err := d.CreateChatSession(1, user, "fixture-before")
			if err != nil {
				t.Fatal(err)
			}
			if err = d.AppendChatSessionMessage(1, legacy.ID, "user", "legacy-fixture-before"); err != nil {
				t.Fatal(err)
			}
			if err = d.Close(); err != nil {
				t.Fatal(err)
			}
			// Synthetic sentinel tables demonstrate full-file snapshot
			// coverage; the real candidate initializer remains uncalled.
			write := func(statements ...string) {
				t.Helper()
				db, err := sql.Open("sqlite", layout.Memory)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				for _, stmt := range statements {
					if _, err = db.Exec(stmt); err != nil {
						t.Fatal(err)
					}
				}
			}
			write(`CREATE TABLE classified_chat_sessions(id TEXT PRIMARY KEY, domain TEXT)`,
				`CREATE TABLE classified_chat_messages(id TEXT PRIMARY KEY, session_id TEXT, text TEXT)`,
				`INSERT INTO classified_chat_sessions VALUES('fixture-candidate','companion')`,
				`INSERT INTO classified_chat_messages VALUES('fixture-message','fixture-candidate','candidate-before')`)
			backup, err := backupDatabase()
			if err != nil || backup == "" {
				t.Fatal("snapshot failed", err)
			}
			if changed, err := databaseChangedSinceBackup(backup, layout.Core); err != nil || changed {
				t.Fatal("verified fixture considered changed", err)
			}
			write(`UPDATE classified_chat_messages SET text='candidate-after' WHERE id='fixture-message'`)
			if changed, err := databaseChangedSinceBackup(backup, layout.Core); err != nil || !changed {
				t.Fatal("candidate data change not detected", err)
			}
			if err := restoreDatabase(backup, layout.Core); err != nil {
				t.Fatal("synthetic restore failed", err)
			}
			d = open()
			rows, err := d.ChatSessionMessages(1, user, legacy.ID, 10)
			if err != nil || len(rows) != 1 || rows[0].Text != "legacy-fixture-before" {
				t.Fatal("legacy fixture not restored")
			}
			if err = d.Close(); err != nil {
				t.Fatal(err)
			}
			read, err := store.OpenReadOnly(layout.Memory)
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			var domain, text string
			if err := read.SQL().QueryRow(`SELECT s.domain,m.text
				FROM classified_chat_sessions s JOIN classified_chat_messages m ON s.id=m.session_id
				WHERE s.id='fixture-candidate'`).Scan(&domain, &text); err != nil || domain != "companion" || text != "candidate-before" {
				t.Fatal("candidate fixture not restored")
			}
		})
	}
}
