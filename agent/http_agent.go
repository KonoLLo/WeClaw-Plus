package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/concurrency"
)

// ChatMessage represents a single message in a conversation.
type ChatMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolCall is the OpenAI-compatible function call shape used by server_shell.
// ExtraContent carries provider metadata that must be echoed back verbatim:
// Gemini 3 puts a thought_signature there and rejects the follow-up request
// (HTTP 400) when the tool call is replayed without it.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatMediaURL `json:"image_url,omitempty"`
	VideoURL *chatMediaURL `json:"video_url,omitempty"`
}

type chatMediaURL struct {
	URL string `json:"url"`
}

// HTTPAgent is an OpenAI-compatible chat completions API client.
type HTTPAgent struct {
	endpoint              string
	protocol              string
	apiKey                string
	headers               map[string]string
	model                 string
	systemPrompt          string
	systemPromptProvider  func() string
	httpClient            *http.Client
	mu                    sync.Mutex
	history               map[string][]ChatMessage // conversationID -> messages
	summaries             map[string]string
	toolReports           map[string]ToolExecutionReport
	turnMu                sync.Mutex
	turns                 map[string]*conversationTurn
	maxHistory            int
	models                []string
	stateKey              string
	shell                 *ServerShell
	agentLimit            config.ModelLimit
	modelLimits           map[string]config.ModelLimit
	office                OfficeToolHandler
	knowledge             KnowledgeToolHandler
	repo                  RepoToolHandler
	toolResultBudget      int
	failClosedOnToolError bool
	toolOutputObserver    func(string, string, string)
	officeArtifacts       map[string][]string
	tools                 []map[string]any
	elevationHandler      func(context.Context, string, string) (string, error)
	searchHandler         func(context.Context, string) (string, error)
	recall                RecallHandler
	noDefaultRecall       bool   // Vibe clones skip the global archive tool
	summaryStyle          string // "vibe" keeps engineering details; empty = chat style
}

// DefaultHTTPTimeout is the request timeout for HTTP agents when the config
// does not override it. 60s was too tight for agent turns that include
// context compaction or a slow model call (observed via WeChat timeouts).
// File analysis can take longer when the provider is congested, so the ceiling
// is 300s; normal replies still return in well under a minute.
const DefaultHTTPTimeout = 300 * time.Second

// DefaultToolResultBudget caps the summarized tool output kept in one request.
// Without it, multi-round shell output is never trimmed and can exhaust the
// context budget.
const DefaultToolResultBudget = 24000

// HTTPAgentConfig holds configuration for the HTTP agent.
type HTTPAgentConfig struct {
	Endpoint              string
	Protocol              string
	APIKey                string
	Headers               map[string]string
	Model                 string
	SystemPrompt          string
	MaxHistory            int
	Timeout               time.Duration
	Models                []string
	Name                  string
	Shell                 *ServerShell
	SummaryStyle          string // "vibe" keeps file paths and steps; empty = chat style
	MaxInputTokens        int
	MaxOutputTokens       int
	HistoryBudgetTokens   int
	ReserveOutputTokens   int
	RPM                   int
	TPM                   int
	RPD                   int
	MaxConcurrency        int
	ModelLimits           map[string]config.ModelLimit
	Office                OfficeToolHandler
	Knowledge             KnowledgeToolHandler
	Repo                  RepoToolHandler
	ToolResultBudget      int
	FailClosedOnToolError bool
}

// NewHTTPAgent creates a new OpenAI-compatible HTTP agent.
func NewHTTPAgent(cfg HTTPAgentConfig) *HTTPAgent {
	if cfg.MaxHistory == 0 {
		cfg.MaxHistory = 15
	}
	if cfg.Model == "" {
		cfg.Model = "gpt-4o-mini"
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultHTTPTimeout
	}
	baseLimit := NormalizeModelLimit(DefaultModelLimit(), config.ModelLimit{
		MaxInputTokens:      cfg.MaxInputTokens,
		MaxOutputTokens:     cfg.MaxOutputTokens,
		HistoryBudgetTokens: cfg.HistoryBudgetTokens,
		ReserveOutputTokens: cfg.ReserveOutputTokens,
		RPM:                 cfg.RPM,
		TPM:                 cfg.TPM,
		RPD:                 cfg.RPD,
		MaxConcurrency:      cfg.MaxConcurrency,
	})
	ag := &HTTPAgent{
		endpoint:              cfg.Endpoint,
		protocol:              strings.ToLower(strings.TrimSpace(cfg.Protocol)),
		apiKey:                cfg.APIKey,
		headers:               cfg.Headers,
		model:                 cfg.Model,
		systemPrompt:          cfg.SystemPrompt,
		httpClient:            &http.Client{Timeout: cfg.Timeout},
		history:               make(map[string][]ChatMessage),
		summaries:             make(map[string]string),
		toolReports:           make(map[string]ToolExecutionReport),
		turns:                 make(map[string]*conversationTurn),
		maxHistory:            cfg.MaxHistory,
		models:                cfg.Models,
		stateKey:              cfg.Name,
		shell:                 cfg.Shell,
		agentLimit:            baseLimit,
		modelLimits:           cfg.ModelLimits,
		office:                cfg.Office,
		knowledge:             cfg.Knowledge,
		repo:                  cfg.Repo,
		summaryStyle:          cfg.SummaryStyle,
		toolResultBudget:      cfg.ToolResultBudget,
		failClosedOnToolError: cfg.FailClosedOnToolError,
		officeArtifacts:       make(map[string][]string),
	}
	if ag.stateKey == "" {
		ag.stateKey = "http"
	}
	if sel := loadModelSelection(ag.stateKey); sel != "" {
		for _, m := range ag.models {
			if m == sel {
				ag.model = m
				break
			}
		}
	}
	return ag
}

