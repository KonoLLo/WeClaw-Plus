package safego

// B3／P0-8 的本体针：防护本身（recover、归属、计数、参数求值时机）。
// 摘线口径：把 SafeGo 里的 recover 摘掉 ⇒ T1/T4 必红（进程被 panic 带走，表现为测试二进制崩）。

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuf 是带锁的日志缓冲：guard 协程写、测试轮询读，两者并发。
// 用裸 bytes.Buffer 时 -race 会把**量具自己**判红（B3 首轮就是这样，22 条竞态全在这
// 一层），所以这里必须加锁——生产代码的 log.Logger 自带互斥，不受影响。
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func capture(t *testing.T) *syncBuf {
	t.Helper()
	buf := &syncBuf{}
	oldW, oldF := log.Writer(), log.Flags()
	log.SetOutput(buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(oldW); log.SetFlags(oldF) })
	return buf
}

func waitFor(t *testing.T, cond func() bool, why string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("超时等待：%s", why)
}

// T1 panic 被吞：进程存活、日志一行、三个字段齐（name／panic／stack 截断）。
func TestSafeGoRecoversPanicInOneLine(t *testing.T) {
	seen := capture(t)
	done := make(chan struct{})
	SafeGo("test:t1", func() { defer close(done); panic("boom-13h") })
	<-done
	waitFor(t, func() bool { return strings.Contains(seen.String(), PanicGuardLogPrefix) }, "等 [panic-guard] 行")
	line := seen.String()
	if strings.Count(strings.TrimRight(line, "\n"), "\n") != 0 {
		t.Fatalf("打点必须是**一行**（日志按天轮转只留 7 份），实际多行：\n%s", line)
	}
	if len(line) > 800 {
		t.Fatalf("guard 行 %d 字节：栈没截断，一条日志就能撑爆 7 天轮转窗口", len(line))
	}
	for _, want := range []string{"name=test:t1", "panic=boom-13h", "stack="} {
		if !strings.Contains(line, want) {
			t.Fatalf("缺少字段 %q，实际：%s", want, line)
		}
	}
}

// T2 正常路径不受影响：函数确实跑完，且**不打**任何 guard 行（防它变噪音）。
func TestSafeGoQuietWhenNoPanic(t *testing.T) {
	seen := capture(t)
	var mu sync.Mutex
	finished := false
	done := make(chan struct{})
	SafeGo("test:t2", func() { mu.Lock(); finished = true; mu.Unlock(); close(done) })
	<-done
	if !finished {
		t.Fatal("fn 没跑完")
	}
	if strings.Contains(seen.String(), PanicGuardLogPrefix) {
		t.Fatalf("没 panic 却打了 guard 行：%s", seen.String())
	}
}

// T3 空 name＝当场报警（"每个读出来的值都要有归属"）；非空 name 不得触发该行（正对照）。
func TestSafeGoRejectsUnattributedName(t *testing.T) {
	seen := capture(t)
	done := make(chan struct{})
	SafeGo("", func() { close(done) })
	<-done
	if !strings.Contains(seen.String(), "name=MISSING action=launched_without_owner") {
		t.Fatalf("空 name 必须留下可 grep 的报警行，实际：%s", seen.String())
	}
	seen.Reset()
	done2 := make(chan struct{})
	SafeGo("messaging/handler:t3", func() { close(done2) })
	<-done2
	if strings.Contains(seen.String(), "name=MISSING") {
		t.Fatalf("有归属的 name 不该触发 MISSING：%s", seen.String())
	}
}

// T4 计数累加：两次 panic ⇒ Count 增 2（**增量口径**，不读绝对值——同进程内别的用例也会崩）。
func TestSafeGoCountsPanics(t *testing.T) {
	capture(t)
	before := Count()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		SafeGo("test:counting", func() { defer wg.Done(); panic("x") })
	}
	wg.Wait()
	waitFor(t, func() bool { return Count()-before == 2 }, "等计数加到 2")
	if got := Count() - before; got != 2 {
		t.Fatalf("增量=%d, want 2", got)
	}
}

