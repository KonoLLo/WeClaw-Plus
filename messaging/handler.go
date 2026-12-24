package messaging

import (
	"context"
	"errors"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/account"
	"github.com/fastclaw-ai/weclaw/internal/commandnorm"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/google/uuid"
)

// AgentFactory creates an agent by config name. Returns nil if the name is unknown.
type AgentFactory func(ctx context.Context, name string) agent.Agent

// SaveDefaultFunc persists the default agent name to config file.
type SaveDefaultFunc func(name string) error

// AgentMeta holds static config info about an agent (for /status display).
type AgentMeta struct {
	Name    string
	Type    string // "acp", "cli", "http"
	Command string // binary path or endpoint
	Model   string
}

// Handler processes incoming WeChat messages and dispatches replies.
type Handler struct {
	mu              sync.RWMutex
	accountID       int64
	policy          AccountPolicy
	policySet       bool
	policyLoader    func() (AccountPolicy, bool)
	defaultName     string
	agents          map[string]agent.Agent // name -> running agent
	agentMetas      []AgentMeta            // all configured agents (for /status)
	agentWorkDirs   map[string]string      // agent name -> configured/runtime cwd
	customAliases   map[string]string      // custom alias -> agent name (from config)
	factory         AgentFactory
	saveDefault     SaveDefaultFunc
	getPersona      func() string
	savePersona     func(string) error
	contextTokens   sync.Map     // map[raw wechat user id]contextToken
	saveDir         string       // directory to save images/files to
	seenMsgs        sync.Map     // map[int64]time.Time — dedup by message_id
	pendingFiles    sync.Map     // map[userID]pendingIncomingFile — last upload waiting for a question
	incomingFiles   sync.Map     // map[userID]struct{} — uploads currently downloading (B10③)
	incomingBarrier sync.Map     // map[userID]time.Time — ignore older uploads after image/video
	cronStore       *CronStore   // cron job store (nil if not configured)
	memoryStore     *MemoryStore // long-term per-user notes (nil = disabled)
	knowledge       *KnowledgeManager
	artifacts       *ArtifactManager
	storage         *storage.Manager
	memoryLearn     *memoryLearner  // background chat-memory extractor (nil = disabled)
	allowedUsers    []string        // empty denies everyone; only explicitly bound WeChat IDs are served
	imageGen        *agent.ImageGen // text-to-image generator (nil = /图 disabled)
	videoGen        *agent.VideoGen // text-to-video generator (nil = /视频 disabled)
	videoAnalyzer   agent.VideoAnalyzer
	webSearch       agent.Searcher // search pool (nil = disabled)
	location        *time.Location // timezone for environment hints
	archiveEnabled  atomic.Bool    // chat body archive (default on)
	archivePending  sync.Map       // map[userID]archivePendingAction
	evidenceGate    atomic.Bool    // intercept unverified recall replies (default on)
	reflection      *ReflectionManager
	relation        *RelationManager
	autoSearchMu    sync.RWMutex
	autoSearch      bool             // search the web before normal replies
	saveAutoSearch  func(bool) error // persist /se on|off to config (nil = runtime only)
	searchFailUntil atomic.Int64     // unixnano; auto search is skipped until then
	tts             *agent.TTS       // edge-tts client (nil = voice disabled)
	vibe            *VibeManager
	setup           *AccountSetup // /setup provider wizard (nil = disabled)
	accountStore    *store.DB
	setupDrafts     sync.Map // map[scoped user id]*setupDraft
	setupMu         sync.Mutex
	loginMu         sync.Mutex
	accountLogin    *accountLoginState
	loginCallbacks  *AccountLoginCallbacks

	tasksMu sync.Mutex
	tasks   map[string]map[uint64]runningTask
	taskSeq uint64

	taskCenter  *TaskCenter
	checkpoints *CheckpointManager
	usage       *store.DB
	// usageDropLogged：P1-62 让"统计器未挂载"至少留一次痕，不再每轮静默丢弃。
	usageDropLogged sync.Once

	sessionStore     *store.DB
	sessionRestoreMu sync.Mutex
	// sessionRestored 记"这条会话的历史已经灌进某个助手实例的内存"，键是（用户，实例）
	// 双维（P1-70）：单按 userID 时，@某人 定向发送命中另一个实例会被旧标记早退。
	sessionRestored map[sessionRestoreKey]string

	oxyz            oxyzSettings
	life            lifeSettings
	oxyzEmotionAt   map[string]time.Time
	oxyzOriginTried sync.Map // userID -> time.Time

	// personaReextractPending 是 `/人设 重抽` 的两段式确认态：accountID -> 到期时刻。
	// 只在进程内、一次性消费；不落库、不进 config。
	personaReextractPending sync.Map
}

func (h *Handler) SetStorageManager(manager *storage.Manager) {
	h.mu.Lock()
	h.storage = manager
	h.mu.Unlock()
	if h.artifacts != nil {
		h.artifacts.SetStorageManager(manager)
	}
	setDefaultOfficeStorageManager(manager)
	agent.SetDefaultShellQuotaChecker(func(userID string) error {
		if manager == nil {
			return nil
		}
		accountID, _, err := store.ParseScopedUserID(userID)
		if err != nil {
			return err
		}
		return manager.CheckWrite(accountID, 0)
	})
}

func (h *Handler) StorageManager() *storage.Manager {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.storage
}

func (h *Handler) CheckStorageWrite(accountID int64, bytes int64) error {
	manager := h.StorageManager()
	if manager == nil {
		return nil
	}
	return manager.CheckWrite(accountID, bytes)
}

// ContextTokens exposes the per-user context-token cache (used by the
// outbound API so proactive pushes carry the token iLink requires).
func (h *Handler) ContextTokens() *sync.Map {
	return &h.contextTokens
}

func (h *Handler) SetAccountID(accountID int64) {
	h.mu.Lock()
	h.accountID = accountID
	h.mu.Unlock()
}

func (h *Handler) SetPersona(get func() string, save func(string) error) {
	h.mu.Lock()
	h.getPersona = get
	h.savePersona = save
	h.mu.Unlock()
}

func (h *Handler) AccountID() int64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.accountID
}

// dataUser namespaces all persistent and in-memory conversation state by the
// bound bot account. Replies still address the original WeChat user ID.
func (h *Handler) dataUser(rawUserID string) string {
	h.mu.RLock()
	accountID := h.accountID
	h.mu.RUnlock()
	if accountID <= 0 || rawUserID == "" {
		return rawUserID
	}
	return store.ScopedUserID(accountID, rawUserID)
}

// ScopedUser exposes the account-scoped user ID for components that execute on
// behalf of a user outside the message path (e.g. cron jobs).
func (h *Handler) ScopedUser(rawUserID string) string {
	return h.dataUser(rawUserID)
}

func (h *Handler) defaultAgentUsesNativeCommands() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()

	defaultName := strings.ToLower(strings.TrimSpace(h.defaultName))
	if defaultName == "hermes" {
		return true
	}

	if ag, ok := h.agents[h.defaultName]; ok {
		info := ag.Info()
		if strings.EqualFold(filepath.Base(info.Command), "hermes") {
			return true
		}
	}

	for _, meta := range h.agentMetas {
		if meta.Name != h.defaultName {
			continue
		}
		if strings.EqualFold(filepath.Base(meta.Command), "hermes") {
			return true
		}
	}

	return false
}

func (h *Handler) shouldBypassBridgeCommand(trimmed string) bool {
	if !h.defaultAgentUsesNativeCommands() {
		return false
	}

	switch trimmed {
	case "/status", "/help", "/new":
		return true
	default:
		return false
	}
}

// NewHandler creates a new message handler.
func NewHandler(factory AgentFactory, saveDefault SaveDefaultFunc) *Handler {
	h := &Handler{
		agents:        make(map[string]agent.Agent),
		agentWorkDirs: make(map[string]string),
		factory:       factory,
		saveDefault:   saveDefault,
		memoryLearn:   newMemoryLearner(),
		autoSearch:    false,
	}
	h.archiveEnabled.Store(true)
	h.evidenceGate.Store(true)
	return h
}

// SetAllowedUsers restricts service to explicitly bound WeChat users. An empty
// list denies everyone; startup must bind the account owner before serving.
func (h *Handler) SetAllowedUsers(users []string) { h.allowedUsers = users }

// SetImageGen enables /图 and the drawing keywords. Nil leaves them off.
func (h *Handler) SetImageGen(g *agent.ImageGen) { h.imageGen = g }

// SetVideoGen enables /视频 and the video keywords. Nil leaves them off.
func (h *Handler) SetVideoGen(g *agent.VideoGen) { h.videoGen = g }

// SetWebSearch enables /s and the search keywords.
func (h *Handler) SetWebSearch(w agent.Searcher) { h.webSearch = w }

// SetAutoSearch toggles the search-before-reply behaviour.
func (h *Handler) SetAutoSearch(on bool) {
	h.autoSearchMu.Lock()
	defer h.autoSearchMu.Unlock()
	h.autoSearch = on
}

// SetAutoSearchSaver persists /se on|off so the choice survives restarts.
func (h *Handler) SetAutoSearchSaver(fn func(bool) error) { h.saveAutoSearch = fn }

func (h *Handler) autoSearchEnabled() bool {
	h.autoSearchMu.RLock()
	defer h.autoSearchMu.RUnlock()
	return h.autoSearch
}

// SetTTS enables /语音 and the voice keywords (nil = disabled).
func (h *Handler) SetTTS(t *agent.TTS) { h.tts = t }

func (h *Handler) isAllowed(userID string) bool {
	for _, u := range h.allowedUsers {
		if u == userID {
			return true
		}
	}
	return false
}

// SetSaveDir sets the directory for saving images and files.
func (h *Handler) SetSaveDir(dir string) {
	h.saveDir = dir
}

// SetCronStore sets the cron job store for /cron commands.
func (h *Handler) SetCronStore(store *CronStore) {
	h.cronStore = store
}

// SetMemoryStore enables /记住, /记忆 and /忘记.
func (h *Handler) SetMemoryStore(store *MemoryStore) {
	h.memoryStore = store
}

func (h *Handler) SetTaskCenter(center *TaskCenter) {
	h.taskCenter = center
}

func (h *Handler) SetCheckpointManager(manager *CheckpointManager) {
	h.checkpoints = manager
}

func (h *Handler) SetUsageStore(db *store.DB) {
	h.usage = db
}

func (h *Handler) SetKnowledgeManager(manager *KnowledgeManager) {
	h.knowledge = manager
	h.mu.RLock()
	agents := make([]agent.Agent, 0, len(h.agents))
	for _, ag := range h.agents {
		agents = append(agents, ag)
	}
	h.mu.RUnlock()
	for _, ag := range agents {
		h.attachKnowledgeTool(ag)
	}
}

func (h *Handler) SetArtifactManager(manager *ArtifactManager) {
	h.artifacts = manager
	if manager != nil {
		manager.SetStorageManager(h.StorageManager())
	}
}

