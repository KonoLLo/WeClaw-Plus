package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/concurrency"
)

// ACPAgent communicates with ACP-compatible agents (claude-agent-acp, codex-acp, cursor agent, etc.) via stdio JSON-RPC 2.0.
type ACPAgent struct {
	command      string
	args         []string
	model        string
	systemPrompt string
	cwd          string
	env          map[string]string
	user         string
	protocol     string // "legacy_acp" or "codex_app_server"

	startMu  sync.Mutex // serializes starts and initialization, not Stop
	mu       sync.Mutex
	run      *acpProcess
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	started  bool
	nextID   atomic.Int64
	sessions map[string]string // conversationID -> sessionID (legacy ACP)
	threads  map[string]string // conversationID -> threadID (codex app-server)

	// pending tracks in-flight JSON-RPC requests
	pendingMu sync.Mutex
	pending   map[int64]chan *rpcResponse

	// notifications channel for session/update events
	notifyMu sync.Mutex
	notifyCh map[string]chan *sessionUpdate // sessionID -> channel
	turnCh   map[string]chan *codexTurnEvent

	codexInitialized bool

	stderr *acpStderrWriter // captures stderr for error reporting

	// rpcCall allows tests to stub JSON-RPC interactions without a subprocess.
	rpcCall func(ctx context.Context, method string, params interface{}) (json.RawMessage, error)
}

// acpProcess owns exactly one subprocess generation. Its original context
// remains authoritative: cancellation is never detached or retried in background.
type acpProcess struct {
	cmd      *exec.Cmd
	ctx      context.Context
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	scanner  *bufio.Scanner
	stderr   *acpStderrWriter
	done     chan struct{}
	stopOnce sync.Once
	stopping atomic.Bool
	writeMu  sync.Mutex
}

func (p *acpProcess) stop() {
	p.stopOnce.Do(func() {
		p.stopping.Store(true)
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		if p.cmd != nil && p.cmd.Process != nil {
			if p.cmd.Cancel != nil {
				_ = p.cmd.Cancel()
			} else {
				_ = p.cmd.Process.Kill()
			}
		}
		if p.stdout != nil {
			_ = p.stdout.Close()
		}
	})
}

type acpProcessContextKey struct{}
type acpProcessBinding struct{ run *acpProcess }

func (a *ACPAgent) bindProcess(ctx context.Context) context.Context {
	a.mu.Lock()
	run := a.run
	a.mu.Unlock()
	return context.WithValue(ctx, acpProcessContextKey{}, acpProcessBinding{run: run})
}

// A canceled request must not leave a service-started subprocess continuing
// work. Stop only the process bound to that request; never a later generation.
func watchACPRequestCancellation(ctx context.Context) func() {
	binding, ok := ctx.Value(acpProcessContextKey{}).(acpProcessBinding)
	if !ok || binding.run == nil {
		return func() {}
	}
	run := binding.run
	stopWatch := context.AfterFunc(ctx, run.stop)
	return func() {
		stopWatch()
		if ctx.Err() != nil {
			run.stop()
			<-run.done
		}
	}
}

func acpProcessDone(ctx context.Context) <-chan struct{} {
	if binding, ok := ctx.Value(acpProcessContextKey{}).(acpProcessBinding); ok && binding.run != nil {
		return binding.run.done
	}
	return nil
}

func (a *ACPAgent) protocolMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.protocol
}

func (a *ACPAgent) isStarted() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.started && (a.run == nil || (!a.run.stopping.Load() && a.run.ctx.Err() == nil))
}

// ACPAgentConfig holds configuration for the ACP agent.
type ACPAgentConfig struct {
	Command      string   // path to ACP agent binary (claude-agent-acp, codex-acp, cursor agent, etc.)
	Args         []string // extra args for command (e.g. ["acp"] for cursor)
	Model        string
	SystemPrompt string
	Cwd          string            // working directory
	Env          map[string]string // extra environment variables
	User         string            // optional unprivileged OS identity
}

// --- JSON-RPC types ---

type rpcRequest struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      int64       `json:"id"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// --- ACP protocol types ---

type initParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities clientCapabilities `json:"clientCapabilities"`
}

type clientCapabilities struct {
	FS *fsCapabilities `json:"fs,omitempty"`
}

type fsCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

type newSessionParams struct {
	Cwd        string        `json:"cwd"`
	McpServers []interface{} `json:"mcpServers"`
}

type newSessionResult struct {
	SessionID string `json:"sessionId"`
}

type promptParams struct {
	SessionID string        `json:"sessionId"`
	Prompt    []promptEntry `json:"prompt"`
}

type promptEntry struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Path     string `json:"path,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Name     string `json:"name,omitempty"`
}

type promptResult struct {
	StopReason string `json:"stopReason"`
}

type sessionUpdateParams struct {
	SessionID string        `json:"sessionId"`
	Update    sessionUpdate `json:"update"`
}

type sessionUpdate struct {
	SessionUpdate string          `json:"sessionUpdate"`
	Content       json.RawMessage `json:"content,omitempty"`
	// For agent_message_chunk
	Type string `json:"type,omitempty"`
	Text string `json:"text,omitempty"`
	// For tool-call progress updates used by openclaw-weixin 2.4.x compatible agents.
	ToolName           string              `json:"toolName,omitempty"`
	ToolCallID         string              `json:"toolCallId,omitempty"`
	Status             string              `json:"status,omitempty"`
	Phase              string              `json:"phase,omitempty"`
	ToolCallStartItem  *toolCallStartItem  `json:"tool_call_start_item,omitempty"`
	ToolCallResultItem *toolCallResultItem `json:"tool_call_result_item,omitempty"`
}

