package messaging

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

// syncBuffer 是并发安全的日志缓冲（SendTypingState 等 goroutine 也会写）。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs 接管标准 logger，测试结束还原。
func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	oldWriter := log.Writer()
	oldFlags := log.Flags()
	log.SetOutput(buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})
	return buf
}

// 批 13 · N13-01…08：8 个真人回合出串点**逐个**驱动。
//
// 派单硬要求：逐个摘掉 8 个调用点的改造 ⇒ 各自必须红（漏一个＝还有一条模板句路径）。
// 所以每个点都要有一条「能真的驱动它、并检查用户侧出站」的用例，
// 而不是只测 agentErrorReply 这个共用函数。
//
// 每个用例的断言口径与 N13-11 一致：出站不含六条模板句任一 + **即时出站恰好 1 条静态人设短句**（批 13B R-6，改前是静默）+ 队列有补发。

// minimalPNG 是 1x1 的合法 PNG（detectImageExt 认前 4 字节 89 50 4E 47）。
var minimalPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
	0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05,
	0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00, 0x00,
	0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE, 0x42,
	0x60, 0x82,
}

// fakeVideoAnalyzer 让 handleVideoMessage 走「原生视频理解成功」分支，从而到达点 7。
type fakeVideoAnalyzer struct{}

func (fakeVideoAnalyzer) Analyze(context.Context, string, string) (string, error) {
	return "视频里有人在说话。", nil
}

// newPointHandler 造一个 agent 恒返 503 的 handler（每个点共用）。
func newPointHandler(t *testing.T) (*Handler, *ilink.Client, *outboundProbe) {
	t.Helper()
	ag := &erroringAgent{err: &agent.HTTPStatusError{Status: 503}}
	client, probe := newOutboundClient(t)
	h := newAgentErrorHandler(t, ag)
	h.SetSaveDir(t.TempDir())
	return h, client, probe
}

// assertPointInstantNotice 断言该点：出站恰好 1 条＝静态人设短句（N13B-06 的即时那一半）
// ＋不含六条模板句＋队列仍有补发。批 13B R-6 之前这里断的是"出站为空（静默）"。
func assertPointInstantNotice(t *testing.T, point string, probe *outboundProbe) {
	t.Helper()
	texts := probe.snapshot()
	assertNoTemplateNeedle(t, texts)
	if len(texts) != 1 {
		t.Fatalf("点 %s：503 应即时出站 1 条静态短句，实际 %d 条：%q", point, len(texts), texts)
	}
	if texts[0] != agentRetryInstantText {
		t.Fatalf("点 %s：即时出站不是静态人设短句：%q", point, texts[0])
	}
	// D-2：即时那句已经送到屏幕，不得再入补发队列（否则下次开口双发）。
	assertNotQueued(t)
}

// TestPoint01MergedBatch 驱动点 1（handleMergedMessages）。
func TestPoint01MergedBatch(t *testing.T) {
	h, client, probe := newPointHandler(t)
	msgs := []ilink.WeixinMessage{plainUserMessage("你好"), plainUserMessage("在吗")}
	h.handleMergedMessages(context.Background(), client, msgs)
	assertPointInstantNotice(t, agentErrorPointMergedBatch, probe)
}

// TestPoint02DefaultAgent 驱动点 2（sendToDefaultAgent）。
func TestPoint02DefaultAgent(t *testing.T) {
	h, client, probe := newPointHandler(t)
	h.sendToDefaultAgent(context.Background(), client, plainUserMessage("你好"), "你好", NewClientID())
	assertPointInstantNotice(t, agentErrorPointDefaultAgent, probe)
}

// TestPoint03NamedAgent 驱动点 3（sendToNamedAgent）。
func TestPoint03NamedAgent(t *testing.T) {
	h, client, probe := newPointHandler(t)
	// "default" 已在 agents map 里 ⇒ getAgent 成功，随后 chat 失败到达点 3。
	h.sendToNamedAgent(context.Background(), client, plainUserMessage("你好"), "default", "你好", NewClientID())
	assertPointInstantNotice(t, agentErrorPointNamedAgent, probe)
}

