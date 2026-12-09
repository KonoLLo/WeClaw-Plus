package messaging

import (
	"fmt"
	"hash/fnv"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 生活引擎配置的三态来源（批 8）。
//
// ⚠ 批 9 §3 实测的形状缺陷：handler 从没调 SetLifeConfig 时 h.life 是零值
// {Enabled:false}，与「调过但显式关掉」在结构上**同形** ⇒ 「没配」与「配了关掉」
// 无法区分，而 advanceLife 的 `!h.lifeSettings().Enabled` 短路会让生活行恒空，测试却不报警。
//
// 修法：加 Source 字段。**不拿 Enabled 的零值当「没配」**。
const (
	lifeSourceUnset   = "unset"   // 从未调过 SetLifeConfig（零值 handler）
	lifeSourceConfig  = "config"  // 由全局 config.LifeConfig 注入（legacy 路径）
	lifeSourceAccount = "account" // 由账号路径注入（cmd/deps.go applyDeps）
)

type lifeSettings struct {
	Enabled           bool
	Economy           bool
	MaxScheduleBlocks int
	// Source 记录这份配置从哪来；零值（空串）经 sourceLabel() 归一为 lifeSourceUnset。
	// ⚠ 不用它做门控——门控仍只看 Enabled，避免把「可观测性」变成「行为变更」。
	Source string
}

// sourceLabel 把零值/未知来源归一成可打印的标签（供日志与测试断言）。
func (s lifeSettings) sourceLabel() string {
	switch s.Source {
	case lifeSourceConfig, lifeSourceAccount:
		return s.Source
	default:
		return lifeSourceUnset
	}
}

// SetLifeConfig 保持原签名与原语义（全局 config 来源），供 legacy 路径使用。
func (h *Handler) SetLifeConfig(cfg config.LifeConfig) {
	h.SetLifeConfigFrom(cfg, lifeSourceConfig)
}

// SetLifeConfigFrom 注入配置并记录来源。source 只用于可观测性，不参与门控。
func (h *Handler) SetLifeConfigFrom(cfg config.LifeConfig, source string) {
	settings := lifeSettings{Enabled: true, Economy: true, MaxScheduleBlocks: 16, Source: source}
	if cfg.Enabled != nil {
		settings.Enabled = *cfg.Enabled
	}
	settings.Economy = cfg.EconomyEnabled()
	if cfg.MaxScheduleBlock > 0 {
		settings.MaxScheduleBlocks = cfg.MaxScheduleBlock
	}
	h.mu.Lock()
	h.life = settings
	h.mu.Unlock()
	// 来源可从日志读出来（批 8 要求：三态可区分且可打印）。
	// 批 8 补件一：日志的四个值**必须走 LifeConfigSource()**（真生产读者）——
	// 补件前这里直接用局部 settings，而 LifeConfigSource 只有测试在调
	// ⇒ 改坏它日志照样正确（测零件不等于测装配）。
	src, enabled, economy, blocks := h.LifeConfigSource()
	log.Printf("[life] config applied: source=%s enabled=%v economy=%v max_schedule_blocks=%d",
		src, enabled, economy, blocks)
}

// LifeConfigSource 返回当前生活引擎配置的来源标签与生效值（可打印，供测试与 dump 断言）。
func (h *Handler) LifeConfigSource() (source string, enabled, economy bool, maxScheduleBlocks int) {
	s := h.lifeSettings()
	return s.sourceLabel(), s.Enabled, s.Economy, s.MaxScheduleBlocks
}

func (h *Handler) lifeSettings() lifeSettings {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.life
}

type lifeSnapshot struct {
	Block     store.LifeBlock
	HaveBlock bool
	Drama     lifeDrama
	Profile   store.LifeProfile
	State     store.LifeState
}

type lifeDrama struct {
	Kind  string
	Text  string
	Score int
}

const (
	lifeOfflineReset   = 12 * time.Hour
	lifeRebuildAfter   = 24 * time.Hour
	lifeDramaCooldown  = 6 * time.Hour
	lifeDramaTextLimit = 24 * time.Hour
	lifeDramaMaxRunes  = 80
)

// advanceLife 在消息到达时把生活状态推进到 now；离线不惩罚，查不到日程就
// 用 routine_hints/自由活动兜底，任何错误都退回“没有生活事实”，不阻塞聊天。
func (h *Handler) advanceLife(accountID int64, userID string, now time.Time, suppressNegative bool) lifeSnapshot {
	if h == nil || h.usage == nil || !h.lifeSettings().Enabled {
		return lifeSnapshot{}
	}
	lock := lifeLock(accountID, userID)
	lock.Lock()
	defer lock.Unlock()
	now = now.In(h.timeLocation())
	profile, ok, err := h.usage.GetLifeProfile(accountID, userID)
	if err != nil || !ok || strings.TrimSpace(profile.WorldKind) == "" {
		return lifeSnapshot{}
	}
	profile = h.advanceWealth(accountID, userID, profile, now)
	state, hasState, err := h.usage.GetLifeState(accountID, userID)
	if err != nil {
		return lifeSnapshot{}
	}
	if !hasState {
		state = store.LifeState{Hydration: 80, Health: 100, Fatigue: 20, LastTick: now}
	}
	day := now.Format("2006-01-02")
	if state.Illness != "" && state.Illness != "none" && state.IllnessUntilDay != "" {
		if until, err := time.ParseInLocation("2006-01-02", state.IllnessUntilDay, now.Location()); err == nil && now.After(until.AddDate(0, 0, 1)) {
			state.Illness = "none"
			state.IllnessUntilDay = ""
		}
	}
	blocks, err := h.usage.ListLifeSchedule(accountID, userID, day)
	if err != nil {
		return lifeSnapshot{Profile: profile, State: state}
	}
	blocks = ensureLifeEveningCoverage(blocks, fmt.Sprintf("%d:%s:%s", accountID, userID, day), profile)
	var prevBlocks []store.LifeBlock
	if !state.LastTick.IsZero() {
		lastDay := state.LastTick.Format("2006-01-02")
		if lastDay != day {
			prevBlocks, _ = h.usage.ListLifeSchedule(accountID, userID, lastDay)
		}
	}
	block, haveBlock := pickLifeBlock(blocks, minutesOfDay(now))
	if !haveBlock {
		fallback := ""
		if zState, ok, _ := h.usage.GetZState(accountID, userID); ok {
			fallback = strings.TrimSpace(zState.CurrentActivity)
		}
		if fallback == "" {
			block = fallbackLifeBlock(profile)
		} else {
			block = store.LifeBlock{Title: truncateRunes(fallback, 20), StartMin: 0, EndMin: 24 * 60}
		}
		haveBlock = strings.TrimSpace(block.Title) != ""
	}

	gap := now.Sub(state.LastTick)
	if state.LastTick.IsZero() || gap < 0 {
		gap = 0
	}
	switch {
	case gap > lifeRebuildAfter || gap > lifeOfflineReset:
		// 离线默认她按时吃饭睡觉：不累积睡债，不把角色变成废人。
		state.SleepDebt = 0
		state.Hydration = 80
		state.Health = 100
		state.Fatigue = 20
	case gap > 0:
		hours := gap.Hours()
		state.Fatigue = clampLife(state.Fatigue+int(hours*1.5), 0, 100)
		state.Hydration = clampLife(state.Hydration-int(hours*2), 20, 100)
		state.Fatigue = clampLife(state.Fatigue+missedLifeCost(prevBlocks, blocks, state.LastTick, now), 0, 100)
		if now.Hour() >= 0 && now.Hour() < 6 {
			state.SleepDebt = clampLife(state.SleepDebt+1, 0, 100)
		}
	}
	state.LastTick = now
	if haveBlock {
		state.CurrentBlockID = block.BlockID
		state.CurrentBlockTitle = block.Title
	}
	social := h.lifeSocialView(accountID, userID, now)
	drama := h.lifePickDrama(accountID, userID, profile, state, block, haveBlock, social, now, suppressNegative)
	if drama.Score > 10 {
		if state.DramaCooldowns == nil {
			state.DramaCooldowns = make(map[string]time.Time)
		}
		state.DramaCooldowns[drama.Kind] = now
		state.LastDramaKind = drama.Kind
		state.LastDramaText = drama.Text
		state.LastDramaAt = now
	}
	_ = h.usage.SaveLifeState(accountID, userID, state)
	h.applyLifeToPsyche(accountID, userID, state, now)
	return lifeSnapshot{Block: block, HaveBlock: haveBlock, Drama: drama, Profile: profile, State: state}
}

// 身体事实只向下轻微影响 Y：疲劳极高时压心理能量，健康极差时给一个防御事实；
// 不覆盖 O 的人设，也不会在状态恢复后自动拉回。
func (h *Handler) applyLifeToPsyche(accountID int64, userID string, life store.LifeState, now time.Time) {
	yState, ok, err := h.usage.GetYState(accountID, userID)
	if err != nil || !ok {
		return
	}
	changed := false
	if life.Fatigue >= 80 && yState.Energy > 20 {
		yState.Energy = 20
		changed = true
	}
	if life.Health <= 20 && strings.TrimSpace(yState.ActiveDefense) == "" {
		yState.ActiveDefense = "回避"
		changed = true
	}
	if changed {
		yState.LastUpdate = now
		_ = h.usage.SaveYState(accountID, userID, yState)
	}
}

// advanceWealth 每天最多结算一次：发薪日升一档（最多 comfortable），
// 月底降一档；没有账本、没有负余额。
func (h *Handler) advanceWealth(accountID int64, userID string, profile store.LifeProfile, now time.Time) store.LifeProfile {
	now = now.In(h.timeLocation())
	day := now.Format("2006-01-02")
	if profile.WealthDay == day {
		return profile
	}
	profile.Payday = normalizePayday(profile.Payday)
	if profile.IncomeLevel == "" {
		profile.IncomeLevel = "medium"
	}
	before := profile.WealthState
	if before == "" {
		before = "comfortable"
	}
	next := before
	actualPayday, shortMonthFallback := paydayStatus(now, profile.Payday)
	monthEnd := isMonthEnd(now)
	switch {
	case shortMonthFallback && monthEnd:
		// 31 号发薪落到短月最后一天：工资进来又付月底账单，净变化 0。
	case actualPayday:
		// 用户明确设定的发薪日优先；即使恰好是月底，也先领工资。
		next = wealthUp(next, profile.IncomeLevel)
	case monthEnd:
		next = wealthDown(next)
	}
	updated := profile
	updated.WealthState = next
	updated.WealthDay = day
	if err := h.usage.ApplyWealthChange(accountID, userID, updated, wealthValenceDelta(before, next), now); err != nil {
		log.Printf("[life] wealth change failed for %s: %v", userID, err)
		return profile
	}
	return updated
}

func wealthValenceDelta(before, after string) float64 {
	switch after {
	case "broke":
		if before != "broke" {
			return -0.15
		}
	case "tight":
		if before == "broke" {
			return 0.05
		}
		if before != "tight" {
			return -0.05
		}
	case "rich":
		if before != "rich" {
			return 0.10
		}
	}
	return 0
}

func wealthUp(state, incomeLevel string) string {
	switch state {
	case "broke":
		return "tight"
	case "tight":
		return "comfortable"
	case "comfortable":
		if incomeLevel == "high" {
			return "rich"
		}
		return state
	default:
		return state
	}
}

func wealthDown(state string) string {
	switch state {
	case "rich":
		return "comfortable"
	case "comfortable":
		return "tight"
	case "tight":
		return "broke"
	default:
		return state
	}
}

func isMonthEnd(now time.Time) bool {
	return now.AddDate(0, 0, 1).Month() != now.Month()
}

func normalizePayday(payday int) int {
	if payday < 1 || payday > 31 {
		return 15
	}
	return payday
}

func daysInMonth(now time.Time) int {
	return time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, now.Location()).Day()
}

