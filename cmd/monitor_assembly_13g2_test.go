package main

// 批 13G-2：**接线针**（13G 那五根全是本体针——评审把 :674/:681/:685 三段接线整块摘掉，套件照样全绿）。
// 本文件的每一根都打在"守卫真的接在启动存活链上"这一层：摘任一段必红。
// 判据与字面量逐字沿用 1.6.3-fix.1，不改语义（混入新判据会让 13G 的双向 A/B 认件作废）。

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// captureLog 把全局 log 的输出接走，返回内容读取函数。
// 为什么必须读日志而不是只看返回值：守卫 1 被摘后，守卫 2 会替它报错，
// 只断言"返回非 nil"就会把"整段接线被删"读成通过。
func captureLog(t *testing.T) func() string {
	t.Helper()
	var buf bytes.Buffer
	restore := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(restore) })
	return func() string { return buf.String() }
}

// G2-01 守卫 1 接在 await 的第一段，且脏退出必须关库。
func TestN13G201GuardOneIsWiredAndClosesStore(t *testing.T) {
	seen := captureLog(t)
	closes := 0
	a := &monitorAssembly{closeStore: func() { closes++ }}

	err := a.await(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "no monitor to run (managed=0, credentials=1)") {
		t.Fatalf("摘掉守卫 1 后本用例要红：实得 err=%v", err)
	}
	if closes != 1 {
		t.Fatalf("守卫命中却没关库（脏退出）：closes=%d", closes)
	}
	if strings.Contains(seen(), "waiting on") {
		t.Fatal("守卫 1 命中时不该再打 waiting 行（会让取证以为有 monitor 在跑）")
	}
	if !strings.Contains(seen(), "[start] FATAL: no monitor to run") {
		t.Fatalf("FATAL 行没落日志，现网取证看不到：%q", seen())
	}
}