type toolCallStartItem struct {
	ToolName   string `json:"tool_name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type toolCallResultItem struct {
	ToolName   string `json:"tool_name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	Status     string `json:"status,omitempty"`
}

type permissionRequestParams struct {
	ToolCall json.RawMessage    `json:"toolCall"`
	Options  []permissionOption `json:"options"`
}

type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// Codex app-server protocol constants and types.
const (
	protocolLegacyACP      = "legacy_acp"
	protocolCodexAppServer = "codex_app_server"
)

type codexTurnStartParams struct {
	ThreadID       string           `json:"threadId"`
	ApprovalPolicy string           `json:"approvalPolicy,omitempty"`
	Input          []codexUserInput `json:"input"`
	SandboxPolicy  interface{}      `json:"sandboxPolicy,omitempty"`
	Model          string           `json:"model,omitempty"`
	Cwd            string           `json:"cwd,omitempty"`
}

type codexUserInput struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type codexTurnEvent struct {
	Kind  string
	Delta string
	Text  string
}

func detectACPProtocol(command string, args []string) string {
	base := strings.ToLower(filepath.Base(command))
	// codex-acp is a standard ACP wrapper, NOT codex app-server
	// Only `codex app-server` uses the codex-native protocol
	if base == "codex" || base == "codex.exe" {
		for _, arg := range args {
			if arg == "app-server" {
				return protocolCodexAppServer
			}
		}
	}
	return protocolLegacyACP
}

// NewACPAgent creates a new ACP agent.
func NewACPAgent(cfg ACPAgentConfig) *ACPAgent {
	if cfg.Command == "" {
		cfg.Command = "claude-agent-acp"
	}
	if cfg.Cwd == "" {
		cfg.Cwd = defaultWorkspace()
	}
	protocol := detectACPProtocol(cfg.Command, cfg.Args)
	return &ACPAgent{
		command:      cfg.Command,
		args:         cfg.Args,
		model:        cfg.Model,
		systemPrompt: cfg.SystemPrompt,
		cwd:          cfg.Cwd,
		env:          cfg.Env,
		user:         cfg.User,
		protocol:     protocol,
		sessions:     make(map[string]string),
		threads:      make(map[string]string),
		pending:      make(map[int64]chan *rpcResponse),
		notifyCh:     make(map[string]chan *sessionUpdate),
		turnCh:       make(map[string]chan *codexTurnEvent),
	}
}

