package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenRejectsNewerSchemaWithoutSchemaWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE schema_meta SET value='10' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`DROP TABLE account_models`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	if newer, err := Open(path); err == nil {
		newer.Close()
		t.Fatal("newer schema must be rejected")
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var version string
	if err := conn.QueryRow(`SELECT value FROM schema_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != "10" {
		t.Fatalf("schema version changed: %q err=%v", version, err)
	}
	var tables int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='account_models'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("rejected open performed schema writes: tables=%d err=%v", tables, err)
	}
}

func TestP136SetAccountSettingsKeepsExistingPersonaOnOmittedField(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("bot-p136", "wx-p136", "P136", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	const longPersona = "你是长期陪伴型助手。说话简洁，先给结论，再给两点依据；用户烦躁时先接住情绪，不急着讲道理。"
	if err := db.SetAccountPersona(account.ID, longPersona); err != nil {
		t.Fatal(err)
	}
	settings, err := db.GetAccountSettings(account.ID)
	if err != nil {
		t.Fatal(err)
	}
	settings.Persona = ""
	settings.PersonaSet = false
	settings.ImageEnabled = true
	if err := db.SetAccountSettings(account.ID, settings); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetAccountSettings(account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Persona != longPersona || !got.PersonaSet {
		t.Fatalf("SetAccountSettings cleared persona: persona=%q persona_set=%v", got.Persona, got.PersonaSet)
	}
	if !got.ImageEnabled {
		t.Fatalf("SetAccountSettings stopped updating other fields: %#v", got)
	}
	if err := db.SetAccountPersona(account.ID, ""); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetAccountSettings(account.ID)
	if err != nil || got.Persona != "" || !got.PersonaSet {
		t.Fatalf("explicit clear still must work: persona=%q persona_set=%v err=%v", got.Persona, got.PersonaSet, err)
	}
}

func TestP115bSetAccountSettingsNeverWritesPersona(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("bot-p115b", "wx-p115b", "P115B", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountPersona(account.ID, "旧人设"); err != nil {
		t.Fatal(err)
	}
	settings, err := db.GetAccountSettings(account.ID)
	if err != nil {
		t.Fatal(err)
	}
	settings.Persona = "新人设"
	if err := db.SetAccountSettings(account.ID, settings); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetAccountSettings(account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Persona != "旧人设" {
		t.Fatalf("SetAccountSettings 仍在写 persona: %q", got.Persona)
	}
}

func TestAccountFeatureDefaults(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	admin, ok, err := db.GetAccount(1)
	if err != nil || !ok || !admin.IsAdmin {
		t.Fatalf("default account=%#v ok=%v err=%v", admin, ok, err)
	}
	settings, err := db.GetAccountSettings(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ImageEnabled || !settings.VideoEnabled || !settings.VibeEnabled {
		t.Fatalf("admin defaults=%#v", settings)
	}
	if settings.AutoSearch {
		t.Fatalf("auto search must default off: %#v", settings)
	}
	if _, err := db.RegisterAccount("bot-admin", "wx-admin", "Admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	normal, err := db.RegisterAccount("bot-normal", "wx-normal", "Normal", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	settings, err = db.GetAccountSettings(normal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if settings.ImageEnabled || settings.VideoEnabled || settings.VibeEnabled || settings.AutoSearch || settings.Persona != "" || settings.PersonaSet {
		t.Fatalf("new ordinary account defaults=%#v", settings)
	}
	settings.ImageEnabled = true
	settings.VideoEnabled = false
	settings.VibeEnabled = true
	if err := db.SetAccountSettings(normal.ID, settings); err != nil {
		t.Fatal(err)
	}
	settings, err = db.GetAccountSettings(normal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ImageEnabled || settings.VideoEnabled || !settings.VibeEnabled {
		t.Fatalf("saved feature settings=%#v", settings)
	}
	if err := db.SetAccountAutoSearch(normal.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountDefaultAgent(normal.ID, "deepseek"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountPersona(normal.ID, "说话简洁，像朋友。"); err != nil {
		t.Fatal(err)
	}
	settings, err = db.GetAccountSettings(normal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ImageEnabled || settings.VideoEnabled || !settings.VibeEnabled || !settings.AutoSearch || settings.DefaultAgent != "deepseek" || settings.Persona != "说话简洁，像朋友。" || !settings.PersonaSet {
		t.Fatalf("field update clobbered settings: %#v", settings)
	}
	if err := db.SetAccountPersona(normal.ID, ""); err != nil {
		t.Fatal(err)
	}
	settings, err = db.GetAccountSettings(normal.ID)
	if err != nil || settings.Persona != "" || !settings.PersonaSet {
		t.Fatalf("cleared persona=%#v err=%v", settings, err)
	}
	var version string
	if err := db.SQL().QueryRow(`SELECT value FROM schema_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != "9" {
		t.Fatalf("schema version=%q err=%v", version, err)
	}
}