// paydayToday 处理 31 号发薪遇到 30 天月份：短月自动落到该月最后一天。
func paydayStatus(now time.Time, payday int) (actual, shortMonthFallback bool) {
	if payday <= 0 {
		return false, false
	}
	if now.Day() == payday {
		return true, false
	}
	last := daysInMonth(now)
	if payday > last && now.Day() == last {
		return false, true
	}
	return false, false
}

const lifeLockShards = 256

var lifeLocks [lifeLockShards]sync.Mutex

// 固定分片锁：不随用户数增长；key 含 accountID+userID，避免跨账号串行。
func lifeLock(accountID int64, userID string) *sync.Mutex {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(fmt.Sprintf("%d:%s", accountID, userID)))
	return &lifeLocks[hash.Sum32()%lifeLockShards]
}

type lifeSocialView struct {
	Obligation  string
	Secret      bool
	PrivateText string
}

func (h *Handler) lifeSocialView(accountID int64, userID string, now time.Time) lifeSocialView {
	var view lifeSocialView
	level := 0
	if relation, ok, _ := h.usage.GetRelationState(accountID, userID); ok {
		level = relationStageLevel(relation.Stage)
	}
	if level >= 2 {
		if ties, err := h.usage.ListLifeSocialTies(accountID, userID); err == nil {
			for _, tie := range ties {
				if strings.TrimSpace(tie.Obligation) != "" && lifeVisibilityAllowed(tie.Visibility, level) &&
					lifeObligationWithin(tie.ObligationAt, now) {
					view.Obligation = truncateRunes(strings.TrimSpace(tie.Obligation), 40)
					break
				}
			}
		}
	}
	if facts, err := h.usage.ListLifePrivateFacts(accountID, userID); err == nil {
		for _, fact := range facts {
			switch fact.Visibility {
			case "secret":
				if level >= 2 {
					view.Secret = true
				}
			default:
				if view.PrivateText == "" && lifeVisibilityAllowed(fact.Visibility, level) {
					view.PrivateText = truncateRunes(strings.TrimSpace(fact.Text), 40)
				}
			}
		}
	}
	return view
}