func (h *Handler) SetVideoAnalyzer(analyzer agent.VideoAnalyzer) {
	h.videoAnalyzer = analyzer
}

// cleanSeenMsgs removes entries older than 5 minutes from the dedup cache.
func (h *Handler) cleanSeenMsgs() {
	cutoff := time.Now().Add(-5 * time.Minute)
	h.seenMsgs.Range(func(key, value any) bool {
		if t, ok := value.(time.Time); ok && t.Before(cutoff) {
			h.seenMsgs.Delete(key)
		}
		return true
	})
}

// SetCustomAliases sets custom alias mappings from config.
func (h *Handler) SetCustomAliases(aliases map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.customAliases = aliases
}

// SetAgentMetas sets the list of all configured agents (for /status).
func (h *Handler) SetAgentMetas(metas []AgentMeta) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agentMetas = metas
}

// SetAgentWorkDirs sets the configured working directory for each agent.
func (h *Handler) SetAgentWorkDirs(workDirs map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.agentWorkDirs = make(map[string]string, len(workDirs))
	for name, dir := range workDirs {
		h.agentWorkDirs[name] = dir
	}
}

// SetDefaultAgent registers an already-started agent. It only takes over as
// the default when no default is set yet, or when the same agent name is still
// the current default. This avoids background startup races from clobbering a
// newer user-selected default.
// SetDefaultName selects the agent to instantiate when it becomes ready.
func (h *Handler) SetDefaultName(name string) {
	h.mu.Lock()
	if name = strings.TrimSpace(name); name != "" {
		h.defaultName = name
	}
	h.mu.Unlock()
}

func (h *Handler) SetDefaultAgent(name string, ag agent.Agent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agents[name] = ag
	h.attachKnowledgeTool(ag)
	h.attachIdentityProvider(ag)
	if h.defaultName == "" || h.defaultName == name {
		h.defaultName = name
		log.Printf("[handler] default agent ready: %s (%s)", name, ag.Info())
		return
	}

	log.Printf("[handler] agent ready without switching default: started=%s current_default=%s (%s)", name, h.defaultName, ag.Info())
}

// getAgent returns a running agent by name, or starts it on demand via factory.
func (h *Handler) getAgent(ctx context.Context, name string) (agent.Agent, error) {
	// Fast path: already running
	h.mu.RLock()
	ag, ok := h.agents[name]
	h.mu.RUnlock()
	if ok {
		h.attachKnowledgeTool(ag)
		h.attachIdentityProvider(ag)
		return ag, nil
	}

	// Slow path: create on demand
	if h.factory == nil {
		return nil, fmt.Errorf("找不到助手 %q，且未配置动态创建", name)
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	// Double-check after acquiring write lock
	if ag, ok := h.agents[name]; ok {
		return ag, nil
	}

	log.Printf("[handler] starting agent %q on demand...", name)
	ag = h.factory(ctx, name)
	if ag == nil {
		return nil, fmt.Errorf("助手 %q 不可用", name)
	}

	h.agents[name] = ag
	h.attachKnowledgeTool(ag)
	h.attachIdentityProvider(ag)
	log.Printf("[handler] agent started on demand: %s (%s)", name, ag.Info())
	return ag, nil
}

// getDefaultAgent returns the default agent, creating it on demand when only a
// name is configured. It returns nil if creation fails or the selection changed.
func (h *Handler) getDefaultAgent() agent.Agent {
	h.mu.RLock()
	name := h.defaultName
	ag := h.agents[name]
	h.mu.RUnlock()
	if ag != nil || name == "" || h.factory == nil {
		return ag
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	created, err := h.getAgent(ctx, name)
	if err != nil {
		log.Printf("[handler] default agent %q unavailable: %v", name, err)
		return nil
	}
	h.SetDefaultAgent(name, created)
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.defaultName != name {
		return nil
	}
	return h.agents[name]
}

// GetDefaultAgent returns the default agent (exported for cron/heartbeat).
func (h *Handler) GetDefaultAgent() agent.Agent {
	return h.getDefaultAgent()
}

// GetAgent returns a running agent by name (exported for cron).
func (h *Handler) GetAgent(ctx context.Context, name string) (agent.Agent, error) {
	return h.getAgent(ctx, name)
}

// isKnownAgent checks if a name corresponds to a configured agent.
func (h *Handler) isKnownAgent(name string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	// Check running agents
	if _, ok := h.agents[name]; ok {
		return true
	}
	// Check configured agents (metas)
	for _, meta := range h.agentMetas {
		if meta.Name == name {
			return true
		}
	}
	return false
}

// agentAliases maps short aliases to the 17 provider IDs exposed by /setup.
var agentAliases = map[string]string{
	"glm":  "zhipu",
	"ds":   "deepseek",
	"kimi": "moonshot",
	"qw":   "qwen",
	"ark":  "doubao",
	"mm":   "minimax",
	"mmi":  "minimax_intl",
	"hy":   "hunyuan",
	"xf":   "spark",
	"step": "stepfun",
	"qf":   "qianfan",
	"sf":   "siliconflow",
	"gpt":  "openai",
	"gm":   "gemini",
	"grok": "xai",
	"cc":   "anthropic",
	"cs":   "custom",
}

// resolveAlias returns the full agent name for an alias, or the original name if no alias matches.
// Checks custom aliases (from config) first, then built-in aliases.
func agentAliasHints(name string) []string {
	var hints []string
	for alias, target := range agentAliases {
		if target == name && alias != name {
			hints = append(hints, alias)
		}
	}
	sort.Strings(hints)
	return hints
}

func (h *Handler) resolveAlias(name string) string {
	h.mu.RLock()
	custom := h.customAliases
	h.mu.RUnlock()
	if custom != nil {
		if full, ok := custom[name]; ok {
			return full
		}
	}
	if full, ok := agentAliases[name]; ok {
		return full
	}
	return name
}

// parseCommand checks if text starts with "/" or "@" followed by agent name(s).
// Supports multiple agents: "@cc @cx hello" returns (["claude","codex"], "hello").
// Returns (agentNames, actualMessage). Aliases are resolved automatically.
// If no command prefix, returns (nil, originalText).
func (h *Handler) parseCommand(text string) ([]string, string) {
	if !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "@") {
		return nil, text
	}

	// Parse consecutive @name or /name tokens from the start
	var names []string
	rest := text
	for {
		rest = strings.TrimSpace(rest)
		if !strings.HasPrefix(rest, "/") && !strings.HasPrefix(rest, "@") {
			break
		}

		// Strip prefix
		after := rest[1:]
		idx := strings.IndexAny(after, " /@")
		var token string
		if idx < 0 {
			// Rest is just the name, no message
			token = after
			rest = ""
		} else if after[idx] == '/' || after[idx] == '@' {
			// Next token is another @name or /name
			token = after[:idx]
			rest = after[idx:]
		} else {
			// Space — name ends here
			token = after[:idx]
			rest = strings.TrimSpace(after[idx+1:])
		}

		if token != "" {
			names = append(names, h.resolveAlias(token))
		}

		if rest == "" {
			break
		}
	}

	// Deduplicate names preserving order
	seen := make(map[string]bool)
	unique := names[:0]
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			unique = append(unique, n)
		}
	}

	return unique, rest
}

