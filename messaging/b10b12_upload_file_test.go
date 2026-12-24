package messaging

// B10＋B12（P1-66／P1-69）的针。钉的四件事：
//   · B10① 关键词闸不再决定"文件正文进不进 prompt"；
//   · B10②③ 同批"文字＋文件"只派发 1 次、回捞窗口与 attachment_debounce 同源；
//   · B10④⑤ 文件回合落 chat_session_messages ＋ 登记 artifacts，ack 只说兑现得了的话；
//   · B10⑥ 提取文本带真实行号锚点（她报的"第 N 行"＝表格里的第 N 行）；
//   · B12  发出去的兜底句必落库。
// 期望值一律字面量；每条接线针都配正对照，防止"夹具本身没跑起来"的假绿。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

// buildLedgerXlsx 造一张现网同形的记账表：表头在第 1 行，中间夹一个完全空的
// 第 5 行（旧渲染会把它整行丢掉 ⇒ 后面每行少 1），理发落在真第 11 行。
func buildLedgerXlsx(t *testing.T) []byte {
	t.Helper()
	cells := func(row int, values ...string) string {
		var b strings.Builder
		fmt.Fprintf(&b, `<row r="%d">`, row)
		for i, v := range values {
			col := string(rune('A' + i))
			fmt.Fprintf(&b, `<c r="%s%d" t="inlineStr"><is><t>%s</t></is></c>`, col, row, v)
		}
		b.WriteString(`</row>`)
		return b.String()
	}
	sheet := `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		cells(1, "日期", "项目", "金额") +
		cells(2, "12-01", "地铁", "6") +
		cells(3, "12-01", "早餐", "12") +
		cells(4, "12-02", "午餐", "36元") +
		`<row r="5"/>` +
		cells(6, "12-03", "电影票", "￥45") +
		cells(7, "12-04", "星巴克", "30") +
		cells(8, "12-05", "打车", "22") +
		cells(9, "12-06", "话费", "50") +
		cells(10, "12-07", "买菜", "48") +
		cells(11, "12-08", "理发", "待定") +
		cells(12, "12-09", "感冒药", "") +
		`</sheetData></worksheet>`
	return buildTestZip(t, map[string]string{
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
<sheets><sheet name="12月明细" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`,
		"xl/worksheets/sheet1.xml": sheet,
	})
}

// lineOf 返回渲染串里第一条含 needle 的行，找不到返回 ""。
func lineOf(text, needle string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}

// B10⑥ 行号锚点：理发在表里真第 11 行，渲染必须报 [第11行]，
// 且空行不得把后续行号往前挤。
// 摘掉 xlsxRowAnchor 的调用 ⇒ 锚点整体消失，本用例红。
func TestB10XlsxAnchorsEveryRowToRealRowNumber(t *testing.T) {
	ex := extractIncomingContent("12月记账表.xlsx", buildLedgerXlsx(t))
	if ex.Err != nil {
		t.Fatalf("extract: %v", ex.Err)
	}
	if !strings.Contains(ex.Content, "[第1行] ") {
		t.Fatalf("渲染串完全没有行号锚点：\n%s", ex.Content)
	}
	got := lineOf(ex.Content, "理发")
	if !strings.HasPrefix(got, "[第11行] ") {
		t.Fatalf("理发锚点 = %q, want 前缀 %q（空行把行号挤掉了）", got, "[第11行] ")
	}
	if strings.Contains(ex.Content, "[第7行] 理发") {
		t.Fatalf("又出现旧的系统性偏移（理发被报成第 7 行）：\n%s", ex.Content)
	}
	// 锚点必须逐行覆盖，否则模型仍能给没锚的行报行号。
	for _, needle := range []string{"地铁", "电影票", "星巴克", "买菜"} {
		if !strings.HasPrefix(lineOf(ex.Content, needle), "[第") {
			t.Fatalf("%q 所在行没有锚点：%q", needle, lineOf(ex.Content, needle))
		}
	}
	if !strings.HasPrefix(lineOf(ex.Content, "感冒药"), "[第12行] ") {
		t.Fatalf("空单元格行的锚点 = %q, want 前缀 %q", lineOf(ex.Content, "感冒药"), "[第12行] ")
	}
}