func relationStageLevel(stage string) int {
	switch stage {
	case "羁绊":
		return 4
	case "知己":
		return 3
	case "熟络":
		return 2
	case "认识":
		return 1
	default:
		return 0
	}
}

func lifeObligationWithin(at, now time.Time) bool {
	if at.IsZero() {
		return false
	}
	delta := now.Sub(at)
	return delta <= 12*time.Hour && delta >= -12*time.Hour
}

func lifeVisibilityAllowed(visibility string, level int) bool {
	switch visibility {
	case "public", "":
		return true
	case "familiar":
		return level >= 2
	case "close":
		return level >= 3
	default:
		return false
	}
}

func lifeHolidayScore(profile store.LifeProfile, state store.LifeState, social lifeSocialView, holiday string) int {
	score := 22
	if profile.WealthState == "broke" {
		score = 45
	} else if state.Fatigue >= 80 {
		score = 35
	}
	if social.Obligation != "" && strings.Contains(social.Obligation, holiday) && score < 40 {
		score = 40
	}
	return score
}

func lifeDramaCooldownFor(kind string) time.Duration {
	switch kind {
	case "secret", "holiday":
		return 24 * time.Hour
	case "social":
		return 12 * time.Hour
	default:
		return lifeDramaCooldown
	}
}

