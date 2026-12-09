package safego

import (
	"strings"
	"testing"
)

// B7-lite：SafeGoLoop 必须有 [loop-start]／[loop-exit] 成对打点。
// 摘线口径：删掉 SafeGoLoop 里的启动行 ⇒ 本针红。
func TestSafeGoLoopLogsStartAndExitPair(t *testing.T) {
	seen := capture(t)
	done := make(chan struct{})
	SafeGoLoop("test:pair", func() { close(done) })
	<-done
	waitFor(t, func() bool {
		text := seen.String()
		return strings.Contains(text, LoopStartLogPrefix+" name=test:pair started") &&
			strings.Contains(text, LoopExitLogPrefix+" name=test:pair exited")
	}, "等 [loop-start] 与 [loop-exit] 成对出现")
	text := seen.String()
	if strings.Count(text, LoopStartLogPrefix) != 1 {
		t.Fatalf("启动行数 = %d, want 1:\n%s", strings.Count(text, LoopStartLogPrefix), text)
	}
	if strings.Count(text, LoopExitLogPrefix) != 1 {
		t.Fatalf("退出行数 = %d, want 1:\n%s", strings.Count(text, LoopExitLogPrefix), text)
	}
}
