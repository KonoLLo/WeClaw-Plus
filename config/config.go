package config

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/fastclaw-ai/weclaw/internal/atomicfile"
)

// Config holds the application configuration.
type Config struct {
	// ConfigVersion guards against an older binary silently rewriting (and
	// dropping) fields it does not know about.
	ConfigVersion int    `json:"config_version,omitempty"`
	DefaultAgent  string `json:"default_agent"`
	APIAddr       string `json:"api_addr,omitempty"`
	SaveDir       string `json:"save_dir,omitempty"`
	Timezone      string `json:"timezone,omitempty"` // IANA timezone for time hints and reminders
	// B4／P1-59：AllowedUsers 自此**只作启动期迁移输入**——internal/account.migrateLegacyOwner
	// 把它落成 accounts.owner_user_id（只填空列），运行时三处授权（入站白名单／vibe 主人／
	// server shell 门禁）一律读库。别在这里加"回退读 config"的兼容分支，那会把双权威源请回来。
	AllowedUsers       []string                 `json:"allowed_users,omitempty"`
	Agents             map[string]AgentConfig   `json:"agents"`
	Heartbeat          HeartbeatConfig          `json:"heartbeat,omitempty"`
	Image              ImageConfig              `json:"image,omitempty"`
	Video              VideoConfig              `json:"video,omitempty"`
	Search             SearchConfig             `json:"search,omitempty"`
	Inbound            InboundConfig            `json:"inbound,omitempty"`
	Channel            ChannelConfig            `json:"channel,omitempty"`
	ServerShell        ServerShellConfig        `json:"server_shell,omitempty"`
	Vibe               VibeConfig               `json:"vibe,omitempty"`
	Archive            ArchiveConfig            `json:"archive,omitempty"`
	Memory             MemoryConfig             `json:"memory,omitempty"`
	Reflection         ReflectionConfig         `json:"reflection,omitempty"`
	Relation           RelationConfig           `json:"relation,omitempty"`
	Office             OfficeConfig             `json:"office,omitempty"`
	Storage            StorageConfig            `json:"storage,omitempty"`
	OXYZ               OXYZConfig               `json:"oxyz,omitempty"`
	Life               LifeConfig               `json:"life,omitempty"`
	VideoUnderstanding VideoUnderstandingConfig `json:"video_understanding,omitempty"`
}

// LifeConfig controls the P0 life-base layer (schedule/body/current block).
// New features default to on; only an explicit false disables it.
type LifeConfig struct {
	Enabled          *bool `json:"enabled,omitempty"`
	Economy          *bool `json:"economy,omitempty"` // nil = on；P0 无 active job 时不会结算
	MaxScheduleBlock int   `json:"max_schedule_blocks,omitempty"`
}

// EconomyEnabled keeps the v2 economy module on unless explicitly disabled.
// P0 creates no jobs, so enabling the flag alone does not change production.
func (c LifeConfig) EconomyEnabled() bool {
	return c.Economy == nil || *c.Economy
}

// OXYZConfig controls the companion (O/X/Y/Z) state layer. It is on when
// Enabled is absent; an explicit false disables it. Sub-switches default to
// true when enabled.
type OXYZConfig struct {
	Enabled              *bool `json:"enabled,omitempty"`
	Thought              *bool `json:"thought,omitempty"`                 // <thought>/<reply> 标签
	ConsistencyCheck     *bool `json:"consistency_check,omitempty"`       // 事实一致性复验
	Retell               *bool `json:"retell,omitempty"`                  // 夜间记忆重述（Enabled 时默认开）
	Proactive            *bool `json:"proactive,omitempty"`               // 主动消息（Enabled 时默认开）
	Expand               *bool `json:"expand,omitempty"`                  // 模糊指代检索扩写（Enabled 时默认开）
	ChainSignal          *bool `json:"chain_signal,omitempty"`            // 用户文本反向联动（Enabled 时默认开）
	CrisisMode           *bool `json:"crisis_mode,omitempty"`             // 危机安抚前缀（未实现）
	LegalGuard           *bool `json:"legal_guard,omitempty"`             // 法律红线（未实现）
	SnapshotMaxRunes     int   `json:"snapshot_max_runes,omitempty"`      // 日常聊天封顶，默认 642
	SnapshotHardMaxRunes int   `json:"snapshot_hard_max_runes,omitempty"` // 写库类（门禁）封顶，默认 662；低于 soft 时抬平

	// 主动询问阈值：显式 0 是合法值（永远够格／无最小间隔），nil 才回落代码默认值。
	ProactiveAskScore      *int `json:"proactive_ask_score,omitempty"`       // 默认 3
	ProactiveMinGapMinutes *int `json:"proactive_min_gap_minutes,omitempty"` // 默认 360（6 小时）
}