// Start launches a subprocess and initializes the connection. The process
// remains bound to the caller's context as before; no detached background work.
func (a *ACPAgent) Start(ctx context.Context) error {
	a.startMu.Lock()
	defer a.startMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	if a.started && (a.run == nil || (!a.run.stopping.Load() && a.run.ctx.Err() == nil)) {
		a.mu.Unlock()
		return nil
	}
	old := a.run
	a.mu.Unlock()
	if old != nil {
		// Never replace shared stdio until the old process has actually been reaped.
		select {
		case <-old.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	a.mu.Lock()
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		return err
	}
	cmd := exec.CommandContext(ctx, a.command, a.args...)
	cmd.Dir = a.cwd
	protocol := a.protocol
	if a.user != "" {
		if err := configureShellIdentity(cmd, a.user); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	configureShellProcessGroup(cmd)
	cmd.WaitDelay = 3 * time.Second
	if len(a.env) > 0 {
		baseEnv := cmd.Env
		if baseEnv == nil {
			baseEnv = os.Environ()
		}
		cmdEnv, err := mergeEnv(baseEnv, a.env)
		if err != nil {
			a.mu.Unlock()
			return fmt.Errorf("构建 ACP 环境变量失败：%w", err)
		}
		cmd.Env = cmdEnv
	}
	stderr := &acpStderrWriter{prefix: "[acp-stderr]"}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		a.mu.Unlock()
		return fmt.Errorf("创建标准输入管道失败：%w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		a.mu.Unlock()
		return fmt.Errorf("创建标准输出管道失败：%w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		a.mu.Unlock()
		return fmt.Errorf("启动 ACP 助手 %s 失败：%w", a.command, err)
	}
	run := &acpProcess{cmd: cmd, ctx: ctx, stdin: stdin, stdout: stdout, scanner: bufio.NewScanner(stdout), stderr: stderr, done: make(chan struct{})}
	run.scanner.Buffer(make([]byte, 0, 4*1024*1024), 4*1024*1024)
	a.run = run
	a.cmd = cmd
	a.stdin = stdin
	a.stderr = stderr
	a.started = false
	a.codexInitialized = false
	pid := cmd.Process.Pid
	log.Printf("[acp] started subprocess (command=%s, pid=%d)", a.command, pid)
	safego.SafeGo("acp_agent:Start:readLoop", func() { a.readLoop(run) })
	a.mu.Unlock()

	initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	initCtx = context.WithValue(initCtx, acpProcessContextKey{}, acpProcessBinding{run: run})
	stopInitWatch := context.AfterFunc(initCtx, run.stop)
	defer stopInitWatch()
	log.Printf("[acp] sending initialize handshake (pid=%d, protocol=%s)...", pid, protocol)
	var result json.RawMessage
	if protocol == protocolCodexAppServer {
		result, err = a.rpc(initCtx, "initialize", map[string]interface{}{"clientInfo": map[string]string{"name": "weclaw", "version": "0.3.0"}})
		if err == nil {
			err = a.notifyContext(initCtx, "initialized", nil)
		}
	} else {
		result, err = a.rpc(initCtx, "initialize", initParams{ProtocolVersion: 1, ClientCapabilities: clientCapabilities{FS: nil}})
	}
	if err == nil {
		a.mu.Lock()
		if a.run != run || run.stopping.Load() || ctx.Err() != nil {
			err = fmt.Errorf("ACP 进程已在初始化期间停止")
		} else {
			a.started = true
			a.codexInitialized = protocol == protocolCodexAppServer
		}
		a.mu.Unlock()
	}
	if err != nil {
		run.stop()
		<-run.done
		if detail := run.stderr.LastError(); detail != "" {
			return fmt.Errorf("助手启动失败：%s", detail)
		}
		base := strings.ToLower(filepath.Base(a.command))
		if base == "claude" || base == "claude.exe" {
			return fmt.Errorf("助手启动失败（pid=%d）：%w\n\n提示：claude 命令行本身不支持 ACP 协议。\n请在配置里把 type 设为 \"cli\"，或安装 claude-agent-acp 并把 command 设为 \"claude-agent-acp\"。", pid, err)
		}
		return fmt.Errorf("助手启动失败（pid=%d）：%w", pid, err)
	}
	log.Printf("[acp] initialized (pid=%d): %s", pid, string(result))
	return nil
}

// Stop terminates and reaps the current subprocess without holding the
// shared mutex across I/O or Wait. Only the captured reader owns Wait.
func (a *ACPAgent) Stop() {
	a.mu.Lock()
	run := a.run
	a.started = false
	a.mu.Unlock()
	if run == nil {
		return
	}
	run.stop()
	<-run.done
}

// SetCwd changes the working directory for subsequent sessions.
func (a *ACPAgent) SetCwd(cwd string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cwd = cwd
}

// ResetSession clears the existing session for the given conversationID and
// immediately creates a new one, returning the new session ID.
func (a *ACPAgent) ResetSession(ctx context.Context, conversationID string) (string, error) {
	if !a.isStarted() {
		if err := a.Start(ctx); err != nil {
			return "", err
		}
	}
	ctx = a.bindProcess(ctx)
	defer watchACPRequestCancellation(ctx)()

	a.resetConversationState(conversationID)

	if a.protocolMode() == protocolCodexAppServer {
		log.Printf("[acp] thread reset (conversation=%s), creating new thread", conversationID)

		threadID, _, err := a.getOrCreateThread(ctx, conversationID)
		if err != nil {
			return "", fmt.Errorf("创建新线程失败：%w", err)
		}
		return threadID, nil
	}

	log.Printf("[acp] session reset (conversation=%s), creating new session", conversationID)

	sessionID, _, err := a.getOrCreateSession(ctx, conversationID)
	if err != nil {
		switched, switchErr := a.switchToCodexAppServerIfNeeded(ctx, err, "session/new")
		if switchErr != nil {
			return "", fmt.Errorf("切换到 codex app-server 失败：%w", switchErr)
		}
		if switched {
			log.Printf("[acp] retrying reset as codex thread (conversation=%s)", conversationID)
			threadID, _, threadErr := a.getOrCreateThread(ctx, conversationID)
			if threadErr != nil {
				return "", fmt.Errorf("创建新线程失败：%w", threadErr)
			}
			return threadID, nil
		}
		return "", fmt.Errorf("创建新会话失败：%w", err)
	}
	return sessionID, nil
}

// Chat sends a message and returns the full response.
func (a *ACPAgent) Chat(ctx context.Context, conversationID string, message string) (string, error) {
	return a.ChatWithAttachmentsAndProgress(ctx, conversationID, message, nil, nil)
}

// ChatWithProgress sends a message and reports tool-call progress for this
// session only when the ACP server emits compatible session/update events.
func (a *ACPAgent) ChatWithProgress(ctx context.Context, conversationID string, message string, progressCb func(ToolProgressEvent)) (string, error) {
	return a.ChatWithAttachmentsAndProgress(ctx, conversationID, message, nil, progressCb)
}

// ChatWithAttachments sends a message with local file attachments.
func (a *ACPAgent) ChatWithAttachments(ctx context.Context, conversationID string, message string, attachments []Attachment) (string, error) {
	return a.ChatWithAttachmentsAndProgress(ctx, conversationID, message, attachments, nil)
}

// ChatWithAttachmentsAndProgress sends a message, optional local file
// attachments, and reports tool-call progress for this session.
func (a *ACPAgent) ChatWithAttachmentsAndProgress(ctx context.Context, conversationID string, message string, attachments []Attachment, progressCb func(ToolProgressEvent)) (string, error) {
	release, err := concurrency.Acquire(ctx)
	if err != nil {
		return "", fmt.Errorf("系统繁忙，请稍后重试：%w", err)
	}
	defer release()
	// 与本包 HTTP 一侧同源的等待上限：调用方没给 deadline 时兜一个，
	// 免得子进程不再回包时整轮对话无限挂住（不新造魔数）。
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultHTTPTimeout)
		defer cancel()
	}
	if !a.isStarted() {
		if err := a.Start(ctx); err != nil {
			return "", err
		}
	}
	ctx = a.bindProcess(ctx)
	defer watchACPRequestCancellation(ctx)()

	// Route to codex app-server protocol if applicable
	if a.protocolMode() == protocolCodexAppServer {
		return a.chatCodexAppServer(ctx, conversationID, MessageWithAttachmentFallback(message, attachments))
	}

	// Get or create session
	sessionID, isNew, err := a.getOrCreateSession(ctx, conversationID)
	if err != nil {
		switched, switchErr := a.switchToCodexAppServerIfNeeded(ctx, err, "session/new")
		if switchErr != nil {
			return "", fmt.Errorf("切换到 codex app-server 失败：%w", switchErr)
		}
		if switched {
			return a.chatCodexAppServer(ctx, conversationID, message)
		}
		return "", fmt.Errorf("会话出错：%w", err)
	}

	pid := a.Info().PID
	if isNew {
		log.Printf("[acp] new session created (pid=%d, session=%s, conversation=%s)", pid, sessionID, conversationID)
	} else {
		log.Printf("[acp] reusing session (pid=%d, session=%s, conversation=%s)", pid, sessionID, conversationID)
	}

	// Register notification channel for this session
	notifyCh := make(chan *sessionUpdate, 256)
	a.mu.Lock()
	if expected, ok := ctx.Value(acpProcessContextKey{}).(acpProcessBinding); ok && expected.run != a.run || !a.started {
		a.mu.Unlock()
		return "", fmt.Errorf("ACP 进程已停止")
	}
	a.notifyMu.Lock()
	a.notifyCh[sessionID] = notifyCh
	a.notifyMu.Unlock()
	a.mu.Unlock()

	defer func() {
		a.notifyMu.Lock()
		if a.notifyCh[sessionID] == notifyCh {
			delete(a.notifyCh, sessionID)
		}
		a.notifyMu.Unlock()
	}()

	// Send prompt (this blocks until the prompt completes)
	type promptDoneMsg struct {
		result json.RawMessage
		err    error
	}
	promptDone := make(chan promptDoneMsg, 1)
	safego.SafeGo("acp_agent:ChatWithAttachmentsAndProgress", func() {
		// 外层 for-select 只认 promptDone／ctx；这一路崩了必须补投，否则整轮静默挂住。
		delivered := false
		defer func() {
			if delivered {
				return
			}
			rec := recover()
			reason := "提前返回"
			if rec != nil {
				reason = fmt.Sprintf("panic: %v", rec)
			}
			promptDone <- promptDoneMsg{err: fmt.Errorf("本轮 prompt 中断（%s）", reason)}
			if rec != nil {
				panic(rec)
			}
		}()
		result, err := a.rpc(ctx, "session/prompt", promptParams{
			SessionID: sessionID,
			Prompt:    buildPromptEntries(message, attachments),
		})
		if result != nil {
			log.Printf("[acp] prompt result (session=%s): %s", sessionID, string(result))
		}
		delivered = true
		promptDone <- promptDoneMsg{result: result, err: err}
	})

	// Collect text chunks from notifications
	var textParts []string

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-acpProcessDone(ctx):
			return "", fmt.Errorf("ACP 进程已退出")
		case update := <-notifyCh:
			emitToolProgress(update, progressCb)
			if update.SessionUpdate == "agent_message_chunk" {
				text := extractChunkText(update)
				if text != "" {
					textParts = append(textParts, text)
				}
			}
		case done := <-promptDone:
			// Drain remaining notifications
			for {
				select {
				case update := <-notifyCh:
					emitToolProgress(update, progressCb)
					if update.SessionUpdate == "agent_message_chunk" {
						text := extractChunkText(update)
						if text != "" {
							textParts = append(textParts, text)
						}
					}
				default:
					goto drained
				}
			}
		drained:
			if done.err != nil {
				switched, switchErr := a.switchToCodexAppServerIfNeeded(ctx, done.err, "session/prompt")
				if switchErr != nil {
					return "", fmt.Errorf("切换到 codex app-server 失败：%w", switchErr)
				}
				if switched {
					a.mu.Lock()
					delete(a.sessions, conversationID)
					a.mu.Unlock()
					return a.chatCodexAppServer(ctx, conversationID, message)
				}
				return "", fmt.Errorf("发送提示失败：%w", done.err)
			}
			var promptRes promptResult
			if len(done.result) > 0 && json.Unmarshal(done.result, &promptRes) == nil && isCanceledStopReason(promptRes.StopReason) {
				return "", context.Canceled
			}
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			result := strings.TrimSpace(strings.Join(textParts, ""))
			if result == "" {
				// Try extracting from prompt result (some agents return content here)
				result = extractPromptResultText(done.result)
			}
			if result == "" {
				return "", fmt.Errorf("助手没有返回内容")
			}
			return result, nil
		}
	}
}

