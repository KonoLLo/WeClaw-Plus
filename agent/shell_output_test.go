package agent

import (
	"strings"
	"testing"
)

func TestShellOutputBufferCapsAndKeepsTail(t *testing.T) {
	out := &shellOutputBuffer{limit: 40}
	_, _ = out.Write([]byte(strings.Repeat("a", 30)))
	_, _ = out.Write([]byte(strings.Repeat("b", 30)))
	_, _ = out.Write([]byte(strings.Repeat("c", 10)))

	text, truncated, total := out.result()
	if !truncated || total != 70 {
		t.Fatalf("truncated=%v total=%d, want true/70", truncated, total)
	}
	if len(text) > 40 {
		t.Fatalf("buffered output exceeded cap: %d", len(text))
	}
	if !strings.HasPrefix(text, "aaaa") || !strings.HasSuffix(text, "cccccccccc") {
		t.Fatalf("head/tail not preserved: %q", text)
	}
}

func TestShellOutputBufferKeepsSmallOutput(t *testing.T) {
	out := &shellOutputBuffer{limit: 40}
	_, _ = out.Write([]byte("hello"))
	text, truncated, total := out.result()
	if truncated || total != 5 || text != "hello" {
		t.Fatalf("result = %q truncated=%v total=%d", text, truncated, total)
	}
}
