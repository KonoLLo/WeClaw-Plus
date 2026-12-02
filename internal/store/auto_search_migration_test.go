package store

import (
	"path/filepath"
	"testing"
)

func TestMigrateAutoSearchDefaultOff(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SetAccountAutoSearch(1, true); err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateAutoSearchDefaultOff(); err != nil {
		t.Fatal(err)
	}
	settings, err := db.GetAccountSettings(1)
	if err != nil {
		t.Fatal(err)
	}
	if settings.AutoSearch {
		t.Fatalf("migration must turn existing auto search off: %#v", settings)
	}
	if err := db.SetAccountAutoSearch(1, true); err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateAutoSearchDefaultOff(); err != nil {
		t.Fatal(err)
	}
	settings, err = db.GetAccountSettings(1)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.AutoSearch {
		t.Fatalf("migration must not override a later manual enable: %#v", settings)
	}
}
