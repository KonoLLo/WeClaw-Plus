package messaging

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	reflectionTick     = 10 * time.Minute
	reflectionMaxLines = 2000
	reflectionRetry1   = 10 * time.Minute
	reflectionRetry2   = 30 * time.Minute
	reflectionRetry3   = 60 * time.Minute
	reflectionMaxTries = 3

	signalHighlightRetention         = 30 * 24 * time.Hour
	signalHighlightConsumedRetention = 180 * 24 * time.Hour
)

type reflectionWindow struct {
	kind  string
	key   string
	start time.Time
	end   time.Time
	dueAt time.Time
}

// ReflectionManager runs the day → week → month reflection chain on a single
// serial goroutine. It reads archives through a dedicated read-only handle so
// the writer pool is never held by long scans.
type ReflectionManager struct {
	db       *store.DB
	readDB   *store.DB
	memory   *MemoryStore
	agentFor func(accountID int64) agent.Agent
	botFor   func(accountID int64) string
	loc      *time.Location
	budget   int
}

// NewReflectionManager routes model calls and failure notices through
// per-account lookups so one account never uses another's agent or bot.
func NewReflectionManager(db, readDB *store.DB, memory *MemoryStore, agentFor func(accountID int64) agent.Agent, botFor func(accountID int64) string, loc *time.Location, dailyBudget int) *ReflectionManager {
	if loc == nil {
		loc = time.Local
	}
	if dailyBudget <= 0 {
		dailyBudget = 20000
	}
	if agentFor == nil {
		agentFor = func(int64) agent.Agent { return nil }
	}
	if botFor == nil {
		botFor = func(int64) string { return "" }
	}
	return &ReflectionManager{db: db, readDB: readDB, memory: memory, agentFor: agentFor, botFor: botFor, loc: loc, budget: dailyBudget}
}

func (m *ReflectionManager) Start(ctx context.Context) {
	if m == nil || m.db == nil || m.readDB == nil {
		return
	}
	m.tick()
	ticker := time.NewTicker(reflectionTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tick()
		}
	}
}

// tick runs day, week and month serially for each user; a slow day pass delays
// (never races) the week and month passes.
func (m *ReflectionManager) tick() {
	m.tickAt(time.Now().In(m.loc))
}

