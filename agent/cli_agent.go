package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/concurrency"
)

// sessionsFileMu serializes the shared sessions/activity read-modify-write cycle
// across all CLI agents in this process.
var sessionsFileMu sync.Mutex

const cliSessionRetention = 90 * 24 * time.Hour

// CLIAgent invokes a local CLI agent (claude, codex, etc.) via streaming JSON.
type CLIAgent struct {
	name         string
	command      string
	args         []string          // extra args from config
	cwd          string            // working directory
	env          map[string]string // extra environment variables
	user         string
	model        string
	systemPrompt string
	mu           sync.Mutex
	sessions     map[string]string // conversationID -> session ID for multi-turn
	sessionsPath string            // path to persistent sessions file
}

// CLIAgentConfig holds configuration for a CLI agent.
type CLIAgentConfig struct {
	Name         string            // agent name for logging, e.g. "claude", "codex"
	Command      string            // path to binary
	Args         []string          // extra args (e.g. ["--dangerously-skip-permissions"])
	Cwd          string            // working directory (workspace)
	Env          map[string]string // extra environment variables
	User         string            // optional unprivileged OS identity
	Model        string
	SystemPrompt string
}

// NewCLIAgent creates a new CLI agent.
func NewCLIAgent(cfg CLIAgentConfig) *CLIAgent {
	cwd := cfg.Cwd
	if cwd == "" {
		cwd = defaultWorkspace()
	}
	a := &CLIAgent{
		name:         cfg.Name,
		command:      cfg.Command,
		args:         cfg.Args,
		cwd:          cwd,
		env:          cfg.Env,
		user:         cfg.User,
		model:        cfg.Model,
		systemPrompt: cfg.SystemPrompt,
		sessions:     make(map[string]string),
		sessionsPath: sessionsFilePath(),
	}
	a.loadSessions()
	return a
}

// streamEvent represents a single event from claude's stream-json output.
type streamEvent struct {
	Type      string         `json:"type"`
	SessionID string         `json:"session_id"`
	Result    string         `json:"result"`
	IsError   bool           `json:"is_error"`
	Message   *streamMessage `json:"message,omitempty"`
}

// streamMessage represents the message field in an assistant event.
type streamMessage struct {
	Content []streamContent `json:"content"`
}

// streamContent represents a content block in an assistant message.
type streamContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Info returns metadata about this agent.
func (a *CLIAgent) Info() AgentInfo {
	return AgentInfo{
		Name:    a.name,
		Type:    "cli",
		Model:   a.model,
		Command: a.command,
	}
}

// ResetSession clears the existing session for the given conversationID.
// Returns an empty string because the new session ID is only known after the
// next Chat call (claude assigns it during the conversation).
func (a *CLIAgent) ResetSession(_ context.Context, conversationID string) (string, error) {
	a.mu.Lock()
	delete(a.sessions, conversationID)
	a.saveSessions()
	a.mu.Unlock()
	log.Printf("[cli] session reset (command=%s, conversation=%s)", a.command, conversationID)
	return "", nil
}

// SetCwd changes the working directory for subsequent CLI invocations.
func (a *CLIAgent) SetCwd(cwd string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cwd = cwd
}

// Chat sends a message to the CLI agent and returns the response.
func (a *CLIAgent) Chat(ctx context.Context, conversationID string, message string) (string, error) {
	return a.ChatWithAttachments(ctx, conversationID, message, nil)
}

// ChatWithAttachments sends a message with local file attachment paths included
// as text fallback for CLI agents.
func (a *CLIAgent) ChatWithAttachments(ctx context.Context, conversationID string, message string, attachments []Attachment) (string, error) {
	release, err := concurrency.Acquire(ctx)
	if err != nil {
		return "", fmt.Errorf("系统繁忙，请稍后重试：%w", err)
	}
	defer release()
	message = MessageWithAttachmentFallback(message, attachments)
	switch a.name {
	case "codex":
		return a.chatCodex(ctx, message)
	default:
		return a.chatClaude(ctx, conversationID, message)
	}
}

// cliScannerMaxLineBytes bounds one stream-json event line.
const cliScannerMaxLineBytes = 8 << 20

