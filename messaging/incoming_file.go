package messaging

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/google/uuid"
)

const (
	incomingTextMaxBytes    = 256 << 10 // read at most 256 KiB of a text file
	incomingTextMaxChars    = 60000     // and at most 60k characters
	pendingIncomingTTL      = 30 * time.Minute
	recentFileFallbackAge   = 30 * time.Minute
	legacyIncomingAccountID = 1

	// defaultIncomingFileWait 与 ilink 的 attachment_debounce 默认值同源（5000ms）：
	// 现网实测同批文件比文字晚落盘约 1 秒，旧的 2s 窗口既短于落盘、又与合并窗口不同源。
	defaultIncomingFileWait = 5 * time.Second
	maxIncomingFileWait     = 15 * time.Second
)

// incomingFileWaitMS 是回捞窗口的毫秒值，可由 ConfigureIncomingFileWait 与
// config.inbound.attachment_debounce_ms 对齐；未配置时用默认 5s。
var incomingFileWaitMS atomic.Int64

func init() { incomingFileWaitMS.Store(defaultIncomingFileWait.Milliseconds()) }

// ConfigureIncomingFileWait aligns the in-handler recovery window with the
// monitor's attachment debounce so one knob describes "how long we wait for an
// upload to land". Non-positive values restore the default.
func ConfigureIncomingFileWait(d time.Duration) {
	if d <= 0 {
		d = defaultIncomingFileWait
	}
	if d > maxIncomingFileWait {
		d = maxIncomingFileWait
	}
	incomingFileWaitMS.Store(int64(d / time.Millisecond))
	log.Printf("[handler] incoming file wait window=%s", d)
}

func pendingIncomingWait() time.Duration {
	if ms := incomingFileWaitMS.Load(); ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return defaultIncomingFileWait
}

type pendingIncomingFile struct {
	Name      string
	Path      string
	Content   string
	Kind      string // "" = plain text, "word", "excel"
	ReadErr   string // friendly reason when Word/Excel extraction failed
	Truncated bool
	Received  time.Time
}

var textFileExts = map[string]bool{
	".txt": true, ".text": true, ".md": true, ".markdown": true,
	".go": true, ".py": true, ".js": true, ".mjs": true, ".cjs": true,
	".ts": true, ".tsx": true, ".jsx": true, ".vue": true, ".svelte": true,
	".json": true, ".jsonc": true, ".yaml": true, ".yml": true, ".toml": true,
	".ini": true, ".cfg": true, ".conf": true, ".env": true,
	".sh": true, ".bash": true, ".zsh": true, ".ps1": true, ".bat": true, ".cmd": true,
	".c": true, ".h": true, ".cc": true, ".cpp": true, ".cxx": true, ".hpp": true,
	".java": true, ".kt": true, ".kts": true, ".rs": true, ".rb": true, ".php": true,
	".swift": true, ".sql": true, ".html": true, ".htm": true, ".css": true,
	".scss": true, ".less": true, ".xml": true, ".csv": true, ".tsv": true,
	".log": true, ".diff": true, ".patch": true, ".gitignore": true, ".dockerignore": true,
}

var binaryFileExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".bmp": true, ".ico": true, ".pdf": true, ".doc": true, ".docx": true,
	".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true, ".zip": true,
	".gz": true, ".tar": true, ".7z": true, ".rar": true, ".mp3": true,
	".wav": true, ".amr": true, ".silk": true, ".mp4": true, ".mov": true,
	".avi": true, ".mkv": true, ".exe": true, ".dll": true, ".so": true,
	".bin": true, ".class": true, ".jar": true, ".wasm": true,
}

// isTextFile decides whether an inbound file's body is worth passing to the
// model. Known source extensions win; unknown ones are sniffed for UTF-8 text.
func isTextFile(name string, data []byte) bool {
	ext := strings.ToLower(filepath.Ext(name))
	if binaryFileExts[ext] {
		return false
	}
	if textFileExts[ext] {
		return true
	}
	switch strings.ToLower(filepath.Base(name)) {
	case "makefile", "dockerfile", ".gitignore", ".env", ".editorconfig":
		return true
	}
	return looksLikeUTF8Text(data)
}

