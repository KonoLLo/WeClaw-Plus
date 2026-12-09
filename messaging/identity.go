package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 批 13B R-1/R-2/R-7：运行时身份的唯一可调用入口。
//
// 收口前的形状（P0-9／P1-24 的公共根）：
//   - 账号人设原文在**构造期**写进 `config.AgentConfig.SystemPrompt`，进 system 段；
//   - 提炼出来的 `agent_origin` 又作为快照 O: 节进 user 前缀；
//   - `SetSystemPromptProvider` 全仓零调用点 ⇒ 提炼适配版在 system 段这条路上根本没接。
//     ⇒ 同一账号同时挂着两份可调用身份来源，而 `persona_set=0` 的账号两份都是空的。
//
// 现在只有一份：agent 侧 `systemIdentityText(conversationID)` 取 provider，provider 只有
// `Handler.identityForUser` 一个实现；它按来源优先级**单选**一条，并在每次取用后打点，
// 让"是哪个账号哪条来源"可回答（A14）。

const (
	// identitySourceOrigin：提炼适配版（唯一正式来源）。
	identitySourceOrigin = "origin_adapted"
	// identitySourceStatic：提炼没跑成／素材太短时的静态适配兜底（只截完整句，不搬整段原文）。
	identitySourceStatic = "derive_failed_static"
	// identitySourceNone：既没 origin 也没人设素材（persona_set=0 的老账号）。
	identitySourceNone = "none"
)

const (
	// identitySystemCap 是身份段进 system 时的**截断搜索点**，不是输出上限（13C §五之 1 的口径更正）：
	// 整句截断允许向后排 ≤identityBoundarySlack(60) 找句末标点，静态兜底还要再加 11 rune 的标记，
	// 所以实际最长＝origin 版 ≤320 rune、静态版 ≤331 rune（实测：标记 33 字节／11 rune）。
	// 定值依据：900 字人设整段喂进去＝每回合 +2250 token（台账 §83.4，代码推导口径）；
	// 上线冒烟要用 prompt-dump 的 `[identity] … runes=` 打点量 p50/p95 再定，不看这里的字面量。
	identitySystemCap = 260
	// identityStaticMarker 标明这一段**没经过提炼**，方便 prompt-dump 里一眼认出兜底路径。
	identityStaticMarker = "【人设素材（未提炼）】"
)

// identityForUser 返回本轮进提示词的身份文本与其来源标签。conversationID 在聊天主链路里
// 就是 `account:N/user:M` scope（handler 用 `h.dataUser` 后的值调 agent.Chat）。
func (h *Handler) identityForUser(conversationID string) (string, string) {
	if h == nil {
		return "", identitySourceNone
	}
	accountID := h.AccountID()
	if h.usage != nil {
		if origin, ok, err := h.usage.GetAgentOrigin(accountID, conversationID); err == nil && ok {
			if text := originIdentityText(origin); text != "" {
				log.Printf("[identity] account_id=%d conversation=%s source=%s runes=%d",
					accountID, conversationID, identitySourceOrigin, utf8.RuneCountInString(text))
				return text, identitySourceOrigin
			}
		} else if err != nil {
			log.Printf("[identity] account_id=%d conversation=%s origin read failed: %v", accountID, conversationID, err)
		}
	}
	if persona := strings.TrimSpace(h.personaMaterial()); persona != "" {
		text := staticIdentityText(persona)
		log.Printf("[identity] account_id=%d conversation=%s source=%s runes=%d",
			accountID, conversationID, identitySourceStatic, utf8.RuneCountInString(text))
		return text, identitySourceStatic
	}
	return "", identitySourceNone
}

// personaMaterial 是"人设原文"这个**素材**的唯一读取口。
// 它只喂提炼与静态兜底，不得被直接拼进任何提示词——那是 R-1 判违规的形状。
func (h *Handler) personaMaterial() string {
	h.mu.RLock()
	get := h.getPersona
	h.mu.RUnlock()
	if get == nil {
		return ""
	}
	return get()
}

// systemPromptForConversation 是交给 agent 的唯一 provider 实现（R-5：把 `SetSystemPromptProvider`
// 从"零调用点"接成"每账号装配一次"）。摘掉 attachIdentityProvider 的调用 ⇒ 身份退回构造期原文
// ⇒ N13B-03 红。
func (h *Handler) systemPromptForConversation(conversationID string) string {
	text, _ := h.identityForUser(conversationID)
	return text
}

// attachIdentityProvider 把唯一身份入口接到 HTTP agent 上。ACP/CLI 型 agent 不实现
// 该方法，身份仍走构造期 SystemPrompt，这条残留在交付文档里单独报。
func (h *Handler) attachIdentityProvider(ag agent.Agent) {
	setter, ok := ag.(interface {
		SetSystemPromptProvider(func(string) string)
	})
	if !ok || setter == nil {
		return
	}
	setter.SetSystemPromptProvider(h.systemPromptForConversation)
}

