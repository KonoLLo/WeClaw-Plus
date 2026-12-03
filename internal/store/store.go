package store

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

type DB struct {
	db   *sql.DB
	mem  *sql.DB // nil = share db (single-file mode)
	logs *sql.DB // nil = share db (single-file mode)
	// async batches non-critical inserts (usage, archive) off the hot path.
	async *AsyncWriter
	// instance scopes process-wide caches so a reopened/other DB cannot leak
	// entries into this handle.
	instance uint64
}

var dbInstanceCounter atomic.Uint64

func nextDBInstance() uint64 {
	return dbInstanceCounter.Add(1)
}

// sqliteDSN keeps the pragmas on every connection. Exec'ing "PRAGMA ..." once
// only configures the connection it runs on; a replacement connection used to
// come up with foreign_keys=0 and busy_timeout=0.
func sqliteDSN(path string) string {
	return sqliteDSNFor(path, true)
}

func sqliteDSNFor(path string, foreignKeys bool) string {
	query := url.Values{}
	pragmas := []string{
		"busy_timeout(5000)",
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"journal_size_limit(67108864)",
	}
	if foreignKeys {
		pragmas = append(pragmas, "foreign_keys(1)")
	} else {
		pragmas = append(pragmas, "foreign_keys(0)")
	}
	for _, pragma := range pragmas {
		query.Add("_pragma", pragma)
	}
	target := filepath.ToSlash(path)
	if path == ":memory:" {
		target = ":memory:"
	}
	return "file:" + target + "?" + query.Encode()
}

func Open(path string) (*DB, error) {
	conn, err := openSQLite(path, true, 4)
	if err != nil {
		return nil, err
	}
	d := &DB{db: conn, instance: nextDBInstance()}
	d.async = newAsyncWriter(d)
	return d, nil
}

// OpenSplit opens the three-file layout: core (accounts/config/quota),
// memory (memory/knowledge/archive/sessions) and logs (usage/tasks/checkpoints/
// artifacts/audit). Memory and logs keep foreign keys off: the account registry
// lives only in core, so they must not FK-reference it.
func OpenSplit(corePath, memPath, logsPath string) (*DB, error) {
	if corePath == "" || memPath == "" || logsPath == "" {
		return nil, fmt.Errorf("拆库模式需要 core/memory/logs 三个路径")
	}
	if corePath == memPath || corePath == logsPath || memPath == logsPath {
		return nil, fmt.Errorf("拆库模式的三个数据库路径不能相同")
	}
	core, err := openSQLite(corePath, true, 4)
	if err != nil {
		return nil, fmt.Errorf("打开核心库失败：%w", err)
	}
	mem, err := openSQLite(memPath, false, 2)
	if err != nil {
		core.Close()
		return nil, fmt.Errorf("打开记忆库失败：%w", err)
	}
	logs, err := openSQLite(logsPath, false, 2)
	if err != nil {
		core.Close()
		mem.Close()
		return nil, fmt.Errorf("打开日志库失败：%w", err)
	}
	d := &DB{db: core, mem: mem, logs: logs, instance: nextDBInstance()}
	d.async = newAsyncWriter(d)
	return d, nil
}

func openSQLite(path string, foreignKeys bool, maxConns int) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("数据库路径为空")
	}
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("创建数据库目录失败：%w", err)
		}
	}
	conn, err := sql.Open("sqlite", sqliteDSNFor(path, foreignKeys))
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败：%w", err)
	}
	// File-backed databases get a small pool so background reads no longer wait
	// behind the single writer. ":memory:" must stay on one connection: every
	// new connection would otherwise open a separate empty database.
	if path == ":memory:" {
		maxConns = 1
	}
	conn.SetMaxOpenConns(maxConns)
	conn.SetMaxIdleConns(maxConns)
	if err := migrate(conn); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (d *DB) memDB() *sql.DB {
	if d != nil && d.mem != nil {
		return d.mem
	}
	return d.db
}

func (d *DB) logsDB() *sql.DB {
	if d != nil && d.logs != nil {
		return d.logs
	}
	return d.db
}

// OpenReadOnly opens a read-only handle for background readers (reflection).
// It skips migrations and never creates tables.
func OpenReadOnly(path string) (*DB, error) {
	if path == "" || path == ":memory:" {
		return nil, fmt.Errorf("只读连接需要文件数据库")
	}
	query := url.Values{}
	query.Add("mode", "ro")
	query.Add("_pragma", "busy_timeout(5000)")
	conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?"+query.Encode())
	if err != nil {
		return nil, fmt.Errorf("打开只读数据库失败：%w", err)
	}
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("只读数据库不可用：%w", err)
	}
	return &DB{db: conn, instance: nextDBInstance()}, nil
}