// EnabledOrDefault keeps OXYZ on unless the config explicitly turns it off.
func (c OXYZConfig) EnabledOrDefault() bool {
	return c.Enabled == nil || *c.Enabled
}

// StorageConfig switches between the single-file database and the three-file
// layout (core / memory / logs). Split mode requires a completed `db-split`
// migration; see ADVANCED.md.
type StorageConfig struct {
	Split bool   `json:"split,omitempty"`
	Dir   string `json:"dir,omitempty"`
}

// CurrentConfigVersion is the version written by this build.
const CurrentConfigVersion = 1

// ServerShellConfig enables the server_shell tool: the HTTP agent may run
// shell commands on the host through function calling. Off unless enabled.
type ServerShellConfig struct {
	// Enabled 自 B4／P1-59 起只作迁移输入：启动期由 migrateEnabledSwitches 物化进
	// account_settings.shell_override（NULL 才写，值＝全局 && 身份默认），运行时的
	// 门禁是 shellGate 里的账号三态闭包，不再读这里。
	Enabled          bool        `json:"enabled,omitempty"`
	User             string      `json:"user,omitempty"`            // Unix: unprivileged identity for ordinary shell commands
	WorkDir          string      `json:"work_dir,omitempty"`        // directory used for relative paths and artifact tracking
	TimeoutSeconds   int         `json:"timeout_seconds,omitempty"` // 0 = 30s
	MaxOutputKB      int         `json:"max_output_kb,omitempty"`   // 0 = 32
	AllowPrivileged  bool        `json:"-"`                         // runtime: admin accounts only
	PrivilegeChecker func() bool `json:"-"`                         // runtime: re-check role before elevated commands
}

type VibeConfig struct {
	// Enabled 自 B4／P1-59 起只作迁移输入（物化进 account_settings.vibe_override）；
	// 装不装共享管理器由 cmd.vibeServiceEnabled 查库决定。
	// Root 只在 Windows 参与（账号根布局在 Windows 不成立），非 Windows 一律用
	// internal/account.RootParent()，见 cmd.effectiveVibeRoot。
	Enabled              bool   `json:"enabled,omitempty"`
	Sandbox              string `json:"sandbox,omitempty"` // auto|required|off, default auto
	Root                 string `json:"root,omitempty"`
	MaxSteps             int    `json:"max_steps,omitempty"`
	TimeoutMinutes       int    `json:"timeout_minutes,omitempty"`
	MaxFixRounds         int    `json:"max_fix_rounds,omitempty"`
	ArchiveMaxMB         int    `json:"archive_max_mb,omitempty"`
	AllowElevation       bool   `json:"allow_elevation,omitempty"`
	WebSearch            string `json:"web_search,omitempty"`
	MaxSearchCalls       int    `json:"max_search_calls,omitempty"`
	RetentionDays        int    `json:"retention_days,omitempty"`
	CleanupIntervalHours int    `json:"cleanup_interval_hours,omitempty"`
}

type ArchiveConfig struct {
	Enabled *bool `json:"enabled,omitempty"` // nil = on
}

type MemoryConfig struct {
	EvidenceGate *bool `json:"evidence_gate,omitempty"` // nil = on
	MaxEntries   int   `json:"max_entries,omitempty"`   // 0 = default (1000)
}

type ReflectionConfig struct {
	DailyTokenBudget int `json:"daily_token_budget,omitempty"` // 0 = 20000
}

type RelationConfig struct {
	Enabled *bool `json:"enabled,omitempty"` // nil = on
}

type OfficeConfig struct {
	Enabled        bool   `json:"enabled,omitempty"`
	MaxFileMB      int    `json:"max_file_mb,omitempty"`
	AllowXlsmWrite bool   `json:"allow_xlsm_write,omitempty"`
	AllowDocmWrite bool   `json:"allow_docm_write,omitempty"`
	VenvDir        string `json:"venv_dir,omitempty"`
	Python         string `json:"python,omitempty"`
	Worker         *bool  `json:"worker,omitempty"`
}

type VideoUnderstandingConfig struct {
	Enabled        bool    `json:"enabled,omitempty"`
	APIKey         string  `json:"api_key,omitempty"`
	Model          string  `json:"model,omitempty"`
	Endpoint       string  `json:"endpoint,omitempty"`
	FPS            float64 `json:"fps,omitempty"`
	TimeoutSeconds int     `json:"timeout_seconds,omitempty"`
}

// InboundConfig controls per-sender debounce and batch limits.
type InboundConfig struct {
	DebounceMS           int `json:"debounce_ms,omitempty"`            // 0 = 800ms
	AttachmentDebounceMS int `json:"attachment_debounce_ms,omitempty"` // 0 = 5000ms for image waiting for follow-up text
	MaxBatch             int `json:"max_batch,omitempty"`              // 0 = 8
}