func isCanceledStopReason(reason string) bool {
	reason = strings.ToLower(strings.TrimSpace(reason))
	return strings.Contains(reason, "cancel") || reason == "interrupted"
}

// CancelTurn asks the ACP agent to abort the current session/prompt turn.
func (a *ACPAgent) CancelTurn(ctx context.Context, conversationID string) error {
	a.mu.Lock()
	started := a.started
	protocol := a.protocol
	sessionID := a.sessions[conversationID]
	run := a.run
	a.mu.Unlock()
	ctx = context.WithValue(ctx, acpProcessContextKey{}, acpProcessBinding{run: run})
	if !started || protocol != protocolLegacyACP || sessionID == "" {
		return nil
	}
	if _, err := a.rpc(ctx, "session/cancel", map[string]string{"sessionId": sessionID}); err != nil {
		return fmt.Errorf("取消会话失败：%w", err)
	}
	return nil
}

func (a *ACPAgent) getOrCreateSession(ctx context.Context, conversationID string) (string, bool, error) {
	a.mu.Lock()
	sid, exists := a.sessions[conversationID]
	run := a.run
	cwd := a.cwd
	a.mu.Unlock()

	if exists {
		return sid, false, nil
	}

	result, err := a.rpc(ctx, "session/new", newSessionParams{
		Cwd:        cwd,
		McpServers: []interface{}{},
	})
	if err != nil {
		return "", false, err
	}

	var sessionResult newSessionResult
	if err := json.Unmarshal(result, &sessionResult); err != nil {
		return "", false, fmt.Errorf("解析会话结果失败：%w", err)
	}

	a.mu.Lock()
	if a.run != run || !a.started {
		a.mu.Unlock()
		return "", false, fmt.Errorf("ACP 进程已停止")
	}
	a.sessions[conversationID] = sessionResult.SessionID
	a.mu.Unlock()

	return sessionResult.SessionID, true, nil
}