// G2-02 启动行接在 wg.Wait **之前**，且两个维度都带。
func TestN13G202WaitingLinePrintedBeforeWait(t *testing.T) {
	seen := captureLog(t)
	closes := 0
	a := &monitorAssembly{closeStore: func() { closes++ }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 模拟正常停服：wg 自然返回且不算故障

	a.startUnmanaged(&ilink.Credentials{ILinkBotID: "bot-x"}, func(*ilink.Credentials) {})
	if err := a.await(ctx, 1); err != nil {
		t.Fatalf("正常停服被守卫 2 误判：%v", err)
	}
	line := "[start] waiting on 0 managed-account monitor(s) + 1 unmanaged credential(s)"
	if !strings.Contains(seen(), line) {
		t.Fatalf("摘掉启动行后本用例要红：日志里没找到该行\n实得：%q", seen())
	}
	if closes != 1 {
		t.Fatalf("正常收尾也要关库：closes=%d", closes)
	}
}

// G2-03 守卫 2 接在 wg.Wait **之后**：monitor 自己退光但没人请求关停 ⇒ 必须报错并关库。
func TestN13G203GuardTwoIsWiredOnDirtyExit(t *testing.T) {
	seen := captureLog(t)
	closes := 0
	a := &monitorAssembly{closeStore: func() { closes++ }}

	a.startUnmanaged(&ilink.Credentials{ILinkBotID: "bot-y"}, func(*ilink.Credentials) {})
	err := a.await(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "all monitors exited without shutdown request (managed=0, unmanaged=1)") {
		t.Fatalf("摘掉守卫 2 后本用例要红：实得 err=%v", err)
	}
	if closes != 1 {
		t.Fatalf("守卫 2 命中却没关库：closes=%d", closes)
	}
	if !strings.Contains(seen(), "FATAL: all monitors exited without shutdown request") {
		t.Fatal("守卫 2 的 FATAL 行没落日志")
	}
}

// G2-05 未接管凭据的 wg.Add 在装配体内（摘掉即秒放行）。
// 13H 按评审裁定改形态：**所有断言跑在 monitor 协程退出之前**，且永不释放它——摘线后
// `sync: negative WaitGroup counter` 的 panic 会抢在 `--- FAIL` 之前把测试进程打死，
// 红因就从"这根针断了"退化成"进程崩了"。本用例因此排在 G2-04 之前。
func TestN13G205StartUnmanagedCountsAndWaits(t *testing.T) {
	a := &monitorAssembly{closeStore: func() {}}
	started := make(chan struct{})
	a.startUnmanaged(&ilink.Credentials{ILinkBotID: "bot-w"}, func(*ilink.Credentials) {
		close(started)
		<-make(chan struct{}) // 永久停在此处：Done 不执行，panic 无从发生
	})
	if a.unmanaged != 1 {
		t.Fatalf("unmanaged 计数=%d，应为 1", a.unmanaged)
	}
	<-started
	done := make(chan struct{})
	go func() { a.wg.Wait(); close(done) }()
	select {
	case <-done:
		t.Fatal("monitor 还在跑 wg.Wait 就返回了 ⇒ startUnmanaged 里的 wg.Add 被摘")
	case <-time.After(120 * time.Millisecond):
	}
	// Wait 仍阻塞即为终态；故意不释放协程（见上方注释）。
}

// G2-04 反向保护：真停服（ctx 已取消）不得报守卫 2，也不得留 FATAL 假警报。
// ⚠ 形态登记：本用例**必须**让 monitor 协程真的退出（这是被测形状），所以摘掉 wg.Add 时
// 它仍然以 panic 收场，红因不如 G2-05 干净——按评审 07:0x 裁定"panic 算行为红、形态差"登记。
func TestN13G204RealShutdownDoesNotTripGuardTwo(t *testing.T) {
	seen := captureLog(t)
	a := &monitorAssembly{closeStore: func() {}}
	ctx, cancel := context.WithCancel(context.Background())
	a.startUnmanaged(&ilink.Credentials{ILinkBotID: "bot-z"}, func(*ilink.Credentials) { cancel() })

	if err := a.await(ctx, 1); err != nil {
		t.Fatalf("monitor 因停服而退出被判成故障：%v", err)
	}
	if strings.Contains(seen(), "FATAL") {
		t.Fatalf("正常停服留下假 FATAL：%q", seen())
	}
}

// G2-06 启动期那段循环接在装配里：改成裸 goroutine（v1 的缺陷形状）本用例必须红。
func TestN13G206WireIndependentRuntimesRegistersOnlyEligible(t *testing.T) {
	seen := captureLog(t)
	a := &monitorAssembly{closeStore: func() {}}
	extra := make(map[string]struct{})
	release := make(chan struct{})
	accounts := []store.Account{
		{ID: 10, Status: "active", BotID: "legacy"}, // 自身账号 ⇒ 跳过
		{ID: 11, Status: "disabled", BotID: "off"},  // 非 active ⇒ 跳过
		{ID: 12, Status: "active", BotID: ""},       // 无 botID ⇒ 跳过
		{ID: 13, Status: "active", BotID: "acct3"},  // 唯一该接的
	}
	added := a.wireIndependentRuntimes(context.Background(), accounts, 10, extra, func(context.Context, store.Account) { <-release })

	if added != 1 || a.managed != 1 {
		t.Fatalf("启动期补账号没接进装配：added=%d managed=%d，期望各 1（裸 goroutine 回退形状）", added, a.managed)
	}
	if _, ok := extra["acct3"]; !ok || len(extra) != 1 {
		t.Fatalf("extraMonitorBots 记账不对：%v", extra)
	}
	if _, ok := extra["off"]; ok {
		t.Fatal("disabled 账号被接管了（跳过条件被改坏）")
	}
	if !strings.Contains(seen(), "[account] started independent runtime for account 13 (bot_id=acct3)") {
		t.Fatalf("独立 runtime 的既有日志文案变了，现网取证会假 0 命中：%q", seen())
	}
	done := make(chan struct{})
	go func() { a.wg.Wait(); close(done) }()
	select {
	case <-done:
		t.Fatal("wg.Wait 在 monitor 仍阻塞时返回 ⇒ 该账号没进 wg")
	case <-time.After(120 * time.Millisecond):
	}
	close(release)
	waitTimeout(t, done)
}

// G2-07 运行期打点（评审 13G-2 指定的 W5 替身防线）：登录账号到底进没进 wg，看这条。
func TestN13G207AddedLineCarriesAccountAndRunningTotal(t *testing.T) {
	seen := captureLog(t)
	a := &monitorAssembly{closeStore: func() {}}
	release := make(chan struct{})
	run := func(context.Context, store.Account) { <-release }
	a.startManaged(context.Background(), store.Account{ID: 21}, run)
	a.startManaged(context.Background(), store.Account{ID: 22}, run)

	out := seen()
	for _, want := range []string{
		"[start] managed monitor added (account=21, total=1)",
		"[start] managed monitor added (account=22, total=2)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺打点：%s\n实得：%q", want, out)
		}
	}
	close(release)
}