// ChannelConfig holds optional iLink channel metadata and operational limits.
type ChannelConfig struct {
	BotAgent string `json:"bot_agent,omitempty"` // ASCII Name/Version, max 256 bytes
	RouteTag int64  `json:"route_tag,omitempty"` // SKRouteTag / _cradle_hostname=g<tag>
	// ErrorNotices 三态：nil/true = 出站可见失败回执（默认），只有显式 false 才静音。
	ErrorNotices  *bool               `json:"error_notices,omitempty"`
	MediaDownload MediaDownloadConfig `json:"media_download,omitempty"`
}

// MediaDownloadConfig sets inbound media transfer limits.
type MediaDownloadConfig struct {
	TimeoutMS     int `json:"timeout_ms,omitempty"`      // 0 = 120000
	IdleTimeoutMS int `json:"idle_timeout_ms,omitempty"` // 0 = 30000
}

// SearchConfig configures the switchable web-search clients. Provider is the
// startup default; a saved /se choice wins over it.
type SearchConfig struct {
	Provider    string `json:"provider,omitempty"` // "duckduckgo" (default) or "tavily"
	APIKey      string `json:"api_key,omitempty"`  // Tavily only
	BraveKey    string `json:"brave_api_key,omitempty"`
	SearXNGURL  string `json:"searxng_url,omitempty"`
	SearXNGAuth string `json:"searxng_auth,omitempty"` // optional Authorization header value
	DisableAuto *bool  `json:"disable_auto,omitempty"` // nil/true = off; only an explicit false enables auto search
	Endpoint    string `json:"endpoint,omitempty"`
	MaxResults  int    `json:"max_results,omitempty"`
}

// AutoSearchEnabled keeps auto search off unless the config explicitly opts in.
func (c SearchConfig) AutoSearchEnabled() bool {
	return c.DisableAuto != nil && !*c.DisableAuto
}

// ImageConfig configures the text-to-image generator used by /图 and the
// drawing keywords. Only free-tier models are wired in here; empty fields fall
// back to the defaults below and, for the key, to the default http agent's key.
type ImageConfig struct {
	Model          string `json:"model,omitempty"`           // default: cogview-3-flash
	Size           string `json:"size,omitempty"`            // default: 1024x1024
	Endpoint       string `json:"endpoint,omitempty"`        // default: Zhipu images/generations
	APIKey         string `json:"api_key,omitempty"`         // default: default http agent key
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"` // 0 = 120s
}

// VideoConfig configures the text-to-video generator used by /视频. Only the
// free CogVideoX-Flash model is wired in; paid Vidu/CogVideoX tiers are not
// defaults anywhere. Empty fields fall back to the defaults in agent.NewVideoGen.
type VideoConfig struct {
	Model          string `json:"model,omitempty"`           // default: cogvideox-flash
	Size           string `json:"size,omitempty"`            // default: 1920x1080
	Quality        string `json:"quality,omitempty"`         // speed (default) or quality
	WithAudio      bool   `json:"with_audio,omitempty"`      // default false
	Endpoint       string `json:"endpoint,omitempty"`        // default: Zhipu videos/generations
	APIKey         string `json:"api_key,omitempty"`         // default: image key, then agent key
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"` // 0 = 300s
}

// HeartbeatConfig holds heartbeat runner configuration.
type HeartbeatConfig struct {
	Enabled     bool   `json:"enabled"`
	Interval    string `json:"interval,omitempty"`     // e.g. "30m"
	ActiveHours string `json:"active_hours,omitempty"` // e.g. "09:00-18:00"
	Timezone    string `json:"timezone,omitempty"`     // IANA timezone
	TargetUser  string `json:"target_user,omitempty"`  // user ID to send heartbeat results to
}

type ModelLimit struct {
	MaxInputTokens      int `json:"max_input_tokens,omitempty"`
	MaxOutputTokens     int `json:"max_output_tokens,omitempty"`
	HistoryBudgetTokens int `json:"history_budget_tokens,omitempty"`
	ReserveOutputTokens int `json:"reserve_output_tokens,omitempty"`
	RPM                 int `json:"rpm,omitempty"`
	TPM                 int `json:"tpm,omitempty"`
	RPD                 int `json:"rpd,omitempty"`
	MaxConcurrency      int `json:"max_concurrency,omitempty"`
}

