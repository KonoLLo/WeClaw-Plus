package messaging

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	setupTTL        = 5 * time.Minute
	setupMaxModels  = 20
	setupMinKeyLen  = 12
	setupCancelHint = "退出：/setup cancel（5 分钟内有效）"
)

// AccountSetup is what the WeChat /setup wizard needs to persist a provider.
// Command-line setup writes the same rows, so both views stay identical.
type AccountSetup struct {
	DB        *store.DB
	Vault     *secrets.Vault
	Catalog   *provider.Catalog
	AccountID int64
	Owner     string // raw WeChat ID allowed to configure this account
	OnChanged func() // rebuild the handler's agent list after a change
}

const (
	setupStepProvider = iota
	setupStepEndpoint
	setupStepKey
	setupStepModel
	setupStepOrigin
	setupStepOriginConfirm
)

type setupDraft struct {
	step          int
	providerID    string
	endpoint      string
	models        []provider.Model
	originRaw     string
	origin        store.AgentOrigin
	originSummary string
	expires       time.Time
}

func (h *Handler) SetAccountSetup(setup *AccountSetup) {
	h.mu.Lock()
	h.setup = setup
	h.mu.Unlock()
}

func (h *Handler) accountSetupConfig() *AccountSetup {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.setup
}

func (h *Handler) setupDraft(userID string) (*setupDraft, bool) {
	value, ok := h.setupDrafts.Load(userID)
	if !ok {
		return nil, false
	}
	draft := value.(*setupDraft)
	if time.Now().After(draft.expires) {
		h.setupDrafts.Delete(userID)
		return nil, false
	}
	return draft, true
}

func (h *Handler) saveSetupDraft(userID string, draft *setupDraft) {
	draft.expires = time.Now().Add(setupTTL)
	h.setupDrafts.Store(userID, draft)
}

func (h *Handler) setupDraftState(userID string) (active, secret bool) {
	if !h.setupMu.TryLock() {
		return true, true
	}
	defer h.setupMu.Unlock()
	draft, active := h.setupDraft(userID)
	return active, active && draft.step == setupStepKey
}

func (h *Handler) setupSecretPending(userID string) bool {
	_, secret := h.setupDraftState(userID)
	return secret
}

// handleSetupCommand runs the provider wizard. While a draft is open the next
// plain message belongs to it, so owners never type long command lines. The
// API key is never echoed back.
func (h *Handler) handleSetupCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	h.setupMu.Lock()
	defer h.setupMu.Unlock()
	setup := h.accountSetupConfig()
	text := strings.TrimSpace(trimmed)
	isCommand := strings.HasPrefix(text, "/")
	if setup == nil || setup.DB == nil || setup.Vault == nil || setup.Catalog == nil {
		if isCommand {
			h.sendSetup(ctx, client, msg, "账号配置功能没启用（数据库或密钥库没准备好）。", clientID)
			return strings.EqualFold(text, "/setup") || strings.HasPrefix(text, "/setup ")
		}
		return false
	}
	userID := h.dataUser(msg.FromUserID)
	if !isCommand {
		draft, active := h.setupDraft(userID)
		if !active {
			return false
		}
		h.advanceSetup(ctx, client, msg, userID, setup, draft, text, clientID)
		return true
	}
	verb := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(text, "/setup")))
	switch {
	case text == "/setup":
		h.startSetup(ctx, client, msg, userID, setup, clientID)
		return true
	case verb == "cancel" || verb == "退出" || verb == "quit":
		if _, active := h.setupDraft(userID); !active {
			h.sendSetup(ctx, client, msg, "当前没有进行中的配置流程。", clientID)
			return true
		}
		h.setupDrafts.Delete(userID)
		h.sendSetup(ctx, client, msg, "已退出配置流程，之前的设置不变。", clientID)
		return true
	case strings.HasPrefix(verb, "setup"):
		h.startSetup(ctx, client, msg, userID, setup, clientID)
		return true
	}
	// Any other slash command runs normally; the draft stays open until it is
	// answered, cancelled, or expires.
	return false
}

