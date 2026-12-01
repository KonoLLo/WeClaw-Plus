package messaging

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 关系系统对用户完全无感：只影响语气，不出现阶段名、EXP 或任何数值。
var relationStages = []string{"陌生", "认识", "熟络", "知己", "羁绊"}
var relationThresholds = []int{0, 60, 180, 400, 800}

// 阶段门槛只看普通微信用户自然会产生的正向信号：回来多少天（活跃天数）、
// 连续聊了几天（连续天数）、说过多少次生活/情绪（短句就算，不要求写长文）。
// 冲突、道歉、和解与单条长度都不参与升级条件。
var relationGates = []relationGate{
	{}, {}, {},
	{activeDays: 15, streakDays: 4, moments: 6, momentDays: 4},
	{activeDays: 45, streakDays: 10, moments: 20, momentDays: 12},
}

type relationGate struct {
	activeDays int
	streakDays int
	moments    int
	momentDays int
}

const (
	relationMaxExp          = 1000
	relationCoolingTime     = 24 * time.Hour
	relationWarmDuration    = 72 * time.Hour
	relationConflictWindow  = 72 * time.Hour
	relationDailyCap        = 60
	relationDailySoftCap    = 80
	relationTurnCap         = 10
	relationDormantGrace    = 3 * 24 * time.Hour
	relationDormantDaily    = 0.008
	relationDormantMaxDecay = 0.25
	relationReunionGap      = 7 * 24 * time.Hour
	relationReunionBonus    = 8
)

var (
	relationApologyWords   = []string{"对不起", "抱歉", "我错了", "别生气", "原谅我", "是我不好"}
	relationAffectionWords = []string{"喜欢你", "爱你", "想你", "么么", "抱抱"}
	relationCareWords      = []string{"还好吗", "累不累", "辛苦了", "早点睡", "注意休息", "多喝热水", "吃饭了吗", "晚安"}
	relationShareWords     = []string{"我今天", "我最近", "我感觉", "我跟你说", "我在想", "我有点", "睡不着", "好累", "难过", "焦虑", "开心"}
	relationMomentWords    = []string{"好累", "累死", "好烦", "加班", "老板", "考试", "面试", "生病", "发烧", "失眠", "睡不着", "难过", "委屈", "焦虑", "压力", "开心", "生日", "出差", "搬家"}
	relationStrongConflict = []string{"滚", "分手", "不要你了", "别理我", "废物", "去死"}
	relationMildConflict   = []string{"讨厌你", "烦死", "生气", "失望", "不想理你", "受够了"}
	relationQuotedMarkers  = []string{"说过", "他说", "她说", "上次说", "发了个", "你昨天说"}
)

type RelationManager struct {
	db      *store.DB
	loc     *time.Location
	enabled atomic.Bool
	mu      sync.Mutex
}

func NewRelationManager(db *store.DB, loc *time.Location) *RelationManager {
	if loc == nil {
		loc = time.Local
	}
	m := &RelationManager{db: db, loc: loc}
	m.enabled.Store(true)
	return m
}

func (m *RelationManager) SetEnabled(enabled bool) { m.enabled.Store(enabled) }

// SetRelationManager wires the relationship engine into the handler.
func (h *Handler) SetRelationManager(manager *RelationManager) {
	h.mu.Lock()
	h.relation = manager
	h.mu.Unlock()
}

func (m *RelationManager) Enabled() bool {
	if m == nil {
		return false
	}
	return m.enabled.Load()
}

func relationStageIndex(stage string) int {
	for i, name := range relationStages {
		if name == stage {
			return i
		}
	}
	return 0
}

