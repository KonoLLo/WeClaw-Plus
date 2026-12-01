package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// OXYZ 四轴状态的持久化。全部落在 memory.db，按 account_id + user_id 隔离；
// 所有写入都是旁路状态，不触碰既有对话/记忆表的语义。

type AgentOrigin struct {
	RawInput        string
	BaseTags        string // JSON {"base":"傲娇","traits":[...]}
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
	_ = tx.QueryRow(`SELECT version FROM agent_origin WHERE account_id=? AND user_id=?`, accountID, userID).Scan(&version)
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
	return tx.Commit()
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

// ListZEventsSince 取 sinceDay（含）之后的事件，用于同类事件冷却判断。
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

func (d *DB) OXYZJobDone(accountID int64, userID, kind, periodKey string) bool {
	var status string
	err := d.memDB().QueryRow(`SELECT status FROM oxyz_job_state
		WHERE account_id=? AND user_id=? AND kind=? AND period_key=?`,
		accountID, userID, kind, periodKey).Scan(&status)
	return err == nil && (status == "done" || status == "skipped")
}

func (d *DB) MarkOXYZJob(accountID int64, userID, kind, periodKey, status string) error {
	_, err := d.memDB().Exec(`INSERT INTO oxyz_job_state(account_id, user_id, kind, period_key, status, updated_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id, kind, period_key) DO UPDATE SET status=excluded.status, updated_at=excluded.updated_at`,
		accountID, userID, kind, periodKey, status, time.Now().Unix())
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
}

func (d *DB) GetProactiveState(accountID int64, userID string) (ProactiveState, bool, error) {
	var state ProactiveState
	var sent int64
	var muteAt int64
	err := d.memDB().QueryRow(`SELECT last_sent_at, day, day_cap, day_count, mute_reason, mute_at
		FROM oxyz_proactive_state WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&sent, &state.Day, &state.Cap, &state.Count, &state.MuteReason, &muteAt)
	if err == sql.ErrNoRows {
		return ProactiveState{}, false, nil
	}
	if err != nil {
		return ProactiveState{}, false, err
	}
	state.LastSent = fromUnix(sent)
	state.MuteAt = fromUnix(muteAt)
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

type OpenEventChain struct {
	ID         string
	Step       int
	Title      string
	Hint       string
	ExpiresDay string
}

func (d *DB) ListOpenEventChains(accountID int64, userID, today string, now time.Time) ([]OpenEventChain, error) {
	rows, err := d.memDB().Query(`SELECT chain_id, chain_step, title, chain_hint, expires_day
		FROM z_event_pool WHERE account_id=? AND user_id=? AND chain_id<>'' AND chain_open=1
		AND expires_day>=? AND (activate_at=0 OR activate_at<=?) ORDER BY id DESC`,
		accountID, userID, today, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var chains []OpenEventChain
	for rows.Next() {
		var chain OpenEventChain
		if err := rows.Scan(&chain.ID, &chain.Step, &chain.Title, &chain.Hint, &chain.ExpiresDay); err != nil {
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
	_, err := d.memDB().Exec(`UPDATE z_event_pool SET chain_open=0
		WHERE account_id=? AND user_id=? AND chain_id=? AND chain_open=1`, accountID, userID, chainID)
	return err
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
