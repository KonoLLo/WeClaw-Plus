package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestStorageQuotaDefaultsAndOverride(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if quota, err := db.GetStorageQuota(1); err != nil || quota != 0 {
		t.Fatalf("default quota=%d err=%v", quota, err)
	}
	if err := db.SetStorageQuota(1, 4096); err != nil {
		t.Fatal(err)
	}
	if quota, err := db.GetStorageQuota(1); err != nil || quota != 4096 {
		t.Fatalf("saved quota=%d err=%v", quota, err)
	}
	if err := db.SetStorageQuota(1, -1); err == nil {
		t.Fatal("negative quota accepted")
	}
	if err := db.SetStorageQuota(999, 4096); err == nil {
		t.Fatal("missing account accepted")
	}
}

func TestDatabaseMaintenanceCheckpointAndVacuum(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("maintenance", "owner", "Maintenance", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if err := db.RecordUsage(UsageEvent{UserID: ScopedUserID(account.ID, "u"), Kind: "chat", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SQL().Exec(`DELETE FROM usage_events`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`CREATE TABLE maintenance_bloat(value BLOB)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if _, err := db.SQL().Exec(`INSERT INTO maintenance_bloat VALUES(zeroblob(262144))`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SQL().Exec(`DROP TABLE maintenance_bloat`); err != nil {
		t.Fatal(err)
	}
	result, err := db.Maintain()
	if err != nil {
		t.Fatal(err)
	}
	if !result.Fragmented || !result.Vacuumed {
		t.Fatalf("maintenance result=%+v", result)
	}
	var integrity string
	if err := db.SQL().QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity=%q err=%v", integrity, err)
	}
}
