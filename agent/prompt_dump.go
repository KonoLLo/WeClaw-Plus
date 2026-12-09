package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// budgetClassKey 把 messaging 判定的预算档位（chat／gate）带进实发 dump。
// 档位在 messaging 侧按本轮原话判定；agent 只负责如实记录，不复算。
type budgetClassKey struct{}

// WithBudgetClass 由调用方在进入 ChatWithPersona 前挂到 ctx 上。
func WithBudgetClass(ctx context.Context, class string) context.Context {
	if strings.TrimSpace(class) == "" {
		return ctx
	}
	return context.WithValue(ctx, budgetClassKey{}, class)
}

// BudgetClassFromContext 读不到时返回空串（dump 里就是“该出口不适用”）。
func BudgetClassFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	class, _ := ctx.Value(budgetClassKey{}).(string)
	return class
}

// promptDumpEnabled **默认关**，只认显式 `WECLAW_PROMPT_DUMP=1`（B6 硬约束）。
// 原因：工具轮一次聊天实发 6~31 次（含重试），默认开会把上线当轮的取证信噪比打没、
// 严重时刷爆日志盘；要看实发串必须显式开。
func promptDumpEnabled() bool {
	return strings.TrimSpace(os.Getenv("WECLAW_PROMPT_DUMP")) == "1"
}

// 单进程/单会话条数上限：开 dump 时也不允许无界增长。
// 单会话 64 覆盖"5 轮工具 + 重试"的量级（实测一次聊天 6~31 次实发）；
// 进程 2048 给多账号/多会话留余量，同时在磁盘上仍是可预期的上界。
const (
	dumpMaxRecordsTotal           = 2048
	dumpMaxRecordsPerConversation = 64
)

var dumpCounters = struct {
	sync.Mutex
	total      int
	perConv    map[string]int
	suppressed map[string]int
}{perConv: make(map[string]int), suppressed: make(map[string]int)}

func dumpQuotaAvailable(conversationID string) bool {
	dumpCounters.Lock()
	defer dumpCounters.Unlock()
	if dumpCounters.total >= dumpMaxRecordsTotal || dumpCounters.perConv[conversationID] >= dumpMaxRecordsPerConversation {
		dumpCounters.suppressed[conversationID]++
		log.Printf("DUMP_TRUNCATED n=%d conversation=%s", dumpCounters.suppressed[conversationID], conversationID)
		return false
	}
	dumpCounters.total++
	dumpCounters.perConv[conversationID]++
	return true
}

// resetDumpCountersForTest 仅供测试：上限是进程级，用例间必须重置。
func resetDumpCountersForTest() {
	dumpCounters.Lock()
	dumpCounters.total = 0
	dumpCounters.perConv = make(map[string]int)
	dumpCounters.suppressed = make(map[string]int)
	dumpCounters.Unlock()
}

