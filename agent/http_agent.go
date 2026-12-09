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
	endpoint     string
	protocol     string
	apiKey       string
	headers      map[string]string
	model        string
	systemPrompt string
	// systemPromptProvider 是**按会话（＝user scope）取身份文本**的唯一入口（批 13B R-1）。
	// 改口径前它是 `func() string`、全仓零调用点，账号身份只能落在构造期写死的
	// systemPrompt 上——那是"接了但没人配"的恒哑巴形状（A16）。
	systemPromptProvider  func(conversationID string) string
	httpClient            *http.Client
	mu                    sync.Mutex
	history               map[string][]ChatMessage // conversationID -> messages
	historyFetched        map[string]int           // conversationID -> 最近一次 RestoreHistory 传入条数（P1-27）
	summaries             map[string]summaryState
	summaryScope          map[string]string
	summaryBackfill       map[string]bool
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

// EmptyReplyFallbackText 是模型空返回后真正发给用户的即时句。
// 它同时写进进程内 history（见 chatWithLimit），所以只留这一份字面量，
// 避免 messaging 的出站句与历史里的 assistant 行各说一套。
const EmptyReplyFallbackText = "唔……模型那边刚刚卡了一下，我先应你一声，缓过来就接着说。"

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
		historyFetched:        make(map[string]int),
		summaries:             make(map[string]summaryState),
		summaryScope:          make(map[string]string),
		summaryBackfill:       make(map[string]bool),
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
	a.restoreHistory(conversationID, "", messages, nil)
}

// RestoreHistoryWithMeta also receives session and message identities. The
// summary file is only preserved for the same session, and messages older than
// the in-memory window are folded into a traceable summary in the background.
func (a *HTTPAgent) RestoreHistoryWithMeta(conversationID, sessionID string, messages []ChatMessage, meta []HistoryMessageMeta) {
	a.restoreHistory(conversationID, sessionID, messages, meta)
}

func (a *HTTPAgent) restoreHistory(conversationID, sessionID string, messages []ChatMessage, meta []HistoryMessageMeta) {
	unlock := a.acquireConversationTurn(conversationID)
	defer unlock()
	hasMeta := len(meta) == len(messages)
	hist := make([]ChatMessage, 0, len(messages))
	histMeta := make([]HistoryMessageMeta, 0, len(messages))
	for i, msg := range messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		content, ok := msg.Content.(string)
		if !ok || strings.TrimSpace(content) == "" {
			continue
		}
		hist = append(hist, ChatMessage{Role: msg.Role, Content: content})
		if hasMeta {
			histMeta = append(histMeta, meta[i])
		} else {
			histMeta = append(histMeta, HistoryMessageMeta{})
		}
	}
	// 同语义共三落点（AppendHistory／RestoreHistory 及 :1275 追加后裁剪）：改值须同批。
	var older []ChatMessage
	var olderMeta []HistoryMessageMeta
	if len(hist) > a.maxHistory*2 {
		cut := len(hist) - a.maxHistory*2
		older = append(older, hist[:cut]...)
		olderMeta = append(olderMeta, histMeta[:cut]...)
		hist = hist[cut:]
		histMeta = histMeta[cut:]
	}
	a.mu.Lock()
	a.history[conversationID] = hist
	if a.historyFetched == nil {
		a.historyFetched = make(map[string]int)
	}
	a.historyFetched[conversationID] = len(messages)
	a.mu.Unlock()
	a.preserveSummaryForSession(conversationID, sessionID)
	if sessionID != "" {
		a.setSummaryScope(conversationID, sessionID)
	}
	// P1-27：日志打“抓到的(non-empty text)”与“实际留在内存的”成对读数，
	// 避免 [session] restored 只报截断前条数、系统性高估上下文。
	log.Printf("[session] restore_keep kept=%d fetched=%d cap=%d max_history=%d conversation=%s",
		len(hist), len(messages), a.maxHistory*2, a.maxHistory, conversationID)
	if !hasMeta {
		olderMeta = nil
	}
	a.maybeBackfillSummary(conversationID, sessionID, len(hist), older, olderMeta)
}

