package messaging

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 屏幕层批 1/2 三条真缺陷的回归针（2026-12-05）。
// 1) 引导文案不得再教用户发被闸门拒掉的英文名；
// 2) /继续会话 的纯数字参考按列表序号解释；
// 3) 普通聊天走 deliverTaskResult 链也必须累计出站计数，写失败要落日志。

func newScreenDefectHandler(t *testing.T) (*Handler, *store.DB) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetDefaultAgent("default", &identityAgentStub{})
	h.SetSessionStore(db)
	h.SetUsageStore(db)
	return h, db
}

func TestSessionGuidanceUsesChineseAliases(t *testing.T) {
	h, _ := newScreenDefectHandler(t)

	replies := map[string]string{
		"new":    h.startNewChatSession("user"),
		"list":   h.listChatSessions("user"),
		"resume": h.resumeChatSession("user", ""),
	}
	for name, reply := range replies {
		if !strings.Contains(reply, "/继续会话") {
			t.Fatalf("%s 引导文案没有教 /继续会话：%q", name, reply)
		}
		for _, blocked := range []string{"/sessions", "/resume"} {
			if strings.Contains(reply, blocked) {
				t.Fatalf("%s 引导文案仍在教被闸门拒掉的 %s：%q", name, blocked, reply)
			}
		}
	}
}

