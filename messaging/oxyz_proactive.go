package messaging

import (
	"context"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	proactiveQuietEndHour  = 8
	proactiveMinGap        = 6 * time.Hour
	proactiveDormantGap    = 72 * time.Hour
	proactiveEventMinScore = 3
	proactiveDailyCapMax   = 5
	proactiveMinInterval   = 90 * time.Minute
	proactiveAskScore      = 3
	proactiveAskInterval   = 2 * time.Hour
)

type proactiveLimits struct {
	askScore int
	minGap   time.Duration
}

func defaultProactiveLimits() proactiveLimits {
	return proactiveLimits{askScore: proactiveAskScore, minGap: proactiveMinGap}
}

// proactiveLimitsFromConfig 只覆盖两个可配阈值；nil 回落常量，显式 0 生效。
func proactiveLimitsFromConfig(cfg config.OXYZConfig) proactiveLimits {
	limits := defaultProactiveLimits()
	if cfg.ProactiveAskScore != nil {
		limits.askScore = *cfg.ProactiveAskScore
	}
	if cfg.ProactiveMinGapMinutes != nil {
		limits.minGap = time.Duration(*cfg.ProactiveMinGapMinutes) * time.Minute
	}
	return limits
}

// StartOXYZProactive 主动消息引擎：默认开启，对所有启用账号生效；每日最多 1 条、静默时段不发。
// 消息由角色模型生成（只给理由与状态，不给内容指令），失败进入待发队列。
func StartOXYZProactive(
	ctx context.Context,
	db *store.DB,
	agentFor func(int64) agent.Agent,
	botFor func(int64) string,
	send func(accountID int64, userID, text string) error,
	allow func(int64) bool,
	loc *time.Location,
	oxyzCfg config.OXYZConfig,
) {
	if db == nil || agentFor == nil || send == nil {
		return
	}
	if loc == nil {
		loc = time.Local
	}
	limits := proactiveLimitsFromConfig(oxyzCfg)
	safego.SafeGoLoop("oxyz_proactive:StartOXYZProactive", func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		startProactiveLoop(ctx, ticker.C, func() {
			runProactiveOnce(db, agentFor, botFor, send, allow, loc, limits)
		})
	})
}

// startProactiveLoop 启动即跑首轮再进 ticker：相位若挂在进程启动，
// 重启间隔短于 1h 时窗口永远轮不到。频控全部读库，补跑一轮不会连发。
func startProactiveLoop(ctx context.Context, ticks <-chan time.Time, runOnce func()) {
	if ctx.Err() != nil {
		return
	}
	runOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			runOnce()
		}
	}
}

func runProactiveOnce(
	db *store.DB,
	agentFor func(int64) agent.Agent,
	botFor func(int64) string,
	send func(accountID int64, userID, text string) error,
	allow func(int64) bool,
	loc *time.Location,
	limits proactiveLimits,
) {
	runProactiveOnceAt(db, agentFor, botFor, send, allow, loc, time.Now().In(loc), db.ListArchiveUsers, limits)
}

