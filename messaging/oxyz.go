package messaging

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const oxyzThoughtInstruction = "【输出格式（本轮唯一格式要求）：先输出 <thought>…</thought>，内心戏只写一两句、不超过40字；再输出 <reply>…</reply>，回复按你平时的说话习惯正常展开，该有的动作和情景描写照常写，不要因为写了内心戏就压缩回复；只输出这两个标签。】"

// OXYZ 是陪聊主链路的旁路状态层：只描述“她是谁、现在什么状态”，
// 不注入任何内容尺度指令；Vibe、工具轮、命令都不经过这里。
type oxyzSettings struct {
	Enabled              bool
	Thought              bool
	ConsistencyCheck     bool
	Retell               bool
	Proactive            bool
	Expand               bool
	ChainSignal          bool
	CrisisMode           bool
	LegalGuard           bool
	SnapshotMaxRunes     int
	SnapshotHardMaxRunes int
}

func (h *Handler) SetOXYZConfig(cfg config.OXYZConfig) {
	settings := oxyzSettings{Enabled: true, SnapshotMaxRunes: 300, SnapshotHardMaxRunes: 480}
	if cfg.Enabled != nil {
		settings.Enabled = *cfg.Enabled
	}
	if settings.Enabled {
		// 新功能默认全开：开关只在显式配置为 false 时关闭，避免用户拿到残缺体验。
		settings.Thought = true
		settings.ConsistencyCheck = true
		settings.Retell = true
		settings.Proactive = true
		settings.Expand = true
		settings.ChainSignal = true
	}
	if cfg.Thought != nil {
		settings.Thought = *cfg.Thought
	}
	if cfg.ConsistencyCheck != nil {
		settings.ConsistencyCheck = *cfg.ConsistencyCheck
	}
	if cfg.Retell != nil {
		settings.Retell = *cfg.Retell
	}
	if cfg.Proactive != nil {
		settings.Proactive = *cfg.Proactive
	}
	if cfg.Expand != nil {
		settings.Expand = *cfg.Expand
	}
	if cfg.ChainSignal != nil {
		settings.ChainSignal = *cfg.ChainSignal
	}
	if cfg.CrisisMode != nil {
		settings.CrisisMode = *cfg.CrisisMode
	}
	if cfg.LegalGuard != nil {
		settings.LegalGuard = *cfg.LegalGuard
	}
	if cfg.SnapshotMaxRunes > 0 {
		settings.SnapshotMaxRunes = cfg.SnapshotMaxRunes
	}
	if cfg.SnapshotHardMaxRunes > 0 {
		settings.SnapshotHardMaxRunes = cfg.SnapshotHardMaxRunes
	}
	if settings.SnapshotHardMaxRunes < settings.SnapshotMaxRunes {
		settings.SnapshotHardMaxRunes = settings.SnapshotMaxRunes
	}
	h.mu.Lock()
	h.oxyz = settings
	if h.oxyzEmotionAt == nil {
		h.oxyzEmotionAt = make(map[string]time.Time)
	}
	h.mu.Unlock()
}

func (h *Handler) oxyzSettings() oxyzSettings {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.oxyz
}

type originView struct {
	Race     string   `json:"race"`
	Weakness string   `json:"weakness"`
	Base     string   `json:"base"`
	Traits   []string `json:"traits"`
	Anchors  []string `json:"-"`
}

func parseOriginView(raw, evolved string) (view originView, evolvedList []string, anchors []string) {
	var tags map[string]any
	if json.Unmarshal([]byte(raw), &tags) == nil {
		if v, ok := tags["base"].(string); ok {
			view.Base = v
		}
		if list, ok := tags["traits"].([]any); ok {
			for _, item := range list {
				if s, ok := item.(string); ok && s != "" {
					view.Traits = append(view.Traits, s)
				}
			}
		}
	}
	var traits []struct {
		Text   string  `json:"text"`
		Weight float64 `json:"weight"`
	}
	if json.Unmarshal([]byte(evolved), &traits) == nil {
		for _, t := range traits {
			if t.Text != "" && (t.Weight <= 0 || t.Weight >= 0.3) {
				evolvedList = append(evolvedList, t.Text)
			}
		}
	}
	return view, evolvedList, anchors
}