// G2-08 三条退出路径都必须关库（守卫 1 / 守卫 2 / 正常收尾）。
func TestN13G208EveryExitPathClosesStore(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(a *monitorAssembly) (context.Context, int)
	}{
		{"守卫1命中", func(*monitorAssembly) (context.Context, int) { return context.Background(), 1 }},
		{"守卫2命中", func(a *monitorAssembly) (context.Context, int) {
			a.startUnmanaged(&ilink.Credentials{ILinkBotID: "b"}, func(*ilink.Credentials) {})
			return context.Background(), 1
		}},
		{"正常收尾", func(a *monitorAssembly) (context.Context, int) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			a.startUnmanaged(&ilink.Credentials{ILinkBotID: "b"}, func(*ilink.Credentials) {})
			return ctx, 1
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captureLog(t)
			closes := 0
			a := &monitorAssembly{closeStore: func() { closes++ }}
			ctx, creds := tc.prepare(a)
			_ = a.await(ctx, creds)
			if closes != 1 {
				t.Fatalf("%s 这条路径没关库：closes=%d（脏退出会留 -wal 未落盘）", tc.name, closes)
			}
		})
	}
}

// G2-09 **兜底第二层（结构针）**：只证"接线还在文件里"，不证参数正确——
// 按评审 13G-2 口径**不得当唯一证据**，上面的 G2-01…G2-08 才是判据。
// 它补的是抽不出来的那一格：runStart 有没有调用这些装配。
func TestN13G209AssemblyCallSitesStillPresent(t *testing.T) {
	src := readRepoFile(t, "cmd/start.go")
	for _, want := range []string{
		"monitors.wireIndependentRuntimes(", // 启动期那个调用点
		"monitors.startManaged(",            // 登录回调那个调用点
		"monitors.startUnmanaged(",          // 主循环
		"monitors.await(",                   // 三段守卫的接线
	} {
		if strings.Count(src, want) < 1 {
			t.Fatalf("runStart 里找不到 %s ⇒ 守卫/登记被整段摘掉", want)
		}
	}
	if strings.Contains(src, "go accountRuntimes.RunMonitor(") {
		t.Fatal("裸 goroutine 形状回来了（fix.1 原始缺陷：独立 runtime 不进 wg）")
	}
}

func waitTimeout(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("monitor 已退出但 wg.Wait 不返回 ⇒ wg.Done 漏配")
	}
}

// readRepoFile 读仓库内某文件（go test 的工作目录就是包目录，故从 .. 起算）。
// 只用于上面那根结构兜底针；读不到就 skip，不判失败——它不该成为红的原因。
func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	for _, base := range []string{"../" + rel, rel} {
		if data, err := os.ReadFile(base); err == nil {
			return string(data)
		}
	}
	t.Skipf("读不到 %s，结构兜底针跳过（本体针不受影响）", rel)
	return ""
}
