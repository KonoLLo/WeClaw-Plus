package messaging

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/atomicfile"
	"github.com/google/uuid"
)

const (
	notificationRetention           = 7 * 24 * time.Hour
	maxNotificationsPerBotRecipient = 1000
	maxNotificationQueueLineBytes   = 1 << 20

	// notifyBacklogMarkerThreshold 决定补发通知的头部要不要带"（积压 Nh）"。
	// 为什么是 1 小时：排空只在有真实入站回合时触发（handler.go 的
	// HandleMessage / handleMergedMessages 两条真人回合路径），一轮正常对话
	// 里的延迟通常在几秒到几十秒量级，标成"积压"只会制造噪音；超过 1 小时
	// 基本可以断定这条通知是"上一段对话留下的旧事"，用户需要知道它不是刚发生
	// 的。阈值只影响标记出不出现，不影响时间戳本身（时间戳永远用产生时刻）。
	notifyBacklogMarkerThreshold = time.Hour
)

var (
	// notifyQueueMu serializes reading and replacing the queue file. It must not
	// be held while sending notifications over the network.
	notifyQueueMu sync.Mutex

	// notifyFlushMu prevents concurrent flushes from sending the same snapshot.
	// Enqueue does not take this lock and can proceed while a flush is sending.
	notifyFlushMu sync.Mutex
)

type pendingNotification struct {
	ID   string `json:"id"`
	Time string `json:"time"`
	Bot  string `json:"bot,omitempty"`
	To   string `json:"to"`
	Text string `json:"text"`
}

type notificationRecipient struct {
	bot string
	to  string
}

type notificationDeduplicationKey struct {
	bot  string
	to   string
	text string
}

func notificationQueuePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "weclaw-pending-notifications.jsonl")
	}
	return filepath.Join(home, ".weclaw", "pending-notifications.jsonl")
}

// EnqueuePendingNotification stores a notification that could not be sent proactively.
func EnqueuePendingNotification(botID, toUserID, text string) error {
	botID = strings.TrimSpace(botID)
	toUserID = strings.TrimSpace(toUserID)
	text = strings.TrimSpace(text)
	if botID == "" || toUserID == "" || text == "" {
		return nil
	}

	notifyQueueMu.Lock()
	defer notifyQueueMu.Unlock()

	path := notificationQueuePath()
	items, _, err := loadPendingNotifications(path)
	if err != nil {
		return err
	}

	now := time.Now()
	cutoff := now.Add(-notificationRetention)
	seen := make(map[notificationDeduplicationKey]struct{}, len(items)+1)
	counts := make(map[notificationRecipient]int)
	kept := make([]pendingNotification, 0, len(items)+1)
	for _, item := range items {
		createdAt, parseErr := time.Parse(time.RFC3339, item.Time)
		if parseErr == nil && createdAt.Before(cutoff) {
			continue
		}
		key := notificationDeduplicationKey{bot: item.Bot, to: item.To, text: item.Text}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		recipient := notificationRecipient{bot: item.Bot, to: item.To}
		counts[recipient]++
		kept = append(kept, item)
	}
	items = kept

	key := notificationDeduplicationKey{bot: botID, to: toUserID, text: text}
	if _, exists := seen[key]; exists {
		// Persist any expiry, deduplication, or legacy-ID migration performed
		// above, even though the duplicate itself needs no new record.
		return writePendingNotifications(path, items)
	}

	recipient := notificationRecipient{bot: botID, to: toUserID}
	if counts[recipient] >= maxNotificationsPerBotRecipient {
		// Cleanup still applies when the new notification is rejected.
		if err := writePendingNotifications(path, items); err != nil {
			return err
		}
		return fmt.Errorf("notification queue limit exceeded for bot %q recipient %q: maximum %d pending notifications", botID, toUserID, maxNotificationsPerBotRecipient)
	}

	items = append(items, pendingNotification{
		ID:   uuid.NewString(),
		Time: now.Format(time.RFC3339),
		Bot:  botID,
		To:   toUserID,
		Text: text,
	})
	return writePendingNotifications(path, items)
}