// HandleMessage processes a single incoming message.
func (h *Handler) HandleMessage(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage) {
	// Only process user messages that are finished
	if msg.MessageType != ilink.MessageTypeUser {
		return
	}
	if msg.MessageState != ilink.MessageStateFinish {
		return
	}

	// Serve only the owner list when configured; stay silent otherwise so an
	// unlisted sender learns nothing about the bot.
	if !h.isAllowed(msg.FromUserID) {
		log.Printf("[handler] ignored message from unlisted user %s", msg.FromUserID)
		return
	}
	// Deduplicate by message_id to avoid processing the same message multiple times
	// (voice messages may trigger multiple finish-state updates)
	if msg.MessageID != 0 {
		if _, loaded := h.seenMsgs.LoadOrStore(msg.MessageID, time.Now()); loaded {
			return
		}
		// Clean up old entries periodically (fire-and-forget)
		safego.SafeGo("handler:HandleMessage:cleanSeenMsgs", func() { h.cleanSeenMsgs() })
	}

	// Store context token for this user
	userID := h.dataUser(msg.FromUserID)
	h.maybeHealLifeTick(userID)
	if h.usage != nil {
		now := time.Now().In(h.timeLocation())
		last, hasLast, err := h.usage.LastActivity(h.AccountID(), userID)
		if err != nil {
			log.Printf("[time] failed to read last activity for %s: %v", userID, err)
		}
		if err := h.usage.TouchActivity(h.AccountID(), userID, now); err != nil {
			log.Printf("[time] failed to record activity for %s: %v", userID, err)
		}
		// 只有在问到时间/日期、道早晚安或久别重逢时才注入时钟；否则模型会
		// 在无关寒暄里主动报“今天是周一下午”。
		var gap time.Duration
		if hasLast && !last.IsZero() {
			gap = now.Sub(last)
		}
		if needsTimeContext(extractText(msg), gap) {
			if info := formatEnvironment(now, last, hasLast); info != "" {
				ctx = withTimeInfo(ctx, info)
			}
		}
	}
	if msg.ContextToken != "" {
		// Keyed by the raw WeChat ID: the outbound API and cron sender look
		// tokens up by recipient, which is a transport identity, not a
		// conversation namespace.
		h.contextTokens.Store(msg.FromUserID, msg.ContextToken)
	}
	if err := ilink.SaveContextToken(client.BotID(), msg.FromUserID, msg.ContextToken); err != nil {
		log.Printf("[handler] failed to save context token for %s: %v", msg.FromUserID, err)
	}

	// Extract text from item list (text message or voice transcription)
	text := extractText(msg)
	if text == "" {
		if voiceText := extractVoiceText(msg); voiceText != "" {
			text = voiceText
			log.Printf("[handler] voice transcription from %s: %q", msg.FromUserID, truncate(text, 80))
		}
	}
	secretPending := h.setupSecretPending(userID)
	if !secretPending {
		if err := h.recordDNDBoundary(userID, text); err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, proactiveBoundaryPersistenceNotice, msg.ContextToken, NewClientID())
			return
		}
	}
	// Deliver any notifications queued while the reply context was expired.
	safego.SafeGo("handler:HandleMessage:FlushPendingNotifications", func() { FlushPendingNotifications(ctx, client, msg.FromUserID, msg.ContextToken) })
	if strings.TrimSpace(text) != "" && !secretPending {
		rememberQuoteMessage(client.BotID(), msg.FromUserID, "inbound", text, quoteIDsForMessage(msg)...)
	}
	images := extractImages(msg)
	if len(images) > 0 {
		h.handleImageMessage(ctx, client, msg, text, images)
		return
	}
	if video := extractVideo(msg); video != nil {
		h.handleVideoMessage(ctx, client, msg, text, video)
		return
	}
	if file := extractFile(msg); file != nil {
		// Save and index the body even when the same message carries a caption;
		// the caption keeps flowing so it can ask about the file right away.
		h.handleIncomingFile(ctx, client, msg, file, strings.TrimSpace(text) == "")
		if strings.TrimSpace(text) == "" {
			return
		}
	}
	if text == "" {
		if findQuoteItem(msg) != nil {
			text = "请看看我引用的这条消息。"
		} else {
			log.Printf("[handler] received non-text message from %s, replying with hint", msg.FromUserID)
			h.sendBridgeText(ctx, client, msg, "我这边只收到一条非文字消息（表情/位置之类），发文字或图片给我吧。", NewClientID())
			return
		}
	}
	if h.usage != nil && h.ArchiveEnabled() {
		if trimmed := strings.TrimSpace(text); trimmed != "" && !strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "@") {
			messageID := ""
			if msg.MessageID != 0 {
				messageID = fmt.Sprintf("%d", msg.MessageID)
			}
			h.usage.AsyncAppendArchive(h.AccountID(), userID, "user", text, messageID, time.Now())
		}
	}

	if secretPending {
		log.Printf("[handler] received setup secret from %s (redacted)", msg.FromUserID)
	} else {
		log.Printf("[handler] received from %s: %q", msg.FromUserID, truncate(text, 80))
	}

	// Generate a clientID for this reply (used to correlate typing → finish)
	clientID := NewClientID()

	trimmed := commandnorm.Normalize(strings.TrimSpace(text))

	// The monitor normally delivers /stop out of band; this is the fallback for
	// callers that invoke the handler directly.
	if trimmed == "/stop" {
		h.handleStopCommand(ctx, client, msg, clientID)
		return
	}

	// A staged destructive command waits for the owner's short reply. Consume it
	// here so the model never gets to re-decide what runs.
	if h.handleShellConfirmation(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleArchiveConfirm(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleFallbackCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleSetupCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.isLegacyBridgeCommand(text) {
		h.replyUnknownCommand(ctx, client, msg, clientID)
		return
	}
	if h.handleFileCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleDiskCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleAccountsCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handlePersonaCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleRelationCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if feature := h.blockedFeature(trimmed); feature != "" {
		h.replyDisabledFeature(ctx, client, msg, feature, clientID)
		return
	}
	if h.vibe.HandleCommand(ctx, client, msg, trimmed, clientID, h.AccountID(), h.getDefaultAgent()) {
		return
	}
	if h.handleArtifactSendRequest(ctx, client, msg, clientID, trimmed) {
		return
	}
	if h.handleInboundMediaCommand(ctx, client, msg, trimmed, clientID) {
		return
	}

	// Keep bridge-only commands like /cwd in WeClaw, but let Hermes own its
	// native slash commands when Hermes is the active default agent.
	if !h.shouldBypassBridgeCommand(trimmed) {
		if h.handleUsageCommand(ctx, client, msg, trimmed, clientID) {
			return
		}
		if trimmed == "/status" {
			reply := h.buildStatusWithContext(userID)
			if err := SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
				log.Printf("[handler] failed to send reply to %s: %v", msg.FromUserID, err)
			}
			return
		} else if trimmed == "/help" || trimmed == "/help all" || trimmed == "/help cn" {
			mode := "basic"
			if trimmed == "/help all" {
				mode = "all"
			} else if trimmed == "/help cn" {
				mode = "cn"
			} else if trimmed == "/help" && h.AccountPolicy().Admin {
				mode = "all"
			}
			reply := h.buildAccountHelp(mode)
			if err := SendMarkdownReply(ctx, client, msg.FromUserID, reply, msg.ContextToken, clientID); err != nil {
				log.Printf("[handler] failed to send reply to %s: %v", msg.FromUserID, err)
			}
			return
		} else if h.handleSessionCommand(ctx, client, msg, trimmed, clientID) {
			return
		} else if trimmed == "/agent" || strings.HasPrefix(trimmed, "/agent ") {
			if h.handleAgentCommand(ctx, client, msg, trimmed, clientID) {
				return
			}
		}
	}

	if h.handleRoleStatusCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleContextCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleReflectCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleMemoryCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	// 知识库属管理员侧能力，唯一入口是 /文件 资料（file_command.go，内含 admin 检查）；
	// 这里不再直接派发 /kb，避免将来别名接通后绕过权限。
	if h.handleReminderRequest(ctx, client, msg, trimmed, clientID) {
		return
	}
	// Engine subcommands must run before plain search detection: "/search list"
	// and "/search source 2" are configuration, not queries.
	if _, ok := parseSearchEngineArgs(trimmed); ok {
		reply := h.handleSearchEngineCommand(trimmed)
		if err := SendMarkdownReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
			log.Printf("[handler] failed to send /search reply: %v", err)
		}
		return
	}
	if query, ok := detectSearchRequest(trimmed); ok {
		h.handleSearchRequest(ctx, client, msg, query, clientID)
		return
	}
	if prompt, ok := detectImageRequest(textWithoutSize(trimmed)); ok {
		size, _ := extractImageSize(trimmed)
		h.handleImageRequest(ctx, client, msg, prompt, size, clientID)
		return
	}
	if prompt, ok := detectVideoRequest(textWithoutSize(trimmed)); ok {
		size, _ := extractVideoSize(trimmed)
		h.handleVideoRequest(ctx, client, msg, prompt, size, clientID)
		return
	}
	if h.handleVoiceCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if trimmed == "/model" || strings.HasPrefix(trimmed, "/model ") {
		reply := h.handleModCommand(ctx, trimmed)
		if err := SendMarkdownReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
			log.Printf("[handler] failed to send /model reply: %v", err)
		}
		return
	}
	if strings.HasPrefix(trimmed, "/cd") {
		reply := h.handleCwd(ctx, userID, trimmed)
		if err := SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
			log.Printf("[handler] failed to send reply to %s: %v", msg.FromUserID, err)
		}
		return
	} else if strings.HasPrefix(trimmed, "/cron") {
		if h.cronStore == nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "定时任务功能尚未配置。", msg.ContextToken, clientID)
			return
		}
		reply := HandleCronCommand(h.cronStore, trimmed, msg.FromUserID, client.BotID())
		if err := SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
			log.Printf("[handler] failed to send cron reply to %s: %v", msg.FromUserID, err)
		}
		return
	}

	if h.handleUndoCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleJobsCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleArchiveCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleArtifactsCommand(ctx, client, msg, trimmed, clientID) {
		return
	}
	if h.handleExportCommand(ctx, client, msg, trimmed, clientID) {
		return
	}

	if h.handleLinkText(ctx, client, msg, trimmed, clientID) {
		return
	}

	// Route: "/agentname message" or "@agent1 @agent2 message" -> specific agent(s)
	agentNames, message := h.parseCommand(text)
	if h.shouldRejectUnknownSlash(trimmed, agentNames) {
		h.replyUnknownCommand(ctx, client, msg, clientID)
		return
	}

	// No command prefix -> send to default agent
	if len(agentNames) == 0 {
		h.sendToDefaultAgent(ctx, client, msg, text, clientID)
		return
	}

	// No message -> switch default agent (only first name)
	if message == "" {
		if len(agentNames) == 1 && h.isKnownAgent(agentNames[0]) {
			reply := h.switchDefault(ctx, agentNames[0])
			if err := SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
				log.Printf("[handler] failed to send reply to %s: %v", msg.FromUserID, err)
			}
		} else if len(agentNames) == 1 && !h.isKnownAgent(agentNames[0]) {
			// Unknown agent -> forward to default
			h.sendToDefaultAgent(ctx, client, msg, text, clientID)
		} else {
			reply := "请一次只指定一个助手进行切换；如果要群发，请在后面加上消息内容"
			if err := SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
				log.Printf("[handler] failed to send reply to %s: %v", msg.FromUserID, err)
			}
		}
		return
	}

	// Filter to known agents; if single unknown agent -> forward to default
	var knownNames []string
	for _, name := range agentNames {
		if h.isKnownAgent(name) {
			knownNames = append(knownNames, name)
		}
	}
	if len(knownNames) == 0 {
		// No known agents -> forward entire text to default agent
		h.sendToDefaultAgent(ctx, client, msg, text, clientID)
		return
	}

	// Send typing indicator
	safego.SafeGo("handler:HandleMessage", func() {
		if typingErr := SendTypingState(ctx, client, msg.FromUserID, msg.ContextToken); typingErr != nil {
			log.Printf("[handler] failed to send typing state: %v", typingErr)
		}
	})

	if len(knownNames) == 1 {
		// Single agent
		h.sendToNamedAgent(ctx, client, msg, knownNames[0], message, clientID)
	} else {
		// Multi-agent broadcast: parallel dispatch, send replies as they arrive
		h.broadcastToAgents(ctx, client, msg, knownNames, message)
	}
}

// HandleMessages processes a merged group from one sender. Plain text and
// images are folded into one agent turn; commands, quotes, files and videos
// keep their original per-message semantics.
func (h *Handler) HandleMessages(ctx context.Context, client *ilink.Client, msgs []ilink.WeixinMessage) {
	filtered := make([]ilink.WeixinMessage, 0, len(msgs))
	for _, msg := range msgs {
		if msg.MessageType != ilink.MessageTypeUser || msg.MessageState != ilink.MessageStateFinish {
			continue
		}
		filtered = append(filtered, msg)
	}
	if len(filtered) == 0 {
		return
	}
	if len(filtered) == 1 {
		h.HandleMessage(ctx, client, filtered[0])
		return
	}

	firstUser := filtered[0].FromUserID
	for _, msg := range filtered[1:] {
		if msg.FromUserID != firstUser {
			for _, item := range filtered {
				h.HandleMessage(ctx, client, item)
			}
			return
		}
	}
	// B10②：同批的"只含文件"消息先落盘，剩下的文字合成一轮带上正文派发，不再拆两轮。
	filtered = h.ingestBatchFiles(ctx, client, filtered)
	if len(filtered) == 1 {
		h.HandleMessage(ctx, client, filtered[0])
		return
	}
	if h.batchNeedsSequential(filtered) {
		for _, item := range filtered {
			if ctx.Err() != nil {
				return
			}
			h.HandleMessage(ctx, client, item)
		}
		return
	}

	h.handleMergedMessages(ctx, client, filtered)
}

func (h *Handler) batchNeedsSequential(msgs []ilink.WeixinMessage) bool {
	for _, msg := range msgs {
		if findQuoteItem(msg) != nil || extractVideo(msg) != nil || extractFile(msg) != nil {
			return true
		}
		text := strings.TrimSpace(extractText(msg))
		if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "@") {
			return true
		}
		if text == "" {
			text = strings.TrimSpace(extractVoiceText(msg))
		}
		if _, ok := parseReminderRequest(text); ok {
			return true
		}
		if _, ok := detectSearchRequest(text); ok {
			return true
		}
		if _, ok := detectImageRequest(textWithoutSize(text)); ok {
			return true
		}
		if _, ok := detectVideoRequest(textWithoutSize(text)); ok {
			return true
		}
		for _, item := range msg.ItemList {
			if item.Type == ilink.ItemTypeVoice && (item.VoiceItem == nil || strings.TrimSpace(item.VoiceItem.Text) == "") {
				return true
			}
		}
	}
	return false
}

