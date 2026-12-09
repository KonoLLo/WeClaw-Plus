package messaging

// B7（P1-62 静默失败）的针。钉的四件事：
//   · 错误回执默认开（新用户装完就能看见失败，不用先翻配置）；
//   · 生图／生视频入口在能力实例为 nil 时屏幕上必有提示文本，不再静默；
//   · 入站图片下载失败时，同条（同批）消息的文字仍要派发恰 1 轮；
//   · 用量统计器未挂载这件事至少在日志里留一次痕。
// 期望值一律字面量（0／1），不现场调生产函数算。

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/ilink"
)

// failingImageServer 起一个必然下载失败的“CDN”，模拟 12-09 现网那个 HTTP 500。
func failingImageServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 正文里故意带上基础设施细节（URL／账号绝对路径／Windows 路径）：生产代码
		// 一旦把原始错误 %v 直发微信（退修③的形状），这些串就会出现在屏幕上。
		http.Error(w, "内部地址 http://10.0.0.7:9000/root/accounts/1/img.png 落盘 C:\\srv\\weclaw 失败", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func imageAndTextMessage(text, cdnURL string) ilink.WeixinMessage {
	items := []ilink.MessageItem{{
		Type: ilink.ItemTypeImage,
		ImageItem: &ilink.ImageItem{
			Media: &ilink.MediaInfo{FullURL: cdnURL},
		},
	}}
	if text != "" {
		items = append(items, ilink.MessageItem{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: text}})
	}
	return ilink.WeixinMessage{
		MessageType:  ilink.MessageTypeUser,
		MessageState: ilink.MessageStateFinish,
		FromUserID:   "user",
		ContextToken: "ctx",
		ItemList:     items,
	}
}

func videoMessage(text string, media *ilink.MediaInfo) ilink.WeixinMessage {
	items := []ilink.MessageItem{{Type: ilink.ItemTypeVideo, VideoItem: &ilink.VideoItem{Media: media}}}
	if text != "" {
		items = append(items, ilink.MessageItem{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: text}})
	}
	return ilink.WeixinMessage{
		MessageType:  ilink.MessageTypeUser,
		MessageState: ilink.MessageStateFinish,
		FromUserID:   "user",
		ContextToken: "ctx",
		ItemList:     items,
	}
}

func commandMessage(text string) ilink.WeixinMessage {
	msg := plainUserMessage(text)
	msg.FromUserID = "user"
	return msg
}

// B7 ①：失败回执默认开。摘掉 ops.go 的 init 默认值 ⇒ 第一次发送就是 0 条 ⇒ 本针红。
func TestB7FailureNoticeIsOnByDefault(t *testing.T) {
	h := NewHandler(nil, nil)
	if !errorNoticesEnabled.Load() {
		t.Fatal("errorNoticesEnabled 默认必须为 true（能力开关默认开）")
	}
	client, probe := newOutboundClient(t)
	msg := ilink.WeixinMessage{FromUserID: "user", ContextToken: "ctx"}

	h.sendFailureNotice(context.Background(), client, msg, "图片保存失败：HTTP 500", "cid")
	if texts := probe.snapshot(); len(texts) != 1 || !strings.Contains(texts[0], "图片保存失败：HTTP 500") {
		t.Fatalf("默认状态下屏幕出站 = %q, want 恰 1 条含失败回执", texts)
	}

	ConfigureErrorNotices(false)
	t.Cleanup(func() { ConfigureErrorNotices(true) })
	h.sendFailureNotice(context.Background(), client, msg, "图片保存失败：HTTP 500", "cid")
	if texts := probe.snapshot(); len(texts) != 1 {
		t.Fatalf("显式 false 后仍多发了一条：%q（want 总数保持 1）", texts)
	}
}