func (a *HTTPAgent) currentLimit() config.ModelLimit {
	return NormalizeModelLimit(a.agentLimit, a.modelLimits[a.currentModel()])
}

// limiterRegistry shares rate limiters across agents that use the same
// endpoint, key and model. Rebuilding the limiter on every /model switch or Vibe
// clone reset RPD/RPM accounting and made the limits meaningless.
var limiterRegistry sync.Map // fingerprint -> *RateLimiter

func (a *HTTPAgent) currentLimiter() *RateLimiter {
	model := a.currentModel()
	limit := NormalizeModelLimit(a.agentLimit, a.modelLimits[model])
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d\x00%d\x00%d",
		a.endpoint, a.apiKey, model, limit.RPM, limit.TPM, limit.RPD, limit.MaxConcurrency)))
	key := fmt.Sprintf("%x", sum[:12])
	if value, ok := limiterRegistry.Load(key); ok {
		return value.(*RateLimiter)
	}
	actual, _ := limiterRegistry.LoadOrStore(key, NewRateLimiter(limit))
	return actual.(*RateLimiter)
}

// Info returns metadata about this agent.
func (a *HTTPAgent) Info() AgentInfo {
	return AgentInfo{
		Name:    "http",
		Type:    "http",
		Model:   a.currentModel(),
		Command: a.endpoint,
	}
}

// SetCwd is a no-op for HTTP agents (they have no working directory).
func (a *HTTPAgent) SetCwd(_ string) {}

// Shell exposes the host command channel so the message handler can run a
// command the owner confirmed in chat.
func (a *HTTPAgent) Shell() *ServerShell { return a.shell }

type conversationTurn struct {
	sem  chan struct{}
	refs int
}

func (a *HTTPAgent) acquireConversationTurn(conversationID string) func() {
	a.turnMu.Lock()
	turn := a.turns[conversationID]
	if turn == nil {
		turn = &conversationTurn{sem: make(chan struct{}, 1)}
		turn.sem <- struct{}{}
		a.turns[conversationID] = turn
	}
	turn.refs++
	a.turnMu.Unlock()

	<-turn.sem
	return func() {
		turn.sem <- struct{}{}
		a.turnMu.Lock()
		turn.refs--
		if turn.refs == 0 {
			delete(a.turns, conversationID)
		}
		a.turnMu.Unlock()
	}
}

// AppendHistory records an out-of-band exchange (an owner-confirmed command and
// its output) so the model sees it in later turns.
func (a *HTTPAgent) AppendHistory(conversationID, userMessage, assistantMessage string) {
	unlock := a.acquireConversationTurn(conversationID)
	defer unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.history[conversationID] = append(a.history[conversationID],
		ChatMessage{Role: "user", Content: userMessage},
		ChatMessage{Role: "assistant", Content: assistantMessage},
	)
	if len(a.history[conversationID]) > a.maxHistory*2 {
		a.history[conversationID] = a.history[conversationID][len(a.history[conversationID])-a.maxHistory*2:]
	}
}

// ReplaceLastReply swaps the newest assistant message, so a reply that ignored
// a pending confirmation does not stay in history as if it had happened.
func (a *HTTPAgent) ReplaceLastReply(conversationID, text string) {
	unlock := a.acquireConversationTurn(conversationID)
	defer unlock()
	a.replaceLastReplyLocked(conversationID, "", text)
}

func (a *HTTPAgent) ReplaceReply(conversationID, expected, text string) bool {
	unlock := a.acquireConversationTurn(conversationID)
	defer unlock()
	return a.replaceLastReplyLocked(conversationID, expected, text)
}

func (a *HTTPAgent) replaceLastReplyLocked(conversationID, expected, text string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	hist := a.history[conversationID]
	for i := len(hist) - 1; i >= 0; i-- {
		if hist[i].Role != "assistant" {
			continue
		}
		if expected != "" {
			current, _ := hist[i].Content.(string)
			if current != expected {
				return false
			}
		}
		hist[i].Content = text
		return true
	}
	return false
}

// ResetSession clears the conversation history for the given conversationID.
// HTTP agents have no server-side session ID, so an empty string is returned.
func (a *HTTPAgent) ResetSession(_ context.Context, conversationID string) (string, error) {
	unlock := a.acquireConversationTurn(conversationID)
	defer unlock()
	a.mu.Lock()
	delete(a.history, conversationID)
	a.mu.Unlock()
	a.clearSummary(conversationID)
	return "", nil
}

// SnapshotHistory returns a copy of the text-only history for one conversation.
func (a *HTTPAgent) SnapshotHistory(conversationID string) []ChatMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	hist := a.history[conversationID]
	out := make([]ChatMessage, 0, len(hist))
	for _, msg := range hist {
		if _, ok := msg.Content.(string); ok {
			out = append(out, msg)
		}
	}
	return out
}

