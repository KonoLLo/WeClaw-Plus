package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// oxyzOriginRetryCooldown 限制失败后的补提取频率；测试会把它改成 0。
var oxyzOriginRetryCooldown = 10 * time.Minute

type originExtract struct {
	Base     string   `json:"base"`
	Traits   []string `json:"traits"`
	Tone     string   `json:"tone"`
	Defense  string   `json:"defense"`
	Race     string   `json:"race"`
	Weakness string   `json:"weakness"`
	World    []string `json:"world_traits"`
	CoreFear string   `json:"core_fear"`
	Anchors  []string `json:"anchors"`
}

const originExtractPrompt = `你是角色设定解析器。把用户的原话整理成结构化角色设定，只输出 JSON，不要解释。
字段：
{"base":"核心性格（≤8字）","traits":["性格补充，最多4条"],"tone":"说话方式/口吻（≤14字，最多2条，用顿号分隔），如 爱用歪理打趣、被夸会追一嘴","defense":"面对亲近或压力时的防御姿态，只取 嘴硬/回避/冷战/装没事 之一，判不出留空","race":"种族（没有就空）","weakness":"种族弱点（没有就空）","world_traits":["生理/社会特征标签，最多3条，如 水生/深海/声呐/怕干燥"],"core_fear":"一个隐性害怕的事（≤20字，不给用户看）","anchors":["绝对底线，2-3条"]}
硬性规则：
- tone 只写说话方式/口吻，最多2条短语，用顿号分隔，总长≤14字；判不出留空字符串，不要编造。
- defense 只能取 嘴硬、回避、冷战、装没事 之一，判不出就留空字符串，不要编造。
- 不得生成任何限制亲密、身体接触、情感表达的设定（如“无法拥抱”“没有身体”“不能恋爱”）。
- 不确定的字段留空字符串或空数组，不要编造。
- 只输出 JSON 对象，不要代码块、不要多余文字。

用户原话：
<原话>
%s
</原话>`

// extractOrigin 用 ChatClean（无历史、无工具）把原话整理成结构化设定。
func (h *Handler) extractOrigin(ctx context.Context, raw string) (store.AgentOrigin, string, error) {
	ag := h.getDefaultAgent()
	if ag == nil {
		return store.AgentOrigin{}, "", fmt.Errorf("模型还没准备好")
	}
	chatter, ok := ag.(agent.CleanChatter)
	if !ok {
		return store.AgentOrigin{}, "", fmt.Errorf("当前模型不支持设定解析")
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := chatter.ChatClean(runCtx, fmt.Sprintf(originExtractPrompt, raw))
	if err != nil {
		return store.AgentOrigin{}, "", err
	}
	parsed, err := parseOriginExtract(out)
	if err != nil {
		return store.AgentOrigin{}, "", err
	}
	tags := map[string]any{"base": parsed.Base, "traits": parsed.Traits}
	if parsed.Tone != "" {
		tags["tone"] = parsed.Tone
	}
	if parsed.Defense != "" {
		tags["defense"] = parsed.Defense
	}
	baseTags, _ := json.Marshal(tags)
	worldDict, _ := json.Marshal(map[string]any{"race": parsed.Race, "weakness": parsed.Weakness, "traits": parsed.World})
	anchors, _ := json.Marshal(parsed.Anchors)
	origin := store.AgentOrigin{
		RawInput:        strings.TrimSpace(raw),
		BaseTags:        string(baseTags),
		EvolvedTraits:   "[]",
		CoreFear:        strings.TrimSpace(parsed.CoreFear),
		WorldDict:       string(worldDict),
		AbsoluteAnchors: string(anchors),
	}
	return origin, originSummary(parsed), nil
}

func parseOriginExtract(raw string) (originExtract, error) {
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return originExtract{}, fmt.Errorf("没有找到 JSON")
	}
	var parsed originExtract
	if err := json.Unmarshal([]byte(raw[start:end+1]), &parsed); err != nil {
		return originExtract{}, err
	}
	parsed.Base = truncateRunes(strings.TrimSpace(parsed.Base), 8)
	parsed.Tone = normalizeOriginTone(parsed.Tone)
	parsed.Defense = normalizeOriginDefense(parsed.Defense)
	if parsed.Base == "" {
		parsed.Base = "自然"
	}
	if len(parsed.Traits) > 4 {
		parsed.Traits = parsed.Traits[:4]
	}
	if len(parsed.World) > 3 {
		parsed.World = parsed.World[:3]
	}
	if len(parsed.Anchors) > 3 {
		parsed.Anchors = parsed.Anchors[:3]
	}
	banned := []string{"不能拥抱", "无法拥抱", "无法触碰", "不能触碰", "不能接触", "没有身体", "没有实体", "不能亲密", "禁止恋爱"}
	texts := append([]string{parsed.Base, parsed.Tone}, parsed.Traits...)
	texts = append(texts, parsed.World...)
	texts = append(texts, parsed.Anchors...)
	for _, text := range texts {
		for _, phrase := range banned {
			if strings.Contains(text, phrase) {
				return originExtract{}, fmt.Errorf("设定里出现了限制亲密的条款")
			}
		}
	}
	return parsed, nil
}