// runProactiveOnceAt 允许测试注入固定时间，生产调用仍走 time.Now。
//
// listUsers 是本批唯一新增的参数（批 10）：门 2（ListArchiveUsers 出错）在真实 DB 上
// 无法自发触发，不抽成参数这道门就永远测不到，等式里它会恒为 0 ⇒ 假覆盖。
// 生产调用仍传 db.ListArchiveUsers，选择逻辑一字未改。
func runProactiveOnceAt(
	db *store.DB,
	agentFor func(int64) agent.Agent,
	botFor func(int64) string,
	send func(accountID int64, userID, text string) error,
	allow func(int64) bool,
	loc *time.Location,
	now time.Time,
	listUsers func() ([]store.ArchiveUser, error),
	limits proactiveLimits,
) {
	// 批 10：每轮计数。放最前面并用 defer 收口 ⇒ quiet_hours / list_users_failed
	// 两种整轮 return 也留读数（否则「引擎没跑」与「整轮被挡」在日志里长得一样）。
	before := proactiveStatsSnapshot()
	today := now.Format("2006-01-02")
	count := func(accountID int64, kind string) {
		_ = db.IncrAccountCounter(today, accountID, "proactive."+kind, 1)
	}
	var users []store.ArchiveUser
	looped := false
	recordProactiveRound()
	// 批 12：usersByAccount 只能在 defer 闭包里由 users 切片现算（见 proactiveUsersByAccount 的纪律）。
	defer func() { publishProactiveRound(before, proactiveUsersByAccount(users), len(users), looped) }()

	if now.Hour() < proactiveQuietEndHour {
		recordProactiveRoundGate(proactiveGateQuietHours)
		count(0, proactiveGateQuietHours)
		return
	}
	var err error
	users, err = listUsers()
	if err != nil {
		recordProactiveRoundGate(proactiveGateListUsersFailed)
		count(0, proactiveGateListUsersFailed)
		return
	}
	looped = true
	recordProactiveRoundsLooped()
	for _, user := range users {
		recordProactiveTick(user.AccountID)
		if allow != nil && !allow(user.AccountID) {
			recordProactiveUserGate(user.AccountID, proactiveGateAccountNotAllowed)
			count(user.AccountID, proactiveGateAccountNotAllowed)
			continue
		}
		state, hasState, _ := db.GetProactiveState(user.AccountID, user.UserID)
		today := now.Format("2006-01-02")
		if !hasState || state.Day != today {
			state = store.ProactiveState{Day: today, Cap: proactiveDailyCapMax, Count: 0}
		}
		if state.Count >= state.Cap {
			recordProactiveUserGate(user.AccountID, proactiveGateDailyCap)
			count(user.AccountID, proactiveGateDailyCap)
			continue
		}
		if !state.LastSent.IsZero() && now.Sub(state.LastSent) < proactiveMinInterval {
			recordProactiveUserGate(user.AccountID, proactiveGateMinInterval)
			count(user.AccountID, proactiveGateMinInterval)
			continue
		}
		lastAt, hasLast, _ := db.LastActivity(user.AccountID, user.UserID)
		gap := time.Duration(0)
		if hasLast {
			gap = now.Sub(lastAt)
		}
		if gap < limits.minGap {
			recordProactiveUserGate(user.AccountID, proactiveGateMinGap)
			count(user.AccountID, proactiveGateMinGap)
			continue
		}
		dormant := gap > proactiveDormantGap
		advanceZEventLifecycle(db, user.AccountID, user.UserID, now)
		score, reason := proactiveScore(db, user.AccountID, user.UserID, now, dormant)
		if score < limits.askScore {
			recordProactiveUserGate(user.AccountID, proactiveGateLowScore)
			count(user.AccountID, proactiveGateLowScore)
			continue
		}
		// 是否发、发什么由模型综合事实判断；模型可以说“现在不合适”。
		key := fmt.Sprintf("%d/%s", user.AccountID, user.UserID)
		if last, ok := proactiveLastAsk.Load(key); ok && now.Sub(last.(time.Time)) < proactiveAskInterval {
			recordProactiveUserGate(user.AccountID, proactiveGateAskInterval)
			count(user.AccountID, proactiveGateAskInterval)
			continue
		}
		proactiveLastAsk.Store(key, now)
		recordProactivePassed(user.AccountID)
		count(user.AccountID, "passed")
		muteInfo := proactiveMuteFact(state, now)
		relationFact, lastChatFact := proactiveRelationFact(db, user.AccountID, user.UserID, now)
		sendIt, text, err := proactiveDecide(db, agentFor(user.AccountID), user.AccountID, user.UserID, reason, now, muteInfo, relationFact, lastChatFact)
		if err != nil {
			log.Printf("[oxyz-proactive] decide failed for %s: %v", user.UserID, err)
			recordProactiveExit(user.AccountID, proactiveExitDecideFailed)
			count(user.AccountID, proactiveExitDecideFailed)
			continue
		}
		if !sendIt {
			log.Printf("[oxyz-proactive] model declined for %s (score=%d reason=%s)", user.UserID, score, reason)
			recordProactiveExit(user.AccountID, proactiveExitDeclined)
			count(user.AccountID, proactiveExitDeclined)
			continue
		}
		if err := send(user.AccountID, user.UserID, text); err != nil {
			log.Printf("[oxyz-proactive] send failed for %s: %v", user.UserID, err)
			if bot := botFor(user.AccountID); bot != "" {
				_ = EnqueuePendingNotification(bot, user.UserID, text)
			}
			recordProactiveExit(user.AccountID, proactiveExitSendFailed)
			count(user.AccountID, proactiveExitSendFailed)
			continue
		}
		recordProactiveExit(user.AccountID, proactiveExitSent)
		count(user.AccountID, proactiveExitSent)
		state.Count++
		state.LastSent = now
		_ = db.SaveProactiveState(user.AccountID, user.UserID, state)
		log.Printf("[oxyz-proactive] sent to %s (score=%d reason=%s today=%d/%d)", user.UserID, score, reason, state.Count, state.Cap)
	}
}