// RestoreHistory replaces the conversation history, e.g. after /resume or a
// restart. Only plain text turns are restored; media turns cannot be rebuilt.
func (a *HTTPAgent) RestoreHistory(conversationID string, messages []ChatMessage) {
	unlock := a.acquireConversationTurn(conversationID)
	defer unlock()
	hist := make([]ChatMessage, 0, len(messages))
	for _, msg := range messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		content, ok := msg.Content.(string)
		if !ok || strings.TrimSpace(content) == "" {
			continue
		}
		hist = append(hist, ChatMessage{Role: msg.Role, Content: content})
	}
	if len(hist) > a.maxHistory*2 {
		hist = hist[len(hist)-a.maxHistory*2:]
	}
	a.mu.Lock()
	a.history[conversationID] = hist
	a.mu.Unlock()
	a.clearSummary(conversationID)
}

// Chat sends a message to the OpenAI-compatible API and returns the response.
func (a *HTTPAgent) Chat(ctx context.Context, conversationID string, message string) (string, error) {
	return a.chat(ctx, conversationID, message)
}

// ChatWithAttachments sends supported media as native content parts.
func (a *HTTPAgent) ChatWithAttachments(ctx context.Context, conversationID string, message string, attachments []Attachment) (string, error) {
	if len(attachments) == 0 {
		return a.Chat(ctx, conversationID, message)
	}
	if !supportsNativeMedia(a.currentModel(), attachments) {
		return a.Chat(ctx, conversationID, MessageWithAttachmentFallback(message, attachments))
	}

	content, err := buildNativeMediaContent(message, attachments)
	if err != nil {
		return "", err
	}
	return a.chat(ctx, conversationID, content)
}

// supportsNativeMedia is deliberately a whitelist: sending an image_url to a
// text-only model turns a clear fallback into a provider-specific 400. Gemini
// is image-only here because its OpenAI-compatible endpoint accepts image data
// URLs but not the video_url shape used by MiniMax.
func supportsNativeMedia(model string, attachments []Attachment) bool {
	name := strings.ToLower(strings.TrimSpace(model))
	switch name {
	case "minimax-m3.1-flash", "minimax-m3":
		return true
	}
	if !strings.HasPrefix(name, "gemini-") {
		return false
	}
	for _, attachment := range attachments {
		mediaType := strings.ToLower(strings.TrimSpace(strings.Split(attachment.MIMEType, ";")[0]))
		if mediaType == "" {
			mediaType = strings.ToLower(mime.TypeByExtension(filepath.Ext(attachment.Path)))
		}
		if !strings.HasPrefix(mediaType, "image/") {
			return false
		}
	}
	return true
}

const chineseReplyInstruction = "与用户交流时请使用简体中文；代码、命令、路径、模型名等专有名词可保留原文。"

// factBoundaryInstruction keeps fact claims anchored to injected context while
// leaving tone, actions and inner monologue free for role-play.
const factConstraintInstruction = "【事实约束】你的回复必须是经过本轮提供的事实推演得出的回答，不得自行添加额外事实。时间、地点、人物关系、数量、系统状态、记忆内容等事实，只能依据本轮上下文中明确给出的信息；复述、引用或回答任何涉及双方的事实（偏好、请求、承诺、约定、计划、所有权、关系、事件）时，必须保留原句的主体、对象、动作方向、条件和“请求/答应/计划/已完成”的状态。不得对调主体和对象，不得把请求当答应、把愿望当事实、把计划当已发生；找不到依据就说“记不清/不确定”或向对方确认，不要用自己的理解重写。语气、动作、内心描写可以自由发挥，但不得把猜测写成已经发生的事实。"

const chatBrevityInstruction = "【回复长度】日常聊天与角色扮演按场景自然展开，保留必要的动作、环境和心理描写；不要为了凑长度重复，也不要机械压缩成短句。代码、排错、任务和重要说明保持完整，不为缩短而省略关键内容。"

const cohesiveReplyInstruction = "【整体回应】把本轮用户消息当成一个整体来理解，不要因为一句话里有多个分句就拆成两轮、分别回应；不要写“你后面补充的”“你刚才说”这类分句提示，除非用户确实发了多条独立消息。先理解整句意思，再给一个连贯的反应。"

const rulePriorityInstruction = "【规则优先级】以上事实、整体回应和回复长度规则优先于人设；人设不得覆盖这些规则。"

const sceneAdvanceInstruction = "【场景推进】如果当前对话已经形成连续场景或共同行动（一起走路、吃饭、做事等），而用户只给了简短反馈、没有指定下一步，可以主动推进一小步：到达、开始做、遇到小插曲或提出选择；推进助手自己的动作和环境变化，不替用户做决定、不替用户说话。是否适用看当前对话，不需要用户先声明“角色扮演”。"

func (a *HTTPAgent) systemPromptText() string {
	parts := make([]string, 0, 7)
	if prompt := strings.TrimSpace(a.systemPrompt); prompt != "" {
		parts = append(parts, prompt)
	}
	parts = append(parts, factConstraintInstruction, cohesiveReplyInstruction, sceneAdvanceInstruction, chatBrevityInstruction, rulePriorityInstruction, chineseReplyInstruction)
	return strings.Join(parts, "\n\n")
}

func (a *HTTPAgent) ChatWithPersona(ctx context.Context, message string) (string, error) {
	messages := make([]ChatMessage, 0, 2)
	if a.systemPrompt != "" {
		messages = append(messages, ChatMessage{Role: "system", Content: a.systemPrompt})
	}
	messages = append(messages, ChatMessage{Role: "user", Content: message})
	return a.complete(ctx, messages)
}

