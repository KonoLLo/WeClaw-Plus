package messaging

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/atomicfile"
	"github.com/google/uuid"
)

// CronJob represents a scheduled job.
const (
	maxCronJobsGlobal   = 1000
	maxCronJobsPerOwner = 100
)

type CronJob struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Enabled  bool     `json:"enabled"`
	Schedule string   `json:"schedule"` // cron expr "*/30 * * * *", interval "every:5m", or one-shot "at:2026-04-01T09:00:00"
	Message  string   `json:"message"`
	UserID   string   `json:"user_id,omitempty"` // target user (default: first account owner)
	BotID    string   `json:"bot_id,omitempty"`  // bound account that created the job
	Agent    string   `json:"agent,omitempty"`   // target agent (default: default agent)
	Direct   bool     `json:"direct,omitempty"`  // natural reminder: generate a chat-style message at fire time
	State    JobState `json:"state"`
}

// CronExecution is the durable ledger entry for one scheduled execution.
// The ID is stable across restarts: job ID plus the original scheduled time.
type CronExecution struct {
	ID          string    `json:"id"`
	ScheduledAt time.Time `json:"scheduled_at"`
	RetryAfter  time.Time `json:"retry_after,omitempty"`
	Attempts    int       `json:"attempts,omitempty"`
}

// JobState holds runtime state for a job.
type JobState struct {
	NextRunAt        time.Time      `json:"next_run_at"`
	LastRunAt        time.Time      `json:"last_run_at,omitempty"`
	LastStatus       string         `json:"last_status,omitempty"` // "ok" (legacy/generic), "sent", "queued", "error", "skipped"
	LastError        string         `json:"last_error,omitempty"`
	RunCount         int            `json:"run_count"`
	ErrorCount       int            `json:"error_count"`
	DeleteAfter      bool           `json:"delete_after,omitempty"` // auto-delete after one-shot runs
	PendingExecution *CronExecution `json:"pending_execution,omitempty"`
	LastExecutionID  string         `json:"last_execution_id,omitempty"`
}

type cronStoreFile struct {
	Version int       `json:"version"`
	Jobs    []CronJob `json:"jobs"`
}

// CronStore manages persistent cron job storage.
type CronStore struct {
	mu   sync.Mutex
	path string
	jobs []CronJob
}

// NewCronStore creates a store backed by a JSON file.
func NewCronStore(path string) *CronStore {
	return &CronStore{path: path}
}

// DefaultCronStorePath returns the default cron store path.
func DefaultCronStorePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".weclaw", "cron", "jobs.json"), nil
}

// Load reads jobs from disk.
func (s *CronStore) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.jobs = nil
			return nil
		}
		return fmt.Errorf("读取定时任务数据失败：%w", err)
	}

	var file cronStoreFile
	if err := json.Unmarshal(data, &file); err != nil {
		// Keep the damaged file: otherwise the next Save would overwrite every
		// existing job with the empty in-memory list.
		backup := fmt.Sprintf("%s.corrupt-%d", s.path, time.Now().Unix())
		if renameErr := os.Rename(s.path, backup); renameErr != nil {
			return fmt.Errorf("解析定时任务数据失败，且无法备份原文件（已拒绝覆盖）：%w", err)
		}
		s.jobs = nil
		log.Printf("[cron] corrupt store moved to %s: %v", backup, err)
		return fmt.Errorf("解析定时任务数据失败，原文件已备份到 %s：%w", backup, err)
	}
	s.jobs = file.Jobs
	return nil
}

// Save writes jobs to disk.
func (s *CronStore) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

func (s *CronStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("创建定时任务目录失败：%w", err)
	}

	file := cronStoreFile{Version: 1, Jobs: s.jobs}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("写入定时任务数据失败：%w", err)
	}
	return atomicfile.WriteFile(s.path, data, 0o600)
}

