package messaging

import (
	"errors"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
)

func TestBuildFallbackPrompt(t *testing.T) {
	prompt := buildFallbackPrompt(&agent.FallbackRequiredError{
		Primary:   "gemini",
		Fallbacks: []string{"glm"},
		Cause:     errors.New("HTTP 429"),
	})
	for _, want := range []string{"gemini", "HTTP 429", "glm", "/retry", "/switch", "/cancel", "5 分钟"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q: %s", want, prompt)
		}
	}
}