// chatClaude uses claude -p with stream-json to get structured output and session persistence.
func (a *CLIAgent) chatClaude(ctx context.Context, conversationID string, message string) (string, error) {
	args := []string{"-p", message, "--output-format", "stream-json", "--verbose"}

	if a.model != "" {
		args = append(args, "--model", a.model)
	}
	if a.systemPrompt != "" {
		args = append(args, "--append-system-prompt", a.systemPrompt)
	}
	// Append extra args from config (e.g. --dangerously-skip-permissions)
	args = append(args, a.args...)

	// Resume existing session for multi-turn conversation
	a.mu.Lock()
	sessionID, hasSession := a.sessions[conversationID]
	a.mu.Unlock()

	if hasSession {
		args = append(args, "--resume", sessionID)
		log.Printf("[cli] resuming session (command=%s, session=%s, conversation=%s)", a.command, sessionID, conversationID)
	} else {
		log.Printf("[cli] starting new conversation (command=%s, conversation=%s)", a.command, conversationID)
	}

	// A stale session makes every later turn fail. Drop it on failure so the next
	// message starts a fresh conversation instead of repeating the same error.
	fail := func(err error) (string, error) {
		if !hasSession {
			return "", err
		}
		a.mu.Lock()
		delete(a.sessions, conversationID)
		a.saveSessions()
		a.mu.Unlock()
		log.Printf("[cli] dropped unusable session (session=%s, conversation=%s): %v", sessionID, conversationID, err)
		return "", fmt.Errorf("%w（已重置该会话，请重新发送）", err)
	}

	cmd := exec.CommandContext(ctx, a.command, args...)
	if a.cwd != "" {
		cmd.Dir = a.cwd
	}
	if a.user != "" {
		if err := configureShellIdentity(cmd, a.user); err != nil {
			return "", err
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
			return "", fmt.Errorf("构建 %s 环境变量失败：%w", a.name, err)
		}
		cmd.Env = cmdEnv
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("创建标准输出管道失败：%w", err)
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("启动 %s 失败：%w", a.name, err)
	}

	log.Printf("[cli] spawned process (command=%s, pid=%d, conversation=%s)", a.command, cmd.Process.Pid, conversationID)

	// Every path after Start must stop and reap the child. In particular, an
	// is_error result or a scanner failure can return before stdout reaches EOF.
	var waitErr error
	cleanedUp := false
	cleanup := func() error {
		if cleanedUp {
			return waitErr
		}
		cleanedUp = true
		if cmd.Cancel != nil {
			_ = cmd.Cancel()
		} else if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		waitErr = cmd.Wait()
		log.Printf("[cli] process exited (command=%s, pid=%d)", a.command, cmd.Process.Pid)
		return waitErr
	}
	defer func() { _ = cleanup() }()

	// Parse streaming JSON events
	var result string
	var newSessionID string
	var assistantTexts []string

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, cliScannerMaxLineBytes), cliScannerMaxLineBytes)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		var event streamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}

		// Capture session ID from any event
		if event.SessionID != "" {
			newSessionID = event.SessionID
		}

		switch event.Type {
		case "result":
			if event.IsError {
				return fail(fmt.Errorf("%s 返回错误：%s", a.name, event.Result))
			}
			result = event.Result
		case "assistant":
			// Newer claude CLI versions send text in assistant events
			// instead of the result event's result field.
			if event.Message != nil {
				for _, c := range event.Message.Content {
					if c.Type == "text" && c.Text != "" {
						assistantTexts = append(assistantTexts, c.Text)
					}
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fail(fmt.Errorf("读取 %s 输出失败：%w", a.name, err))
	}

	// If the result event had an empty result, fall back to accumulated assistant texts.
	if result == "" && len(assistantTexts) > 0 {
		result = strings.Join(assistantTexts, "")
	}

	if err := cleanup(); err != nil {
		if result == "" {
			errMsg := strings.TrimSpace(stderr.String())
			if errMsg != "" {
				return fail(fmt.Errorf("%s 异常退出：%w，stderr：%s", a.name, err, errMsg))
			}
			return fail(fmt.Errorf("%s 异常退出：%w", a.name, err))
		}
		// If we got a result but exit code is non-zero (e.g. hook failures), still return the result
	}

	// Save session ID for multi-turn conversation
	if newSessionID != "" {
		a.mu.Lock()
		a.sessions[conversationID] = newSessionID
		a.saveSessions()
		a.mu.Unlock()
		log.Printf("[cli] saved session (session=%s, conversation=%s)", newSessionID, conversationID)
	}

	result = strings.TrimSpace(result)
	if result == "" {
		return fail(fmt.Errorf("%s 没有返回内容", a.name))
	}

	return result, nil
}

type cliSessionMap map[string]map[string]string
type cliSessionActivity map[string]map[string]int64

// sessionsFilePath returns the path to the persistent sessions file (~/.weclaw/sessions.json).
func sessionsFilePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".weclaw", "sessions.json")
}