func (d *DB) Close() error {
	if d.async != nil {
		d.async.Close(5 * time.Second)
	}
	var firstErr error
	if d.mem != nil && d.mem != d.db {
		if err := d.mem.Close(); err != nil {
			firstErr = err
		}
	}
	if d.logs != nil && d.logs != d.db && d.logs != d.mem {
		if err := d.logs.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := d.db.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// CloseAsync drains queued background writes before the process exits.
func (d *DB) CloseAsync(timeout time.Duration) {
	if d == nil || d.async == nil {
		return
	}
	d.async.Close(timeout)
}

func (d *DB) SQL() *sql.DB {
	return d.db
}

const currentSchemaVersion = 9

func readSchemaVersion(conn *sql.DB) (int, bool, error) {
	var table string
	if err := conn.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='schema_meta'`).Scan(&table); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("检查数据库版本失败：%w", err)
	}
	var raw string
	if err := conn.QueryRow(`SELECT value FROM schema_meta WHERE key='schema_version'`).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("读取数据库版本失败：%w", err)
	}
	version, err := strconv.Atoi(raw)
	if err != nil || version < 0 {
		return 0, false, fmt.Errorf("数据库版本号无效：%q", raw)
	}
	if version > currentSchemaVersion {
		return 0, false, fmt.Errorf("数据库版本 %d 高于当前程序支持的版本 %d，已拒绝打开", version, currentSchemaVersion)
	}
	return version, true, nil
}

func migrate(conn *sql.DB) error {
	version, exists, err := readSchemaVersion(conn)
	if err != nil {
		return err
	}
	if exists && version == currentSchemaVersion {
		if err := ensureCompanionSchema(conn); err != nil {
			return err
		}
		return ensureArtifactPathUniqueness(conn)
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS schema_meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS accounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id TEXT NOT NULL UNIQUE DEFAULT '',
			owner_user_id TEXT NOT NULL DEFAULT '',
			display_name TEXT NOT NULL DEFAULT '',
			is_admin INTEGER NOT NULL DEFAULT 0 CHECK (is_admin IN (0, 1)),
			status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'revoked', 'pending_setup')),
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS account_audit (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			actor_account_id INTEGER,
			actor_user_id TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			target_account_id INTEGER,
			success INTEGER NOT NULL DEFAULT 1 CHECK (success IN (0, 1)),
			detail TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS memory_entries (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL DEFAULT 1 REFERENCES accounts(id),
			user_id TEXT NOT NULL,
			text TEXT NOT NULL,
			source TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS kb_documents (
			id TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL DEFAULT 1 REFERENCES accounts(id),
			user_id TEXT NOT NULL,
			name TEXT NOT NULL,
			source_path TEXT NOT NULL DEFAULT '',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS kb_chunks_fts USING fts5(
			account_id UNINDEXED,
			user_id UNINDEXED,
			document_id UNINDEXED,
			chunk_index UNINDEXED,
			content,
			tokenize='trigram'
		)`,
		`CREATE TABLE IF NOT EXISTS tasks (
			id TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL DEFAULT 1 REFERENCES accounts(id),
			user_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			label TEXT NOT NULL,
			status TEXT NOT NULL,
			payload TEXT NOT NULL DEFAULT '{}',
			error TEXT NOT NULL DEFAULT '',
			retry_of TEXT NOT NULL DEFAULT '',
			retryable INTEGER NOT NULL DEFAULT 0,
			delivery_status TEXT NOT NULL DEFAULT '',
			delivery_error TEXT NOT NULL DEFAULT '',
			result TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			finished_at INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS checkpoints (
			id TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL DEFAULT 1 REFERENCES accounts(id),
			user_id TEXT NOT NULL,
			workspace TEXT NOT NULL,
			label TEXT NOT NULL,
			kind TEXT NOT NULL,
			git_commit TEXT NOT NULL DEFAULT '',
			snapshot_path TEXT NOT NULL DEFAULT '',
			auto INTEGER NOT NULL DEFAULT 1,
			pinned INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS artifacts (
			id TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL DEFAULT 1 REFERENCES accounts(id),
			user_id TEXT NOT NULL,
			name TEXT NOT NULL,
			path TEXT NOT NULL,
			mime_type TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			task_id TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			sent_at INTEGER,
			expires_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS usage_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL DEFAULT 1 REFERENCES accounts(id),
			user_id TEXT NOT NULL,
			agent TEXT NOT NULL,
			model TEXT NOT NULL,
			kind TEXT NOT NULL,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			tool_calls INTEGER NOT NULL DEFAULT 0,
			tool_failures INTEGER NOT NULL DEFAULT 0,
			success INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS account_settings (
			account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			default_agent TEXT NOT NULL DEFAULT '',
			auto_search INTEGER NOT NULL DEFAULT 0 CHECK (auto_search IN (0, 1)),
			search_provider TEXT NOT NULL DEFAULT '',
			image_enabled INTEGER NOT NULL DEFAULT 0 CHECK (image_enabled IN (0, 1)),
			video_enabled INTEGER NOT NULL DEFAULT 0 CHECK (video_enabled IN (0, 1)),
			vibe_enabled INTEGER NOT NULL DEFAULT 0 CHECK (vibe_enabled IN (0, 1)),
			persona TEXT NOT NULL DEFAULT '',
			persona_set INTEGER NOT NULL DEFAULT 0 CHECK (persona_set IN (0, 1)),
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS account_storage_quotas (
			account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			quota_bytes INTEGER NOT NULL DEFAULT 0 CHECK (quota_bytes >= 0),
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS account_providers (
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			provider_id TEXT NOT NULL,
			endpoint TEXT NOT NULL DEFAULT '',
			protocol TEXT NOT NULL DEFAULT 'openai' CHECK (protocol IN ('openai', 'anthropic')),
			enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, provider_id)
		)`,
		`CREATE TABLE IF NOT EXISTS account_secrets (
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			provider_id TEXT NOT NULL,
			nonce BLOB NOT NULL,
			ciphertext BLOB NOT NULL,
			key_version INTEGER NOT NULL DEFAULT 1,
			fingerprint TEXT NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, provider_id)
		)`,
		`CREATE TABLE IF NOT EXISTS account_models (
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			provider_id TEXT NOT NULL,
			model TEXT NOT NULL,
			display_name TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'discovered')),
			enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, provider_id, model)
		)`,
		`CREATE TABLE IF NOT EXISTS account_model_selections (
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			provider_id TEXT NOT NULL,
			model TEXT NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, provider_id)
		)`,
	}
	for _, statement := range statements {
		if _, err := conn.Exec(statement); err != nil {
			return fmt.Errorf("初始化数据库结构失败：%w", err)
		}
	}
	if err := migrateAccountRegistry(conn); err != nil {
		return err
	}
	if err := ensureCompanionSchema(conn); err != nil {
		return err
	}
	return ensureArtifactPathUniqueness(conn)
}

// ensureArtifactPathUniqueness keeps the newest duplicate for each
// account/user/path. Cleanup and index creation are atomic so a failure cannot
// silently leave the database without its concurrency guarantee.
func ensureArtifactPathUniqueness(conn *sql.DB) error {
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("开始清理重复产出物失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	// Collect the paths whose rows are about to disappear so their files can be
	// reclaimed instead of becoming permanent orphans.
	rows, err := tx.Query(`SELECT path FROM artifacts WHERE rowid NOT IN (
		SELECT MAX(rowid) FROM artifacts GROUP BY account_id, user_id, path
	)`)
	if err != nil {
		return fmt.Errorf("读取重复产出物失败：%w", err)
	}
	var orphans []string
	for rows.Next() {
		var path string
		if rows.Scan(&path) == nil && path != "" {
			orphans = append(orphans, path)
		}
	}
	rows.Close()
	if _, err := tx.Exec(`DELETE FROM artifacts WHERE rowid NOT IN (
		SELECT MAX(rowid) FROM artifacts GROUP BY account_id, user_id, path
	)`); err != nil {
		return fmt.Errorf("清理重复产出物失败（保留最新记录）：%w", err)
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_artifacts_account_user_path
		ON artifacts(account_id, user_id, path)`); err != nil {
		return fmt.Errorf("创建产出物路径唯一索引失败：%w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交产出物唯一约束失败：%w", err)
	}
	reclaimOrphanArtifacts(conn, orphans)
	return ensureAccountIndexes(conn)
}

// reclaimOrphanArtifacts removes files that no remaining row references. It only
// touches the managed artifacts root, so user project files are never deleted.
func reclaimOrphanArtifacts(conn *sql.DB, orphans []string) {
	if len(orphans) == 0 {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	root := filepath.Join(home, ".weclaw", "workspace", "artifacts")
	seen := make(map[string]struct{}, len(orphans))
	for _, path := range orphans {
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		abs, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		var count int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM artifacts WHERE path=?`, path).Scan(&count); err != nil || count > 0 {
			continue
		}
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			log.Printf("[store] failed to reclaim orphan artifact %s: %v", abs, err)
		}
	}
}