// AgentConfig holds configuration for a single agent.
type AgentConfig struct {
	Type                string                `json:"type"`                      // "acp", "cli", or "http"
	Command             string                `json:"command,omitempty"`         // binary path (cli/acp type)
	Args                []string              `json:"args,omitempty"`            // extra args for command (e.g. ["acp"] for cursor)
	Aliases             []string              `json:"aliases,omitempty"`         // custom trigger commands (e.g. ["gpt", "4o"])
	Cwd                 string                `json:"cwd,omitempty"`             // working directory (workspace)
	Env                 map[string]string     `json:"env,omitempty"`             // extra environment variables (cli/acp type)
	Model               string                `json:"model,omitempty"`           // model name
	SystemPrompt        string                `json:"system_prompt,omitempty"`   // system prompt
	Endpoint            string                `json:"endpoint,omitempty"`        // API endpoint (http type)
	Protocol            string                `json:"protocol,omitempty"`        // openai (default) or anthropic
	APIKey              string                `json:"api_key,omitempty"`         // API key (http type)
	Headers             map[string]string     `json:"headers,omitempty"`         // extra HTTP headers (http type)
	MaxHistory          int                   `json:"max_history,omitempty"`     // max history (http type)
	Models              []string              `json:"models,omitempty"`          // candidate pool for /model (http type)
	StateKey            string                `json:"-"`                         // runtime-owned conversation state namespace
	TimeoutSeconds      int                   `json:"timeout_seconds,omitempty"` // http agent request timeout (0 = default 300s)
	MaxInputTokens      int                   `json:"max_input_tokens,omitempty"`
	MaxOutputTokens     int                   `json:"max_output_tokens,omitempty"`
	HistoryBudgetTokens int                   `json:"history_budget_tokens,omitempty"`
	ReserveOutputTokens int                   `json:"reserve_output_tokens,omitempty"`
	RequestsPerMinute   int                   `json:"requests_per_minute,omitempty"`
	TokensPerMinute     int                   `json:"tokens_per_minute,omitempty"`
	RequestsPerDay      int                   `json:"requests_per_day,omitempty"`
	MaxConcurrency      int                   `json:"max_concurrency,omitempty"`
	FallbackAgents      []string              `json:"fallback_agents,omitempty"`
	ModelLimits         map[string]ModelLimit `json:"model_limits,omitempty"`
}

// BuildAliasMap builds a map from custom alias to agent name from all agent configs.
// It logs warnings for conflicts: duplicate aliases and aliases shadowing agent keys.
func BuildAliasMap(agents map[string]AgentConfig) map[string]string {
	// Built-in commands that cannot be overridden
	reserved := map[string]bool{
		"info": true, "help": true, "new": true, "clear": true, "cwd": true,
	}

	m := make(map[string]string)
	for name, cfg := range agents {
		for _, alias := range cfg.Aliases {
			if reserved[alias] {
				log.Printf("[config] WARNING: alias %q for agent %q conflicts with built-in command, ignored", alias, name)
				continue
			}
			if existing, ok := m[alias]; ok {
				log.Printf("[config] WARNING: alias %q is defined by both %q and %q, using %q", alias, existing, name, name)
			}
			m[alias] = name
		}
	}

	// Warn if a custom alias shadows an agent key
	for alias, target := range m {
		if _, isAgent := agents[alias]; isAgent && alias != target {
			log.Printf("[config] WARNING: alias %q (-> %q) shadows agent key %q", alias, target, alias)
		}
	}

	return m
}

// DefaultConfig returns an empty configuration.
func DefaultConfig() *Config {
	return &Config{
		Agents:             make(map[string]AgentConfig),
		VideoUnderstanding: VideoUnderstandingConfig{Enabled: true},
		Vibe:               VibeConfig{Enabled: true},
		Office:             OfficeConfig{Enabled: true},
	}
}

// ConfigPath returns the path to the config file.
func ConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".weclaw", "config.json"), nil
}

// Load loads configuration from disk and environment variables.
func Load() (*Config, error) {
	cfg := DefaultConfig()

	path, err := ConfigPath()
	if err != nil {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			loadEnv(cfg)
			return cfg, nil
		}
		return nil, fmt.Errorf("read config: %w", err)
	}

	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if cfg.ConfigVersion > CurrentConfigVersion {
		return nil, fmt.Errorf("配置文件版本 %d 高于当前程序支持的 %d，请升级程序后再运行（拒绝覆盖配置）", cfg.ConfigVersion, CurrentConfigVersion)
	}
	if cfg.Agents == nil {
		cfg.Agents = make(map[string]AgentConfig)
	}

	loadEnv(cfg)
	return cfg, nil
}

func loadEnv(cfg *Config) {
	if v := os.Getenv("WECLAW_DEFAULT_AGENT"); v != "" {
		cfg.DefaultAgent = v
	}
	if v := os.Getenv("WECLAW_API_ADDR"); v != "" {
		cfg.APIAddr = v
	}
	if v := os.Getenv("WECLAW_SAVE_DIR"); v != "" {
		cfg.SaveDir = v
	}
}

// Save saves the configuration to disk.
func Save(cfg *Config) error {
	path, err := ConfigPath()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}

	cfg.ConfigVersion = CurrentConfigVersion
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	return atomicfile.WriteFile(path, data, 0o600)
}
