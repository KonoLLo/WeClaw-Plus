package messaging

import (
	"encoding/json"
	"fmt"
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
	settings := oxyzSettings{Enabled: true, SnapshotMaxRunes: 642, SnapshotHardMaxRunes: 662}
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
	Tone     string   `json:"tone"`
	Defense  string   `json:"defense"`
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
		if v, ok := tags["defense"].(string); ok {
			view.Defense = strings.TrimSpace(v)
		}
		if v, ok := tags["tone"].(string); ok {
			view.Tone = strings.TrimSpace(v)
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

// recentDoingsLine 只读生活目标与更早的事件，生成 V: 段“她最近做过的事”。
// 今天的事件已在 Z:今天，不重复注入。
func (h *Handler) recentDoingsLine(accountID int64, userID string, now time.Time) string {
	if h.usage == nil {
		return ""
	}
	now = now.In(h.timeLocation())
	_, week := now.ISOWeek()
	weekKey := fmt.Sprintf("%d-W%02d", now.Year(), week)
	var parts []string
	if goal, ok, err := h.usage.GetWeeklyGoal(accountID, userID, weekKey); err == nil && ok && goal.Status == "active" && strings.TrimSpace(goal.Title) != "" {
		parts = append(parts, fmt.Sprintf("这周想做：%s（%d/%d）", goal.Title, goal.Progress, goal.Target))
	}
	start := now.AddDate(0, 0, -2).Format("2006-01-02")
	end := now.Format("2006-01-02")
	if events, err := h.usage.ListLifeEventFactsBetween(accountID, userID, start, end); err == nil {
		added := 0
		for _, event := range events {
			if added >= 2 {
				break
			}
			if title := strings.TrimSpace(event.Title); title != "" {
				parts = append(parts, title)
				added++
			}
		}
	}
	// 社交事件同样属于“最近做过的事”，但只取前天/昨天，今天留给 Z:今天。
	socialEnd := now.AddDate(0, 0, -1).Format("2006-01-02")
	if events, err := h.usage.ListLifeSocialEventsBetween(accountID, userID, start, socialEnd, 5); err == nil {
		for _, event := range events {
			text := strings.TrimSpace(event.Summary)
			if text == "" {
				continue
			}
			if tie := strings.TrimSpace(event.TieName); tie != "" {
				text = "和" + tie + "：" + text
			}
			parts = append(parts, truncateRunes(text, 36))
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "V:" + strings.Join(parts, "；")
}

func (h *Handler) oxyzSnapshot(userID, userMessage string) string {
	snapshot, _ := h.oxyzSnapshotWithEffect(userID, userMessage, chainTurnEffect{}, snapshotClassForMessage(userMessage))
	return snapshot
}

// 快照预算双档（R-B4）：日常聊天封顶 SnapshotMaxRunes，写库类（门禁）放行到 SnapshotHardMaxRunes。
// 两档必须走 settings 里同一条 hardMax<softMax 抬平校正（见 SetOXYZConfig）。
const (
	snapshotClassDaily = "chat"
	snapshotClassGate  = "gate"
)

// snapshotBudget 返回本轮实际生效的 (softMax, hardMax)：
// 日常档 hard 与 soft 取同一值（软目标即封顶），门禁档保留硬顶差额。
func (h *Handler) snapshotBudget(class string) (int, int) {
	settings := h.oxyzSettings()
	softMax, hardMax := settings.SnapshotMaxRunes, settings.SnapshotHardMaxRunes
	if hardMax < softMax {
		hardMax = softMax
	}
	if class != snapshotClassGate {
		hardMax = softMax
	}
	return softMax, hardMax
}

// snapshotClassForMessage 判定本轮档位：用户原话带写库意图（记住／忘记／删掉…）走门禁档，
// 其余走日常档。判据是**原话字面**，宁可多给：门禁档只多 20 rune 硬顶，误判代价不对称。
func snapshotClassForMessage(userMessage string) string {
	for _, marker := range []string{"记住", "记下", "记一下", "帮我记", "别忘", "忘记", "删掉", "删了"} {
		if strings.Contains(userMessage, marker) {
			return snapshotClassGate
		}
	}
	return snapshotClassDaily
}

func (h *Handler) oxyzSnapshotWithEffect(userID, userMessage string, effect chainTurnEffect, class string) (string, snapStats) {
	settings := h.oxyzSettings()
	if !settings.Enabled || h.usage == nil {
		// wired=false：snap_runes/snap_hard/snap_parts 的 0 表示“没接”，不是“封顶是 0”。
		return "", snapStats{}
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
		// 批 13B R-2：快照里的 origin 一节按**整句**截，不再用 snapCapOrigin 的裸 rune 一刀切
		// ——900 字人设提炼出来的 traits 往往本身就是一句长话，硬切会留半句（N13B-05）。
		parts = append(parts, snapPart{name: "O", text: originOSegmentLine(origin), priority: 95, order: 10, hard: true})
	}
	defense := yState.ActiveDefense
	if defense == "" {
		defense = inferDefense(hasOrigin, origin, yState)
	}
	yLine := fmt.Sprintf("Y:心情%.1f/能量%d", yState.Valence, yState.Energy)
	if defense != "" {
		yLine += "（" + defense + "）"
	}
	parts = append(parts, snapPart{name: "Y", text: truncateRunes(yLine, snapCapY), priority: 85, order: 30, hard: true})
	// 中等低落：极端短路（<=-0.8 且能量<20）由 oxyzEmotionLine 翻旧账；
	// 其余低心情只给纯事实，怎么表现由模型按人设推。
	extreme := yState.Valence <= -0.8 && yState.Energy < 20
	if !extreme && yState.Valence <= -0.5 {
		parts = append(parts, snapPart{name: "Y:mood", text: "Y:闷闷不乐，偶尔走神，容易想起不愉快的事", priority: 80, order: 50})
	}
	lifeLine := h.lifeSnapshotLineWithSuppress(accountID, userID, now, effect.suppressNegativeDrama)
	if lifeLine != "" {
		parts = append(parts, snapPart{name: "Z:life", text: truncateRunes(lifeLine, snapCapZ), priority: 90, order: 20, hard: true})
	} else if zState.CurrentActivity != "" {
		zLine := "Z:" + zState.CurrentActivity
		if zState.PhysicalEnergy > 0 {
			zLine += fmt.Sprintf("（体力%d）", zState.PhysicalEnergy)
		}
		if zState.SleepWindow != "" {
			zLine += "，" + zState.SleepWindow
		}
		parts = append(parts, snapPart{name: "Z:state", text: truncateRunes(zLine, snapCapZ), priority: 90, order: 20, hard: true})
	}
	if events, err := h.usage.ListZEvents(accountID, userID, now.Format("2006-01-02"), "seed", "trigger"); err == nil && len(events) > 0 {
		var triggers, seeds []string
		for _, event := range events {
			if event.Status != "pending" && event.Status != "active" {
				continue
			}
			switch event.Stage {
			case "trigger":
				if !zEventActive(event, now) {
					continue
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
			parts = append(parts, snapPart{name: "Z:今天", text: truncateRunes("Z:今天"+strings.Join(triggers, "、"), snapCapTriggers), priority: 65, order: 80})
		}
		if len(seeds) > 0 {
			parts = append(parts, snapPart{name: "Z:心里", text: truncateRunes("Z:心里"+strings.Join(seeds, "、"), snapCapSeeds), priority: 55, order: 90})
		}
	}
	if line := h.recentDoingsLine(accountID, userID, now); line != "" {
		// T5：她最近做过的事（本周目标＋前两天完成的事件）。priority 低于 Z:今天，
		// 预算不够时先丢本段，绝不连坐砍掉“今天”。
		parts = append(parts, snapPart{name: "V:近事", text: truncateAtSentence(line, snapCapRecent), priority: 60, order: 82})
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
		parts = append(parts, snapPart{name: "X:关系", text: truncateRunes(rel, snapCapRelation), priority: 75, order: 60})
	}
	if line := h.oxyzEmotionLine(userID, yState, now); line != "" {
		parts = append(parts, snapPart{name: "E:情绪", text: truncateRunes(line, snapCapEmotion), priority: 70, order: 70})
	}
	if line := detectCorrection(userMessage); line != "" {
		parts = append(parts, snapPart{name: "C:纠错", text: truncateRunes(line, snapCapCorrection), priority: 100, order: 40, hard: true})
	}
	if effect.stateFact != "" {
		parts = append(parts, snapPart{name: "effect:state", text: effect.stateFact, priority: 88, order: 25, hard: true})
	}
	if effect.recoveryFact != "" {
		parts = append(parts, snapPart{name: "effect:recovery", text: effect.recoveryFact, priority: 92, order: 15, hard: true})
	}
	if effect.hurtFact != "" {
		parts = append(parts, snapPart{name: "effect:hurt", text: effect.hurtFact, priority: 88, order: 35, hard: true})
	}
	softMax, hardMax := h.snapshotBudget(class)
	return assembleSnapshot(parts, softMax, hardMax)
}

const (
	snapCapOrigin     = 40
	snapCapY          = 30
	snapCapZ          = 60
	snapCapTriggers   = 118
	snapCapSeeds      = 30
	snapCapRelation   = 24
	snapCapEmotion    = 40
	snapCapCorrection = 24
	snapCapRecent     = 90
)

// originOSegmentLine 是 O 段的唯一构造点：快照与 /人设 只读视图共用同一截断。
func originOSegmentLine(origin store.AgentOrigin) string {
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
	line += "。"
	return truncateAtSentence(line, snapCapOrigin)
}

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
	name     string
	text     string
	priority int
	order    int
	hard     bool
}

// snapStats 是快照预算的自证读数（P1-28）：实际 rune 数、生效封顶、
// 放不下的段（dropped）与被截的段（truncated），供 [snapshot] 一行打点消费。
type snapStats struct {
	wired bool // 装配链是否接通（usage 非空且真的走到 assembleSnapshot）
	// wired=false 有两种成因：usage 为空（快照没跑），或 agent 未实现 HistoryStats（快照跑了、只缺历史读数）。
	// 后者 snap_runes/snap_hard/snap_parts 仍是真值；读 kept/fetched/cap/max_history 前先确认 snap_runes 是否为 0。
	runes     int
	cap       int
	parts     int
	dropped   []string
	truncated []string
	hardCut   bool
}

// assembleSnapshot 采用软/硬双预算：
//   - 总量 <= softMax：原样返回；
//   - softMax < 总量 <= hardMax：完整返回，不丢任何事实；
//   - 总量 > hardMax：保留全部 hard 段，soft 段按优先级压缩/截断。
func assembleSnapshot(parts []snapPart, softMax, hardMax int) (string, snapStats) {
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
	stats := snapStats{wired: true, cap: hardMax, parts: len(parts)}
	sorted := append([]snapPart(nil), parts...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].order < sorted[j].order })
	if out := join(sorted); utf8.RuneCountInString(out) <= hardMax {
		stats.runes = utf8.RuneCountInString(out)
		return out, stats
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
		if remaining <= 0 {
			stats.dropped = append(stats.dropped, part.name)
			continue
		}
		piece := truncateRunes(part.text, remaining)
		// 截断后不足 30 rune ⇒ 整段不放：半句比没有更伤（只丢自己，不连坐后面的段）。
		if utf8.RuneCountInString(piece) < 30 {
			stats.dropped = append(stats.dropped, part.name)
			continue
		}
		part.text = piece
		stats.truncated = append(stats.truncated, part.name)
		accepted = append(accepted, part)
	}
	sort.SliceStable(accepted, func(i, j int) bool { return accepted[i].order < accepted[j].order })
	out := join(accepted)
	if utf8.RuneCountInString(out) > hardMax {
		// 硬段自身越顶（effect.* 无 cap）：只能尾部硬切，记下被切到的段名。
		stats.hardCut = true
		stats.dropped = append(stats.dropped, tailCutNames(accepted, hardMax)...)
		out = truncateRunes(out, hardMax)
	}
	stats.runes = utf8.RuneCountInString(out)
	return out, stats
}

// snapshotHistoryStats 读 agent 侧恢复读数；不实现 HistoryStats 的 agent 返回 ok=false
// （wired=false 有两种成因：agent 未实现 HistoryStats，或 usage 为空；前者快照可能已装配，
// 读 kept/fetched/cap/max_history 前先确认 snap_runes 是否非 0）。
func snapshotHistoryStats(ag any, userID string) (kept, fetched, cap, maxHistory int, ok bool) {
	if statsReader, isReader := ag.(interface {
		HistoryStats(string) (int, int, int, int)
	}); isReader {
		kept, fetched, cap, maxHistory = statsReader.HistoryStats(userID)
		return kept, fetched, cap, maxHistory, true
	}
	return 0, 0, 0, 0, false
}

// snapshotWired 汇总两条链路的接通状态：HistoryStats 可读 且 快照真的走到 assembleSnapshot。
func snapshotWired(historyOK bool, stats snapStats) bool { return historyOK && stats.wired }

// snapshotReadoutLine 是 P1-27/P1-28 的统一读数行：把"历史留了多少/抓了多少"与
// "快照实际多少 rune/哪一段被丢被截"放在同一行，避免两类读数各自看各自的口径。
// wired=false 时 kept/fetched/cap/max_history 的 0 表示"未接"；但 snap_* 可能是真值
// （agent 未实现 HistoryStats、快照已装配），先看 snap_runes 再判快照没跑。
// 结构性缺口：带附件那一轮（len(attachments)>0）不进 OXYZ 分支、不打读数行。
func snapshotReadoutLine(accountID int64, userID, class string, kept, fetched, cap, maxHistory int, stats snapStats, wired bool) string {
	dropped := strings.Join(stats.dropped, ",")
	if dropped == "" {
		dropped = "-"
	}
	truncated := strings.Join(stats.truncated, ",")
	if truncated == "" {
		truncated = "-"
	}
	return fmt.Sprintf("[snapshot] account_id=%d user_id=%s class=%s wired=%t kept=%d fetched=%d cap=%d max_history=%d snap_runes=%d snap_hard=%d snap_parts=%d dropped=%s truncated=%s hard_cut=%t",
		accountID, userID, class, wired, kept, fetched, cap, maxHistory, stats.runes, stats.cap, stats.parts, dropped, truncated, stats.hardCut)
}

// tailCutNames 返回在 hardMax 边界之外（被尾部硬切吃掉的）段名。
func tailCutNames(accepted []snapPart, hardMax int) []string {
	used := 1 // 前缀「【」
	cut := make([]string, 0, 2)
	for i, part := range accepted {
		if i > 0 {
			used++ // 分隔符「；」
		}
		used += utf8.RuneCountInString(part.text)
		if used > hardMax {
			cut = append(cut, part.name)
		}
	}
	return cut
}

// zEventActive：trigger 有激活时刻时要到点才算发生；旧数据（零值）视为已发生。
// 过期日（ExpiresDay）一过即不再代表“现在”，不得继续出现在快照/主动评分里。
func zEventActive(event store.ZEvent, now time.Time) bool {
	if event.Status == "done" || event.Status == "cancelled" {
		return false
	}
	if event.ExpiresDay != "" && now.Format("2006-01-02") > event.ExpiresDay {
		return false
	}
	if event.ActivateAt.IsZero() {
		return true
	}
	return !now.Before(event.ActivateAt)
}

var originDefenseLabels = []string{"嘴硬", "回避", "冷战", "装没事"}

// originDefenseSynonyms 是历史 origin 的兼容层：抽取阶段还没有 defense 键时，
// 仍能从性格标签认出防御姿态。必须保留原来的判定词，且不能只认它一个。
var originDefenseSynonyms = []string{"傲娇", "嘴硬", "刀子嘴", "别扭", "口是心非"}

const originDefenseFallback = "嘴硬"

func normalizeOriginDefense(raw string) string {
	raw = strings.TrimSpace(raw)
	for _, label := range originDefenseLabels {
		if raw == label || strings.Contains(raw, label) {
			return label
		}
	}
	return ""
}

func inferDefense(hasOrigin bool, origin store.AgentOrigin, yState store.YState) string {
	if !hasOrigin {
		return ""
	}
	view, _, _ := parseOriginView(origin.BaseTags, origin.EvolvedTraits)
	if defense := normalizeOriginDefense(view.Defense); defense != "" {
		return defense
	}
	traits := strings.Join(append([]string{view.Base}, view.Traits...), "\n")
	for _, synonym := range originDefenseSynonyms {
		if strings.Contains(traits, synonym) {
			return originDefenseFallback
		}
	}
	if yState.Energy < 20 {
		return "疲惫少话"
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