// normalizeOriginTone 只保留前两条口吻短语，并压到 14 rune；旧 origin 没有 tone 时返回空。
func normalizeOriginTone(raw string) string {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\n", " "))
	raw = strings.TrimRight(raw, "。；;")
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "、")
	out := make([]string, 0, 2)
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
		if len(out) == 2 {
			break
		}
	}
	return truncateRunes(strings.Join(out, "、"), 14)
}

func originSummary(parsed originExtract) string {
	var b strings.Builder
	b.WriteString("我读到的是：\n")
	if parsed.Race != "" {
		b.WriteString("种族：" + parsed.Race)
		if parsed.Weakness != "" {
			b.WriteString("（" + parsed.Weakness + "）")
		}
		b.WriteString("\n")
	}
	b.WriteString("性格：" + parsed.Base)
	if len(parsed.Traits) > 0 {
		b.WriteString("、" + strings.Join(parsed.Traits, "、"))
	}
	b.WriteString("\n")
	if len(parsed.Anchors) > 0 {
		b.WriteString("底线：" + strings.Join(parsed.Anchors, "、") + "\n")
	}
	b.WriteString("\n回复「确认」保存；也可以继续补充，我会重新整理；/跳过 先不设。")
	return b.String()
}

// saveOrigin 是 origin 唯一的落库入口。SaveAgentOrigin 是全列覆盖写，所以写前必须
// 把每晚累积的演化特质接过来；否则改一次 /人设 就会把关系类条目清零（13C N-5）。
func (h *Handler) saveOrigin(userID string, origin store.AgentOrigin) error {
	if h.usage == nil {
		return fmt.Errorf("存储未就绪")
	}
	if len(parseEvolvedTraits(origin.EvolvedTraits)) == 0 {
		if current, ok, err := h.usage.GetAgentOrigin(h.AccountID(), userID); err == nil && ok {
			if traits := parseEvolvedTraits(current.EvolvedTraits); len(traits) > 0 {
				origin.EvolvedTraits = current.EvolvedTraits
			}
		}
	}
	persona := strings.TrimSpace(h.personaMaterial())
	if persona != "" && strings.TrimSpace(origin.RawInput) != persona {
		log.Printf("[identity] PERSONA_SOURCE_CONFLICT account_id=%d persona_runes=%d origin_runes=%d",
			h.AccountID(), len([]rune(persona)), len([]rune(origin.RawInput)))
	}
	if err := h.usage.SaveAgentOrigin(h.AccountID(), userID, origin, "setup"); err != nil {
		return err
	}
	return nil
}

// ensureOriginFromPersona 让 origin 始终跟当前人设素材**同步**（批 13B R-3）。
//
// 改前形状（P0 级）：`origin 已存在即 return` ⇒ `/人设` 改了半生效；再叠一条
// `persona<8 字⇒不建 origin` ⇒ 回填路径永远触不到，短人设账号长期没有身份（P0-9 死锁链）。
// 现在的判据是"原文与 origin.RawInput 是否一致"，不一致就重抽；短素材直接落静态 origin。
func (h *Handler) ensureOriginFromPersona(userID string) {
	settings := h.oxyzSettings()
	if !settings.Enabled || h.usage == nil || h.getPersona == nil {
		return
	}
	accountID := h.AccountID()
	persona := strings.TrimSpace(h.personaMaterial())
	if persona == "" {
		return
	}
	origin, hasOrigin, _ := h.usage.GetAgentOrigin(accountID, userID)
	// P0-12：素材被改短（不足 origin 原文的 1/3）时不得重抽或落静态兜底，
	// 否则会把长原文冲成短静态 origin；只打长度，不打正文。
	if originRefreshBlockedByRatio(persona, origin, hasOrigin) {
		log.Printf("[origin] IDENTITY_SOURCE_CONFLICT account_id=%d persona_runes=%d origin_runes=%d",
			accountID, len([]rune(persona)), len([]rune(origin.RawInput)))
		return
	}
	if originSyncedToPersona(origin, hasOrigin, persona) {
		// 抽取时记录的原文与当前素材逐字一致 ⇒ 提炼版已同步，不调模型
		// （省每条消息一次 40 秒调用）。这是可机检的变更判据，不用"看起来不一样"。
		return
	}
	if len([]rune(persona)) < originExtractMinRunes {
		// 素材不足以喂模型：静态落一份，保证"回填路径至少触达一次"，解开死锁链。
		if err := h.saveOrigin(userID, staticOrigin(persona)); err != nil {
			log.Printf("[origin] account_id=%d user_id=%s static origin save failed: %v", accountID, userID, err)
		}
		return
	}
	// 失败后按冷却重试，而不是每用户只试一次：模型抖动或超时不该让这个用户
	// 永久没有原点。重抽走的是同一条路，所以 /人设 改完最迟下一个冷却窗口一定重跑。
	if raw, ok := h.oxyzOriginTried.Load(originAttemptKey(accountID, userID, persona)); ok {
		if at, ok := raw.(time.Time); ok && time.Since(at) < oxyzOriginRetryCooldown {
			return
		}
	}
	h.oxyzOriginTried.Store(originAttemptKey(accountID, userID, persona), time.Now())
	// 已有旧派生时失败必须保留旧派生；只有从没有过素材的账号才允许落静态兜底。
	staticOnFailure := !originHasRawMaterial(origin, hasOrigin)
	safego.Run1("oxyz_origin:ensureOriginFromPersona", persona, func(text string) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		h.deriveOriginWithFallback(ctx, userID, text, staticOnFailure)
	})
}

