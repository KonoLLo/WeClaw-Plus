package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

// SplitOptions controls the single-file -> three-file migration.
type SplitOptions struct {
	Source    string // existing single-file database (becomes core.db)
	Dir       string // where memory.db / logs.db live (default <source dir>/split)
	PurgeCore bool   // delete migrated rows from core after verification
}

// TableReport is one table's verification result.
type TableReport struct {
	Table          string
	SourceRows     int64
	TargetRows     int64
	SourceChecksum int64
	TargetChecksum int64
}

type SplitReport struct {
	Layout Layout
	Tables []TableReport
	Purged bool
	FTS    map[string]int64
}

var splitMemoryTables = []string{
	"chat_archive", "chat_sessions", "chat_session_messages", "memory_entries",
	"relation_state", "reflection_state", "user_activity", "kb_documents",
	"agent_origin", "agent_origin_history", "y_psyche_state", "z_world_state",
	"z_event_pool", "inner_monologue", "memory_traits",
	"y_impulse_state", "signal_highlights",
	// OXYZ and life state are read and written through memDB too. Keep
	// their full history and pending work together with the companion data.
	"oxyz_proactive_state", "oxyz_job_state",
	"life_profile", "life_schedule", "life_state",
	"life_social_ties", "life_social_events", "life_private_facts",
	"life_wallet", "life_jobs", "life_transactions", "life_ledger_deadletter",
}

var splitLogsTables = []string{
	"usage_events", "tasks",
}

const splitBatchSize = 2000

