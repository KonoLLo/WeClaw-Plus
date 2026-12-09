package store

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// 人生底座 v1：世界语义、日程块与状态。全部按 account_id + user_id 隔离；
// 只提供事实，不在这里替模型决定表达。

type LifeProfile struct {
	WorldKind     string
	RolesJSON     string
	ResourcesJSON string
	NeedsJSON     string
	CalendarJSON  string
	RoutineHints  string
	WealthState   string
	Payday        int
	IncomeLevel   string
	WealthDay     string
	// HomeJSON 存 {"place":...,"day":...}；ItemsJSON 存 [{"name","from","day"}]。
	// 这两个字段是“她住在哪、家里有什么、身上常用什么”的唯一权威源。
	HomeJSON  string
	ItemsJSON string
	UpdatedAt time.Time
}

func (d *DB) GetLifeProfile(accountID int64, userID string) (LifeProfile, bool, error) {
	var profile LifeProfile
	var updated int64
	err := d.memDB().QueryRow(`SELECT world_kind, roles_json, resources_json, needs_json, calendar_json,
		routine_hints, wealth_state, payday, income_level, wealth_day, home_json, items_json, updated_at
		FROM life_profile WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&profile.WorldKind, &profile.RolesJSON, &profile.ResourcesJSON, &profile.NeedsJSON,
			&profile.CalendarJSON, &profile.RoutineHints, &profile.WealthState, &profile.Payday,
			&profile.IncomeLevel, &profile.WealthDay, &profile.HomeJSON, &profile.ItemsJSON, &updated)
	if err == sql.ErrNoRows {
		return LifeProfile{}, false, nil
	}
	if err != nil {
		return LifeProfile{}, false, err
	}
	profile.UpdatedAt = fromUnix(updated)
	return profile, true, nil
}

func (d *DB) SaveLifeProfile(accountID int64, userID string, profile LifeProfile) error {
	_, err := d.memDB().Exec(`INSERT INTO life_profile(account_id, user_id, world_kind, roles_json,
		resources_json, needs_json, calendar_json, routine_hints, wealth_state, payday, income_level,
		wealth_day, home_json, items_json, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET world_kind=excluded.world_kind,
			roles_json=excluded.roles_json, resources_json=excluded.resources_json,
			needs_json=excluded.needs_json, calendar_json=excluded.calendar_json,
			routine_hints=excluded.routine_hints, wealth_state=excluded.wealth_state,
			payday=excluded.payday, income_level=excluded.income_level,
			wealth_day=excluded.wealth_day, home_json=excluded.home_json,
			items_json=excluded.items_json, updated_at=excluded.updated_at`,
		accountID, userID, profile.WorldKind, profile.RolesJSON, profile.ResourcesJSON, profile.NeedsJSON,
		profile.CalendarJSON, profile.RoutineHints, profile.WealthState, profile.Payday,
		profile.IncomeLevel, profile.WealthDay, profile.HomeJSON, profile.ItemsJSON, time.Now().Unix())
	return err
}

type LifeBlock struct {
	BlockID    int
	StartMin   int
	EndMin     int
	Kind       string
	Need       string
	Title      string
	Location   string
	EnergyCost int
	Visibility string
	MetaJSON   string
}

// ReplaceLifeSchedule replaces one local day's blocks atomically. Empty blocks
// deletes the day (used by tests and by a failed nightly generation fallback).
func (d *DB) ReplaceLifeSchedule(accountID int64, userID, day string, blocks []LifeBlock) error {
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM life_schedule WHERE account_id=? AND user_id=? AND day=?`,
		accountID, userID, day); err != nil {
		return err
	}
	for _, block := range blocks {
		meta := block.MetaJSON
		if meta == "" {
			meta = "{}"
		}
		if _, err := tx.Exec(`INSERT INTO life_schedule(account_id, user_id, day, block_id,
			start_min, end_min, kind, need, title, location, energy_cost, visibility, meta_json)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			accountID, userID, day, block.BlockID, block.StartMin, block.EndMin, block.Kind, block.Need,
			block.Title, block.Location, block.EnergyCost, block.Visibility, meta); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ListLifeSchedule(accountID int64, userID, day string) ([]LifeBlock, error) {
	rows, err := d.memDB().Query(`SELECT block_id, start_min, end_min, kind, need, title, location,
		energy_cost, visibility, meta_json FROM life_schedule
		WHERE account_id=? AND user_id=? AND day=? ORDER BY start_min`, accountID, userID, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var blocks []LifeBlock
	for rows.Next() {
		var block LifeBlock
		if err := rows.Scan(&block.BlockID, &block.StartMin, &block.EndMin, &block.Kind, &block.Need,
			&block.Title, &block.Location, &block.EnergyCost, &block.Visibility, &block.MetaJSON); err != nil {
			return nil, err
		}
		blocks = append(blocks, block)
	}
	return blocks, rows.Err()
}

type LifeState struct {
	SleepDebt         int
	Hydration         int
	Health            int
	Fatigue           int
	CurrentBlockID    int
	CurrentBlockTitle string
	LastTick          time.Time
	LastDramaKind     string
	LastDramaText     string
	LastDramaAt       time.Time
	DramaCooldowns    map[string]time.Time
	Illness           string
	IllnessUntilDay   string
	SleepQuality      string
	LastSleepDay      string
}

func (d *DB) GetLifeState(accountID int64, userID string) (LifeState, bool, error) {
	var state LifeState
	var lastTick, lastDrama int64
	var cooldowns string
	err := d.memDB().QueryRow(`SELECT sleep_debt, hydration, health, fatigue,
		current_block_id, current_block_title, last_tick, last_drama_kind, last_drama_text, last_drama_at,
		drama_cooldowns_json, illness, illness_until_day, sleep_quality, last_sleep_day
		FROM life_state WHERE account_id=? AND user_id=?`, accountID, userID).
		Scan(&state.SleepDebt, &state.Hydration, &state.Health, &state.Fatigue,
			&state.CurrentBlockID, &state.CurrentBlockTitle, &lastTick,
			&state.LastDramaKind, &state.LastDramaText, &lastDrama, &cooldowns,
			&state.Illness, &state.IllnessUntilDay, &state.SleepQuality, &state.LastSleepDay)
	if err == sql.ErrNoRows {
		return LifeState{}, false, nil
	}
	if err != nil {
		return LifeState{}, false, err
	}
	state.LastTick = fromUnix(lastTick)
	state.LastDramaAt = fromUnix(lastDrama)
	if strings.TrimSpace(cooldowns) != "" {
		var raw map[string]int64
		if json.Unmarshal([]byte(cooldowns), &raw) == nil {
			state.DramaCooldowns = make(map[string]time.Time, len(raw))
			for kind, at := range raw {
				state.DramaCooldowns[kind] = fromUnix(at)
			}
		}
	}
	return state, true, nil
}

func (d *DB) SaveLifeState(accountID int64, userID string, state LifeState) error {
	cooldowns := "{}"
	if len(state.DramaCooldowns) > 0 {
		raw := make(map[string]int64, len(state.DramaCooldowns))
		for kind, at := range state.DramaCooldowns {
			raw[kind] = at.Unix()
		}
		if blob, err := json.Marshal(raw); err == nil {
			cooldowns = string(blob)
		}
	}
	_, err := d.memDB().Exec(`INSERT INTO life_state(account_id, user_id, sleep_debt, hydration, health,
		fatigue, current_block_id, current_block_title, last_tick, last_drama_kind, last_drama_text,
		last_drama_at, drama_cooldowns_json, illness, illness_until_day, sleep_quality, last_sleep_day, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET sleep_debt=excluded.sleep_debt,
			hydration=excluded.hydration, health=excluded.health, fatigue=excluded.fatigue,
			current_block_id=excluded.current_block_id, current_block_title=excluded.current_block_title,
			last_tick=excluded.last_tick, last_drama_kind=excluded.last_drama_kind,
			last_drama_text=excluded.last_drama_text, last_drama_at=excluded.last_drama_at,
			drama_cooldowns_json=excluded.drama_cooldowns_json, illness=excluded.illness,
			illness_until_day=excluded.illness_until_day, sleep_quality=excluded.sleep_quality,
			last_sleep_day=excluded.last_sleep_day, updated_at=excluded.updated_at`,
		accountID, userID, state.SleepDebt, state.Hydration, state.Health, state.Fatigue,
		state.CurrentBlockID, state.CurrentBlockTitle, state.LastTick.Unix(), state.LastDramaKind,
		state.LastDramaText, state.LastDramaAt.Unix(), cooldowns, state.Illness,
		state.IllnessUntilDay, state.SleepQuality, state.LastSleepDay, time.Now().Unix())
	return err
}

func (d *DB) DeleteLifeState(accountID int64, userID string) error {
	_, err := d.memDB().Exec(`DELETE FROM life_state WHERE account_id=? AND user_id=?`, accountID, userID)
	return err
}

// ApplyWealthChange 在同一事务里更新 life_profile 与 y_psyche_state，
// 避免“财富已变、情绪没变”的脏状态；Y 不存在时不阻塞财富落库。
func (d *DB) ApplyWealthChange(accountID int64, userID string, profile LifeProfile, valenceDelta float64, now time.Time) error {
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO life_profile(account_id, user_id, world_kind, roles_json,
		resources_json, needs_json, calendar_json, routine_hints, wealth_state, payday, income_level,
		wealth_day, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET world_kind=excluded.world_kind,
			roles_json=excluded.roles_json, resources_json=excluded.resources_json,
			needs_json=excluded.needs_json, calendar_json=excluded.calendar_json,
			routine_hints=excluded.routine_hints, wealth_state=excluded.wealth_state,
			payday=excluded.payday, income_level=excluded.income_level,
			wealth_day=excluded.wealth_day, updated_at=excluded.updated_at`,
		accountID, userID, profile.WorldKind, profile.RolesJSON, profile.ResourcesJSON, profile.NeedsJSON,
		profile.CalendarJSON, profile.RoutineHints, profile.WealthState, profile.Payday,
		profile.IncomeLevel, profile.WealthDay, now.Unix()); err != nil {
		return err
	}
	if valenceDelta != 0 {
		if _, err := tx.Exec(`UPDATE y_psyche_state
			SET valence = MIN(1.0, MAX(-1.0, valence + ?)), last_update = ?
			WHERE account_id=? AND user_id=?`,
			valenceDelta, now.Unix(), accountID, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