// B7 ②：生图能力为 nil 时屏幕必有提示文本（旧形状＝裸 return，屏幕上什么都没有）。
// 摘回 image_command.go 的裸 return ⇒ 本针红。
//
// 走 handleImageRequest 而不是 HandleMessage：`/图` 在 v7 里属 legacyOnlyCommands，
// 默认助手不是 CLI 原生那一族时，它在命令路由阶段就被判「命令不存在」（command_aliases_test.go:12
// 钉死的行为），压根到不了生图入口。真正在用的入口是 `/画图` 与自然语言「画一张…」，
// 它们和后台任务重试（jobs_command.go:189）共用同一个 handleImageRequest。
func TestB7ImageCommandWithoutGeneratorRepliesOnScreen(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	h.imageGen = nil
	client, probe := newOutboundClient(t)

	h.handleImageRequest(context.Background(), client, commandMessage("/画图 一只戴帽子的橘猫"), "一只戴帽子的橘猫", "", "cid")

	if n := countContains(probe.snapshot(), imageCapMissingReply); n != 1 {
		t.Fatalf("生图能力缺失时的屏幕提示 = %d 条, want 恰 1 条 %q：%q", n, imageCapMissingReply, probe.snapshot())
	}
	if turns := ag.turns(); len(turns) != 0 {
		t.Fatalf("生图能力缺失时不该另开聊天回合，实际 %d 轮：%q", len(turns), turns)
	}
}

// B7 ③：生视频能力为 nil 时同样必须有提示文本。
func TestB7VideoCommandWithoutGeneratorRepliesOnScreen(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	h.videoGen = nil
	client, probe := newOutboundClient(t)

	h.handleVideoRequest(context.Background(), client, commandMessage("/视频 海边日落"), "海边日落", "", "cid")

	if n := countContains(probe.snapshot(), videoCapMissingReply); n != 1 {
		t.Fatalf("生视频能力缺失时的屏幕提示 = %d 条, want 恰 1 条 %q：%q", n, videoCapMissingReply, probe.snapshot())
	}
}

// B7 ④（主针）：同条消息「文字＋图片」，图片下载失败 ⇒ 文字仍派发恰 1 轮，
// 且那一轮明确告诉她图没收到；失败回执同时在屏幕上。
// 摘回 handleImageMessage 的 `return`（改回不再 continue）⇒ 派发数 0 ⇒ 本针红。
func TestB7ImageDownloadFailureStillDispatchesText(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, imageAndTextMessage("这张图里是什么字", failingImageServer(t)))

	turns := ag.turns()
	if len(turns) != 1 {
		t.Fatalf("图片下载失败后派发了 %d 轮，want 恰 1 轮：%q", len(turns), turns)
	}
	if !strings.Contains(turns[0], "这张图里是什么字") {
		t.Fatalf("用户原话被图片失败连带丢掉：\n%s", turns[0])
	}
	if !strings.Contains(turns[0], "图片我一张都没收到") {
		t.Fatalf("那一轮没告诉她手里没有图（她会凭空描述）：\n%s", turns[0])
	}
	if n := countContains(probe.snapshot(), imageSaveFailedNotice); n != 1 {
		t.Fatalf("屏幕上的失败回执 = %d 条, want 恰 1 条：%q", n, probe.snapshot())
	}
}

// B7 ④b：只图无字时下载失败 ⇒ 不造凭空回合（回执已经发过），派发数恰 0。
func TestB7ImageOnlyFailureDoesNotInventATurn(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, _ := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, imageAndTextMessage("", failingImageServer(t)))

	if turns := ag.turns(); len(turns) != 0 {
		t.Fatalf("无文字且图没接到时派发了 %d 轮，want 0：%q", len(turns), turns)
	}
}

// B7 ④c：同批「图片消息＋文字消息」合并派发时，图片失败也不能吞掉整批文字。
// 摘回 handleMergedMessages 的 `return` ⇒ 派发数 0 ⇒ 本针红。
func TestB7MergedBatchImageFailureStillDispatchesText(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessages(context.Background(), client, []ilink.WeixinMessage{
		imageAndTextMessage("", failingImageServer(t)),
		plainUserMessage("顺便说一句：我到家了"),
	})

	turns := ag.turns()
	if len(turns) != 1 {
		t.Fatalf("同批图片失败后派发了 %d 轮，want 恰 1 轮：%q", len(turns), turns)
	}
	if !strings.Contains(turns[0], "我到家了") {
		t.Fatalf("同批文字被图片失败连带吞掉：\n%s", turns[0])
	}
	if !strings.Contains(turns[0], "图片我一张都没收到") {
		t.Fatalf("合并回合没说明图片缺失：\n%s", turns[0])
	}
	if n := countContains(probe.snapshot(), imageSaveFailedNotice); n != 1 {
		t.Fatalf("屏幕上的失败回执 = %d 条, want 恰 1 条：%q", n, probe.snapshot())
	}
}