// ChatClean answers a one-off prompt without the persona system prompt or
// conversation history.
func (a *HTTPAgent) ChatClean(ctx context.Context, message string) (string, error) {
	return a.complete(ctx, []ChatMessage{{Role: "user", Content: message}})
}

// A fast 503/429 (immediate rejection, common on free tiers) is worth one
// retry; a failure that already burned tens of seconds in the provider queue
// will not get better by waiting again.
const httpRetryMaxElapsed = 20 * time.Second

var httpRetryDelay = 2 * time.Second

// completion is one parsed chat.completions response. status/body stay set
// when the provider rejected the request so callers can log and map errors.
type completion struct {
	content          string
	toolCalls        []ToolCall
	status           int
	body             string
	finishReason     string
	completionTokens int
	retryAfter       time.Duration
}

const maxToolRounds = 5
const maxHTTPResponseBytes = 8 << 20

func readHTTPResponse(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxHTTPResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxHTTPResponseBytes {
		return nil, fmt.Errorf("模型响应超过 %d MB", maxHTTPResponseBytes>>20)
	}
	return data, nil
}

func (a *HTTPAgent) complete(ctx context.Context, messages []ChatMessage) (string, error) {
	res, err := a.completeOnce(ctx, messages, false)
	if res.finishReason == "length" {
		res.content += "\n（输出达到上限，已截断）"
	}
	if err == nil && strings.TrimSpace(res.content) == "" && len(res.toolCalls) == 0 {
		a.dumpEmptyCompletion(res)
		// 上游偶发空返回：最多再试两次（间隔 300ms/600ms），仍空再交给上层兜底。
		if retried, ok := a.retryEmptyCompletion(ctx, messages, false, res); ok {
			log.Printf("[agent] empty completion recovered by retry (first finish=%s)", res.finishReason)
			res = retried
		}
	}
	return res.content, err
}

const emptyRetryAttempts = 2

// retryEmptyCompletion 对空返回做有间隔的补试，降低上游偶发空包造成的“走神”。
func (a *HTTPAgent) retryEmptyCompletion(ctx context.Context, messages []ChatMessage, withTools bool, first completion) (completion, bool) {
	if !retryableEmpty(first.finishReason) {
		return first, false
	}
	for attempt := 0; attempt < emptyRetryAttempts; attempt++ {
		select {
		case <-time.After(time.Duration(attempt+1) * 300 * time.Millisecond):
		case <-ctx.Done():
			return first, false
		}
		got, err := a.completeOnce(ctx, messages, withTools)
		if err == nil && strings.TrimSpace(got.content) != "" {
			return got, true
		}
	}
	return first, false
}

func retryableEmpty(finishReason string) bool {
	reason := strings.ToLower(strings.TrimSpace(finishReason))
	return reason == "" || reason == "stop"
}

func (a *HTTPAgent) completeOnce(ctx context.Context, messages []ChatMessage, withTools bool) (completion, error) {
	globalRelease, err := concurrency.Acquire(ctx)
	if err != nil {
		return completion{}, fmt.Errorf("系统繁忙，请稍后重试：%w", err)
	}
	defer globalRelease()
	if a.usesAnthropicMessages() {
		return a.completeAnthropic(ctx, messages, withTools)
	}
	reqBody := map[string]interface{}{
		"model":      a.currentModel(),
		"messages":   messages,
		"max_tokens": a.currentLimit().MaxOutputTokens,
	}
	if withTools {
		tools := a.tools
		knowledge := a.knowledgeHandler()
		if tools == nil && a.shell != nil {
			tools = serverShellTools
		}
		if a.office != nil {
			tools = append(append([]map[string]any(nil), tools...), officeTools...)
		}
		if knowledge != nil {
			tools = append(append([]map[string]any(nil), tools...), knowledgeTools...)
		}
		if a.repo != nil {
			tools = append(append([]map[string]any(nil), tools...), repoTools...)
		}
		if a.recallHandler() != nil {
			tools = append(append([]map[string]any(nil), tools...), recallChatTools...)
		}
		if len(tools) > 0 {
			reqBody["tools"] = tools
		}
	}

	data, err := json.Marshal(reqBody)
	if err != nil {
		return completion{}, fmt.Errorf("序列化请求失败：%w", err)
	}
	release, err := a.currentLimiter().Acquire(ctx, estimateMessagesTokens(messages)+a.currentLimit().MaxOutputTokens)
	if err != nil {
		return completion{}, err
	}
	defer release()

	start := time.Now()
	res, err := a.doComplete(ctx, data)
	if err == nil {
		return res, nil
	}
	if res.status == 0 {
		return completion{}, err
	}
	if res.status == http.StatusBadRequest && strings.Contains(strings.ToLower(res.body), "max_tokens") {
		delete(reqBody, "max_tokens")
		data, _ = json.Marshal(reqBody)
		res, err = a.doComplete(ctx, data)
		if err == nil {
			return res, nil
		}
		if res.status == 0 {
			return completion{}, err
		}
	}
	log.Printf("[http] %s HTTP %d: %s", a.currentModel(), res.status, truncateForLog(res.body, 400))
	if retryableHTTPStatus(res.status) && time.Since(start) < httpRetryMaxElapsed && ctx.Err() == nil {
		log.Printf("[http] retrying %s once after HTTP %d", a.currentModel(), res.status)
		select {
		case <-ctx.Done():
			return completion{}, ctx.Err()
		case <-time.After(httpRetryDelay):
		}
		res, err = a.doComplete(ctx, data)
		if err == nil {
			return res, nil
		}
		if res.status == 0 {
			return completion{}, err
		}
		log.Printf("[http] %s HTTP %d after retry: %s", a.currentModel(), res.status, truncateForLog(res.body, 400))
	}
	return completion{status: res.status, body: res.body}, &HTTPStatusError{Status: res.status, Body: res.body, RetryAfter: res.retryAfter}
}