// SplitDatabase copies the single-file database into core/memory/logs files.
// It is idempotent: rows are written with INSERT OR REPLACE keyed by PK, and a
// per-table rowid watermark lets an interrupted run resume. FTS content is
// rebuilt (external-content table) or re-inserted (standalone table) after the
// base rows are in place.
func SplitDatabase(opts SplitOptions) (*SplitReport, error) {
	if opts.Source == "" {
		return nil, fmt.Errorf("源数据库路径为空")
	}
	if _, err := os.Stat(opts.Source); err != nil {
		return nil, fmt.Errorf("源数据库不可用：%w", err)
	}
	layout, err := SplitPaths(true, opts.Dir, opts.Source)
	if err != nil {
		return nil, err
	}
	// Candidate classified history has not yet joined the verified split
	// inventory. Refuse even an empty or incomplete reserved structure
	// before OpenSplit can create destinations or establish checkpoints.
	if err := preflightClassifiedSplit(layout); err != nil {
		return nil, err
	}
	d, err := OpenSplit(layout.Core, layout.Memory, layout.Logs)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	// Recheck the actual opened connections before any copy or purge. Split
	// remains a maintenance operation; callers must keep the service stopped.
	for _, conn := range []*sql.DB{d.db, d.memDB(), d.logsDB()} {
		if err := rejectClassifiedSplitObjects(conn); err != nil {
			return nil, err
		}
	}

	// 源数据直接用核心库的读写连接读取：WAL 模式下另开的只读连接可能只看到
	// 主文件、看不到尚未 checkpoint 的帧，导致"复制成功但校验为 0 行"。
	src := d.SQL()
	if err := src.Ping(); err != nil {
		return nil, fmt.Errorf("源数据库无法读取：%w", err)
	}

	state, err := ensureSplitState(d.SQL())
	if err != nil {
		return nil, err
	}
	report := &SplitReport{Layout: layout, FTS: map[string]int64{}}

	type target struct {
		tables []string
		db     *sql.DB
	}
	targets := []target{
		{splitMemoryTables, d.memDB()},
		{splitLogsTables, d.logsDB()},
	}
	// A previous split deployment may already have written newer companion
	// state to a newly tracked target table. With no migration checkpoint,
	// replacing its rows would silently overwrite independent state. Check
	// all tables before copying any rows and leave both copies for review.
	for _, tgt := range targets {
		for _, table := range tgt.tables {
			if !tableExists(src, table) {
				continue
			}
			if err := checkUntrackedSplitTarget(src, tgt.db, state, table); err != nil {
				return nil, err
			}
		}
	}
	for _, tgt := range targets {
		for _, table := range tgt.tables {
			if !tableExists(src, table) {
				continue
			}
			row, err := copyTablePaged(src, tgt.db, table, state)
			if err != nil {
				return nil, fmt.Errorf("复制 %s 失败（可重跑续传）：%w", table, err)
			}
			report.Tables = append(report.Tables, row)
		}
	}

	// FTS: external-content index is rebuilt from chat_archive; the standalone
	// kb_chunks_fts table is copied row by row (its shadow tables are managed by
	// the virtual table itself).
	if tableExists(src, "chat_archive") {
		if _, err := d.memDB().Exec(`INSERT INTO chat_archive_fts(chat_archive_fts) VALUES('rebuild')`); err != nil {
			return nil, fmt.Errorf("重建原话全文索引失败：%w", err)
		}
	}
	if tableExists(src, "kb_chunks_fts") {
		if err := copyFTSRows(src, d.memDB(), "kb_chunks_fts"); err != nil {
			return nil, fmt.Errorf("复制资料全文索引失败：%w", err)
		}
	}

	for i := range report.Tables {
		item := &report.Tables[i]
		srcCount, srcSum, err := tableStats(src, item.Table)
		if err != nil {
			return nil, err
		}
		dstDB := d.memDB()
		if containsString(splitLogsTables, item.Table) {
			dstDB = d.logsDB()
		}
		dstCount, dstSum, err := tableStats(dstDB, item.Table)
		if err != nil {
			return nil, err
		}
		item.SourceRows, item.TargetRows = srcCount, dstCount
		item.SourceChecksum, item.TargetChecksum = srcSum, dstSum
		if srcCount == 0 && dstCount > 0 {
			// 之前已带 --purge-core 跑过一次：核心库已清空，目标数据仍在。
			continue
		}
		if srcCount != dstCount || srcSum != dstSum {
			return nil, fmt.Errorf("校验失败：%s 源 %d 行/%d 目标 %d 行/%d（已保留两份数据，可重跑）",
				item.Table, srcCount, srcSum, dstCount, dstSum)
		}
	}
	var ftsRows int64
	_ = d.memDB().QueryRow(`SELECT COUNT(*) FROM chat_archive_fts`).Scan(&ftsRows)
	report.FTS["chat_archive_fts"] = ftsRows
	if tableExists(src, "kb_chunks_fts") {
		var kbRows int64
		_ = d.memDB().QueryRow(`SELECT COUNT(*) FROM kb_chunks_fts`).Scan(&kbRows)
		report.FTS["kb_chunks_fts"] = kbRows
	}

	if opts.PurgeCore {
		for _, table := range append(append([]string{}, splitMemoryTables...), splitLogsTables...) {
			if !tableExists(src, table) {
				continue
			}
			if _, err := d.SQL().Exec(fmt.Sprintf(`DELETE FROM %s`, table)); err != nil {
				return nil, fmt.Errorf("清理核心库冗余表 %s 失败：%w", table, err)
			}
		}
		report.Purged = true
	}
	return report, nil
}

// errClassifiedSplitUnsupported protects the as-yet unintegrated
// classified history namespace from an incomplete table-inventory migration.
var errClassifiedSplitUnsupported = errors.New("拆库不支持当前分类会话结构；请保留数据库并等待兼容迁移方案")

func rejectClassifiedSplitObjects(conn *sql.DB) error {
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master
		WHERE instr(lower(name),'classified_chat_')=1`).Scan(&count); err != nil {
		return fmt.Errorf("检查拆库数据域兼容性失败：%w", err)
	}
	if count != 0 {
		return errClassifiedSplitUnsupported
	}
	return nil
}

func preflightClassifiedSplit(layout Layout) error {
	for _, path := range []string{layout.Core, layout.Memory, layout.Logs} {
		info, err := os.Stat(path)
		if os.IsNotExist(err) && path != layout.Core {
			continue
		}
		if err != nil {
			return fmt.Errorf("检查拆库成员失败：%w", err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("拆库成员必须是普通数据库文件")
		}
		// OpenReadOnly skips schema migration. Inspect metadata only; never
		// initialize a missing target or read session contents here.
		db, err := OpenReadOnly(path)
		if err != nil {
			return err
		}
		checkErr := rejectClassifiedSplitObjects(db.SQL())
		closeErr := db.Close()
		if checkErr != nil {
			return checkErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func ensureSplitState(core *sql.DB) (*sql.DB, error) {
	_, err := core.Exec(`CREATE TABLE IF NOT EXISTS split_migration_state(
		table_name TEXT PRIMARY KEY,
		last_rowid INTEGER NOT NULL DEFAULT 0,
		done INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		return nil, fmt.Errorf("初始化拆库进度表失败：%w", err)
	}
	return core, nil
}