// HistoryStats 返回最近一次恢复的读数（P1-27/P1-28）：kept=当前内存条数，
// fetched=恢复时传入条数，cap=2*maxHistory，maxHistory 原值。
func (a *HTTPAgent) HistoryStats(conversationID string) (kept, fetched, cap, maxHistory int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept = len(a.history[conversationID])
	fetched = a.historyFetched[conversationID]
	if fetched < kept {
		fetched = kept
	}
	return kept, fetched, a.maxHistory * 2, a.maxHistory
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

// taskReplyInstruction 是聊天链路的出站约束，不是摘要提示词里的“不要写旁白”。
// 任务型消息（做事、查信息、排错、要结果）首句必须先给结论或必要追问；
// 动作/表情/环境旁白只留给闲聊和角色扮演，干活时不用。
const taskReplyInstruction = "【任务回复】当用户在让你做事、查信息、排错或要结果时，第一句先给结论或一句必要的追问，不要用“请稍等”“我马上查”这类空承诺开头；没有实际结果就先直说没查到或需要对方提供什么信息，不要编造数据；动作、表情、环境等旁白只用于闲聊和角色扮演，干活时不用写旁白。"

// outboundRulePriorityInstruction 是"接 5 挡 1"口径下的规则优先级（批 7 R4）。
// 把"人设不得覆盖这些规则"按用户口径拆成
// 「事实与安全类规则优先于人设；语气与风格仍由人设决定」。
const outboundRulePriorityInstruction = "【规则优先级】事实与安全类规则优先于人设；语气与风格仍由人设决定。"

// ChatWithPersona 是"不带历史的一句话"（系统正文的人设包装、走神兜底句）。
// 身份同样走 systemIdentityText：批 13B R-1 要求运行时只有一份可调用来源，
// 所以这里不再直接读 `a.systemPrompt` 原文；conversationID 传空串＝账号级身份
// （没有具体用户 scope 时由 provider 侧回落到人设素材的静态适配版）。
// ChatWithPersona 是"不带历史的一句话"（系统正文的人设包装、走神兜底句）。
// conversationID 是必填的会话 scope（account:N/user:M）：身份按它取，
// 传空会退回构造期原文/静态兜底——调用方必须把真实 scope 传下来（P0-11b）。
func (a *HTTPAgent) ChatWithPersona(ctx context.Context, conversationID, message string) (string, error) {
	assembly, err := a.promptAssembler().Build(ctx, PromptRequest{
		ConversationID:  conversationID,
		Content:         message,
		OmitConstraints: true,
	})
	if err != nil {
		return "", err
	}
	return a.completeMeta(ctx, assembly.Messages, dumpSentMeta{ConversationID: conversationID, Exit: "persona", Messages: assembly.Messages})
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
	return a.completeMeta(ctx, messages, dumpSentMeta{Exit: "complete", Messages: messages})
}

// completeMeta 在 dump 里带上出口与归属会话；空 conversationID 只用于无会话的一次性调用
// （人设包装、摘要等），主聊天链一律传真实 scope（多账号隔离口径）。
func (a *HTTPAgent) completeMeta(ctx context.Context, messages []ChatMessage, meta dumpSentMeta) (string, error) {
	meta.Messages = messages
	meta.BudgetClass = BudgetClassFromContext(ctx)
	res, err := a.completeOnce(ctx, messages, false, meta)
	if res.finishReason == "length" {
		// 只进日志，不进用户可见正文：体验底线 §1「零提示」——不得在回复里解释她自己的规则。
		log.Printf("[agent] output hit max_tokens (model=%s completion_tokens=%d) — truncation notice suppressed", a.currentModel(), res.completionTokens)
	}
	if err == nil && strings.TrimSpace(res.content) == "" && len(res.toolCalls) == 0 {
		a.dumpEmptyCompletion(res)
		// 上游偶发空返回：最多再试两次（间隔 300ms/600ms），仍空再交给上层兜底。
		// complete() 的调用方（persona wrap／summary／recall）本就无会话 scope，conv 传空串，
		// 账号归属由 messaging 侧 [empty-fallback] account_id= 那条兜住。
		if retried, ok := a.retryEmptyCompletion(ctx, messages, false, meta.ConversationID, res); ok {
			log.Printf("[agent] empty completion recovered by retry (first finish=%s)", res.finishReason)
			res = retried
		}
	}
	return res.content, err
}

const emptyRetryAttempts = 2

// retryEmptyCompletion 对空返回做有间隔的补试，降低上游偶发空包造成的“走神”。
// conversationID 只用于打点归属（多账号隔离口径：任何计数读数必须能落到具体账号/用户），
// 不参与补试逻辑。
func (a *HTTPAgent) retryEmptyCompletion(ctx context.Context, messages []ChatMessage, withTools bool, conversationID string, first completion) (completion, bool) {
	if !retryableEmpty(first.finishReason) {
		// P0-10 ①的“独立处置”：白名单外的空返回**不补试**（content_filter 重试不变出内容，
		// 只白烧 300ms/600ms），但必须**可见**——否则这类吞消息在日志里等于不存在。
		log.Printf("[agent] empty completion skipped finish=%s conv=%s retried=0", first.finishReason, conversationID)
		return first, false
	}
	for attempt := 0; attempt < emptyRetryAttempts; attempt++ {
		select {
		case <-time.After(time.Duration(attempt+1) * 300 * time.Millisecond):
		case <-ctx.Done():
			log.Printf("[agent] empty completion abandoned finish=%s conv=%s retried=%d", first.finishReason, conversationID, attempt)
			return first, false
		}
		got, err := a.completeOnce(ctx, messages, withTools, dumpSentMeta{
			ConversationID: conversationID,
			Exit:           "empty_retry",
			Round:          attempt + 1,
			Messages:       messages,
			BudgetClass:    BudgetClassFromContext(ctx),
		})
		if err == nil && strings.TrimSpace(got.content) != "" {
			return got, true
		}
	}
	// 补试两次仍空：交给上层的“先应一声＋补发队列”，不得静默（P0-10 ②的入口）。
	log.Printf("[agent] empty completion unrecovered finish=%s conv=%s retried=%d", first.finishReason, conversationID, emptyRetryAttempts)
	return first, false
}

// retryableEmpty 决定哪些空返回值得补试（批 13H 移植现网 fix.3-①）。
// malformed_response 是现网空返回的真实形状（上游返回 200 但没有内容），补试能拿回
// 内容——12-05 当日 8 次空返回 8/8 全是它，旧白名单只认 ""/stop 导致"最多再试两次"
// 对这类失败根本不执行（现网 `recovered by retry` 计数 12-04＝0、12-05＝0＝死掉的防护）。
// content_filter 是上游主动拒绝，补试只会白烧间隔，留在白名单外（但不再是静默：见
// retryEmptyCompletion 的 skipped 打点）。
func retryableEmpty(finishReason string) bool {
	reason := strings.ToLower(strings.TrimSpace(finishReason))
	return reason == "" || reason == "stop" || reason == "malformed_response"
}

func (a *HTTPAgent) completeOnce(ctx context.Context, messages []ChatMessage, withTools bool, meta dumpSentMeta) (completion, error) {
	if len(meta.Messages) == 0 {
		meta.Messages = messages
	}
	globalRelease, err := concurrency.Acquire(ctx)
	if err != nil {
		return completion{}, fmt.Errorf("系统繁忙，请稍后重试：%w", err)
	}
	defer globalRelease()
	if a.usesAnthropicMessages() {
		return a.completeAnthropic(ctx, messages, withTools, meta)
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
	res, err := a.doComplete(ctx, data, meta)
	if err == nil {
		return res, nil
	}
	if res.status == 0 {
		return completion{}, err
	}
	if res.status == http.StatusBadRequest && strings.Contains(strings.ToLower(res.body), "max_tokens") {
		delete(reqBody, "max_tokens")
		data, _ = json.Marshal(reqBody)
		res, err = a.doComplete(ctx, data, meta)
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
		res, err = a.doComplete(ctx, data, meta)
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

// SetSystemPromptProvider 装配**运行时身份的唯一可调用入口**（批 13B R-1/R-5）。
// provider 按 conversationID（聊天主链路里＝`account:N/user:M` scope）取适配版身份文本。
// 摘掉调用点 ⇒ system 段退回 legacy `systemPrompt` ⇒ 批 13B 的 N13B-03 针变红。
func (a *HTTPAgent) SetSystemPromptProvider(provider func(conversationID string) string) {
	a.mu.Lock()
	a.systemPromptProvider = provider
	a.mu.Unlock()
}

// systemPromptProviderFor 取当前装配的 provider（可能为 nil）。
func (a *HTTPAgent) systemPromptProviderFor() func(conversationID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.systemPromptProvider
}

// systemIdentityText 返回本轮进 system 段的身份文本。**同一时刻只允许一份可调用来源**：
// provider 给出了非空适配版 ⇒ 只用它，构造期原文**不再叠加**上去（R-1 要防的正是两份同时在串里）；
// provider 为空（还没提炼出 origin、或单账号 legacy 路径没有账号库）⇒ 才回落 `systemPrompt`。
func (a *HTTPAgent) systemIdentityText(conversationID string) string {
	if provider := a.systemPromptProviderFor(); provider != nil {
		if text := strings.TrimSpace(provider(conversationID)); text != "" {
			return text
		}
	}
	return strings.TrimSpace(a.systemPrompt)
}

// systemIdentitySource 回答"这轮 system 段的身份来自哪一份"（A14：读数要有归属）。
// 生产调用点只有一个：prompt-dump 的 `identity_source` 字段（dumpOutboundMessages），
// 用来在现网直接区分"适配版进了串"与"构造期原文进了串"，不用回读代码。
func (a *HTTPAgent) systemIdentitySource(conversationID string) string {
	if provider := a.systemPromptProviderFor(); provider != nil {
		if strings.TrimSpace(provider(conversationID)) != "" {
			return "adapted"
		}
	}
	if strings.TrimSpace(a.systemPrompt) != "" {
		return "legacy_persona_raw"
	}
	return "none"
}

// logIdentityNoneOnOutbound 只在**请求真正发出后**补一行 none 观测。
// 单位＝每次 outbound 请求；一次 Chat 可能因工具轮/重试产生多次请求，每请求各一条。
// 放在 doComplete/doAnthropicComplete 的 Do 之后，避免构造期/预算装配期刷屏；
// 依据实发 messages 的结构判断身份缺失，不再调 provider（否则 origin 分支会多打一条）。
func (a *HTTPAgent) logIdentityNoneOnOutbound(meta dumpSentMeta) {
	accountID, ok := accountIDFromConversation(meta.ConversationID)
	if !ok {
		return
	}
	system := sentPersonaSystem(meta.Messages)
	if system != "" && !strings.HasPrefix(system, factConstraintInstruction) {
		return
	}
	log.Printf("[identity] account_id=%d conversation=%s identity_source=none", accountID, meta.ConversationID)
}

func accountIDFromConversation(conversationID string) (int64, bool) {
	const prefix = "account:"
	if !strings.HasPrefix(conversationID, prefix) {
		return 0, false
	}
	rest := strings.TrimPrefix(conversationID, prefix)
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return 0, false
	}
	accountID, err := strconv.ParseInt(rest[:slash], 10, 64)
	if err != nil {
		return 0, false
	}
	return accountID, true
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

// recordOfficeArtifact 是侧车产出进"待发附件"清单的唯一入口：命中 [[office-file:PATH]]
// 标记就登记到本会话，并返回给模型的短回执（短回执里不带服务器路径，免得她复述出来）。
// 未命中时返回 ("", false)，调用方原样把 result 发回模型。
func (a *HTTPAgent) recordOfficeArtifact(conversationID, result string) (string, bool) {
	marker := officeArtifactMarker(result)
	if marker == "" {
		return "", false
	}
	a.mu.Lock()
	a.officeArtifacts[conversationID] = append(a.officeArtifacts[conversationID], marker)
	a.mu.Unlock()
	return "文件已生成：" + filepath.Base(marker) + "\n请把文件作为附件发给用户，不要复述服务器路径。", true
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
	estimateAssembly, err := a.promptAssembler().Build(ctx, PromptRequest{ConversationID: conversationID, SystemOnly: true})
	if err != nil {
		return "", err
	}
	estimateSystem := estimateAssembly.SystemText
	if a.shell == nil && a.office == nil && a.knowledgeHandler() == nil && a.repo == nil && a.searchHandler == nil && a.elevationHandler == nil && a.tools == nil && a.recallHandler() == nil {
		return a.completeMeta(ctx, messages, dumpSentMeta{ConversationID: conversationID, Exit: "no_tools", Messages: messages, EstimateSystem: estimateSystem})
	}
	msgs := append([]ChatMessage(nil), messages...)
	for round := 0; round < maxRounds; round++ {
		res, err := a.completeOnce(ctx, msgs, true, dumpSentMeta{
			ConversationID: conversationID,
			Exit:           "tool_loop",
			Round:          round + 1,
			Messages:       msgs,
			EstimateSystem: estimateSystem,
			BudgetClass:    BudgetClassFromContext(ctx),
		})
		if err != nil {
			// Some providers 400 on the tools field itself. Keep chat working by
			// dropping the tool loop for this turn instead of failing the reply.
			if round == 0 && (res.status == http.StatusBadRequest || res.status == http.StatusUnprocessableEntity) {
				if a.failClosedOnToolError {
					return "", fmt.Errorf("当前模型拒绝工具调用（HTTP %d），已停止自动执行", res.status)
				}
				log.Printf("[shell] provider rejected tools (HTTP %d), replying without server_shell", res.status)
				return a.completeMeta(ctx, messages, dumpSentMeta{ConversationID: conversationID, Exit: "tools_rejected", Messages: messages, EstimateSystem: estimateSystem})
			}
			return "", err
		}
		if len(res.toolCalls) == 0 {
			if res.finishReason == "length" {
				// 同 complete()：截断提示只进日志，不进正文。
				log.Printf("[agent] output hit max_tokens in tool loop (model=%s conversation=%s completion_tokens=%d) — truncation notice suppressed", a.currentModel(), conversationID, res.completionTokens)
			}
			// 工具循环里同样可能遇到上游空返回；以前直接返回 ""，用户只看到“走神了”。
			if strings.TrimSpace(res.content) == "" {
				a.dumpEmptyCompletion(res)
				if retried, ok := a.retryEmptyCompletion(ctx, msgs, true, conversationID, res); ok {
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
	if reply, err := a.completeMeta(ctx, msgs, dumpSentMeta{ConversationID: conversationID, Exit: "rounds_exhausted", Messages: msgs, EstimateSystem: estimateSystem}); err == nil && strings.TrimSpace(reply) != "" {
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
	if tc.Function.Name == "office_create" {
		if a.office == nil {
			report.failed(tc.Function.Name)
			return "当前会话未启用 Word/Excel 编辑"
		}
		var spec OfficeCreateSpec
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &spec); err != nil {
			report.failed(tc.Function.Name)
			return "Office 参数解析失败：" + err.Error()
		}
		result, err := a.office.OfficeCreate(ctx, spec)
		if err != nil {
			report.failed(tc.Function.Name)
			log.Printf("[office] tool=office_create kind=%q filename=%q failed: %v", spec.Kind, spec.Filename, err)
			return "Office 处理失败：" + err.Error()
		}
		report.executed(tc.Function.Name)
		log.Printf("[office] tool=office_create kind=%q filename=%q headers=%d rows=%d", spec.Kind, spec.Filename, len(spec.Headers), len(spec.Rows))
		if text, recorded := a.recordOfficeArtifact(conversationID, result); recorded {
			return text
		}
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
		if text, recorded := a.recordOfficeArtifact(conversationID, result); recorded {
			return text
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

func (a *HTTPAgent) doComplete(ctx context.Context, data []byte, meta dumpSentMeta) (completion, error) {
	a.dumpSentRequest(meta, data)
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
			// ⚠ 必须 %w 带上 context.DeadlineExceeded（批 13 · N13-12）：
			// 原来只返回裸文本，上层 ClassifyAgentError 的 errors.Is 判不出来，
			// 超时永远落到 unknown ⇒「这轮等太久了…」那句永不出，用户看到的是
			// 「这轮没跑通」。文案不变，只补回可判定的类型。
			return completion{}, fmt.Errorf("模型响应超时，请稍后再试：%w", context.DeadlineExceeded)
		}
		return completion{}, fmt.Errorf("HTTP 请求失败：%w", err)
	}
	a.logIdentityNoneOnOutbound(meta)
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
	assembly, err := a.promptAssembler().Build(ctx, PromptRequest{
		ConversationID: conversationID,
		Content:        content,
		WithHistory:    true,
		WithSummary:    true,
	})
	if err != nil {
		return "", err
	}
	messages := assembly.Messages

	reply, err := a.completeWithToolsLimit(ctx, conversationID, messages, maxRounds)
	if err != nil {
		return "", err
	}

	// Save to history
	a.mu.Lock()
	if strings.TrimSpace(reply) == "" {
		// P1-30(e)：空回合只补进程内 history——user 原话 + 真正发出去的兜底句。
		// 返回值仍是空串，让 messaging 的归档条件（handler.go:1695 非空才写）
		// 保持 chat_archive 里没有这条兜底；也不碰 chat_session_messages。
		// 边界：重启／/resume 后历史从持久化会话重建，这一轮仍会缺，
		// 那层属 P1-30 的 (a)/(b)，本批不做。
		a.history[conversationID] = append(a.history[conversationID],
			ChatMessage{Role: "user", Content: content},
			ChatMessage{Role: "assistant", Content: EmptyReplyFallbackText},
		)
	} else {
		a.history[conversationID] = append(a.history[conversationID],
			ChatMessage{Role: "user", Content: content},
			ChatMessage{Role: "assistant", Content: reply},
		)
	}
	// Trim history（同语义三落点之一：改值须与 AppendHistory／RestoreHistory 同批）。
	if len(a.history[conversationID]) > a.maxHistory*2 {
		a.history[conversationID] = a.history[conversationID][len(a.history[conversationID])-a.maxHistory*2:]
	}
	a.mu.Unlock()

	return reply, nil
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