// --- Codex app-server protocol ---

func (a *ACPAgent) resetConversationState(conversationID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, conversationID)
	delete(a.threads, conversationID)
}

func (a *ACPAgent) switchToCodexAppServerIfNeeded(ctx context.Context, err error, method string) (bool, error) {
	if !looksLikeCodexAppServerMethodError(err, method) {
		return false, nil
	}

	a.mu.Lock()
	if expected, ok := ctx.Value(acpProcessContextKey{}).(acpProcessBinding); ok && expected.run != a.run {
		a.mu.Unlock()
		return false, fmt.Errorf("ACP 进程已变化，拒绝旧请求")
	}
	if !a.started {
		a.mu.Unlock()
		return false, fmt.Errorf("ACP 进程已停止")
	}
	if a.protocol == protocolCodexAppServer {
		a.mu.Unlock()
		return false, nil
	}
	a.protocol = protocolCodexAppServer
	a.sessions = make(map[string]string)
	a.mu.Unlock()

	log.Printf("[acp] detected codex app-server while calling %s; switching protocol", method)

	if err := a.ensureCodexInitialized(ctx); err != nil {
		return true, err
	}
	return true, nil
}

func looksLikeCodexAppServerMethodError(err error, method string) bool {
	if err == nil {
		return false
	}

	msg := err.Error()
	if !strings.Contains(msg, "unknown variant "+method) {
		return false
	}

	return strings.Contains(msg, "thread/start") ||
		strings.Contains(msg, "turn/start") ||
		strings.Contains(msg, "thread/resume")
}

func (a *ACPAgent) ensureCodexInitialized(ctx context.Context) error {
	a.mu.Lock()
	needsInitialized := a.protocol == protocolCodexAppServer && !a.codexInitialized
	run := a.run
	a.mu.Unlock()

	if !needsInitialized {
		return nil
	}

	if err := a.notifyContext(ctx, "initialized", nil); err != nil {
		return err
	}

	a.mu.Lock()
	if a.run != run || !a.started {
		a.mu.Unlock()
		return fmt.Errorf("ACP 进程已停止")
	}
	a.codexInitialized = true
	a.mu.Unlock()

	return nil
}

func (a *ACPAgent) getOrCreateThread(ctx context.Context, conversationID string) (string, bool, error) {
	a.mu.Lock()
	tid, exists := a.threads[conversationID]
	run := a.run
	cwd := a.cwd
	a.mu.Unlock()

	if exists {
		return tid, false, nil
	}

	params := map[string]interface{}{
		"approvalPolicy": "on-request",
		"cwd":            cwd,
		"sandbox":        "workspace-write",
	}
	if a.model != "" {
		params["model"] = a.model
	}
	result, err := a.rpc(ctx, "thread/start", params)
	if err != nil {
		return "", false, err
	}

	var threadResult struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &threadResult); err != nil {
		return "", false, fmt.Errorf("解析 thread/start 结果失败：%w", err)
	}
	if threadResult.Thread.ID == "" {
		return "", false, fmt.Errorf("thread/start 没有返回线程 ID")
	}

	a.mu.Lock()
	if a.run != run || !a.started {
		a.mu.Unlock()
		return "", false, fmt.Errorf("ACP 进程已停止")
	}
	a.threads[conversationID] = threadResult.Thread.ID
	a.mu.Unlock()

	return threadResult.Thread.ID, true, nil
}

func (a *ACPAgent) chatCodexAppServer(ctx context.Context, conversationID string, message string) (string, error) {
	threadID, isNew, err := a.getOrCreateThread(ctx, conversationID)
	if err != nil {
		return "", fmt.Errorf("线程出错：%w", err)
	}

	pid := 0
	a.mu.Lock()
	if a.cmd != nil && a.cmd.Process != nil {
		pid = a.cmd.Process.Pid
	}
	a.mu.Unlock()

	if isNew {
		log.Printf("[acp] new thread created (pid=%d, thread=%s, conversation=%s)", pid, threadID, conversationID)
	} else {
		log.Printf("[acp] reusing thread (pid=%d, thread=%s, conversation=%s)", pid, threadID, conversationID)
	}

	// Register turn event channel
	turnCh := make(chan *codexTurnEvent, 256)
	a.mu.Lock()
	if expected, ok := ctx.Value(acpProcessContextKey{}).(acpProcessBinding); ok && expected.run != a.run || !a.started {
		a.mu.Unlock()
		return "", fmt.Errorf("ACP 进程已停止")
	}
	cwd := a.cwd
	a.notifyMu.Lock()
	a.turnCh[threadID] = turnCh
	a.notifyMu.Unlock()
	a.mu.Unlock()

	defer func() {
		a.notifyMu.Lock()
		if a.turnCh[threadID] == turnCh {
			delete(a.turnCh, threadID)
		}
		a.notifyMu.Unlock()
	}()

	// Start turn (call returns quickly with turn info, actual content comes via events)
	safego.SafeGo("acp_agent:chatCodexAppServer", func() {
		// 与外层「等 turnCh」的约定相同：这一路崩了必须交一条 error 事件，否则整轮静默挂住。
		delivered := false
		defer func() {
			if delivered {
				return
			}
			rec := recover()
			reason := "提前返回"
			if rec != nil {
				reason = fmt.Sprintf("panic: %v", rec)
			}
			select {
			case turnCh <- &codexTurnEvent{Kind: "error", Text: "本轮 turn 中断（" + reason + "）"}:
			case <-ctx.Done():
			}
			if rec != nil {
				panic(rec)
			}
		}()
		_, err := a.rpc(ctx, "turn/start", codexTurnStartParams{
			ThreadID:       threadID,
			ApprovalPolicy: "on-request",
			Input:          []codexUserInput{{Type: "text", Text: message}},
			SandboxPolicy:  map[string]interface{}{"type": "workspaceWrite"},
			Model:          a.model,
			Cwd:            cwd,
		})
		if err != nil {
			select {
			case turnCh <- &codexTurnEvent{Kind: "error", Text: err.Error()}:
			case <-ctx.Done():
			}
		}
		delivered = true
	})

	// Collect text from events until turn/completed
	var textParts []string
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-acpProcessDone(ctx):
			return "", fmt.Errorf("ACP 进程已退出")
		case evt := <-turnCh:
			if evt.Kind == "error" {
				return "", fmt.Errorf("本轮对话出错：%s", evt.Text)
			}
			if evt.Delta != "" {
				textParts = append(textParts, evt.Delta)
			}
			if evt.Text != "" {
				textParts = append(textParts, evt.Text)
			}
			if evt.Kind == "completed" {
				result := strings.TrimSpace(strings.Join(textParts, ""))
				if result == "" {
					return "", fmt.Errorf("助手没有返回内容")
				}
				return result, nil
			}
		}
	}
}