// requestOriginRefresh 在 `/人设` 写完之后立刻把 origin 拉到与当前素材一致（R-3）。
// 不等用户下一条消息：只挂 ensureOriginFromPersona 在聊天链路上＝"改了要再发一条才生效"。
func (h *Handler) requestOriginRefresh(rawUserID string) {
	h.ensureOriginFromPersona(h.dataUser(rawUserID))
}

type originLine struct {
	field string
	text  string
}

const (
	originLineIdentity = "identity"
	originLineTraits   = "traits"
	originLineTone     = "tone"
	originLineWorld    = "world"
	originLineAnchors  = "anchors"
	originLineCoreFear = "core_fear"
)

// originIdentityLines 是身份字段的唯一来源：system 拼接和 /人设 视图都从这里取。
func originIdentityLines(origin store.AgentOrigin) []originLine {
	view, evolved, anchors := parseOriginView(origin.BaseTags, origin.EvolvedTraits)
	if len(anchors) == 0 && origin.AbsoluteAnchors != "" {
		var list []string
		if json.Unmarshal([]byte(origin.AbsoluteAnchors), &list) == nil {
			anchors = list
		}
	}
	var world struct {
		Race     string   `json:"race"`
		Weakness string   `json:"weakness"`
		Traits   []string `json:"traits"`
	}
	_ = json.Unmarshal([]byte(origin.WorldDict), &world)

	var lines []originLine
	if identity := strings.TrimSpace(strings.Join([]string{world.Race, view.Base}, " ")); identity != "" {
		suffix := ""
		if world.Weakness != "" {
			suffix = "，弱点是" + world.Weakness
		}
		lines = append(lines, originLine{field: originLineIdentity, text: "她是" + identity + suffix + "。"})
	}
	if traits := append(append([]string{}, view.Traits...), evolved...); len(traits) > 0 {
		lines = append(lines, originLine{field: originLineTraits, text: "性格：" + strings.Join(traits, "、") + "。"})
	}
	if tone := strings.TrimSpace(view.Tone); tone != "" {
		lines = append(lines, originLine{field: originLineTone, text: "她说话的方式：" + tone + "。"})
	}
	if len(world.Traits) > 0 {
		lines = append(lines, originLine{field: originLineWorld, text: "生理与社会特征：" + strings.Join(world.Traits, "、") + "。"})
	}
	if len(anchors) > 0 {
		lines = append(lines, originLine{field: originLineAnchors, text: "绝对底线：" + strings.Join(anchors, "；") + "。"})
	}
	if core := strings.TrimSpace(origin.CoreFear); core != "" {
		lines = append(lines, originLine{field: originLineCoreFear, text: "她心里有个没说出口的害怕：" + core + "。"})
	}
	return lines
}

func joinOriginIdentityLines(lines []originLine) string {
	if len(lines) == 0 {
		return ""
	}
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		parts = append(parts, line.text)
	}
	return truncateAtBoundary(strings.Join(parts, "\n"), identitySystemCap)
}

// originIdentityText 把结构化原点按 **system 段用途** 适配成一段可读设定。
// 这是"适配版"而不是原文搬运（R-2）：字段各自成句，长文本按整句截。
func originIdentityText(origin store.AgentOrigin) string {
	return joinOriginIdentityLines(originIdentityLines(origin))
}

// originReadOnlyView 是 /人设 的只读视图：过滤 core_fear，O 行直接取快照构造点。
func originReadOnlyView(origin store.AgentOrigin) string {
	lines := originIdentityLines(origin)
	visible := make([]originLine, 0, len(lines))
	for _, line := range lines {
		if line.field == originLineCoreFear {
			continue
		}
		visible = append(visible, line)
	}
	visibleText := joinOriginIdentityLines(visible)
	if strings.TrimSpace(visibleText) == "" {
		return ""
	}

	return formatCommandProse("她实际读到的", visibleText) +
		"\n\n" + formatCommandProse("快照 O 段实际下发", originOSegmentLine(origin))
}

// staticIdentityText 是提炼没跑成时的静态适配（R-7）：只取**完整句子**，
// 绝不整段搬原文，也绝不留半句。
func staticIdentityText(persona string) string {
	persona = strings.TrimSpace(persona)
	if persona == "" {
		return ""
	}
	return identityStaticMarker + truncateAtBoundary(persona, identitySystemCap)
}

// staticOrigin 是"没有模型也能有一份结构化原点"的最小形状（R-5 死锁链的另一半）：
// persona 非空但不足提炼素材长度时直接落库，让回填路径至少触达一次。
// 空素材属于调用方写错，当场炸——A16 的"构造期必填"这一条。
func staticOrigin(persona string) store.AgentOrigin {
	trimmed := strings.TrimSpace(persona)
	if trimmed == "" {
		panic("identity: 空人设素材不得建 origin（A16 构造期必填）")
	}
	// base 只放**完整短句**；素材开头不是一句短句时用一个中性标签，性格那条放整句摘录。
	// 直接 truncateRunes(persona, 8) 会把 900 字人设的开头切成"她是一只高冷的鲸"那种断句。
	base := "自定义"
	excerpt := truncateAtBoundary(trimmed, 60)
	if first := firstSentence(trimmed); utf8.RuneCountInString(first) <= 8 {
		base = first
	}
	tags, _ := json.Marshal(map[string]any{"base": base, "traits": []string{excerpt}, "derived": "static"})
	world, _ := json.Marshal(map[string]any{"race": "", "weakness": "", "traits": []string{}})
	return store.AgentOrigin{
		RawInput:        trimmed,
		BaseTags:        string(tags),
		EvolvedTraits:   "[]",
		WorldDict:       string(world),
		AbsoluteAnchors: "[]",
	}
}