func (h *Handler) handleMergedMessages(ctx context.Context, client *ilink.Client, msgs []ilink.WeixinMessage) {
	if !h.isAllowed(msgs[0].FromUserID) {
		log.Printf("[handler] ignored merged messages from unlisted user %s", msgs[0].FromUserID)
		return
	}
	// A setup draft consumes messages one by one. Only the messages that belong
	// to the draft are dispatched here; the rest must continue through the
	// normal merge path instead of being marked seen and dropped.
	var remaining []ilink.WeixinMessage
	for i, msg := range msgs {
		if active, _ := h.setupDraftState(h.dataUser(msg.FromUserID)); active {
			h.HandleMessage(ctx, client, msg)
			continue
		}
		remaining = append(remaining, msgs[i:]...)
		break
	}
	if len(remaining) == 0 {
		return
	}
	msgs = remaining

	clientID := NewClientID()
	anchor := msgs[len(msgs)-1]
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ContextToken != "" {
			anchor.ContextToken = msgs[i].ContextToken
			break
		}
	}
	if anchor.ContextToken != "" {
		h.contextTokens.Store(anchor.FromUserID, anchor.ContextToken)
		if err := ilink.SaveContextToken(client.BotID(), anchor.FromUserID, anchor.ContextToken); err != nil {
			log.Printf("[handler] failed to save context token for %s: %v", anchor.FromUserID, err)
		}
	}

	var textParts []string
	var attachments []agent.Attachment
	droppedImages := false
	for _, msg := range msgs {
		text := extractText(msg)
		if text == "" {
			text = extractVoiceText(msg)
		}
		if strings.TrimSpace(text) != "" {
			textParts = append(textParts, strings.TrimSpace(text))
			rememberQuoteMessage(client.BotID(), msg.FromUserID, "inbound", text, quoteIDsForMessage(msg)...)
		}
	}
	mergedText := strings.Join(textParts, "\n\n")
	if !h.setupSecretPending(h.dataUser(anchor.FromUserID)) {
		if err := h.recordDNDBoundary(h.dataUser(anchor.FromUserID), mergedText); err != nil {
			_ = SendTextReply(ctx, client, anchor.FromUserID, proactiveBoundaryPersistenceNotice, anchor.ContextToken, clientID)
			return
		}
	}
	safego.SafeGo("handler:handleMergedMessages:FlushPendingNotifications", func() { FlushPendingNotifications(ctx, client, anchor.FromUserID, anchor.ContextToken) })
	for _, msg := range msgs {
		for _, img := range extractImages(msg) {
			attachment, err := h.saveInboundImage(ctx, msg, img, h.mediaSaveDir())
			if err != nil {
				log.Printf("[handler] failed to save merged image from %s: %v", msg.FromUserID, err)
				h.sendFailureNotice(ctx, client, anchor, imageSaveFailedNotice, clientID)
				droppedImages = true
				continue
			}
			attachments = append(attachments, attachment)
			rememberInboundMedia(client.BotID(), msg, attachment.Path, attachment.MIMEType, attachment.Name)
		}
	}

	if mergedText == "" {
		if len(attachments) == 0 {
			// 图和字都没落地：回执已经发过，不再凭空造一轮问答。
			return
		}
		mergedText = "请分析我发来的图片。"
	} else if len(attachments) == 0 && droppedImages {
		// P1-62：同批文字照旧派发，但要说明手里没有图。
		mergedText += "\n\n（这批消息里的图片我一张都没收到，只拿到文字。不要猜测图片内容。）"
	}
	log.Printf("[handler] merged %d messages from %s: %q (%d image(s))", len(msgs), anchor.FromUserID, truncate(mergedText, 120), len(attachments))

	safego.SafeGo("handler:handleMergedMessages", func() {
		if err := SendTypingState(ctx, client, anchor.FromUserID, anchor.ContextToken); err != nil {
			log.Printf("[handler] failed to send typing state: %v", err)
		}
	})

	h.mu.RLock()
	defaultName := h.defaultName
	h.mu.RUnlock()

	var reply string
	var taskID string
	if ag := h.getDefaultAgent(); ag != nil {
		var err error
		reply, err, taskID = h.chatWithAgentAttachments(ctx, ag, client, anchor, mergedText, attachments)
		if err != nil {
			if canceledReply(err) {
				log.Printf("[handler] merged turn canceled for %s", anchor.FromUserID)
				return
			}
			if handled, notice := h.agentErrorReply(ctx, client, anchor, agentErrorPointMergedBatch, err); handled {
				return
			} else {
				reply = notice
			}
		}
	} else if len(attachments) > 0 {
		reply = "图片收到了，但我这会儿还没完全启动好，等我缓过来你再发一次？"
	} else {
		log.Printf("[handler] agent not ready for merged batch from %s", anchor.FromUserID)
		reply = "我这会儿还没完全启动好，稍等一下再发一次？"
	}

	h.deliverChatTaskResult(ctx, client, anchor, defaultName, reply, clientID, taskID)
}

// sendToDefaultAgent sends the message to the default agent and replies.
func (h *Handler) sendToDefaultAgent(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text, clientID string) {
	safego.SafeGo("handler:sendToDefaultAgent", func() {
		if typingErr := SendTypingState(ctx, client, msg.FromUserID, msg.ContextToken); typingErr != nil {
			log.Printf("[handler] failed to send typing state: %v", typingErr)
		}
	})

	h.mu.RLock()
	defaultName := h.defaultName
	h.mu.RUnlock()

	ag := h.getDefaultAgent()
	var reply string
	var taskID string
	if ag != nil {
		var err error
		reply, err, taskID = h.chatWithAgent(ctx, ag, client, msg, text)
		if err != nil {
			if canceledReply(err) {
				log.Printf("[handler] turn canceled for %s", msg.FromUserID)
				return
			}
			if handled, notice := h.agentErrorReply(ctx, client, msg, agentErrorPointDefaultAgent, err); handled {
				return
			} else {
				reply = notice
			}
		}
	} else {
		log.Printf("[handler] agent not ready for %s", msg.FromUserID)
		reply = "我这会儿还没完全启动好，稍等一下再发一次？"
	}

	h.deliverChatTaskResult(ctx, client, msg, defaultName, reply, clientID, taskID)
}

// sendToNamedAgent sends the message to a specific agent and replies.
func (h *Handler) sendToNamedAgent(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, name, message, clientID string) {
	ag, agErr := h.getAgent(ctx, name)
	if agErr != nil {
		log.Printf("[handler] agent %q not available: %v", name, agErr)
		reply := fmt.Sprintf("助手 %q 暂不可用：%v", name, agErr)
		SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID)
		return
	}

	reply, err, taskID := h.chatWithAgent(ctx, ag, client, msg, message)
	if err != nil {
		if canceledReply(err) {
			log.Printf("[handler] turn canceled for %s (agent %s)", msg.FromUserID, name)
			return
		}
		if handled, notice := h.agentErrorReply(ctx, client, msg, agentErrorPointNamedAgent, err); handled {
			return
		} else {
			reply = notice
		}
	}
	h.deliverChatTaskResult(ctx, client, msg, name, reply, clientID, taskID)
}

// broadcastToAgents sends the message to multiple agents in parallel.
// Each reply is sent as a separate message with the agent name prefix.
func (h *Handler) broadcastToAgents(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, names []string, message string) {
	type result struct {
		name     string
		reply    string
		taskID   string
		canceled bool
		// silent：这一路已按「模型暂时不可用」静默 + 入待发队列，不发任何文本。
		silent bool
	}

	ch := make(chan result, len(names))

	for _, name := range names {
		safego.Run1("handler:broadcastToAgents", name, func(n string) {
			delivered := false
			emit := func(res result) {
				delivered = true
				ch <- res
			}
			// 批 B3-b：panic 被吞后这一路仍必须**交一条结果**，否则外层
			// `for range names { r := <-ch }` 永远等不到（旧形状＝整进程崩，吵闹但可见）。
			// 交 silent：本回合不为该路补发任何文本，丢失一事由 [panic-guard] 那行记录。
			defer func() {
				if delivered {
					return
				}
				rec := recover()
				ch <- result{name: n, silent: true}
				if rec != nil {
					panic(rec)
				}
			}()
			ag, err := h.getAgent(ctx, n)
			if err != nil {
				if handled, notice := h.agentErrorReply(ctx, client, msg, agentErrorPointBroadcastLookup, err); handled {
					emit(result{name: n, silent: true})
					return
				} else {
					emit(result{name: n, reply: notice})
					return
				}
			}
			reply, err, taskID := h.chatWithAgent(ctx, ag, client, msg, message)
			if err != nil {
				if canceledReply(err) {
					emit(result{name: n, canceled: true})
					return
				}
				if handled, notice := h.agentErrorReply(ctx, client, msg, agentErrorPointBroadcastChat, err); handled {
					emit(result{name: n, silent: true})
					return
				} else {
					emit(result{name: n, reply: notice})
					return
				}
			}
			emit(result{name: n, reply: reply, taskID: taskID})
		})
	}

	// Send replies as they arrive
	for range names {
		r := <-ch
		if r.canceled || r.silent {
			continue
		}
		reply := fmt.Sprintf("[%s] %s", r.name, r.reply)
		clientID := NewClientID()
		h.deliverChatTaskResult(ctx, client, msg, r.name, reply, clientID, r.taskID)
	}
}

