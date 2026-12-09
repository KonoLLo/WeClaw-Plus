package ilink

// B10②（P1-66）monitor 侧的针：上传文件也必须享受 attachment_debounce。
// 现网 12-09 19:23 实拍是同一条消息里文件比文字晚约 1 秒落盘，跨 poll 时差更大；
// 旧的 pendingHasImage 只认 ItemTypeImage ⇒ 文件那一路走 800ms 普通窗口，文字先成轮。
// 图片那一路的语义不许被带歪（图＋文仍走普通 debounce），所以两套各一根针。

import (
	"testing"
	"time"
)

func fileMessage(id int64, user, name string) WeixinMessage {
	return WeixinMessage{
		MessageID:    id,
		FromUserID:   user,
		MessageType:  MessageTypeUser,
		MessageState: MessageStateFinish,
		ItemList:     []MessageItem{{Type: ItemTypeFile, FileItem: &FileItem{FileName: name}}},
	}
}

// 只有文件、还没等到说明 ⇒ 必须给足 attachment 窗口（摘掉 pendingHasFile 这条判定 ⇒ 掉回 40ms，本用例红）。
func TestFileWaitsForFollowUpText(t *testing.T) {
	oldDebounce := inboundDebounceMS.Load()
	oldAttachment := inboundAttachmentDebounce.Load()
	oldMax := inboundMaxBatch.Load()
	ConfigureInbound(40, 8, 5_000)
	defer func() {
		inboundDebounceMS.Store(oldDebounce)
		inboundAttachmentDebounce.Store(oldAttachment)
		inboundMaxBatch.Store(oldMax)
	}()

	m := testMonitor(t)
	m.pending["user-a"] = []pendingMessage{{Message: fileMessage(60, "user-a", "12月记账表.xlsx"), ArrivedAt: time.Now().UnixMilli()}}
	if _, result, wait := m.tryTakeBatch("user-a"); result != batchWait || wait < 4*time.Second {
		t.Fatalf("file-only result=%v wait=%s, want attachment grace window", result, wait)
	}
}

// 文件与说明同批到达时同样走 attachment 窗口，直到窗口到点才合并成一批派发。
func TestFileAndTextMergeInsideAttachmentWindow(t *testing.T) {
	oldDebounce := inboundDebounceMS.Load()
	oldAttachment := inboundAttachmentDebounce.Load()
	oldMax := inboundMaxBatch.Load()
	ConfigureInbound(40, 8, 5_000)
	defer func() {
		inboundDebounceMS.Store(oldDebounce)
		inboundAttachmentDebounce.Store(oldAttachment)
		inboundMaxBatch.Store(oldMax)
	}()

	m := testMonitor(t)
	m.pending["user-a"] = []pendingMessage{
		{Message: textMessage(61, "user-a", "把金额列改成人民币格式，合计算对"), ArrivedAt: time.Now().UnixMilli()},
		{Message: fileMessage(62, "user-a", "12月记账表.xlsx"), ArrivedAt: time.Now().UnixMilli()},
	}
	if _, result, wait := m.tryTakeBatch("user-a"); result != batchWait || wait < 4*time.Second {
		t.Fatalf("text+file result=%v wait=%s, want attachment window", result, wait)
	}

	// 到点后必须合成 1 批（只派发一次），而不是拆成两轮。
	m.pending["user-a"][0].ArrivedAt = time.Now().Add(-6 * time.Second).UnixMilli()
	m.pending["user-a"][1].ArrivedAt = time.Now().Add(-5 * time.Second).UnixMilli()
	batch, result, _ := m.tryTakeBatch("user-a")
	if result != batchReady {
		t.Fatalf("result=%v, want batchReady", result)
	}
	if len(batch.Messages) != 2 || len(m.pending["user-a"]) != 0 {
		t.Fatalf("batch=%d remaining=%d, want 一批两条", len(batch.Messages), len(m.pending["user-a"]))
	}
}

// 正对照（不许被 B10② 带歪）：纯图片＋文字仍走普通 debounce，
// 与 TestImageWaitsForFollowUpText 同一口径；若这条红了，说明文件判定误伤了图片分支。
func TestImagePlusTextStillUsesNormalDebounce(t *testing.T) {
	oldDebounce := inboundDebounceMS.Load()
	oldAttachment := inboundAttachmentDebounce.Load()
	oldMax := inboundMaxBatch.Load()
	ConfigureInbound(40, 8, 5_000)
	defer func() {
		inboundDebounceMS.Store(oldDebounce)
		inboundAttachmentDebounce.Store(oldAttachment)
		inboundMaxBatch.Store(oldMax)
	}()

	m := testMonitor(t)
	m.pending["user-a"] = []pendingMessage{
		{Message: imageMessage(63, "user-a"), ArrivedAt: time.Now().UnixMilli()},
		{Message: textMessage(64, "user-a", "这张图里是什么"), ArrivedAt: time.Now().UnixMilli()},
	}
	if _, result, wait := m.tryTakeBatch("user-a"); result != batchWait || wait > 100*time.Millisecond {
		t.Fatalf("image+text result=%v wait=%s, want normal debounce", result, wait)
	}
}

// 没有附件的普通文字批不许被拖进 attachment 窗口（否则每轮白等 5 秒）。
func TestPlainTextBatchKeepsNormalDebounce(t *testing.T) {
	oldDebounce := inboundDebounceMS.Load()
	oldAttachment := inboundAttachmentDebounce.Load()
	oldMax := inboundMaxBatch.Load()
	ConfigureInbound(40, 8, 5_000)
	defer func() {
		inboundDebounceMS.Store(oldDebounce)
		inboundAttachmentDebounce.Store(oldAttachment)
		inboundMaxBatch.Store(oldMax)
	}()

	m := testMonitor(t)
	m.pending["user-a"] = []pendingMessage{{Message: textMessage(65, "user-a", "在吗"), ArrivedAt: time.Now().UnixMilli()}}
	if _, result, wait := m.tryTakeBatch("user-a"); result != batchWait || wait > 100*time.Millisecond {
		t.Fatalf("text-only result=%v wait=%s, want normal debounce", result, wait)
	}
}