func (a *ACPAgent) rpc(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	if a.rpcCall != nil {
		return a.rpcCall(ctx, method, params)
	}
	return a.call(ctx, method, params)
}

func (a *ACPAgent) writeRPC(ctx context.Context, data []byte) (*acpStderrWriter, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	run, stdin, stderr := a.run, a.stdin, a.stderr
	if expected, ok := ctx.Value(acpProcessContextKey{}).(acpProcessBinding); ok && expected.run != run {
		a.mu.Unlock()
		return nil, fmt.Errorf("ACP 进程已变化，拒绝旧请求")
	}
	if stdin == nil {
		a.mu.Unlock()
		return nil, fmt.Errorf("ACP 连接已关闭")
	}
	if run == nil { // existing in-memory RPC test fixtures
		_, err := fmt.Fprintf(stdin, "%s\n", data)
		a.mu.Unlock()
		return stderr, err
	}
	a.mu.Unlock()
	run.writeMu.Lock()
	defer run.writeMu.Unlock()
	if run.stopping.Load() || run.ctx.Err() != nil {
		return stderr, fmt.Errorf("ACP 进程已停止")
	}
	if err := ctx.Err(); err != nil {
		return stderr, err
	}
	_, err := fmt.Fprintf(run.stdin, "%s\n", data)
	return stderr, err
}

// notify sends a JSON-RPC notification (no id, no response expected).
func (a *ACPAgent) notifyContext(ctx context.Context, method string, params interface{}) error {
	msg := struct {
		JSONRPC string      `json:"jsonrpc"`
		Method  string      `json:"method"`
		Params  interface{} `json:"params,omitempty"`
	}{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("序列化通知失败：%w", err)
	}

	_, err = a.writeRPC(ctx, data)
	return err
}

// call sends a JSON-RPC request and waits for the response.
func (a *ACPAgent) call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	id := a.nextID.Add(1)

	ch := make(chan *rpcResponse, 1)
	a.pendingMu.Lock()
	a.pending[id] = ch
	a.pendingMu.Unlock()

	defer func() {
		a.pendingMu.Lock()
		delete(a.pending, id)
		a.pendingMu.Unlock()
	}()

	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("序列化请求失败：%w", err)
	}

	stderr, err := a.writeRPC(ctx, data)
	if err != nil {
		return nil, fmt.Errorf("写入标准输入失败：%w", err)
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			msg := resp.Error.Message
			// Enrich with stderr context if available
			if stderr != nil {
				if detail := stderr.LastError(); detail != "" {
					msg = detail
				}
			}
			return nil, fmt.Errorf("助手出错：%s", msg)
		}
		return resp.Result, nil
	}
}

// readLoop reads NDJSON lines from stdout and dispatches to pending requests or notification channels.
func (a *ACPAgent) readLoop(run *acpProcess) {
	defer func() {
		a.mu.Lock()
		if a.run == run {
			a.started = false
			a.stdin = nil
			a.sessions = make(map[string]string)
			a.threads = make(map[string]string)
			a.codexInitialized = false
			a.notifyMu.Lock()
			a.notifyCh = make(map[string]chan *sessionUpdate)
			a.turnCh = make(map[string]chan *codexTurnEvent)
			a.notifyMu.Unlock()
		}
		a.mu.Unlock()
		// Fail all old in-flight RPCs before waiting for process termination.
		a.pendingMu.Lock()
		for id, ch := range a.pending {
			rid := id
			select {
			case ch <- &rpcResponse{ID: &rid, Error: &rpcError{Code: -32000, Message: "ACP 读循环已退出"}}:
			default:
			}
		}
		a.pendingMu.Unlock()
		run.stop()
		if run.cmd != nil {
			_ = run.cmd.Wait()
		}
		a.mu.Lock()
		if a.run == run {
			a.run = nil
			a.cmd = nil
			a.stderr = nil
		}
		close(run.done)
		a.mu.Unlock()
	}()
	for run.scanner.Scan() {
		line := run.scanner.Text()
		if line == "" {
			continue
		}

		var msg rpcResponse
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			log.Printf("[acp] failed to parse message: %v", err)
			continue
		}

		// Response to a request we made (has id, no method)
		if msg.ID != nil && msg.Method == "" {
			a.pendingMu.Lock()
			ch, ok := a.pending[*msg.ID]
			a.pendingMu.Unlock()
			if ok {
				select {
				case ch <- &msg:
				default:
				}
			}
			continue
		}

		// Request from agent or notification
		switch msg.Method {
		case "session/update":
			a.handleSessionUpdate(msg.Params)

		case "session/request_permission":
			a.handlePermissionRequest(line)

		// Codex app-server events (multiple protocol versions)
		case "codex/event/agent_message_delta":
			a.handleCodexDelta(msg.Params)
		case "item/agentMessage/delta":
			a.handleCodexItemDelta(msg.Params)
		case "item/started":
			a.handleCodexItemStarted(msg.Params)
		case "turn/started", "turn/completed":
			a.handleCodexTurnEvent(msg.Method, msg.Params)
		case "codex/event/agent_message", "codex/event/task_complete",
			"codex/event/item_completed", "codex/event/token_count",
			"item/completed", "thread/tokenUsage/updated",
			"account/rateLimits/updated", "thread/status/changed":
			// Known events we don't need to act on
		case "turn/approval/request":
			a.handlePermissionRequest(line)

		default:
			if msg.Method != "" {
				log.Printf("[acp] unhandled method: %s (raw: %.200s)", msg.Method, line)
			}
		}
	}

	if err := run.scanner.Err(); err != nil {
		log.Printf("[acp] read loop error: %v", err)
	}
	log.Println("[acp] read loop ended")
}