// sendReplyWithMedia sends a text reply and any extracted image URLs.
func (h *Handler) sendReplyWithMedia(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, agentName, reply, clientID string) error {
	imageURLs := ExtractImageURLs(reply)
	attachmentPaths := extractLocalAttachmentPaths(reply)
	fallbackUsed := false
	if strings.TrimSpace(reply) == "" && len(imageURLs) == 0 && len(attachmentPaths) == 0 {
		reply = h.emptyReplyFallback(ctx, client, msg)
		fallbackUsed = true
	}
	allowedRoots := h.allowedAttachmentRoots(agentName, h.dataUser(msg.FromUserID))
	var sendErr error

	var sentPaths []string
	var failedPaths []string
	for _, attachmentPath := range attachmentPaths {
		if !isAllowedAttachmentPath(attachmentPath, allowedRoots) {
			log.Printf("[handler] rejected attachment outside allowed roots for agent %q: %s", agentName, attachmentPath)
			failedPaths = append(failedPaths, attachmentPath)
			continue
		}
		if err := SendMediaFromPathWithin(ctx, client, msg.FromUserID, attachmentPath, allowedRoots, msg.ContextToken); err != nil {
			log.Printf("[handler] failed to send attachment to %s: %v", msg.FromUserID, err)
			failedPaths = append(failedPaths, attachmentPath)
			if sendErr == nil {
				sendErr = err
			}
			continue
		}
		h.countOutbound(outboundMediaKind(attachmentPath))
		sentPaths = append(sentPaths, attachmentPath)
	}

	if !errorNoticesEnabled.Load() {
		failedPaths = nil
	}
	reply = rewriteReplyWithAttachmentResults(reply, sentPaths, failedPaths)

	textSent := false
	if strings.TrimSpace(reply) != "" {
		if err := SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID); err != nil {
			log.Printf("[handler] failed to send reply to %s: %v", msg.FromUserID, err)
			if sendErr == nil {
				sendErr = err
			}
		} else {
			h.countOutbound("text")
			textSent = true
		}
	}
	if fallbackUsed && !textSent {
		h.enqueueRetryOnSendFailure(client.BotID(), msg.FromUserID, "send_reply_with_media")
	}

	for _, imgURL := range imageURLs {
		if err := SendMediaFromURL(ctx, client, msg.FromUserID, imgURL, msg.ContextToken); err != nil {
			log.Printf("[handler] failed to send image to %s: %v", msg.FromUserID, err)
			if sendErr == nil {
				sendErr = err
			}
			continue
		}
		h.countOutbound(outboundMediaKind(imgURL))
	}
	return sendErr
}

// outboundMediaKind 按扩展名区分图/视频；扩展名不可靠时归到 image（图占多数）。
func outboundMediaKind(pathOrURL string) string {
	lower := strings.ToLower(pathOrURL)
	for _, ext := range []string{".mp4", ".mov", ".webm", ".m4v", ".avi"} {
		if strings.Contains(lower, ext) {
			return "video"
		}
	}
	return "image"
}

func (h *Handler) allowedAttachmentRoots(agentName, userID string) []string {
	var roots []string
	roots = append(roots, h.mediaSaveDirForUser(userID))
	if h.artifacts != nil {
		roots = append(roots, h.artifacts.allowedRoots(userID)...)
	}
	if h.saveDir != "" {
		roots = append(roots, h.saveDir)
	}

	h.mu.RLock()
	agentDir := h.agentWorkDirs[agentName]
	h.mu.RUnlock()

	if agentDir != "" {
		roots = append(roots, agentDir)
	}

	return roots
}

func (h *Handler) finalizeAgentReply(ag agent.Agent, userID, reply string, hadBefore bool, stagedBefore time.Time) (string, []string, agent.ToolExecutionReport) {
	var toolReport agent.ToolExecutionReport
	if reporter, ok := ag.(interface {
		TakeToolReport(string) (agent.ToolExecutionReport, bool)
	}); ok {
		if report, found := reporter.TakeToolReport(userID); found {
			toolReport = report
			if filled := agent.EnsureOpsHeadings(reply, report); filled != reply {
				original := reply
				reply = filled
				if replacer, ok := ag.(interface {
					ReplaceReply(string, string, string) bool
				}); ok {
					replacer.ReplaceReply(userID, original, reply)
				} else if replacer, ok := ag.(interface{ ReplaceLastReply(string, string) }); ok {
					replacer.ReplaceLastReply(userID, reply)
				}
			}
			if checked, valid := agent.ValidateToolReply(reply, report); !valid {
				log.Printf("[shell] rejected unverified command output for %s (requested=%d executed=%d staged=%d blocked=%d failed=%d)", userID, report.Requested, report.Executed, report.Staged, report.Blocked, report.Failed)
				original := reply
				reply = checked
				if replacer, ok := ag.(interface {
					ReplaceReply(string, string, string) bool
				}); ok {
					replacer.ReplaceReply(userID, original, reply)
				} else if replacer, ok := ag.(interface{ ReplaceLastReply(string, string) }); ok {
					replacer.ReplaceLastReply(userID, reply)
				}
			}
			if checked, valid := agent.ValidateTestReply(reply, report); !valid {
				log.Printf("[shell] rejected unverified test output for %s", userID)
				original := reply
				reply = checked
				if replacer, ok := ag.(interface {
					ReplaceReply(string, string, string) bool
				}); ok {
					replacer.ReplaceReply(userID, original, reply)
				} else if replacer, ok := ag.(interface{ ReplaceLastReply(string, string) }); ok {
					replacer.ReplaceLastReply(userID, reply)
				}
			}
		}
	}

	var officePaths []string
	if producer, ok := ag.(interface{ TakeOfficeArtifacts(string) []string }); ok {
		officePaths = producer.TakeOfficeArtifacts(userID)
	}
	if commands, stagedAt, ok := agent.PeekShellPendingCommands(userID); ok && (!hadBefore || stagedAt.After(stagedBefore)) {
		log.Printf("[shell] model reply replaced: %d command(s) await confirmation for %s", len(commands), userID)
		original := reply
		reply = buildShellConfirmationPrompt(commands)
		if replacer, ok := ag.(interface {
			ReplaceReply(string, string, string) bool
		}); ok {
			replacer.ReplaceReply(userID, original, reply)
		} else if replacer, ok := ag.(interface{ ReplaceLastReply(string, string) }); ok {
			replacer.ReplaceLastReply(userID, reply)
		}
	}
	for _, path := range officePaths {
		if strings.TrimSpace(path) != "" {
			h.registerArtifact(userID, path, "office")
			reply = strings.ReplaceAll(reply, "[[office-file:"+path+"]]", "")
			reply += "\n" + path
		}
	}
	return reply, officePaths, toolReport
}

// chatWithAgent sends a message to an agent and returns the reply, with logging.
// stripInnerMonologue 无条件剥离模型输出里的内心戏标签，只把用户可见正文留下。
// 抽成方法是为了能直接做行为断言：OXYZ 关闭时也必须剥（批5b §4.3 判定的泄露面）。
func (h *Handler) stripInnerMonologue(userID, reply string, oxyzThought bool) string {
	if strings.TrimSpace(reply) == "" {
		return reply
	}
	clean, thought, stripped := modelOutboundText(reply)
	if !stripped {
		return clean
	}
	if clean == "" {
		// 标签在、但剥不出任何正文：走 OXYZ 角色化兜底，绝不把独白原样发出去。
		log.Printf("[oxyz] thought parse failed for %s: no visible reply (oxyzThought=%v)", userID, oxyzThought)
		return h.oxyzFallbackReply(userID)
	}
	if thought != "" && h.usage != nil {
		_ = h.usage.AppendInnerMonologue(h.AccountID(), userID, thought)
	}
	return clean
}

func (h *Handler) chatWithAgent(ctx context.Context, ag agent.Agent, client *ilink.Client, msg ilink.WeixinMessage, message string) (string, error, string) {
	return h.chatWithAgentAttachments(ctx, ag, client, msg, message, nil)
}