// FlushPendingNotifications sends queued notifications for a user using a fresh context token.
func FlushPendingNotifications(ctx context.Context, client *ilink.Client, toUserID, contextToken string) {
	if client == nil || toUserID == "" || contextToken == "" {
		return
	}

	notifyFlushMu.Lock()
	defer notifyFlushMu.Unlock()

	path := notificationQueuePath()
	notifyQueueMu.Lock()
	items, migrated, err := loadPendingNotifications(path)
	if err != nil {
		notifyQueueMu.Unlock()
		log.Printf("[notify_queue] read failed: %v", err)
		return
	}
	if migrated {
		if err := writePendingNotifications(path, items); err != nil {
			notifyQueueMu.Unlock()
			log.Printf("[notify_queue] rewrite failed: %v", err)
			return
		}
	}

	botID := client.BotID()
	cutoff := time.Now().Add(-notificationRetention)
	kept := make([]pendingNotification, 0, len(items))
	for _, item := range items {
		createdAt, parseErr := time.Parse(time.RFC3339, item.Time)
		if parseErr == nil && createdAt.Before(cutoff) {
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) != len(items) {
		if err := writePendingNotifications(path, kept); err != nil {
			notifyQueueMu.Unlock()
			log.Printf("[notify_queue] expiry rewrite failed: %v", err)
			return
		}
		items = kept
	}
	snapshot := make([]pendingNotification, 0, len(items))
	for _, item := range items {
		if item.Bot == botID && item.To == toUserID {
			snapshot = append(snapshot, item)
		}
	}
	notifyQueueMu.Unlock()

	for _, item := range snapshot {
		text := item.Text
		if !strings.Contains(text, "补发通知") {
			// 头部时间必须是这条通知的"产生时刻"（item.Time），不是排空时刻：
			// 用排空时刻会把一条积压数小时的通知标成"刚刚"，用户无法判断它是
			// 旧事，跨日积压还会显示成今天。
			createdAt, parseErr := time.Parse(time.RFC3339, item.Time)
			now := time.Now()
			if parseErr != nil {
				log.Printf("[notify_queue] bad item.Time %q for %s: %v", item.Time, toUserID, parseErr)
				createdAt = now
			}
			header := fmt.Sprintf("补发通知 %s", createdAt.Format("01-02 15:04:05"))
			if backlog := now.Sub(createdAt); backlog >= notifyBacklogMarkerThreshold {
				header += fmt.Sprintf("（积压 %dh）", int(backlog/time.Hour))
			}
			text = header + "\n" + text
		}
		if err := SendTextReply(ctx, client, toUserID, text, contextToken, ""); err != nil {
			log.Printf("[notify_queue] flush failed for %s: %v", toUserID, err)
			continue
		}
		if err := removePendingNotification(path, item.ID); err != nil {
			log.Printf("[notify_queue] remove sent notification %s failed: %v", item.ID, err)
			continue
		}
		log.Printf("[notify_queue] flushed pending notification to %s", toUserID)
	}
}

// loadPendingNotifications reads complete records and assigns IDs to legacy
// records. The caller must hold notifyQueueMu.
func loadPendingNotifications(path string) ([]pendingNotification, bool, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	var items []pendingNotification
	ids := make(map[string]struct{})
	migrated := false
	reader := bufio.NewReader(f)
	for lineNumber := 1; ; lineNumber++ {
		line, tooLong, readErr := readNotificationLine(reader)
		if readErr != nil && readErr != io.EOF {
			return nil, false, readErr
		}
		if tooLong {
			log.Printf("[notify_queue] skip line %d: notification line exceeds %d bytes", lineNumber, maxNotificationQueueLineBytes)
		} else if line = bytes.TrimSpace(line); len(line) != 0 {
			var item pendingNotification
			if err := json.Unmarshal(line, &item); err != nil {
				log.Printf("[notify_queue] skip malformed line %d: %v", lineNumber, err)
			} else {
				if item.ID == "" {
					item.ID = uuid.NewString()
					migrated = true
				} else if _, exists := ids[item.ID]; exists {
					item.ID = uuid.NewString()
					migrated = true
					log.Printf("[notify_queue] replaced duplicate notification ID on line %d", lineNumber)
				}
				ids[item.ID] = struct{}{}
				items = append(items, item)
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	return items, migrated, nil
}

// readNotificationLine bounds memory use while consuming an entire oversized
// line, so the next valid JSONL record can still be read.
func readNotificationLine(reader *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	tooLong := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(fragment) > maxNotificationQueueLineBytes {
				line = nil
				tooLong = true
			} else {
				line = append(line, fragment...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, tooLong, err
	}
}

// removePendingNotification deletes only the record with id. Records enqueued
// while the send was in flight are loaded again and preserved. The caller must
// not hold notifyQueueMu.
func removePendingNotification(path, id string) error {
	notifyQueueMu.Lock()
	defer notifyQueueMu.Unlock()

	items, migrated, err := loadPendingNotifications(path)
	if err != nil {
		return err
	}
	kept := make([]pendingNotification, 0, len(items))
	removed := false
	for _, item := range items {
		if item.ID == id {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	if !removed && !migrated {
		return nil
	}
	return writePendingNotifications(path, kept)
}

// writePendingNotifications replaces the whole queue through atomicfile. The
// caller must hold notifyQueueMu.
func writePendingNotifications(path string, items []pendingNotification) error {
	if len(items) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}

	var data bytes.Buffer
	for _, item := range items {
		line, err := json.Marshal(item)
		if err != nil {
			return err
		}
		data.Write(line)
		data.WriteByte('\n')
	}
	return atomicfile.WriteFile(path, data.Bytes(), 0o600)
}