func (h *Handler) lifePickDrama(accountID int64, userID string, profile store.LifeProfile, state store.LifeState, block store.LifeBlock, haveBlock bool, social lifeSocialView, now time.Time, suppressNegative bool) lifeDrama {
	base := "自由活动"
	if haveBlock && strings.TrimSpace(block.Title) != "" {
		base = block.Title
	}
	baseText := fmt.Sprintf("%s %s", now.Format("15:04"), base)
	illnessActive := lifeIllnessActive(state)
	if illnessActive && haveBlock && block.Kind == "work" {
		// 生病日不能同时展示“白班 + 发烧”；工作块降级为“本来要去上班”，
		// 缺席与扣薪交给 P1-4b 的 work_missed 机制。
		baseText = fmt.Sprintf("%s 今天本来要去上班", now.Format("15:04"))
	}
	best := lifeDrama{Kind: "block", Text: baseText, Score: 10}

	candidates := make([]lifeDrama, 0, 2)
	if !suppressNegative {
		if profile.WealthState == "broke" && daysUntilPayday(now, profile.Payday) <= 1 {
			candidates = append(candidates, lifeDrama{Kind: "broke", Text: baseText + "，钱包见底，买东西前犹豫了很久", Score: 50})
		}
		if profile.WealthState == "tight" {
			candidates = append(candidates, lifeDrama{Kind: "tight", Text: baseText + "，花钱前会多看一眼", Score: 25})
		}
		if state.Fatigue >= 80 {
			candidates = append(candidates, lifeDrama{Kind: "fatigue", Text: baseText + "，眼睛发酸，走路有点飘", Score: 40})
		}
		if social.Obligation != "" {
			candidates = append(candidates, lifeDrama{Kind: "social", Text: baseText + "，" + social.Obligation, Score: 30})
		}
		if social.Secret {
			candidates = append(candidates, lifeDrama{Kind: "secret", Text: baseText + "，心里压着一件没说过的事", Score: 20})
		}
	}
	// private 可能是中性日常，也可能是刚解锁的心事；不随负面戏剧一起压制。
	if h.usage != nil {
		if job, ok, _ := h.usage.GetActiveLifeJobCached(accountID, userID, 10*time.Minute); ok &&
			job.Status == "active" && job.WorksOn(now) && !lifeWorkMissed(h.usage, accountID, userID, now) &&
			!illnessActive {
			candidates = append(candidates, lifeDrama{
				Kind:  "work",
				Text:  baseText + "，" + lifeWorkShiftText(job),
				Score: 60,
			})
		}
	}
	if illnessActive {
		text := "身体还没好利索"
		switch state.Illness {
		case "fever":
			text = "还发着烧"
		case "cold":
			text = "还有点感冒"
		case "stomach":
			text = "胃还不太舒服"
		case "injury":
			text = "身上的伤还没好"
		}
		candidates = append(candidates, lifeDrama{Kind: "illness", Text: baseText + "，" + text, Score: 70})
	}
	if social.PrivateText != "" {
		candidates = append(candidates, lifeDrama{Kind: "private", Text: baseText + "，" + social.PrivateText, Score: 15})
	}
	if candidate, ok := lifeHomeItemDrama(profile, baseText, now); ok {
		candidates = append(candidates, candidate)
	}
	if profile.WealthState == "rich" {
		candidates = append(candidates, lifeDrama{Kind: "rich", Text: baseText + "，刚发了工资，走路都轻快", Score: 25})
	}
	if holiday := lifeHolidayFor(profile, now); holiday != "" {
		candidates = append(candidates, lifeDrama{Kind: "holiday", Text: baseText + "，今天是" + holiday, Score: lifeHolidayScore(profile, state, social, holiday)})
	}
	for _, candidate := range candidates {
		if at, ok := state.DramaCooldowns[candidate.Kind]; ok && now.Sub(at) < lifeDramaCooldownFor(candidate.Kind) {
			continue
		}
		if candidate.Score > best.Score {
			best = candidate
		}
	}
	if state.LastDramaText != "" && state.LastDramaText == best.Text && !state.LastDramaAt.IsZero() && now.Sub(state.LastDramaAt) < lifeDramaTextLimit {
		best = lifeDrama{Kind: "block", Text: baseText, Score: 10}
	}
	return lifeDrama{Kind: best.Kind, Text: truncateRunes(best.Text, lifeDramaMaxRunes), Score: best.Score}
}

