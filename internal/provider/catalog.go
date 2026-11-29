package provider

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

const (
	ProtocolOpenAI    = "openai"
	ProtocolAnthropic = "anthropic"

	CapabilityChat        = "chat"
	CapabilityTools       = "tools"
	CapabilityVision      = "vision"
	CapabilityNativeVideo = "native_video"
)

// Provider is a stable catalog entry. DisplayName is user-facing; ProviderID is
// stored in SQLite and never localized or reused after renaming.
type Provider struct {
	ID           string
	DisplayName  string
	Protocol     string
	Endpoint     string
	ModelsURL    string
	DocsURL      string
	Domestic     bool
	Capabilities []string
	Models       []string
	Aliases      []string
}

// Catalog contains only explicitly approved first-release providers. Custom
// OpenAI-compatible endpoints remain available through ID "custom".
type Catalog struct {
	all    []Provider
	byID   map[string]Provider
	byHost map[string]Provider
}

func Default() *Catalog {
	entries := []Provider{
		{ID: "zhipu", DisplayName: "智谱（GLM）", Protocol: ProtocolOpenAI, Endpoint: "https://open.bigmodel.cn/api/paas/v4/chat/completions", ModelsURL: "https://open.bigmodel.cn/api/paas/v4/models", DocsURL: "https://open.bigmodel.cn/dev/api", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"glm", "chatglm"}},
		{ID: "deepseek", DisplayName: "DeepSeek（深度求索）", Protocol: ProtocolOpenAI, Endpoint: "https://api.deepseek.com/v1/chat/completions", ModelsURL: "https://api.deepseek.com/v1/models", DocsURL: "https://api-docs.deepseek.com", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools}, Aliases: []string{"深度求索"}},
		{ID: "moonshot", DisplayName: "Kimi（月之暗面）", Protocol: ProtocolOpenAI, Endpoint: "https://api.moonshot.cn/v1/chat/completions", ModelsURL: "https://api.moonshot.cn/v1/models", DocsURL: "https://platform.moonshot.cn/docs", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"kimi", "月之暗面"}},
		{ID: "qwen", DisplayName: "通义千问（阿里云百炼）", Protocol: ProtocolOpenAI, Endpoint: "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions", ModelsURL: "https://dashscope.aliyuncs.com/compatible-mode/v1/models", DocsURL: "https://help.aliyun.com/zh/model-studio/", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"dashscope", "qwen", "百炼"}},
		{ID: "doubao", DisplayName: "豆包（火山方舟）", Protocol: ProtocolOpenAI, Endpoint: "https://ark.cn-beijing.volces.com/api/v3/chat/completions", ModelsURL: "https://ark.cn-beijing.volces.com/api/v3/models", DocsURL: "https://www.volcengine.com/docs/82379", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"volcengine", "ark", "火山方舟"}},
		{ID: "minimax", DisplayName: "MiniMax", Protocol: ProtocolOpenAI, Endpoint: "https://api.minimax.cn/v1/chat/completions", ModelsURL: "https://api.minimax.cn/v1/models", DocsURL: "https://platform.minimax.cn/docs", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"minimax_cn", "海螺"}},
		{ID: "minimax_intl", DisplayName: "MiniMax（国际站）", Protocol: ProtocolOpenAI, Endpoint: "https://api.minimax.io/v1/chat/completions", ModelsURL: "https://api.minimax.io/v1/models", DocsURL: "https://platform.minimax.io/docs", Domestic: false, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"minimax_io"}},
		{ID: "hunyuan", DisplayName: "腾讯混元", Protocol: ProtocolOpenAI, Endpoint: "https://api.hunyuan.cloud.tencent.com/v1/chat/completions", ModelsURL: "https://api.hunyuan.cloud.tencent.com/v1/models", DocsURL: "https://cloud.tencent.com/document/product/1729", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"tencent_hunyuan"}},
		{ID: "spark", DisplayName: "讯飞星火", Protocol: ProtocolOpenAI, Endpoint: "https://spark-api-open.xf-yun.com/v1/chat/completions", ModelsURL: "https://spark-api-open.xf-yun.com/v1/models", DocsURL: "https://www.xfyun.cn/doc/spark/Agent-API.html", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"iflytek", "xfyun"}},
		{ID: "stepfun", DisplayName: "阶跃星辰（StepFun）", Protocol: ProtocolOpenAI, Endpoint: "https://api.stepfun.com/v1/chat/completions", ModelsURL: "https://api.stepfun.com/v1/models", DocsURL: "https://platform.stepfun.com/docs", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"step"}},
		{ID: "qianfan", DisplayName: "百度千帆（文心）", Protocol: ProtocolOpenAI, Endpoint: "https://qianfan.baidubce.com/v2/chat/completions", ModelsURL: "https://qianfan.baidubce.com/v2/models", DocsURL: "https://cloud.baidu.com/doc/WENXINWORKSHOP/s/Gm08d3aex", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"baidu", "文心一言"}},
		{ID: "siliconflow", DisplayName: "硅基流动（SiliconFlow）", Protocol: ProtocolOpenAI, Endpoint: "https://api.siliconflow.cn/v1/chat/completions", ModelsURL: "https://api.siliconflow.cn/v1/models", DocsURL: "https://docs.siliconflow.cn", Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"sf"}},
		{ID: "openai", DisplayName: "OpenAI（ChatGPT / API）", Protocol: ProtocolOpenAI, Endpoint: "https://api.openai.com/v1/chat/completions", ModelsURL: "https://api.openai.com/v1/models", DocsURL: "https://platform.openai.com/docs", Domestic: false, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"chatgpt"}},
		{ID: "gemini", DisplayName: "Google Gemini", Protocol: ProtocolOpenAI, Endpoint: "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", ModelsURL: "https://generativelanguage.googleapis.com/v1beta/models", DocsURL: "https://ai.google.dev/gemini-api/docs/openai", Domestic: false, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision, CapabilityNativeVideo}, Aliases: []string{"google"}},
		{ID: "xai", DisplayName: "xAI（Grok）", Protocol: ProtocolOpenAI, Endpoint: "https://api.x.ai/v1/chat/completions", ModelsURL: "https://api.x.ai/v1/models", DocsURL: "https://docs.x.ai", Domestic: false, Capabilities: []string{CapabilityChat, CapabilityTools}, Aliases: []string{"grok"}},
		{ID: "anthropic", DisplayName: "Anthropic（Claude API）", Protocol: ProtocolAnthropic, Endpoint: "https://api.anthropic.com/v1/messages", ModelsURL: "https://api.anthropic.com/v1/models", DocsURL: "https://docs.anthropic.com", Domestic: false, Capabilities: []string{CapabilityChat, CapabilityTools, CapabilityVision}, Aliases: []string{"claude"}},
		{ID: "custom", DisplayName: "自定义 OpenAI 兼容服务商", Protocol: ProtocolOpenAI, Domestic: true, Capabilities: []string{CapabilityChat, CapabilityTools}, Aliases: []string{"自定义"}},
	}
	c := &Catalog{all: entries, byID: make(map[string]Provider), byHost: make(map[string]Provider)}
	for _, p := range entries {
		c.byID[p.ID] = p
		for _, alias := range p.Aliases {
			c.byID[strings.ToLower(alias)] = p
		}
		if p.Endpoint != "" {
			if host := hostFromURL(p.Endpoint); host != "" {
				c.byHost[host] = p
			}
		}
	}
	return c
}

