package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/google/uuid"
)

const (
	taskStatusQueued      = "queued"
	taskStatusRunning     = "running"
	taskStatusSucceeded   = "succeeded"
	taskStatusFailed      = "failed"
	taskStatusCanceled    = "canceled"
	taskStatusInterrupted = "interrupted"
)

type retryTaskIDKey struct{}

type activeTask struct {
	userID      string
	label       string
	cancel      context.CancelFunc
	abort       func(context.Context)
	mu          sync.Mutex
	finished    bool
	finalStatus string
	finalError  string
}

type TaskCenter struct {
	db          *store.DB
	mu          sync.Mutex
	active      map[string]*activeTask
	lastCleanup time.Time
}

func NewTaskCenter(db *store.DB) *TaskCenter {
	return &TaskCenter{db: db, active: make(map[string]*activeTask)}
}

func (t *TaskCenter) MarkInterrupted() {
	if t == nil || t.db == nil {
		return
	}
	count, err := t.db.MarkInterruptedTasks()
	if err != nil {
		log.Printf("[tasks] failed to mark interrupted tasks: %v", err)
		return
	}
	if count > 0 {
		log.Printf("[tasks] marked %d task(s) interrupted after restart", count)
	}
	if count, err := t.db.RecoverInterruptedTaskDeliveries(); err != nil {
		log.Printf("[tasks] failed to recover interrupted deliveries: %v", err)
	} else if count > 0 {
		log.Printf("[tasks] recovered %d interrupted deliveries", count)
	}
	t.Cleanup()
}

func (t *TaskCenter) Cleanup() {
	if t == nil || t.db == nil {
		return
	}
	count, err := t.db.CleanupTasks(30*24*time.Hour, 200)
	if err != nil {
		log.Printf("[tasks] cleanup failed: %v", err)
		return
	}
	if count > 0 {
		log.Printf("[tasks] cleaned %d old task record(s)", count)
	}
	if usageCount, err := t.db.CleanupUsage(90 * 24 * time.Hour); err != nil {
		log.Printf("[tasks] usage cleanup failed: %v", err)
	} else if usageCount > 0 {
		log.Printf("[tasks] cleaned %d old usage record(s)", usageCount)
	}
}