// oxyzSnapshot 生成 ≤ SnapshotMaxRunes 的状态前缀；只写事实，不写指令。
// chainCauseTitle looks up the previous node of the same chain. It never
// invents a cause: a missing or ambiguous parent simply returns "".
func (h *Handler) chainCauseTitle(accountID int64, userID string, event store.ZEvent) string {
	if h.usage == nil || strings.TrimSpace(event.ChainID) == "" || event.ChainStep <= 0 {
		return ""
	}
	title, ok, err := h.usage.ZEventTitleAtChainStep(accountID, userID, event.ChainID, event.ChainStep-1)
	if err != nil || !ok {
		return ""
	}
	return title
}

func (h *Handler) oxyzSnapshot(userID, userMessage string) string {
	return h.oxyzSnapshotWithEffect(userID, userMessage, chainTurnEffect{})
}

func (h *Handler) oxyzSnapshotWithEffect(userID, userMessage string, effect chainTurnEffect) string {
	settings := h.oxyzSettings()
	if !settings.Enabled || h.usage == nil {
		return ""
	}
	accountID := h.AccountID()
	now := time.Now().In(h.timeLocation())

	origin, hasOrigin, _ := h.usage.GetAgentOrigin(accountID, userID)
	yState, hasY, _ := h.usage.GetYState(accountID, userID)
	if !hasY {
		yState = store.YState{Valence: 0.1, Energy: 60}
	}
	// 能量随离线时间缓慢衰减；valence 缓慢回归中性。
	if !yState.LastUpdate.IsZero() {
		hours := now.Sub(yState.LastUpdate).Hours()
		if hours > 0 {
			yState.Energy -= int(hours)
			if yState.Energy < 0 {
				yState.Energy = 0
			}
			yState.Valence *= 0.98
		}
	}
	// 短期余波只叠加在读取层，不写回基础 Y；开关关闭时连旧余波也不生效。
	if settings.ChainSignal {
		if impulse, ok, err := h.usage.GetActiveImpulse(accountID, userID, now); err == nil && ok {
			yState.Valence = clampValence(yState.Valence + impulse.Valence)
			yState.Energy = clampEnergy(yState.Energy + impulse.Energy)
		}
	}
	zState, _, _ := h.usage.GetZState(accountID, userID)

	var parts []snapPart
	if hasOrigin {
		view, evolved, anchors := parseOriginView(origin.BaseTags, origin.EvolvedTraits)
		race := ""
		var world map[string]any
		if json.Unmarshal([]byte(origin.WorldDict), &world) == nil {
			if v, ok := world["race"].(string); ok {
				race = v
			}
			if v, ok := world["weakness"].(string); ok && v != "" {
				race += "·" + v
			}
		}
		identity := strings.TrimSpace(strings.Join([]string{race, view.Base}, " "))
		var traits []string
		traits = append(traits, view.Traits...)
		traits = append(traits, evolved...)
		if len(traits) > 3 {
			traits = traits[:3]
		}
		line := "O:" + strings.TrimSpace(identity)
		if len(traits) > 0 {
			line += "（" + strings.Join(traits, "、") + "）"
		}
		if len(anchors) == 0 && origin.AbsoluteAnchors != "" {
			var list []string
			if json.Unmarshal([]byte(origin.AbsoluteAnchors), &list) == nil {
				anchors = list
			}
		}
		if len(anchors) > 0 {
			line += "，底线：" + strings.Join(anchors, "、")
		}
		parts = append(parts, snapPart{text: truncateRunes(line, snapCapOrigin), priority: 95, order: 10, hard: true})
	}
	defense := yState.ActiveDefense
	if defense == "" {
		defense = inferDefense(hasOrigin, origin, yState)
	}
	yLine := fmt.Sprintf("Y:心情%.1f/能量%d", yState.Valence, yState.Energy)
	if defense != "" {
		yLine += "（" + defense + "）"
	}
	parts = append(parts, snapPart{text: truncateRunes(yLine, snapCapY), priority: 85, order: 30, hard: true})
	// 中等低落：极端短路（<=-0.8 且能量<20）由 oxyzEmotionLine 翻旧账；
	// 其余低心情只给纯事实，怎么表现由模型按人设推。
	extreme := yState.Valence <= -0.8 && yState.Energy < 20
	if !extreme && yState.Valence <= -0.5 {
		parts = append(parts, snapPart{text: "Y:闷闷不乐，偶尔走神，容易想起不愉快的事", priority: 80, order: 50})
	}
	lifeLine := h.lifeSnapshotLineWithSuppress(accountID, userID, now, effect.suppressNegativeDrama)
	if lifeLine != "" {
		parts = append(parts, snapPart{text: truncateRunes(lifeLine, snapCapZ), priority: 90, order: 20, hard: true})
	} else if zState.CurrentActivity != "" {
		zLine := "Z:" + zState.CurrentActivity
		if zState.PhysicalEnergy > 0 {
			zLine += fmt.Sprintf("（体力%d）", zState.PhysicalEnergy)
		}
		if zState.SleepWindow != "" {
			zLine += "，" + zState.SleepWindow
		}
		parts = append(parts, snapPart{text: truncateRunes(zLine, snapCapZ), priority: 90, order: 20, hard: true})
	}
	if events, err := h.usage.ListZEvents(accountID, userID, now.Format("2006-01-02"), "seed", "trigger"); err == nil && len(events) > 0 {
		var triggers, seeds []string
		for _, event := range events {
			if event.Status == "done" {
				continue
			}
			switch event.Stage {
			case "trigger":
				if !zEventActive(event, now) {
					continue
				}
				if event.ChainID != "" && event.ChainStep > 0 && !event.ChainApplied {
					if applied, err := h.usage.ApplyChainImpact(accountID, userID, event.ID, -5, -0.05, now); err != nil {
						log.Printf("[life] chain impact failed for %s: %v", userID, err)
					} else if applied {
						log.Printf("[life] chain impact applied for %s (chain=%s step=%d)", userID, event.ChainID, event.ChainStep)
					}
				}
				if effect.suppressChain {
					continue
				}
				line := event.Title
				if event.Detail != "" {
					line += "（" + event.Detail + "）"
				}
				if cause := h.chainCauseTitle(accountID, userID, event); cause != "" && !strings.Contains(line, "因为") {
					line += "（因为" + cause + "）"
				}
				triggers = append(triggers, line)
			case "seed":
				seeds = append(seeds, event.Title)
			}
			if len(triggers)+len(seeds) >= 3 {
				break
			}
		}
		if len(triggers) > 0 {
			parts = append(parts, snapPart{text: truncateRunes("Z:今天"+strings.Join(triggers, "、"), snapCapTriggers), priority: 65, order: 80})
		}
		if len(seeds) > 0 {
			parts = append(parts, snapPart{text: truncateRunes("Z:心里"+strings.Join(seeds, "、"), snapCapSeeds), priority: 55, order: 90})
		}
	}
	if relation, ok, _ := h.usage.GetRelationState(accountID, userID); ok {
		rel := "X:认识第" + fmt.Sprintf("%d", relation.ActiveDays) + "天"
		if relation.StreakDays > 1 {
			rel += fmt.Sprintf("，连续%d天", relation.StreakDays)
		}
		if !relation.CooldownUntil.IsZero() && now.Before(relation.CooldownUntil) {
			rel += "，冷战中"
		} else if !relation.WarmUntil.IsZero() && now.Before(relation.WarmUntil) {
			rel += "，刚和好"
		}
		parts = append(parts, snapPart{text: truncateRunes(rel, snapCapRelation), priority: 75, order: 60})
	}
	if line := h.oxyzEmotionLine(userID, yState, now); line != "" {
		parts = append(parts, snapPart{text: truncateRunes(line, snapCapEmotion), priority: 70, order: 70})
	}
	if line := detectCorrection(userMessage); line != "" {
		parts = append(parts, snapPart{text: truncateRunes(line, snapCapCorrection), priority: 100, order: 40, hard: true})
	}
	if effect.stateFact != "" {
		parts = append(parts, snapPart{text: effect.stateFact, priority: 88, order: 25, hard: true})
	}
	if effect.recoveryFact != "" {
		parts = append(parts, snapPart{text: effect.recoveryFact, priority: 92, order: 15, hard: true})
	}
	if effect.hurtFact != "" {
		parts = append(parts, snapPart{text: effect.hurtFact, priority: 88, order: 35, hard: true})
	}
	return assembleSnapshot(parts, settings.SnapshotMaxRunes, settings.SnapshotHardMaxRunes)
}