func (c *Catalog) Lookup(id string) (Provider, bool) {
	id = normalizeID(id)
	p, ok := c.byID[id]
	return p, ok
}

func (c *Catalog) MatchEndpoint(endpoint string) (Provider, bool) {
	host := hostFromURL(endpoint)
	if host == "" {
		return Provider{}, false
	}
	for suffix, p := range c.byHost {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return p, true
		}
	}
	return Provider{}, false
}

// List returns built-in providers sorted for display. The custom entry remains
// last even when domestic providers are sorted before international entries.
func (c *Catalog) List() []Provider {
	out := append([]Provider(nil), c.all...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ID == "custom" {
			return false
		}
		if out[j].ID == "custom" {
			return true
		}
		if out[i].Domestic != out[j].Domestic {
			return out[i].Domestic
		}
		return out[i].DisplayName < out[j].DisplayName
	})
	return out
}

// NormalizeChatEndpoint accepts either a full provider request URL or a base
// URL. Anthropic is deliberately excluded because its request path differs.
func NormalizeChatEndpoint(id, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("服务商接口地址不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("服务商接口地址无效：%w", err)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLocalHost(u.Hostname())) {
		return "", fmt.Errorf("只允许 HTTPS 地址；HTTP 仅限 127.0.0.1 或 localhost")
	}
	if u.User != nil {
		return "", fmt.Errorf("接口地址不能包含用户名或密码")
	}
	providerID := normalizeID(id)
	if providerID == "anthropic" {
		return normalizeAnthropicEndpoint(raw)
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/chat/completions") {
		return strings.TrimRight(raw, "/"), nil
	}
	if path == "" {
		path = "/v1"
	}
	u.Path = path + "/chat/completions"
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func normalizeAnthropicEndpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(u.Path, "/messages") {
		if u.Path == "" || u.Path == "/" {
			u.Path = "/v1"
		}
		u.Path = strings.TrimRight(u.Path, "/") + "/messages"
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func hostFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func isLocalHost(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "[::1]"
}

// ModelsURLFor derives a standard /models endpoint from either a full chat URL
// or a base URL, while preserving known catalog overrides.
func (c *Catalog) ModelsURLFor(id, endpoint string) (string, error) {
	if p, ok := c.Lookup(id); ok && p.ModelsURL != "" {
		return p.ModelsURL, nil
	}
	raw := strings.TrimSpace(endpoint)
	if raw == "" {
		return "", errors.New("服务商接口地址为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("服务商接口地址无效：%w", err)
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/chat/completions") {
		u.Path = strings.TrimSuffix(path, "/chat/completions") + "/models"
	} else {
		u.Path = strings.TrimRight(path, "/") + "/models"
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func normalizeID(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	raw = strings.ReplaceAll(raw, " ", "")
	raw = strings.ReplaceAll(raw, "_", "-")
	return raw
}
