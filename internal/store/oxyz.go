package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"reflect"
	"strings"
	"time"
)

// OXYZ 四轴状态的持久化。全部落在 memory.db，按 account_id + user_id 隔离；
// 所有写入都是旁路状态，不触碰既有对话/记忆表的语义。

type AgentOrigin struct {
	RawInput        string
	BaseTags        string // JSON {"base":"<性格>","traits":[...],"tone":"<说话方式，可空>","defense":"<防御姿态，可空>"}
	EvolvedTraits   string // JSON [{"text":"最近有点黏人","weight":0.8,"updated_at":1700000000}]
	CoreFear        string
	WorldDict       string // JSON {"race":"鲸鱼娘","weakness":"缺水",...}
	AbsoluteAnchors string // JSON ["绝不提分手",...]
	Version         int
	UpdatedAt       time.Time
}

func (d *DB) GetAgentOrigin(accountID int64, userID string) (AgentOrigin, bool, error) {
	var origin AgentOrigin
	var updated int64
	err := d.memDB().QueryRow(`SELECT raw_input, base_tags, evolved_traits, core_fear, world_dict,
		absolute_anchors, version, updated_at FROM agent_origin WHERE account_id=? AND user_id=?`,
		accountID, userID).
		Scan(&origin.RawInput, &origin.BaseTags, &origin.EvolvedTraits, &origin.CoreFear,
			&origin.WorldDict, &origin.AbsoluteAnchors, &origin.Version, &updated)
	if err == sql.ErrNoRows {
		return AgentOrigin{}, false, nil
	}
	if err != nil {
		return AgentOrigin{}, false, err
	}
	origin.UpdatedAt = fromUnix(updated)
	return origin, true, nil
}

// SaveAgentOrigin writes the origin and keeps a history snapshot. Version is
// bumped so a nightly drift patch or a user edit can be rolled back.
func (d *DB) SaveAgentOrigin(accountID int64, userID string, origin AgentOrigin, reason string) error {
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("用户为空")
	}
	now := time.Now()
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int64
	var oldWorld string
	_ = tx.QueryRow(`SELECT version, world_dict FROM agent_origin WHERE account_id=? AND user_id=?`,
		accountID, userID).Scan(&version, &oldWorld)
	version++
	blob, _ := json.Marshal(origin)
	if _, err := tx.Exec(`INSERT INTO agent_origin_history(account_id, user_id, snapshot, reason, created_at)
		VALUES(?, ?, ?, ?, ?)`, accountID, userID, string(blob), reason, now.Unix()); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO agent_origin(account_id, user_id, raw_input, base_tags, evolved_traits,
		core_fear, world_dict, absolute_anchors, version, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET raw_input=excluded.raw_input,
			base_tags=excluded.base_tags, evolved_traits=excluded.evolved_traits,
			core_fear=excluded.core_fear, world_dict=excluded.world_dict,
			absolute_anchors=excluded.absolute_anchors, version=excluded.version,
			updated_at=excluded.updated_at`,
		accountID, userID, origin.RawInput, origin.BaseTags, origin.EvolvedTraits,
		origin.CoreFear, origin.WorldDict, origin.AbsoluteAnchors, version, now.Unix())
	if err != nil {
		return err
	}
	// 世界观/特征变化后，旧日历可能不再适用：清空 calendar 与缺失计数，
	// 让后续 z_plan 重新尝试，避免 __none__ 永久锁死。旧 job 先标 stale，
	// 继续用旧成本结算，避免白天到下一次 z_plan 之间经济冻结。
	worldChanged := strings.TrimSpace(oldWorld) != "" && worldDictChanged(oldWorld, origin.WorldDict)
	if worldChanged {
		if _, err := tx.Exec(`UPDATE life_profile SET calendar_json='' WHERE account_id=? AND user_id=?`,
			accountID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM oxyz_job_state
			WHERE account_id=? AND user_id=? AND kind='calendar_missing'`,
			accountID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE life_jobs SET status='stale', updated_at=?
			WHERE account_id=? AND user_id=? AND status='active'`, now.Unix(), accountID, userID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if worldChanged {
		d.invalidateLifeJobCache(accountID, userID)
	}
	return nil
}

func worldDictChanged(oldRaw, newRaw string) bool {
	oldRaw = strings.TrimSpace(oldRaw)
	newRaw = strings.TrimSpace(newRaw)
	if oldRaw == newRaw {
		return false
	}
	var oldMap, newMap map[string]any
	if json.Unmarshal([]byte(oldRaw), &oldMap) != nil || json.Unmarshal([]byte(newRaw), &newMap) != nil {
		return true
	}
	return !reflect.DeepEqual(oldMap, newMap)
}

func (d *DB) UpdateAgentEvolvedTraits(accountID int64, userID, traits string) error {
	_, err := d.memDB().Exec(`UPDATE agent_origin SET evolved_traits=?, updated_at=? WHERE account_id=? AND user_id=?`,
		traits, time.Now().Unix(), accountID, userID)
	return err
}

type YState struct {
	Valence       float64
	Energy        int
	ActiveDefense string
	LastUpdate    time.Time
}

func (d *DB) GetYState(accountID int64, userID string) (YState, bool, error) {
	var state YState
	var updated int64
	err := d.memDB().QueryRow(`SELECT valence, energy, active_defense, last_update
		FROM y_psyche_state WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&state.Valence, &state.Energy, &state.ActiveDefense, &updated)
	if err == sql.ErrNoRows {
		return YState{}, false, nil
	}
	if err != nil {
		return YState{}, false, err
	}
	state.LastUpdate = fromUnix(updated)
	return state, true, nil
}

