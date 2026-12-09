package main

import (
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
)

func newGeminiVideoAnalyzer(cfg *config.Config) *agent.GeminiVideoAnalyzer {
	video := cfg.VideoUnderstanding
	if !video.Enabled {
		return nil
	}
	key := strings.TrimSpace(video.APIKey)
	if key == "" {
		if ag, ok := cfg.Agents[cfg.DefaultAgent]; ok && strings.Contains(ag.Endpoint, "generativelanguage.googleapis.com") {
			key = ag.APIKey
		}
	}
	if key == "" {
		for _, ag := range cfg.Agents {
			if strings.Contains(ag.Endpoint, "generativelanguage.googleapis.com") && strings.TrimSpace(ag.APIKey) != "" {
				key = ag.APIKey
				break
			}
		}
	}
	if key == "" {
		log.Printf("[video] native understanding disabled: missing Gemini API key")
		return nil
	}
	endpoint := strings.TrimSpace(video.Endpoint)
	if endpoint == "" {
		endpoint = "https://generativelanguage.googleapis.com"
	}
	if idx := strings.Index(endpoint, "/v1beta/openai"); idx >= 0 {
		endpoint = endpoint[:idx]
	}
	timeout := time.Duration(video.TimeoutSeconds) * time.Second
	analyzer := agent.NewGeminiVideoAnalyzer(key, video.Model, endpoint, video.FPS, timeout)
	log.Printf("[video] native understanding ready: model=%s fps=%.1f", videoModelOrDefault(video), analyzer.FPS())
	return analyzer
}

func videoModelOrDefault(video config.VideoUnderstandingConfig) string {
	if strings.TrimSpace(video.Model) == "" {
		return "gemini-3.5-flash-lite"
	}
	return video.Model
}