func (a *HTTPAgent) SetKnowledgeTool(handler KnowledgeToolHandler) {
	a.mu.Lock()
	a.knowledge = handler
	a.mu.Unlock()
}

func (a *HTTPAgent) SetToolOutputObserver(observer func(string, string, string)) {
	a.mu.Lock()
	a.toolOutputObserver = observer
	a.mu.Unlock()
}

func (a *HTTPAgent) SetSystemPromptProvider(provider func() string) {
	a.systemPromptProvider = provider
}

// HasCustomPersona reports whether the owner configured a character. Callers
// use it to avoid layering generic tone hints on top of a deliberate persona.
func (a *HTTPAgent) HasCustomPersona() bool {
	return strings.TrimSpace(a.systemPrompt) != ""
}

func (a *HTTPAgent) knowledgeHandler() KnowledgeToolHandler {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.knowledge
}

func (a *HTTPAgent) TakeOfficeArtifacts(conversationID string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	paths := a.officeArtifacts[conversationID]
	delete(a.officeArtifacts, conversationID)
	return paths
}

func (a *HTTPAgent) TakeToolReport(conversationID string) (ToolExecutionReport, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	report, ok := a.toolReports[conversationID]
	delete(a.toolReports, conversationID)
	return report, ok
}

// completeWithTools runs the function-calling loop: the model may ask for
// server_shell, the command runs, and the output is fed back until the model
// produces a plain answer (or the round cap is hit).
func (a *HTTPAgent) completeWithTools(ctx context.Context, conversationID string, messages []ChatMessage) (string, error) {
	return a.completeWithToolsLimit(ctx, conversationID, messages, maxToolRounds)
}

func (a *HTTPAgent) completeWithToolsLimit(ctx context.Context, conversationID string, messages []ChatMessage, maxRounds int) (string, error) {
	report := ToolExecutionReport{}
	defer func() {
		a.mu.Lock()
		a.toolReports[conversationID] = report
		a.mu.Unlock()
	}()
	if a.shell == nil && a.office == nil && a.knowledgeHandler() == nil && a.repo == nil && a.searchHandler == nil && a.elevationHandler == nil && a.tools == nil && a.recallHandler() == nil {
		return a.complete(ctx, messages)
	}
	msgs := append([]ChatMessage(nil), messages...)
	for round := 0; round < maxRounds; round++ {
		msgs = a.applySystemPrompt(msgs)
		res, err := a.completeOnce(ctx, msgs, true)
		if err != nil {
			// Some providers 400 on the tools field itself. Keep chat working by
			// dropping the tool loop for this turn instead of failing the reply.
			if round == 0 && (res.status == http.StatusBadRequest || res.status == http.StatusUnprocessableEntity) {
				if a.failClosedOnToolError {
					return "", fmt.Errorf("当前模型拒绝工具调用（HTTP %d），已停止自动执行", res.status)
				}
				log.Printf("[shell] provider rejected tools (HTTP %d), replying without server_shell", res.status)
				return a.complete(ctx, messages)
			}
			return "", err
		}
		if len(res.toolCalls) == 0 {
			if res.finishReason == "length" {
				res.content += "\n（输出达到上限，已截断）"
			}
			// 工具循环里同样可能遇到上游空返回；以前直接返回 ""，用户只看到“走神了”。
			if strings.TrimSpace(res.content) == "" {
				a.dumpEmptyCompletion(res)
				if retried, ok := a.retryEmptyCompletion(ctx, msgs, true, res); ok {
					log.Printf("[agent] empty completion recovered by retry (tool loop, first finish=%s)", res.finishReason)
					return retried.content, nil
				}
			}
			return res.content, nil
		}
		msgs = append(msgs, ChatMessage{Role: "assistant", Content: res.content, ToolCalls: res.toolCalls})
		for _, tc := range res.toolCalls {
			fullOutput := sanitizeToolOutput(a.runTool(ctx, conversationID, tc, &report))
			summarized := truncateToolOutput(fullOutput, defaultToolOutputLimit(tc.Function.Name))
			if a.toolOutputObserver != nil {
				a.toolOutputObserver(tc.Function.Name, fullOutput, summarized)
			}
			msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: tc.ID, Content: summarized})
		}
		rebalanceToolMessages(msgs, a.toolResultBudget)
		log.Printf("[shell] tool round %d finished (%d call(s))", round+1, len(res.toolCalls))
	}
	// The cap is a safety valve, not a failure: the tools already ran and their
	// side effects are real. Ask for a plain summary instead of dropping the
	// turn (and the user's history) entirely.
	msgs = append(msgs, ChatMessage{
		Role:    "user",
		Content: "工具调用轮次已达上限。请直接基于以上工具结果给出最终回答，不要再调用工具。",
	})
	if reply, err := a.complete(ctx, msgs); err == nil && strings.TrimSpace(reply) != "" {
		return reply, nil
	}
	return "", fmt.Errorf("工具调用轮数超过上限（%d）", maxRounds)
}

