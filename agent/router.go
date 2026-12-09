package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const fallbackPendingTTL = 5 * time.Minute

type FallbackRequiredError struct {
	Primary    string
	Fallbacks  []string
	Cause      error
	RetryAfter time.Duration
}

func (e *FallbackRequiredError) Error() string {
	return fmt.Sprintf("主模型 %s 暂不可用：%v", e.Primary, e.Cause)
}

type fallbackRequest struct {
	Kind        string
	Content     any
	Attachments []Attachment
	CreatedAt   time.Time
	Err         *FallbackRequiredError
}

type RoutingAgent struct {
	primary   *HTTPAgent
	fallbacks map[string]*HTTPAgent
	order     []string

	mu      sync.RWMutex
	current *HTTPAgent
	pending map[string]*fallbackRequest
}

func NewRoutingAgent(primary *HTTPAgent, fallbacks map[string]*HTTPAgent, order []string) *RoutingAgent {
	if order == nil {
		order = make([]string, 0, len(fallbacks))
		for name := range fallbacks {
			order = append(order, name)
		}
		sort.Strings(order)
	}
	return &RoutingAgent{
		primary:   primary,
		fallbacks: fallbacks,
		order:     order,
		current:   primary,
		pending:   make(map[string]*fallbackRequest),
	}
}

func (a *RoutingAgent) active() *HTTPAgent {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.current
}

func (a *RoutingAgent) Info() AgentInfo { return a.active().Info() }
func (a *RoutingAgent) SetCwd(cwd string) {
	a.primary.SetCwd(cwd)
	for _, agent := range a.fallbacks {
		agent.SetCwd(cwd)
	}
}
func (a *RoutingAgent) Shell() *ServerShell { return a.active().Shell() }

func (a *RoutingAgent) ResetSession(ctx context.Context, conversationID string) (string, error) {
	a.primary.ResetSession(ctx, conversationID)
	for _, agent := range a.fallbacks {
		agent.ResetSession(ctx, conversationID)
	}
	a.mu.Lock()
	a.current = a.primary
	delete(a.pending, conversationID)
	a.mu.Unlock()
	return "", nil
}

// SetSystemPromptProvider 把运行时身份入口同时挂到主/备用 agent，避免账号路径
// 因启用 fallback 而退回构造期原文（与 HTTPAgent 的单入口语义一致）。
func (a *RoutingAgent) SetSystemPromptProvider(provider func(string) string) {
	a.primary.SetSystemPromptProvider(provider)
	for _, fallback := range a.fallbacks {
		fallback.SetSystemPromptProvider(provider)
	}
}

func (a *RoutingAgent) SnapshotHistory(conversationID string) []ChatMessage {
	return a.active().SnapshotHistory(conversationID)
}

func (a *RoutingAgent) RestoreHistory(conversationID string, messages []ChatMessage) {
	a.primary.RestoreHistory(conversationID, messages)
	for _, fallback := range a.fallbacks {
		fallback.RestoreHistory(conversationID, messages)
	}
}

func (a *RoutingAgent) RestoreHistoryWithMeta(conversationID, sessionID string, messages []ChatMessage, meta []HistoryMessageMeta) {
	a.primary.RestoreHistoryWithMeta(conversationID, sessionID, messages, meta)
	for _, fallback := range a.fallbacks {
		fallback.RestoreHistoryWithMeta(conversationID, sessionID, messages, meta)
	}
}

func (a *RoutingAgent) Models() []string     { return a.primary.Models() }
func (a *RoutingAgent) CurrentModel() string { return a.primary.CurrentModel() }
func (a *RoutingAgent) SetModel(name string) error {
	if err := a.primary.SetModel(name); err != nil {
		return err
	}
	a.mu.Lock()
	a.current = a.primary
	a.mu.Unlock()
	return nil
}
func (a *RoutingAgent) ProbeModels(ctx context.Context) []ModelProbe {
	return a.primary.ProbeModels(ctx)
}

func (a *RoutingAgent) Chat(ctx context.Context, conversationID, message string) (string, error) {
	return a.chat(ctx, conversationID, "chat", message, nil)
}

func (a *RoutingAgent) ChatWithAttachments(ctx context.Context, conversationID, message string, attachments []Attachment) (string, error) {
	return a.chat(ctx, conversationID, "attachments", message, attachments)
}

func (a *RoutingAgent) ChatClean(ctx context.Context, message string) (string, error) {
	return a.chat(ctx, "clean", "clean", message, nil)
}

// ChatWithPersona 把真实会话 scope 透传下去（P0-11b：按会话取身份）。
func (a *RoutingAgent) ChatWithPersona(ctx context.Context, conversationID, message string) (string, error) {
	return a.chat(ctx, conversationID, "persona_scoped", message, nil)
}

func (a *RoutingAgent) NewVibeSession(workDir, shellUser string, options ...VibeSessionOptions) (VibeChatter, error) {
	return a.active().NewVibeSession(workDir, shellUser, options...)
}

func (a *RoutingAgent) chat(ctx context.Context, conversationID, kind string, content any, attachments []Attachment) (string, error) {
	reply, err := a.call(ctx, a.active(), conversationID, kind, content, attachments)
	if err == nil || !isModelUnavailable(err) {
		return reply, err
	}
	fallbackErr := a.newFallbackError(a.active(), err)
	if conversationID != "clean" && conversationID != "persona" && kind != "persona_scoped" {
		a.stageFallback(conversationID, kind, content, attachments, fallbackErr)
	}
	return "", fallbackErr
}