// promptDumpDir 落盘目录：默认 ~/.weclaw/prompt-dump，可用 WECLAW_PROMPT_DUMP_DIR 覆盖。
// 绝不写源码树、绝不写数据库。
func promptDumpDir() string {
	if dir := strings.TrimSpace(os.Getenv("WECLAW_PROMPT_DUMP_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".weclaw", "prompt-dump")
}

type promptDumpSegment struct {
	Index     int    `json:"index"`
	Role      string `json:"role"`
	Bytes     int    `json:"bytes"`
	EstTokens int    `json:"est_tokens"`
	SHA256    string `json:"sha256"`
	Text      string `json:"text"`
}

type promptDumpRecord struct {
	Time               string              `json:"time"`
	ConversationSHA256 string              `json:"conversation_sha256"`
	Model              string              `json:"model"`
	SegmentCount       int                 `json:"segment_count"`
	Segments           []promptDumpSegment `json:"segments"`
	WholeSHA256        string              `json:"whole_sha256"`
	WholeBytes         int                 `json:"whole_bytes"`
	EstimateSystemSHA  string              `json:"estimate_system_sha256"`
	SentSystemSHA      string              `json:"sent_system_sha256"`
	EstimateEqualsSent bool                `json:"estimate_equals_sent"`
	// 批 8：快照标识。快照不是 system 段，而是拼进**最后一条 user 段**的前缀
	// （messaging/handler.go 的 message = snapshot + 换行换行 + message），
	// 所以 SentSystemSHA / EstimateEqualsSent **看不到它**——排查「她有没有生活事实」
	// 时只看 system 字段会误判成「没进」。这两个字段把快照单独标出来。
	SentUserTextSHA        string `json:"sent_user_text_sha256"`
	UserHasSnapshotSegment bool   `json:"user_has_snapshot_segment"`
	// 批 13B R-1：system 段的身份来自哪一份（adapted／legacy_persona_raw／none）。
	// ⚠ 这个字段只描述 **system 段**，不代表快照节（那条在 user 前缀里，见 A9）。
	IdentitySource string `json:"identity_source"`
	// B6-b1／B7-lite：本轮快照预算档位（chat／gate），由 messaging 经 ctx 传入。
	BudgetClass string `json:"budget_class"`
	// B6：dump 点从"装配处"搬到"真正离开进程那一刻"（doComplete / doAnthropicComplete）。
	// 这三个字段标明这次实发属于哪个出口、第几轮，以及**序列化后真正发出的 bytes** 的指纹。
	Exit       string `json:"exit"`
	Round      int    `json:"round"`
	BodySHA256 string `json:"body_sha256"`
	BodyBytes  int    `json:"body_bytes"`
}

func dumpContentString(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	data, err := json.Marshal(content)
	if err != nil {
		return ""
	}
	return string(data)
}

func dumpSHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// outboundCanonical 是"实际发出去的那串字符"的规范形式：role + NUL + content + NUL。
// completeOnce 序列化用的就是这批 messages（model/max_tokens/tools 是外层字段，不含密钥）。
func outboundCanonical(messages []ChatMessage) string {
	var builder strings.Builder
	for _, message := range messages {
		builder.WriteString(message.Role)
		builder.WriteByte(0)
		builder.WriteString(dumpContentString(message.Content))
		builder.WriteByte(0)
	}
	return builder.String()
}

// sentPersonaSystem 从**装配结果**里读回实际发送的人设 system 段，
// 刻意不复用估算那一行的变量：估算与发送一旦分叉，dump 会如实记下两者 sha 不等。
func sentPersonaSystem(messages []ChatMessage) string {
	for _, message := range messages {
		if message.Role != "system" {
			continue
		}
		text := dumpContentString(message.Content)
		if strings.HasPrefix(text, summarySystemPrefix) {
			continue
		}
		return text
	}
	return ""
}

// sentUserText 返回本轮最后一条 user 段的文本（快照就在这条里）以及**是否存在 user 段**。
// 纯函数，形态与 sentPersonaSystem 对称；找不到 user 段返回 ("", false)。
//
// ⚠ 批 11：必须连「有没有 user 段」一起返回，不能只返回文本。
// 「user 段文本为空」与「根本没有 user 段」在文本上**同形**（都是 ""），
// 只判文本会把「没数据」写成 sha256("")＝e3b0c442… 伪装成「有值」。
func sentUserText(messages []ChatMessage) (string, bool) {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != "user" {
			continue
		}
		return dumpContentString(messages[i].Content), true
	}
	return "", false
}

// userTextHasSnapshot 判断 user 段里有没有 OXYZ 快照节。
//
// ⚠ 这是**近似判据**，不是精确识别。边界（批 8 补件四要求写明）：
//
//	判据：user 文本**必须以 "【" 起始**（快照总是被拼在 user 段最开头，见
//	messaging/handler.go 的 message = snapshot + 两个换行 + message），
//	且第一个 "【…】" 块内含 "Y:心情" 或 "O:"。
//
//	· **假阳（无法根除）**：用户正文自己以「【Y:心情…】」开头时会被判成有快照。
//	  要根除必须给实发串加标记，那会改实发内容——本批不做（也不该做）。
//	  出现条件：用户恰好用中文方括号 + "Y:心情"/"O:" 开头写正文。
//	· **假阴（不会误判成"没快照"）**：快照被 assembleSnapshot 的预算整段丢弃时，
//	  user 段不以 "【" 起始 ⇒ 判 false —— 这与"快照真的没进"一致，**不是误报**。
//	· 旧判据 `Contains("【") && Contains("Y:心情")` 更宽：正文里任意位置出现
//	  「【…Y:心情…】」都会假阳，故本版锚定到开头。
func userTextHasSnapshot(text string) bool {
	if !strings.HasPrefix(text, "【") {
		return false
	}
	end := strings.Index(text, "】")
	if end < 0 {
		return false
	}
	head := text[:end]
	return strings.Contains(head, "Y:心情") || strings.Contains(head, "O:")
}

// dumpSentMeta 描述一次**真正发出**的请求：哪个出口、第几轮、用哪批 messages。
// EstimateSystem 只在预算装配路径有值（用于 estimate==sent 对齐判据）；空＝该出口不适用。
type dumpSentMeta struct {
	ConversationID string
	Round          int
	Exit           string
	Messages       []ChatMessage
	EstimateSystem string
	BudgetClass    string
}

// dumpSentRequest 是 dump 的唯一生产者：在 doComplete / doAnthropicComplete 里、
// 发出请求前调用。body 是**已经序列化、马上要离开进程的 bytes**。
// best-effort：任何失败都不得影响聊天主链路。
func (a *HTTPAgent) dumpSentRequest(meta dumpSentMeta, body []byte) {
	if !promptDumpEnabled() {
		return
	}
	if !dumpQuotaAvailable(meta.ConversationID) {
		return
	}
	dir := promptDumpDir()
	if dir == "" {
		return
	}
	record := promptDumpRecord{
		Time:               time.Now().Format("2006-01-02 15:04:05"),
		ConversationSHA256: dumpSHA256(meta.ConversationID),
		Model:              a.currentModel(),
		SegmentCount:       len(meta.Messages),
		IdentitySource:     a.systemIdentitySource(meta.ConversationID),
		Exit:               meta.Exit,
		Round:              meta.Round,
		BudgetClass:        meta.BudgetClass,
		BodySHA256:         dumpSHA256(string(body)),
		BodyBytes:          len(body),
	}
	for index, message := range meta.Messages {
		text := dumpContentString(message.Content)
		record.Segments = append(record.Segments, promptDumpSegment{
			Index:     index,
			Role:      message.Role,
			Bytes:     len(text),
			EstTokens: estimateContentTokens(message.Content),
			SHA256:    dumpSHA256(text),
			Text:      text,
		})
	}
	// 批 8 补件一：最后一条 user 段的文本**必须走 sentUserText**（真生产读者）。
	// 批 11：本轮**没有 user 段**时 SentUserTextSHA 必须是空串，不得写 sha256("")。
	lastUserText, hasUserSegment := sentUserText(meta.Messages)
	if hasUserSegment {
		record.SentUserTextSHA = dumpSHA256(lastUserText)
	}
	record.UserHasSnapshotSegment = userTextHasSnapshot(lastUserText)
	canonical := outboundCanonical(meta.Messages)
	record.WholeSHA256 = dumpSHA256(canonical)
	record.WholeBytes = len(canonical)
	sent := sentPersonaSystem(meta.Messages)
	record.SentSystemSHA = dumpSHA256(sent)
	if meta.EstimateSystem != "" {
		record.EstimateSystemSHA = dumpSHA256(meta.EstimateSystem)
		record.EstimateEqualsSent = meta.EstimateSystem == sent
	}

	data, err := json.Marshal(record)
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	file, err := os.OpenFile(filepath.Join(dir, "prompt-dump.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
}