func (h *Handler) chatWithAgentAttachments(ctx context.Context, ag agent.Agent, client *ilink.Client, msg ilink.WeixinMessage, message string, attachments []agent.Attachment) (reply string, err error, taskID string) {
	info := ag.Info()
	userID := h.dataUser(msg.FromUserID)
	rawUserMessage := message
	var sessionID string
	var oxyzThought bool
	var toolReport agent.ToolExecutionReport
	defer func() {
		h.recordChatUsage(userID, info, rawUserMessage, reply, toolReport, err)
	}()
	taskCtx, finish, taskID := h.beginTaskWithKind(ctx, userID, "chat", "AI 回复", encodeTaskPayload(map[string]any{"message": rawUserMessage}), len(attachments) == 0, func(stopCtx context.Context) {
		if canceller, ok := ag.(agent.TurnCanceler); ok {
			if cancelErr := canceller.CancelTurn(stopCtx, userID); cancelErr != nil {
				log.Printf("[stop] cancel agent turn for %s: %v", userID, cancelErr)
			}
		}
	})
	taskCtx = agent.WithQuotaUserID(taskCtx, userID)
	defer func() {
		status := taskStatusSucceeded
		if errors.Is(err, context.Canceled) {
			status = taskStatusCanceled
		} else if err != nil {
			status = taskStatusFailed
		}
		finish(status, err)
	}()

	if info := timeInfoFrom(ctx); info != "" {
		message = info + "\n\n" + message
	}
	if len(attachments) == 0 && !strings.HasPrefix(strings.TrimSpace(message), "/") {
		message = h.attachPendingIncomingFile(userID, info.Type, message)
	}
	log.Printf("[handler] dispatching to agent (%s) for %s", info, userID)

	// A staged command must never be narrated as if it ran. If this turn staged
	// one, show the fixed confirmation prompt instead of the model's reply.
	_, stagedBefore, hadBefore := agent.PeekShellPending(userID)

	prefetchedEvidence := false
	start := time.Now()
	if len(attachments) == 0 {
		if reply, handled, err := h.handleHermesNativeCommand(taskCtx, ag, userID, message); handled {
			elapsed := time.Since(start)
			if taskCtx.Err() != nil {
				return "", context.Canceled, taskID
			}
			if err != nil {
				log.Printf("[handler] hermes native command error (%s, elapsed=%s): %v", info, elapsed, err)
				return "", err, taskID
			}
			log.Printf("[handler] hermes native command reply (%s, elapsed=%s): %q", info, elapsed, truncate(reply, 100))
			return reply, nil, taskID
		}
	}

	if strings.TrimSpace(message) != "" && !strings.HasPrefix(strings.TrimSpace(message), "/") {
		sessionID = h.prepareChatSession(userID, ag, rawUserMessage)
		h.maybeLearnFromMessage(userID, rawUserMessage, ag)
		if mem, memIDs := h.memoryPromptFor(userID, rawUserMessage); mem != "" {
			message = mem + "\n\n" + message
			if h.memoryStore != nil {
				h.memoryStore.MarkHit(userID, memIDs)
			}
			log.Printf("[memory] injected saved notes for %s (%d entries)", userID, len(memIDs))
		}
		if len(attachments) == 0 && len([]rune(strings.TrimSpace(rawUserMessage))) <= 30 {
			chatter, _ := ag.(memoryCleanChatter)
			if excerpt := h.prefetchArchive(taskCtx, userID, rawUserMessage, chatter); excerpt != "" {
				message = excerpt + "\n\n" + message
				prefetchedEvidence = true
			}
		}
		if h.relation != nil {
			hint := h.relation.ToneHint(h.AccountID(), userID)
			if persona, ok := ag.(interface{ HasCustomPersona() bool }); ok && persona.HasCustomPersona() {
				hint = h.relation.MoodHint(h.AccountID(), userID)
			}
			if hint != "" {
				message = hint + "\n\n" + message
			}
		}
		if web := h.autoSearchPrompt(taskCtx, userID, rawUserMessage, ag); web != "" {
			message = web + "\n\n" + message
		}
		if quotePrompt, quoteAttachments := h.quoteContextForMessage(taskCtx, client, msg); quotePrompt != "" {
			message = quotePrompt + "\n\n" + message
			attachments = append(attachments, quoteAttachments...)
			log.Printf("[quote] injected quoted context for %s (%d chars, %d attachment(s))", userID, len(quotePrompt), len(quoteAttachments))
		}
		if settings := h.oxyzSettings(); settings.Enabled && len(attachments) == 0 {
			h.ensureOriginFromPersona(userID)
			if h.usage != nil {
				advanceZEventLifecycle(h.usage, h.AccountID(), userID, time.Now().In(h.timeLocation()))
			}
			// 把本轮预算档位带进实发 dump（同一判据只算一次，快照封顶与 dump 字段必须同源）。
			budgetClass := snapshotClassForMessage(rawUserMessage)
			taskCtx = agent.WithBudgetClass(taskCtx, budgetClass)
			effect := chainTurnEffect{}
			if settings.ChainSignal {
				if chatter, ok := ag.(agent.CleanChatter); ok {
					effect = h.applyChainSignal(taskCtx, userID, rawUserMessage, chatter)
				}
			}
			snapshot, snapStats := h.oxyzSnapshotWithEffect(userID, rawUserMessage, effect, budgetClass)
			kept, fetched, historyCap, maxHistory, historyOK := snapshotHistoryStats(ag, userID)
			// 带附件那一轮（len(attachments)>0）不进本分支、不打读数行——已知结构性缺口。
			log.Printf("%s", snapshotReadoutLine(h.AccountID(), userID, budgetClass, kept, fetched, historyCap, maxHistory, snapStats, snapshotWired(historyOK, snapStats)))
			if snapshot != "" {
				message = snapshot + "\n\n" + message
			}
			if settings.Thought {
				oxyzThought = true
				message = oxyzThoughtInstruction + "\n\n" + message
			}
		}
		// P1-63：没挂 server_shell 的实例不该被要求"本轮必须实际调用"，那是
		// 一道结构上完不成的指令。
		if len(attachments) == 0 && isLocalOpsStatusQuery(rawUserMessage) && agentHasShellTool(ag) {
			message += localOpsToolHint
		}
	}

	if len(attachments) > 0 {
		// Multimodal agents receive image bytes but not always a usable path;
		// appending paths lets the model resend a file on request.
		message = agent.MessageWithAttachmentFallback(message, attachments)
	}
	if attachmentProgressAgent, ok := ag.(agent.AttachmentProgressChatAgent); ok {
		reply, err = attachmentProgressAgent.ChatWithAttachmentsAndProgress(taskCtx, userID, message, attachments, h.toolProgressForwarder(ctx, client, msg))
	} else if attachmentAgent, ok := ag.(agent.AttachmentChatAgent); ok {
		reply, err = attachmentAgent.ChatWithAttachments(taskCtx, userID, message, attachments)
	} else if progressAgent, ok := ag.(agent.ProgressChatAgent); ok {
		reply, err = progressAgent.ChatWithProgress(taskCtx, userID, message, h.toolProgressForwarder(ctx, client, msg))
	} else {
		reply, err = ag.Chat(taskCtx, userID, message)
	}
	elapsed := time.Since(start)

	if taskCtx.Err() != nil {
		log.Printf("[handler] agent turn canceled (%s, elapsed=%s)", info, elapsed)
		return "", context.Canceled, taskID
	}
	if err != nil {
		log.Printf("[handler] agent error (%s, elapsed=%s): %v", info, elapsed, err)
		var fallbackErr *agent.FallbackRequiredError
		if errors.As(err, &fallbackErr) {
			_ = SendTextReply(ctx, client, msg.FromUserID, buildFallbackPrompt(fallbackErr), msg.ContextToken, NewClientID())
			return "", nil, taskID
		}
		return "", err, taskID
	}

	// 内心戏剥离：无条件执行（不再依赖 OXYZ 开关，也不再跳过带附件的轮次）。
	// 模型在 OXYZ 关闭或带图轮同样可能自发输出标签，漏剥就是泄露。
	reply = h.stripInnerMonologue(userID, reply, oxyzThought)

	reply, _, toolReport = h.finalizeAgentReply(ag, userID, reply, hadBefore, stagedBefore)
	if len(attachments) > 0 {
		inboundPaths := make([]string, 0, len(attachments))
		for _, attachment := range attachments {
			inboundPaths = append(inboundPaths, attachment.Path)
		}
		reply = stripAttachmentPathLines(reply, inboundPaths)
	}

	if h.EvidenceGateEnabled() && !prefetchedEvidence && isRecallQuery(rawUserMessage) && toolReport.ForTool("recall_chat").Requested == 0 && hasConcreteDetail(reply) {
		original := reply
		recallText := ""
		if h.usage != nil {
			if text, recallErr := h.RecallChat(ctx, userID, rawUserMessage, 3650, 8); recallErr == nil {
				recallText = text
			}
		}
		safego.SafeGo("handler:chatWithAgentAttachments", func() {
			if typingErr := SendTypingState(ctx, client, msg.FromUserID, msg.ContextToken); typingErr != nil {
				log.Printf("[evidence] typing hint failed: %v", typingErr)
			}
		})
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		rewritten := false
		if rewriter, ok := ag.(interface {
			RewriteWithRecall(context.Context, string, string, string, string) (string, error)
		}); ok {
			regenerated, rewriteErr := rewriter.RewriteWithRecall(rctx, userID, rawUserMessage, original, recallText)
			if rewriteErr != nil {
				log.Printf("[evidence] rewrite failed for %s: %v", userID, rewriteErr)
			} else if strings.TrimSpace(regenerated) != "" {
				reply = regenerated
				rewritten = true
			}
		}
		cancel()
		if !rewritten {
			reply = evidenceForgottenLine()
		}
		log.Printf("[evidence] intercepted recall reply for %s (rewritten=%v, evidence=%d chars)", userID, rewritten, len(recallText))
	}
	if _, ok := ag.(shellToolReporter); ok && len(attachments) == 0 && isLocalOpsStatusQuery(rawUserMessage) &&
		toolReport.ForTool("server_shell").Requested == 0 {
		if !agentHasShellTool(ag) {
			// P1-63：这个实例压根没有 server_shell，重跑一次 90 秒也拿不到真实输出。
			log.Printf("[ops] fabricated reply blocked for %s (no shell tool on this agent, rerun skipped)", userID)
			reply = localOpsNoShellReply
		} else if fixed, rerunOK := h.rerunLocalOps(taskCtx, ag, userID, rawUserMessage); rerunOK {
			log.Printf("[ops] fabricated reply rerun with real shell output for %s", userID)
			reply = fixed
		} else {
			log.Printf("[ops] fabricated reply blocked for %s", userID)
			reply = localOpsRerunFailedReply
		}
	}
	if checked, replaced := h.oxyzCheckReply(userID, rawUserMessage, reply); replaced {
		reply = checked
	}
	h.oxyzRememberTurn(userID, rawUserMessage, reply)
	if h.usage != nil && h.ArchiveEnabled() && strings.TrimSpace(reply) != "" {
		h.usage.AsyncAppendArchive(h.AccountID(), userID, "assistant", reply, "", time.Now())
	}
	if h.relation != nil {
		h.relation.Observe(h.AccountID(), userID, rawUserMessage, strings.TrimSpace(reply) != "")
	}
	h.recordChatSessionTurn(userID, sessionID, rawUserMessage, reply)
	log.Printf("[handler] agent replied (%s, elapsed=%s): %q", info, elapsed, truncate(reply, 100))
	return reply, nil, taskID
}

func (h *Handler) sendBridgeText(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text, clientID string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if err := SendTextReply(ctx, client, msg.FromUserID, text, msg.ContextToken, clientID); err != nil {
		log.Printf("[handler] failed to send reply to %s: %v", msg.FromUserID, err)
	}
}

func (h *Handler) toolProgressForwarder(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage) func(agent.ToolProgressEvent) {
	return func(evt agent.ToolProgressEvent) {
		toolName := strings.TrimSpace(evt.ToolName)
		if toolName == "" {
			toolName = "tool"
		}

		clientID := NewClientID()
		var err error
		switch evt.Phase {
		case "start":
			err = SendToolCallStart(ctx, client, msg.FromUserID, toolName, evt.ToolCallID, msg.ContextToken, clientID)
		case "end":
			err = SendToolCallResult(ctx, client, msg.FromUserID, toolName, evt.ToolCallID, evt.Status, msg.ContextToken, clientID)
		}
		if err != nil {
			log.Printf("[handler] failed to send tool progress item: %v", err)
		}
	}
}

func (h *Handler) handleHermesNativeCommand(ctx context.Context, ag agent.Agent, userID, message string) (string, bool, error) {
	if !isHermesAgent(ag) {
		return "", false, nil
	}

	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "/") {
		return "", false, nil
	}

	switch trimmed {
	case "/help":
		return buildHermesHelpText(), true, nil
	case "/skills":
		return buildHermesSkillsHelpText(), true, nil
	case "/new", "/clear":
		sessionID, err := ag.ResetSession(ctx, userID)
		if err != nil {
			return "", true, fmt.Errorf("重置 Hermes 会话失败：%w", err)
		}
		if sessionID != "" {
			return fmt.Sprintf("已创建新的 Hermes 会话\n%s", sessionID), true, nil
		}
		return "已创建新的 Hermes 会话", true, nil
	case "/info":
		reply, err := runHermesCLI(ctx, ag.Info().Command, "status")
		return reply, true, err
	case "/version":
		reply, err := runHermesCLI(ctx, ag.Info().Command, "version")
		return reply, true, err
	}

	if strings.HasPrefix(trimmed, "/skills ") {
		args := append([]string{"skills"}, strings.Fields(strings.TrimSpace(strings.TrimPrefix(trimmed, "/skills")))...)
		reply, err := runHermesCLI(ctx, ag.Info().Command, args...)
		return reply, true, err
	}

	return "", false, nil
}

func isHermesAgent(ag agent.Agent) bool {
	info := ag.Info()
	command := strings.ToLower(filepath.Base(info.Command))
	name := strings.ToLower(strings.TrimSpace(info.Name))
	return command == "hermes" || name == "hermes"
}

func runHermesCLI(ctx context.Context, command string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "TERM=dumb", "CLICOLOR=0")
	output, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if err != nil {
		if text != "" {
			return text, nil
		}
		return "", err
	}
	if text == "" {
		return "（没有输出）", nil
	}
	return text, nil
}