// B7 ⑤：视频缺少媒体信息时以前是纯静默（只写日志）。现在必须有失败回执，
// 且同条消息的文字仍派发恰 1 轮。
func TestB7VideoWithoutMediaInfoStillDispatchesText(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, videoMessage("这个视频讲了什么", nil))

	turns := ag.turns()
	if len(turns) != 1 {
		t.Fatalf("视频缺媒体信息后派发了 %d 轮，want 恰 1 轮：%q", len(turns), turns)
	}
	if !strings.Contains(turns[0], "这个视频讲了什么") {
		t.Fatalf("用户原话被视频缺失连带吞掉：\n%s", turns[0])
	}
	if n := countContains(probe.snapshot(), "视频没接到"); n != 1 {
		t.Fatalf("屏幕上的失败回执 = %d 条, want 恰 1 条：%q", n, probe.snapshot())
	}
}

// countContains 数屏幕出站里有几条含该字面串。
func countContains(texts []string, needle string) int {
	n := 0
	for _, text := range texts {
		if strings.Contains(text, needle) {
			n++
		}
	}
	return n
}

// B7 ⑥：用量统计器未挂载 ⇒ 日志留一次痕（旧形状＝每轮静默丢弃，事后无从分辨）。
func TestB7UsageRecorderNilLeavesTrace(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })

	h := NewHandler(nil, nil)
	h.recordUsageEvent("user", "http", "m", "chat", "问", "答", 0, 0, true)
	h.recordUsageEvent("user", "http", "m", "chat", "问", "答", 0, 0, true)

	if n := strings.Count(captured.String(), "用量统计器未挂载"); n != 1 {
		t.Fatalf("未挂载提示日志 = %d 行, want 恰 1 行（既不静默也不刷屏）\n%s", n, captured.String())
	}
}

// 退修③（B7⑦）：入站图片保存失败的回执是**发到微信的对外文本**，旧形状
// `fmt.Sprintf("图片保存失败：%v", err)` 会把原始错误整条送出去，而 cdn.go:241 的
// `从 CDN 下载失败：%w` 包着 http.Client 的 `Get "https://…"`、:247 还把响应正文原样
// 拼进来＝本机路径与 CDN 地址会出现在她屏幕上（撞用户口径「对外界面不露基础设施」）。
// 夹具的 500 正文里带着 URL／/root/ 路径／C:\ 路径三种探针，屏幕上的那条回执必须干净。
// 摘线形状＝把 handler.go:1101／:2122 还原成 `fmt.Sprintf("图片保存失败：%v", err)` ⇒ 本针红。
func TestB7ImageFailureNoticeLeaksNoInfraDetails(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)
	cdn := failingImageServer(t)

	h.HandleMessage(context.Background(), client, imageAndTextMessage("这张图里是什么字", cdn))
	h.HandleMessages(context.Background(), client, []ilink.WeixinMessage{
		imageAndTextMessage("", cdn),
		plainUserMessage("顺便说一句：我到家了"),
	})

	texts := probe.snapshot()
	if n := countContains(texts, imageSaveFailedNotice); n != 2 {
		t.Fatalf("单条＋同批两条失败回执 = %d 条, want 2：%q", n, texts)
	}
	for _, text := range texts {
		if !strings.Contains(text, "图片没接到") {
			continue
		}
		lowered := strings.ToLower(text)
		for _, leak := range []string{"/root/", "c:\\", "http", "cdn"} {
			if strings.Contains(lowered, leak) {
				t.Fatalf("失败回执漏了基础设施细节 %q：%q", leak, text)
			}
		}
	}
}