func (h *Handler) startSetup(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, userID string, setup *AccountSetup, clientID string) {
	if setup.Owner != "" && msg.FromUserID != setup.Owner {
		h.sendSetup(ctx, client, msg, "只有这个机器人账号绑定的微信用户可以配置模型。", clientID)
		return
	}
	configured, _ := setup.DB.ListAccountProviders(setup.AccountID)
	lines := []string{fmt.Sprintf("【配置服务商 · 账号 %d】", setup.AccountID)}
	if len(configured) > 0 {
		names := make([]string, 0, len(configured))
		for _, item := range configured {
			display := item.ProviderID
			if entry, ok := setup.Catalog.Lookup(item.ProviderID); ok {
				display = entry.DisplayName
			}
			names = append(names, display)
		}
		lines = append(lines, "已配置："+strings.Join(names, "、"))
	}
	lines = append(lines, "", "回复编号选择服务商（已配置的会覆盖旧 Key）：", setupProviderList(setup.Catalog))
	lines = append(lines, "", "退出：/setup cancel（5 分钟内有效）")
	h.sendSetup(ctx, client, msg, strings.Join(lines, "\n"), clientID)
	h.saveSetupDraft(userID, &setupDraft{step: setupStepProvider})
}

func setupProviderList(catalog *provider.Catalog) string {
	entries := catalog.List()
	var domestic, foreign []string
	for i, entry := range entries {
		line := fmt.Sprintf("%d. %s", i+1, entry.DisplayName)
		if entry.Protocol != provider.ProtocolOpenAI {
			line += "（" + entry.Protocol + "）"
		}
		if entry.Domestic {
			domestic = append(domestic, line)
		} else {
			foreign = append(foreign, line)
		}
	}
	sections := make([]string, 0, 2)
	if len(domestic) > 0 {
		sections = append(sections, "国内：\n"+strings.Join(domestic, "\n"))
	}
	if len(foreign) > 0 {
		sections = append(sections, "海外与自定义：\n"+strings.Join(foreign, "\n"))
	}
	return strings.Join(sections, "\n")
}

func (h *Handler) advanceSetup(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, userID string, setup *AccountSetup, draft *setupDraft, text, clientID string) {
	switch draft.step {
	case setupStepProvider:
		entry, ok := matchSetupProvider(setup.Catalog, text)
		if !ok {
			h.sendSetup(ctx, client, msg, "没看懂这个选择，回复列表里的编号即可（例如 1）。", clientID)
			return
		}
		draft.providerID = entry.ID
		if entry.ID == "custom" || strings.TrimSpace(entry.Endpoint) == "" {
			draft.step = setupStepEndpoint
			h.saveSetupDraft(userID, draft)
			h.sendSetup(ctx, client, msg, "回复这个 OpenAI 兼容服务的接口地址（https 开头，可以是 .../v1 或完整 .../v1/chat/completions）。", clientID)
			return
		}
		draft.step = setupStepKey
		h.saveSetupDraft(userID, draft)
		h.sendSetup(ctx, client, msg, fmt.Sprintf("请回复 %s 的 API Key。密钥只保存在本机加密存储，不会回显；/setup cancel 取消。", entry.DisplayName), clientID)
		return
	case setupStepEndpoint:
		chatURL, err := provider.NormalizeChatEndpoint(draft.providerID, text)
		if err != nil {
			h.sendSetup(ctx, client, msg, "接口地址不可用："+err.Error()+"\n\n重新回复地址，或 /setup cancel。", clientID)
			return
		}
		draft.endpoint = chatURL
		draft.step = setupStepKey
		h.saveSetupDraft(userID, draft)
		h.sendSetup(ctx, client, msg, "地址已记录。请回复 API Key（不会回显）。", clientID)
		return
	case setupStepKey:
		h.saveSetupKey(ctx, client, msg, userID, setup, draft, text, clientID)
		return
	case setupStepModel:
		h.finishSetup(ctx, client, msg, userID, setup, draft, text, clientID)
		return
	case setupStepOrigin:
		h.captureOrigin(ctx, client, msg, userID, draft, text, clientID)
		return
	case setupStepOriginConfirm:
		if isOriginConfirm(text) {
			if err := h.saveOrigin(userID, draft.origin); err != nil {
				h.sendSetup(ctx, client, msg, "保存角色设定失败："+err.Error(), clientID)
				return
			}
			// 唯一的一次性 bootstrap：/setup 首次保存 origin 后，若用户还没有
			// persona，才把原话写进唯一权威源；其余 origin 写路径不回灌。
			if strings.TrimSpace(h.personaMaterial()) == "" && h.savePersona != nil {
				if err := h.savePersona(draft.origin.RawInput); err != nil {
					log.Printf("[origin] bootstrap persona failed: %v", err)
				}
			}
			h.setupDrafts.Delete(userID)
			h.sendSetup(ctx, client, msg, "角色设定已保存。现在可以直接聊天，她会记得自己是谁。", clientID)
			return
		}
		// 用户继续补充：合并原话重新提取。
		draft.originRaw = strings.TrimSpace(draft.originRaw + "\n" + text)
		h.captureOrigin(ctx, client, msg, userID, draft, draft.originRaw, clientID)
		return
	}
	h.setupDrafts.Delete(userID)
}