// B10⑥ 省略 r 属性时的回落：按出现顺序计数，锚点仍必须存在且单调。
func TestB10XlsxAnchorFallsBackToRowOrder(t *testing.T) {
	files := map[string]string{
		"xl/worksheets/sheet1.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row><c><v>7</v></c></row><row><c><v>8</v></c></row>` +
			`</sheetData></worksheet>`,
	}
	ex := extractIncomingContent("无行号.xlsx", buildTestZip(t, files))
	if ex.Err != nil {
		t.Fatalf("extract: %v", ex.Err)
	}
	if !strings.Contains(ex.Content, "[第1行] 7") || !strings.Contains(ex.Content, "[第2行] 8") {
		t.Fatalf("缺 r 属性时锚点未按顺序回落：\n%s", ex.Content)
	}
}

// B10⑥ 多工作表：每个表的行号各自从表自己的 r 属性来，不共用一个计数器。
func TestB10XlsxAnchorsArePerSheet(t *testing.T) {
	files := map[string]string{
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
<sheets><sheet name="甲" sheetId="1" r:id="rId1"/><sheet name="乙" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/>
</Relationships>`,
		"xl/worksheets/sheet1.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="9"><c><v>甲行</v></c></row></sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="3"><c><v>乙行</v></c></row></sheetData></worksheet>`,
	}
	ex := extractIncomingContent("两表.xlsx", buildTestZip(t, files))
	if ex.Err != nil {
		t.Fatalf("extract: %v", ex.Err)
	}
	if !strings.Contains(ex.Content, "[第9行] 甲行") || !strings.Contains(ex.Content, "[第3行] 乙行") {
		t.Fatalf("跨表锚点串号：\n%s", ex.Content)
	}
}

// B10⑥ 锚点必须进 prompt（formatIncomingFilePrompt 直接复用提取正文，不再二次剥离）。
func TestB10FilePromptKeepsRowAnchors(t *testing.T) {
	ex := extractIncomingContent("12月记账表.xlsx", buildLedgerXlsx(t))
	got := formatIncomingFilePrompt(pendingIncomingFile{
		Name: "12月记账表.xlsx", Path: "/tmp/12月记账表.xlsx", Content: ex.Content, Kind: "excel",
	}, "http", "把金额列改成人民币格式，合计算对")
	if !strings.Contains(got, "[第11行] ") {
		t.Fatalf("锚点在进 prompt 时丢了：\n%s", got)
	}
}

// B10① 关键词闸不再决定可见性：现网漏掉的那句真实措辞必须拿到正文。
func TestB10PendingFileAttachesRegardlessOfWording(t *testing.T) {
	h := NewHandler(nil, nil)
	h.pendingFiles.Store("u", pendingIncomingFile{
		Name: "12月记账表.xlsx", Path: "/tmp/12月记账表.xlsx",
		Content: "[第1行] 日期\t项目\t金额\n[第11行] 12-08\t理发\t待定\n", Kind: "excel",
		Received: time.Now(),
	})

	got := h.attachPendingIncomingFile("u", "http", "把金额列改成人民币格式，合计算对")
	if !strings.Contains(got, "[第11行] 12-08") {
		t.Fatalf("真实措辞没拿到文件正文：%q", got)
	}
	if !strings.Contains(got, "把金额列改成人民币格式，合计算对") {
		t.Fatalf("用户原话被吞：%q", got)
	}

	// 与旧行为的对照：命中词表的措辞同样拿到正文。
	matched := h.attachPendingIncomingFile("u", "http", "分析这个表格")
	if !strings.Contains(matched, "[第11行] 12-08") {
		t.Fatalf("命中词表的措辞反而丢了正文：%q", matched)
	}
	// 正对照：pending 过期后仍然不注入，否则"TTL 还管用"这条没被验到。
	h.pendingFiles.Store("u", pendingIncomingFile{Name: "old.xlsx", Path: "/tmp/old.xlsx", Content: "旧", Kind: "excel", Received: time.Now().Add(-2 * pendingIncomingTTL)})
	if got := h.attachPendingIncomingFile("u", "http", "把金额列改成人民币格式"); got != "把金额列改成人民币格式" {
		t.Fatalf("过期文件仍被注入：%q", got)
	}
}

// B10① 关键词表不得再出现在可见性判定里（结构兜底，第二层）。
func TestB10KeywordGateNoLongerGuardsAttachment(t *testing.T) {
	src := readRepoFile13H(t, "messaging/incoming_file.go")
	// 只判"还在被当函数用"，注释里提它的历史不在射程内。
	if strings.Contains(src, "looksLikeFileQuestion(") {
		t.Fatalf("关键词表仍在决定文件可见性：incoming_file.go 里仍有 looksLikeFileQuestion 调用/声明")
	}
	if n := strings.Count(src, "[handler] attaching uploaded file"); n != 1 {
		t.Fatalf("出口针日志行命中 %d 次，want 1", n)
	}
}