// proactiveStreakAlive：昨天或今天活跃过，连续天数才算“仍在续”。
// 与 relationTouch 的归 1 条件（last_active_date != 昨天）互斥。
func proactiveStreakAlive(state store.RelationState, now time.Time) bool {
	if state.LastActiveDate == "" {
		// 旧数据/未知：保持既有语义（P1-10 既有验收用例不依赖该字段）。
		return true
	}
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	return state.LastActiveDate == today || state.LastActiveDate == yesterday
}

func proactiveScore(db *store.DB, accountID int64, userID string, now time.Time, dormant bool) (int, string) {
	score := 0
	reason := ""
	if events, err := db.ListZEventsSince(accountID, userID, now.AddDate(0, 0, -1).Format("2006-01-02"), "trigger"); err == nil {
		bestWeight := 0
		bestTitle := ""
		for _, event := range events {
			if !zEventActive(event, now) {
				continue
			}
			if event.Weight > bestWeight {
				bestWeight = event.Weight
				bestTitle = event.Title
			}
		}
		if bestWeight >= 2 {
			score += 4
			reason = bestTitle
		}
	}
	if relation, ok, _ := db.GetRelationState(accountID, userID); ok {
		// 只在“冲突后还没和解、且已过 24h”时给求和分；和解过（LastReconcileAt 更新）就不再+3。
		unreconciled := !relation.LastConflictAt.IsZero() && relation.LastReconcileAt.Before(relation.LastConflictAt)
		if unreconciled && now.Sub(relation.LastConflictAt) > 24*time.Hour {
			score += 3
			if reason == "" {
				reason = "还在为之前的争执别扭"
			}
		} else if relation.ActiveDays >= 6 && proactiveStreakAlive(relation, now) {
			score += 3
			if reason == "" {
				reason = "这几天聊得正顺，想接着说说"
			}
		} else if relation.StreakDays >= 3 && proactiveStreakAlive(relation, now) {
			// P1-10：+3 让“沉默≥6h＋连续≥3天”可独立触发，dormant 惩罚保持不变。
			// 但连续天数必须仍在续着（昨天/今天活跃过）；否则 relationTouch 会把它归 1，
			// 此时再给“想念”分＝用已断的连击奖励，两者必须互斥。
			score += 3
			if reason == "" {
				reason = "想找你说说话"
			}
		}
	}
	if dormant {
		// 太久没回应：只保留事件驱动，关闭“想你/求和”类触发。
		if score < proactiveEventMinScore {
			return 0, ""
		}
		score -= 2
	}
	return score, reason
}

func orNone(text string) string {
	if strings.TrimSpace(text) == "" {
		return "（无）"
	}
	return text
}

var proactiveLastAsk sync.Map

// proactiveDecide 让模型综合角色、状态与时间判断“现在发不发、发什么”；
// 返回 send=false 时今天可能一条都不发，这是允许的结果。
// proactiveRelationFact 只描述关系现状与最近两句对话，不替模型决定“该不该发”。
func proactiveRelationFact(db *store.DB, accountID int64, userID string, now time.Time) (string, string) {
	relationFact := ""
	if relation, ok, _ := db.GetRelationState(accountID, userID); ok {
		switch {
		case !relation.CooldownUntil.IsZero() && now.Before(relation.CooldownUntil):
			relationFact = "冷静期（刚冲突过）"
		case !relation.WarmUntil.IsZero() && now.Before(relation.WarmUntil):
			relationFact = "刚和好"
		default:
			relationFact = fmt.Sprintf("认识第%d天", relation.ActiveDays)
			if relation.StreakDays > 1 {
				relationFact += fmt.Sprintf("，连续%d天", relation.StreakDays)
			}
		}
		relationFact = truncateRunes(relationFact, 24)
	}
	lastChatFact := ""
	if lines, err := db.LastArchiveLines(accountID, userID, 2); err == nil {
		var parts []string
		for _, line := range lines {
			role := "他"
			if line.Role == "assistant" {
				role = "你"
			}
			text := truncateRunes(strings.TrimSpace(line.Text), 40)
			if text == "" {
				continue
			}
			parts = append(parts, role+"「"+text+"」")
		}
		lastChatFact = strings.Join(parts, "，")
	}
	return relationFact, lastChatFact
}