func TestResumeChatSessionByNumericIndex(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	// Match handleSessionCommand: the data layer receives a bound, scoped user.
	user := h.dataUser("user")
	accountID := h.AccountID()

	first, err := db.CreateChatSession(accountID, user, "第一个")
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	time.Sleep(1100 * time.Millisecond)
	second, err := db.CreateChatSession(accountID, user, "第二个")
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	for _, text := range []string{"二-1", "二-2"} {
		if err := db.AppendChatSessionMessage(accountID, second.ID, "user", text); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := db.CreateChatSession(accountID, user, "第三个"); err != nil {
		t.Fatalf("create third: %v", err)
	}

	sessions, err := db.ListChatSessions(accountID, user, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(sessions) != 3 || sessions[1].ID != second.ID || sessions[2].ID != first.ID {
		t.Fatalf("列表顺序不符合预期：%+v", sessions)
	}

	reply := h.resumeChatSession(user, "2")
	want := "已回到会话 " + chatSessionRef(second.ID) + "（2 条消息），直接接着说就行。"
	if reply != want {
		t.Fatalf("/继续会话 2 没有按序号命中第二个会话：got %q want %q", reply, want)
	}
}

// TestUserGuidanceAvoidsBlockedGatewayNames 静态扫描用户可见引导串：
// 文案里出现的命令名必须能过 legacyOnlyCommands 闸门（或被 /文件 包一层）。
func TestUserGuidanceAvoidsBlockedGatewayNames(t *testing.T) {
	files := []string{
		"knowledge.go", "artifact_manager.go", "undo_command.go", "vibe.go",
		"image_command.go", "reminder_command.go", "search_engine_command.go",
		"voice_command.go", "sessions.go", "account_command.go", "jobs_command.go",
		"cron_commands.go", "mod_command.go", "persona_command.go", "search_command.go",
	}
	blocked := []string{
		"/model", "/persona", "/sessions", "/resume", "/jobs", "/cron", "/kb",
		"/artifacts", "/undo", "/export", "/search", "/image", "/video", "/accounts",
		"/资料", "/产物", "/撤销", "/导出", "/定时", "/音色", "/图 ",
	}
	guidanceMarkers := []string{"SendTextReply", "SendMarkdownReply", "append(lines", "guidance +=", `return "`, `reply = "`, `notice +=`}
	scanned, sawFixed := 0, false
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		for lineNo, line := range strings.Split(string(raw), "\n") {
			marker := false
			for _, m := range guidanceMarkers {
				if strings.Contains(line, m) {
					marker = true
					break
				}
			}
			if !marker {
				continue
			}
			scanned++
			if strings.Contains(line, "/文件 资料 add") {
				sawFixed = true
			}
			for _, b := range blocked {
				if strings.Contains(line, b) {
					t.Fatalf("%s:%d 引导串仍在教被闸门拒掉的 %s：%s", name, lineNo+1, b, strings.TrimSpace(line))
				}
			}
		}
	}
	if scanned < 20 || !sawFixed {
		t.Fatalf("扫描没有真的读到文案（scanned=%d sawFixed=%v）", scanned, sawFixed)
	}
}

func newDeliveryHandler(t *testing.T) (*Handler, *store.DB, *TaskCenter) {
	t.Helper()
	h, db := newScreenDefectHandler(t)
	center := NewTaskCenter(db)
	h.SetTaskCenter(center)
	return h, db, center
}

func assertOutboundCounter(t *testing.T, h *Handler, db *store.DB, kind string, want int64) {
	t.Helper()
	day := time.Now().In(h.timeLocation()).Format("2006-01-02")
	got, err := db.AccountCounter(day, h.AccountID(), "outbound."+kind)
	if err != nil {
		t.Fatalf("读 %s 计数: %v", kind, err)
	}
	if got != want {
		t.Fatalf("outbound.%s=%d，want %d", kind, got, want)
	}
}

func TestDeliverChatTaskResultCountsOutbound(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("随便聊聊")
	userID := h.dataUser(msg.FromUserID)
	_, _, taskID := center.Begin(context.Background(), userID, "chat", "AI 回复", "{}", false, nil)

	h.deliverChatTaskResult(context.Background(), client, msg, "default", "你好呀", "cid", taskID)
	assertOutboundCounter(t, h, db, "text", 1)
}

func TestImageDeliveryCountsOutbound(t *testing.T) {
	h, db, _ := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	var media *httptest.Server
	media = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfake"))
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"url":"`+media.URL+`/img.png"}]}`)
	}))
	defer media.Close()
	h.SetImageGen(agent.NewImageGen(media.URL, "", "cogview-3", 5*time.Second))

	h.handleImageRequest(context.Background(), client, plainUserMessage("/画图 一只猫"), "一只猫", "", "cid")
	// 本机回环地址会被媒体安全策略拦掉，媒体本身不计；这里验的是调用点把
	// 真计数器交给了投递链（文本已发成功即记账）。
	assertOutboundCounter(t, h, db, "text", 1)
}

func TestVideoDeliveryCountsOutbound(t *testing.T) {
	h, db, _ := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	var media *httptest.Server
	media = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("fake-mp4-bytes"))
			return
		}
		_, _ = io.WriteString(w, `{"video_result":[{"url":"`+media.URL+`/out.mp4"}]}`)
	}))
	defer media.Close()
	h.SetVideoGen(agent.NewVideoGen(media.URL, "", "cogvideox", 5*time.Second))

	h.handleVideoRequest(context.Background(), client, plainUserMessage("/视频 海边日落"), "海边日落", "", "cid")
	assertOutboundCounter(t, h, db, "text", 1)
}

func TestResendJobCountsOutbound(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("补发")
	userID := h.dataUser(msg.FromUserID)
	_, finish, taskID := center.Begin(context.Background(), userID, "chat", "AI 回复", "{}", false, nil)
	finish(taskStatusSucceeded, nil)
	if err := center.SetDelivery(userID, taskID, taskDeliveryFailed, `{"text":"补发的正文"}`, "旧错误"); err != nil {
		t.Fatalf("SetDelivery: %v", err)
	}

	h.resendJob(context.Background(), client, msg, taskID, "cid", true)
	assertOutboundCounter(t, h, db, "text", 1)
}

// newFailingOutboundClient 起一个恒返 500 的 ilink server，模拟"即时那句发不出去"。
func newFailingOutboundClient(t *testing.T) *ilink.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	return ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: server.URL})
}

// assertNotQueued 断言补发队列里没有兜底文本：即时发送成功时不得再入队（D-2）。
func assertNotQueued(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(queueFilePath(t))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatalf("读队列失败：%v", err)
	}
	if strings.Contains(string(raw), agentRetryQueueText) {
		t.Fatalf("即时已成功却又入队（下次开口会双发）：%q", string(raw))
	}
}

// D-2 行为针：503 回合即时句发送成功 ⇒ 不入队；发送失败 ⇒ 入队。
func TestAgentErrorInstantSuccessDoesNotQueue(t *testing.T) {
	h := newAgentErrorHandler(t, &erroringAgent{})
	goodClient, probe := newOutboundClient(t)
	msg := plainUserMessage("你好")
	handled, _ := h.agentErrorReply(context.Background(), goodClient, msg, agentErrorPointDefaultAgent,
		&agent.HTTPStatusError{Status: 503})
	if !handled {
		t.Fatal("503 应被 agentErrorReply 处理")
	}
	if texts := probe.snapshot(); len(texts) != 1 || texts[0] != agentRetryInstantText {
		t.Fatalf("即时句没有出站：%q", texts)
	}
	assertNotQueued(t)
}

// D-3 字面量针：兜底文案不得承诺不会发生的自动重试。
func TestRetryCopyDoesNotPromiseReplay(t *testing.T) {
	if agentRetryQueueText != "（刚才那条我没接上。）" {
		t.Fatalf("队列文案含未兑现承诺：%q", agentRetryQueueText)
	}
	if agentRetryInstantText != "唔……模型那边刚刚卡了一下，我先应你一声，缓过来就接着说。" {
		t.Fatalf("即时文案含未兑现承诺：%q", agentRetryInstantText)
	}
	for _, text := range []string{agentRetryQueueText, agentRetryInstantText} {
		for _, promise := range []string{"重试", "补给你", "马上把刚才那条", "稍后"} {
			if strings.Contains(text, promise) {
				t.Fatalf("兜底文案仍承诺未发生的动作 %q：%q", promise, text)
			}
		}
	}
}

// /磁盘 的数字是账号存储配额，不是整机磁盘；文案必须说清口径。
func TestDiskUsageCopyNamesStorageQuota(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	client, probe := newOutboundClient(t)
	if _, ok, err := db.GetAccount(1); err != nil || !ok {
		t.Fatalf("夹具账号 1 不存在：ok=%v err=%v", ok, err)
	}
	h.SetAccountStore(db)
	h.SetStorageManager(&storage.Manager{
		RootParent: filepath.Join(t.TempDir(), "root"),
		HomeParent: t.TempDir(),
	})
	// SetStorageManager 会改全进程的 shell 配额默认值，必须还原，否则污染后续用例。
	defer h.SetStorageManager(nil)
	if !h.handleDiskCommand(context.Background(), client, plainUserMessage("/disk"), "/disk", "cid") {
		t.Fatal("/disk 未被处理")
	}
	text := strings.Join(probe.snapshot(), "\n")
	if !strings.Contains(text, "存储配额（本账号）") {
		t.Fatalf("没说清是账号存储配额：%q", text)
	}
	if strings.Contains(text, "磁盘用量") {
		t.Fatalf("仍把账号配额写成磁盘用量：%q", text)
	}
}

func TestAdminFileGuidanceBranchesByRole(t *testing.T) {
	h := NewHandler(nil, nil)
	admin := h.AccountPolicy().Admin
	if !admin {
		t.Fatal("默认策略应是管理员，夹具前提不成立")
	}
	if !strings.Contains(h.knowledgeUsage(), "/文件 资料") {
		t.Fatalf("管理员没拿到 /文件 引导：%q", h.knowledgeUsage())
	}
	h.SetAccountPolicy(AccountPolicy{})
	if got := h.knowledgeUsage(); strings.Contains(got, "/文件") {
		t.Fatalf("非管理员仍收到自己用不了的 /文件 引导：%q", got)
	}
	if got := h.knowledgeSearchUsage(); strings.Contains(got, "/文件") {
		t.Fatalf("非管理员收到 /文件 搜索引导：%q", got)
	}

	manager := &VibeManager{}
	h.SetAccountPolicy(AccountPolicy{Admin: true})
	h.SetVibeManager(manager)
	if !manager.isAdmin() {
		t.Fatal("默认策略下 Vibe 应识别管理员")
	}
	if manager.counter == nil {
		t.Fatal("SetVibeManager 没有装配计数回调（装配必需）")
	}
	h.SetAccountPolicy(AccountPolicy{})
	if manager.isAdmin() {
		t.Fatal("非管理员策略下 Vibe 仍按管理员展示 /文件 引导")
	}
}

func TestArtifactAndUndoGuidanceBranchesByRole(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	client, probe := newOutboundClient(t)
	msg := plainUserMessage("/artifacts list")
	userID := h.dataUser(msg.FromUserID)

	root := t.TempDir()
	path := filepath.Join(root, "out.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	artifacts := NewArtifactManager(db)
	artifacts.AddRootsForAccount(h.AccountID(), root)
	if _, err := artifacts.Register(userID, path, "test", ""); err != nil {
		t.Fatalf("Register: %v", err)
	}
	h.SetArtifactManager(artifacts)
	h.handleArtifactsCommand(context.Background(), client, msg, "/artifacts list", "cid")
	if !strings.Contains(strings.Join(probe.snapshot(), "\n"), "/文件 产物") {
		t.Fatalf("管理员产出物列表缺 /文件 引导：%q", probe.snapshot())
	}

	h.SetAccountPolicy(AccountPolicy{})
	before := len(probe.snapshot())
	h.handleArtifactsCommand(context.Background(), client, msg, "/artifacts list", "cid")
	for _, text := range probe.snapshot()[before:] {
		if strings.Contains(text, "/文件") {
			t.Fatalf("非管理员产出物列表仍给 /文件 引导：%q", text)
		}
	}

	checkpoints := &CheckpointManager{db: db, dir: t.TempDir()}
	if _, err := checkpoints.Create(context.Background(), userID, root, "before", true); err != nil {
		t.Fatalf("Create checkpoint: %v", err)
	}
	h.SetCheckpointManager(checkpoints)
	before = len(probe.snapshot())
	h.sendCheckpointList(context.Background(), client, msg, root, "cid")
	for _, text := range probe.snapshot()[before:] {
		if strings.Contains(text, "/文件") {
			t.Fatalf("非管理员检查点列表仍给 /文件 引导：%q", text)
		}
	}
}

// 静态针：handleKnowledgeCommand 自身不查 admin，只允许 /文件 这一个入口调用它；
// 一旦 /kb 被接进派发，非管理员就能绕过 /文件 的权限。
func TestKnowledgeHandlerOnlyCalledFromFileCommand(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	callers := map[string]int{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		calls := strings.Count(string(raw), "h.handleKnowledgeCommand(")
		defs := strings.Count(string(raw), "func (h *Handler) handleKnowledgeCommand(")
		if n := calls - defs; n > 0 {
			callers[name] = n
		}
	}
	if len(callers) != 1 || callers["file_command.go"] != 1 {
		t.Fatalf("handleKnowledgeCommand 调用点=%v，want 仅 file_command.go×1", callers)
	}
}

func TestNilDeliveryCounterLeavesTrace(t *testing.T) {
	client, _ := newOutboundClient(t)
	var buf bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()
	if err := deliverTaskResultPayload(context.Background(), nil, client, "user", "ctx", "cid", "user", "",
		taskDeliveryResult{Text: "回复"}, nil, false); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if !strings.Contains(buf.String(), "outbound counter callback is nil") {
		t.Fatalf("nil 计数回调没有留日志：%q", buf.String())
	}
}

func TestDeliverTaskResultPayloadCountsText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	defer server.Close()
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: server.URL})

	var kinds []string
	count := func(kind string) { kinds = append(kinds, kind) }
	if err := deliverTaskResultPayload(context.Background(), nil, client, "user", "ctx", "client", "user", "",
		taskDeliveryResult{Text: "普通聊天回复"}, count, false); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if len(kinds) != 1 || kinds[0] != "text" {
		t.Fatalf("投递成功但没有记 outbound.text：kinds=%v", kinds)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer failing.Close()
	badClient := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: failing.URL})
	kinds = nil
	if err := deliverTaskResultPayload(context.Background(), nil, badClient, "user", "ctx", "client", "user", "",
		taskDeliveryResult{Text: "发不出去"}, count, false); err == nil {
		t.Fatal("发送失败却返回 nil")
	}
	if len(kinds) != 0 {
		t.Fatalf("发送失败仍记账：kinds=%v", kinds)
	}
}

func TestCountOutboundLogsWriteError(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	day := time.Now().In(h.timeLocation()).Format("2006-01-02")
	h.countOutbound("text")
	if n, err := db.AccountCounter(day, h.AccountID(), "outbound.text"); err != nil || n != 1 {
		t.Fatalf("正常写入应为 1 行：n=%d err=%v", n, err)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	var buf bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()
	h.countOutbound("text")
	if !strings.Contains(buf.String(), "account counter") {
		t.Fatalf("计数写失败没落日志：%q", buf.String())
	}
}
