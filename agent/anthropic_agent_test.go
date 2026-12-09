package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAnthropicProtocolRequestAndToolResponse(t *testing.T) {
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("anthropic-version"); got != anthropicVersion {
			t.Errorf("anthropic-version=%q", got)
		}
		if got := r.Header.Get("x-api-key"); got != "secret" {
			t.Errorf("x-api-key=%q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stop_reason":"tool_use","content":[{"type":"text","text":"准备执行"},{"type":"tool_use","id":"tool-1","name":"server_shell","input":{"command":"go test ./..."}}]}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:         server.URL,
		Protocol:         "anthropic",
		APIKey:           "secret",
		Model:            "claude-test",
		MaxHistory:       3,
		Timeout:          5e9,
		ToolResultBudget: 1000,
	})
	ag.tools = serverShellTools
	res, err := ag.completeOnce(context.Background(), []ChatMessage{
		{Role: "system", Content: "你是测试助手"},
		{Role: "user", Content: "运行测试"},
	}, true, dumpSentMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if received["system"] != "你是测试助手" {
		t.Fatalf("system=%v", received["system"])
	}
	if received["model"] != "claude-test" {
		t.Fatalf("model=%v", received["model"])
	}
	tools, ok := received["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools=%v", received["tools"])
	}
	first, _ := tools[0].(map[string]any)
	if _, hasInputSchema := first["input_schema"]; !hasInputSchema {
		t.Fatalf("tool schema=%v", first)
	}
	if len(res.toolCalls) != 1 || res.toolCalls[0].Function.Name != "server_shell" {
		t.Fatalf("tool calls=%#v", res.toolCalls)
	}
	if res.content != "准备执行" || res.finishReason != "tool_calls" {
		t.Fatalf("completion=%#v", res)
	}
}

func TestAnthropicProtocolDoesNotUseOpenAIAuthOnly(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") == "" {
			t.Error("missing x-api-key")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Protocol: "anthropic", APIKey: "secret", Model: "m", Timeout: 5e9})
	res, err := ag.completeOnce(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, false, dumpSentMeta{})
	if err != nil || res.content != "ok" {
		t.Fatalf("res=%#v err=%v", res, err)
	}
}

func TestAnthropicMessagesConvertImagesAndPreserveOrder(t *testing.T) {
	_, messages, err := anthropicMessages([]ChatMessage{{
		Role: "user",
		Content: []chatContentPart{
			{Type: "text", Text: "before"},
			{Type: "image_url", ImageURL: &chatMediaURL{URL: "data:image/png;base64,aW1hZ2U="}},
			{Type: "text", Text: "after"},
			{Type: "image_url", ImageURL: &chatMediaURL{URL: "data:image/jpeg;base64,c2Vjb25k"}},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Role != "user" {
		t.Fatalf("messages=%#v", messages)
	}
	blocks := messages[0].Content
	if len(blocks) != 4 {
		t.Fatalf("content block count=%d, want 4: %#v", len(blocks), blocks)
	}
	for i, want := range []string{"text", "image", "text", "image"} {
		if blocks[i].Type != want {
			t.Fatalf("block %d type=%q, want %q", i, blocks[i].Type, want)
		}
	}
	if blocks[0].Text != "before" || blocks[2].Text != "after" {
		t.Fatalf("text order was not preserved: %#v", blocks)
	}
	if blocks[1].Source == nil || blocks[1].Source.Type != "base64" || blocks[1].Source.MediaType != "image/png" || blocks[1].Source.Data != "aW1hZ2U=" {
		t.Fatalf("first image source=%#v", blocks[1].Source)
	}
	if blocks[3].Source == nil || blocks[3].Source.MediaType != "image/jpeg" || blocks[3].Source.Data != "c2Vjb25k" {
		t.Fatalf("second image source=%#v", blocks[3].Source)
	}
}

func TestAnthropicMessagesConvertAttachmentImage(t *testing.T) {
	imagePath := filepath.Join(t.TempDir(), "sample.png")
	imageData := []byte("attachment-image")
	if err := os.WriteFile(imagePath, imageData, 0o600); err != nil {
		t.Fatal(err)
	}
	_, messages, err := anthropicMessages([]ChatMessage{{
		Role:    "user",
		Content: []Attachment{{Path: imagePath, MIMEType: "image/png", Name: "sample.png"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || len(messages[0].Content) != 1 {
		t.Fatalf("messages=%#v", messages)
	}
	block := messages[0].Content[0]
	if block.Type != "image" || block.Source == nil {
		t.Fatalf("image block=%#v", block)
	}
	if block.Source.Type != "base64" || block.Source.MediaType != "image/png" || block.Source.Data != base64.StdEncoding.EncodeToString(imageData) {
		t.Fatalf("image source=%#v", block.Source)
	}
}

func TestAnthropicMessagesRejectVideoAttachments(t *testing.T) {
	tests := []struct {
		name    string
		content any
	}{
		{
			name:    "attachment",
			content: []Attachment{{Path: "sample.mp4", MIMEType: "video/mp4", Name: "sample.mp4"}},
		},
		{
			name: "native content part",
			content: []chatContentPart{{
				Type:     "video_url",
				VideoURL: &chatMediaURL{URL: "data:video/mp4;base64,dmlkZW8="},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := anthropicMessages([]ChatMessage{{Role: "user", Content: tt.content}})
			if err == nil || !strings.Contains(err.Error(), "不支持视频附件") {
				t.Fatalf("error=%v, want explicit video attachment error", err)
			}
		})
	}
}

func TestAnthropicCompleteRejectsVideoBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Protocol: "anthropic", Model: "claude-test", Timeout: 5e9})
	_, err := ag.completeOnce(context.Background(), []ChatMessage{{
		Role: "user",
		Content: []chatContentPart{{
			Type:     "video_url",
			VideoURL: &chatMediaURL{URL: "data:video/mp4;base64,dmlkZW8="},
		}},
	}}, false, dumpSentMeta{})
	if err == nil || !strings.Contains(err.Error(), "不支持视频附件") {
		t.Fatalf("error=%v, want explicit video attachment error", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("request count=%d, want 0", got)
	}
}