// b10RecordingAgent 在 identityAgentStub（能过 HistorySnapshotter，会话才会落库）
// 之上数出模型被叫了几次、并留下每一轮的 prompt。
type b10RecordingAgent struct {
	identityAgentStub
	mu      sync.Mutex
	prompts []string
}

func (a *b10RecordingAgent) Chat(_ context.Context, _, prompt string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prompts = append(a.prompts, prompt)
	return "改好了", nil
}

// Info 报 type=http：现网那个助手就是 HTTP 直连，正文只有这一类 agent 会内联进
// prompt（带文件工具的 agent 拿路径，见 formatIncomingFilePrompt:545）。
func (a *b10RecordingAgent) Info() agent.AgentInfo {
	return agent.AgentInfo{Name: "fake", Type: "http"}
}

func (a *b10RecordingAgent) turns() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.prompts...)
}

func fileOnlyMessage(from, name, url string) ilink.WeixinMessage {
	return ilink.WeixinMessage{
		MessageType:  ilink.MessageTypeUser,
		MessageState: ilink.MessageStateFinish,
		FromUserID:   from,
		ContextToken: "ctx",
		ItemList: []ilink.MessageItem{{
			Type: ilink.ItemTypeFile,
			FileItem: &ilink.FileItem{
				FileName: name,
				Media:    &ilink.MediaInfo{FullURL: url},
			},
		}},
	}
}

// B10②④（P1-66 主针，端到端）：同批「只含文件的消息 ＋ 一句说明」必须
//
//	· 只派发 1 轮（旧形状是整批退回逐条 ⇒ 文字先成一轮没有正文的问答）；
//	· 那一轮的 prompt 里含真实正文与行号锚点（字面量断言，不是 assertNotNil）；
//	· 上传这个事实落 chat_session_messages，且 artifacts 恰登记 1 行（计数针）。
//
// 摘掉 HandleMessages 里的 ingestBatchFiles 调用 ⇒ 派发数变 2、prompt 无正文，本用例红。
func TestB10BatchFileAndTextDispatchExactlyOnce(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	h.SetAllowedUsers([]string{"user"})
	ag := &b10RecordingAgent{}
	h.SetDefaultAgent("default", ag)
	manager := NewArtifactManager(db)
	h.SetArtifactManager(manager)

	body := buildLedgerXlsx(t)
	fileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer fileSrv.Close()
	client, _ := newOutboundClient(t)

	h.HandleMessages(context.Background(), client, []ilink.WeixinMessage{
		fileOnlyMessage("user", "12月记账表.xlsx", fileSrv.URL),
		plainUserMessage("把金额列改成人民币格式，合计算对"),
	})

	turns := ag.turns()
	if len(turns) != 1 {
		t.Fatalf("同批文件＋文字派发了 %d 轮，want 1：%q", len(turns), turns)
	}
	if !strings.Contains(turns[0], "[第11行] 12-08") {
		t.Fatalf("唯一那一轮的 prompt 里没有带行号锚点的文件正文：\n%s", turns[0])
	}
	if !strings.Contains(turns[0], "把金额列改成人民币格式，合计算对") {
		t.Fatalf("用户原话被文件正文顶掉：\n%s", turns[0])
	}

	userID := h.dataUser("user")
	artifacts, err := manager.List(userID, 20)
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts 登记 %d 行，want 恰 1 行：%+v", len(artifacts), artifacts)
	}
	if artifacts[0].Source != "upload" || !strings.HasSuffix(artifacts[0].Name, "12月记账表.xlsx") {
		t.Fatalf("登记的不像这条上传：%+v", artifacts[0])
	}

	session, found, err := db.CurrentChatSession(h.AccountID(), userID)
	if err != nil || !found {
		t.Fatalf("上传回合没建会话：found=%v err=%v", found, err)
	}
	messages, err := db.ChatSessionMessages(h.AccountID(), userID, session.ID, 50)
	if err != nil {
		t.Fatalf("ChatSessionMessages: %v", err)
	}
	var uploadRows, userRows, assistantRows int
	for _, m := range messages {
		switch {
		case m.Role == "user" && strings.HasPrefix(m.Text, "[用户上传了文件《12月记账表.xlsx》"):
			uploadRows++
		case m.Role == "user":
			userRows++
		case m.Role == "assistant":
			assistantRows++
		}
	}
	if uploadRows != 1 {
		t.Fatalf("库里上传行 %d 条，want 恰 1 条。全部行：%+v", uploadRows, messages)
	}
	// 正对照：聊天回合本身也落了 user＋assistant，否则"上传行有、聊天行没写"的
	// 半截接线也算不上绿。
	if userRows != 1 || assistantRows != 1 {
		t.Fatalf("同批的聊天回合未完整入库：user=%d assistant=%d want 1/1。全部行：%+v", userRows, assistantRows, messages)
	}
}