func looksLikeUTF8Text(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return false
	}
	printable := 0
	for _, r := range string(data) {
		if r == '\n' || r == '\r' || r == '\t' || r >= 0x20 {
			printable++
		}
	}
	total := utf8.RuneCount(data)
	return total > 0 && printable*10 >= total*9
}

// decodeIncomingText returns the file body, capped so one upload cannot blow up
// the prompt. The bool reports truncation.
func decodeIncomingText(data []byte) (string, bool) {
	truncated := false
	raw := data
	if len(raw) > incomingTextMaxBytes {
		raw = raw[:incomingTextMaxBytes]
		truncated = true
	}
	raw = bytes.ToValidUTF8(raw, []byte(""))
	s := strings.TrimPrefix(string(raw), "\ufeff")
	if runes := []rune(s); len(runes) > incomingTextMaxChars {
		s = string(runes[:incomingTextMaxChars])
		truncated = true
	}
	return s, truncated
}

// handleIncomingFile saves an upload to the workspace and remembers its text so
// the next question about it can reach an HTTP model, which has no filesystem
// access of its own.
func (h *Handler) handleIncomingFile(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, fileItem *ilink.FileItem, ack bool) {
	clientID := NewClientID()
	userID := h.dataUser(msg.FromUserID)
	saveDir := h.mediaSaveDirForUser(userID)
	// B10③：回捞窗口只在"这个用户确实有一个文件正在落盘"时才等（见
	// attachPendingIncomingFile），否则摘掉关键词闸之后每轮普通聊天都会白等。
	releaseInFlight := h.markIncomingFileInFlight(userID)
	defer releaseInFlight()
	log.Printf("[handler] received file %q from %s, saving to %s", fileItem.FileName, msg.FromUserID, saveDir)

	if fileItem.Media == nil || (fileItem.Media.EncryptQueryParam == "" && fileItem.Media.FullURL == "") {
		log.Printf("[handler] file has no media info from %s", msg.FromUserID)
		if ack {
			_ = SendTextReply(ctx, client, msg.FromUserID, "这个文件没有下载信息，我收不到。再发一次试试。", msg.ContextToken, clientID)
		}
		return
	}

	data, err := DownloadMediaInfo(ctx, fileItem.Media, "")
	if err != nil {
		log.Printf("[handler] failed to download file from %s: %v", msg.FromUserID, err)
		if ack {
			_ = SendTextReply(ctx, client, msg.FromUserID, h.personaWrap(ctx, msg.FromUserID, "文件没接住，再发一次试试？"), msg.ContextToken, clientID)
		}
		return
	}

	displayName := strings.TrimSpace(fileItem.FileName)
	if displayName == "" {
		displayName = "未命名文件"
	}
	fileName := sanitizeIncomingFileName(fileItem.FileName)
	if fileName == "" {
		fileName = fmt.Sprintf("file_%s", time.Now().Format("20060102-150405"))
	}
	fileName = fmt.Sprintf("%s_%s_%s", time.Now().Format("150405"), uuid.New().String()[:8], fileName)
	filePath := filepath.Join(saveDir, fileName)

	writeFile := func() error {
		if err := os.MkdirAll(saveDir, 0o755); err != nil {
			return err
		}
		file, err := os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if _, err := file.Write(data); err != nil {
			file.Close()
			_ = os.Remove(filePath)
			return err
		}
		if err := file.Close(); err != nil {
			_ = os.Remove(filePath)
			return err
		}
		return nil
	}
	if manager := h.StorageManager(); manager != nil {
		err = manager.WriteWithQuota(h.AccountID(), int64(len(data))+8192, writeFile)
	} else {
		err = writeFile()
	}
	if err != nil {
		log.Printf("[handler] failed to save incoming file: %v", err)
		if ack {
			_ = SendTextReply(ctx, client, msg.FromUserID, h.personaWrap(ctx, msg.FromUserID, "文件没存下来，再发一次试试？"), msg.ContextToken, clientID)
		}
		return
	}

	if err := chownGeneratedAccountFile(h.AccountID(), filePath); err != nil {
		log.Printf("[handler] failed to assign incoming file owner: %v", err)
		return
	}

	sidecarPath := filePath + ".sidecar.md"
	sidecarContent := fmt.Sprintf("---\nid: %s\nfrom_user_id: %s\nmessage_id: %d\n---\n", uuid.New().String(), userID, msg.MessageID)
	if err := os.WriteFile(sidecarPath, []byte(sidecarContent), 0o644); err != nil {
		log.Printf("[handler] failed to write sidecar: %v", err)
	} else if err := chownGeneratedAccountFile(h.AccountID(), sidecarPath); err != nil {
		log.Printf("[handler] failed to assign sidecar owner: %v", err)
	}

	textFile := isTextFile(displayName, data)
	extraction := extractIncomingContent(displayName, data)
	content := extraction.Content
	truncated := extraction.Truncated
	kind := extraction.Kind
	encodingProblem := extraction.EncodingProblem
	readErr := ""
	if extraction.Err != nil {
		readErr = officeReadError(kind)
		log.Printf("[handler] failed to extract %s body: %v", kind, extraction.Err)
	}
	empty := readErr == "" && content == "" && (kind != "" || (textFile && !encodingProblem))

	log.Printf("[handler] saved incoming file to %s (%d bytes, text=%t, kind=%q, encoding_error=%t, read_error=%t, chars=%d, truncated=%t)", filePath, len(data), textFile, kind, encodingProblem, readErr != "", utf8.RuneCountInString(content), truncated)
	rememberInboundMedia(client.BotID(), msg, filePath, mime.TypeByExtension(filepath.Ext(displayName)), displayName)

	h.pendingFiles.Store(userID, pendingIncomingFile{
		Name:      displayName,
		Path:      filePath,
		Content:   content,
		Kind:      kind,
		ReadErr:   readErr,
		Truncated: truncated,
		Received:  time.Now(),
	})

	// B10④（P1-66）：上传本身就是一个回合事件，以前它既不写 chat_session_messages
	// 也不登记 artifacts（现网该回合 0 行、artifacts 恒 0 行）⇒ 跨回合她完全不记得
	// 收过这个文件，用户只能重发。登记后 /产物 能列出、/发我 能原样回发。
	h.registerArtifact(userID, filePath, "upload")
	uploadLine := formatIncomingUploadLine(displayName, len(data), kind, content, readErr)

	if !ack {
		// 同一条消息带了文字说明时不再单独发 ack：那句话会和正文一起进本轮 prompt，
		// 由聊天回合自己写回历史。这里只把"收到文件"这条事实落库。
		h.recordChatSessionTurn(userID, h.chatSessionForOutbound(userID, uploadLine), uploadLine, "")
		return
	}

	var reply string
	ext := strings.ToLower(filepath.Ext(displayName))
	switch {
	case readErr != "":
		reply = fmt.Sprintf("收到《%s》（%s），%s。", displayName, formatIncomingSize(len(data)), readErr)
	case empty && kind != "":
		reply = fmt.Sprintf("收到《%s》（%s），但里面没读到文字（可能是空文档，或只有图片/图表）。", displayName, formatIncomingSize(len(data)))
	case empty:
		reply = fmt.Sprintf("收到《%s》，但文件里是空的。", displayName)
	case content != "" && truncated && kind != "":
		reply = fmt.Sprintf("收到《%s》（%s），%s比较长，我先读了前 %d 字。", displayName, formatIncomingSize(len(data)), officeKindLabel(kind), incomingTextMaxChars)
	case content != "" && truncated:
		reply = fmt.Sprintf("收到《%s》（%s），文件比较长，我先读了前 %d 字。", displayName, formatIncomingSize(len(data)), incomingTextMaxChars)
	// B10⑤：旧文案「Excel 已经读进来了」兜不了——内容当时只活在内存里 30 分钟，
	// 下一回合她就"没收过文件"了（现网实拍）。现在改成只说这一轮结构上兑现得了的事：
	// 读没读出来、读出多少，落库与登记由上面两步保证。
	case content != "" && kind != "":
		reply = fmt.Sprintf("收到《%s》（%s），%s我读出来了，共 %d 字。直接说要看哪几行、改哪里就行。", displayName, formatIncomingSize(len(data)), officeKindLabel(kind), utf8.RuneCountInString(content))
	case content != "":
		reply = fmt.Sprintf("收到《%s》（%s），正文我读出来了，共 %d 字。直接说要看哪几行、改哪里就行。", displayName, formatIncomingSize(len(data)), utf8.RuneCountInString(content))
	case encodingProblem:
		reply = fmt.Sprintf("收到《%s》（%s），但这不是 UTF-8 编码，我读出来是乱码。用记事本另存为 UTF-8 再发一次吧。", displayName, formatIncomingSize(len(data)))
	case ext == ".zip":
		reply = fmt.Sprintf("收到《%s》（%s）。回复 /vibe <需求> 可以把它导入 Vibe 项目目录。", displayName, formatIncomingSize(len(data)))
	case ext == ".doc":
		reply = fmt.Sprintf("收到《%s》（%s），这是旧版 Word（.doc）格式，我读不了。用 Office/WPS 另存为 .docx 再发一次。", displayName, formatIncomingSize(len(data)))
	case ext == ".xls":
		reply = fmt.Sprintf("收到《%s》（%s），这是旧版 Excel（.xls）格式，我读不了。用 Office/WPS 另存为 .xlsx 再发一次。", displayName, formatIncomingSize(len(data)))
	case ext == ".pdf":
		reply = fmt.Sprintf("收到《%s》（%s），PDF 我不支持。先转成 .docx 或 txt 再发一次。", displayName, formatIncomingSize(len(data)))
	default:
		reply = fmt.Sprintf("收到《%s》（%s），已经存到服务器。这类文件我读不了正文；如果是代码或文本，另存为 txt 或代码文件再发一次。", displayName, formatIncomingSize(len(data)))
	}
	reply = h.personaWrap(ctx, msg.FromUserID, reply)
	if err := SendTextReply(ctx, client, msg.FromUserID, reply, msg.ContextToken, clientID); err != nil {
		log.Printf("[handler] failed to send file ack to %s: %v", msg.FromUserID, err)
	}
	// 屏幕上说过的这句必须进历史，否则下一轮她不知道自己刚回过"收到了"（B12 同族）。
	h.recordChatSessionTurn(userID, h.chatSessionForOutbound(userID, uploadLine), uploadLine, reply)
}