func (h *Handler) saveSetupKey(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, userID string, setup *AccountSetup, draft *setupDraft, text, clientID string) {
	apiKey := strings.TrimSpace(text)
	if len(apiKey) < setupMinKeyLen || strings.ContainsAny(apiKey, " \t\r\n") {
		h.sendSetup(ctx, client, msg, "这个看起来不是 API Key（太短或含空格）。请重新回复，或 /setup cancel。", clientID)
		return
	}
	entry, endpoint, err := setup.saveKey(draft.providerID, draft.endpoint, apiKey)
	if err != nil {
		var reuse *store.SecretReuseError
		switch {
		case errors.Is(err, errSetupUnknownProvider):
			h.setupDrafts.Delete(userID)
			h.sendSetup(ctx, client, msg, "服务商信息丢了，请重新 /setup。", clientID)
		case errors.As(err, &reuse):
			h.sendSetup(ctx, client, msg, err.Error()+"\n\n请换一个属于本账号的 Key。", clientID)
		default:
			h.sendSetup(ctx, client, msg, "保存失败："+err.Error(), clientID)
		}
		return
	}
	models, modelsErr := h.listSetupModels(ctx, setup, entry, endpoint, apiKey)
	draft.endpoint = endpoint
	draft.step = setupStepModel
	draft.models = models
	h.saveSetupDraft(userID, draft)
	h.notifySetupChanged(setup)

	lines := []string{fmt.Sprintf("%s 的密钥已保存。", entry.DisplayName)}
	if len(models) > 0 {
		shown := models
		if len(shown) > setupMaxModels {
			shown = shown[:setupMaxModels]
		}
		items := make([]string, 0, len(shown))
		for i, model := range shown {
			name := model.DisplayName
			if name == "" {
				name = model.ID
			}
			items = append(items, fmt.Sprintf("%d. %s", i+1, name))
		}
		lines = append(lines, "", "自动读到这些模型，回复编号或名称选用（可一次输入多个）：", strings.Join(items, "\n"))
		if len(models) > len(shown) {
			lines = append(lines, fmt.Sprintf("（还有 %d 个没列出，直接输入模型名也能添加）", len(models)-len(shown)))
		}
	} else if modelsErr != nil {
		lines = append(lines, "", fmt.Sprintf("这个服务商没有公开模型列表（%s）。", modelsErr.Error()), "直接回复模型名称添加，多个用逗号或换行分隔，例如 glm-4.5-flash, glm-4.7-flash；免费模型也可能查不到，同样手输。")
	} else {
		lines = append(lines, "", "模型列表是空的，直接回复模型名称添加，多个用逗号或换行分隔。")
	}
	lines = append(lines, "", setupCancelHint)
	h.sendSetup(ctx, client, msg, strings.Join(lines, "\n"), clientID)
}