func (a *HTTPAgent) runTool(ctx context.Context, conversationID string, tc ToolCall, report *ToolExecutionReport) string {
	report.request(tc.Function.Name)
	if tc.Function.Name == "web_search" {
		if a.searchHandler == nil {
			report.failed(tc.Function.Name)
			return "当前会话未启用联网搜索"
		}
		var args struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			report.failed(tc.Function.Name)
			return "搜索参数解析失败：" + err.Error()
		}
		result, err := a.searchHandler(ctx, args.Query)
		if err != nil {
			report.failed(tc.Function.Name)
			return "搜索失败：" + err.Error()
		}
		report.executed(tc.Function.Name)
		return result
	}
	if tc.Function.Name == "vibe_request_elevation" {
		if a.elevationHandler == nil {
			report.failed(tc.Function.Name)
			return "当前会话不允许申请高权限操作"
		}
		var args struct {
			Command string `json:"command"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			report.failed(tc.Function.Name)
			return "高权限申请参数解析失败：" + err.Error()
		}
		result, err := a.elevationHandler(ctx, args.Command, args.Reason)
		if err != nil {
			report.failed(tc.Function.Name)
			return "高权限申请未执行：" + err.Error()
		}
		report.executed(tc.Function.Name)
		return result
	}
	if tc.Function.Name == "recall_chat" {
		handler := a.recallHandler()
		if handler == nil {
			report.failed(tc.Function.Name)
			return "当前会话未启用回忆检索"
		}
		var args struct {
			Query string `json:"query"`
			Days  int    `json:"days,omitempty"`
			Limit int    `json:"limit,omitempty"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			report.failed(tc.Function.Name)
			return "回忆检索参数解析失败：" + err.Error()
		}
		if strings.TrimSpace(args.Query) == "" {
			report.failed(tc.Function.Name)
			return "回忆检索关键词为空"
		}
		if args.Days <= 0 {
			args.Days = 30
		}
		if args.Days > 3650 {
			args.Days = 3650
		}
		if args.Limit <= 0 {
			args.Limit = 5
		}
		if args.Limit > 10 {
			args.Limit = 10
		}
		result, err := handler(ctx, conversationID, args.Query, args.Days, args.Limit)
		if err != nil {
			report.failed(tc.Function.Name)
			return "回忆检索失败：" + err.Error()
		}
		report.executed(tc.Function.Name)
		if strings.TrimSpace(result) == "" {
			return "没有检索到相关原话。"
		}
		return result
	}
	if tc.Function.Name == "kb_search" {
		knowledge := a.knowledgeHandler()
		if knowledge == nil {
			report.failed(tc.Function.Name)
			return "当前会话未启用知识库"
		}
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit,omitempty"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			report.failed(tc.Function.Name)
			return "知识库搜索参数解析失败：" + err.Error()
		}
		if strings.TrimSpace(args.Query) == "" {
			report.failed(tc.Function.Name)
			return "知识库搜索关键词为空"
		}
		if args.Limit <= 0 {
			args.Limit = 5
		}
		if args.Limit > 8 {
			args.Limit = 8
		}
		result, err := knowledge.SearchKnowledge(ctx, conversationID, args.Query, args.Limit)
		if err != nil {
			report.failed(tc.Function.Name)
			return "知识库搜索失败：" + err.Error()
		}
		report.executed(tc.Function.Name)
		return result
	}
	if tc.Function.Name == "office_inspect" || tc.Function.Name == "office_apply_edits" {
		if a.office == nil {
			report.failed(tc.Function.Name)
			return "当前会话未启用 Word/Excel 编辑"
		}
		var args struct {
			Path   string           `json:"path"`
			Output string           `json:"output,omitempty"`
			Edits  []map[string]any `json:"edits,omitempty"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			report.failed(tc.Function.Name)
			return "Office 参数解析失败：" + err.Error()
		}
		if strings.TrimSpace(args.Path) == "" {
			report.failed(tc.Function.Name)
			return "缺少要处理的 Word/Excel 文件路径"
		}
		var result string
		var err error
		log.Printf("[office] tool=%s path=%q output=%q edits=%d", tc.Function.Name, args.Path, args.Output, len(args.Edits))
		if tc.Function.Name == "office_inspect" {
			result, err = a.office.OfficeInspect(ctx, args.Path)
		} else {
			if len(args.Edits) == 0 {
				report.failed(tc.Function.Name)
				return "office_apply_edits 至少需要一项修改"
			}
			normalizeOfficeEdits(args.Edits)
			result, err = a.office.OfficeApplyEdits(ctx, args.Path, args.Output, args.Edits)
		}
		if err != nil {
			report.failed(tc.Function.Name)
			log.Printf("[office] tool=%s failed: %v", tc.Function.Name, err)
			return "Office 处理失败：" + err.Error()
		}
		report.executed(tc.Function.Name)
		if marker := officeArtifactMarker(result); marker != "" {
			a.mu.Lock()
			a.officeArtifacts[conversationID] = append(a.officeArtifacts[conversationID], marker)
			a.mu.Unlock()
			return "文件已生成：" + filepath.Base(marker) + "\n请把文件作为附件发给用户，不要复述服务器路径。"
		}
		return result
	}
	if isRepoTool(tc.Function.Name) {
		if a.repo == nil {
			report.failed(tc.Function.Name)
			return "当前会话未启用结构化仓库工具"
		}
		var args struct {
			Source      string `json:"source"`
			ArchivePath string `json:"archive_path"`
			Path        string `json:"path"`
			Depth       int    `json:"depth"`
			Query       string `json:"query"`
			MaxResults  int    `json:"max_results"`
			StartLine   int    `json:"start_line"`
			EndLine     int    `json:"end_line"`
			Command     string `json:"command"`
			Content     string `json:"content"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			report.failed(tc.Function.Name)
			return "仓库工具参数解析失败：" + err.Error()
		}
		var result string
		var err error
		switch tc.Function.Name {
		case "workspace_import":
			result, err = a.repo.WorkspaceImport(ctx, args.Source, args.ArchivePath)
		case "repo_tree":
			result, err = a.repo.RepoTree(ctx, args.Path, args.Depth)
		case "repo_search":
			if strings.TrimSpace(args.Query) == "" {
				report.failed(tc.Function.Name)
				return "repo_search 缺少搜索关键词"
			}
			result, err = a.repo.RepoSearch(ctx, args.Path, args.Query, args.MaxResults)
		case "repo_read":
			if strings.TrimSpace(args.Path) == "" {
				report.failed(tc.Function.Name)
				return "repo_read 缺少文件路径"
			}
			result, err = a.repo.RepoRead(ctx, args.Path, args.StartLine, args.EndLine)
		case "test_run":
			if strings.TrimSpace(args.Command) == "" {
				report.failed(tc.Function.Name)
				return "test_run 缺少命令"
			}
			report.command(tc.Function.Name, args.Command)
			result, err = a.repo.TestRun(ctx, args.Command)
		case "file_write":
			if strings.TrimSpace(args.Path) == "" {
				report.failed(tc.Function.Name)
				return "file_write 缺少文件路径"
			}
			report.command(tc.Function.Name, "file_write "+args.Path)
			result, err = a.repo.FileWrite(ctx, args.Path, args.Content)
		}
		if err != nil {
			report.failed(tc.Function.Name)
			return "仓库工具执行失败：" + err.Error()
		}
		report.executed(tc.Function.Name)
		return result
	}
	if tc.Function.Name != serverShellToolName {
		report.failed(tc.Function.Name)
		return "未知工具：" + tc.Function.Name
	}
	if a.shell == nil {
		report.failed(tc.Function.Name)
		return "当前会话未启用服务器命令"
	}
	var args struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		report.failed(tc.Function.Name)
		return "命令参数解析失败：" + err.Error()
	}
	log.Printf("[shell] requested: %s", truncateForLog(args.Command, 300))
	report.command(tc.Function.Name, args.Command)
	out, err := a.shell.RunFor(ctx, conversationID, args.Command)
	if err != nil {
		if strings.Contains(err.Error(), "安全策略拦截") {
			report.blocked(tc.Function.Name)
		} else {
			report.failed(tc.Function.Name)
		}
		if strings.TrimSpace(out) == "" {
			return err.Error()
		}
		return out + "\n[" + err.Error() + "]"
	}
	if strings.Contains(out, "未执行：这条命令需要用户本人确认") {
		report.staged(tc.Function.Name)
	} else {
		report.executed(tc.Function.Name)
	}
	return out
}