// ingestBatchFiles 先落同一批里"光有文件、没带说明"的消息，把纯文字消息留下继续派发
// （B10②，P1-66）。
//
// 旧形状：批量里出现文件就整批退回逐条处理（batchNeedsSequential），文字排在前就先
// 变成一轮没有正文的问答，文件随后单独 ack 一次 —— 同一条"把金额列改成人民币格式"
// 既丢了正文又被拆成两轮。先落文件再派发文字，一轮就带上正文。
//
// 全批都是文件时原样返回：那时没有文字可合并，每条仍要各自 ack。
func (h *Handler) ingestBatchFiles(ctx context.Context, client *ilink.Client, msgs []ilink.WeixinMessage) []ilink.WeixinMessage {
	fileIdx := make([]int, 0, len(msgs))
	textIdx := make([]int, 0, len(msgs))
	for i, msg := range msgs {
		file := extractFile(msg)
		switch {
		case file == nil:
			textIdx = append(textIdx, i)
		case strings.TrimSpace(extractText(msg)) == "":
			fileIdx = append(fileIdx, i)
		default:
			// 文件与说明在同一条消息里：handleIncomingFile 本来就先于文字派发，无需重排。
			textIdx = append(textIdx, i)
		}
	}
	if len(fileIdx) == 0 || len(textIdx) == 0 {
		return msgs
	}
	for _, i := range fileIdx {
		msg := msgs[i]
		h.handleIncomingFile(ctx, client, msg, extractFile(msg), false)
	}
	log.Printf("[handler] pre-ingested %d file message(s) from %s before the batch text", len(fileIdx), h.dataUser(msgs[fileIdx[0]].FromUserID))
	rest := make([]ilink.WeixinMessage, 0, len(textIdx))
	for _, i := range textIdx {
		rest = append(rest, msgs[i])
	}
	return rest
}