// TestPoint04BroadcastLookup 驱动点 4（broadcastToAgents 的 getAgent 失败）。
//
// ⚠ 这个点的错误来自 `h.getAgent`（本地解析助手），**不是上游 503**，
// classifyAgentError 判它 unknown / 不可重试 ⇒ 按设计仍然给用户一句模板句。
// 所以这里断的是派单的**硬前置**：日志里必须带可区分的点号标识 ——
// 没有它，「这句是从哪条路发出去的」永远答不出。
// 摘线针：摘掉点 4 的改造 ⇒ 日志里没有 point=broadcast_agent_lookup ⇒ 本用例红。
func TestPoint04BroadcastLookup(t *testing.T) {
	h, client, probe := newPointHandler(t)
	logs := captureLogs(t)
	// factory 为 nil 且 "missing" 不在 agents map ⇒ getAgent 返回错误。
	h.broadcastToAgents(context.Background(), client, plainUserMessage("你好"), []string{"missing"}, "你好")

	if !strings.Contains(logs.String(), "point="+agentErrorPointBroadcastLookup) {
		t.Fatalf("点 4 的日志里没有可区分标识 point=%s：%q", agentErrorPointBroadcastLookup, logs.String())
	}
	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("点 4（getAgent 失败，非上游故障）必须仍然给用户一句说明，实际出站为空")
	}
	if strings.Contains(strings.Join(texts, "\n"), agentRetryQueueText) {
		t.Fatalf("点 4 不得走静默+队列：%q", texts)
	}
}

// TestPoint05BroadcastChat 驱动点 5（broadcastToAgents 的 chat 失败）。
func TestPoint05BroadcastChat(t *testing.T) {
	h, client, probe := newPointHandler(t)
	h.broadcastToAgents(context.Background(), client, plainUserMessage("你好"), []string{"default"}, "你好")
	assertPointInstantNotice(t, agentErrorPointBroadcastChat, probe)
}

// TestPoint06Image 驱动点 6（handleImageMessage）。
func TestPoint06Image(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(minimalPNG)
	}))
	defer imgServer.Close()

	h, client, probe := newPointHandler(t)
	// ⚠ 不能用 img.URL：`downloadFile` 有 SSRF 防护，会拦 127.0.0.1。
	// 走 Media.FullURL（与视频路径同一口径）。
	images := []*ilink.ImageItem{{Media: &ilink.MediaInfo{FullURL: imgServer.URL}}}
	h.handleImageMessage(context.Background(), client, plainUserMessage(""), "", images)
	assertPointInstantNotice(t, agentErrorPointImage, probe)
}

// TestPoint07VideoNative 驱动点 7（handleVideoMessage 的原生视频分支）。
func TestPoint07VideoNative(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	videoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, "not-a-real-mp4")
	}))
	defer videoServer.Close()

	h, client, probe := newPointHandler(t)
	h.SetVideoAnalyzer(fakeVideoAnalyzer{})
	video := &ilink.VideoItem{Media: &ilink.MediaInfo{FullURL: videoServer.URL}}
	h.handleVideoMessage(context.Background(), client, plainUserMessage(""), "", video)
	assertPointInstantNotice(t, agentErrorPointVideoNative, probe)
}

// TestPoint08VideoKeyframes 驱动点 8（handleVideoMessage 的关键帧分支）。
func TestPoint08VideoKeyframes(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	videoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, "not-a-real-mp4")
	}))
	defer videoServer.Close()

	h, client, probe := newPointHandler(t)
	// 不设 videoAnalyzer ⇒ 走关键帧分支；抽帧成功或失败都能到达点 8。
	video := &ilink.VideoItem{Media: &ilink.MediaInfo{FullURL: videoServer.URL}}
	h.handleVideoMessage(context.Background(), client, plainUserMessage(""), "", video)
	assertPointInstantNotice(t, agentErrorPointVideoKeyframes, probe)
}

// TestAllEightPointsCovered 钉住「取值表里的每个点都有对应驱动用例」这条纪律本身：
// 取值表里每加一个点而没有对应用例，这里立刻红。
// ⚠ 只做计数与集合比对，**不读源码字符串** —— 「数源码字符串不算装配测试」；
// 「点真的被生产调用」由 N13-01…08 的摘线针保证（摘掉调用点 ⇒ 对应用例红）。
func TestAllEightPointsCovered(t *testing.T) {
	covered := map[string]bool{
		agentErrorPointMergedBatch:     true,
		agentErrorPointDefaultAgent:    true,
		agentErrorPointNamedAgent:      true,
		agentErrorPointBroadcastLookup: true,
		agentErrorPointBroadcastChat:   true,
		agentErrorPointImage:           true,
		agentErrorPointVideoNative:     true,
		agentErrorPointVideoKeyframes:  true,
	}
	if len(agentErrorPoints) != 8 {
		t.Fatalf("出串点取值表长度 = %d，want 8（新增点必须同步加驱动用例）", len(agentErrorPoints))
	}
	for _, point := range agentErrorPoints {
		if !covered[point] {
			t.Fatalf("点 %q 没有对应的驱动用例（N13-01…08 要求逐点可红）", point)
		}
	}
}