// sessionsActivityFilePath returns the independent activity file next to sessions.json.
func sessionsActivityFilePath(sessionsPath string) string {
	return filepath.Join(filepath.Dir(sessionsPath), "sessions-activity.json")
}

// readCLISessionFiles reads both files before either is changed. The legacy
// sessions format was a plain conversationID -> sessionID map; in that format
// the mappings belong to the agent currently loading them.
func readCLISessionFiles(sessionsPath, legacyAgent string) (cliSessionMap, cliSessionActivity, error) {
	all, err := readCLISessions(sessionsPath, legacyAgent)
	if err != nil {
		return nil, nil, err
	}
	activity, err := readCLISessionActivity(sessionsActivityFilePath(sessionsPath))
	if err != nil {
		return nil, nil, err
	}
	return all, activity, nil
}

func readCLISessions(path, legacyAgent string) (cliSessionMap, error) {
	all := make(cliSessionMap)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return all, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sessions file: %w", err)
	}

	var nested cliSessionMap
	if err := json.Unmarshal(data, &nested); err == nil {
		if nested == nil {
			nested = make(cliSessionMap)
		}
		return nested, nil
	}

	var legacy map[string]string
	if err := json.Unmarshal(data, &legacy); err != nil {
		return nil, fmt.Errorf("parse sessions file: %w", err)
	}
	if len(legacy) > 0 {
		all[legacyAgent] = legacy
	}
	return all, nil
}

func readCLISessionActivity(path string) (cliSessionActivity, error) {
	activity := make(cliSessionActivity)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return activity, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sessions activity file: %w", err)
	}
	if err := json.Unmarshal(data, &activity); err != nil {
		return nil, fmt.Errorf("parse sessions activity file: %w", err)
	}
	if activity == nil {
		activity = make(cliSessionActivity)
	}
	return activity, nil
}

// expireCLISessions removes sessions with a recorded activity older than the
// retention window. Sessions without an activity record are deliberately kept.
func expireCLISessions(all cliSessionMap, activity cliSessionActivity, now time.Time) bool {
	cutoff := now.Unix() - int64(cliSessionRetention/time.Second)
	changed := false

	for agentName, conversations := range all {
		agentActivity := activity[agentName]
		for conversationID := range conversations {
			lastActive, recorded := agentActivity[conversationID]
			if !recorded || lastActive >= cutoff {
				continue
			}
			delete(conversations, conversationID)
			delete(agentActivity, conversationID)
			changed = true
		}
		if len(conversations) == 0 {
			delete(all, agentName)
			changed = true
		}
		if agentActivity == nil {
			continue
		}
		if len(agentActivity) == 0 {
			delete(activity, agentName)
			changed = true
		}
	}

	// Also remove stale activity whose session has already disappeared.
	for agentName, agentActivity := range activity {
		for conversationID, lastActive := range agentActivity {
			if lastActive < cutoff {
				delete(agentActivity, conversationID)
				changed = true
			}
		}
		if len(agentActivity) == 0 {
			delete(activity, agentName)
			changed = true
		}
	}
	return changed
}

