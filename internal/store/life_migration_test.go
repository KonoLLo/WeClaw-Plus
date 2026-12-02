package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestEnsureCompanionSchemaMigratesImpulseEnergy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-impulse.db")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`CREATE TABLE y_impulse_state (
		account_id INTEGER NOT NULL,
		user_id TEXT NOT NULL,
		valence REAL NOT NULL DEFAULT 0,
		until INTEGER NOT NULL DEFAULT 0,
		reason TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (account_id, user_id))`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TABLE memory_entries (
		id INTEGER PRIMARY KEY AUTOINCREMENT, account_id INTEGER NOT NULL, user_id TEXT NOT NULL,
		text TEXT NOT NULL, created_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := ensureCompanionSchema(conn); err != nil {
		t.Fatal(err)
	}
	if !hasColumnDB(conn, "y_impulse_state", "energy") {
		t.Fatal("legacy y_impulse_state missing migrated energy column")
	}
}

func TestEnsureCompanionSchemaMigratesLegacyEventChainColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`CREATE TABLE z_event_pool (
		id INTEGER PRIMARY KEY AUTOINCREMENT, account_id INTEGER NOT NULL, user_id TEXT NOT NULL,
		day TEXT NOT NULL, title TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'event',
		stage TEXT NOT NULL DEFAULT 'trigger', status TEXT NOT NULL DEFAULT 'pending',
		weight INTEGER NOT NULL DEFAULT 1, detail TEXT NOT NULL DEFAULT '',
		activate_at INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TABLE memory_entries (
		id INTEGER PRIMARY KEY AUTOINCREMENT, account_id INTEGER NOT NULL, user_id TEXT NOT NULL,
		text TEXT NOT NULL, created_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := ensureCompanionSchema(conn); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"chain_id", "chain_step", "chain_open", "chain_hint", "expires_day", "chain_applied"} {
		if !hasColumnDB(conn, "z_event_pool", column) {
			t.Fatalf("legacy z_event_pool missing migrated column %s", column)
		}
	}
}