func (h *Handler) listSetupModels(ctx context.Context, setup *AccountSetup, entry provider.Provider, endpoint, apiKey string) ([]provider.Model, error) {
	modelsURL, err := setup.Catalog.ModelsURLFor(entry.ID, endpoint)
	if err != nil {
		return nil, err
	}
	listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return provider.ListModels(listCtx, entry.Protocol, modelsURL, apiKey)
}

type setupModelChoice struct {
	id      string
	display string
	source  string
}

func parseSetupModelChoices(text string, models []provider.Model) ([]setupModelChoice, []string) {
	fields := strings.FieldsFunc(strings.TrimSpace(text), func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == '，' || r == ';' || r == '；'
	})
	choices := make([]setupModelChoice, 0, len(fields))
	invalid := make([]string, 0)
	seen := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		if index, err := strconv.Atoi(field); err == nil {
			if index < 1 || index > len(models) {
				invalid = append(invalid, field)
				continue
			}
			model := models[index-1]
			if _, ok := seen[model.ID]; ok {
				continue
			}
			seen[model.ID] = struct{}{}
			choices = append(choices, setupModelChoice{id: model.ID, display: model.DisplayName, source: "discovered"})
			continue
		}
		if len([]rune(field)) > 120 {
			invalid = append(invalid, field)
			continue
		}
		if _, ok := seen[field]; ok {
			continue
		}
		seen[field] = struct{}{}
		choices = append(choices, setupModelChoice{id: field, display: field, source: "manual"})
	}
	return choices, invalid
}

func (h *Handler) finishSetup(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, userID string, setup *AccountSetup, draft *setupDraft, text, clientID string) {
	chosenText := strings.TrimSpace(text)
	if strings.HasPrefix(chosenText, "/") {
		h.setupDrafts.Delete(userID)
		h.sendSetup(ctx, client, msg, "已退出配置流程，密钥已保存但还没选择默认模型。", clientID)
		return
	}
	choices, invalid := parseSetupModelChoices(chosenText, draft.models)
	if len(choices) == 0 {
		reply := "回复模型编号或直接输入模型名称；多个用逗号或换行分隔。"
		if len(invalid) > 0 {
			reply += "\n\n这些没识别：" + strings.Join(invalid, "、")
		}
		h.sendSetup(ctx, client, msg, reply+"; /setup cancel 退出。", clientID)
		return
	}
	for _, choice := range choices {
		if _, err := setup.DB.AddAccountModel(setup.AccountID, draft.providerID, choice.id, choice.display, choice.source); err != nil {
			h.sendSetup(ctx, client, msg, "保存模型 "+choice.id+" 失败："+err.Error(), clientID)
			return
		}
	}
	first := choices[0]
	if err := setup.DB.SetAccountModelSelection(setup.AccountID, draft.providerID, first.id); err != nil {
		h.sendSetup(ctx, client, msg, "设置默认模型失败："+err.Error(), clientID)
		return
	}
	if err := setup.DB.SetAccountDefaultAgent(setup.AccountID, draft.providerID); err != nil {
		h.sendSetup(ctx, client, msg, "设置默认服务商失败："+err.Error(), clientID)
		return
	}
	h.SetDefaultName(draft.providerID)
	h.notifySetupChanged(setup)

	entryName := draft.providerID
	if entry, ok := setup.Catalog.Lookup(draft.providerID); ok {
		entryName = entry.DisplayName
	}
	summary := fmt.Sprintf("配置完成。\n\n服务商：%s\n\n已添加模型：%d 个\n\n默认模型：%s", entryName, len(choices), first.id)
	if len(invalid) > 0 {
		summary += "\n\n没识别、已跳过：" + strings.Join(invalid, "、")
	}
	if h.oxyzSettings().Enabled && h.usage != nil {
		if _, ok, _ := h.usage.GetAgentOrigin(setup.AccountID, userID); !ok {
			draft.step = setupStepOrigin
			draft.models = nil
			h.saveSetupDraft(userID, draft)
			h.sendSetup(ctx, client, msg, summary+`

最后花 10 秒告诉我她是谁：种族/性格/称呼/雷区/底线，比如“鲸鱼娘，嘴硬心软，怕缺水，绝不提分手”。

回复 /跳过 可以以后再设。`, clientID)
			return
		}
	}
	h.setupDrafts.Delete(userID)
	h.sendSetup(ctx, client, msg, summary+"\n\n现在直接发消息就会用这个模型；/模型 只能在已配置的服务商之间切换。", clientID)
}

