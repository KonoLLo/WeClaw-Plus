package agent

// 批 B3-b：两个"交结果型"站点的**兜底交付**针（超时型断言，不靠 sleep、不靠用例顺序）。
// 摘线口径：把 defer 里的投递摘掉 ⇒ 本文件的用例必红（不是超时就是日志断言失败）。

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// panicSearcher 让"第二路"确定性地 panic。
type panicSearcher struct{}

func (p *panicSearcher) Name() string { return "DuckDuckGo" }

func (p *panicSearcher) Search(context.Context, string) (string, []SearchResult, error) {
	panic("merge-secondary-炸")
}

// emptySearcher 是"两路都成功但都为空"的正对照：这条路径下不许出现任何"某路失败"的日志。
type emptySearcher struct{}

func (e *emptySearcher) Name() string { return "DuckDuckGo" }

func (e *emptySearcher) Search(context.Context, string) (string, []SearchResult, error) {
	return "", nil, nil
}

// N13B01 一路 panic ⇒ 另一路答案照常返回，且"缺路"必须被读成**失败**而不是"成功但答案为空"。
func TestB3B01MergeSearchPanickedPathIsReportedAsFailure(t *testing.T) {
	seen := captureAgentLog13H(t)
	primary := newSearXNGTestServer(t, `{"results":[{"title":"a1","url":"https://example.com/1"}]}`)
	m := NewMergeSearch(primary, &panicSearcher{}, 5)

	done := make(chan struct{})
	var answer string
	var results []SearchResult
	var err error
	go func() {
		defer close(done)
		answer, results, err = m.Search(context.Background(), "q")
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("一路 panic 后 Search 15 秒没返回（兜底交付没生效）")
	}
	if err != nil {
		t.Fatalf("一路 panic 不该让整体失败：err=%v", err)
	}
	if len(results) != 1 || results[0].Title != "a1" {
		t.Fatalf("健康那一路的结果丢了：%+v（answer=%q）", results, answer)
	}
	if !strings.Contains(seen.String(), "merge: DuckDuckGo failed") {
		t.Fatalf("缺的那一路被当成「成功但空」了——日志里必须有 'merge: DuckDuckGo failed'，实得：\n%s", seen.String())
	}
	if !strings.Contains(seen.String(), "合并搜索的这一路中断") {
		t.Fatalf("兜底交付的 error 文案没进日志：\n%s", seen.String())
	}
}

// N13B02 正对照：两路都成功但都为空 ⇒ **不许**出现"某路失败"（否则 N13B01 的日志断言可能恒真）。
func TestB3B02MergeSearchBothEmptyStaysSilent(t *testing.T) {
	seen := captureAgentLog13H(t)
	primary := newSearXNGTestServer(t, `{"results":[]}`)
	m := NewMergeSearch(primary, &emptySearcher{}, 5)

	answer, results, err := m.Search(context.Background(), "q")
	if err != nil || len(results) != 0 || strings.TrimSpace(answer) != "" {
		t.Fatalf("两路都空应是空结果且无错：answer=%q results=%d err=%v", answer, len(results), err)
	}
	logs := seen.String()
	if strings.Contains(logs, "merge: DuckDuckGo failed") || strings.Contains(logs, "merge: SearXNG failed") {
		t.Fatalf("两路都空却报了「某路失败」——N13B01 的判据就不可靠了：\n%s", logs)
	}
}

// N13B03 page_text：一路拨号 panic ⇒ DialContext 必须在预算内返回**可判定的错误**（旧形状挂死）。
// 预算 15s：合跑 -race 时其它包抢核，3s 曾判过负载性假红；这里是"必须返回"，不是"必须秒回"。
func TestB3B03DialPanicIsDeliveredAsErrorNotHang(t *testing.T) {
	seen := captureAgentLog13H(t)
	r := &pageResolver{allowPrivate: true}
	r.lookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}, {IP: net.ParseIP("10.0.0.2")}}, nil
	}
	r.dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "10.0.0.1:") {
			panic("dial-炸")
		}
		return nil, errors.New("connection refused")
	}

	type out struct {
		conn net.Conn
		err  error
	}
	got := make(chan out, 1)
	go func() {
		conn, err := r.DialContext(context.Background(), "tcp", "example.com:80")
		got <- out{conn, err}
	}()
	select {
	case o := <-got:
		if o.conn != nil {
			t.Fatalf("不该拿到连接：%v", o.conn)
		}
		// 两路并发拨号，谁先回不确定：panic 那路赢=「拨号中断」，refused 那路赢=refused。
		// 两者都是“预算内返回的可判定错误”，本针只钉这一点，不钉竞态赢家。
		if o.err == nil || (!strings.Contains(o.err.Error(), "拨号这一路中断") && !strings.Contains(o.err.Error(), "connection refused")) {
			t.Fatalf("一路 panic 必须被交付成可判定的错误（拨号中断或 connection refused），实得 err=%v", o.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("一路拨号 panic 后 DialContext 15 秒没返回（计数式接收永远差一次＝挂死）")
	}
	if !waitLog(seen, "[panic-guard] name=page_text:DialContext panic=dial-炸", 2*time.Second) {
		t.Fatalf("panic 没归属到该站点（[panic-guard] 行缺失）：\n%s", seen.String())
	}
}

// waitLog 是"带截止时间的等日志"，不是固定 sleep：文案先于/晚于返回都可能，必须等到或超时。
func waitLog(buf interface{ String() string }, needle string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), needle) {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return strings.Contains(buf.String(), needle)
}