// currentPendingIncomingFile returns the last upload for this user without
// consuming it. A retried or duplicated question must still see the body, and
// HTTP history alone is not enough when the first reply is slow or lost.
func (h *Handler) currentPendingIncomingFile(userID string) (pendingIncomingFile, bool) {
	v, ok := h.pendingFiles.Load(userID)
	if !ok {
		return pendingIncomingFile{}, false
	}
	p := v.(pendingIncomingFile)
	if time.Since(p.Received) > pendingIncomingTTL {
		h.pendingFiles.Delete(userID)
		return pendingIncomingFile{}, false
	}
	return p, true
}

// attachPendingIncomingFile folds the uploaded body into the question that
// follows it. HTTP agents only get text, so the body itself must travel with
// the prompt; agents with file tools get the path instead.
//
// B10①（P1-66）：这里原本先过一道 `looksLikeFileQuestion` 关键词表，命中才注入。
// 现网 12-09 19:23 实测漏掉真实措辞——「把金额列改成人民币格式，合计算对」一个词
// 都不沾 ⇒ 直接 return message，正文从未进 prompt，她说"你没发过文件"是真话。
// 现在只看"该用户有没有未过期的 pending 文件"，关键词表整张删除。
func (h *Handler) attachPendingIncomingFile(userID, agentType, message string) string {
	p, ok := h.currentPendingIncomingFile(userID)
	if !ok && h.incomingFileInFlight(userID) {
		// 文件正在下载时（同一条消息既有正文又有附件、或批量里文件排在文字之后）
		// 等一下落盘。摘掉关键词闸后这里对所有消息都成立，所以必须按"在途"进入，
		// 否则每轮普通聊天都要白等一个窗口。
		deadline := time.Now().Add(pendingIncomingWait())
		for time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			if p, ok = h.currentPendingIncomingFile(userID); ok {
				break
			}
		}
	}
	if !ok {
		// A restart or a lost in-memory entry should not hide a file that was
		// already saved; recover the newest matching upload from its sidecar.
		if p, ok = h.findRecentIncomingFile(userID); ok {
			h.pendingFiles.Store(userID, p)
		}
	}
	if !ok {
		return message
	}
	log.Printf("[handler] attaching uploaded file %q (%d chars) to question from %s", p.Name, utf8.RuneCountInString(p.Content), userID)
	return formatIncomingFilePrompt(p, agentType, message)
}