func (d *DB) SaveYState(accountID int64, userID string, state YState) error {
	_, err := d.memDB().Exec(`INSERT INTO y_psyche_state(account_id, user_id, valence, energy, active_defense, last_update)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET valence=excluded.valence, energy=excluded.energy,
			active_defense=excluded.active_defense, last_update=excluded.last_update`,
		accountID, userID, state.Valence, state.Energy, state.ActiveDefense, time.Now().Unix())
	return err
}

type ZState struct {
	CurrentActivity string
	PhysicalEnergy  int
	SleepWindow     string
	LastPlanDate    string
	UpdatedAt       time.Time
}

func (d *DB) GetZState(accountID int64, userID string) (ZState, bool, error) {
	var state ZState
	var updated int64
	err := d.memDB().QueryRow(`SELECT current_activity, physical_energy, sleep_window, last_plan_date, updated_at
		FROM z_world_state WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&state.CurrentActivity, &state.PhysicalEnergy, &state.SleepWindow, &state.LastPlanDate, &updated)
	if err == sql.ErrNoRows {
		return ZState{}, false, nil
	}
	if err != nil {
		return ZState{}, false, err
	}
	state.UpdatedAt = fromUnix(updated)
	return state, true, nil
}

func (d *DB) SaveZState(accountID int64, userID string, state ZState) error {
	_, err := d.memDB().Exec(`INSERT INTO z_world_state(account_id, user_id, current_activity, physical_energy,
		sleep_window, last_plan_date, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET current_activity=excluded.current_activity,
			physical_energy=excluded.physical_energy, sleep_window=excluded.sleep_window,
			last_plan_date=excluded.last_plan_date, updated_at=excluded.updated_at`,
		accountID, userID, state.CurrentActivity, state.PhysicalEnergy, state.SleepWindow,
		state.LastPlanDate, time.Now().Unix())
	return err
}

type ZEvent struct {
	ID     int64
	Day    string
	Title  string
	Kind   string
	Stage  string // seed / trigger
	Status string // pending / active / done
	Weight int
	Detail string
	// ActivateAt 非零时，事件要到这个时刻才算“发生”；零值表示无随机激活（旧数据）。
	ActivateAt time.Time
	// ChainID 为空表示独立事件；非空时同一条链共享。
	ChainID      string
	ChainStep    int
	ChainFrom    int64
	ChainOpen    bool
	ChainHint    string
	ExpiresDay   string
	ChainApplied bool
	Created      time.Time
}

func (d *DB) InsertZEvents(accountID int64, userID string, events []ZEvent) error {
	if len(events) == 0 {
		return nil
	}
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, event := range events {
		stage := event.Stage
		if stage == "" {
			stage = "trigger"
		}
		status := event.Status
		if status == "" {
			status = "pending"
		}
		chainOpen := 0
		if event.ChainOpen {
			chainOpen = 1
		}
		if _, err := tx.Exec(`INSERT INTO z_event_pool(account_id, user_id, day, title, kind, stage, status, weight, detail, activate_at, chain_id, chain_step, chain_from, chain_open, chain_hint, expires_day, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, accountID, userID, event.Day, event.Title,
			event.Kind, stage, status, event.Weight, event.Detail, unixTime(event.ActivateAt),
			event.ChainID, event.ChainStep, event.ChainFrom, chainOpen, event.ChainHint, event.ExpiresDay,
			boolInt(event.ChainApplied), now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ZEventTitleAtChainStep returns the title of an event in the same chain at
// the given step, regardless of day, so a later node can name its cause.
func (d *DB) ZEventTitleAtChainStep(accountID int64, userID, chainID string, step int) (string, bool, error) {
	if strings.TrimSpace(chainID) == "" || step < 0 {
		return "", false, nil
	}
	var title string
	err := d.memDB().QueryRow(`SELECT title FROM z_event_pool
		WHERE account_id=? AND user_id=? AND chain_id=? AND chain_step=?
		ORDER BY id DESC LIMIT 1`, accountID, userID, chainID, step).Scan(&title)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(title), title != "", nil
}

func (d *DB) ListZEvents(accountID int64, userID, day string, stages ...string) ([]ZEvent, error) {
	query := `SELECT id, day, title, kind, stage, status, weight, detail, activate_at, chain_id, chain_step, chain_from, chain_open, chain_hint, expires_day, chain_applied, created_at FROM z_event_pool
		WHERE account_id=? AND user_id=?`
	args := []any{accountID, userID}
	if day != "" {
		query += ` AND day=?`
		args = append(args, day)
	}
	if len(stages) > 0 {
		query += ` AND stage IN (` + placeholders(len(stages)) + `)`
		for _, stage := range stages {
			args = append(args, stage)
		}
	}
	query += ` ORDER BY id DESC`
	rows, err := d.memDB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []ZEvent
	for rows.Next() {
		var event ZEvent
		var created, activateAt, chainOpen, chainApplied int64
		if err := rows.Scan(&event.ID, &event.Day, &event.Title, &event.Kind, &event.Stage,
			&event.Status, &event.Weight, &event.Detail, &activateAt, &event.ChainID,
			&event.ChainStep, &event.ChainFrom, &chainOpen, &event.ChainHint, &event.ExpiresDay,
			&chainApplied, &created); err != nil {
			return nil, err
		}
		event.ChainOpen = chainOpen == 1
		event.ChainApplied = chainApplied == 1
		event.Created = fromUnix(created)
		event.ActivateAt = fromUnix(activateAt)
		events = append(events, event)
	}
	return events, rows.Err()
}

// LifecycleStats reports how many event rows the lifecycle pass moved.
type LifecycleStats struct {
	Activated int
	Done      int
	Cancelled int
	Invalid   int
}

// AdvanceZEventLifecycle drives pending/active events through their lifecycle.
// Snapshot reads must stay side-effect free; this is the only place that
// activates events and applies the one-time chain impact.
func (d *DB) AdvanceZEventLifecycle(accountID int64, userID, today string, now time.Time) (LifecycleStats, error) {
	var stats LifecycleStats
	tx, err := d.memDB().Begin()
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT id, day, title, kind, stage, status, weight, detail, activate_at,
		chain_id, chain_step, chain_from, chain_open, chain_hint, expires_day, chain_applied, created_at
		FROM z_event_pool WHERE account_id=? AND user_id=? ORDER BY id`, accountID, userID)
	if err != nil {
		return stats, err
	}
	var events []ZEvent
	for rows.Next() {
		var event ZEvent
		var created, activateAt, chainOpen, chainApplied int64
		if err := rows.Scan(&event.ID, &event.Day, &event.Title, &event.Kind, &event.Stage,
			&event.Status, &event.Weight, &event.Detail, &activateAt, &event.ChainID,
			&event.ChainStep, &event.ChainFrom, &chainOpen, &event.ChainHint, &event.ExpiresDay,
			&chainApplied, &created); err != nil {
			rows.Close()
			return stats, err
		}
		event.ChainOpen = chainOpen == 1
		event.ChainApplied = chainApplied == 1
		event.Created = fromUnix(created)
		event.ActivateAt = fromUnix(activateAt)
		events = append(events, event)
	}
	if err := rows.Close(); err != nil {
		return stats, err
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}

	updateStatus := func(id int64, from, to string) (bool, error) {
		res, err := tx.Exec(`UPDATE z_event_pool SET status=?
			WHERE id=? AND account_id=? AND user_id=? AND status=?`,
			to, id, accountID, userID, from)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n == 1, nil
	}
	applyImpact := func(event ZEvent) (bool, error) {
		return applyChainImpactTx(tx, accountID, userID, event.ID, now)
	}

	for _, event := range events {
		if event.Status != "pending" && event.Status != "active" {
			continue
		}
		expiry, ok := zEventEffectiveExpiry(event, now)
		if !ok {
			stats.Invalid++
			log.Printf("[oxyz] event %d chain=%q has empty expires_day; lifecycle skipped", event.ID, event.ChainID)
			continue
		}
		closedChain := event.ChainID != "" && !event.ChainOpen
		expired := today > expiry

		if closedChain || expired {
			to := "done"
			// A future event whose chain closed, or whose expiry passed before
			// its explicit activation time, truly never happened.
			if event.Status == "pending" && (closedChain || event.ActivateAt.After(now)) {
				to = "cancelled"
			}
			if moved, err := updateStatus(event.ID, event.Status, to); err != nil {
				return stats, err
			} else if moved {
				if to == "done" {
					stats.Done++
				} else {
					stats.Cancelled++
				}
			}
			continue
		}

		due := false
		if !event.ActivateAt.IsZero() {
			due = !event.ActivateAt.After(now)
		} else if day, err := time.ParseInLocation("2006-01-02", event.Day, now.Location()); err == nil {
			due = day.Format("2006-01-02") <= today
		}
		if !due {
			continue
		}
		if event.Status == "pending" {
			moved, err := updateStatus(event.ID, "pending", "active")
			if err != nil {
				return stats, err
			}
			if moved {
				stats.Activated++
			}
		}
		if event.ChainID != "" && event.ChainStep > 0 && !event.ChainApplied {
			if _, err := applyImpact(event); err != nil {
				return stats, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}

func zEventEffectiveExpiry(event ZEvent, now time.Time) (string, bool) {
	if raw := strings.TrimSpace(event.ExpiresDay); raw != "" {
		if _, err := time.ParseInLocation("2006-01-02", raw, now.Location()); err == nil {
			return raw, true
		}
	}
	if event.ChainID != "" {
		// Current producers always write expires_day for chains. Empty is an
		// anomaly: do not invent an anchor from chain_id or day.
		return "", false
	}
	if day, err := time.ParseInLocation("2006-01-02", event.Day, now.Location()); err == nil {
		return day.AddDate(0, 0, 1).Format("2006-01-02"), true
	}
	if !event.Created.IsZero() {
		return event.Created.In(now.Location()).AddDate(0, 0, 1).Format("2006-01-02"), true
	}
	return now.In(now.Location()).AddDate(0, 0, 1).Format("2006-01-02"), true
}

func applyChainImpactTx(tx *sql.Tx, accountID int64, userID string, eventID int64, now time.Time) (bool, error) {
	res, err := tx.Exec(`UPDATE z_event_pool SET chain_applied=1
		WHERE id=? AND account_id=? AND user_id=? AND chain_applied=0`, eventID, accountID, userID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE z_world_state SET physical_energy = MAX(10, physical_energy + -5)
		WHERE account_id=? AND user_id=?`, accountID, userID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE y_psyche_state
		SET valence = MIN(1.0, MAX(-1.0, valence + -0.05)), last_update=?
		WHERE account_id=? AND user_id=?`, now.Unix(), accountID, userID); err != nil {
		return false, err
	}
	return true, nil
}
func (d *DB) ListZEventsSince(accountID int64, userID, sinceDay string, stages ...string) ([]ZEvent, error) {
	query := `SELECT id, day, title, kind, stage, status, weight, detail, activate_at, chain_id, chain_step, chain_from, chain_open, chain_hint, expires_day, chain_applied, created_at FROM z_event_pool
		WHERE account_id=? AND user_id=? AND day>=?`
	args := []any{accountID, userID, sinceDay}
	if len(stages) > 0 {
		query += ` AND stage IN (` + placeholders(len(stages)) + `)`
		for _, stage := range stages {
			args = append(args, stage)
		}
	}
	query += ` ORDER BY day DESC, id DESC`
	rows, err := d.memDB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []ZEvent
	for rows.Next() {
		var event ZEvent
		var created, activateAt, chainOpen, chainApplied int64
		if err := rows.Scan(&event.ID, &event.Day, &event.Title, &event.Kind, &event.Stage,
			&event.Status, &event.Weight, &event.Detail, &activateAt, &event.ChainID,
			&event.ChainStep, &event.ChainFrom, &chainOpen, &event.ChainHint, &event.ExpiresDay,
			&chainApplied, &created); err != nil {
			return nil, err
		}
		event.ChainOpen = chainOpen == 1
		event.ChainApplied = chainApplied == 1
		event.Created = fromUnix(created)
		event.ActivateAt = fromUnix(activateAt)
		events = append(events, event)
	}
	return events, rows.Err()
}

func (d *DB) SetZEventStatus(id int64, status string) error {
	_, err := d.memDB().Exec(`UPDATE z_event_pool SET status=? WHERE id=?`, status, id)
	return err
}

func (d *DB) AppendInnerMonologue(accountID int64, userID, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if utf8Len := len([]rune(text)); utf8Len > 2000 {
		text = string([]rune(text)[:2000])
	}
	_, err := d.memDB().Exec(`INSERT INTO inner_monologue(account_id, user_id, text, created_at)
		VALUES(?, ?, ?, ?)`, accountID, userID, text, time.Now().Unix())
	return err
}

type MemoryTraits struct {
	EmotionTag        string
	RetoldText        string
	DistortionVersion int
}

func (d *DB) GetMemoryTraits(accountID int64, userID string) (map[int64]MemoryTraits, error) {
	rows, err := d.memDB().Query(`SELECT memory_id, emotion_tag, retold_text, distortion_version
		FROM memory_traits WHERE account_id=? AND user_id=?`, accountID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]MemoryTraits)
	for rows.Next() {
		var id int64
		var traits MemoryTraits
		if err := rows.Scan(&id, &traits.EmotionTag, &traits.RetoldText, &traits.DistortionVersion); err != nil {
			return nil, err
		}
		out[id] = traits
	}
	return out, rows.Err()
}

func (d *DB) SetMemoryTrait(accountID int64, userID string, memoryID int64, traits MemoryTraits) error {
	_, err := d.memDB().Exec(`INSERT INTO memory_traits(memory_id, account_id, user_id, emotion_tag, retold_text, distortion_version, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(memory_id) DO UPDATE SET emotion_tag=excluded.emotion_tag,
			retold_text=excluded.retold_text, distortion_version=excluded.distortion_version,
			updated_at=excluded.updated_at`,
		memoryID, accountID, userID, traits.EmotionTag, traits.RetoldText, traits.DistortionVersion, time.Now().Unix())
	return err
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// SecretUnlockAt returns the last time a secret was unlocked for this user.
func (d *DB) SecretUnlockAt(accountID int64, userID string) time.Time {
	var updated int64
	_ = d.memDB().QueryRow(`SELECT updated_at FROM oxyz_job_state
		WHERE account_id=? AND user_id=? AND kind='secret_unlock' AND period_key='last'`,
		accountID, userID).Scan(&updated)
	return fromUnix(updated)
}

// CountOXYZJobsSince counts job rows of one kind updated at or after the cutoff.
func (d *DB) CountOXYZJobsSince(accountID int64, userID, kind string, since time.Time) (int, error) {
	var count int
	err := d.memDB().QueryRow(`SELECT COUNT(*) FROM oxyz_job_state
		WHERE account_id=? AND user_id=? AND kind=? AND updated_at>=?`,
		accountID, userID, kind, since.Unix()).Scan(&count)
	return count, err
}

func (d *DB) OXYZJobDone(accountID int64, userID, kind, periodKey string) bool {
	var status string
	err := d.memDB().QueryRow(`SELECT status FROM oxyz_job_state
		WHERE account_id=? AND user_id=? AND kind=? AND period_key=?`,
		accountID, userID, kind, periodKey).Scan(&status)
	return err == nil && (status == "done" || status == "skipped")
}

// GetOXYZJobStatus returns the stored status for a job key, or "" if absent.
func (d *DB) GetOXYZJobStatus(accountID int64, userID, kind, periodKey string) string {
	var status string
	if err := d.memDB().QueryRow(`SELECT status FROM oxyz_job_state
		WHERE account_id=? AND user_id=? AND kind=? AND period_key=?`,
		accountID, userID, kind, periodKey).Scan(&status); err != nil {
		return ""
	}
	return status
}

func (d *DB) MarkOXYZJob(accountID int64, userID, kind, periodKey, status string) error {
	return d.MarkOXYZJobAt(accountID, userID, kind, periodKey, status, time.Now())
}

func (d *DB) MarkOXYZJobAt(accountID int64, userID, kind, periodKey, status string, at time.Time) error {
	_, err := d.memDB().Exec(`INSERT INTO oxyz_job_state(account_id, user_id, kind, period_key, status, updated_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id, kind, period_key) DO UPDATE SET status=excluded.status, updated_at=excluded.updated_at`,
		accountID, userID, kind, periodKey, status, at.Unix())
	return err
}

// TryMarkOXYZJobAt claims a job key exactly once. It returns false when the
// key already exists, so callers can use it as an atomic per-period throttle.
func (d *DB) TryMarkOXYZJobAt(accountID int64, userID, kind, periodKey, status string, at time.Time) (bool, error) {
	result, err := d.memDB().Exec(`INSERT OR IGNORE INTO oxyz_job_state(account_id, user_id, kind, period_key, status, updated_at)
		VALUES(?, ?, ?, ?, ?, ?)`,
		accountID, userID, kind, periodKey, status, at.Unix())
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

// RunClaimedOXYZJobAt is the single "claim → do work → mark done" entry for
// side-effectful daily jobs. A failed side effect clears the pending claim so
// the same day stays retryable; only success leaves status=done.
func (d *DB) RunClaimedOXYZJobAt(accountID int64, userID, kind, periodKey string, at time.Time, run func() error) (bool, error) {
	claimed, err := d.TryMarkOXYZJobAt(accountID, userID, kind, periodKey, "pending", at)
	if err != nil || !claimed {
		return false, err
	}
	if err := run(); err != nil {
		if clearErr := d.clearPendingOXYZJob(accountID, userID, kind, periodKey); clearErr != nil {
			return true, fmt.Errorf("%w（清理占位失败：%v）", err, clearErr)
		}
		return true, err
	}
	if err := d.MarkOXYZJobAt(accountID, userID, kind, periodKey, "done", at); err != nil {
		_ = d.clearPendingOXYZJob(accountID, userID, kind, periodKey)
		return true, err
	}
	return true, nil
}

func (d *DB) clearPendingOXYZJob(accountID int64, userID, kind, periodKey string) error {
	_, err := d.memDB().Exec(`DELETE FROM oxyz_job_state
		WHERE account_id=? AND user_id=? AND kind=? AND period_key=? AND status='pending'`,
		accountID, userID, kind, periodKey)
	return err
}

func (d *DB) LastProactiveAt(accountID int64, userID string) time.Time {
	var sent int64
	_ = d.memDB().QueryRow(`SELECT last_sent_at FROM oxyz_proactive_state WHERE account_id=? AND user_id=?`,
		accountID, userID).Scan(&sent)
	return fromUnix(sent)
}

func (d *DB) MarkProactiveSent(accountID int64, userID string, at time.Time) error {
	_, err := d.memDB().Exec(`INSERT INTO oxyz_proactive_state(account_id, user_id, last_sent_at)
		VALUES(?, ?, ?) ON CONFLICT(account_id, user_id) DO UPDATE SET last_sent_at=excluded.last_sent_at`,
		accountID, userID, at.Unix())
	return err
}

func (d *DB) SetMemoryEmotionTag(accountID int64, userID string, memoryID int64, tag string) error {
	_, err := d.memDB().Exec(`INSERT INTO memory_traits(memory_id, account_id, user_id, emotion_tag, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(memory_id) DO UPDATE SET emotion_tag=excluded.emotion_tag, updated_at=excluded.updated_at`,
		memoryID, accountID, userID, tag, time.Now().Unix())
	return err
}

type ProactiveState struct {
	LastSent   time.Time
	Day        string
	Cap        int
	Count      int
	MuteReason string
	MuteAt     time.Time
	MutedUntil time.Time // legacy persisted quiet interval
}

func (d *DB) GetProactiveState(accountID int64, userID string) (ProactiveState, bool, error) {
	var state ProactiveState
	var sent int64
	var muteAt, mutedUntil int64
	err := d.memDB().QueryRow(`SELECT last_sent_at, day, day_cap, day_count, mute_reason, mute_at, muted_until
		FROM oxyz_proactive_state WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&sent, &state.Day, &state.Cap, &state.Count, &state.MuteReason, &muteAt, &mutedUntil)
	if err == sql.ErrNoRows {
		return ProactiveState{}, false, nil
	}
	if err != nil {
		return ProactiveState{}, false, err
	}
	state.LastSent = fromUnix(sent)
	state.MuteAt = fromUnix(muteAt)
	state.MutedUntil = fromUnix(mutedUntil)
	return state, true, nil
}

func (d *DB) SaveProactiveState(accountID int64, userID string, state ProactiveState) error {
	_, err := d.memDB().Exec(`INSERT INTO oxyz_proactive_state(account_id, user_id, last_sent_at, day, day_cap, day_count, mute_reason, mute_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET last_sent_at=excluded.last_sent_at,
			day=excluded.day, day_cap=excluded.day_cap, day_count=excluded.day_count,
			mute_reason=excluded.mute_reason, mute_at=excluded.mute_at`,
		accountID, userID, unixTime(state.LastSent), state.Day, state.Cap, state.Count,
		state.MuteReason, unixTime(state.MuteAt))
	return err
}

// SetProactiveBoundary updates only user preferences, never the send budget.
func (d *DB) SetProactiveBoundary(accountID int64, userID, reason, day string, at time.Time, cap int) error {
	if reason == "" {
		_, err := d.memDB().Exec(`UPDATE oxyz_proactive_state SET mute_reason='', mute_at=0, muted_until=0 WHERE account_id=? AND user_id=?`, accountID, userID)
		return err
	}
	_, err := d.memDB().Exec(`INSERT INTO oxyz_proactive_state(account_id,user_id,day,day_cap,mute_reason,mute_at)
		VALUES(?,?,?,?,?,?) ON CONFLICT(account_id,user_id) DO UPDATE SET
		mute_reason=excluded.mute_reason,mute_at=excluded.mute_at`, accountID, userID, day, cap, reason, unixTime(at))
	return err
}

// ReserveProactiveAttempt accounts for the attempt before an unsolicited
// send. The historical last_sent_at column is a conservative cooldown marker;
// actual acknowledged sends are accounted for separately. Never overwrite
// mute columns or claim an attempt while any explicit boundary is active.
func (d *DB) ReserveProactiveAttempt(accountID int64, userID, day string, now time.Time, defaultCap int, minInterval time.Duration) (bool, error) {
	if defaultCap <= 0 {
		return false, nil
	}
	result, err := d.memDB().Exec(`INSERT INTO oxyz_proactive_state(account_id,user_id,last_sent_at,day,day_cap,day_count)
		VALUES(?,?,?,?,?,1) ON CONFLICT(account_id,user_id) DO UPDATE SET
		last_sent_at=excluded.last_sent_at,
		day_count=CASE WHEN oxyz_proactive_state.day=excluded.day THEN oxyz_proactive_state.day_count+1 ELSE 1 END,
		day_cap=CASE WHEN oxyz_proactive_state.day=excluded.day THEN oxyz_proactive_state.day_cap ELSE excluded.day_cap END,
		day=excluded.day
		WHERE oxyz_proactive_state.mute_reason='' AND oxyz_proactive_state.mute_at=0
		AND oxyz_proactive_state.muted_until<=?
		AND oxyz_proactive_state.last_sent_at<=?
		AND (oxyz_proactive_state.day<>excluded.day OR oxyz_proactive_state.day_count<oxyz_proactive_state.day_cap)`,
		accountID, userID, unixTime(now), day, defaultCap, unixTime(now), unixTime(now.Add(-minInterval)))
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

type OpenEventChain struct {
	ID         string
	Step       int
	Title      string
	Kind       string
	Hint       string
	ExpiresDay string
}

func (d *DB) ListLifeEventFactsBetween(accountID int64, userID, startDay, endDay string) ([]ZEvent, error) {
	rows, err := d.memDB().Query(`SELECT id, day, title, kind, stage, status, weight, detail, activate_at,
		chain_id, chain_step, chain_from, chain_open, chain_hint, expires_day, chain_applied, created_at
		FROM z_event_pool WHERE account_id=? AND user_id=? AND status IN ('active','done') AND stage='trigger'
		AND day>=? AND day<? ORDER BY day, id`, accountID, userID, startDay, endDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []ZEvent
	for rows.Next() {
		var event ZEvent
		var created, activateAt, chainOpen, chainApplied int64
		if err := rows.Scan(&event.ID, &event.Day, &event.Title, &event.Kind, &event.Stage,
			&event.Status, &event.Weight, &event.Detail, &activateAt, &event.ChainID,
			&event.ChainStep, &event.ChainFrom, &chainOpen, &event.ChainHint, &event.ExpiresDay,
			&chainApplied, &created); err != nil {
			return nil, err
		}
		event.ChainOpen = chainOpen == 1
		event.ChainApplied = chainApplied == 1
		event.Created = fromUnix(created)
		event.ActivateAt = fromUnix(activateAt)
		events = append(events, event)
	}
	return events, rows.Err()
}

func (d *DB) ListOpenEventChains(accountID int64, userID, today string, now time.Time) ([]OpenEventChain, error) {
	rows, err := d.memDB().Query(`SELECT chain_id, chain_step, title, kind, chain_hint, expires_day
		FROM z_event_pool WHERE account_id=? AND user_id=? AND chain_id<>'' AND chain_open=1
		AND expires_day>=? AND (activate_at<=0 OR activate_at<=?) ORDER BY id DESC`,
		accountID, userID, today, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var chains []OpenEventChain
	for rows.Next() {
		var chain OpenEventChain
		if err := rows.Scan(&chain.ID, &chain.Step, &chain.Title, &chain.Kind, &chain.Hint, &chain.ExpiresDay); err != nil {
			return nil, err
		}
		if seen[chain.ID] {
			continue
		}
		seen[chain.ID] = true
		chains = append(chains, chain)
	}
	return chains, rows.Err()
}

// CloseEventChain 由 P1-4 的用户信号层调用；只关闭该账号/用户下的开放链。
func (d *DB) CloseEventChain(accountID int64, userID, chainID string) error {
	if chainID == "" {
		return nil
	}
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE z_event_pool SET chain_open=0
		WHERE account_id=? AND user_id=? AND chain_id=? AND chain_open=1`, accountID, userID, chainID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE z_event_pool SET status='done'
		WHERE account_id=? AND user_id=? AND chain_id=? AND status='active'`, accountID, userID, chainID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE z_event_pool SET status='cancelled'
		WHERE account_id=? AND user_id=? AND chain_id=? AND status='pending'`, accountID, userID, chainID); err != nil {
		return err
	}
	return tx.Commit()
}

// SignalHighlight 是 heal/close/hurt 的原始事实，只供夜间模型提取记忆，
// 不直接写入 memory_entries，也不携带任何结论。
type SignalHighlight struct {
	ID        int64
	ChainID   string
	Signal    string
	UserText  string
	CreatedAt time.Time
}

type ImpulseState struct {
	Valence float64
	Energy  int
}

// GetActiveImpulse 返回尚未过期的短期心情/体力偏移；过期行视为 0，无需清理。
func (d *DB) GetActiveImpulse(accountID int64, userID string, now time.Time) (ImpulseState, bool, error) {
	var state ImpulseState
	err := d.memDB().QueryRow(`SELECT valence, energy FROM y_impulse_state
		WHERE account_id=? AND user_id=? AND until>?`, accountID, userID, now.Unix()).Scan(&state.Valence, &state.Energy)
	if err == sql.ErrNoRows {
		return ImpulseState{}, false, nil
	}
	if err != nil {
		return ImpulseState{}, false, err
	}
	return state, true, nil
}

func upsertImpulseTx(tx *sql.Tx, accountID int64, userID string, valence float64, energy int, until, now time.Time, reason string) error {
	_, err := tx.Exec(`INSERT INTO y_impulse_state(account_id, user_id, valence, energy, until, reason, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET valence=excluded.valence, energy=excluded.energy,
			until=excluded.until, reason=excluded.reason, updated_at=excluded.updated_at`,
		accountID, userID, valence, energy, until.Unix(), reason, now.Unix())
	return err
}

func insertSignalHighlightTx(tx *sql.Tx, accountID int64, userID, chainID, signal, userText string, now time.Time) error {
	_, err := tx.Exec(`INSERT INTO signal_highlights(account_id, user_id, chain_id, signal, user_text, created_at, consumed)
		VALUES(?, ?, ?, ?, ?, ?, 0)`, accountID, userID, chainID, signal, truncateStoreRunes(userText, 200), now.Unix())
	return err
}

func truncateStoreRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// CloseEventChainWithSignal closes an open chain, applies the one-time positive
// state feedback, writes the 90-minute impulse and records the highlight in
// one transaction. A repeated heal cannot stack because the chain can close
// only once. unlockSecret lowers one secret private fact to familiar, still
// subject to the ordinary relation-stage gate.
func (d *DB) CloseEventChainWithSignal(accountID int64, userID, chainID, signal, userText string, impulse float64, impulseEnergy int, until, now time.Time, unlockSecret bool) (bool, error) {
	if chainID == "" {
		return false, nil
	}
	tx, err := d.memDB().Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE z_event_pool SET chain_open=0
		WHERE account_id=? AND user_id=? AND chain_id=? AND chain_open=1`, accountID, userID, chainID)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE z_event_pool SET status='done'
		WHERE account_id=? AND user_id=? AND chain_id=? AND status='active'`, accountID, userID, chainID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE z_event_pool SET status='cancelled'
		WHERE account_id=? AND user_id=? AND chain_id=? AND status='pending'`, accountID, userID, chainID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE z_world_state SET physical_energy = MIN(100, physical_energy + 10)
		WHERE account_id=? AND user_id=?`, accountID, userID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE y_psyche_state SET valence = MIN(1.0, MAX(-1.0, valence + 0.05)), last_update=?
		WHERE account_id=? AND user_id=?`, now.Unix(), accountID, userID); err != nil {
		return false, err
	}
	if err := upsertImpulseTx(tx, accountID, userID, impulse, impulseEnergy, until, now, signal); err != nil {
		return false, err
	}
	if err := insertSignalHighlightTx(tx, accountID, userID, chainID, signal, userText, now); err != nil {
		return false, err
	}
	if unlockSecret {
		res, err := tx.Exec(`UPDATE life_private_facts SET visibility='familiar'
			WHERE id = (SELECT id FROM life_private_facts
				WHERE account_id=? AND user_id=? AND visibility='secret' ORDER BY id LIMIT 1)
			AND account_id=? AND user_id=?`, accountID, userID, accountID, userID)
		if err != nil {
			return false, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			if _, err := tx.Exec(`INSERT INTO oxyz_job_state(account_id, user_id, kind, period_key, status, updated_at)
				VALUES(?, ?, 'secret_unlock', 'last', 'done', ?)
				ON CONFLICT(account_id, user_id, kind, period_key) DO UPDATE SET
					status=excluded.status, updated_at=excluded.updated_at`,
				accountID, userID, now.Unix()); err != nil {
				return false, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyChainHurtSignal applies the negative valence feedback, impulse and
// highlight atomically. jobKey is the 30-minute cooldown bucket; the marker is
// inserted in the same transaction so a failed write cannot consume it.
func (d *DB) ApplyChainHurtSignal(accountID int64, userID, chainID, signal, userText, jobKey string, impulse float64, until, now time.Time) (applied bool, cooldown bool, err error) {
	if chainID == "" {
		return false, false, nil
	}
	tx, err := d.memDB().Begin()
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()
	if jobKey != "" {
		res, err := tx.Exec(`INSERT OR IGNORE INTO oxyz_job_state(account_id, user_id, kind, period_key, status, updated_at)
			VALUES(?, ?, 'chain_hurt', ?, 'done', ?)`, accountID, userID, jobKey, now.Unix())
		if err != nil {
			return false, false, err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return false, true, nil
		}
	}
	res, err := tx.Exec(`UPDATE y_psyche_state
		SET valence = MIN(1.0, MAX(-1.0, valence - 0.1)), last_update=?
		WHERE account_id=? AND user_id=?`, now.Unix(), accountID, userID)
	if err != nil {
		return false, false, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return false, false, nil
	}
	if err := upsertImpulseTx(tx, accountID, userID, impulse, 0, until, now, signal); err != nil {
		return false, false, err
	}
	if err := insertSignalHighlightTx(tx, accountID, userID, chainID, signal, userText, now); err != nil {
		return false, false, err
	}
	if err := tx.Commit(); err != nil {
		return false, false, err
	}
	return true, false, nil
}

// ApplyBaselineSignal records a comfort/hurt signal when no event chain exists.
// It only writes the short-lived impulse and a highlight; base Y is untouched.
func (d *DB) ApplyBaselineSignal(accountID int64, userID, signal, userText string, impulse float64, impulseEnergy int, until, now time.Time) (bool, error) {
	tx, err := d.memDB().Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := upsertImpulseTx(tx, accountID, userID, impulse, impulseEnergy, until, now, signal); err != nil {
		return false, err
	}
	if err := insertSignalHighlightTx(tx, accountID, userID, "", signal, userText, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (d *DB) ListPendingSignalHighlights(accountID int64, userID string, limit int) ([]SignalHighlight, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := d.memDB().Query(`SELECT id, chain_id, signal, user_text, created_at
		FROM signal_highlights WHERE account_id=? AND user_id=? AND consumed=0
		ORDER BY id LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SignalHighlight
	for rows.Next() {
		var item SignalHighlight
		var created int64
		if err := rows.Scan(&item.ID, &item.ChainID, &item.Signal, &item.UserText, &created); err != nil {
			return nil, err
		}
		item.CreatedAt = fromUnix(created)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (d *DB) MarkSignalHighlightsConsumed(accountID int64, userID string, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	args := make([]any, 0, len(ids)+2)
	args = append(args, accountID, userID)
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := d.memDB().Exec(`UPDATE signal_highlights SET consumed=1
		WHERE account_id=? AND user_id=? AND id IN (`+placeholders(len(ids))+`)`, args...)
	return err
}

// PurgeStaleSignalHighlights removes stale highlights: pending ones after a
// short retention, consumed ones after a longer audit retention.
func (d *DB) PurgeStaleSignalHighlights(accountID int64, userID string, pendingBefore, consumedBefore time.Time) (int64, error) {
	res, err := d.memDB().Exec(`DELETE FROM signal_highlights
		WHERE account_id=? AND user_id=?
		AND ((consumed=0 AND created_at<?) OR (consumed=1 AND created_at<?))`,
		accountID, userID, pendingBefore.Unix(), consumedBefore.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ApplyChainImpact 只在事件第一次激活时扣一次 Z 体力/Y valence；防重复。
func (d *DB) ApplyChainImpact(accountID int64, userID string, eventID int64, energyDelta int, valenceDelta float64, now time.Time) (bool, error) {
	tx, err := d.memDB().Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE z_event_pool SET chain_applied=1
		WHERE id=? AND account_id=? AND user_id=? AND chain_applied=0`, eventID, accountID, userID)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE z_world_state SET physical_energy = MAX(10, physical_energy + ?)
		WHERE account_id=? AND user_id=?`, energyDelta, accountID, userID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE y_psyche_state SET valence = MIN(1.0, MAX(-1.0, valence + ?)), last_update=?
		WHERE account_id=? AND user_id=?`, valenceDelta, now.Unix(), accountID, userID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
