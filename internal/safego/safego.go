// Package safego 是全仓**唯一**的 goroutine 启动入口（批 B3／P0-8）。
//
// 为什么要有它：Go 语义下**任何一个** goroutine 里未 recover 的 panic 会杀掉整个进程，
// 不是只杀掉那条循环——所以"这个是一次性任务，不用管"不成立。现网 1.6.3 树实测
// 全仓只有 2 处 recover（`ilink/monitor.go`、`messaging/life_engine.go`），其余
// 60 处 `go` 语句裸奔，15 个 ticker 常驻循环文件 recover 全为 0。
//
// 现网侧的放大器（12-04 实测，写在这里是为了说明"崩了看不出来"）：unit 无 `StartLimit*`
// 段 ⇒ systemd 走默认 `StartLimitIntervalUSec=10s`／`Burst=5`，而 `RestartSec=5`
// ⇒ 10 秒窗口最多塞 2 次 < 5 ⇒ **熔断永不触发**，表现成"它自己好了"，实际每次丢掉在途消息。
//
// 用法纪律：
//   - `name` **必须非空且可归属**（`文件:函数` 形状），不许写 "goroutine" 这类无归属值；
//   - 不许在别的包里再写一个 `go`：全仓 `go` 关键字只允许出现在本文件的 SafeGo 里
//     （由 B3 的枚举针钉住，新增绕过即红）；
//   - 需要"实参在启动点求值"的旧形状 `go func(p T){…}(v)` 用 Run1／Run2，
//     它们把参数先绑定再转交 SafeGo，语义与原来逐字对齐。
package safego

import (
	"log"
	"runtime/debug"
	"sync/atomic"
)

// panicCount 是**进程内**累加计数（不落库）：B7-lite 之前"今天崩过几次"读日志，
// 这个数只用于同进程内的自证与测试，不作为跨重启的账。
var panicCount atomic.Int64

// PanicGuardLogPrefix 是打点前缀的字面量唯一来源，测试与运维 grep 都认它。
const PanicGuardLogPrefix = "[panic-guard]"

// SafeGo 启动一条带 panic 防护的 goroutine。
//
// panic 时打**一行**（带截断栈）并吞掉：这条 goroutine 死，进程活，其它账号不受牵连。
func SafeGo(name string, fn func()) {
	if name == "" {
		// 空 name＝读数没有归属，等于把防护变成哑探针（老坑：按物品号放行不看枚数）。
		log.Printf("%s name=MISSING action=launched_without_owner site_has_no_owner", PanicGuardLogPrefix)
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				panicCount.Add(1)
				log.Printf("%s name=%s panic=%v stack=%s", PanicGuardLogPrefix, name, r, shortStack(debug.Stack()))
			}
		}()
		fn()
	}()
}

// Run1 保留 `go func(a A) { … }(v)` 的形状：v 在**启动点**求值，闭包里仍用原参数名。
func Run1[A any](name string, a A, fn func(A)) {
	SafeGo(name, func() { fn(a) })
}

// Run2 保留 `go func(a A, b B) { … }(v1, v2)` 的形状，同上。
func Run2[A, B any](name string, a A, b B, fn func(A, B)) {
	SafeGo(name, func() { fn(a, b) })
}

// LoopExitLogPrefix 只给**常驻循环**的"退出即打点"（批 B3-b）。与 panic-guard 分开是故意的：
// 它不是故障，而是"这个循环已经不跑了"的可见性信号——否则"停摆"和"还没到点"在日志里长得一样。
const LoopExitLogPrefix = "[loop-exit]"

// LoopStartLogPrefix 与 [loop-exit] 成对：只有 start 没有 exit＝循环卡死；只有 exit 没有 start＝
// 启动点没经 SafeGoLoop。手册 lane 的组 2 判据靠这一对，缺任何一半都会把"没跑"读成"还没到点"。
const LoopStartLogPrefix = "[loop-start]"

// SafeGoLoop 是 SafeGo 的**常驻循环**专用入口：启动打一行 `[loop-start]`，
// 退出（正常返回或 panic 被吞后）打一行 `[loop-exit]`。只许用在常驻循环上——一次性站点和
// 每回合热路径用它会把日志刷满、把 [panic-guard] 淹掉（评审 12-05 09:0x 限定形状）。
func SafeGoLoop(name string, fn func()) {
	log.Printf("%s name=%s started", LoopStartLogPrefix, name)
	SafeGo(name, func() {
		defer LogLoopExit(name)
		fn()
	})
}

// LogLoopExit 也单独导出：调用方想自己 defer 时用。
func LogLoopExit(name string) {
	log.Printf("%s name=%s exited", LoopExitLogPrefix, name)
}

// Count 返回本进程内被 SafeGo 吞掉的 panic 次数。
func Count() int64 { return panicCount.Load() }

// shortStack 把整栈压成**一行**且截断：日志按天轮转只留 7 份，栈别把窗口撑爆。
func shortStack(raw []byte) string {
	const limit = 400
	out := make([]byte, 0, limit)
	for _, line := range splitLines(raw) {
		if len(line) == 0 || line[0] == '\t' {
			line = trimLeftSpace(line)
		}
		if len(line) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, ' ')
		}
		out = append(out, line...)
		if len(out) >= limit {
			return string(out[:limit]) + "…"
		}
	}
	return string(out)
}

func splitLines(b []byte) [][]byte {
	var lines [][]byte
	start := 0
	for i := range b {
		if b[i] == '\n' {
			lines = append(lines, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		lines = append(lines, b[start:])
	}
	return lines
}

func trimLeftSpace(b []byte) []byte {
	i := 0
	for i < len(b) && (b[i] == ' ' || b[i] == '\t') {
		i++
	}
	return b[i:]
}