// markIncomingFileInFlight brackets the download+extract of one upload so the
// text that arrives alongside it waits for the body instead of answering
// without it. Keyed by the same scoped user as pendingFiles: one user's upload
// must not stall another user's turn. Returns the release func; calling it
// twice is harmless.
func (h *Handler) markIncomingFileInFlight(userID string) func() {
	h.incomingFiles.Store(userID, struct{}{})
	var once sync.Once
	return func() { once.Do(func() { h.incomingFiles.Delete(userID) }) }
}

func (h *Handler) incomingFileInFlight(userID string) bool {
	_, ok := h.incomingFiles.Load(userID)
	return ok
}

// findRecentIncomingFile recovers an upload saved by an earlier process. The
// sidecar written next to every file carries the sender, so one user cannot
// pick up another user's file.
// sidecarOwnerID parses the exact owner from the sidecar header. Matching the
// whole value avoids accepting a prefix of another user's ID.
func sidecarOwnerID(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "from_user_id:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "from_user_id:"))
		}
	}
	return ""
}

func (h *Handler) findRecentIncomingFile(userID string) (pendingIncomingFile, bool) {
	return h.findRecentIncomingFileWithExt(userID, "")
}

func (h *Handler) findRecentIncomingFileWithExt(userID, ext string) (pendingIncomingFile, bool) {
	baseDir := h.mediaSaveDir()
	dirs := []string{h.mediaSaveDirForUser(userID)}
	accountID, rawUserID, parseErr := store.ParseScopedUserID(userID)
	if parseErr != nil {
		accountID = legacyIncomingAccountID
		rawUserID = userID
	}
	if accountID == legacyIncomingAccountID && dirs[0] != baseDir {
		dirs = append(dirs, baseDir)
	}
	var best pendingIncomingFile
	var bestMod time.Time
	var barrier time.Time
	if value, ok := h.incomingBarrier.Load(userID); ok {
		barrier = value.(time.Time)
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".sidecar.md") {
				continue
			}
			if ext != "" && !strings.HasSuffix(strings.ToLower(strings.TrimSuffix(name, ".sidecar.md")), strings.ToLower(ext)) {
				continue
			}
			sidecarInfo, err := entry.Info()
			if err != nil || time.Since(sidecarInfo.ModTime()) > recentFileFallbackAge || (!barrier.IsZero() && sidecarInfo.ModTime().Before(barrier)) {
				continue
			}
			sidecar, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			body := string(sidecar)
			owner := sidecarOwnerID(body)
			ownerMatch := owner != "" && owner == userID
			if !ownerMatch && accountID == legacyIncomingAccountID && dir == baseDir {
				ownerMatch = owner != "" && owner == rawUserID
			}
			if !ownerMatch {
				continue
			}
			path := filepath.Join(dir, strings.TrimSuffix(name, ".sidecar.md"))
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() || time.Since(info.ModTime()) > recentFileFallbackAge || (!barrier.IsZero() && info.ModTime().Before(barrier)) {
				continue
			}
			if !info.ModTime().After(bestMod) {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			displayName := displayNameFromStoredFile(name)
			extraction := extractIncomingContent(displayName, data)
			// Images and videos also get sidecars for quote recall. They are not
			// text uploads, so a later "analyze this code" question must not pick
			// an old screenshot as its attachment.
			if ext == "" && extraction.Kind == "" && !isTextFile(displayName, data) {
				continue
			}
			readErr := ""
			if extraction.Err != nil {
				readErr = officeReadError(extraction.Kind)
			}
			best = pendingIncomingFile{
				Name:      displayName,
				Path:      path,
				Content:   extraction.Content,
				Kind:      extraction.Kind,
				ReadErr:   readErr,
				Truncated: extraction.Truncated,
				Received:  info.ModTime(),
			}
			bestMod = info.ModTime()
		}
	}
	return best, best.Path != ""
}

