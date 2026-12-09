package store

import (
	"path/filepath"
	"testing"
	"time"
)

func newCapabilityTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// 迁移不变式：§17.6 的三账号（1=admin 1/1/1，2/3=非管理员 0/0/0）
// 在迁移前后“每账号能力集合逐项不变”，且显式非默认值保留。
func TestCapabilityOverridesMigrationInvariant(t *testing.T) {
	db := newCapabilityTestDB(t)
	first, err := db.RegisterAccount("bot-1", "wx-1", "Admin", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.RegisterAccount("bot-2", "wx-2", "Two", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	third, err := db.RegisterAccount("bot-3", "wx-3", "Three", time.Now().Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !first.IsAdmin || second.IsAdmin || third.IsAdmin {
		t.Fatalf("expected only the first account to be admin: %v %v %v", first.IsAdmin, second.IsAdmin, third.IsAdmin)
	}
	adminID, secondID, thirdID := first.ID, second.ID, third.ID
	if err := db.SetAccountFeatures(adminID, true, true, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountFeatures(secondID, false, false, false); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountFeatures(thirdID, false, false, false); err != nil {
		t.Fatal(err)
	}
	// 显式非默认：非管理员打开生图，迁移必须保留它。
	if err := db.SetAccountFeatures(thirdID, true, false, false); err != nil {
		t.Fatal(err)
	}

	caps := func() map[int64][3]bool {
		out := map[int64][3]bool{}
		for _, id := range []int64{adminID, secondID, thirdID} {
			s, err := db.GetAccountSettings(id)
			if err != nil {
				t.Fatal(err)
			}
			out[id] = [3]bool{s.ImageEnabled, s.VideoEnabled, s.VibeEnabled}
		}
		return out
	}
	before := caps()
	if err := db.MigrateCapabilityOverrides(); err != nil {
		t.Fatal(err)
	}
	after := caps()
	for id, want := range before {
		if after[id] != want {
			t.Fatalf("account %d capability set changed: before=%v after=%v", id, want, after[id])
		}
	}
	if after[adminID] != [3]bool{true, true, true} || after[secondID] != [3]bool{false, false, false} || after[thirdID] != [3]bool{true, false, false} {
		t.Fatalf("unexpected sets: admin=%v second=%v third=%v", after[adminID], after[secondID], after[thirdID])
	}
	// 幂等 + 迁移后显式值必须留在三态列（NULL 只给“等于身份默认”的行）。
	if err := db.MigrateCapabilityOverrides(); err != nil {
		t.Fatal(err)
	}
	s, err := db.GetAccountSettings(thirdID)
	if err != nil {
		t.Fatal(err)
	}
	if s.ImageOverride == nil || !*s.ImageOverride {
		t.Fatalf("explicit image override lost: %#v", s.ImageOverride)
	}
	s, err = db.GetAccountSettings(adminID)
	if err != nil {
		t.Fatal(err)
	}
	if s.ImageOverride != nil {
		t.Fatalf("value equal to identity default should stay NULL, got %v", *s.ImageOverride)
	}
}

func TestPartialSettingsWritesDoNotMaterializeOverrides(t *testing.T) {
	db := newCapabilityTestDB(t)
	if _, err := db.RegisterAccount("bot-admin", "wx-admin", "Admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	acc, err := db.RegisterAccount("bot-p", "wx-p", "P", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountPersona(acc.ID, "说话简洁。"); err != nil {
		t.Fatal(err)
	}
	s, err := db.GetAccountSettings(acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.ImageOverride != nil || s.VideoOverride != nil || s.VibeOverride != nil || s.ShellOverride != nil {
		t.Fatalf("partial write must not create capability overrides: %#v %#v %#v %#v", s.ImageOverride, s.VideoOverride, s.VibeOverride, s.ShellOverride)
	}
	if s.ImageEnabled || s.VideoEnabled || s.VibeEnabled || s.ShellEnabled {
		t.Fatalf("non-admin identity default must be companion_only: %#v", s)
	}
}

func TestShellSwitchThreeStates(t *testing.T) {
	db := newCapabilityTestDB(t)
	admin, err := db.RegisterAccount("bot-a", "wx-a", "A", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.RegisterAccount("bot-u", "wx-u", "U", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	if err := db.SetAccountShellSwitch(user.ID, &on); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetAccountSettings(user.ID); !s.ShellEnabled {
		t.Fatal("explicit on must resolve true")
	}
	if err := db.SetAccountShellSwitch(user.ID, &off); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetAccountSettings(user.ID); s.ShellEnabled {
		t.Fatal("explicit off must resolve false")
	}
	if err := db.SetAccountShellSwitch(user.ID, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetAccountSettings(user.ID); s.ShellEnabled {
		t.Fatal("NULL must fall back to non-admin identity default (off)")
	}
	if s, _ := db.GetAccountSettings(admin.ID); !s.ShellEnabled {
		t.Fatal("admin identity default must be on")
	}
	if err := db.SetAccountShellSwitch(admin.ID, &off); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetAccountSettings(admin.ID); s.ShellEnabled {
		t.Fatal("explicit off must win over admin identity default")
	}
}