// firstSentence 取到第一个句末标点为止（含标点）；没有句末标点就返回整段。
func firstSentence(text string) string {
	runes := []rune(text)
	for i, r := range runes {
		if r == '。' || r == '！' || r == '？' || r == '；' || r == '\n' {
			return string(runes[:i+1])
		}
	}
	return text
}

// isStaticOrigin 认得出"这份 origin 是静态兜底、还欠一次真提炼"。
// 没有这个标记就没法区分两种 RawInput 一致的情况：提炼成功（不必再抽）与提炼失败（冷却过后要补抽）——
// 少了它，兜底一旦落库，模型版永远补不上。
func isStaticOrigin(origin store.AgentOrigin) bool {
	var tags map[string]any
	if json.Unmarshal([]byte(origin.BaseTags), &tags) != nil {
		return false
	}
	marker, _ := tags["derived"].(string)
	return marker == "static"
}

// truncateAtBoundary 按整句截断：优先在 max 内找最后一个句子分隔符；找不到就往后再找
// 第一个分隔符（最多溢出 identityBoundarySlack）；再找不到才硬截并补省略号。
// snapCapOrigin=40 那种"按 rune 数一刀切"会把 900 字人设的 origin 砍成断句（R-2）。
func truncateAtBoundary(text string, max int) string {
	if max <= 0 || text == "" {
		return text
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	delimiters := []rune{'。', '！', '？', '；', '，', '、', '：', '\n'}
	last := -1
	for i := 0; i < max; i++ {
		for _, d := range delimiters {
			if runes[i] == d {
				last = i
				break
			}
		}
	}
	if last >= 0 {
		return string(runes[:last+1])
	}
	limit := max + identityBoundarySlack
	if limit > len(runes) {
		limit = len(runes)
	}
	for i := max; i < limit; i++ {
		for _, d := range delimiters {
			if runes[i] == d {
				return string(runes[:i+1])
			}
		}
	}
	return string(runes[:max]) + "…"
}

// truncateAtSentence 只认**句末**标点（。！？；换行）：给快照那种"一句事实"用。
// 句末标点都不在窗口内时，先退回次级标点，再退回硬切；目的是让 O: 那一节永远落在整句上。
func truncateAtSentence(text string, max int) string {
	if max <= 0 || text == "" {
		return text
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	limit := max + identityBoundarySlack
	if limit > len(runes) {
		limit = len(runes)
	}
	for i := 0; i < limit; i++ {
		switch runes[i] {
		case '。', '！', '？', '；', '\n':
			return string(runes[:i+1])
		}
	}
	return truncateAtBoundary(text, max)
}

// identityBoundarySlack 允许向后排到的最大溢出：宁可略长，也不要半句。
const identityBoundarySlack = 60

// deriveOriginWithFallback 从人设素材提炼 origin。staticOnFailure 只在"当前没有任何
// 旧派生可用"时为 true：首次身份不能为空，失败落静态兜底（R-7）；已有旧派生时失败
// 必须保留旧派生，不能拿静态版把用户已经确认过的设定冲掉。
func (h *Handler) deriveOriginWithFallback(ctx context.Context, userID, persona string, staticOnFailure bool) {
	if strings.TrimSpace(persona) == "" {
		panic("identity: 空人设素材不得走提炼（A16 构造期必填）")
	}
	if _, err := h.deriveOriginCore(ctx, userID, persona, staticOnFailure); err != nil {
		log.Printf("[origin] account_id=%d user_id=%s derive failed: %v", h.AccountID(), userID, err)
	}
}

// deriveOriginCore 是 origin 提炼与落库的唯一执行核心：逐回合链路与 `/人设 重抽`
// 共用，差别只在 staticOnFailure——没有任何旧派生时失败落静态兜底，已有旧派生或
// 显式通道失败则保留旧素材。
func (h *Handler) deriveOriginCore(ctx context.Context, userID, persona string, staticOnFailure bool) (int, error) {
	text := strings.TrimSpace(persona)
	if text == "" {
		return 0, fmt.Errorf("空人设素材")
	}
	if len([]rune(text)) < originExtractMinRunes {
		if err := h.saveOrigin(userID, staticOrigin(text)); err != nil {
			return 0, err
		}
		return len([]rune(text)), nil
	}
	origin, _, err := h.extractOrigin(ctx, text)
	if err != nil {
		if !staticOnFailure {
			return 0, err
		}
		if serr := h.saveOrigin(userID, staticOrigin(text)); serr != nil {
			return 0, serr
		}
		return len([]rune(text)), nil
	}
	if err := h.saveOrigin(userID, origin); err != nil {
		return 0, err
	}
	return len([]rune(origin.RawInput)), nil
}