// T7 深栈 panic 必须**被截断成一行**：日志按天轮转只留 7 份，一条 200 层的栈就能把
// 观察窗撑爆。摘掉 shortStack 的 400 字节上限 ⇒ 本用例红。
func TestSafeGoTruncatesDeepStack(t *testing.T) {
	seen := capture(t)
	done := make(chan struct{})
	var dive func(n int)
	dive = func(n int) {
		if n == 0 {
			panic("深栈")
		}
		dive(n - 1)
	}
	SafeGo("test:deep", func() { defer close(done); dive(120) })
	<-done
	waitFor(t, func() bool { return strings.Contains(seen.String(), PanicGuardLogPrefix) }, "等深栈 guard 行")
	line := strings.TrimRight(seen.String(), "\n")
	if strings.Contains(line, "\n") {
		t.Fatalf("深栈日志必须是**一行**，实际 %d 段", strings.Count(line, "\n")+1)
	}
	if len(line) > 900 {
		t.Fatalf("深栈 guard 行 %d 字节，截断没生效（会撑爆 7 份轮转窗口）", len(line))
	}
}

// T5 Run1 的实参在**启动点**求值（这是 `go func(p T){…}(v)` 的原有语义，不许悄悄改成后绑定）。
func TestRun1BindsArgumentAtLaunchTime(t *testing.T) {
	capture(t)
	v := "启动时的值"
	got := make(chan string, 1)
	Run1("test:run1", v, func(a string) { got <- a })
	v = "改后的值" // 若参数在 goroutine 内才求值，这里会赢
	if s := <-got; s != "启动时的值" {
		t.Fatalf("Run1 绑到的是 %q, want 字面量「启动时的值」", s)
	}
}

// T6 Run2 同上，两参数形状（model_pool 那一处用的就是这个）。
func TestRun2BindsBothArguments(t *testing.T) {
	capture(t)
	type pair struct {
		i int
		m string
	}
	got := make(chan pair, 1)
	i, m := 1, "first"
	Run2("test:run2", i, m, func(a int, b string) { got <- pair{a, b} })
	i, m = 99, "second"
	p := <-got
	if p.i != 1 || p.m != "first" {
		t.Fatalf("Run2 绑定错：%+v, want {1 first}", p)
	}
}

// T8 批 B3-b：常驻循环正常返回必须留一行 [loop-exit]，且不得混入 panic-guard。
// 摘线口径：把 SafeGoLoop 里的 `defer LogLoopExit(name)` 摘掉 ⇒ 本用例红。
func TestSafeGoLoopLogsExit(t *testing.T) {
	seen := capture(t)
	done := make(chan struct{})
	SafeGoLoop("test:loop", func() { defer close(done) })
	<-done
	waitFor(t, func() bool { return strings.Contains(seen.String(), LoopExitLogPrefix) }, "等 [loop-exit] 行")
	// B7-lite：SafeGoLoop 现在自带一行 [loop-start]，所以"总输出单行"不再成立；
	// 约束变成"退出打点自身是一行"。
	var exitLine string
	for _, line := range strings.Split(strings.TrimRight(seen.String(), "\n"), "\n") {
		if strings.Contains(line, LoopExitLogPrefix) {
			exitLine = line
		}
	}
	if exitLine == "" {
		t.Fatalf("未捕获退出行：\n%s", seen.String())
	}
	if strings.Count(exitLine, LoopExitLogPrefix) != 1 {
		t.Fatalf("退出打点必须是**一行**：%q", exitLine)
	}
	if !strings.Contains(exitLine, "name=test:loop exited") {
		t.Fatalf("缺 name/exited 字段：%s", exitLine)
	}
	if strings.Contains(exitLine, PanicGuardLogPrefix) {
		t.Fatalf("正常退出不该出现 panic 行：%s", exitLine)
	}
}

// T9 panic 退出：defer 在 unwinding 里先跑 ⇒ 先 [loop-exit] 再 [panic-guard]，两行都要。
func TestSafeGoLoopPanicLogsBothLines(t *testing.T) {
	seen := capture(t)
	SafeGoLoop("test:loop-panic", func() { panic("loop-boom") })
	waitFor(t, func() bool {
		s := seen.String()
		return strings.Contains(s, LoopExitLogPrefix) && strings.Contains(s, PanicGuardLogPrefix)
	}, "等 [loop-exit] 与 [panic-guard] 两行")
	if !strings.Contains(seen.String(), "name=test:loop-panic exited") {
		t.Fatalf("退出行缺 name：%s", seen.String())
	}
}
