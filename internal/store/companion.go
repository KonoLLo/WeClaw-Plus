package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// 陪伴功能依赖的附加表：原话档案库、用户活跃时间，以及记忆评分列。
// 这些表不参与 schema_version 的严格拒绝检查，全部幂等创建，旧库启动即补齐。

const (
	archiveMaxRunes   = 8000
	archiveRecallCap  = 20
	archiveQueryLevel = 40 // 单个 LIKE 关键词上限，防止超长模式
)

type ArchiveHit struct {
	ID        int64
	Role      string
	Text      string
	CreatedAt time.Time
	IsCold    bool
	ColdFile  string
}

func ensureCompanionSchema(conn *sql.DB) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS chat_archive (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			role TEXT NOT NULL CHECK(role IN ('user','assistant')),
			text TEXT NOT NULL,
			message_id TEXT,
			created_at INTEGER NOT NULL,
			is_cold INTEGER NOT NULL DEFAULT 0 CHECK (is_cold IN (0,1)),
			cold_file_path TEXT DEFAULT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_archive_user_time ON chat_archive(account_id, user_id, created_at DESC)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS chat_archive_fts USING fts5(
			text, content='chat_archive', content_rowid='id', tokenize='trigram')`,
		// 关键：只同步 INSERT/DELETE。冷存会用 UPDATE 清空 text，若存在 UPDATE 触发器，
		// FTS 会按 old.text 写入 delete 命令，把索引一并删除。
		`CREATE TRIGGER IF NOT EXISTS chat_archive_ai AFTER INSERT ON chat_archive BEGIN
			INSERT INTO chat_archive_fts(rowid, text) VALUES (new.id, new.text);
		END`,
		// 冷存行 text 为空：DELETE 触发器跳过（空 delete 命令会损坏索引），
		// 由删除方先用冷文件原文手动清理索引。
		`DROP TRIGGER IF EXISTS chat_archive_ad`,
		`CREATE TRIGGER chat_archive_ad AFTER DELETE ON chat_archive WHEN old.text <> '' BEGIN
			INSERT INTO chat_archive_fts(chat_archive_fts, rowid, text) VALUES('delete', old.id, old.text);
		END`,
		`CREATE TABLE IF NOT EXISTS user_activity (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			last_seen_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS reflection_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			period_key TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			next_retry_at INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id, kind, period_key)
		)`,
		`CREATE TABLE IF NOT EXISTS relation_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			stage TEXT NOT NULL DEFAULT '陌生',
			exp INTEGER NOT NULL DEFAULT 0,
			last_exp INTEGER NOT NULL DEFAULT 0,
			cooldown_until INTEGER NOT NULL DEFAULT 0,
			last_seen_at INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS chat_sessions (
			id TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			ended_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS chat_sessions_user ON chat_sessions(account_id, user_id, ended_at, updated_at)`,
		`CREATE TABLE IF NOT EXISTS chat_session_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			text TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS chat_session_messages_session ON chat_session_messages(account_id, session_id, id)`,
		`CREATE TABLE IF NOT EXISTS agent_origin (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			raw_input TEXT NOT NULL DEFAULT '',
			base_tags TEXT NOT NULL DEFAULT '{}',
			evolved_traits TEXT NOT NULL DEFAULT '[]',
			core_fear TEXT NOT NULL DEFAULT '',
			world_dict TEXT NOT NULL DEFAULT '{}',
			absolute_anchors TEXT NOT NULL DEFAULT '[]',
			version INTEGER NOT NULL DEFAULT 1,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS agent_origin_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			snapshot TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS agent_origin_history_user ON agent_origin_history(account_id, user_id, id DESC)`,
		`CREATE TABLE IF NOT EXISTS y_psyche_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			valence REAL NOT NULL DEFAULT 0,
			energy INTEGER NOT NULL DEFAULT 60,
			active_defense TEXT NOT NULL DEFAULT '',
			last_update INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS y_impulse_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			valence REAL NOT NULL DEFAULT 0,
			energy INTEGER NOT NULL DEFAULT 0,
			until INTEGER NOT NULL DEFAULT 0,
			reason TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS signal_highlights (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			chain_id TEXT NOT NULL DEFAULT '',
			signal TEXT NOT NULL,
			user_text TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			consumed INTEGER NOT NULL DEFAULT 0 CHECK (consumed IN (0,1))
		)`,
		`CREATE INDEX IF NOT EXISTS signal_highlights_pending ON signal_highlights(account_id, user_id, consumed, id)`,
		`CREATE TABLE IF NOT EXISTS z_world_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			current_activity TEXT NOT NULL DEFAULT 'idle',
			physical_energy INTEGER NOT NULL DEFAULT 60,
			sleep_window TEXT NOT NULL DEFAULT '',
			last_plan_date TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS z_event_pool (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			day TEXT NOT NULL,
			title TEXT NOT NULL,
			kind TEXT NOT NULL DEFAULT 'event',
			stage TEXT NOT NULL DEFAULT 'trigger',
			status TEXT NOT NULL DEFAULT 'pending',
			weight INTEGER NOT NULL DEFAULT 1,
			detail TEXT NOT NULL DEFAULT '',
			activate_at INTEGER NOT NULL DEFAULT 0,
			chain_id TEXT NOT NULL DEFAULT '',
			chain_step INTEGER NOT NULL DEFAULT 0,
			chain_from INTEGER NOT NULL DEFAULT 0,
			chain_open INTEGER NOT NULL DEFAULT 1,
			chain_hint TEXT NOT NULL DEFAULT '',
			expires_day TEXT NOT NULL DEFAULT '',
			chain_applied INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS z_event_pool_day ON z_event_pool(account_id, user_id, day, stage)`,
		`CREATE TABLE IF NOT EXISTS inner_monologue (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			text TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS inner_monologue_user ON inner_monologue(account_id, user_id, id DESC)`,
		// 记忆的情绪标签/派生文本放在旁表：不触碰现有 memory_entries 的同步与淘汰路径。
		`CREATE TABLE IF NOT EXISTS memory_traits (
			memory_id INTEGER NOT NULL,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			emotion_tag TEXT NOT NULL DEFAULT '',
			retold_text TEXT NOT NULL DEFAULT '',
			distortion_version INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (memory_id)
		)`,
		`CREATE INDEX IF NOT EXISTS memory_traits_user ON memory_traits(account_id, user_id)`,
		`CREATE TABLE IF NOT EXISTS oxyz_proactive_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			last_sent_at INTEGER NOT NULL DEFAULT 0,
			day TEXT NOT NULL DEFAULT '',
			day_cap INTEGER NOT NULL DEFAULT 0,
			day_count INTEGER NOT NULL DEFAULT 0,
			muted_until INTEGER NOT NULL DEFAULT 0, -- 已废弃：仅留列兼容回滚到旧二进制
			mute_reason TEXT NOT NULL DEFAULT '',
			mute_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS oxyz_job_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			period_key TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'done',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id, kind, period_key)
		)`,
		`CREATE TABLE IF NOT EXISTS life_profile (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			world_kind TEXT NOT NULL DEFAULT 'modern_human',
			roles_json TEXT NOT NULL DEFAULT '[]',
			resources_json TEXT NOT NULL DEFAULT '{}',
			needs_json TEXT NOT NULL DEFAULT '{}',
			calendar_json TEXT NOT NULL DEFAULT '[]',
			routine_hints TEXT NOT NULL DEFAULT '',
			wealth_state TEXT NOT NULL DEFAULT 'comfortable',
			payday INTEGER NOT NULL DEFAULT 1,
			income_level TEXT NOT NULL DEFAULT 'medium',
			wealth_day TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS life_schedule (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			day TEXT NOT NULL,
			block_id INTEGER NOT NULL,
			start_min INTEGER NOT NULL,
			end_min INTEGER NOT NULL,
			kind TEXT NOT NULL DEFAULT '',
			need TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			location TEXT NOT NULL DEFAULT '',
			energy_cost INTEGER NOT NULL DEFAULT 0,
			visibility TEXT NOT NULL DEFAULT 'public',
			meta_json TEXT NOT NULL DEFAULT '{}',
			PRIMARY KEY (account_id, user_id, day, block_id)
		)`,
		`CREATE INDEX IF NOT EXISTS life_schedule_day ON life_schedule(account_id, user_id, day, start_min)`,
		`CREATE TABLE IF NOT EXISTS life_state (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			sleep_debt INTEGER NOT NULL DEFAULT 0,
			hydration INTEGER NOT NULL DEFAULT 80,
			health INTEGER NOT NULL DEFAULT 100,
			fatigue INTEGER NOT NULL DEFAULT 20,
			current_block_id INTEGER NOT NULL DEFAULT 0,
			current_block_title TEXT NOT NULL DEFAULT '',
			last_tick INTEGER NOT NULL DEFAULT 0,
			last_drama_kind TEXT NOT NULL DEFAULT '',
			last_drama_text TEXT NOT NULL DEFAULT '',
			last_drama_at INTEGER NOT NULL DEFAULT 0,
			drama_cooldowns_json TEXT NOT NULL DEFAULT '{}',
			illness TEXT NOT NULL DEFAULT 'none',
			illness_until_day TEXT NOT NULL DEFAULT '',
			sleep_quality TEXT NOT NULL DEFAULT 'normal',
			last_sleep_day TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS life_social_ties (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			name TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT '',
			closeness INTEGER NOT NULL DEFAULT 0,
			last_contact TEXT NOT NULL DEFAULT '',
			obligation TEXT NOT NULL DEFAULT '',
			obligation_at INTEGER NOT NULL DEFAULT 0,
			visibility TEXT NOT NULL DEFAULT 'public',
			updated_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS life_social_ties_user ON life_social_ties(account_id, user_id, id)`,
		// life_social_events 是“她和某个具体的人之间发生过什么”的唯一权威源：
		// ties 只存关系属性与待办义务，memory_entries 存用户视角的回忆，三者不互抄。
		`CREATE TABLE IF NOT EXISTS life_social_events (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			day TEXT NOT NULL,
			tie_name TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL,
			source TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			PRIMARY KEY(account_id, user_id, day, tie_name, kind, summary)
		)`,
		`CREATE INDEX IF NOT EXISTS life_social_events_day ON life_social_events(account_id, user_id, day)`,
		`CREATE TABLE IF NOT EXISTS life_private_facts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			text TEXT NOT NULL,
			visibility TEXT NOT NULL DEFAULT 'familiar',
			expires_day TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS life_private_facts_user ON life_private_facts(account_id, user_id, id)`,
		`CREATE TABLE IF NOT EXISTS life_wallet (
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			currency TEXT NOT NULL DEFAULT '元',
			balance_cents INTEGER NOT NULL DEFAULT 0,
			daily_cost_cents INTEGER NOT NULL DEFAULT 8000,
			rent_cents INTEGER NOT NULL DEFAULT 250000,
			rent_day INTEGER NOT NULL DEFAULT 1,
			last_settled_day TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS life_jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT 'duty',
			income_cents INTEGER NOT NULL DEFAULT 0,
			payday_day INTEGER NOT NULL DEFAULT 10,
			work_days TEXT NOT NULL DEFAULT '1,2,3,4,5',
			start_min INTEGER NOT NULL DEFAULT 540,
			end_min INTEGER NOT NULL DEFAULT 1080,
			status TEXT NOT NULL DEFAULT 'active',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS life_jobs_active ON life_jobs(account_id, user_id, status, id)`,
		`CREATE TABLE IF NOT EXISTS life_transactions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			day TEXT NOT NULL,
			amount_cents INTEGER NOT NULL,
			balance_after_cents INTEGER NOT NULL,
			category TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'settle',
			ref_key TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS life_transactions_ref ON life_transactions(account_id, user_id, ref_key)`,
		`CREATE INDEX IF NOT EXISTS life_transactions_day ON life_transactions(account_id, user_id, day)`,
		`CREATE TABLE IF NOT EXISTS life_ledger_deadletter (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			ref_key TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			retry_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS life_ledger_deadletter_ref ON life_ledger_deadletter(account_id, user_id, ref_key)`,
		`CREATE INDEX IF NOT EXISTS life_ledger_deadletter_status ON life_ledger_deadletter(account_id, user_id, status)`,
	}
	for _, statement := range statements {
		if _, err := conn.Exec(statement); err != nil {
			return fmt.Errorf("初始化陪伴数据表失败：%w", err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"layer", "TEXT NOT NULL DEFAULT 'fact'"},
		{"confidence", "REAL NOT NULL DEFAULT 0.6"},
		{"hit_count", "INTEGER NOT NULL DEFAULT 0"},
		{"last_hit_at", "INTEGER NOT NULL DEFAULT 0"},
		{"basis", "TEXT NOT NULL DEFAULT 'explicit'"},
		{"occurrences", "INTEGER NOT NULL DEFAULT 1"},
	} {
		if hasColumnDB(conn, "memory_entries", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE memory_entries ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为记忆表添加 %s 失败：%w", column.name, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"chain_id", "TEXT NOT NULL DEFAULT ''"},
		{"chain_step", "INTEGER NOT NULL DEFAULT 0"},
		{"chain_from", "INTEGER NOT NULL DEFAULT 0"},
		{"chain_open", "INTEGER NOT NULL DEFAULT 1"},
		{"chain_hint", "TEXT NOT NULL DEFAULT ''"},
		{"expires_day", "TEXT NOT NULL DEFAULT ''"},
		{"chain_applied", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if hasColumnDB(conn, "z_event_pool", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE z_event_pool ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为事件表添加 %s 失败：%w", column.name, err)
		}
	}
	if _, err := conn.Exec(`CREATE INDEX IF NOT EXISTS z_event_pool_chain ON z_event_pool(account_id, user_id, chain_id, chain_open)`); err != nil {
		return fmt.Errorf("创建事件链表索引失败：%w", err)
	}
	for _, column := range []struct{ name, definition string }{
		{"energy", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if hasColumnDB(conn, "y_impulse_state", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE y_impulse_state ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为短期心情表添加 %s 失败：%w", column.name, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"home_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"items_json", "TEXT NOT NULL DEFAULT '[]'"},
	} {
		if hasColumnDB(conn, "life_profile", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE life_profile ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为生活档案添加 %s 失败：%w", column.name, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"illness", "TEXT NOT NULL DEFAULT 'none'"},
		{"illness_until_day", "TEXT NOT NULL DEFAULT ''"},
		{"sleep_quality", "TEXT NOT NULL DEFAULT 'normal'"},
		{"last_sleep_day", "TEXT NOT NULL DEFAULT ''"},
	} {
		if hasColumnDB(conn, "life_state", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE life_state ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为生活状态添加 %s 失败：%w", column.name, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"cold_preview", "TEXT NOT NULL DEFAULT ''"},
	} {
		if hasColumnDB(conn, "chat_archive", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE chat_archive ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为原话表添加 %s 失败：%w", column.name, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"day", "TEXT NOT NULL DEFAULT ''"},
		{"day_cap", "INTEGER NOT NULL DEFAULT 0"},
		{"day_count", "INTEGER NOT NULL DEFAULT 0"},
		{"muted_until", "INTEGER NOT NULL DEFAULT 0"},
		{"mute_reason", "TEXT NOT NULL DEFAULT ''"},
		{"mute_at", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if hasColumnDB(conn, "oxyz_proactive_state", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE oxyz_proactive_state ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为主动消息表添加 %s 失败：%w", column.name, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"detail", "TEXT NOT NULL DEFAULT ''"},
		{"activate_at", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if hasColumnDB(conn, "z_event_pool", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE z_event_pool ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为事件表添加 %s 失败：%w", column.name, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"today_date", "TEXT NOT NULL DEFAULT ''"}, {"today_gain", "INTEGER NOT NULL DEFAULT 0"},
		{"deep_talks", "INTEGER NOT NULL DEFAULT 0"},
		{"deep_days", "INTEGER NOT NULL DEFAULT 0"},
		{"moments", "INTEGER NOT NULL DEFAULT 0"},
		{"moment_days", "INTEGER NOT NULL DEFAULT 0"},
		{"streak_days", "INTEGER NOT NULL DEFAULT 0"},
		{"reconciliations", "INTEGER NOT NULL DEFAULT 0"},
		{"active_days", "INTEGER NOT NULL DEFAULT 0"},
		{"last_active_date", "TEXT NOT NULL DEFAULT ''"},
		{"last_deep_date", "TEXT NOT NULL DEFAULT ''"},
		{"last_moment_date", "TEXT NOT NULL DEFAULT ''"},
		{"warm_until", "INTEGER NOT NULL DEFAULT 0"},
		{"last_conflict_at", "INTEGER NOT NULL DEFAULT 0"},
		{"last_reconcile_at", "INTEGER NOT NULL DEFAULT 0"},
		{"conflicts", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if hasColumnDB(conn, "relation_state", column.name) {
			continue
		}
		if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE relation_state ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
			return fmt.Errorf("为关系表添加 %s 失败：%w", column.name, err)
		}
	}
	return nil
}

func hasColumnDB(conn *sql.DB, table, column string) bool {
	rows, err := conn.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dfltValue sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dfltValue, &pk); err == nil && name == column {
			return true
		}
	}
	return false
}

// ScopedAccountID exposes the account scope of a scoped user ID for callers
// outside the store package (archive search, tool handlers).
func ScopedAccountID(userID string) (int64, error) {
	return scopedAccountID(userID)
}

func (d *DB) AppendArchive(accountID int64, userID, role, text, messageID string, at time.Time) error {
	text, at, ok := normalizeArchive(role, text, at)
	if !ok {
		return nil
	}
	_, err := d.memDB().Exec(`INSERT INTO chat_archive(account_id, user_id, role, text, message_id, created_at)
		VALUES(?, ?, ?, ?, ?, ?)`, accountID, userID, role, text, messageID, at.Unix())
	return err
}

// AsyncAppendArchive queues the insert on the background writer so chat turns
// never wait for the archive insert.
func (d *DB) AsyncAppendArchive(accountID int64, userID, role, text, messageID string, at time.Time) {
	text, at, ok := normalizeArchive(role, text, at)
	if !ok {
		return
	}
	createdAt := at.Unix()
	d.async.Submit(d.memDB(), func(x execer) error {
		_, err := x.Exec(`INSERT INTO chat_archive(account_id, user_id, role, text, message_id, created_at)
			VALUES(?, ?, ?, ?, ?, ?)`, accountID, userID, role, text, messageID, createdAt)
		return err
	})
}

func normalizeArchive(role, text string, at time.Time) (string, time.Time, bool) {
	text = strings.TrimSpace(text)
	if text == "" || (role != "user" && role != "assistant") {
		return "", time.Time{}, false
	}
	if utf8.RuneCountInString(text) > archiveMaxRunes {
		text = string([]rune(text)[:archiveMaxRunes])
	}
	if at.IsZero() {
		at = time.Now()
	}
	return text, at, true
}

// RecallArchive searches the user's archived lines. Long keywords use the
// trigram index; short (1-2 rune) keywords fall back to LIKE because trigram
// needs at least three characters. Cold rows keep their index entries but have
// empty text, so hits still come back and the caller decompresses via ColdFile.
func (d *DB) RecallArchive(accountID int64, userID, query string, since time.Time, limit int) ([]ArchiveHit, error) {
	if limit <= 0 || limit > archiveRecallCap {
		limit = 10
	}
	hits := make(map[int64]ArchiveHit, limit)
	sinceUnix := int64(0)
	if !since.IsZero() {
		sinceUnix = since.Unix()
	}

	if expr := ftsMatchExpr(query); expr != "" {
		rows, err := d.memDB().Query(`SELECT a.id, a.role, a.text, a.created_at, a.is_cold, COALESCE(a.cold_file_path,'')
			FROM chat_archive a
			JOIN (SELECT rowid FROM chat_archive_fts WHERE chat_archive_fts MATCH ?) m ON m.rowid = a.id
			WHERE a.account_id=? AND a.user_id=? AND a.created_at>=?
			ORDER BY a.created_at DESC LIMIT ?`, expr, accountID, userID, sinceUnix, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			hit, err := scanArchiveHit(rows)
			if err != nil {
				return nil, err
			}
			hits[hit.ID] = hit
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	if len(hits) < limit {
		if pattern := likePattern(query); pattern != "" {
			rows, err := d.memDB().Query(`SELECT id, role, text, created_at, is_cold, COALESCE(cold_file_path,'')
				FROM chat_archive
				WHERE account_id=? AND user_id=? AND created_at>=? AND text LIKE ? ESCAPE '\'
				ORDER BY created_at DESC LIMIT ?`, accountID, userID, sinceUnix, pattern, limit)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				hit, err := scanArchiveHit(rows)
				if err != nil {
					return nil, err
				}
				if _, exists := hits[hit.ID]; !exists {
					hits[hit.ID] = hit
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
	}

	out := make([]ArchiveHit, 0, len(hits))
	for _, hit := range hits {
		out = append(out, hit)
	}
	sortArchiveHits(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func scanArchiveHit(rows *sql.Rows) (ArchiveHit, error) {
	var hit ArchiveHit
	var createdAt int64
	var isCold int
	if err := rows.Scan(&hit.ID, &hit.Role, &hit.Text, &createdAt, &isCold, &hit.ColdFile); err != nil {
		return ArchiveHit{}, err
	}
	hit.CreatedAt = time.Unix(createdAt, 0)
	hit.IsCold = isCold == 1
	return hit, nil
}

func sortArchiveHits(hits []ArchiveHit) {
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && hits[j].CreatedAt.After(hits[j-1].CreatedAt); j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
}

// ftsMatchExpr builds a safe trigram query: each keyword of three or more
// runes becomes a quoted phrase, joined with OR. Double quotes are doubled.
func ftsMatchExpr(query string) string {
	fields := strings.Fields(query)
	parts := make([]string, 0, len(fields))
	for _, field := range fields {
		if utf8.RuneCountInString(field) < 3 {
			continue
		}
		if utf8.RuneCountInString(field) > archiveQueryLevel {
			field = string([]rune(field)[:archiveQueryLevel])
		}
		parts = append(parts, `"`+strings.ReplaceAll(field, `"`, `""`)+`"`)
	}
	return strings.Join(parts, " OR ")
}

func likePattern(query string) string {
	for _, field := range strings.Fields(query) {
		if field == "" {
			continue
		}
		if utf8.RuneCountInString(field) > archiveQueryLevel {
			field = string([]rune(field)[:archiveQueryLevel])
		}
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(field)
		return "%" + escaped + "%"
	}
	return ""
}

func (d *DB) TouchActivity(accountID int64, userID string, at time.Time) error {
	if userID == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	_, err := d.memDB().Exec(`INSERT INTO user_activity(account_id, user_id, last_seen_at) VALUES(?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET last_seen_at=excluded.last_seen_at`,
		accountID, userID, at.Unix())
	return err
}

func (d *DB) LastActivity(accountID int64, userID string) (time.Time, bool, error) {
	var seen int64
	err := d.memDB().QueryRow(`SELECT last_seen_at FROM user_activity WHERE account_id=? AND user_id=?`,
		accountID, userID).Scan(&seen)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return time.Unix(seen, 0), true, nil
}

func (d *DB) ArchiveStats(accountID int64) (rows int64, bytes int64, err error) {
	row := d.memDB().QueryRow(`SELECT COUNT(*), COALESCE(SUM(LENGTH(text)),0) FROM chat_archive WHERE account_id=?`, accountID)
	if err := row.Scan(&rows, &bytes); err != nil {
		return 0, 0, err
	}
	return rows, bytes, nil
}

// DatabaseBytes reports the logical size of the database (pages × page size).
func (d *DB) DatabaseBytes() (int64, error) {
	var pages, pageSize int64
	if err := d.memDB().QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		return 0, err
	}
	if err := d.memDB().QueryRow(`PRAGMA page_size`).Scan(&pageSize); err != nil {
		return 0, err
	}
	return pages * pageSize, nil
}

type ArchiveRow struct {
	ID           int64
	AccountID    int64
	Text         string
	IsCold       bool
	ColdFilePath string
	CreatedAt    time.Time
}

// ColdArchiveCandidates returns the oldest hot rows that are safe to compress.
func (d *DB) ColdArchiveCandidates(before time.Time, limit int) ([]ArchiveRow, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.memDB().Query(`SELECT id, account_id, text, created_at FROM chat_archive
		WHERE is_cold=0 AND text<>'' AND created_at < ?
		ORDER BY created_at ASC LIMIT ?`, before.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArchiveRow
	for rows.Next() {
		var item ArchiveRow
		var createdAt int64
		if err := rows.Scan(&item.ID, &item.AccountID, &item.Text, &createdAt); err != nil {
			return nil, err
		}
		item.CreatedAt = time.Unix(createdAt, 0)
		out = append(out, item)
	}
	return out, rows.Err()
}

// MarkArchiveCold records the compressed copy and clears the inline text. The
// preview keeps a short prefix inline so 1–2 字关键词仍能命中冷存行（trigram
// 索引要求至少 3 个字）。
func (d *DB) MarkArchiveCold(id int64, path, preview string) error {
	_, err := d.memDB().Exec(`UPDATE chat_archive SET text='', is_cold=1, cold_file_path=?, cold_preview=? WHERE id=?`, path, preview, id)
	return err
}

// ListArchiveForDelete returns rows matching a keyword (empty keyword + purgeAll
// means the whole user archive) so the caller can clear cold files/indexes.
func (d *DB) ListArchiveForDelete(accountID int64, userID, keyword string, purgeAll bool) ([]ArchiveRow, error) {
	query := `SELECT id, account_id, text, is_cold, COALESCE(cold_file_path,''), created_at FROM chat_archive
		WHERE account_id=? AND user_id=?`
	args := []any{accountID, userID}
	if !purgeAll {
		pattern := "%" + escapeLike(keyword) + "%"
		// Cold rows have empty text, so keyword deletion also consults the
		// inline preview and the FTS index (its entries survive cold storage).
		if expr := ftsMatchExpr(keyword); expr != "" {
			query += ` AND (text LIKE ? ESCAPE '\' OR cold_preview LIKE ? ESCAPE '\' OR id IN (SELECT rowid FROM chat_archive_fts WHERE chat_archive_fts MATCH ?))`
			args = append(args, pattern, pattern, expr)
		} else {
			query += ` AND (text LIKE ? ESCAPE '\' OR cold_preview LIKE ? ESCAPE '\')`
			args = append(args, pattern, pattern)
		}
	}
	query += ` ORDER BY created_at ASC`
	rows, err := d.memDB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArchiveRow
	for rows.Next() {
		var item ArchiveRow
		var createdAt int64
		var isCold int
		if err := rows.Scan(&item.ID, &item.AccountID, &item.Text, &isCold, &item.ColdFilePath, &createdAt); err != nil {
			return nil, err
		}
		item.IsCold = isCold == 1
		item.CreatedAt = time.Unix(createdAt, 0)
		out = append(out, item)
	}
	return out, rows.Err()
}

// DeleteArchiveRow removes one row. Cold rows have empty text, so their FTS
// entry is cleared here with the decompressed original; the DELETE trigger
// skips empty text to avoid corrupting the index.
func (d *DB) DeleteArchiveRow(id int64, coldText string) error {
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if coldText != "" {
		if _, err := tx.Exec(`INSERT INTO chat_archive_fts(chat_archive_fts, rowid, text) VALUES('delete', ?, ?)`, id, coldText); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM chat_archive WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func escapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

type ReflectionState struct {
	Status      string
	Attempts    int
	NextRetryAt time.Time
	LastError   string
	UpdatedAt   time.Time
}

func (d *DB) GetReflectionState(accountID int64, userID, kind, period string) (ReflectionState, bool, error) {
	var state ReflectionState
	var nextRetry, updated int64
	err := d.memDB().QueryRow(`SELECT status, attempts, next_retry_at, last_error, updated_at
		FROM reflection_state WHERE account_id=? AND user_id=? AND kind=? AND period_key=?`,
		accountID, userID, kind, period).Scan(&state.Status, &state.Attempts, &nextRetry, &state.LastError, &updated)
	if err == sql.ErrNoRows {
		return ReflectionState{}, false, nil
	}
	if err != nil {
		return ReflectionState{}, false, err
	}
	if nextRetry > 0 {
		state.NextRetryAt = time.Unix(nextRetry, 0)
	}
	state.UpdatedAt = time.Unix(updated, 0)
	return state, true, nil
}

func (d *DB) SetReflectionState(accountID int64, userID, kind, period, status string, attempts int, nextRetry time.Time, lastError string) error {
	var retry int64
	if !nextRetry.IsZero() {
		retry = nextRetry.Unix()
	}
	_, err := d.memDB().Exec(`INSERT INTO reflection_state(account_id, user_id, kind, period_key, status, attempts, next_retry_at, last_error, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id, kind, period_key) DO UPDATE SET status=excluded.status, attempts=excluded.attempts,
			next_retry_at=excluded.next_retry_at, last_error=excluded.last_error, updated_at=excluded.updated_at`,
		accountID, userID, kind, period, status, attempts, retry, lastError, time.Now().Unix())
	return err
}

// CompleteReflection commits the final result and consumption of the exact
// pending highlights in one transaction. A failure rolls both changes back.
func (d *DB) CompleteReflection(accountID int64, userID, kind, period string, highlightIDs []int64) error {
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status string
	err = tx.QueryRow(`SELECT status FROM reflection_state WHERE account_id=? AND user_id=? AND kind=? AND period_key=?`, accountID, userID, kind, period).Scan(&status)
	if err == nil && status == "done" {
		// A stale/repeated completion must not consume new highlights.
		return nil
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if len(highlightIDs) > 0 {
		args := make([]any, 0, len(highlightIDs)+2)
		args = append(args, accountID, userID)
		for _, id := range highlightIDs {
			args = append(args, id)
		}
		result, err := tx.Exec(`UPDATE signal_highlights SET consumed=1 WHERE consumed=0 AND account_id=? AND user_id=? AND id IN (`+placeholders(len(highlightIDs))+`)`, args...)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != int64(len(highlightIDs)) {
			return fmt.Errorf("待复盘记录已变化，拒绝提交终态")
		}
	}
	_, err = tx.Exec(`INSERT INTO reflection_state(account_id,user_id,kind,period_key,status,attempts,next_retry_at,last_error,updated_at)
		VALUES(?,?,?,?,'done',0,0,'',?) ON CONFLICT(account_id,user_id,kind,period_key) DO UPDATE SET
		status='done',attempts=0,next_retry_at=0,last_error='',updated_at=excluded.updated_at`, accountID, userID, kind, period, time.Now().Unix())
	if err != nil {
		return err
	}
	return tx.Commit()
}

type RelationState struct {
	Stage           string
	Exp             int
	LastExp         int
	CooldownUntil   time.Time
	LastSeen        time.Time
	TodayDate       string
	TodayGain       int
	DeepTalks       int
	DeepDays        int
	Moments         int
	MomentDays      int
	StreakDays      int
	Reconciliations int
	ActiveDays      int
	LastActiveDate  string
	LastDeepDate    string
	LastMomentDate  string
	WarmUntil       time.Time
	LastConflictAt  time.Time
	LastReconcileAt time.Time
	Conflicts       int
	UpdatedAt       time.Time
}

func (d *DB) GetRelationState(accountID int64, userID string) (RelationState, bool, error) {
	var state RelationState
	var cooldown, lastSeen, updated, warm, conflictAt, reconcileAt int64
	err := d.memDB().QueryRow(`SELECT stage, exp, last_exp, cooldown_until, last_seen_at, updated_at,
		today_date, today_gain, deep_talks, deep_days, moments, moment_days, streak_days,
		reconciliations, active_days, last_active_date, last_deep_date, last_moment_date,
		warm_until, last_conflict_at, last_reconcile_at, conflicts
		FROM relation_state WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&state.Stage, &state.Exp, &state.LastExp, &cooldown, &lastSeen, &updated,
			&state.TodayDate, &state.TodayGain, &state.DeepTalks, &state.DeepDays,
			&state.Moments, &state.MomentDays, &state.StreakDays,
			&state.Reconciliations, &state.ActiveDays, &state.LastActiveDate,
			&state.LastDeepDate, &state.LastMomentDate, &warm, &conflictAt, &reconcileAt, &state.Conflicts)
	if err == sql.ErrNoRows {
		return RelationState{}, false, nil
	}
	if err != nil {
		return RelationState{}, false, err
	}
	state.CooldownUntil = fromUnix(cooldown)
	state.LastSeen = fromUnix(lastSeen)
	state.WarmUntil = fromUnix(warm)
	state.LastConflictAt = fromUnix(conflictAt)
	state.LastReconcileAt = fromUnix(reconcileAt)
	state.UpdatedAt = time.Unix(updated, 0)
	return state, true, nil
}

func fromUnix(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	return time.Unix(value, 0)
}

func (d *DB) SetRelationState(accountID int64, userID string, state RelationState) error {
	_, err := d.memDB().Exec(`INSERT INTO relation_state(account_id, user_id, stage, exp, last_exp, cooldown_until,
		last_seen_at, today_date, today_gain, deep_talks, deep_days, moments, moment_days, streak_days,
		reconciliations, active_days, last_active_date, last_deep_date, last_moment_date,
		warm_until, last_conflict_at, last_reconcile_at, conflicts, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET stage=excluded.stage, exp=excluded.exp, last_exp=excluded.last_exp,
			cooldown_until=excluded.cooldown_until, last_seen_at=excluded.last_seen_at, today_date=excluded.today_date,
			today_gain=excluded.today_gain, deep_talks=excluded.deep_talks, deep_days=excluded.deep_days,
			moments=excluded.moments, moment_days=excluded.moment_days, streak_days=excluded.streak_days,
			reconciliations=excluded.reconciliations, active_days=excluded.active_days,
			last_active_date=excluded.last_active_date, last_deep_date=excluded.last_deep_date,
			last_moment_date=excluded.last_moment_date, warm_until=excluded.warm_until,
			last_conflict_at=excluded.last_conflict_at, last_reconcile_at=excluded.last_reconcile_at,
			conflicts=excluded.conflicts, updated_at=excluded.updated_at`,
		accountID, userID, state.Stage, state.Exp, state.LastExp, unixTime(state.CooldownUntil),
		unixTime(state.LastSeen), state.TodayDate, state.TodayGain, state.DeepTalks, state.DeepDays,
		state.Moments, state.MomentDays, state.StreakDays, state.Reconciliations, state.ActiveDays,
		state.LastActiveDate, state.LastDeepDate, state.LastMomentDate, unixTime(state.WarmUntil),
		unixTime(state.LastConflictAt), unixTime(state.LastReconcileAt), state.Conflicts, time.Now().Unix())
	return err
}

func (d *DB) DeleteRelationState(accountID int64, userID string) error {
	_, err := d.memDB().Exec(`DELETE FROM relation_state WHERE account_id=? AND user_id=?`, accountID, userID)
	return err
}

type ArchiveUser struct {
	AccountID int64
	UserID    string
}

type ReflectionStateRow struct {
	Kind      string
	PeriodKey string
	Status    string
	Attempts  int
	LastError string
	UpdatedAt time.Time
}

func (d *DB) ListReflectionStates(accountID int64, userID string, limit int) ([]ReflectionStateRow, error) {
	if limit <= 0 {
		limit = 8
	}
	rows, err := d.memDB().Query(`SELECT kind, period_key, status, attempts, last_error, updated_at
		FROM reflection_state WHERE account_id=? AND user_id=? ORDER BY updated_at DESC LIMIT ?`,
		accountID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReflectionStateRow
	for rows.Next() {
		var item ReflectionStateRow
		var updated int64
		if err := rows.Scan(&item.Kind, &item.PeriodKey, &item.Status, &item.Attempts, &item.LastError, &updated); err != nil {
			return nil, err
		}
		item.UpdatedAt = time.Unix(updated, 0)
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListDueReflectionDayKeys returns historical day windows that still owe a run
// and whose retry time has passed. The scheduler uses it to replay days that
// fell out of the single "yesterday" candidate (P1-31).
func (d *DB) ListDueReflectionDayKeys(accountID int64, userID string, now time.Time) ([]string, error) {
	rows, err := d.memDB().Query(`SELECT period_key FROM reflection_state
		WHERE account_id=? AND user_id=? AND kind='day'
		  AND status IN ('pending','failed') AND attempts<3
		  AND (next_retry_at=0 OR next_retry_at<=?)
		ORDER BY period_key ASC`, accountID, userID, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// ResetReflectionFailures re-arms failed reflection tasks for one user.
func (d *DB) ResetReflectionFailures(accountID int64, userID string) (int64, error) {
	res, err := d.memDB().Exec(`UPDATE reflection_state SET status='pending', attempts=0, next_retry_at=0, last_error='', updated_at=?
		WHERE account_id=? AND user_id=? AND status='failed'`, time.Now().Unix(), accountID, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListArchiveUsers returns every (account, user) that has archived lines.
func (d *DB) ListArchiveUsers() ([]ArchiveUser, error) {
	rows, err := d.memDB().Query(`SELECT DISTINCT account_id, user_id FROM chat_archive`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArchiveUser
	for rows.Next() {
		var item ArchiveUser
		if err := rows.Scan(&item.AccountID, &item.UserID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// LastArchiveLines 取最近 limit 条原话（按时间正序返回）。ArchiveLinesSince
// 是 ASC+LIMIT，拿到的窗口内最早几条，不能用来找“最后一句”。
func (d *DB) LastArchiveLines(accountID int64, userID string, limit int) ([]ArchiveHit, error) {
	if limit <= 0 {
		limit = 2
	}
	rows, err := d.memDB().Query(`SELECT id, role, text, created_at, is_cold, COALESCE(cold_file_path,'')
		FROM chat_archive
		WHERE account_id=? AND user_id=? AND is_cold=0 AND text<>''
		ORDER BY created_at DESC, id DESC LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArchiveHit
	for rows.Next() {
		hit, err := scanArchiveHit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, hit)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// ArchiveLinesSince returns chat lines in [since, until) for one user, oldest
// first. Cold rows are skipped (reflection windows are recent).
func (d *DB) ArchiveLinesSince(accountID int64, userID string, since, until time.Time, limit int) ([]ArchiveHit, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := d.memDB().Query(`SELECT id, role, text, created_at, is_cold, COALESCE(cold_file_path,'')
		FROM chat_archive
		WHERE account_id=? AND user_id=? AND created_at>=? AND created_at<? AND is_cold=0 AND text<>''
		ORDER BY created_at ASC LIMIT ?`, accountID, userID, since.Unix(), until.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArchiveHit
	for rows.Next() {
		hit, err := scanArchiveHit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, hit)
	}
	return out, rows.Err()
}
