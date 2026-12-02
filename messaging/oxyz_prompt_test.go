package messaging

import (
	"strings"
	"testing"
)

func TestOXYZThoughtInstructionPreservesReplyLength(t *testing.T) {
	for _, want := range []string{"正常展开", "不要因为写了内心戏就压缩回复"} {
		if !strings.Contains(oxyzThoughtInstruction, want) {
			t.Fatalf("thought instruction should keep reply expansion %q: %s", want, oxyzThoughtInstruction)
		}
	}
	if strings.Contains(oxyzThoughtInstruction, "不因内心戏额外加长") {
		t.Fatal("thought instruction should not cap reply length again")
	}
}