// switchDefault switches the default agent. Starts it on demand if needed.
// The change is persisted to config file.
func (h *Handler) switchDefault(ctx context.Context, name string) string {
	ag, err := h.getAgent(ctx, name)
	if err != nil {
		log.Printf("[handler] failed to switch default to %q: %v", name, err)
		return fmt.Sprintf("切换失败（%q）：%v", name, err)
	}

	h.mu.Lock()
	old := h.defaultName
	h.defaultName = name
	h.agents[name] = ag
	h.mu.Unlock()

	// P1-67（B11）：换助手＝换了一个内存态历史为空的实例，"已恢复"标记必须跟着清，
	// 否则下一回合 prepareChatSession 早退、新助手永远等不到 RestoreHistory。
	// 现网 12-09 19:13:50 `/agent gm` 后同一会话 fetched 由 22 塌成 0（库里仍有 26 行）。
	// P1-70 起标记本身带实例维度（sessions.go:49），新实例天然不会命中旧标记；这里的
	// 清空保留作第二道闸：被换掉的旧实例已经不再持有那份内存，它的标记没有资格留着。
	h.clearSessionRestored()

	// Persist to config file
	if h.saveDefault != nil {
		if err := h.saveDefault(name); err != nil {
			log.Printf("[handler] failed to save default agent to config: %v", err)
		} else {
			log.Printf("[handler] saved default agent %q to config", name)
		}
	}

	info := ag.Info()
	log.Printf("[handler] switched default agent: %s -> %s (%s)", old, name, info)
	return fmt.Sprintf("已切换到助手 %s", name)
}

// resetDefaultSession resets the session for the given userID on the default agent.
func (h *Handler) resetDefaultSession(ctx context.Context, userID string) string {
	ag := h.getDefaultAgent()
	if ag == nil {
		return "当前没有正在运行的助手。"
	}
	h.pendingFiles.Delete(userID)
	name := ag.Info().Name
	sessionID, err := ag.ResetSession(ctx, userID)
	if err != nil {
		log.Printf("[handler] reset session failed for %s: %v", userID, err)
		return fmt.Sprintf("重置会话失败：%v", err)
	}
	if sessionID != "" {
		return fmt.Sprintf("已创建新的%s会话\n%s", name, sessionID)
	}
	return fmt.Sprintf("已创建新的%s会话", name)
}

// handleCwd handles the /cwd command. It updates the working directory for all running agents.
func (h *Handler) handleCwd(ctx context.Context, userID string, trimmed string) string {
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/cd"))
	if arg == "" || isReadOnlyIntent(arg) {
		// No path (or an explicit read-only word) — show current cwd of default agent
		ag := h.getDefaultAgent()
		if ag == nil {
			return "当前没有正在运行的助手。"
		}
		info := ag.Info()
		return fmt.Sprintf("工作目录：请在助手配置中查看\n助手：%s", info.Name)
	}

	// Expand ~ to home directory
	if arg == "~" {
		home, err := os.UserHomeDir()
		if err == nil {
			arg = home
		}
	} else if strings.HasPrefix(arg, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			arg = filepath.Join(home, arg[2:])
		}
	}

	// Resolve to absolute path
	absPath, err := filepath.Abs(arg)
	if err != nil {
		return fmt.Sprintf("路径无效：%v", err)
	}

	// Verify directory exists
	info, err := os.Stat(absPath)
	if err != nil {
		return fmt.Sprintf("路径不存在：%s", absPath)
	}
	if !info.IsDir() {
		return fmt.Sprintf("这不是一个目录：%s", absPath)
	}

	// Update cwd on all running agents
	h.mu.RLock()
	agents := make(map[string]agent.Agent, len(h.agents))
	for name, ag := range h.agents {
		agents[name] = ag
	}
	h.mu.RUnlock()

	for name, ag := range agents {
		ag.SetCwd(absPath)
		log.Printf("[handler] updated cwd for agent %s: %s", name, absPath)
		if userID == "" {
			continue
		}
		resetCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if _, err := ag.ResetSession(resetCtx, userID); err != nil {
			log.Printf("[handler] failed to reset session after cwd update for agent %s: %v", name, err)
		}
		cancel()
	}

	h.mu.Lock()
	if h.agentWorkDirs == nil {
		h.agentWorkDirs = make(map[string]string, len(agents))
	}
	for name := range agents {
		h.agentWorkDirs[name] = absPath
	}
	h.mu.Unlock()

	return fmt.Sprintf("工作目录已切换到：%s", absPath)
}

// buildStatus returns a short status string showing the current default agent.
func (h *Handler) buildStatus() string {
	h.mu.RLock()
	defer h.mu.RUnlock()

	if h.defaultName == "" {
		return "助手：未设置（回声模式）"
	}

	ag, ok := h.agents[h.defaultName]
	if !ok {
		return fmt.Sprintf("助手：%s（尚未启动）", h.defaultName)
	}

	info := ag.Info()
	return fmt.Sprintf("助手：%s\n\n类型：%s\n\n模型：%s", h.defaultName, info.Type, info.Model)
}

func (h *Handler) buildStatusWithContext(userID string) string {
	reply := h.buildStatus()
	if h.usage != nil {
		if pending, alerts, err := h.usage.CountLifeDeadletters(h.AccountID(), userID); err == nil && (pending > 0 || alerts > 0) {
			reply += fmt.Sprintf("\n\n人生账本死信：pending=%d alert=%d", pending, alerts)
		}
	}
	ag := h.getDefaultAgent()
	if ag == nil {
		return reply
	}
	if status, ok := ag.(interface{ ContextStatus(string) string }); ok {
		return reply + "\n\n" + status.ContextStatus(userID)
	}
	return reply
}

func (h *Handler) handleAgentCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/agent"))
	if arg == "" {
		h.mu.RLock()
		defaultName := h.defaultName
		names := make([]string, 0, len(h.agents)+len(h.agentMetas))
		seen := make(map[string]bool, len(h.agents)+len(h.agentMetas))
		for name := range h.agents {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
		for _, meta := range h.agentMetas {
			if !seen[meta.Name] {
				seen[meta.Name] = true
				names = append(names, meta.Name)
			}
		}
		h.mu.RUnlock()
		sort.Strings(names)
		if len(names) == 0 {
			SendTextReply(ctx, client, msg.FromUserID, "还没有配置可用助手。", msg.ContextToken, clientID)
			return true
		}
		lines := []string{"可用助手："}
		for _, name := range names {
			mark := ""
			if name == defaultName {
				mark = "（当前）"
			}
			if hints := agentAliasHints(name); len(hints) > 0 {
				mark += "（别名：" + strings.Join(hints, "/") + "）"
			}
			lines = append(lines, name+mark)
		}
		lines = append(lines, "用法：/agent <名称> 切换；@名称 消息 定向发送")
		SendMarkdownReply(ctx, client, msg.FromUserID, modJoin(lines), msg.ContextToken, clientID)
		return true
	}
	name := strings.Fields(arg)[0]
	name = h.resolveAlias(name)
	reply := h.switchDefault(ctx, name)
	SendTextReply(ctx, client, msg.FromUserID, sanitizeUserReply(reply), msg.ContextToken, clientID)
	return true
}

// WeChat folds single newlines into one paragraph; only blank lines render as
// line breaks.
func wechatLines(text string) string {
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n\n")
}

func buildHermesHelpText() string {
	return wechatLines(`Hermes 命令帮助

/help - 查看 Hermes 命令帮助
/skills - 查看技能中心命令
/skills <子命令> - 执行技能中心子命令
/new 或 /clear - 开始新的 Hermes 会话
/info - 查看 Hermes 状态
/version - 查看 Hermes 版本
/model - Hermes 模型命令
/tools - 查看 Hermes 工具列表
/context - 查看 Hermes 上下文摘要
/reset - 重置 Hermes
/compact - 压缩 Hermes 上下文

Hermes 是当前助手时，这些命令由 Hermes 处理。`)
}

func buildHermesSkillsHelpText() string {
	return wechatLines(`Hermes 技能中心命令

browse [--source official] - 浏览全部可用技能（分页）
search <关键词> - 搜索技能
install <标识> - 安装技能（含安全扫描）
inspect <标识> - 预览技能，不安装
list [--source hub|builtin|local] - 查看已安装技能
check [名称] - 检查技能的上游更新
update [名称] - 更新技能到上游版本
audit [名称] - 重新扫描技能安全
uninstall <名称> - 卸载从技能中心安装的技能
publish <路径> --repo <仓库> - 通过 PR 发布技能到 GitHub
snapshot export|import - 导出或导入技能配置
tap list|add|remove - 管理技能来源`)
}

func extractText(msg ilink.WeixinMessage) string {
	for _, item := range msg.ItemList {
		if item.Type == ilink.ItemTypeText && item.TextItem != nil {
			return item.TextItem.Text
		}
	}
	return ""
}

func extractImages(msg ilink.WeixinMessage) []*ilink.ImageItem {
	var images []*ilink.ImageItem
	for _, item := range msg.ItemList {
		if item.Type == ilink.ItemTypeImage && item.ImageItem != nil {
			images = append(images, item.ImageItem)
		}
	}
	return images
}

func extractFile(msg ilink.WeixinMessage) *ilink.FileItem {
	for _, item := range msg.ItemList {
		if item.Type == ilink.ItemTypeFile && item.FileItem != nil {
			return item.FileItem
		}
	}
	return nil
}

func extractVoiceText(msg ilink.WeixinMessage) string {
	for _, item := range msg.ItemList {
		if item.Type == ilink.ItemTypeVoice && item.VoiceItem != nil && item.VoiceItem.Text != "" {
			return item.VoiceItem.Text
		}
	}
	return ""
}

func (h *Handler) handleImageMessage(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text string, images []*ilink.ImageItem) {
	h.pendingFiles.Delete(h.dataUser(msg.FromUserID))
	h.incomingBarrier.Store(h.dataUser(msg.FromUserID), time.Now())
	clientID := NewClientID()
	saveDir := h.mediaSaveDir()
	log.Printf("[handler] received %d image(s) from %s, saving to %s", len(images), msg.FromUserID, saveDir)

	var attachments []agent.Attachment
	for _, img := range images {
		attachment, err := h.saveInboundImage(ctx, msg, img, saveDir)
		if err != nil {
			log.Printf("[handler] failed to save inbound image from %s: %v", msg.FromUserID, err)
			h.sendFailureNotice(ctx, client, msg, imageSaveFailedNotice, clientID)
			continue
		}
		attachments = append(attachments, attachment)
		rememberInboundMedia(client.BotID(), msg, attachment.Path, attachment.MIMEType, attachment.Name)
	}

	if strings.TrimSpace(text) == "" {
		if len(attachments) == 0 {
			// 图和字都没落地：回执已经发过，不再凭空造一轮问答。
			return
		}
		text = "请分析我发来的图片。"
	} else if len(attachments) == 0 {
		// P1-62：图没接到时不丢同条消息的文字，但要告诉她手里没有图，免得她凭空描述。
		text += "\n\n（这条消息里的图片我一张都没收到，只拿到文字。不要猜测图片内容。）"
	}

	safego.SafeGo("handler:handleImageMessage", func() {
		if typingErr := SendTypingState(ctx, client, msg.FromUserID, msg.ContextToken); typingErr != nil {
			log.Printf("[handler] failed to send typing state: %v", typingErr)
		}
	})

	h.mu.RLock()
	defaultName := h.defaultName
	h.mu.RUnlock()

	ag := h.getDefaultAgent()
	var reply string
	var taskID string
	if ag != nil {
		var err error
		reply, err, taskID = h.chatWithAgentAttachments(ctx, ag, client, msg, text, attachments)
		if err != nil {
			if canceledReply(err) {
				log.Printf("[handler] media turn canceled for %s", msg.FromUserID)
				return
			}
			if handled, notice := h.agentErrorReply(ctx, client, msg, agentErrorPointImage, err); handled {
				return
			} else {
				reply = notice
			}
		}
	} else {
		reply = "图片收到了，但我这会儿还没完全启动好，等我缓过来你再发一次？"
	}

	h.deliverChatTaskResult(ctx, client, msg, defaultName, reply, clientID, taskID)
}