func (a *HTTPAgent) doComplete(ctx context.Context, data []byte) (completion, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(data))
	if err != nil {
		return completion{}, fmt.Errorf("创建请求失败：%w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if a.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.apiKey)
	}
	for k, v := range a.headers {
		req.Header.Set(k, v)
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return completion{}, fmt.Errorf("模型响应超时，请稍后再试")
		}
		return completion{}, fmt.Errorf("HTTP 请求失败：%w", err)
	}
	defer resp.Body.Close()

	body, err := readHTTPResponse(resp.Body)
	if err != nil {
		return completion{status: resp.StatusCode}, fmt.Errorf("读取响应失败：%w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return completion{status: resp.StatusCode, body: string(body), retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}, fmt.Errorf("接口返回 HTTP %d", resp.StatusCode)
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content   string     `json:"content"`
				ToolCalls []ToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return completion{}, fmt.Errorf("解析响应失败：%w", err)
	}

	if len(result.Choices) == 0 {
		return completion{}, fmt.Errorf("响应里没有可选结果")
	}
	return completion{
		content:          result.Choices[0].Message.Content,
		toolCalls:        result.Choices[0].Message.ToolCalls,
		finishReason:     result.Choices[0].FinishReason,
		completionTokens: result.Usage.CompletionTokens,
		body:             string(body),
	}, nil
}

func retryableHTTPStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

type HTTPStatusError struct {
	Status     int
	Body       string
	RetryAfter time.Duration
}

func (e *HTTPStatusError) Error() string {
	return friendlyHTTPError(e.Status, e.Body).Error()
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		return time.Until(when)
	}
	return 0
}

// friendlyHTTPError keeps provider JSON out of the chat window; the raw body
// still lands in the log for diagnosis.
func friendlyHTTPError(status int, body string) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("模型接口拒绝了请求（HTTP %d），检查 API Key 是否有效", status)
	case status == http.StatusTooManyRequests:
		return fmt.Errorf("模型接口限流了（HTTP 429），过一会儿再试")
	case status == http.StatusBadGateway, status == http.StatusServiceUnavailable, status == http.StatusGatewayTimeout:
		return fmt.Errorf("模型服务现在太忙（HTTP %d），请稍后再试", status)
	case status >= 500:
		return fmt.Errorf("模型服务出错（HTTP %d），请稍后再试", status)
	default:
		if msg := providerErrorMessage(body); msg != "" {
			return fmt.Errorf("模型请求被拒（HTTP %d）：%s", status, msg)
		}
		return fmt.Errorf("模型请求被拒（HTTP %d），详情见日志", status)
	}
}

