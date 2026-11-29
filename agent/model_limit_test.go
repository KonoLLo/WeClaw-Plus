package agent

import (
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
)

func TestNormalizeModelLimit(t *testing.T) {
	base := DefaultModelLimit()
	got := NormalizeModelLimit(base, config.ModelLimit{
		MaxInputTokens:  48000,
		MaxOutputTokens: 4096,
		RPM:             5,
		TPM:             250000,
		RPD:             20,
		MaxConcurrency:  2,
	})
	if got.MaxInputTokens != 48000 || got.MaxOutputTokens != 4096 || got.RPM != 5 || got.TPM != 250000 || got.RPD != 20 || got.MaxConcurrency != 2 {
		t.Fatalf("unexpected limit: %+v", got)
	}
	if got.HistoryBudgetTokens > got.MaxInputTokens/2 || got.ReserveOutputTokens >= got.MaxOutputTokens {
		t.Fatalf("invalid derived budgets: %+v", got)
	}
}

func TestHTTPAgentUsesPerModelLimit(t *testing.T) {
	ag := NewHTTPAgent(HTTPAgentConfig{
		Model:  "small",
		Models: []string{"small", "large"},
		ModelLimits: map[string]config.ModelLimit{
			"small": {MaxInputTokens: 48000, MaxOutputTokens: 4096, RPM: 5},
			"large": {MaxInputTokens: 60000, MaxOutputTokens: 8192, RPM: 15},
		},
	})
	if got := ag.currentLimit(); got.MaxInputTokens != 48000 || got.RPM != 5 {
		t.Fatalf("small model limit = %+v", got)
	}
	ag.mu.Lock()
	ag.model = "large"
	ag.mu.Unlock()
	if got := ag.currentLimit(); got.MaxInputTokens != 60000 || got.RPM != 15 {
		t.Fatalf("large model limit = %+v", got)
	}
}
