package main

// 批 13G：1.6.3-fix.1 三件守卫的摘线针（现网已是 1.6.3-fix.2，重构树缺 fix.1 ⇒ 上线会回退防护）。
// 每根针的判据形态＝"把守卫的 return fmt.Errorf(...) 改成 return nil 必须红"（评审 13G 派单原话）。

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// N13G-01 守卫 1：无 monitor 可跑必须返回非 nil，且字面量与 v1 逐字同形。
func TestN13G01NoMonitorGuardReturnsVisibleError(t *testing.T) {
	err := noMonitorToRunError(0, 0, 1)
	if err == nil {
		t.Fatal("守卫 1 摘线未红：managed+unmanaged==0 时仍返回 nil ⇒ 进程静默秒退")
	}
	if !strings.Contains(err.Error(), "no monitor to run (managed=0, credentials=1)") {
		t.Fatalf("字面量与 v1 不同形，取证 grep 会假 0 命中：%q", err.Error())
	}
	if got := noMonitorToRunError(1, 0, 1); got != nil {
		t.Fatalf("有 1 个 managed monitor 时不该报错，却报了：%v", got)
	}
	if got := noMonitorToRunError(0, 2, 2); got != nil {
		t.Fatalf("有 2 个 unmanaged credential 时不该报错，却报了：%v", got)
	}
}

// N13G-02 守卫 2：wg 全退但没人请求关停必须报错；正常停服（ctx 已取消）必须不报。
func TestN13G02ExitedWithoutShutdownGuard(t *testing.T) {
	if err := monitorsExitedWithoutShutdown(context.Background(), 2, 1); err == nil {
		t.Fatal("守卫 2 摘线未红：ctx 未取消却判成正常退出 ⇒ monitor 集体退出无人知")
	} else if !strings.Contains(err.Error(), "all monitors exited without shutdown request (managed=2, unmanaged=1)") {
		t.Fatalf("字面量与 v1 不同形：%q", err.Error())
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := monitorsExitedWithoutShutdown(canceled, 2, 1); err != nil {
		t.Fatalf("正常 systemctl stop 被误判成故障：%v ⇒ 停服会留 FATAL 假警报", err)
	}
}

// N13G-03 启动行必须同时带上 managed 与 unmanaged 两个数（装配层有没有接上，就看这一行）。
func TestN13G03WaitingLineCarriesBothCounters(t *testing.T) {
	line := waitingOnMonitorsLine(2, 3)
	if !strings.Contains(line, "waiting on 2 managed-account monitor(s) + 3 unmanaged credential(s)") {
		t.Fatalf("启动行缺维度，上线冒烟将无法判断装配是否接上：%q", line)
	}
}

// N13G-04 装配针：独立账号 runtime 必须真的进 wg。
// 批 13G-2 起收口点是 monitorAssembly.startManaged（原 startManagedMonitor）；
// 摘线形态＝去掉方法体内的 wg.Add(1) ⇒ wg.Wait() 会在 monitor 还活着时返回。
func TestN13G04ManagedMonitorsAreWaitedOn(t *testing.T) {
	a := &monitorAssembly{closeStore: func() {}}
	release := make(chan struct{})
	started := make(chan struct{})
	run := func(context.Context, store.Account) {
		close(started)
		<-release
	}

	a.startManaged(context.Background(), store.Account{ID: 7}, run)
	if a.managed != 1 {
		t.Fatalf("managed 计数=%d，应为 1", a.managed)
	}
	<-started

	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("monitor 还在跑，wg.Wait() 就返回了 ⇒ 独立 runtime 未纳入 wg（fix.1 回退形状）")
	case <-time.After(150 * time.Millisecond):
	}

	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor 已退出但 wg.Wait() 仍不返回 ⇒ wg.Done 漏配")
	}
}

// N13G-05 ⑦：账号启动失败必须落进日志（现网只采 log，不采 stdout），
// 否则守卫 2 只能说"所有 monitor 都退了"，真原因消失。
func TestN13G05AccountStartFailureGoesToLogNotStdout(t *testing.T) {
	manager := newRuntimeManager(accountRuntimeServices{})

	var logBuf bytes.Buffer
	restore := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(restore)

	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		t.Skipf("本机无法建管道，跳过 stdout 采集：%v", err)
	}
	oldStdout := os.Stdout
	os.Stdout = pipeW
	outCh := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(pipeR)
		outCh <- string(data)
	}()

	// BotID 为空 ⇒ ilink.LoadCredential 立刻失败，走 RunMonitor 的错误支（纯读，无副作用）。
	manager.RunMonitor(context.Background(), store.Account{ID: 99, BotID: ""})

	os.Stdout = oldStdout
	_ = pipeW.Close()
	stdout := <-outCh
	_ = pipeR.Close()

	logged := logBuf.String()
	if !strings.Contains(logged, "启动账号 99 失败") {
		t.Fatalf("失败行没进日志（现网只采日志）：%q", logged)
	}
	if strings.Contains(stdout, "启动账号 99 失败") {
		t.Fatal("失败行仍写 stdout：fmt.Printf 未改成 log.Printf，现网取证看不到它")
	}
}