func chownGeneratedAccountFile(accountID int64, path string) error {
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	username := account.AccountUsername(accountID)
	if _, err := user.Lookup(username); err != nil {
		if os.Geteuid() == 0 {
			return fmt.Errorf("账号文件所属用户 %s 不存在：%w", username, err)
		}
		return nil
	}
	return chownWorkspacePath(path, username)
}

func (h *Handler) writeAccountMedia(accountID int64, path string, data []byte) error {
	write := func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
		return chownGeneratedAccountFile(accountID, path)
	}
	manager := h.StorageManager()
	if manager == nil {
		return write()
	}
	return manager.WriteWithQuota(accountID, int64(len(data))+8192, write)
}

func (h *Handler) saveInboundImage(ctx context.Context, msg ilink.WeixinMessage, img *ilink.ImageItem, saveDir string) (agent.Attachment, error) {
	var data []byte
	var err error

	if img.URL != "" {
		data, _, err = downloadFile(ctx, img.URL)
	} else {
		data, err = DownloadMediaInfo(ctx, img.Media, img.AESKey)
	}
	if err != nil {
		return agent.Attachment{}, err
	}

	ext := detectImageExt(data)
	ts := time.Now().Format("20060102-150405")
	fileName := fmt.Sprintf("%s-%s%s", ts, uuid.New().String()[:8], ext)
	filePath := filepath.Join(saveDir, fileName)

	if err := h.writeAccountMedia(h.AccountID(), filePath, data); err != nil {
		return agent.Attachment{}, err
	}

	sidecarPath := filePath + ".sidecar.md"
	sidecarContent := fmt.Sprintf("---\nid: %s\nfrom_user_id: %s\nmessage_id: %d\n---\n", uuid.New().String(), msg.FromUserID, msg.MessageID)
	if err := os.WriteFile(sidecarPath, []byte(sidecarContent), 0o644); err != nil {
		log.Printf("[handler] failed to write sidecar: %v", err)
	} else if err := chownGeneratedAccountFile(h.AccountID(), sidecarPath); err != nil {
		log.Printf("[handler] failed to assign image sidecar owner: %v", err)
	}

	mimeType := mimeTypeFromImageExt(ext)
	log.Printf("[handler] saved inbound image to %s (%d bytes)", filePath, len(data))
	return agent.Attachment{
		Path:     filePath,
		MIMEType: mimeType,
		Name:     fileName,
	}, nil
}

func extractVideo(msg ilink.WeixinMessage) *ilink.VideoItem {
	for _, item := range msg.ItemList {
		if item.Type == ilink.ItemTypeVideo && item.VideoItem != nil {
			return item.VideoItem
		}
	}
	return nil
}

// declineVideoTurn 是视频这一路拿不到时的统一收尾：屏幕上给一句失败回执，同条消息的
// 文字仍派发恰 1 轮（P1-62 的形状），并在那一轮里明说视频没收到（P1-72）。
func (h *Handler) declineVideoTurn(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text, notice, clientID string) {
	h.sendFailureNotice(ctx, client, msg, notice, clientID)
	if strings.TrimSpace(text) != "" {
		h.sendToDefaultAgent(ctx, client, msg, text+"\n\n"+videoMissingTurnNote, clientID)
	}
}

func (h *Handler) handleVideoMessage(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text string, video *ilink.VideoItem) {
	h.pendingFiles.Delete(h.dataUser(msg.FromUserID))
	h.incomingBarrier.Store(h.dataUser(msg.FromUserID), time.Now())
	clientID := NewClientID()
	saveDir := h.mediaSaveDir()
	log.Printf("[handler] received video from %s, saving to %s", msg.FromUserID, saveDir)

	if video.Media == nil || (video.Media.EncryptQueryParam == "" && video.Media.FullURL == "") {
		log.Printf("[handler] video has no media info from %s", msg.FromUserID)
		h.declineVideoTurn(ctx, client, msg, text, "视频没接到（这条缺少下载地址），画面我一点都没拿到。", clientID)
		return
	}

	data, err := DownloadMediaInfo(ctx, video.Media, "")
	if err != nil {
		log.Printf("[handler] failed to download video from %s: %v", msg.FromUserID, err)
		h.declineVideoTurn(ctx, client, msg, text, videoSaveFailedNotice, clientID)
		return
	}

	fileName := fmt.Sprintf("%s-%s.mp4", time.Now().Format("20060102-150405"), uuid.New().String()[:8])
	filePath := filepath.Join(saveDir, fileName)
	if err := h.writeAccountMedia(h.AccountID(), filePath, data); err != nil {
		log.Printf("[handler] failed to write video: %v", err)
		h.declineVideoTurn(ctx, client, msg, text, videoSaveFailedNotice, clientID)
		return
	}
	log.Printf("[handler] saved inbound video to %s (%d bytes)", filePath, len(data))
	rememberInboundMedia(client.BotID(), msg, filePath, "video/mp4", fileName)

	if strings.TrimSpace(text) == "" {
		text = "请看看这个视频，说说什么内容。"
	}

	safego.SafeGo("handler:handleVideoMessage", func() {
		if typingErr := SendTypingState(ctx, client, msg.FromUserID, msg.ContextToken); typingErr != nil {
			log.Printf("[handler] failed to send typing state: %v", typingErr)
		}
	})

	h.mu.RLock()
	defaultName := h.defaultName
	h.mu.RUnlock()

	if h.videoAnalyzer != nil {
		analysisCtx, finishAnalysis, _ := h.beginTaskWithKind(ctx, h.dataUser(msg.FromUserID), "video_analysis", "视频理解", encodeTaskPayload(map[string]any{"question": text}), false, nil)
		analysis, analyzeErr := h.videoAnalyzer.Analyze(analysisCtx, filePath, text)
		if analysisCtx.Err() != nil {
			finishAnalysis(taskStatusCanceled, analysisCtx.Err())
			return
		}
		if analyzeErr == nil {
			finishAnalysis(taskStatusSucceeded, nil)
			prompt := "以下是 Gemini 对视频的原生理解结果，已结合画面、口播、字幕和屏幕文字。请基于这些事实回答用户，不要编造未出现的内容。\n\n" + analysis + "\n\n用户问题：" + text
			var reply string
			if ag := h.getDefaultAgent(); ag != nil {
				reply, err, _ = h.chatWithAgent(ctx, ag, client, msg, prompt)
				if err != nil {
					if canceledReply(err) {
						return
					}
					if handled, notice := h.agentErrorReply(ctx, client, msg, agentErrorPointVideoNative, err); handled {
						return
					} else {
						reply = notice
					}
				}
			} else {
				reply = analysis
			}
			h.sendReplyWithMedia(ctx, client, msg, defaultName, reply, clientID)
			return
		}
		finishAnalysis(taskStatusFailed, analyzeErr)
		log.Printf("[handler] native video understanding failed for %s: %v", filePath, analyzeErr)
		text += "\n\n（Gemini 原生视频理解失败，已降级为关键帧分析，可能遗漏口播和快速剪辑内容。不要声称完整看过视频。）"
	}

	// Fallback for providers without native video input: extract keyframes.
	frameCtx, frameCancel := context.WithTimeout(ctx, videoFrameTimeout)
	frames, duration, frameTimes, frameErr := extractVideoFrames(frameCtx, filePath, videoFrameMax)
	frameCancel()
	var attachments []agent.Attachment
	if frameErr != nil {
		log.Printf("[handler] video frame extraction failed for %s: %v", filePath, frameErr)
		text += "\n\n（用户发来一段视频，但画面没能解析出来。不要猜测视频内容，请如实说没看清，并请他描述一下或截几张图发来。）"
	} else {
		attachments = frames
		defer os.RemoveAll(filepath.Dir(frames[0].Path))
		text += fmt.Sprintf("\n\n（来自视频的关键帧：视频约 %.0f 秒，以上 %d 张图片按时间顺序抽取，时间点 %s。请结合这些画面回答。）",
			duration.Seconds(), len(frames), formatFrameTimes(frameTimes))
	}
	var reply string
	var taskID string
	if ag := h.getDefaultAgent(); ag != nil {
		reply, err, taskID = h.chatWithAgentAttachments(ctx, ag, client, msg, text, attachments)
		if err != nil {
			if canceledReply(err) {
				log.Printf("[handler] media turn canceled for %s", msg.FromUserID)
				return
			}
			if handled, notice := h.agentErrorReply(ctx, client, msg, agentErrorPointVideoKeyframes, err); handled {
				return
			} else {
				reply = notice
			}
		}
	} else {
		reply = "视频收到了，但我这会儿还没完全启动好，等我缓过来你再发一次？"
	}

	h.deliverChatTaskResult(ctx, client, msg, defaultName, reply, clientID, taskID)
}

func (h *Handler) mediaSaveDir() string {
	if h.saveDir != "" {
		return h.saveDir
	}
	return DefaultAttachmentWorkspace()
}

func (h *Handler) mediaSaveDirForUser(userID string) string {
	return filepath.Join(h.mediaSaveDir(), "incoming", artifactUserDirName(userID))
}

// sanitizeIncomingFileName strips directory components and characters that are
// unsafe in file names, so a sender-controlled name cannot escape the save dir.
func sanitizeIncomingFileName(name string) string {
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	name = strings.Map(func(r rune) rune {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return '-'
		default:
			return r
		}
	}, name)
	name = strings.Trim(name, " .")
	if name == "" || name == ".." {
		return ""
	}
	return name
}

func detectImageExt(data []byte) string {
	if len(data) < 4 {
		return ".bin"
	}
	// PNG: 89 50 4E 47
	if data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47 {
		return ".png"
	}
	// JPEG: FF D8 FF
	if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return ".jpg"
	}
	// GIF: 47 49 46
	if data[0] == 0x47 && data[1] == 0x49 && data[2] == 0x46 {
		return ".gif"
	}
	// WebP: 52 49 46 46 ... 57 45 42 50
	if len(data) >= 12 && data[0] == 0x52 && data[1] == 0x49 && data[8] == 0x57 && data[9] == 0x45 {
		return ".webp"
	}
	// BMP: 42 4D
	if data[0] == 0x42 && data[1] == 0x4D {
		return ".bmp"
	}
	return ".jpg" // default to jpg for WeChat images
}

func mimeTypeFromImageExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	default:
		return "application/octet-stream"
	}
}