func (a *RoutingAgent) call(ctx context.Context, target *HTTPAgent, conversationID, kind string, content any, attachments []Attachment) (string, error) {
	switch kind {
	case "attachments":
		message, _ := content.(string)
		return target.ChatWithAttachments(ctx, conversationID, message, attachments)
	case "clean":
		message, _ := content.(string)
		return target.ChatClean(ctx, message)
	case "persona_scoped":
		message, _ := content.(string)
		return target.ChatWithPersona(ctx, conversationID, message)
	default:
		message, _ := content.(string)
		return target.Chat(ctx, conversationID, message)
	}
}

// isModelUnavailable 与 messaging 侧的分类同源（批 13 · A13）：
// 判据本体只有 ClassifyAgentError 一处，这里不再各写一份「类型 + 状态码」判断。
// 语义逐字不变：只有 429 / >=500 / *RateLimitError 算「模型不可用」。
func isModelUnavailable(err error) bool {
	retryable, _ := ClassifyAgentError(err)
	return retryable
}

func (a *RoutingAgent) newFallbackError(target *HTTPAgent, cause error) *FallbackRequiredError {
	err := &FallbackRequiredError{Primary: target.Info().Model, Fallbacks: append([]string(nil), a.order...), Cause: cause}
	var statusErr *HTTPStatusError
	if errors.As(cause, &statusErr) {
		err.RetryAfter = statusErr.RetryAfter
	}
	var rateErr *RateLimitError
	if errors.As(cause, &rateErr) {
		err.RetryAfter = rateErr.RetryAfter
	}
	return err
}

func (a *RoutingAgent) stageFallback(conversationID, kind string, content any, attachments []Attachment, fallbackErr *FallbackRequiredError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// Never overwrite an unresolved request: /retry must replay what the user
	// actually asked, not silently replace it with the latest failed message.
	if existing, ok := a.pending[conversationID]; ok && time.Since(existing.CreatedAt) <= fallbackPendingTTL {
		return
	}
	a.pending[conversationID] = &fallbackRequest{Kind: kind, Content: content, Attachments: attachments, CreatedAt: time.Now(), Err: fallbackErr}
}

func (a *RoutingAgent) PendingFallback(conversationID string) (*FallbackRequiredError, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	request, ok := a.pending[conversationID]
	if !ok || time.Since(request.CreatedAt) > fallbackPendingTTL {
		delete(a.pending, conversationID)
		return nil, false
	}
	return request.Err, true
}

func (a *RoutingAgent) ResolveFallback(ctx context.Context, conversationID, choice, targetName string) (string, error) {
	a.mu.Lock()
	request, ok := a.pending[conversationID]
	if ok && time.Since(request.CreatedAt) > fallbackPendingTTL {
		delete(a.pending, conversationID)
		ok = false
	}
	if ok {
		delete(a.pending, conversationID)
	}
	a.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("没有待处理的模型降级请求")
	}
	if choice == "cancel" {
		return "已取消本次模型请求。", nil
	}

	target := a.primary
	if choice == "switch" {
		targetName = strings.ToLower(strings.TrimSpace(targetName))
		var exists bool
		target, exists = a.fallbacks[targetName]
		if !exists {
			return "", fmt.Errorf("备用模型 %q 不在允许列表中", targetName)
		}
		a.mu.Lock()
		a.current = target
		a.mu.Unlock()
		defer func() { a.mu.Lock(); a.current = a.primary; a.mu.Unlock() }()
	}

	reply, err := a.call(ctx, target, conversationID, request.Kind, request.Content, request.Attachments)
	if err == nil {
		a.transferResolvedOutputs(target, conversationID)
	}
	if err == nil || !isModelUnavailable(err) {
		return reply, err
	}
	fallbackErr := a.newFallbackError(target, err)
	a.stageFallback(conversationID, request.Kind, request.Content, request.Attachments, fallbackErr)
	return "", fallbackErr
}

func (a *RoutingAgent) transferResolvedOutputs(target *HTTPAgent, conversationID string) {
	if target == nil || target == a.primary {
		return
	}
	if report, ok := target.TakeToolReport(conversationID); ok {
		a.primary.mu.Lock()
		a.primary.toolReports[conversationID] = report
		a.primary.mu.Unlock()
	}
	if paths := target.TakeOfficeArtifacts(conversationID); len(paths) > 0 {
		a.primary.mu.Lock()
		a.primary.officeArtifacts[conversationID] = append(a.primary.officeArtifacts[conversationID], paths...)
		a.primary.mu.Unlock()
	}
}

func (a *RoutingAgent) AppendHistory(conversationID, userMessage, assistantMessage string) {
	a.active().AppendHistory(conversationID, userMessage, assistantMessage)
}
func (a *RoutingAgent) ReplaceLastReply(conversationID, text string) {
	a.active().ReplaceLastReply(conversationID, text)
}
func (a *RoutingAgent) ReplaceReply(conversationID, expected, text string) bool {
	return a.active().ReplaceReply(conversationID, expected, text)
}
func (a *RoutingAgent) TakeOfficeArtifacts(conversationID string) []string {
	return a.active().TakeOfficeArtifacts(conversationID)
}
func (a *RoutingAgent) TakeToolReport(conversationID string) (ToolExecutionReport, bool) {
	return a.active().TakeToolReport(conversationID)
}
func (a *RoutingAgent) ContextStatus(conversationID string) string {
	return a.active().ContextStatus(conversationID)
}
func (a *RoutingAgent) CompactNow(ctx context.Context, conversationID string) error {
	return a.active().CompactNow(ctx, conversationID)
}