// providerErrorMessage extracts the human-readable message from an OpenAI-style
// error body (object or array) so WeChat never shows raw provider JSON.
func providerErrorMessage(body string) string {
	type errObj struct {
		Error json.RawMessage `json:"error"`
	}
	var list []errObj
	if json.Unmarshal([]byte(body), &list) == nil && len(list) > 0 {
		return errorDetail(list[0].Error)
	}
	var one errObj
	if json.Unmarshal([]byte(body), &one) == nil {
		return errorDetail(one.Error)
	}
	return ""
}

func errorDetail(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
		return truncateForLog(s, 120)
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && strings.TrimSpace(obj.Message) != "" {
		return truncateForLog(obj.Message, 120)
	}
	return ""
}

func truncateForLog(s string, max int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	r := []rune(s)
	if max <= 0 || len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func (a *HTTPAgent) chat(ctx context.Context, conversationID string, content any) (string, error) {
	return a.chatWithLimit(ctx, conversationID, content, maxToolRounds)
}

func (a *HTTPAgent) chatWithLimit(ctx context.Context, conversationID string, content any, maxRounds int) (string, error) {
	unlock := a.acquireConversationTurn(conversationID)
	defer unlock()
	messages, err := a.buildMessagesWithBudget(ctx, conversationID, content)
	if err != nil {
		return "", err
	}

	reply, err := a.completeWithToolsLimit(ctx, conversationID, messages, maxRounds)
	if err != nil {
		return "", err
	}

	// Save to history
	a.mu.Lock()
	a.history[conversationID] = append(a.history[conversationID],
		ChatMessage{Role: "user", Content: content},
		ChatMessage{Role: "assistant", Content: reply},
	)
	// Trim history
	if len(a.history[conversationID]) > a.maxHistory*2 {
		a.history[conversationID] = a.history[conversationID][len(a.history[conversationID])-a.maxHistory*2:]
	}
	a.mu.Unlock()

	return reply, nil
}

func (a *HTTPAgent) applySystemPrompt(messages []ChatMessage) []ChatMessage {
	if a.systemPromptProvider == nil {
		return messages
	}
	prompt := a.systemPromptProvider()
	if prompt == "" {
		return messages
	}
	for i := range messages {
		if messages[i].Role == "system" {
			messages[i].Content = prompt
			return messages
		}
	}
	return append([]ChatMessage{{Role: "system", Content: prompt}}, messages...)
}

func (a *HTTPAgent) buildMessages(conversationID string, content any) []ChatMessage {
	var messages []ChatMessage
	messages = append(messages, ChatMessage{Role: "system", Content: a.systemPromptText()})
	if hist, ok := a.history[conversationID]; ok {
		messages = append(messages, hist...)
	}
	messages = append(messages, ChatMessage{Role: "user", Content: content})
	return messages
}

func buildNativeMediaContent(message string, attachments []Attachment) ([]chatContentPart, error) {
	parts := make([]chatContentPart, 0, len(attachments)+1)
	if strings.TrimSpace(message) != "" {
		parts = append(parts, chatContentPart{Type: "text", Text: message})
	}

	for _, attachment := range attachments {
		mediaType := attachment.MIMEType
		if mediaType == "" {
			mediaType = mime.TypeByExtension(filepath.Ext(attachment.Path))
		}
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(mediaType, ";")[0]))
		if !strings.HasPrefix(mediaType, "image/") && !strings.HasPrefix(mediaType, "video/") {
			return nil, fmt.Errorf("不支持的媒体类型 %q", mediaType)
		}

		data, err := os.ReadFile(attachment.Path)
		if err != nil {
			return nil, fmt.Errorf("读取附件 %q 失败：%w", attachment.Path, err)
		}
		media := &chatMediaURL{URL: "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data)}
		part := chatContentPart{Type: "image_url", ImageURL: media}
		if strings.HasPrefix(mediaType, "video/") {
			part = chatContentPart{Type: "video_url", VideoURL: media}
		}
		parts = append(parts, part)
	}

	return parts, nil
}

// dumpEmptyCompletion 记录模型返回空内容时的原始响应，用于定位是拦截、思考占满还是协议异常。
func (a *HTTPAgent) dumpEmptyCompletion(res completion) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	path := filepath.Join(home, ".weclaw", "empty-replies.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	body := res.body
	if len(body) > 8192 {
		body = body[:8192]
	}
	fmt.Fprintf(f, `%s model=%s finish=%s completion_tokens=%d raw_bytes=%d safety_marker=%v
%s
---
`,
		time.Now().Format("2006-01-02 15:04:05"), a.currentModel(), res.finishReason,
		res.completionTokens, len(res.body), strings.Contains(res.body, "safety") || strings.Contains(res.body, "blockReason"), body)
	log.Printf("[agent] empty completion: finish=%s completion_tokens=%d raw_bytes=%d (see %s)",
		res.finishReason, res.completionTokens, len(res.body), path)
}