const (
	snapCapOrigin     = 40
	snapCapY          = 30
	snapCapZ          = 60
	snapCapTriggers   = 90
	snapCapSeeds      = 30
	snapCapRelation   = 24
	snapCapEmotion    = 40
	snapCapCorrection = 24
)

func clampValence(value float64) float64 {
	if value > 1 {
		return 1
	}
	if value < -1 {
		return -1
	}
	return value
}

func clampEnergy(value int) int {
	if value > 100 {
		return 100
	}
	if value < 0 {
		return 0
	}
	return value
}

// snapPart 是快照里的一段事实。hard=物理/身份类硬事实，超限时永不丢弃；
// soft=氛围/事件类，超限时按 priority 从低到高依次压缩，最后才截断。
type snapPart struct {
	text     string
	priority int
	order    int
	hard     bool
}

// assembleSnapshot 采用软/硬双预算：
//   - 总量 <= softMax：原样返回；
//   - softMax < 总量 <= hardMax：完整返回，不丢任何事实；
//   - 总量 > hardMax：保留全部 hard 段，soft 段按优先级压缩/截断。
func assembleSnapshot(parts []snapPart, softMax, hardMax int) string {
	if softMax <= 0 {
		softMax = 300
	}
	if hardMax < softMax {
		hardMax = softMax
	}
	join := func(list []snapPart) string {
		texts := make([]string, 0, len(list))
		for _, part := range list {
			texts = append(texts, part.text)
		}
		return "【" + strings.Join(texts, "；") + "】"
	}
	sorted := append([]snapPart(nil), parts...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].order < sorted[j].order })
	if out := join(sorted); utf8.RuneCountInString(out) <= hardMax {
		return out
	}

	var hardParts, softParts []snapPart
	for _, part := range sorted {
		if part.hard {
			hardParts = append(hardParts, part)
		} else {
			softParts = append(softParts, part)
		}
	}
	accepted := append([]snapPart(nil), hardParts...)
	softByPriority := append([]snapPart(nil), softParts...)
	sort.SliceStable(softByPriority, func(i, j int) bool { return softByPriority[i].priority > softByPriority[j].priority })
	for _, part := range softByPriority {
		trial := append(append([]snapPart(nil), accepted...), part)
		if utf8.RuneCountInString(join(trial)) <= hardMax {
			accepted = trial
			continue
		}
		remaining := hardMax - utf8.RuneCountInString(join(accepted)) - 1 // 1 为分隔符
		if remaining > 10 {
			part.text = truncateRunes(part.text, remaining)
			accepted = append(accepted, part)
		}
		break
	}
	sort.SliceStable(accepted, func(i, j int) bool { return accepted[i].order < accepted[j].order })
	out := join(accepted)
	if utf8.RuneCountInString(out) > hardMax {
		out = truncateRunes(out, hardMax)
	}
	return out
}