func relationContains(text string, words []string) bool {
	for _, word := range words {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// scoreRelationTurn estimates how much one message should move the relation.
// It is rule-based on purpose: the score must not depend on the model's mood.
type relationTurn struct {
	gain     int
	apology  bool
	deep     bool
	moment   bool
	conflict int // 0 none, 1 mild, 2 strong
}

func scoreRelationTurn(text string, replied bool) relationTurn {
	var turn relationTurn
	trimmed := strings.TrimSpace(text)
	runes := utf8.RuneCountInString(trimmed)
	if runes == 0 {
		return turn
	}
	if relationContains(trimmed, relationApologyWords) {
		turn.apology = true
		return turn
	}
	if severity := relationConflictSeverity(trimmed, runes); severity > 0 {
		turn.conflict = severity
		return turn
	}

	gain := 0
	if runes >= 4 {
		gain++
	}
	if replied {
		gain++
	}
	if relationContains(trimmed, relationAffectionWords) {
		gain += 4
	}
	care := relationContains(trimmed, relationCareWords)
	if care {
		gain += 2
	}
	share := relationContains(trimmed, relationShareWords)
	if share && runes >= 8 {
		gain += 2
	}
	// 生活/情绪短句也会被记住："今天加班好累"就够了，不要求写长文。
	turn.moment = runes >= 4 && relationContains(trimmed, relationMomentWords)
	if (runes >= 60 && (share || care)) || runes >= 120 {
		turn.deep = true
		gain += 4
	}
	if gain > relationTurnCap {
		gain = relationTurnCap
	}
	turn.gain = gain
	return turn
}

// relationConflictSeverity only fires when the words point at the assistant.
// Ordinary complaints ("我今天有点生气") or quotes ("你昨天说滚") stay neutral.
func relationConflictSeverity(text string, runes int) int {
	if relationContains(text, relationQuotedMarkers) {
		return 0
	}
	directed := strings.Contains(text, "你") || strings.HasPrefix(text, "别") ||
		strings.HasPrefix(text, "给我") || runes <= 12
	for _, word := range relationStrongConflict {
		if strings.Contains(text, word) && directed {
			return 2
		}
	}
	for _, word := range relationMildConflict {
		if strings.Contains(text, word) && (strings.Contains(text, "你") ||
			strings.HasPrefix(text, "别") || strings.HasPrefix(text, "给我")) {
			return 1
		}
	}
	return 0
}

func relationGateOpen(index int, state store.RelationState) bool {
	if index <= 0 || index >= len(relationGates) {
		return true
	}
	gate := relationGates[index]
	if gate.activeDays > state.ActiveDays || gate.streakDays > state.StreakDays {
		return false
	}
	if gate.moments > state.Moments || gate.momentDays > state.MomentDays {
		return false
	}
	return true
}

func relationEffectiveStage(state store.RelationState) string {
	index := 0
	for i, threshold := range relationThresholds {
		if state.Exp >= threshold {
			index = i
		}
	}
	for index > 0 && !relationGateOpen(index, state) {
		index--
	}
	return relationStages[index]
}

func (m *RelationManager) cooling(state store.RelationState, now time.Time) bool {
	return !state.CooldownUntil.IsZero() && now.Before(state.CooldownUntil)
}

// Observe applies one chat turn to the relationship.
//
// The curve mirrors real familiarity rather than message count: gains are
// weighted by content (sharing, care, affection, deep talks), taper within a
// day, cap at relationDailyCap, and decay while apart. The last two stages also
// need time and depth spread over many days; conflict only moves the score and
// the tone, never the gates.
func (m *RelationManager) Observe(accountID int64, userID, text string, replied bool) {
	if m == nil || m.db == nil || !m.enabled.Load() || userID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state, exists, err := m.db.GetRelationState(accountID, userID)
	if err != nil {
		return
	}
	now := time.Now().In(m.loc)
	if !exists {
		state = store.RelationState{Stage: relationStages[0]}
	}
	stageBefore := relationStageIndex(state.Stage)

	today := now.Format("2006-01-02")
	if state.TodayDate != today {
		state.TodayDate = today
		state.TodayGain = 0
	}
	var gap time.Duration
	if !state.LastSeen.IsZero() {
		gap = now.Sub(state.LastSeen)
	}
	if gap > relationDormantGrace && state.Exp > 0 {
		days := gap.Hours()/24 - relationDormantGrace.Hours()/24
		decay := relationDormantDaily * days
		if decay > relationDormantMaxDecay {
			decay = relationDormantMaxDecay
		}
		state.Exp = int(float64(state.Exp)*(1-decay) + 0.5)
	}
	if state.LastActiveDate != today {
		yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
		if state.LastActiveDate == yesterday {
			state.StreakDays++
		} else {
			state.StreakDays = 1
		}
		state.ActiveDays++
		state.LastActiveDate = today
	}

	turn := scoreRelationTurn(text, replied)
	switch {
	case turn.conflict > 0:
		damage := 15
		if turn.conflict == 2 {
			damage = 45
		}
		state.Exp -= damage
		state.Conflicts++
		state.LastConflictAt = now
		if state.Exp < relationThresholds[stageBefore] && !m.cooling(state, now) {
			state.CooldownUntil = now.Add(relationCoolingTime)
		}
	case turn.apology:
		recentConflict := !state.LastConflictAt.IsZero() && now.Sub(state.LastConflictAt) < relationConflictWindow
		if m.cooling(state, now) || recentConflict {
			state.Exp += 25
			state.CooldownUntil = time.Time{}
			state.WarmUntil = now.Add(relationWarmDuration)
			if state.LastReconcileAt.Before(state.LastConflictAt) {
				state.Reconciliations++
				state.LastReconcileAt = now
			}
		} else {
			state.Exp += 3
		}
	default:
		recentConflict := !state.LastConflictAt.IsZero() && now.Sub(state.LastConflictAt) < relationConflictWindow
		if m.cooling(state, now) || recentConflict {
			// 冷战期间只要恢复正常聊天就算和解，不要求用户道歉；和解只影响语气。
			state.CooldownUntil = time.Time{}
			state.WarmUntil = now.Add(relationWarmDuration)
			if state.LastReconcileAt.Before(state.LastConflictAt) {
				state.Reconciliations++
				state.LastReconcileAt = now
			}
		}
		gain := turn.gain
		if gain > 0 && !state.WarmUntil.IsZero() && now.Before(state.WarmUntil) {
			gain *= 2
		}
		if gain > 0 {
			if state.TodayGain >= relationDailyCap {
				gain = 0
			} else {
				factor := 1 - float64(state.TodayGain)/float64(relationDailySoftCap)
				if factor < 0.2 {
					factor = 0.2
				}
				gain = int(float64(gain)*factor + 0.5)
				if gain < 1 {
					gain = 1
				}
				if state.TodayGain+gain > relationDailyCap {
					gain = relationDailyCap - state.TodayGain
				}
			}
		}
		if gap >= relationReunionGap {
			gain += relationReunionBonus
		}
		state.Exp += gain
		state.TodayGain += gain
		if turn.deep {
			state.DeepTalks++
			if state.LastDeepDate != today {
				state.DeepDays++
				state.LastDeepDate = today
			}
		}
		if turn.moment {
			state.Moments++
			if state.LastMomentDate != today {
				state.MomentDays++
				state.LastMomentDate = today
			}
		}
	}

	if state.Exp < 0 {
		state.Exp = 0
	}
	if state.Exp > relationMaxExp {
		state.Exp = relationMaxExp
	}
	if !state.CooldownUntil.IsZero() && now.After(state.CooldownUntil) {
		state.CooldownUntil = time.Time{}
	}
	state.Stage = relationEffectiveStage(state)
	state.LastExp = state.Exp
	state.LastSeen = now
	_ = m.db.SetRelationState(accountID, userID, state)
}

// ToneHint returns the hidden prompt line for the current relationship mood.
func (m *RelationManager) ToneHint(accountID int64, userID string) string {
	return m.hint(accountID, userID, true)
}

// MoodHint returns only the situational line (cooling / just reconciled) and
// never the stage advice. Used when the user wrote their own persona, so the
// relationship layer cannot fight the character they configured.
func (m *RelationManager) MoodHint(accountID int64, userID string) string {
	return m.hint(accountID, userID, false)
}

func (m *RelationManager) hint(accountID int64, userID string, includeStage bool) string {
	if m == nil || m.db == nil || !m.enabled.Load() || userID == "" {
		return ""
	}
	state, ok, err := m.db.GetRelationState(accountID, userID)
	if err != nil || !ok {
		return ""
	}
	now := time.Now().In(m.loc)
	// 只给事实，不给“该用什么语气”的指令；怎么表现由模型结合人设决定。
	if m.cooling(state, now) {
		return "【关系事实：你们刚发生过冲突，目前处在冷静期】"
	}
	if !state.WarmUntil.IsZero() && now.Before(state.WarmUntil) {
		return "【关系事实：你们刚和好不久】"
	}
	if !includeStage {
		return ""
	}
	return "【关系事实：当前阶段：" + state.Stage + "】"
}

// Status is the admin-only diagnostic string.
func (m *RelationManager) Status(accountID int64, userID string) string {
	if m == nil || m.db == nil {
		return "关系系统未启用。"
	}
	state, ok, err := m.db.GetRelationState(accountID, userID)
	if err != nil {
		return "读取关系状态失败：" + err.Error()
	}
	if !ok {
		return "关系状态：陌生（EXP 0）。"
	}
	now := time.Now().In(m.loc)
	line := fmt.Sprintf("关系状态：%s（EXP %d，今天 +%d/%d）", state.Stage, state.Exp, state.TodayGain, relationDailyCap)
	if m.cooling(state, now) {
		line += fmt.Sprintf("；冷静期至 %s", state.CooldownUntil.In(m.loc).Format("2006-01-02 15:04"))
	} else if !state.WarmUntil.IsZero() && now.Before(state.WarmUntil) {
		line += "；和好期（收益翻倍）"
	}
	index := relationStageIndex(state.Stage)
	if next := index + 1; next < len(relationGates) {
		gate := relationGates[next]
		parts := []string{}
		if gate.activeDays > 0 {
			parts = append(parts, fmt.Sprintf("活跃天数 %d/%d", state.ActiveDays, gate.activeDays))
		}
		if gate.streakDays > 0 {
			parts = append(parts, fmt.Sprintf("连续天数 %d/%d", state.StreakDays, gate.streakDays))
		}
		if gate.moments > 0 {
			parts = append(parts, fmt.Sprintf("生活/情绪分享 %d/%d（%d/%d 天）",
				state.Moments, gate.moments, state.MomentDays, gate.momentDays))
		}
		if len(parts) > 0 {
			line += "；下一阶段还需 " + strings.Join(parts, "、")
		} else if next < len(relationThresholds) {
			line += fmt.Sprintf("；距下一阶段还差 %d 分", relationThresholds[next]-state.Exp)
		}
	}
	return line
}

// handleRelationCommand is admin-only; normal users fall through to the model
// so the feature stays invisible.
func (h *Handler) handleRelationCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/relation" && !strings.HasPrefix(trimmed, "/relation ") {
		return false
	}
	if !h.AccountPolicy().Admin {
		return false
	}
	reply := "关系系统未启用。"
	if h.relation != nil {
		userID := h.dataUser(msg.FromUserID)
		if strings.TrimSpace(strings.TrimPrefix(trimmed, "/relation")) == "reset" {
			if err := h.relation.db.DeleteRelationState(h.AccountID(), userID); err != nil {
				reply = "重置关系状态失败：" + err.Error()
			} else {
				reply = "已重置该用户的关系状态（陌生，EXP 0）。"
			}
		} else {
			reply = h.relation.Status(h.AccountID(), userID)
		}
	}
	h.sendBridgeText(ctx, client, msg, reply, clientID)
	return true
}
