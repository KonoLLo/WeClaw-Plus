package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// P0-10：升到 currentSchemaVersion 的老库不会再进完整 migrateAccountRegistry，
// 若补列写在版本早退之后，account_settings 会永远缺 image/video/vibe/shell_override，
// 导致 GetAccountSettings 整行读失败 ⇒ 人设与能力开关集体静默失效。
// 本测构造 schema_version=9、account_settings 只有旧列的库，要求 Open 后：
// 四列存在、GetAccountSettings 不报错、三账号能力与升级前逐项相等。
func TestP010Version9UpgradeAddsOverrideColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Unix()
	accounts := []struct {
		id      int64
		bot     string
		owner   string
		name    string
		isAdmin int
		image   int
		video   int
		vibe    int
		persona string
		set     int
	}{
		{1, "bot-1", "wx-1", "Admin", 1, 1, 1, 1, "老鲸鱼", 1},
		{2, "bot-2", "wx-2", "Two", 0, 0, 0, 0, "", 0},
		{3, "bot-3", "wx-3", "Three", 0, 1, 0, 0, "", 0},
	}
	for _, a := range accounts {
		if a.id == 1 {
			// 全新库会自动建默认账号 1（pending_setup），这里把它改成管理员现场。
			if _, err := db.SQL().Exec(`UPDATE accounts SET bot_id=?, owner_user_id=?, display_name=?, is_admin=1 WHERE id=1`,
				a.bot, a.owner, a.name); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if _, err := db.SQL().Exec(`INSERT INTO accounts(id,bot_id,owner_user_id,display_name,is_admin,status,created_at,updated_at)
			VALUES(?,?,?,?,?,'active',?,?)`, a.id, a.bot, a.owner, a.name, a.isAdmin, now, now); err != nil {
			t.Fatal(err)
		}
	}

	// 还原成 bug 现场：9 版库、account_settings 只有旧列。
	if _, err := db.SQL().Exec(`DROP TABLE account_settings`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`CREATE TABLE account_settings (
		account_id INTEGER PRIMARY KEY,
		default_agent TEXT NOT NULL DEFAULT '',
		auto_search INTEGER NOT NULL DEFAULT 0,
		search_provider TEXT NOT NULL DEFAULT '',
		image_enabled INTEGER NOT NULL DEFAULT 0,
		video_enabled INTEGER NOT NULL DEFAULT 0,
		vibe_enabled INTEGER NOT NULL DEFAULT 0,
		persona TEXT NOT NULL DEFAULT '',
		persona_set INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		if _, err := db.SQL().Exec(`INSERT INTO account_settings(account_id,image_enabled,video_enabled,vibe_enabled,persona,persona_set,updated_at)
			VALUES(?,?,?,?,?,?,?)`, a.id, a.image, a.video, a.vibe, a.persona, a.set, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SQL().Exec(`UPDATE schema_meta SET value='9' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = Open(path)
	if err != nil {
		t.Fatalf("升级版 9 老库打开失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })

	columns := map[string]bool{}
	rows, err := db.SQL().Query(`PRAGMA table_info(account_settings)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	rows.Close()
	for _, column := range []string{"image_override", "video_override", "vibe_override", "shell_override"} {
		if !columns[column] {
			t.Fatalf("升级后仍缺列 %s（P0-10 未修）", column)
		}
	}
	if version, ok, err := readSchemaVersion(db.SQL()); err != nil || !ok || version != currentSchemaVersion {
		t.Fatalf("升级后版本读数 = %d/%v/%v, want %d/true/nil", version, ok, err, currentSchemaVersion)
	}

	type caps struct {
		image, video, vibe, shell bool
		persona                   string
		set                       bool
	}
	read := func(id int64) caps {
		t.Helper()
		s, err := db.GetAccountSettings(id)
		if err != nil {
			t.Fatalf("账号 %d GetAccountSettings 失败（P0-10 未修）：%v", id, err)
		}
		return caps{s.ImageEnabled, s.VideoEnabled, s.VibeEnabled, s.ShellEnabled, s.Persona, s.PersonaSet}
	}
	if got, want := read(1), (caps{true, true, true, true, "老鲸鱼", true}); got != want {
		t.Fatalf("账号 1 升级后 = %+v, want %+v（人设/能力必须逐项不变）", got, want)
	}
	if got, want := read(2), (caps{false, false, false, false, "", false}); got != want {
		t.Fatalf("账号 2 升级后 = %+v, want %+v", got, want)
	}
	if got, want := read(3), (caps{true, false, false, false, "", false}); got != want {
		t.Fatalf("账号 3 升级后 = %+v, want %+v（显式非默认值必须保留）", got, want)
	}

	s1, err := db.GetAccountSettings(1)
	if err != nil {
		t.Fatal(err)
	}
	if s1.ImageOverride != nil {
		t.Fatalf("账号 1 等于身份默认的值应保持 NULL override，实得 %v", *s1.ImageOverride)
	}
	s3, err := db.GetAccountSettings(3)
	if err != nil {
		t.Fatal(err)
	}
	if s3.ImageOverride == nil || !*s3.ImageOverride {
		t.Fatalf("账号 3 的显式 image override 丢失：%#v", s3.ImageOverride)
	}

	// 幂等：再开一次不得重复回填或报错。
	db.Close()
	db, err = Open(path)
	if err != nil {
		t.Fatalf("第二次打开失败：%v", err)
	}
	if got, want := read(3), (caps{true, false, false, false, "", false}); got != want {
		t.Fatalf("重复打开后账号 3 = %+v, want %+v", got, want)
	}
}

// P2-8：版本已=9 但仍缺某列的库，Open 必须补齐且不报错。
// 每列独立造库：用表重建物理去掉该列（SQLite DROP COLUMN 受索引/FK 限制），
// 重开后断言列名、类型与默认值字面量。
func TestP28SchemaColumnsTableDriven(t *testing.T) {
	cases := []struct {
		name, table, column, typ, dflt string
	}{
		{"memory_entries_account_id", "memory_entries", "account_id", "INTEGER", "1"},
		{"kb_documents_account_id", "kb_documents", "account_id", "INTEGER", "1"},
		{"tasks_account_id", "tasks", "account_id", "INTEGER", "1"},
		{"checkpoints_account_id", "checkpoints", "account_id", "INTEGER", "1"},
		{"artifacts_account_id", "artifacts", "account_id", "INTEGER", "1"},
		{"usage_events_account_id", "usage_events", "account_id", "INTEGER", "1"},
		{"account_settings_image_enabled", "account_settings", "image_enabled", "INTEGER", "0"},
		{"account_settings_video_enabled", "account_settings", "video_enabled", "INTEGER", "0"},
		{"account_settings_vibe_enabled", "account_settings", "vibe_enabled", "INTEGER", "0"},
		{"account_settings_persona", "account_settings", "persona", "TEXT", "''"},
		{"account_settings_persona_set", "account_settings", "persona_set", "INTEGER", "0"},
		{"tasks_delivery_status", "tasks", "delivery_status", "TEXT", "''"},
		{"tasks_delivery_error", "tasks", "delivery_error", "TEXT", "''"},
		{"tasks_result", "tasks", "result", "TEXT", "''"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "weclaw.db")
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := rebuildTableWithoutColumn(db.SQL(), c.table, c.column); err != nil {
				t.Fatalf("造缺列现场失败：%v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			db, err = Open(path)
			if err != nil {
				t.Fatalf("版本 9 缺列库 Open 失败（P2-8/P2-8b 未修）：%v", err)
			}
			t.Cleanup(func() { db.Close() })

			var typ string
			var dflt sql.NullString
			found := false
			rows, err := db.SQL().Query(`PRAGMA table_info(` + c.table + `)`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var cid, notNull, pk int
				var name string
				var columnType string
				var defaultValue sql.NullString
				if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				if name == c.column {
					found, typ, dflt = true, strings.ToUpper(columnType), defaultValue
				}
			}
			rows.Close()
			if !found {
				t.Fatalf("重开后仍缺列 %s.%s（P2-8 未修）", c.table, c.column)
			}
			if typ != c.typ || !dflt.Valid || dflt.String != c.dflt {
				t.Fatalf("%s.%s = type %q default %q, want %q/%q", c.table, c.column, typ, dflt.String, c.typ, c.dflt)
			}
		})
	}
}

// P2-8b：旧三列缺失时回填必须跳过并返回 nil（不得让 Open/启动失败），且不写 marker。
func TestP28bSkipsBackfillWhenLegacyColumnsMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := rebuildTableWithoutColumn(db.SQL(), "account_settings", "image_enabled"); err != nil {
		t.Fatal(err)
	}
	// 必须有行才会走到 UPDATE；否则空表跳过会让守卫形同虚设、摘线也不会红。
	if _, err := db.SQL().Exec(`INSERT INTO account_settings(account_id, video_enabled, vibe_enabled, updated_at) VALUES(1, 1, 1, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := migrateCapabilityOverrides(db.SQL()); err != nil {
		t.Fatalf("旧列缺失时必须跳过回填而不是报错：%v", err)
	}
	var marker string
	err = db.SQL().QueryRow(`SELECT value FROM schema_meta WHERE key='capability_overrides_v1'`).Scan(&marker)
	if err == nil {
		t.Fatalf("跳过回填时不应写 marker，实得 %q", marker)
	}
}

// rebuildTableWithoutColumn 仅用于测试造"旧库缺列"现场：// 按 PRAGMA 列定义重建一张少一列的表，保留其余列类型/非空/默认/PK（不保留 CHECK/FK）。
func rebuildTableWithoutColumn(conn *sql.DB, table, remove string) error {
	type column struct {
		name, typ    string
		notNull, pk  int
		defaultValue sql.NullString
	}
	rows, err := conn.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return err
	}
	var cols []column
	removed := false
	for rows.Next() {
		var c column
		var cid int
		if err := rows.Scan(&cid, &c.name, &c.typ, &c.notNull, &c.defaultValue, &c.pk); err != nil {
			rows.Close()
			return err
		}
		if c.name == remove {
			removed = true
			continue
		}
		cols = append(cols, c)
	}
	rows.Close()
	if !removed {
		return fmt.Errorf("%s 没有列 %s", table, remove)
	}

	defs := make([]string, 0, len(cols))
	names := make([]string, 0, len(cols))
	for _, c := range cols {
		def := fmt.Sprintf(`"%s" %s`, c.name, c.typ)
		if c.notNull == 1 {
			def += " NOT NULL"
		}
		if c.defaultValue.Valid {
			def += " DEFAULT " + c.defaultValue.String
		}
		if c.pk == 1 {
			def += " PRIMARY KEY"
		}
		defs = append(defs, def)
		names = append(names, `"`+c.name+`"`)
	}
	tmp := table + "_p28_tmp"
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer rollbackUnlessCommitted(tx)
	joined := strings.Join(names, ", ")
	if _, err := tx.Exec(fmt.Sprintf(`CREATE TABLE %s (%s)`, tmp, strings.Join(defs, ", "))); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf(`INSERT INTO %s (%s) SELECT %s FROM %s`, tmp, joined, joined, table)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE ` + table); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE %s RENAME TO %s`, tmp, table)); err != nil {
		return err
	}
	return tx.Commit()
}

// G2：全新库为空表时按 P0-10 口径不写 marker；一旦有第一行设置，下一次 Open
// 必须完成回填并落 marker（否则三态列永远不会被标记为已迁移）。
func TestP28MarkerAppearsAfterFirstSettingsRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var marker string
	if err := db.SQL().QueryRow(`SELECT value FROM schema_meta WHERE key='capability_overrides_v1'`).Scan(&marker); err == nil {
		t.Fatalf("空表首启不应写 marker，实得 %q", marker)
	}
	if err := db.SetAccountPersona(1, "首行设置"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SQL().QueryRow(`SELECT value FROM schema_meta WHERE key='capability_overrides_v1'`).Scan(&marker); err != nil {
		t.Fatalf("有行后重开仍未写 marker：%v", err)
	}
	if marker != "1" {
		t.Fatalf("marker=%q, want 1", marker)
	}
}