// zEventActive：trigger 有激活时刻时要到点才算发生；旧数据（零值）视为已发生。
func zEventActive(event store.ZEvent, now time.Time) bool {
	if event.Status == "done" || event.Status == "cancelled" {
		return false
	}
	if event.ActivateAt.IsZero() {
		return true
	}
	return !now.Before(event.ActivateAt)
}

func inferDefense(hasOrigin bool, origin store.AgentOrigin, yState store.YState) string {
	y := yState
	if y.Energy < 20 {
		return "疲惫少话"
	}
	if hasOrigin && strings.Contains(origin.BaseTags, "傲娇") {
		return "嘴硬"
	}
	if y.Valence < -0.5 {
		return "回避"
	}
	return ""
}

// oxyzEmotionLine 极度低落时：优先拉一条旧账；没有旧账就退化为“无来由低落”。
func (h *Handler) oxyzEmotionLine(userID string, y store.YState, now time.Time) string {
	if y.Valence > -0.8 || y.Energy >= 20 {
		return ""
	}
	h.mu.Lock()
	if h.oxyzEmotionAt == nil {
		h.oxyzEmotionAt = make(map[string]time.Time)
	}
	last := h.oxyzEmotionAt[userID]
	h.mu.Unlock()
	if !last.IsZero() && now.Sub(last) < 24*time.Hour {
		return ""
	}
	// 拉一条 >=3 天、带负面情绪的旧事件
	var picked string
	if h.memoryStore != nil && h.usage != nil {
		entries := h.memoryStore.List(userID)
		traits, _ := h.usage.GetMemoryTraits(h.AccountID(), userID)
		for _, entry := range entries {
			trait, ok := traits[entry.ID]
			if !ok || trait.EmotionTag == "" {
				continue
			}
			if !isNegativeEmotion(trait.EmotionTag) {
				continue
			}
			if time.Since(memoryEntryTime(entry)) < 72*time.Hour {
				continue
			}
			picked = entry.Text
			if trait.RetoldText != "" {
				picked = trait.RetoldText
			}
			break
		}
	}
	h.mu.Lock()
	h.oxyzEmotionAt[userID] = now
	h.mu.Unlock()
	if picked != "" {
		return "X:你突然想起一件让你很委屈的事：" + truncateRunes(picked, 40)
	}
	return "X:你莫名低落、心慌，想被哄"
}