// List returns all jobs.
func (s *CronStore) List() []CronJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CronJob, len(s.jobs))
	copy(out, s.jobs)
	return out
}

// ListOwned returns jobs belonging to one bot account and recipient.
func (s *CronStore) ListOwned(userID, botID string) []CronJob {
	if userID == "" || botID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []CronJob
	for _, job := range s.jobs {
		if job.UserID == userID && job.BotID == botID {
			out = append(out, job)
		}
	}
	return out
}

// Add adds a new job and persists.
func (s *CronStore) Add(job CronJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if job.ID == "" {
		job.ID = uuid.New().String()[:8]
	}
	if len(s.jobs) >= maxCronJobsGlobal {
		return fmt.Errorf("定时任务总数已达上限 %d", maxCronJobsGlobal)
	}
	ownerCount := 0
	for _, existing := range s.jobs {
		if existing.UserID == job.UserID && existing.BotID == job.BotID {
			ownerCount++
		}
	}
	if ownerCount >= maxCronJobsPerOwner {
		return fmt.Errorf("当前账号用户的定时任务已达上限 %d", maxCronJobsPerOwner)
	}
	previous := s.jobs
	candidate := append(append([]CronJob(nil), previous...), job)
	s.jobs = candidate
	if err := s.saveLocked(); err != nil {
		s.jobs = previous
		return err
	}
	return nil
}