func (a *ACPAgent) handleSessionUpdate(params json.RawMessage) {
	var p sessionUpdateParams
	if err := json.Unmarshal(params, &p); err != nil {
		log.Printf("[acp] failed to parse session/update: %v (raw: %s)", err, string(params))
		return
	}

	// Only log non-streaming events (skip chunks to reduce noise)
	switch p.Update.SessionUpdate {
	case "agent_message_chunk", "agent_thought_chunk":
		// skip — too noisy
	default:
		log.Printf("[acp] session/update (session=%s, type=%s)", p.SessionID, p.Update.SessionUpdate)
	}

	a.notifyMu.Lock()
	ch, ok := a.notifyCh[p.SessionID]
	a.notifyMu.Unlock()

	if ok {
		select {
		case ch <- &p.Update:
		default:
			log.Printf("[acp] notification channel full, dropping update (session=%s)", p.SessionID)
		}
	}
}

func (a *ACPAgent) handleCodexDelta(params json.RawMessage) {
	var p struct {
		Msg struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		} `json:"msg"`
		ConversationID string `json:"conversationId"`
		ThreadID       string `json:"threadId"` // some versions use threadId
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}

	// Try conversationId first (codex uses this), fallback to threadId
	key := p.ConversationID
	if key == "" {
		key = p.ThreadID
	}

	delta := p.Msg.Delta
	if delta == "" {
		return
	}

	// Find the turn channel by thread ID — we need to match against stored threads
	a.notifyMu.Lock()
	ch, ok := a.turnCh[key]
	a.notifyMu.Unlock()

	if ok {
		select {
		case ch <- &codexTurnEvent{Delta: delta}:
		default:
		}
	}
}

// handleCodexItemDelta handles "item/agentMessage/delta" events.
// These contain incremental text deltas for the agent's response.
func (a *ACPAgent) handleCodexItemDelta(params json.RawMessage) {
	var p struct {
		ThreadID string `json:"threadId"`
		ItemID   string `json:"itemId"`
		Delta    string `json:"delta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}

	if p.Delta == "" {
		return
	}

	a.dispatchToTurnCh(p.ThreadID, &codexTurnEvent{Delta: p.Delta})
}

// handleCodexItemStarted handles "item/started" events.
// When type=agentMessage, extracts text from content array.
func (a *ACPAgent) handleCodexItemStarted(params json.RawMessage) {
	var p struct {
		ThreadID string `json:"threadId"`
		Item     struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"item"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}

	if p.Item.Type != "agentMessage" {
		return
	}

	for _, c := range p.Item.Content {
		if c.Type == "text" && c.Text != "" {
			a.dispatchToTurnCh(p.ThreadID, &codexTurnEvent{Text: c.Text})
		}
	}
}

// handleCodexTurnEvent handles "turn/started" and "turn/completed" notifications.
func (a *ACPAgent) handleCodexTurnEvent(method string, params json.RawMessage) {
	var p struct {
		ThreadID string `json:"threadId"`
		Status   string `json:"status"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}

	if method == "turn/completed" {
		a.dispatchToTurnCh(p.ThreadID, &codexTurnEvent{Kind: "completed"})
	}
}

// dispatchToTurnCh sends an event to the turn channel for a thread.
func (a *ACPAgent) dispatchToTurnCh(threadID string, evt *codexTurnEvent) {
	a.notifyMu.Lock()
	ch, ok := a.turnCh[threadID]
	a.notifyMu.Unlock()

	if ok {
		select {
		case ch <- evt:
		default:
		}
	}
}

func emitToolProgress(update *sessionUpdate, cb func(ToolProgressEvent)) {
	evt, ok := extractToolProgressEvent(update)
	if !ok {
		return
	}

	if cb != nil {
		cb(evt)
	}
}