// lifeHomeItemDrama 把“她住在哪、身边常用什么”变成一条低分日常事实：
// 工作/生病/社交等更重的事优先，家里的小物只在她没有别的戏时露头。
func lifeHomeItemDrama(profile store.LifeProfile, baseText string, now time.Time) (lifeDrama, bool) {
	if items := store.DecodeLifeItems(profile.ItemsJSON); len(items) > 0 {
		item := items[now.YearDay()%len(items)]
		return lifeDrama{Kind: "item", Text: baseText + "，在家用着" + item.Name + "，顺手收拾了一下", Score: 15}, true
	}
	if home := store.DecodeLifeHome(profile.HomeJSON); home.Place != "" {
		return lifeDrama{Kind: "home", Text: baseText + "，回到" + home.Place + "，把灯调暗了一点", Score: 12}, true
	}
	return lifeDrama{}, false
}

// lifeSnapshotLine 返回唯一一条“最有戏”的生活事实；它不调用模型，也不往用户记忆写。
func (h *Handler) lifeSnapshotLine(accountID int64, userID string, now time.Time) string {
	return h.lifeSnapshotLineWithSuppress(accountID, userID, now, false)
}

func (h *Handler) lifeSnapshotLineWithSuppress(accountID int64, userID string, now time.Time, suppressNegative bool) string {
	snap := h.advanceLife(accountID, userID, now, suppressNegative)
	if snap.Profile.WorldKind == "" {
		return ""
	}
	now = now.In(h.timeLocation())
	facts := []lifeFact{lifeFactForDrama(snap.Drama)}
	fallback := lifeFact{
		Kind:     "block",
		Text:     now.Format("15:04") + " 自由活动",
		Priority: 10,
	}
	selected := lifeFactsWithFallback(facts, suppressNegative, 2, fallback)
	holiday := lifeHolidayFor(snap.Profile, now)
	return composeLifeSnapshotLine(selected, h.lifeTickDegraded(accountID, userID, now), holiday, now)
}

