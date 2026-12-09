package messaging

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
)

const (
	heartbeatOKToken     = "HEARTBEAT_OK"
	heartbeatDedupWindow = 24 * time.Hour
	defaultHeartbeatFile = "HEARTBEAT.md"
)

// HeartbeatRunner runs built-in read-only health checks and reports only problems.
type HeartbeatRunner struct {
	cfg         config.HeartbeatConfig
	client      *ilink.Client
	targetUser  string
	getAgent    func() agent.Agent
	interval    time.Duration
	location    *time.Location
	activeStart int // minutes from midnight
	activeEnd   int // minutes from midnight
	mu          sync.Mutex
	recentHash  map[string]time.Time // hash -> last seen
}

// NewHeartbeatRunner creates a heartbeat runner.
func NewHeartbeatRunner(cfg config.HeartbeatConfig, client *ilink.Client, targetUser string, getAgent func() agent.Agent) (*HeartbeatRunner, error) {
	interval := 30 * time.Minute
	if cfg.Interval != "" {
		d, err := time.ParseDuration(cfg.Interval)
		if err != nil {
			return nil, fmt.Errorf("心跳间隔 %q 无效：%w", cfg.Interval, err)
		}
		if d <= 0 {
			return nil, fmt.Errorf("心跳间隔必须大于 0，当前为 %v", d)
		}
		interval = d
	}

	loc := time.Local
	if cfg.Timezone != "" {
		l, err := time.LoadLocation(cfg.Timezone)
		if err != nil {
			return nil, fmt.Errorf("时区 %q 无效：%w", cfg.Timezone, err)
		}
		loc = l
	}

	r := &HeartbeatRunner{
		cfg:        cfg,
		client:     client,
		targetUser: targetUser,
		getAgent:   getAgent,
		interval:   interval,
		location:   loc,
		recentHash: make(map[string]time.Time),
	}

	if cfg.ActiveHours != "" {
		start, end, err := parseActiveHours(cfg.ActiveHours)
		if err != nil {
			return nil, err
		}
		r.activeStart = start
		r.activeEnd = end
	}

	return r, nil
}

// Start runs the heartbeat loop until context is cancelled.
func (r *HeartbeatRunner) Start(ctx context.Context) {
	log.Printf("[heartbeat] runner started (interval=%s, activeHours=%s)", r.interval, r.cfg.ActiveHours)
	// 启动后先等 systemd 状态稳定，再触发一次真实检查，便于部署后立即验收。
	safego.SafeGoLoop("heartbeat:Start", func() {
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			r.tick(ctx)
		}
	})

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Println("[heartbeat] runner stopped")
			return
		case <-ticker.C:
			r.tick(ctx)
		}
	}
}

func (r *HeartbeatRunner) tick(ctx context.Context) {
	if !r.isActiveTime() {
		return
	}
	log.Println("[heartbeat] running check")
	problems := r.checkHealth()
	if len(problems) == 0 {
		log.Println("[heartbeat] all clear")
		return
	}
	text := formatHeartbeatReport(problems)
	if r.isDuplicate(text) {
		log.Println("[heartbeat] duplicate report suppressed")
		return
	}
	if r.client != nil && r.targetUser != "" {
		if err := SendTextReply(ctx, r.client, r.targetUser, text, "", ""); err != nil {
			log.Printf("[heartbeat] failed to send report: %v", err)
		}
	}
}

func (r *HeartbeatRunner) isActiveTime() bool {
	if r.cfg.ActiveHours == "" {
		return true
	}
	now := time.Now().In(r.location)
	mins := now.Hour()*60 + now.Minute()
	if r.activeStart <= r.activeEnd {
		return mins >= r.activeStart && mins < r.activeEnd
	}
	// Wraps midnight (e.g. 22:00-06:00)
	return mins >= r.activeStart || mins < r.activeEnd
}

func (r *HeartbeatRunner) readHeartbeatFile() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, ".weclaw", defaultHeartbeatFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (r *HeartbeatRunner) isDuplicate(reply string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	h := fmt.Sprintf("%x", sha256.Sum256([]byte(reply)))
	if t, ok := r.recentHash[h]; ok && time.Since(t) < heartbeatDedupWindow {
		return true
	}
	r.recentHash[h] = time.Now()

	// Clean old entries
	cutoff := time.Now().Add(-heartbeatDedupWindow)
	for k, t := range r.recentHash {
		if t.Before(cutoff) {
			delete(r.recentHash, k)
		}
	}
	return false
}

func isEffectivelyEmpty(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "<!--") {
			continue
		}
		return false
	}
	return true
}

func parseActiveHours(s string) (start, end int, err error) {
	parts := strings.SplitN(s, "-", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("生效时段格式 %q 无效，应为 HH:MM-HH:MM", s)
	}
	start, err = parseTimeOfDay(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, fmt.Errorf("生效时段开始时间无效：%w", err)
	}
	end, err = parseTimeOfDay(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, fmt.Errorf("生效时段结束时间无效：%w", err)
	}
	return start, end, nil
}

func parseTimeOfDay(s string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil {
		return 0, fmt.Errorf("时间 %q 无效，应为 HH:MM", s)
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("时间 %q 超出范围", s)
	}
	return h*60 + m, nil
}