// loadSessions reads persisted mappings and durably applies inactivity cleanup.
func (a *CLIAgent) loadSessions() {
	if a.sessionsPath == "" {
		return
	}
	sessionsFileMu.Lock()
	defer sessionsFileMu.Unlock()

	all, activity, err := readCLISessionFiles(a.sessionsPath, a.name)
	if err != nil {
		log.Printf("[cli] failed to read session files, refusing cleanup: %v", err)
		return
	}

	changed := expireCLISessions(all, activity, time.Now())
	a.sessions = make(map[string]string)
	if sessions := all[a.name]; len(sessions) > 0 {
		for conversationID, sessionID := range sessions {
			a.sessions[conversationID] = sessionID
		}
		log.Printf("[cli] loaded %d session(s) for %s", len(a.sessions), a.name)
	}
	if !changed {
		return
	}
	if err := persistCLISessionFiles(a.sessionsPath, all, activity); err != nil {
		log.Printf("[cli] failed to persist expired session cleanup: %v", err)
	}
}

// saveSessions writes this agent's mappings while preserving other agents.
// Must be called while a.mu is held; sessionsFileMu protects the shared files.
func (a *CLIAgent) saveSessions() {
	if a.sessionsPath == "" {
		return
	}
	sessionsFileMu.Lock()
	defer sessionsFileMu.Unlock()

	all, activity, err := readCLISessionFiles(a.sessionsPath, a.name)
	if err != nil {
		log.Printf("[cli] session file is unreadable or corrupt, refusing to overwrite: %v", err)
		return
	}

	if len(a.sessions) == 0 {
		delete(all, a.name)
	} else {
		snapshot := make(map[string]string, len(a.sessions))
		for conversationID, sessionID := range a.sessions {
			snapshot[conversationID] = sessionID
		}
		all[a.name] = snapshot
	}

	if len(a.sessions) == 0 {
		delete(activity, a.name)
	} else {
		now := time.Now().Unix()
		agentActivity := make(map[string]int64, len(a.sessions))
		for conversationID := range a.sessions {
			agentActivity[conversationID] = now
		}
		activity[a.name] = agentActivity
	}

	// A successful save makes this agent's sessions active now. Cleanup applies
	// only to other agents (and any stale orphaned activity records).
	expireCLISessions(all, activity, time.Now())
	if err := persistCLISessionFiles(a.sessionsPath, all, activity); err != nil {
		log.Printf("[cli] failed to save sessions: %v", err)
	}
}

func persistCLISessionFiles(sessionsPath string, all cliSessionMap, activity cliSessionActivity) error {
	if err := writeCLIJSONAtomic(sessionsPath, all); err != nil {
		return fmt.Errorf("write sessions file: %w", err)
	}
	if err := writeCLIJSONAtomic(sessionsActivityFilePath(sessionsPath), activity); err != nil {
		return fmt.Errorf("write sessions activity file: %w", err)
	}
	return nil
}

// writeCLIJSONAtomic replaces path with a complete 0600 JSON file.
func writeCLIJSONAtomic(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	defer tmp.Close()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// chatCodex handles codex CLI invocation using "codex exec".
func (a *CLIAgent) chatCodex(ctx context.Context, message string) (string, error) {
	args := []string{"exec", message}
	if a.model != "" {
		args = append(args, "--model", a.model)
	}
	// Append extra args from config (e.g. --skip-git-repo-check)
	args = append(args, a.args...)

	log.Printf("[cli] running codex exec (command=%s)", a.command)
	cmd := exec.CommandContext(ctx, a.command, args...)
	if a.cwd != "" {
		cmd.Dir = a.cwd
	}
	if a.user != "" {
		if err := configureShellIdentity(cmd, a.user); err != nil {
			return "", err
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
			return "", fmt.Errorf("构建 %s 环境变量失败：%w", a.name, err)
		}
		cmd.Env = cmdEnv
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return "", fmt.Errorf("codex 出错：%w，stderr：%s", err, errMsg)
		}
		return "", fmt.Errorf("codex 出错：%w", err)
	}

	result := strings.TrimSpace(string(out))
	if result == "" {
		return "", fmt.Errorf("codex 没有返回内容")
	}
	return result, nil
}