func composeLifeSnapshotLine(selected []lifeFact, degraded bool, holiday string, now time.Time) string {
	const degradedText = "最近生活状态有点模糊"
	budget := lifeDramaMaxRunes + 20
	build := func(includeDegraded bool) string {
		parts := make([]string, 0, len(selected)+1)
		remaining := budget - len([]rune("Z:"))
		if includeDegraded {
			parts = append(parts, degradedText)
			remaining -= len([]rune(degradedText)) + 1 // separator
		}
		normalAdded := false
		for _, fact := range selected {
			if fact.Text == "" {
				continue
			}
			need := len([]rune(fact.Text))
			if len(parts) > 0 {
				need++
			}
			if need > remaining {
				if includeDegraded && !normalAdded && len(selected) > 0 {
					return ""
				}
				if !includeDegraded && !normalAdded && len(selected) > 0 && remaining > 0 {
					parts = append(parts, truncateRunes(fact.Text, remaining))
					normalAdded = true
				}
				break
			}
			parts = append(parts, fact.Text)
			normalAdded = true
			remaining -= need
		}
		line := "Z:" + strings.Join(parts, "；")
		if holiday != "" && !strings.Contains(line, holiday) {
			line += "；今天是" + holiday
		}
		return truncateRunes(line, budget)
	}
	if degraded {
		if line := build(true); line != "" {
			return line
		}
		// A physical hard fact did not fit with the prefix; degraded yields.
	}
	return build(false)
}

func lifeFactForDrama(drama lifeDrama) lifeFact {
	fact := lifeFact{
		Kind:     drama.Kind,
		Text:     drama.Text,
		Priority: drama.Score,
		Physical: true,
	}
	switch drama.Kind {
	case "broke", "tight", "fatigue", "social", "secret":
		fact.Physical = false
		fact.Suppressible = true
	}
	return fact
}

func lifeIllnessActive(state store.LifeState) bool {
	illness := strings.TrimSpace(state.Illness)
	return illness != "" && illness != "none"
}

const lifeIllnessAccelKind = "illness_accel"

// lifeIllnessAccelSaveHook is nil in production; tests force a failed save.
var lifeIllnessAccelSaveHook func(accountID int64, userID string, state store.LifeState) error