func migrateAccountRegistry(conn *sql.DB) error {
	var version string
	if err := conn.QueryRow(`SELECT value FROM schema_meta WHERE key='schema_version'`).Scan(&version); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("读取数据库版本失败：%w", err)
	}
	if version == strconv.Itoa(currentSchemaVersion) {
		return nil
	}

	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("迁移账号注册表失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)

	var accountCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&accountCount); err != nil {
		return fmt.Errorf("检查账号数量失败：%w", err)
	}
	if accountCount == 0 {
		if _, err := tx.Exec(`INSERT INTO accounts(id, bot_id, owner_user_id, display_name, is_admin, status, created_at, updated_at)
			VALUES(1, '', '', '默认账号', 1, 'pending_setup', ?, ?)`, unixTime(time.Now()), unixTime(time.Now())); err != nil {
			return fmt.Errorf("创建默认账号失败：%w", err)
		}
	}

	for _, table := range []string{"memory_entries", "kb_documents", "tasks", "checkpoints", "artifacts", "usage_events"} {
		if hasColumn(tx, table, "account_id") {
			continue
		}
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN account_id INTEGER NOT NULL DEFAULT 1`, table)); err != nil {
			return fmt.Errorf("为 %s 添加账号字段失败：%w", table, err)
		}
	}
	if !hasColumn(tx, "kb_chunks_fts", "account_id") {
		if _, err := tx.Exec(`CREATE VIRTUAL TABLE kb_chunks_fts_v4 USING fts5(
			account_id UNINDEXED, user_id UNINDEXED, document_id UNINDEXED,
			chunk_index UNINDEXED, content, tokenize='trigram')`); err != nil {
			return fmt.Errorf("创建账号知识索引失败：%w", err)
		}
		if _, err := tx.Exec(`INSERT INTO kb_chunks_fts_v4(account_id, user_id, document_id, chunk_index, content)
			SELECT d.account_id, f.user_id, f.document_id, f.chunk_index, f.content
			FROM kb_chunks_fts f JOIN kb_documents d ON d.id=f.document_id`); err != nil {
			return fmt.Errorf("迁移知识索引失败：%w", err)
		}
		if _, err := tx.Exec(`DROP TABLE kb_chunks_fts`); err != nil {
			return fmt.Errorf("替换旧知识索引失败：%w", err)
		}
		if _, err := tx.Exec(`ALTER TABLE kb_chunks_fts_v4 RENAME TO kb_chunks_fts`); err != nil {
			return fmt.Errorf("启用账号知识索引失败：%w", err)
		}
	}
	for _, table := range []string{"memory_entries", "kb_documents", "tasks", "checkpoints", "artifacts", "usage_events"} {
		if _, err := tx.Exec(`UPDATE ` + table + ` SET account_id=CAST(substr(user_id,9,instr(substr(user_id,9),'/')-1) AS INTEGER)
			WHERE user_id LIKE 'account:%/user:%' AND instr(substr(user_id,9),'/')>0
			  AND account_id<>CAST(substr(user_id,9,instr(substr(user_id,9),'/')-1) AS INTEGER)`); err != nil {
			return fmt.Errorf("回填 %s 账号字段失败：%w", table, err)
		}
	}
	if _, err := tx.Exec(`UPDATE kb_chunks_fts SET account_id=CAST(substr(user_id,9,instr(substr(user_id,9),'/')-1) AS INTEGER)
		WHERE user_id LIKE 'account:%/user:%' AND instr(substr(user_id,9),'/')>0
		  AND account_id<>CAST(substr(user_id,9,instr(substr(user_id,9),'/')-1) AS INTEGER)`); err != nil {
		return fmt.Errorf("回填知识索引账号字段失败：%w", err)
	}
	for _, column := range []string{"image_enabled", "video_enabled", "vibe_enabled"} {
		if hasColumn(tx, "account_settings", column) {
			continue
		}
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE account_settings ADD COLUMN %s INTEGER NOT NULL DEFAULT 0`, column)); err != nil {
			return fmt.Errorf("为账号设置添加 %s 失败：%w", column, err)
		}
	}
	if !hasColumn(tx, "account_settings", "persona") {
		if _, err := tx.Exec(`ALTER TABLE account_settings ADD COLUMN persona TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("为账号设置添加性格失败：%w", err)
		}
	}
	if !hasColumn(tx, "account_settings", "persona_set") {
		if _, err := tx.Exec(`ALTER TABLE account_settings ADD COLUMN persona_set INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("为账号设置添加性格标记失败：%w", err)
		}
	}
	if _, err := tx.Exec(`ALTER TABLE account_secrets RENAME TO account_secrets_v7`); err != nil {
		return fmt.Errorf("重建账号密钥表失败：%w", err)
	}
	if _, err := tx.Exec(`CREATE TABLE account_secrets (
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		provider_id TEXT NOT NULL,
		nonce BLOB NOT NULL,
		ciphertext BLOB NOT NULL,
		key_version INTEGER NOT NULL DEFAULT 1,
		fingerprint TEXT NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (account_id, provider_id)
	)`); err != nil {
		return fmt.Errorf("创建账号密钥表失败：%w", err)
	}
	if _, err := tx.Exec(`INSERT INTO account_secrets(account_id, provider_id, nonce, ciphertext, key_version, fingerprint, updated_at)
		SELECT account_id, provider_id, nonce, ciphertext, key_version, fingerprint, updated_at FROM account_secrets_v7`); err != nil {
		return fmt.Errorf("迁移账号密钥失败：%w", err)
	}
	if _, err := tx.Exec(`DROP TABLE account_secrets_v7`); err != nil {
		return fmt.Errorf("清理旧账号密钥表失败：%w", err)
	}
	if _, err := tx.Exec(`UPDATE account_settings SET image_enabled=1, video_enabled=1, vibe_enabled=1 WHERE account_id=1`); err != nil {
		return fmt.Errorf("迁移默认账号功能权限失败：%w", err)
	}
	for _, column := range []string{"delivery_status", "delivery_error", "result"} {
		if hasColumn(tx, "tasks", column) {
			continue
		}
		definition := "TEXT NOT NULL DEFAULT ''"
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE tasks ADD COLUMN %s %s`, column, definition)); err != nil {
			return fmt.Errorf("为任务添加 %s 失败：%w", column, err)
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_meta(key, value) VALUES('schema_version', ?)`, strconv.Itoa(currentSchemaVersion)); err != nil {
		return fmt.Errorf("记录数据库版本失败：%w", err)
	}
	return tx.Commit()
}