func isNegativeEmotion(tag string) bool {
	for _, negative := range []string{"委屈", "愤怒", "失望", "难过", "焦虑"} {
		if strings.Contains(tag, negative) {
			return true
		}
	}
	return false
}

// detectCorrection 识别“你记错了/不是…是/明明是”这类纠错，交给角色自己反应。
func detectCorrection(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	for _, marker := range []string{"记错了", "不是", "明明是", "我说的是", "你搞错"} {
		if strings.Contains(trimmed, marker) {
			return "用户刚刚纠正了你对一件旧事的说法；你的记忆可能不准"
		}
	}
	return ""
}

// oxyzRememberTurn 按规则更新 Y 状态（能量/情绪），不调用模型。
func (h *Handler) oxyzRememberTurn(userID, userMessage, reply string) {
	settings := h.oxyzSettings()
	if !settings.Enabled || h.usage == nil {
		return
	}
	accountID := h.AccountID()
	state, ok, _ := h.usage.GetYState(accountID, userID)
	if !ok {
		state = store.YState{Energy: 60}
	}
	state.Energy += 2
	if state.Energy > 100 {
		state.Energy = 100
	}
	trimmed := strings.TrimSpace(userMessage)
	conflict := relationContains(trimmed, relationStrongConflict) || relationContains(trimmed, relationMildConflict)
	if conflict && !relationContains(trimmed, relationApologyWords) {
		state.Energy -= 10
		state.Valence -= 0.25
	} else if relationContains(trimmed, relationAffectionWords) {
		state.Valence += 0.15
	} else {
		state.Valence += 0.02
	}
	if state.Valence > 1 {
		state.Valence = 1
	}
	if state.Valence < -1 {
		state.Valence = -1
	}
	if state.Energy < 0 {
		state.Energy = 0
	}
	state.ActiveDefense = ""
	state.LastUpdate = time.Now()
	_ = h.usage.SaveYState(accountID, userID, state)
	_ = reply
}