func proactiveDecide(db *store.DB, ag agent.Agent, accountID int64, userID, reason string, now time.Time, muteInfo, relationFact, lastChatFact string) (bool, string, error) {
	chatter, ok := ag.(agent.CleanChatter)
	if !ok || chatter == nil {
		return false, "", fmt.Errorf("模型不支持")
	}
	origin, _, _ := db.GetAgentOrigin(accountID, userID)
	zState, _, _ := db.GetZState(accountID, userID)
	yState, _, _ := db.GetYState(accountID, userID)
	gapText := ""
	if last, ok, _ := db.LastActivity(accountID, userID); ok {
		gapText = now.Sub(last).Round(time.Minute).String()
	}
	prompt := fmt.Sprintf(`判断现在是否适合主动给用户发一条微信。
角色设定：%s
此刻：%s，体力 %d；心情 %.1f，能量 %d
距上次互动：%s；当前时间：%s
可能的理由：%s
关系现状：%s
上次最后对话：%s
用户边界：%s
要求：
- 综合角色性格与当下状态判断“现在发是否自然”；如果会显得突兀、打扰或没必要，就选择不发。
- 用户说过“别烦我”不代表一定需要空间：结合上下文判断是真心想安静，还是情绪化口是心非、其实想要陪伴；前者不发，后者可以温和试探。
- 如果发，写一句话，40 字以内，像随手发的；不要解释理由、不要用引号、不提“主动”或系统。
- 只输出 JSON：{"send":true/false,"text":"…"}`,
		origin.BaseTags, zState.CurrentActivity, zState.PhysicalEnergy, yState.Valence, yState.Energy, gapText, now.Format("15:04"), reason,
		orNone(relationFact), orNone(lastChatFact), orNone(muteInfo))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, err := chatter.ChatClean(ctx, prompt)
	if err != nil {
		return false, "", err
	}
	var decision struct {
		Send bool   `json:"send"`
		Text string `json:"text"`
	}
	if err := parseJSONObject(raw, &decision); err != nil {
		return false, "", err
	}
	text := strings.TrimSpace(decision.Text)
	text = strings.Trim(text, "\"'“”")
	text = strings.SplitN(text, "\n", 2)[0]
	if !decision.Send || text == "" {
		return false, "", nil
	}
	return true, truncateRunes(text, 60), nil
}

var dndPhrases = []string{
	"别打扰我", "不要打扰我", "别烦我", "不要烦我", "让我静静", "想静静",
	"先别理我", "别理我", "先别找我", "等会再聊", "晚点再聊", "我忙完再找你",
}

// proactiveMuteFact 只描述“用户说过什么、什么时候说的”，不预判他是要空间还是口是心非。
// 超过 7 天的旧边界不再注入，避免把一时情绪当长期事实。
func proactiveMuteFact(state store.ProactiveState, now time.Time) string {
	if state.MuteReason == "" || state.MuteAt.IsZero() {
		return ""
	}
	age := now.Sub(state.MuteAt)
	if age < 0 || age > 7*24*time.Hour {
		return ""
	}
	return fmt.Sprintf("用户曾说过「%s」，发生在%s前", state.MuteReason, humanGap(age))
}

// detectDND 只识别“用户说了边界话”，不推算任何静默时长：说多久、算不算数由模型解释。
func detectDND(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", false
	}
	for _, phrase := range dndPhrases {
		if strings.Contains(trimmed, phrase) {
			return phrase, true
		}
	}
	return "", false
}

// recordDNDBoundary 把用户原话与时间记为事实，供主动消息判断；用户再开口即清除。
func (h *Handler) recordDNDBoundary(userID, text string) {
	if h.usage == nil {
		return
	}
	state, has, err := h.usage.GetProactiveState(h.AccountID(), userID)
	if err != nil {
		return
	}
	now := time.Now().In(h.timeLocation())
	if phrase, ok := detectDND(text); ok {
		state.MuteReason = strings.TrimSpace(text)
		state.MuteAt = now
		if !has {
			state.Day = now.Format("2006-01-02")
			state.Cap = proactiveDailyCapMax
		}
		if err := h.usage.SaveProactiveState(h.AccountID(), userID, state); err == nil {
			log.Printf("[oxyz-proactive] recorded boundary for %s (%s)", userID, phrase)
		}
		return
	}
	if has && state.MuteReason != "" {
		state.MuteReason = ""
		state.MuteAt = time.Time{}
		if err := h.usage.SaveProactiveState(h.AccountID(), userID, state); err == nil {
			log.Printf("[oxyz-proactive] cleared boundary for %s after user message", userID)
		}
	}
}