// B10④ ack 分支（文件单独成批）同样落库：屏幕上说过的那句 ack 必须在历史里。
// 摘掉 handleIncomingFile 末尾的 recordChatSessionTurn ⇒ assistant 行归零，本用例红。
func TestB10StandaloneUploadRecordsAckTurn(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	h.SetAllowedUsers([]string{"user"})
	body := buildLedgerXlsx(t)
	fileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer fileSrv.Close()
	client, probe := newOutboundClient(t)

	upload := fileOnlyMessage("user", "12月记账表.xlsx", fileSrv.URL)
	h.handleIncomingFile(context.Background(), client, upload, extractFile(upload), true)

	texts := probe.snapshot()
	if len(texts) != 1 {
		t.Fatalf("ack 出站 %d 条，want 1：%q", len(texts), texts)
	}

	userID := h.dataUser("user")
	session, found, err := db.CurrentChatSession(h.AccountID(), userID)
	if err != nil || !found {
		t.Fatalf("ack 回合没建会话：found=%v err=%v", found, err)
	}
	messages, err := db.ChatSessionMessages(h.AccountID(), userID, session.ID, 50)
	if err != nil {
		t.Fatalf("ChatSessionMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].Role != "user" || messages[1].Role != "assistant" {
		t.Fatalf("ack 回合行数/角色不符：%+v", messages)
	}
	if messages[1].Text != texts[0] {
		t.Fatalf("库里那句 ack 与屏幕上发的不是同一串：\n库=%q\n屏=%q", messages[1].Text, texts[0])
	}
	if !strings.HasPrefix(messages[0].Text, "[用户上传了文件《12月记账表.xlsx》") {
		t.Fatalf("上传事实没进历史：%q", messages[0].Text)
	}
}

// B10③ 回捞窗口与 attachment_debounce 同源且可配：0 回默认 5s，超上限截到 15s。
func TestB10IncomingFileWaitFollowsConfig(t *testing.T) {
	defer ConfigureIncomingFileWait(0)
	if got := pendingIncomingWait(); got != defaultIncomingFileWait {
		t.Fatalf("未配置时窗口=%s, want 默认 %s", got, defaultIncomingFileWait)
	}
	ConfigureIncomingFileWait(9 * time.Second)
	if got := pendingIncomingWait(); got != 9*time.Second {
		t.Fatalf("配置 9s 后窗口=%s", got)
	}
	ConfigureIncomingFileWait(time.Minute)
	if got := pendingIncomingWait(); got != maxIncomingFileWait {
		t.Fatalf("窗口未按上限截断：%s", got)
	}
	ConfigureIncomingFileWait(-time.Second)
	if got := pendingIncomingWait(); got != defaultIncomingFileWait {
		t.Fatalf("非正值没有回到默认：%s", got)
	}
}

// B12（P1-69）：真的发到屏幕上的那句兜底话必须进 chat_session_messages。
// 走 sendReplyWithMedia 而不是直接调 emptyReplyFallback——"发出去"这件事本身就在
// 发送层；现网 12-09 实拍库里 id 29 正是那条没有 assistant 配对的孤立 user 行。
// 摘掉 persona_wrap.go 里的 recordChatSessionTurn ⇒ assistantRows 归零，本用例红。
func TestB12OutboundFallbackLandsInHistory(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	h.SetAllowedUsers([]string{"user"})
	userID := h.dataUser("user")
	session, err := db.CreateChatSession(h.AccountID(), userID, "在吗")
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	client, probe := newOutboundClient(t)

	if err := h.sendReplyWithMedia(context.Background(), client, plainUserMessage("在吗"), "default", "", "cid-b12"); err != nil {
		t.Fatalf("sendReplyWithMedia: %v", err)
	}
	texts := probe.snapshot()
	if len(texts) != 1 || texts[0] != instantText13H {
		t.Fatalf("出站句不符，want 恰 1 条字面量 %q，实际 %q", instantText13H, texts)
	}

	messages, err := db.ChatSessionMessages(h.AccountID(), userID, session.ID, 50)
	if err != nil {
		t.Fatalf("ChatSessionMessages: %v", err)
	}
	var assistantRows, userRows int
	for _, m := range messages {
		if m.Role == "assistant" && m.Text == instantText13H {
			assistantRows++
		}
		if m.Role == "user" {
			userRows++
		}
	}
	if assistantRows != 1 {
		t.Fatalf("发出去过的兜底句在库里 %d 行，want 恰 1 行：%+v", assistantRows, messages)
	}
	// 不硬造回合：会话里此前没有 user 行时，兜底只补 assistant，不凭空补一句用户话。
	if userRows != 0 {
		t.Fatalf("兜底路径凭空补了 user 行：%+v", messages)
	}
}

// B12 归属键：兜底句只进发起它的那个用户的会话（account:1/user:a 不污染 b）。
func TestB12EmptyFallbackIsScopedToTheSender(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	a := h.dataUser("user-a")
	b := h.dataUser("user-b")
	sa, err := db.CreateChatSession(h.AccountID(), a, "在吗")
	if err != nil {
		t.Fatalf("create a: %v", err)
	}
	sb, err := db.CreateChatSession(h.AccountID(), b, "在吗")
	if err != nil {
		t.Fatalf("create b: %v", err)
	}
	client, _ := newOutboundClient(t)

	msg := plainUserMessage("在吗")
	msg.FromUserID = "user-a"
	h.emptyReplyFallback(context.Background(), client, msg)

	for _, tc := range []struct {
		name    string
		userID  string
		session string
		want    int
	}{
		{"发起者", a, sa.ID, 1},
		// 正对照：另一个用户必须有会话行可查，否则 0 只是因为压根没建会话。
		{"旁观者", b, sb.ID, 0},
	} {
		messages, err := db.ChatSessionMessages(h.AccountID(), tc.userID, tc.session, 50)
		if err != nil {
			t.Fatalf("ChatSessionMessages(%s): %v", tc.name, err)
		}
		n := 0
		for _, m := range messages {
			if m.Role == "assistant" && m.Text == instantText13H {
				n++
			}
		}
		if n != tc.want {
			t.Fatalf("%s 的会话里兜底句 %d 行，want %d：%+v", tc.name, n, tc.want, messages)
		}
	}
}

// B12 唯一写入口（结构兜底，第二层）：出站的话只能从 recordChatSessionTurn 走，
// 不许再出现第二个直接 AppendChatSessionMessage 的出站入口。
func TestB12SingleWriteEntryPointForOutboundSpeech(t *testing.T) {
	for _, rel := range []string{"messaging/persona_wrap.go", "messaging/incoming_file.go", "messaging/handler.go"} {
		src := readRepoFile13H(t, rel)
		if n := strings.Count(src, "AppendChatSessionMessage("); n != 0 {
			t.Fatalf("%s 绕过了唯一写入口，直接 AppendChatSessionMessage %d 处", rel, n)
		}
	}
	src := readRepoFile13H(t, "messaging/sessions.go")
	if n := strings.Count(src, "AppendChatSessionMessage("); n != 2 {
		t.Fatalf("唯一写入口内应有 user/assistant 两处写，实得 %d 处", n)
	}
}

// B10⑤ ack 文案不得再承诺"下一回合还记得"这类结构上兜不住的话。
func TestB10AckMakesNoCrossTurnPromise(t *testing.T) {
	h, _ := newScreenDefectHandler(t)
	body := buildLedgerXlsx(t)
	fileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer fileSrv.Close()
	client, probe := newOutboundClient(t)

	upload := fileOnlyMessage("user", "12月记账表.xlsx", fileSrv.URL)
	h.handleIncomingFile(context.Background(), client, upload, extractFile(upload), true)

	texts := probe.snapshot()
	if len(texts) != 1 {
		t.Fatalf("ack 出站 %d 条，want 1：%q", len(texts), texts)
	}
	for _, banned := range []string{"已经读进来了", "我会一直记得", "下次问我也记得"} {
		if strings.Contains(texts[0], banned) {
			t.Fatalf("ack 仍在承诺兑现不了的事（%q）：%q", banned, texts[0])
		}
	}
	if !strings.Contains(texts[0], "Excel 内容我读出来了") || !strings.Contains(texts[0], "字。") {
		t.Fatalf("ack 没有交代这一轮真正读到了多少：%q", texts[0])
	}
}
