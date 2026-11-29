package messaging

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
)

func TestBuildImagePromptUsesPersonaDescription(t *testing.T) {
	var sawSystem atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if len(request.Tools) != 0 {
			t.Errorf("persona prompt should not expose server tools")
		}
		for _, message := range request.Messages {
			if message.Role == "system" && message.Content == "你是小鱼，三头身Q版人鱼。" {
				sawSystem.Store(true)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"三头身Q版人鱼，蓝色长发，女仆装，海边阳光，插画风"}}]}`))
	}))
	defer server.Close()

	ag := agent.NewHTTPAgent(agent.HTTPAgentConfig{
		Endpoint:     server.URL,
		Model:        "test",
		SystemPrompt: "你是小鱼，三头身Q版人鱼。",
	})
	h := NewHandler(nil, nil)
	h.SetDefaultAgent("http", ag)
	got := h.buildImagePrompt(context.Background(), "user", "小鱼，你觉得你长什么样子的呀。")
	if !sawSystem.Load() {
		t.Fatal("persona system prompt was not included")
	}
	if got != "三头身Q版人鱼，蓝色长发，女仆装，海边阳光，插画风" {
		t.Fatalf("image prompt = %q", got)
	}
}

func TestBuildImagePromptFallsBackWithoutPersonaChatter(t *testing.T) {
	h := NewHandler(nil, nil)
	if got := h.buildImagePrompt(context.Background(), "user", "画一只猫"); got != "画一只猫" {
		t.Fatalf("fallback prompt = %q", got)
	}
}
