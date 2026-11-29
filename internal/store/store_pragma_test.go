package store

import (
	"path/filepath"
	"testing"
)

func TestOpenAppliesPragmasToNewConnections(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Drop the existing connection so the next query opens a fresh one; the
	// pragmas must come from the DSN, not from an earlier Exec.
	db.SQL().SetMaxIdleConns(0)

	var foreignKeys, busyTimeout int
	if err := db.SQL().QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if foreignKeys != 1 || busyTimeout != 5000 {
		t.Fatalf("new connection lost pragmas: foreign_keys=%d busy_timeout=%d", foreignKeys, busyTimeout)
	}
}