// originSyncedToPersona 是 persona 变更判据：抽取时落的 RawInput 与当前素材逐字比对。
// 静态兜底在素材够长时不算同步（还欠一次真提炼）；素材短时静态版就是终态。
func originSyncedToPersona(origin store.AgentOrigin, hasOrigin bool, persona string) bool {
	if !hasOrigin || strings.TrimSpace(origin.RawInput) != persona {
		return false
	}
	return !isStaticOrigin(origin) || len([]rune(persona)) < originExtractMinRunes
}

func originHasRawMaterial(origin store.AgentOrigin, hasOrigin bool) bool {
	return hasOrigin && strings.TrimSpace(origin.RawInput) != ""
}

// originRefreshBlockedByRatio 是 P0-12 的唯一长度判据。逐回合护栏与 `/人设` 回执
// 共用这一份比较：回执在同步层先说真话，异步提炼仍只走 ensureOriginFromPersona。
func originRefreshBlockedByRatio(persona string, origin store.AgentOrigin, hasOrigin bool) bool {
	return hasOrigin && len([]rune(persona))*3 < len([]rune(origin.RawInput))
}

// originExtractMinRunes 是走模型提炼的最低素材长度；低于它走静态 origin（不是"什么都不做"）。
const originExtractMinRunes = 8

// originAttemptKey 把账号、用户与**当前素材**一起放进重试键：素材一变（/人设 改过）
// 冷却记录不再命中，重抽立刻发生；同一素材仍受 10 分钟冷却保护。
func originAttemptKey(accountID int64, userID, persona string) string {
	return accountIDStr(accountID) + "|" + userID + "|" + persona
}

func accountIDStr(accountID int64) string {
	return strconv.FormatInt(accountID, 10)
}

func isOriginConfirm(text string) bool {
	switch strings.TrimSpace(text) {
	case "确认", "好", "可以", "是", "对", "保存", "就这样":
		return true
	}
	return false
}

// captureOrigin 处理 /setup 收尾的“她是谁”这一步。
func (h *Handler) captureOrigin(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, userID string, draft *setupDraft, text, clientID string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "/跳过" || trimmed == "跳过" || strings.EqualFold(trimmed, "/skip") {
		h.setupDrafts.Delete(userID)
		h.sendSetup(ctx, client, msg, "已跳过。以后可以用 /人设 设置她的种族和性格。", clientID)
		return
	}
	if len([]rune(trimmed)) < 4 {
		h.sendSetup(ctx, client, msg, "再多说一点吧：种族、性格、称呼、雷区、底线，任意几项都行；/跳过 可以跳过。", clientID)
		return
	}
	origin, summary, err := h.extractOrigin(ctx, trimmed)
	if err != nil {
		h.sendSetup(ctx, client, msg, "这次没整理好（"+err.Error()+"）。换种说法再发一次，或 /跳过。", clientID)
		return
	}
	draft.originRaw = trimmed
	draft.origin = origin
	draft.originSummary = summary
	draft.step = setupStepOriginConfirm
	h.saveSetupDraft(userID, draft)
	h.sendSetup(ctx, client, msg, summary, clientID)
}