// accelerateIllness moves recovery one day earlier per heal, never below
// tomorrow; if already at the last day it clears the illness. At most one
// acceleration is allowed per day so repeated care messages cannot cure
// several days of illness in one conversation.
func (h *Handler) accelerateIllness(accountID int64, userID string, now time.Time) error {
	if h == nil || h.usage == nil {
		return nil
	}
	state, ok, err := h.usage.GetLifeState(accountID, userID)
	if err != nil {
		return err
	}
	if !ok || !lifeIllnessActive(state) {
		return nil
	}
	if strings.TrimSpace(state.IllnessUntilDay) == "" {
		return nil
	}
	until, err := time.ParseInLocation("2006-01-02", state.IllnessUntilDay, now.Location())
	if err != nil {
		return nil
	}
	day := now.Format("2006-01-02")
	_, err = h.usage.RunClaimedOXYZJobAt(accountID, userID, lifeIllnessAccelKind, day, now, func() error {
		tomorrow := now.AddDate(0, 0, 1)
		if !until.After(tomorrow) {
			state.Illness = "none"
			state.IllnessUntilDay = ""
		} else {
			state.IllnessUntilDay = until.AddDate(0, 0, -1).Format("2006-01-02")
		}
		if lifeIllnessAccelSaveHook != nil {
			return lifeIllnessAccelSaveHook(accountID, userID, state)
		}
		return h.usage.SaveLifeState(accountID, userID, state)
	})
	return err
}

// missedLifeCost 补算 lastTick 到 now 之间跨过的块费用：同一块只算一次，
// 跨天时把前一天尾段和今天已经开始的块都算上。
func missedLifeCost(prev, today []store.LifeBlock, last, now time.Time) int {
	if last.IsZero() || !now.After(last) {
		return 0
	}
	lastDay := last.Format("2006-01-02")
	nowDay := now.Format("2006-01-02")
	cost := 0
	if lastDay == nowDay {
		from, to := minutesOfDay(last), minutesOfDay(now)
		for _, block := range today {
			if block.StartMin > from && block.StartMin <= to {
				cost += block.EnergyCost
			}
		}
		return cost
	}
	from := minutesOfDay(last)
	for _, block := range prev {
		if block.StartMin > from {
			cost += block.EnergyCost
		}
	}
	to := minutesOfDay(now)
	for _, block := range today {
		if block.StartMin <= to {
			cost += block.EnergyCost
		}
	}
	return cost
}

func pickLifeBlock(blocks []store.LifeBlock, minutes int) (store.LifeBlock, bool) {
	for _, block := range blocks {
		if minutes >= block.StartMin && minutes < block.EndMin {
			return block, true
		}
	}
	return store.LifeBlock{}, false
}

func fallbackLifeBlock(profile store.LifeProfile) store.LifeBlock {
	title := strings.TrimSpace(profile.RoutineHints)
	if title == "" {
		title = "自由活动"
	}
	return store.LifeBlock{Title: truncateRunes(title, 20), StartMin: 0, EndMin: 24 * 60}
}

func minutesOfDay(now time.Time) int {
	return now.Hour()*60 + now.Minute()
}

func clampLife(value, min, max int) int {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// daysUntilPayday 按“短月落到月末”的真实发薪日算：31 号发薪在 2 月就是 28/29 号，
// 不能拿日历上不存在的 31 号去做差。
func daysUntilPayday(now time.Time, payday int) int {
	if payday < 1 || payday > 31 {
		return 99
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if this := paydayOnMonth(now, payday); !this.Before(today) {
		return int(this.Sub(today).Hours() / 24)
	}
	nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, now.Location())
	return int(paydayOnMonth(nextMonth, payday).Sub(today).Hours() / 24)
}

func paydayOnMonth(month time.Time, payday int) time.Time {
	if last := daysInMonth(month); payday > last {
		payday = last
	}
	return time.Date(month.Year(), month.Month(), payday, 0, 0, 0, 0, month.Location())
}