// SetEnabled enables or disables a job by ID.
func (s *CronStore) SetEnabled(id string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.jobs {
		if s.jobs[i].ID == id {
			previous := s.jobs[i]
			s.jobs[i].Enabled = enabled
			if err := s.saveLocked(); err != nil {
				s.jobs[i] = previous
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("找不到定时任务 %q", id)
}

// DeleteOwned removes a job only when both owner fields match.
func (s *CronStore) DeleteOwned(id, userID, botID string) error {
	if userID == "" || botID == "" {
		return fmt.Errorf("找不到定时任务 %q", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, job := range s.jobs {
		if job.ID == id && job.UserID == userID && job.BotID == botID {
			previous := s.jobs
			candidate := append(append([]CronJob(nil), previous[:i]...), previous[i+1:]...)
			s.jobs = candidate
			if err := s.saveLocked(); err != nil {
				s.jobs = previous
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("找不到定时任务 %q", id)
}

// SetEnabledOwned changes a job only when both owner fields match.
func (s *CronStore) SetEnabledOwned(id, userID, botID string, enabled bool) error {
	if userID == "" || botID == "" {
		return fmt.Errorf("找不到定时任务 %q", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.jobs {
		if s.jobs[i].ID == id && s.jobs[i].UserID == userID && s.jobs[i].BotID == botID {
			previous := s.jobs[i]
			s.jobs[i].Enabled = enabled
			if err := s.saveLocked(); err != nil {
				s.jobs[i] = previous
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("找不到定时任务 %q", id)
}

// ClaimExecution durably records a pending execution before NextRunAt advances.
// An existing pending execution with the same ID is returned without advancing
// again, making recovery and repeated ticks idempotent.
func (s *CronStore) ClaimExecution(id string, execution CronExecution, next time.Time) (CronJob, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.jobs {
		job := &s.jobs[i]
		if job.ID != id || !job.Enabled {
			continue
		}
		if pending := job.State.PendingExecution; pending != nil {
			if pending.ID == execution.ID {
				return *job, true, nil
			}
			return CronJob{}, false, nil
		}
		if execution.ScheduledAt.IsZero() || !execution.ScheduledAt.Equal(job.State.NextRunAt) {
			return CronJob{}, false, nil
		}

		previous := job.State
		job.State.PendingExecution = &CronExecution{ID: execution.ID, ScheduledAt: execution.ScheduledAt}
		job.State.NextRunAt = next
		if err := s.saveLocked(); err != nil {
			job.State = previous
			return CronJob{}, false, fmt.Errorf("保存定时任务执行台账失败 %q: %w", id, err)
		}
		return *job, true, nil
	}
	return CronJob{}, false, nil
}

// RetryExecution keeps a pending ledger entry and schedules another attempt.
func (s *CronStore) RetryExecution(id, executionID string, retryAt time.Time, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.jobs {
		job := &s.jobs[i]
		if job.ID != id {
			continue
		}
		if pending := job.State.PendingExecution; pending == nil || pending.ID != executionID {
			return nil
		}
		previous := job.State
		pending := job.State.PendingExecution
		job.State.PendingExecution = &CronExecution{
			ID: pending.ID, ScheduledAt: pending.ScheduledAt, RetryAfter: retryAt,
			Attempts: pending.Attempts + 1,
		}
		job.State.NextRunAt = retryAt
		// 每次失败都要落账：状态、原因、错误计数在重试期间就可查，
		// 不再等到“永久重试”被人工发现（P0-cmd / /提醒 失败无账）。
		job.State.LastStatus = "error"
		job.State.LastError = errMsg
		job.State.ErrorCount++
		if err := s.saveLocked(); err != nil {
			job.State = previous
			return fmt.Errorf("保存定时任务重试状态失败 %q (%s): %w", id, executionID, err)
		}
		return nil
	}
	return nil
}

// FinishExecution matches the durable execution ID before recording a result.
// It returns false for late results from an older execution.
func (s *CronStore) FinishExecution(id, executionID, status, errMsg string, now, next time.Time, disable bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.jobs {
		job := &s.jobs[i]
		if job.ID != id {
			continue
		}
		pending := job.State.PendingExecution
		// Legacy callers that execute an unclaimed job have no ledger entry.
		if pending == nil && job.State.LastExecutionID != "" {
			return false, nil
		}
		if pending != nil && pending.ID != executionID {
			return false, nil
		}

		// 一次性任务的终态（成功/失败/耗尽）与摘除必须同一次落盘完成：
		// 先写 disabled 再单独 Delete 会留下「已停用残影」的崩溃窗口。
		if job.State.DeleteAfter {
			previous := s.jobs
			candidate := append(append([]CronJob(nil), previous[:i]...), previous[i+1:]...)
			s.jobs = candidate
			if err := s.saveLocked(); err != nil {
				s.jobs = previous
				return false, fmt.Errorf("保存定时任务执行结果失败 %q (%s): %w", id, executionID, err)
			}
			return true, nil
		}

		previous := job.State
		previousEnabled := job.Enabled
		job.State.LastRunAt = now
		job.State.LastStatus = status
		job.State.LastExecutionID = executionID
		job.State.PendingExecution = nil
		job.State.RunCount++
		if status == "error" {
			job.State.ErrorCount++
			job.State.LastError = errMsg
		} else {
			job.State.LastError = ""
		}
		if disable {
			job.Enabled = false
		} else {
			job.State.NextRunAt = next
		}
		if err := s.saveLocked(); err != nil {
			job.State = previous
			job.Enabled = previousEnabled
			return false, fmt.Errorf("保存定时任务执行结果失败 %q (%s): %w", id, executionID, err)
		}
		return true, nil
	}
	return false, nil
}

// UpdateState updates the runtime state for a job.
func (s *CronStore) UpdateState(id string, state JobState) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.jobs {
		if s.jobs[i].ID == id {
			previous := s.jobs[i].State
			s.jobs[i].State = state
			if err := s.saveLocked(); err != nil {
				s.jobs[i].State = previous
				return fmt.Errorf("保存定时任务状态失败 %q: %w", id, err)
			}
			return nil
		}
	}
	return fmt.Errorf("找不到定时任务 %q", id)
}

// Get returns a job by ID.
func (s *CronStore) Get(id string) (CronJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, j := range s.jobs {
		if j.ID == id {
			return j, true
		}
	}
	return CronJob{}, false
}
