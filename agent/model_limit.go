package agent

import "github.com/fastclaw-ai/weclaw/config"

func DefaultModelLimit() config.ModelLimit {
	return config.ModelLimit{
		MaxInputTokens:      60000,
		MaxOutputTokens:     8192,
		HistoryBudgetTokens: 16000,
		ReserveOutputTokens: 2048,
		MaxConcurrency:      1,
	}
}

func NormalizeModelLimit(base, override config.ModelLimit) config.ModelLimit {
	if override.MaxInputTokens > 0 {
		base.MaxInputTokens = override.MaxInputTokens
	}
	if override.MaxOutputTokens > 0 {
		base.MaxOutputTokens = override.MaxOutputTokens
	}
	if override.HistoryBudgetTokens > 0 {
		base.HistoryBudgetTokens = override.HistoryBudgetTokens
	}
	if override.ReserveOutputTokens > 0 {
		base.ReserveOutputTokens = override.ReserveOutputTokens
	}
	if override.RPM > 0 {
		base.RPM = override.RPM
	}
	if override.TPM > 0 {
		base.TPM = override.TPM
	}
	if override.RPD > 0 {
		base.RPD = override.RPD
	}
	if override.MaxConcurrency > 0 {
		base.MaxConcurrency = override.MaxConcurrency
	}
	if base.MaxInputTokens <= 0 {
		base.MaxInputTokens = DefaultModelLimit().MaxInputTokens
	}
	if base.MaxOutputTokens <= 0 {
		base.MaxOutputTokens = DefaultModelLimit().MaxOutputTokens
	}
	if base.HistoryBudgetTokens <= 0 {
		base.HistoryBudgetTokens = DefaultModelLimit().HistoryBudgetTokens
	}
	if base.HistoryBudgetTokens > base.MaxInputTokens/2 {
		base.HistoryBudgetTokens = base.MaxInputTokens / 2
	}
	if base.ReserveOutputTokens <= 0 {
		base.ReserveOutputTokens = DefaultModelLimit().ReserveOutputTokens
	}
	if base.ReserveOutputTokens >= base.MaxOutputTokens {
		base.ReserveOutputTokens = base.MaxOutputTokens / 2
	}
	if base.MaxConcurrency <= 0 {
		base.MaxConcurrency = 1
	}
	return base
}
