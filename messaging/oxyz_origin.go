package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type originExtract struct {
	Base     string   `json:"base"`
	Traits   []string `json:"traits"`
	Race     string   `json:"race"`
	Weakness string   `json:"weakness"`
	World    []string `json:"world_traits"`
	CoreFear string   `json:"core_fear"`
	Anchors  []string `json:"anchors"`
}

const originExtractPrompt = `你是角色设定解析器。把用户的原话整理成结构化角色设定，只输出 JSON，不要解释。
字段：
{"base":"核心性格（≤8字）","traits":["性格补充，最多4条"],"race":"种族（没有就空）","weakness":"种族弱点（没有就空）","world_traits":["生理/社会特征标签，最多3条，如 水生/深海/声呐/怕干燥"],"core_fear":"一个隐性害怕的事（≤20字，不给用户看）","anchors":["绝对底线，2-3条"]}
硬性规则：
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
	baseTags, _ := json.Marshal(map[string]any{"base": parsed.Base, "traits": parsed.Traits})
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
	for _, text := range append(append(append([]string{parsed.Base}, parsed.Traits...), parsed.World...), parsed.Anchors...) {
		for _, phrase := range banned {
			if strings.Contains(text, phrase) {
				return originExtract{}, fmt.Errorf("设定里出现了限制亲密的条款")
			}
		}
	}
	return parsed, nil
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

func (h *Handler) saveOrigin(userID string, origin store.AgentOrigin) error {
	if h.usage == nil {
		return fmt.Errorf("存储未就绪")
	}
	if err := h.usage.SaveAgentOrigin(h.AccountID(), userID, origin, "setup"); err != nil {
		return err
	}
	// persona 为空时才写入原话，避免覆盖用户已有设定。
	if h.getPersona != nil && strings.TrimSpace(h.getPersona()) == "" && h.savePersona != nil {
		if err := h.savePersona(origin.RawInput); err != nil {
			log.Printf("[origin] save persona failed: %v", err)
		}
	}
	return nil
}

// ensureOriginFromPersona 老用户后台补一次结构化原点，不打扰聊天。
func (h *Handler) ensureOriginFromPersona(userID string) {
	settings := h.oxyzSettings()
	if !settings.Enabled || h.usage == nil || h.getPersona == nil {
		return
	}
	if _, ok, _ := h.usage.GetAgentOrigin(h.AccountID(), userID); ok {
		return
	}
	persona := strings.TrimSpace(h.getPersona())
	if len([]rune(persona)) < 8 {
		return
	}
	if _, loaded := h.oxyzOriginTried.LoadOrStore(userID, time.Now()); loaded {
		return
	}
	go func(text string) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		origin, _, err := h.extractOrigin(ctx, text)
		if err != nil {
			log.Printf("[origin] derive from persona failed for %s: %v", userID, err)
			return
		}
		if err := h.saveOrigin(userID, origin); err != nil {
			log.Printf("[origin] save derived origin failed for %s: %v", userID, err)
		}
	}(persona)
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
		h.sendSetup(ctx, client, msg, "已跳过。以后可以用 /persona 设置她的种族和性格。", clientID)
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