func (h *Handler) notifySetupChanged(setup *AccountSetup) {
	if setup.OnChanged != nil {
		setup.OnChanged()
	}
}

// errSetupUnknownProvider means the wizard references a catalog entry that no
// longer exists, e.g. after the built-in provider list changed.
var errSetupUnknownProvider = errors.New("服务商不在首批目录中")

// saveKey normalizes the endpoint, stores the key encrypted for this account
// only, and enables the provider. The plaintext key never leaves this call.
func (s *AccountSetup) saveKey(providerID, endpoint, apiKey string) (provider.Provider, string, error) {
	entry, ok := s.Catalog.Lookup(providerID)
	if !ok {
		return provider.Provider{}, "", errSetupUnknownProvider
	}
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return provider.Provider{}, "", errors.New("API Key 不能为空")
	}
	if strings.TrimSpace(endpoint) == "" {
		normalized, err := provider.NormalizeChatEndpoint(entry.ID, entry.Endpoint)
		if err != nil {
			return provider.Provider{}, "", err
		}
		endpoint = normalized
	}
	material, err := s.Vault.Encrypt(s.AccountID, entry.ID, apiKey)
	if err != nil {
		return provider.Provider{}, "", err
	}
	if err := s.DB.SetAccountSecret(s.AccountID, entry.ID, material); err != nil {
		return provider.Provider{}, "", err
	}
	if _, err := s.DB.UpsertAccountProvider(s.AccountID, entry.ID, endpoint, entry.Protocol, true); err != nil {
		return provider.Provider{}, "", err
	}
	return entry, endpoint, nil
}

func (h *Handler) sendSetup(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text, clientID string) {
	if err := SendTextReply(ctx, client, msg.FromUserID, text, msg.ContextToken, clientID); err != nil {
		log.Printf("[setup] failed to reply to %s: %v", msg.FromUserID, err)
	}
}

func matchSetupProvider(catalog *provider.Catalog, raw string) (provider.Provider, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return provider.Provider{}, false
	}
	entries := catalog.List()
	if index, err := strconv.Atoi(value); err == nil && index >= 1 && index <= len(entries) {
		return entries[index-1], true
	}
	needle := strings.ToLower(value)
	needle = strings.NewReplacer(" ", "", "_", "-", "（", "(").Replace(needle)
	needle = strings.ReplaceAll(needle, ")", "")
	for _, entry := range catalog.List() {
		display := strings.NewReplacer(" ", "", "（", "(").Replace(strings.ToLower(entry.DisplayName))
		display = strings.ReplaceAll(display, ")", "")
		if strings.ToLower(entry.ID) == needle || display == needle {
			return entry, true
		}
		for _, alias := range entry.Aliases {
			if strings.ToLower(strings.TrimSpace(alias)) == needle {
				return entry, true
			}
		}
		if strings.Contains(display, needle) && len([]rune(needle)) >= 2 {
			return entry, true
		}
	}
	return provider.Provider{}, false
}
