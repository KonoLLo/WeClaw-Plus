package messaging

// P1-72（整改方案最后一批 B）：视频侧与退修③同族的两处收口。
//   · 回执不再把原始错误 %v 直发微信——cdn.go 的错误串包着 http.Client 的 `Get "https://…"`
//     且把响应正文原样拼进来，旧形状会把 CDN 地址与本机落盘路径送到她屏幕上；
//   · "下载失败"这一路（区别于"缺少下载地址"）以前回执完就裸 return，同条消息的文字被吞，
//     现与图片同形：回执照发、文字仍派发恰 1 轮，并在那一轮里明说视频没收到。
// 夹具复用 b7_silent_failure_test.go：failingImageServer 的 500 正文里带着 URL／
// /root/ 路径／C:\ 路径三种探针，生产代码一旦回退成 %v 就会漏进屏幕。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/ilink"
)

// N-P172-01（主针）：视频下载失败 ⇒ 同条文字仍派发恰 1 轮，且那一轮说明视频缺失。
// 摘线形状＝把 declineVideoTurn 的派发段删掉（退回裸 return）⇒ 派发数 0 ⇒ 本针红。
func TestP172VideoDownloadFailureStillDispatchesText(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, videoMessage("这个视频讲了什么",
		&ilink.MediaInfo{FullURL: failingImageServer(t)}))

	turns := ag.turns()
	if len(turns) != 1 {
		t.Fatalf("视频下载失败后派发了 %d 轮，want 恰 1 轮：%q", len(turns), turns)
	}
	if !strings.Contains(turns[0], "这个视频讲了什么") {
		t.Fatalf("用户原话被视频下载失败连带吞掉：\n%s", turns[0])
	}
	if !strings.Contains(turns[0], videoMissingTurnNote) {
		t.Fatalf("那一轮没告诉她手里没有视频（她会凭空描述）：\n%s", turns[0])
	}
	if n := countContains(probe.snapshot(), videoSaveFailedNotice); n != 1 {
		t.Fatalf("屏幕上的失败回执 = %d 条, want 恰 1 条 %q：%q", n, videoSaveFailedNotice, probe.snapshot())
	}
}

// N-P172-02：只视频无文字时下载失败 ⇒ 回执 1 条，但不造凭空回合。
func TestP172VideoDownloadFailureWithoutTextDoesNotInventATurn(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, videoMessage("", &ilink.MediaInfo{FullURL: failingImageServer(t)}))

	if turns := ag.turns(); len(turns) != 0 {
		t.Fatalf("无文字且视频没接到时派发了 %d 轮，want 0：%q", len(turns), turns)
	}
	if n := countContains(probe.snapshot(), videoSaveFailedNotice); n != 1 {
		t.Fatalf("屏幕上的失败回执 = %d 条, want 恰 1 条：%q", n, probe.snapshot())
	}
}

// servingVideoServer 只让"下载"这一步成功，把失败点留给后面的落盘（退修②要覆盖的那一路）。
func servingVideoServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("fake-mp4-bytes"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// unwritableSaveDir 造一个必然写失败的落盘目录：saveDir 的父级是一个普通文件，
// os.MkdirAll 对它稳定返回 ENOTDIR（Linux／Windows 同）。不改生产签名。
func unwritableSaveDir(t *testing.T) string {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("这是文件不是目录"), 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(blocker, "workspace")
}

// N-P172-04（退修②）：视频下载成功但落盘失败（handler.go 的 writeAccountMedia 分支）
// 仍走统一收尾——回执恰 1 条、同条文字仍派发恰 1 轮并声明视频缺失。
// 摘线形状＝把那一路改回"回执后裸 return"⇒ 派发数 0 ⇒ 本针红。
func TestP172VideoWriteFailureStillDispatchesText(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)
	h.SetSaveDir(unwritableSaveDir(t))

	h.HandleMessage(context.Background(), client, videoMessage("这个视频讲了什么",
		&ilink.MediaInfo{FullURL: servingVideoServer(t)}))

	turns := ag.turns()
	if len(turns) != 1 {
		t.Fatalf("视频落盘失败后派发了 %d 轮，want 恰 1 轮：%q", len(turns), turns)
	}
	if !strings.Contains(turns[0], "这个视频讲了什么") {
		t.Fatalf("用户原话被视频落盘失败连带吞掉：\n%s", turns[0])
	}
	if !strings.Contains(turns[0], videoMissingTurnNote) {
		t.Fatalf("那一轮没告诉她手里没有视频（她会凭空描述）：\n%s", turns[0])
	}
	if n := countContains(probe.snapshot(), videoSaveFailedNotice); n != 1 {
		t.Fatalf("屏幕上的落盘失败回执 = %d 条, want 恰 1 条 %q：%q", n, videoSaveFailedNotice, probe.snapshot())
	}
}

// N-P172-03（漏路径针）：三条视频失败回执（缺地址／下载失败）都不许带基础设施细节。
// 摘线形状＝把 handler.go 的 videoSaveFailedNotice 还原成 fmt.Sprintf("视频保存失败：%v", err)
// ⇒ 屏幕那条含 http／/root/／C:\ 探针 ⇒ 本针红。
func TestP172VideoFailureNoticeLeaksNoInfraDetails(t *testing.T) {
	ag := &b10RecordingAgent{}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)
	cdn := failingImageServer(t)

	h.HandleMessage(context.Background(), client, videoMessage("这个视频讲了什么", &ilink.MediaInfo{FullURL: cdn}))
	h.HandleMessage(context.Background(), client, videoMessage("这段呢", nil))

	texts := probe.snapshot()
	if n := countContains(texts, "视频没接到"); n != 2 {
		t.Fatalf("缺地址＋下载失败两条回执 = %d 条, want 2：%q", n, texts)
	}
	for _, text := range texts {
		if !strings.Contains(text, "视频没接到") {
			continue
		}
		lowered := strings.ToLower(text)
		for _, leak := range []string{"/root/", "c:\\", "http", "cdn"} {
			if strings.Contains(lowered, leak) {
				t.Fatalf("视频失败回执漏了基础设施细节 %q：%q", leak, text)
			}
		}
	}
}