// displayNameFromStoredFile strips the HHMMSS_ prefix added to saved uploads.
func displayNameFromStoredFile(stored string) string {
	base := strings.TrimSuffix(filepath.Base(stored), ".sidecar.md")
	if len(base) > 7 && base[6] == '_' {
		digits := true
		for _, r := range base[:6] {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			return base[7:]
		}
	}
	return base
}

func formatIncomingFilePrompt(p pendingIncomingFile, agentType, message string) string {
	var b strings.Builder
	embed := strings.EqualFold(agentType, "http") && p.Content != ""
	fmt.Fprintf(&b, "[用户上传的文件：%s", p.Name)
	if name := officeKindName(p.Kind); name != "" {
		fmt.Fprintf(&b, "（%s）", name)
	}
	b.WriteString("]\n")
	if p.Kind == "word" || p.Kind == "excel" {
		fmt.Fprintf(&b, "原文件路径：%s\n需要修改原文件时，先调用 office_inspect，再用 office_apply_edits 另存副本；不要只根据正文摘要猜测格式。\n", p.Path)
	}
	if embed {
		if p.Truncated {
			b.WriteString("【文件较长，只读入了前面一部分】\n")
		}
		b.WriteString("--- 文件内容开始 ---\n")
		b.WriteString(p.Content)
		if !strings.HasSuffix(p.Content, "\n") {
			b.WriteString("\n")
		}
		b.WriteString("--- 文件内容结束 ---\n\n")
	} else {
		if p.Content == "" {
			if p.ReadErr != "" {
				fmt.Fprintf(&b, "【%s；文件保存在服务器】\n", p.ReadErr)
			} else {
				b.WriteString("【我没有读到正文，文件保存在服务器】\n")
			}
		}
		fmt.Fprintf(&b, "路径：%s\n\n", p.Path)
	}
	b.WriteString(message)
	return b.String()
}

// formatIncomingUploadLine 是文件回合写进 chat_session_messages 的那条用户行。
//
// 只写"收过一个什么文件"这一事实，不写正文：几十 KB 的表格灌进历史会顶穿
// HistoryBudgetTokens=16000（用户定过的常量，本批不动）。跨回合真要引用正文，
// 走 pendingFiles 或 findRecentIncomingFile 从 sidecar 重新提取。
func formatIncomingUploadLine(name string, size int, kind, content, readErr string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[用户上传了文件《%s》（%s", name, formatIncomingSize(size))
	if kind != "" {
		fmt.Fprintf(&b, "，%s", officeKindLabel(kind))
	}
	b.WriteString("）")
	switch {
	case readErr != "":
		b.WriteString("，正文没读出来")
	case content != "":
		fmt.Fprintf(&b, "，正文已读入 %d 字", utf8.RuneCountInString(content))
	default:
		b.WriteString("，里面没有文字")
	}
	b.WriteString("]")
	return b.String()
}

func formatIncomingSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fK", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/(1024*1024))
	}
}