func hasColumn(tx *sql.Tx, table, column string) bool {
	rows, err := tx.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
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

func ensureAccountIndexes(conn *sql.DB) error {
	statements := []string{
		`DROP INDEX IF EXISTS idx_memory_user_id`,
		`CREATE UNIQUE INDEX IF NOT EXISTS accounts_only_one_admin ON accounts(is_admin) WHERE is_admin=1`,
		`CREATE INDEX IF NOT EXISTS accounts_owner ON accounts(owner_user_id)`,
		`CREATE INDEX IF NOT EXISTS audit_account_time ON account_audit(actor_account_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_account_user ON memory_entries(account_id, user_id, id)`,
		`CREATE INDEX IF NOT EXISTS idx_kb_documents_account ON kb_documents(account_id, user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_account_user ON tasks(account_id, user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_account_status ON tasks(account_id, status, updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_checkpoints_account ON checkpoints(account_id, user_id, workspace, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_artifacts_account ON artifacts(account_id, user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_account_time ON usage_events(account_id, user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_account_providers_enabled ON account_providers(account_id, enabled, provider_id)`,
		`CREATE INDEX IF NOT EXISTS idx_account_models_enabled ON account_models(account_id, provider_id, enabled, model)`,
		`CREATE INDEX IF NOT EXISTS idx_account_secrets_fingerprint ON account_secrets(fingerprint)`,
		`CREATE TRIGGER IF NOT EXISTS account_secrets_no_cross_account_insert
		BEFORE INSERT ON account_secrets
		WHEN EXISTS (SELECT 1 FROM account_secrets WHERE fingerprint=NEW.fingerprint AND account_id<>NEW.account_id)
		BEGIN SELECT RAISE(ABORT, 'API Key 已绑定其他账号'); END`,
		`CREATE TRIGGER IF NOT EXISTS account_secrets_no_cross_account_update
		BEFORE UPDATE OF account_id, fingerprint ON account_secrets
		WHEN EXISTS (SELECT 1 FROM account_secrets WHERE fingerprint=NEW.fingerprint AND account_id<>NEW.account_id)
		BEGIN SELECT RAISE(ABORT, 'API Key 已绑定其他账号'); END`,
	}
	for _, statement := range statements {
		if _, err := conn.Exec(statement); err != nil {
			return fmt.Errorf("初始化多账号索引失败：%w", err)
		}
	}
	return nil
}

func (d *DB) SetMeta(key, value string) error {
	_, err := d.db.Exec(`INSERT INTO schema_meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (d *DB) GetMeta(key string) (string, bool, error) {
	var value string
	err := d.db.QueryRow(`SELECT value FROM schema_meta WHERE key=?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return value, err == nil, err
}

func unixTime(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().Unix()
}