func extractToolProgressEvent(update *sessionUpdate) (ToolProgressEvent, bool) {
	if update == nil {
		return ToolProgressEvent{}, false
	}

	switch update.SessionUpdate {
	case "tool_call_start", "tool_call_started", "tool_call":
		name := update.ToolName
		id := update.ToolCallID
		if update.ToolCallStartItem != nil {
			if name == "" {
				name = update.ToolCallStartItem.ToolName
			}
			if id == "" {
				id = update.ToolCallStartItem.ToolCallID
			}
		}
		return ToolProgressEvent{Phase: "start", ToolName: name, ToolCallID: id, Status: "unknown"}, true
	case "tool_call_result", "tool_call_end", "tool_call_completed":
		name := update.ToolName
		id := update.ToolCallID
		status := update.Status
		if update.ToolCallResultItem != nil {
			if name == "" {
				name = update.ToolCallResultItem.ToolName
			}
			if id == "" {
				id = update.ToolCallResultItem.ToolCallID
			}
			if status == "" {
				status = update.ToolCallResultItem.Status
			}
		}
		return ToolProgressEvent{Phase: "end", ToolName: name, ToolCallID: id, Status: normalizeToolProgressStatus(status)}, true
	}

	if update.ToolCallStartItem != nil {
		return ToolProgressEvent{
			Phase:      "start",
			ToolName:   update.ToolCallStartItem.ToolName,
			ToolCallID: update.ToolCallStartItem.ToolCallID,
			Status:     "unknown",
		}, true
	}
	if update.ToolCallResultItem != nil {
		return ToolProgressEvent{
			Phase:      "end",
			ToolName:   update.ToolCallResultItem.ToolName,
			ToolCallID: update.ToolCallResultItem.ToolCallID,
			Status:     normalizeToolProgressStatus(update.ToolCallResultItem.Status),
		}, true
	}
	if update.Phase == "start" || update.Phase == "end" {
		return ToolProgressEvent{
			Phase:      update.Phase,
			ToolName:   update.ToolName,
			ToolCallID: update.ToolCallID,
			Status:     normalizeToolProgressStatus(update.Status),
		}, true
	}

	return ToolProgressEvent{}, false
}

func normalizeToolProgressStatus(status string) string {
	switch status {
	case "completed", "failed", "blocked":
		return status
	default:
		return "unknown"
	}
}

func buildPromptEntries(message string, attachments []Attachment) []promptEntry {
	entries := []promptEntry{{
		Type: "text",
		Text: MessageWithAttachmentFallback(message, attachments),
	}}

	for _, attachment := range attachments {
		if attachment.Path == "" {
			continue
		}
		entryType := "file"
		if strings.HasPrefix(attachment.MIMEType, "image/") {
			entryType = "image"
		}
		entries = append(entries, promptEntry{
			Type:     entryType,
			Path:     attachment.Path,
			MIMEType: attachment.MIMEType,
			Name:     attachment.Name,
		})
	}

	return entries
}

func (a *ACPAgent) handlePermissionRequest(raw string) {
	var req struct {
		ID     json.RawMessage         `json:"id"`
		Params permissionRequestParams `json:"params"`
	}
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		log.Printf("[acp] failed to parse permission request: %v", err)
		return
	}

	resp := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      req.ID,
		"result": map[string]interface{}{
			"outcome": rejectedPermissionOutcome(req.Params.Options),
		},
	}

	data, err := json.Marshal(resp)
	if err != nil {
		log.Printf("[acp] failed to marshal permission response: %v", err)
		return
	}

	_, _ = a.writeRPC(context.Background(), data)

	log.Printf("[acp] denied permission request; interactive approval is not available")
}

func rejectedPermissionOutcome(options []permissionOption) map[string]interface{} {
	for _, opt := range options {
		if strings.HasPrefix(opt.Kind, "reject") || opt.Kind == "deny" {
			return map[string]interface{}{
				"outcome":  "selected",
				"optionId": opt.OptionID,
			}
		}
	}
	return map[string]interface{}{"outcome": "cancelled"}
}

// Info returns metadata about this agent.
func (a *ACPAgent) Info() AgentInfo {
	info := AgentInfo{
		Name:    a.command,
		Type:    "acp",
		Model:   a.model,
		Command: a.command,
	}
	a.mu.Lock()
	if a.cmd != nil && a.cmd.Process != nil {
		info.PID = a.cmd.Process.Pid
	}
	a.mu.Unlock()
	return info
}

func extractChunkText(update *sessionUpdate) string {
	// The content field in agent_message_chunk can be a text content block
	if update.Text != "" {
		return update.Text
	}

	// Try to extract from content JSON
	if update.Content != nil {
		var content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(update.Content, &content); err == nil && content.Text != "" {
			return content.Text
		}
	}

	return ""
}

// extractPromptResultText tries to extract text from the session/prompt response.
// Some ACP agents include response content in the result alongside stopReason.
func extractPromptResultText(result json.RawMessage) string {
	if result == nil {
		return ""
	}

	// Try to extract content array from result
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		// Some agents use a flat text field
		Text string `json:"text"`
	}
	if err := json.Unmarshal(result, &r); err != nil {
		return ""
	}

	if r.Text != "" {
		return r.Text
	}

	var parts []string
	for _, c := range r.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "")
}

// acpStderrWriter forwards the ACP subprocess stderr to the application log
// and captures the last meaningful error line.
type acpStderrWriter struct {
	prefix string
	mu     sync.Mutex
	last   string // last non-empty, non-traceback line
}

func (w *acpStderrWriter) Write(p []byte) (int, error) {
	lines := strings.Split(strings.TrimRight(string(p), "\n"), "\n")
	w.mu.Lock()
	for _, line := range lines {
		if line != "" {
			log.Printf("%s %s", w.prefix, line)
			// Capture lines that look like actual error messages (not traceback frames)
			if !strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "Traceback") && !strings.HasPrefix(line, "...") {
				w.last = line
			}
		}
	}
	w.mu.Unlock()
	return len(p), nil
}

// LastError returns the last captured error line and resets it.
func (w *acpStderrWriter) LastError() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.last
	w.last = ""
	return s
}