// checkUntrackedSplitTarget protects existing independent data in both layouts.
// Tracked migrations still resume through the existing watermark.
func checkUntrackedSplitTarget(src, dst, state *sql.DB, table string) error {
	var checkpoint int
	err := state.QueryRow(`SELECT 1 FROM split_migration_state WHERE table_name=?`, table).Scan(&checkpoint)
	if err == nil {
		return nil
	}
	if err != sql.ErrNoRows {
		return fmt.Errorf("读取 %s 拆库进度失败：%w", table, err)
	}
	var sourceRows, targetRows int64
	if err := src.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s`, table)).Scan(&sourceRows); err != nil {
		return fmt.Errorf("检查 %s 源数据失败：%w", table, err)
	}
	if sourceRows == 0 {
		return nil
	}
	if err := dst.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s`, table)).Scan(&targetRows); err != nil {
		return fmt.Errorf("检查 %s 目标数据失败：%w", table, err)
	}
	if targetRows > 0 {
		return fmt.Errorf("拆库冲突：%s 源 %d 行、目标 %d 行，且无迁移进度记录；已拒绝覆盖，请保留两份数据并核对后处理", table, sourceRows, targetRows)
	}
	return nil
}

func tableExists(db *sql.DB, table string) bool {
	var name string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name=?`, table).Scan(&name)
	return err == nil
}

func tableColumns(db *sql.DB, table string) ([]string, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}

func copyTablePaged(src, dst *sql.DB, table string, state *sql.DB) (TableReport, error) {
	columns, err := tableColumns(src, table)
	if err != nil {
		return TableReport{}, err
	}
	if len(columns) == 0 {
		return TableReport{}, fmt.Errorf("表 %s 没有列", table)
	}
	var watermark int64
	var done int
	err = state.QueryRow(`SELECT last_rowid, done FROM split_migration_state WHERE table_name=?`, table).Scan(&watermark, &done)
	if err != nil && err != sql.ErrNoRows {
		return TableReport{}, err
	}
	if err == nil && done == 1 {
		// 目标文件被删除/重建时进度表还在：目标为空就重新复制。
		var targetRows int64
		_ = dst.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s`, table)).Scan(&targetRows)
		var sourceRows int64
		_ = src.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s`, table)).Scan(&sourceRows)
		if targetRows > 0 || sourceRows == 0 {
			return TableReport{Table: table}, nil
		}
		watermark, done = 0, 0
	}

	quoted := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = `"` + c + `"`
		placeholders[i] = "?"
	}
	insert := fmt.Sprintf(`INSERT OR REPLACE INTO %s(%s) VALUES(%s)`,
		table, strings.Join(quoted, ","), strings.Join(placeholders, ","))

	for {
		rows, err := src.Query(fmt.Sprintf(`SELECT rowid, %s FROM %s WHERE rowid > ? ORDER BY rowid LIMIT %d`,
			strings.Join(quoted, ","), table, splitBatchSize), watermark)
		if err != nil {
			return TableReport{}, err
		}
		batch := 0
		var lastRowID int64
		tx, err := dst.Begin()
		if err != nil {
			rows.Close()
			return TableReport{}, err
		}
		stmt, err := tx.Prepare(insert)
		if err != nil {
			rows.Close()
			tx.Rollback()
			return TableReport{}, err
		}
		for rows.Next() {
			values := make([]any, len(columns)+1)
			ptrs := make([]any, len(values))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				stmt.Close()
				rows.Close()
				tx.Rollback()
				return TableReport{}, err
			}
			lastRowID = toInt64(values[0])
			if _, err := stmt.Exec(values[1:]...); err != nil {
				stmt.Close()
				rows.Close()
				tx.Rollback()
				return TableReport{}, fmt.Errorf("写入 %s 行 %d 失败：%w", table, lastRowID, err)
			}
			batch++
		}
		if err := rows.Err(); err != nil {
			stmt.Close()
			rows.Close()
			tx.Rollback()
			return TableReport{}, err
		}
		rows.Close()
		stmt.Close()
		if err := tx.Commit(); err != nil {
			return TableReport{}, err
		}
		if batch == 0 {
			break
		}
		watermark = lastRowID
		if _, err := state.Exec(`INSERT INTO split_migration_state(table_name, last_rowid, done) VALUES(?,?,0)
			ON CONFLICT(table_name) DO UPDATE SET last_rowid=excluded.last_rowid, updated_at=0`, table, watermark); err != nil {
			return TableReport{}, err
		}
		if batch < splitBatchSize {
			break
		}
	}
	if _, err := state.Exec(`INSERT INTO split_migration_state(table_name, last_rowid, done) VALUES(?,?,1)
		ON CONFLICT(table_name) DO UPDATE SET done=1`, table, watermark); err != nil {
		return TableReport{}, err
	}
	return TableReport{Table: table}, nil
}

func copyFTSRows(src, dst *sql.DB, table string) error {
	columns, err := tableColumns(src, table)
	if err != nil {
		return err
	}
	if len(columns) == 0 {
		return fmt.Errorf("全文索引 %s 没有列", table)
	}
	quoted := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = `"` + c + `"`
		placeholders[i] = "?"
	}
	if _, err := dst.Exec(fmt.Sprintf(`DELETE FROM %s`, table)); err != nil {
		return err
	}
	rows, err := src.Query(fmt.Sprintf(`SELECT rowid, %s FROM %s`, strings.Join(quoted, ","), table))
	if err != nil {
		return err
	}
	defer rows.Close()
	tx, err := dst.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(fmt.Sprintf(`INSERT INTO %s(rowid, %s) VALUES(?%s)`,
		table, strings.Join(quoted, ","), strings.Repeat(",?", len(columns))))
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()
	for rows.Next() {
		values := make([]any, len(columns)+1)
		ptrs := make([]any, len(values))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := stmt.Exec(values...); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func tableStats(db *sql.DB, table string) (int64, int64, error) {
	var count int64
	if err := db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s`, table)).Scan(&count); err != nil {
		return 0, 0, err
	}
	columns, err := tableIntegerColumns(db, table)
	if err != nil {
		return 0, 0, err
	}
	sumColumn := ""
	for _, column := range columns {
		switch column {
		case "id":
			sumColumn = "id"
		case "account_id":
			if sumColumn == "" {
				sumColumn = "account_id"
			}
		}
	}
	if sumColumn == "" {
		return count, 0, nil
	}
	var sumValue float64
	if err := db.QueryRow(fmt.Sprintf(`SELECT COALESCE(SUM(%s),0) FROM %s`, sumColumn, table)).Scan(&sumValue); err != nil {
		return 0, 0, err
	}
	return count, int64(sumValue), nil
}

func tableIntegerColumns(db *sql.DB, table string) ([]string, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		if strings.Contains(strings.ToUpper(typ), "INT") {
			columns = append(columns, name)
		}
	}
	return columns, rows.Err()
}

func toInt64(value any) int64 {
	switch v := value.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case []byte:
		var n int64
		fmt.Sscanf(string(v), "%d", &n)
		return n
	case string:
		var n int64
		fmt.Sscanf(v, "%d", &n)
		return n
	default:
		return 0
	}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// SortedSplitTables is for diagnostics/tests.
func SortedSplitTables() []string {
	all := append(append([]string{}, splitMemoryTables...), splitLogsTables...)
	sort.Strings(all)
	return all
}