func (t *TaskCenter) Begin(ctx context.Context, userID, kind, label, payload string, retryable bool, abort func(context.Context)) (context.Context, func(string, error), string) {
	if ctx == nil {
		ctx = context.Background()
	}
	taskCtx, cancel := context.WithCancel(ctx)
	id := uuid.NewString()
	retryOf, _ := ctx.Value(retryTaskIDKey{}).(string)
	now := time.Now().UTC()
	task := &activeTask{userID: userID, label: label, cancel: cancel, abort: abort}
	task.mu.Lock()
	if t != nil {
		t.mu.Lock()
		t.active[id] = task
		shouldCleanup := time.Since(t.lastCleanup) > time.Hour
		if shouldCleanup {
			t.lastCleanup = time.Now()
		}
		t.mu.Unlock()
		if shouldCleanup {
			safego.SafeGo("task_center:Begin:Cleanup", func() { t.Cleanup() })
		}
	}
	if t != nil && t.db != nil {
		if err := t.db.CreateTask(store.Task{
			ID: id, UserID: userID, Kind: kind, Label: label, Status: taskStatusRunning,
			Payload: payload, RetryOf: retryOf, Retryable: retryable, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			log.Printf("[tasks] failed to persist task %s, execution blocked: %v", label, err)
			cancel()
			if !task.finished {
				task.finished = true
				task.finalStatus = taskStatusFailed
				task.finalError = "任务记录保存失败，未执行"
			}
			// A concurrent stop may already hold the published task pointer.
			// Release its lock on persistence failure as on the success path;
			// it can now observe the failed terminal state and return.
			task.mu.Unlock()
			if t != nil {
				t.mu.Lock()
				delete(t.active, id)
				t.mu.Unlock()
			}
			if retryOf != "" {
				if retryErr := t.db.CompleteTaskRetry(userID, retryOf, taskStatusFailed, "重试任务记录保存失败，未执行"); retryErr != nil {
					log.Printf("[tasks] failed to finish retry %s: %v", retryOf, retryErr)
				}
			}
			return taskCtx, func(string, error) {}, id
		}
	}
	task.mu.Unlock()
	var once sync.Once
	finish := func(status string, taskErr error) {
		once.Do(func() {
			if status == "" {
				status = taskStatusSucceeded
			}
			message := ""
			if taskErr != nil {
				message = taskErr.Error()
			}
			task.mu.Lock()
			if task.finished {
				task.mu.Unlock()
				return
			}
			task.finished = true
			task.finalStatus = status
			task.finalError = message
			task.mu.Unlock()
			if t != nil {
				t.mu.Lock()
				delete(t.active, id)
				t.mu.Unlock()
			}
			cancel()
			if t != nil && t.db != nil {
				finished := time.Now().UTC()
				if err := t.db.UpdateTask(userID, id, status, message, &finished); err != nil {
					log.Printf("[tasks] failed to finish task %s: %v", id, err)
				}
				// The parent of a retry keeps its terminal state in sync with the
				// new task instead of being marked succeeded at start.
				if retryOf != "" {
					if err := t.db.CompleteTaskRetry(userID, retryOf, status, message); err != nil {
						log.Printf("[tasks] failed to finish retry %s: %v", retryOf, err)
					}
				}
			}
		})
	}
	if t != nil && t.db != nil {
		task.mu.Lock()
		finished := task.finished
		finalStatus := task.finalStatus
		finalError := task.finalError
		task.mu.Unlock()
		if finished {
			finishedAt := time.Now().UTC()
			if err := t.db.UpdateTask(userID, id, finalStatus, finalError, &finishedAt); err != nil {
				log.Printf("[tasks] failed to persist early task completion %s: %v", id, err)
			}
			if retryOf != "" {
				if err := t.db.CompleteTaskRetry(userID, retryOf, finalStatus, finalError); err != nil {
					log.Printf("[tasks] failed to finish retry %s: %v", retryOf, err)
				}
			}
		}
	}
	return taskCtx, finish, id
}

func (t *TaskCenter) StopUser(userID string) []string {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	var ids []string
	labelsByID := make(map[string]string)
	for id, task := range t.active {
		if task.userID != userID {
			continue
		}
		ids = append(ids, id)
		labelsByID[id] = task.label
	}
	t.mu.Unlock()
	labels := make([]string, 0)
	seen := make(map[string]bool)
	for _, id := range ids {
		if t.stopOne(id, taskStatusCanceled, "用户停止") {
			label := labelsByID[id]
			if label != "" && !seen[label] {
				seen[label] = true
				labels = append(labels, label)
			}
		}
	}
	return labels
}

func (t *TaskCenter) StopTask(id string) error {
	if t == nil {
		return fmt.Errorf("任务中心未启用")
	}
	t.mu.Lock()
	_, ok := t.active[id]
	t.mu.Unlock()
	if !ok {
		return fmt.Errorf("任务不在运行中")
	}
	if !t.stopOne(id, taskStatusCanceled, "用户停止") {
		return fmt.Errorf("任务已结束或不在运行中")
	}
	return nil
}

func (t *TaskCenter) stopOne(id, status, message string) bool {
	t.mu.Lock()
	task := t.active[id]
	if task != nil {
		delete(t.active, id)
	}
	t.mu.Unlock()
	if task == nil {
		return false
	}
	task.mu.Lock()
	if task.finished {
		task.mu.Unlock()
		return false
	}
	task.finished = true
	task.finalStatus = status
	task.finalError = message
	task.mu.Unlock()
	task.cancel()
	if task.abort != nil {
		safego.SafeGo("task_center:stopOne", func() {
			ctx, cancel := context.WithTimeout(context.Background(), stopAbortTimeout)
			defer cancel()
			task.abort(ctx)
		})
	}
	if t.db != nil {
		finished := time.Now().UTC()
		if err := t.db.UpdateTask(task.userID, id, status, message, &finished); err != nil {
			log.Printf("[tasks] failed to stop task %s: %v", id, err)
		}
	}
	return true
}

func (t *TaskCenter) ClaimRetry(userID, id string) (bool, error) {
	if t == nil || t.db == nil {
		return false, fmt.Errorf("任务中心未启用")
	}
	return t.db.ClaimTaskRetry(userID, id)
}

func (t *TaskCenter) StartDelivery(userID, id, payload string) (bool, error) {
	if t == nil || t.db == nil {
		return false, fmt.Errorf("任务中心未启用")
	}
	return t.db.StartTaskDelivery(userID, id, payload)
}

func (t *TaskCenter) ClaimDelivery(userID, id string) (bool, error) {
	if t == nil || t.db == nil {
		return false, fmt.Errorf("任务中心未启用")
	}
	return t.db.ClaimTaskDelivery(userID, id)
}

func (t *TaskCenter) FinishRetry(userID, id string, status string, taskErr error) error {
	if t == nil || t.db == nil {
		return fmt.Errorf("任务中心未启用")
	}
	message := ""
	if taskErr != nil {
		message = taskErr.Error()
	}
	return t.db.CompleteTaskRetry(userID, id, status, message)
}

func (t *TaskCenter) SetDelivery(userID, id, status, result, deliveryError string) error {
	if t == nil || t.db == nil {
		return fmt.Errorf("任务中心未启用")
	}
	return t.db.SetTaskDelivery(userID, id, status, result, deliveryError)
}

func (t *TaskCenter) List(userID string, limit int) ([]store.Task, error) {
	if t == nil || t.db == nil {
		return nil, fmt.Errorf("任务中心未启用")
	}
	return t.db.ListTasks(userID, limit)
}

func (t *TaskCenter) Get(userID, id string) (store.Task, bool, error) {
	if t == nil || t.db == nil {
		return store.Task{}, false, fmt.Errorf("任务中心未启用")
	}
	return t.db.GetTask(userID, id)
}

func (t *TaskCenter) Resolve(userID, id string) (store.Task, bool, error) {
	if t == nil || t.db == nil {
		return store.Task{}, false, fmt.Errorf("任务中心未启用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return store.Task{}, false, nil
	}
	if task, ok, err := t.Get(userID, id); err != nil || !ok {
		if err != nil {
			return store.Task{}, false, err
		}
	} else {
		return task, true, nil
	}
	tasks, err := t.List(userID, 100)
	if err != nil {
		return store.Task{}, false, err
	}
	var matched *store.Task
	for i := range tasks {
		if strings.HasPrefix(tasks[i].ID, id) {
			if matched != nil {
				return store.Task{}, false, fmt.Errorf("任务编号不唯一，请多输入几位")
			}
			matched = &tasks[i]
		}
	}
	if matched == nil {
		return store.Task{}, false, nil
	}
	return *matched, true, nil
}

func taskStatusLabel(status string) string {
	switch status {
	case taskStatusQueued:
		return "排队中"
	case taskStatusRunning:
		return "运行中"
	case taskStatusSucceeded:
		return "已完成"
	case taskStatusFailed:
		return "失败"
	case taskStatusCanceled:
		return "已停止"
	case taskStatusInterrupted:
		return "已中断"
	case "retrying":
		return "重试中"
	default:
		return status
	}
}

func shortTaskID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

func encodeTaskPayload(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(data)
}