// tickAt admits an injected clock for tests. Besides the current day/week/month
// candidates it replays historical day windows that are still pending/failed
// with attempts < 3 (P1-31): /复盘 retry resets attempts but a key that already
// left dayWindow's single "yesterday" candidate would otherwise never run again.
func (m *ReflectionManager) tickAt(now time.Time) {
	users, err := m.db.ListArchiveUsers()
	if err != nil {
		log.Printf("[reflection] list users: %v", err)
		return
	}
	today := now.Format("2006-01-02")
	disabled, err := m.db.DisabledAccountIDs()
	if err != nil {
		log.Printf("[reflection] account status unavailable; skipping round: %v", err)
		return
	}
	for _, user := range users {
		if disabled[user.AccountID] {
			_ = m.db.IncrAccountCounter(today, user.AccountID, "background.disabled_skip", 1)
			continue
		}
		seen := make(map[string]struct{}, 3)
		for _, window := range []reflectionWindow{
			m.dayWindow(now),
			m.weekWindow(now),
			m.monthWindow(now),
		} {
			seen[reflectionWindowID(window.kind, window.key)] = struct{}{}
			if window.start.IsZero() || now.Before(window.dueAt) {
				continue
			}
			m.runDue(user, window, now)
			time.Sleep(50 * time.Millisecond)
		}
		keys, err := m.db.ListDueReflectionDayKeys(user.AccountID, user.UserID, now)
		if err != nil {
			log.Printf("[reflection] list due historical days failed for %s: %v", user.UserID, err)
			continue
		}
		for _, key := range keys {
			if _, ok := seen[reflectionWindowID("day", key)]; ok {
				continue
			}
			window, ok := m.dayWindowByKey(key)
			if !ok || now.Before(window.dueAt) {
				continue
			}
			m.runDue(user, window, now)
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func reflectionWindowID(kind, key string) string { return kind + "\x00" + key }

// dayWindowByKey rebuilds a historical day window from its period key.
// dueAt uses the same 03:00 rule as dayWindow (the day after the period ends).
func (m *ReflectionManager) dayWindowByKey(key string) (reflectionWindow, bool) {
	start, err := time.ParseInLocation("2006-01-02", key, m.loc)
	if err != nil {
		return reflectionWindow{}, false
	}
	end := start.AddDate(0, 0, 1)
	return reflectionWindow{kind: "day", key: key, start: start, end: end, dueAt: end.Add(3 * time.Hour)}, true
}

func (m *ReflectionManager) dayWindow(now time.Time) reflectionWindow {
	target := now.AddDate(0, 0, -1)
	start := time.Date(target.Year(), target.Month(), target.Day(), 0, 0, 0, 0, m.loc)
	dueAt := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, m.loc)
	return reflectionWindow{kind: "day", key: start.Format("2006-01-02"), start: start, end: start.AddDate(0, 0, 1), dueAt: dueAt}
}

func (m *ReflectionManager) weekWindow(now time.Time) reflectionWindow {
	weekday := int(now.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	monday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, m.loc).AddDate(0, 0, -(weekday - 1))
	start := monday.AddDate(0, 0, -7)
	isoYear, isoWeek := start.ISOWeek()
	return reflectionWindow{
		kind:  "week",
		key:   fmt.Sprintf("%d-W%02d", isoYear, isoWeek),
		start: start,
		end:   monday,
		dueAt: monday.Add(3*time.Hour + 30*time.Minute),
	}
}

func (m *ReflectionManager) monthWindow(now time.Time) reflectionWindow {
	firstThisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, m.loc)
	start := firstThisMonth.AddDate(0, -1, 0)
	return reflectionWindow{kind: "month", key: start.Format("2006-01"), start: start, end: firstThisMonth, dueAt: firstThisMonth.Add(4 * time.Hour)}
}

func (m *ReflectionManager) runDue(user store.ArchiveUser, window reflectionWindow, now time.Time) {
	state, exists, err := m.db.GetReflectionState(user.AccountID, user.UserID, window.kind, window.key)
	if err != nil {
		log.Printf("[reflection] state read failed: %v", err)
		return
	}
	if exists {
		if state.Status == "done" {
			return
		}
		if state.Attempts >= reflectionMaxTries {
			return
		}
		if !state.NextRetryAt.IsZero() && now.Before(state.NextRetryAt) {
			return
		}
	} else {
		// Preserve a durable pending window before invoking the model. A
		// restart or failed final write must not silently lose yesterday's work.
		if err := m.db.SetReflectionState(user.AccountID, user.UserID, window.kind, window.key, "pending", 0, time.Time{}, ""); err != nil {
			log.Printf("[reflection] could not save pending window; no model call: %v", err)
			return
		}
	}
	m.execute(user, window)
}

func (m *ReflectionManager) execute(user store.ArchiveUser, window reflectionWindow) {
	m.executeAt(user, window, time.Now().In(m.loc))
}

func (m *ReflectionManager) executeAt(user store.ArchiveUser, window reflectionWindow, now time.Time) {
	if !m.reflectionAccountAllowed(user.AccountID) {
		return
	}
	// 复盘 03:00 早于夜间生命周期 04:00。这里先自己推进一次，
	// 使当天到期事件在快照读点（oxyz.go 的生活事实装配）之前可见；
	// 复盘本身不读生活事件事实。
	advanceZEventLifecycle(m.db, user.AccountID, user.UserID, now)
	if window.kind == "day" {
		pendingCutoff := now.Add(-signalHighlightRetention)
		consumedCutoff := now.Add(-signalHighlightConsumedRetention)
		if purged, err := m.db.PurgeStaleSignalHighlights(user.AccountID, user.UserID, pendingCutoff, consumedCutoff); err != nil {
			log.Printf("[reflection] purge stale highlights failed for %s: %v", user.UserID, err)
		} else if purged > 0 {
			log.Printf("[reflection] purged %d stale highlight(s) for %s", purged, user.UserID)
		}
	}
	lines, err := m.readDB.ArchiveLinesSince(user.AccountID, user.UserID, window.start, window.end, reflectionMaxLines)
	if err != nil {
		log.Printf("[reflection] archive read failed: %v", err)
		m.fail(user, window, "读取原话失败", now)
		return
	}
	// 高光只在日复盘消费；模型失败时保持 consumed=0，第二天继续重试。
	var highlights []store.SignalHighlight
	if window.kind == "day" {
		if pending, err := m.db.ListPendingSignalHighlights(user.AccountID, user.UserID, 10); err == nil {
			highlights = pending
		} else {
			log.Printf("[reflection] read highlights failed for %s: %v", user.UserID, err)
			m.fail(user, window, "读取待复盘内容失败", now)
			return
		}
	}
	if len(lines) == 0 && len(highlights) == 0 {
		m.complete(user, window, nil, now)
		return
	}
	if m.memory == nil {
		m.fail(user, window, "记忆存储未就绪", now)
		return
	}
	chatter, ok := m.agentFor(user.AccountID).(interface {
		ChatClean(ctx context.Context, message string) (string, error)
	})
	if !ok || chatter == nil {
		m.fail(user, window, "账号模型未就绪", now)
		return
	}
	existing := m.memory.List(user.UserID)
	transcript := formatReflectionTranscript(lines)
	if transcript == "" {
		transcript = "（当天没有聊天记录）"
	}
	prompt := buildReflectionPrompt(window.kind, window.key, transcript, existing, highlights)
	if agent.EstimateTokens(prompt) > m.budget {
		m.fail(user, window, fmt.Sprintf("复盘预算不足（>%d tokens）", m.budget), now)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	raw, err := chatter.ChatClean(ctx, prompt)
	if err != nil {
		m.fail(user, window, "复盘模型失败", now)
		return
	}
	facts, err := parseMemoryLearnOutput(raw)
	if err != nil {
		m.fail(user, window, "复盘结果不可用", now)
		return
	}
	// Account may have been disabled while generation was in progress.
	if !m.reflectionAccountAllowed(user.AccountID) {
		return
	}
	saved := 0
	reject := map[string]int{}
	for _, fact := range facts {
		if !m.reflectionAccountAllowed(user.AccountID) {
			return
		}
		entry, _, err := m.memory.UpsertAuto(user.UserID, fact)
		if err != nil {
			switch {
			case errors.Is(err, ErrMemoryEmpty):
				reject["empty"]++
			case errors.Is(err, ErrMemoryTooLong):
				reject["too_long"]++
			case errors.Is(err, ErrMemorySecret):
				reject["secret_or_instruction"]++
			case errors.Is(err, ErrMemoryFull):
				reject["full"]++
			default:
				// Unexpected persistence errors are not policy rejections.
				// Some earlier facts may already be durable; do not consume
				// input or mark this window complete. Existing deduplication
				// handles exact facts if the same extraction is retried.
				log.Printf("[reflection] fact save failed after %d successful writes: %v", saved, err)
				m.fail(user, window, "记忆保存失败，复盘未完成", now)
				return
			}
			continue
		}
		saved++
		if tag := normalizeEmotionTag(fact.EmotionTag); tag != "" {
			if err := m.db.SetMemoryEmotionTag(user.AccountID, user.UserID, entry.ID, tag); err != nil {
				log.Printf("[reflection] emotion tag save failed: %v", err)
				m.fail(user, window, "记忆附属信息保存失败，复盘未完成", now)
				return
			}
		}
	}
	ids := make([]int64, 0, len(highlights))
	for _, item := range highlights {
		ids = append(ids, item.ID)
	}
	if !m.complete(user, window, ids, now) {
		return
	}
	log.Printf("[reflection] %s %s for %s: lines=%d highlights=%d facts=%d saved=%d reject_empty=%d reject_too_long=%d reject_secret_or_instruction=%d reject_full=%d",
		window.kind, window.key, user.UserID, len(lines), len(highlights), len(facts), saved,
		reject["empty"], reject["too_long"], reject["secret_or_instruction"], reject["full"])
}

func (m *ReflectionManager) reflectionAccountAllowed(accountID int64) bool {
	account, exists, err := m.db.GetAccount(accountID)
	if err != nil {
		log.Printf("[reflection] account status unavailable: %v", err)
		return false
	}
	return exists && account.Status != "disabled"
}

func (m *ReflectionManager) complete(user store.ArchiveUser, window reflectionWindow, ids []int64, now time.Time) bool {
	if !m.reflectionAccountAllowed(user.AccountID) {
		return false
	}
	if err := m.db.CompleteReflection(user.AccountID, user.UserID, window.kind, window.key, ids); err != nil {
		log.Printf("[reflection] completion transaction failed: %v", err)
		m.fail(user, window, "复盘终态保存失败，待复盘内容未标记完成", now)
		return false
	}
	return true
}

func (m *ReflectionManager) fail(user store.ArchiveUser, window reflectionWindow, reason string, now time.Time) {
	state, exists, err := m.db.GetReflectionState(user.AccountID, user.UserID, window.kind, window.key)
	if err != nil {
		log.Printf("[reflection] failed to read retry state; no failure notice: %v", err)
		return
	}
	attempts := 0
	if exists {
		if state.Status == "done" || state.Attempts >= reflectionMaxTries {
			return
		}
		attempts = state.Attempts
	}
	attempts++
	var delay time.Duration
	switch attempts {
	case 1:
		delay = reflectionRetry1
	case 2:
		delay = reflectionRetry2
	default:
		delay = reflectionRetry3
	}
	if err := m.db.SetReflectionState(user.AccountID, user.UserID, window.kind, window.key, "failed", attempts, now.Add(delay), reason); err != nil {
		log.Printf("[reflection] could not persist retry state; no failure notice: %v", err)
		return
	}
	log.Printf("[reflection] %s %s for %s failed (attempt %d): %s", window.kind, window.key, user.UserID, attempts, reason)
	if attempts >= reflectionMaxTries && m.reflectionAccountAllowed(user.AccountID) {
		rawUser := rawUserFromScoped(user.UserID)
		botID := ""
		if m.botFor != nil {
			botID = m.botFor(user.AccountID)
		}
		if botID != "" && rawUser != "" {
			text := fmt.Sprintf("记忆复盘连续失败 %d 次（%s %s）：%s\n\n回复 /复盘 retry 重试。", attempts, window.kind, window.key, reason)
			if err := EnqueuePendingNotification(botID, rawUser, text); err != nil {
				log.Printf("[reflection] enqueue notice failed: %v", err)
			}
		}
	}
}

func rawUserFromScoped(userID string) string {
	if idx := strings.Index(userID, "/user:"); idx >= 0 {
		return userID[idx+len("/user:"):]
	}
	return userID
}

func reflectionKindLabel(kind string) string {
	switch kind {
	case "day":
		return "日"
	case "week":
		return "周"
	case "month":
		return "月"
	default:
		return kind
	}
}

func reflectionStatusLabel(status string) string {
	switch status {
	case "done":
		return "已完成"
	case "failed":
		return "失败"
	case "pending":
		return "待重试"
	default:
		return status
	}
}

// reflectionRetryReceipt must describe what tickAt actually does: historical
// day windows are replayed, and zero reset means nothing will be retried.
func reflectionRetryReceipt(count int64) string {
	if count == 0 {
		return "没有失败中的复盘任务。"
	}
	return fmt.Sprintf("已重置 %d 条失败任务，下一轮复盘会自动重跑（含历史日窗）。", count)
}

func formatReflectionTranscript(lines []store.ArchiveHit) string {
	var b strings.Builder
	for _, line := range lines {
		role := "用户"
		if line.Role == "assistant" {
			role = "助手"
		}
		text := strings.TrimSpace(line.Text)
		if text == "" {
			continue
		}
		fmt.Fprintf(&b, "%s %s：%s\n", line.CreatedAt.In(time.Local).Format("01-02 15:04"), role, truncateRecallSnippet(text))
		if b.Len() > 12000 {
			break
		}
	}
	return b.String()
}

func buildReflectionPrompt(kind, periodKey, transcript string, existing []MemoryEntry, highlights []store.SignalHighlight) string {
	label := map[string]string{"day": "当天", "week": "这一周", "month": "这个月"}[kind]
	highlightSection := ""
	if len(highlights) > 0 {
		var b strings.Builder
		b.WriteString("\n关键时刻（用户在你状态不好时的关心/解决，或攻击/冷落；可能发生在某条事件链上，也可能只是当时的低落）：\n")
		for _, item := range highlights {
			fmt.Fprintf(&b, "- [%d] %s %s：%s\n", item.ID, item.CreatedAt.In(time.Local).Format("01-02 15:04"),
				item.Signal, truncateRecallSnippet(item.UserText))
		}
		b.WriteString("- 这些片段只在确实形成值得长期记住的关系事实时才写入 memories（如用户在你难受时的固定照顾方式）；普通的单句安慰仍按 event 处理，不要写“她很感动/她被治愈”这类系统结论。\n")
		highlightSection = b.String()
	}
	return fmt.Sprintf(`你是长期记忆整理器。下面是用户与助手在%s（%s）的聊天摘录。请提炼 1-3 条值得长期记住的记忆。

规则：
- 单次行为只能记为 event，禁止改写成偏好；“今天吃了冰淇淋”不等于“喜欢冰淇淋”。
- 偏好需明确表述或多次出现；偏好可以有多条（冰淇淋、棉花糖各一条），不得合并。
- 关系类事实（关系变化、约定、默契、她为用户做了什么）：只要用户没有明确否认，就记为双方共同事实，basis 用 explicit/behavior，永久保留；用户回“嗯/哦/好/行/随便/谢谢”等接受性回应视为接受。
- 关系类事实的明确否认（“我没有/才不是/别说了/我没说过”）：不写。
- 若用户的回复与关系事件无关（如另起话题、只说自身状态），不算接受，按单方面叙事处理。
- 指责/因果归因类（“都怪你把X弄乱了”“是你弄坏的”）：只有用户明确承认才写；用户只回“嗯/哦/随便”不构成承认，不写。
- 单方面叙事（用户完全没参与、没有接受性回应）：可记 event，basis 填 assistant_only，只保留 3 天；assistant_only 只能用于这类，不得用于关系类或用户做过的事。
- 用户做过某事的描述（如“用户把X弄乱了”）：只有用户原话明确说过或做过，才能写成 explicit/behavior；仅助手台词中出现时不写。
- basis=inferred 只能由用户原话或用户多次行为推断，不能来自助手行；不得从助手的列举、建议、抱怨中推断用户偏好或行为。
- 用户明确说出的偏好/事实（喜好、过敏、所在地等）按原规则逐条提取，不受归属规则影响；多条不得只留一条。
- 示例：用户说“我讨厌香菜”→可记“用户不喜欢香菜”；用户说“我在湖北”→可记“用户在湖北”；助手“我们约好周末去看海”+用户“好”→记“两人约定周末看海”，永久；同一句+用户“随便”→仍算接受，同记永久；同一句+用户“才没有”→不写；助手“我帮你把机房收拾好了”+用户“嗯”→记“她帮用户收拾了机房”，永久；助手“我给你留了饭团”+用户“今天好累”→用户没有接受，按 assistant_only，只留 3 天；助手“都怪你把机房弄坏了”+用户“嗯”→不写“用户弄坏机房”；助手“我给你留了饭团”+用户“谢谢”→记“她给用户留了饭团”，永久。
- 每条给一个 emotion_tag（委屈/开心/愤怒/平静/焦虑/难过，选最贴近的）。
- 输出 JSON：{"memories":[{"text":"…","emotion_tag":"平静","category":"profile|work|note","layer":"profile|fact|event","basis":"explicit|behavior|inferred|assistant_only","confidence":0.6,"occurrences":1,"replaces_id":0}]}
- 没有值得记的就输出 {"memories":[]}；只输出 JSON，不要解释。
%s
已有记忆：
%s

聊天摘录：
%s`, label, periodKey, highlightSection, formatMemoryForExtraction(existing), transcript)
}

// SetReflectionManager wires the scheduler into the handler for /mem reflect.
func (h *Handler) SetReflectionManager(manager *ReflectionManager) {
	h.mu.Lock()
	h.reflection = manager
	h.mu.Unlock()
}

// DefaultAgent exposes the current default agent to background services.
func (h *Handler) DefaultAgent() agent.Agent { return h.getDefaultAgent() }

// handleReflectCommand serves /mem reflect status|retry.
func (h *Handler) handleReflectCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	// 单入口取参数：CutPrefix 前缀不匹配即 ok=false，
	// 不像 TrimPrefix 那样原样返回整串（裸命令会被自己覆盖成 "/mem reflect"）。
	rest, ok := strings.CutPrefix(strings.ToLower(trimmed), "/mem reflect")
	if !ok {
		rest, ok = strings.CutPrefix(trimmed, "/记忆 reflect")
		if !ok {
			return false
		}
	}
	arg := strings.TrimSpace(rest)
	userID := h.dataUser(msg.FromUserID)
	reply := ""
	switch strings.ToLower(arg) {
	case "status", "状态", "":
		if h.usage == nil {
			reply = "记忆复盘未启用。"
			break
		}
		rows, err := h.usage.ListReflectionStates(h.AccountID(), userID, 8)
		if err != nil {
			reply = "读取复盘状态失败：" + err.Error()
			break
		}
		if len(rows) == 0 {
			reply = "还没有复盘记录。"
			break
		}
		var b strings.Builder
		b.WriteString("最近复盘：\n")
		sort.SliceStable(rows, func(i, j int) bool {
			order := map[string]int{"day": 0, "week": 1, "month": 2}
			if order[rows[i].Kind] != order[rows[j].Kind] {
				return order[rows[i].Kind] < order[rows[j].Kind]
			}
			return rows[i].PeriodKey > rows[j].PeriodKey
		})
		for _, row := range rows {
			fmt.Fprintf(&b, "%s %s：%s", reflectionKindLabel(row.Kind), row.PeriodKey, reflectionStatusLabel(row.Status))
			if row.Attempts > 0 {
				fmt.Fprintf(&b, "（已试 %d 次）", row.Attempts)
			}
			if row.LastError != "" && row.Status != "done" {
				fmt.Fprintf(&b, " — %s", truncateRecallSnippet(row.LastError))
			}
			b.WriteString("\n")
		}
		b.WriteString("失败任务可回复 /复盘 retry 重置。")
		reply = b.String()
	case "retry", "重试":
		if h.usage == nil {
			reply = "记忆复盘未启用。"
			break
		}
		count, err := h.usage.ResetReflectionFailures(h.AccountID(), userID)
		if err != nil {
			reply = "重置失败：" + err.Error()
			break
		}
		reply = reflectionRetryReceipt(count)
	default:
		reply = "用法：/复盘 查看状态；/复盘 retry 重置失败任务。"
	}
	h.sendBridgeText(ctx, client, msg, reply, clientID)
	return true
}
