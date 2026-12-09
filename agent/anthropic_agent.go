package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const anthropicVersion = "2023-06-01"

func (a *HTTPAgent) usesAnthropicMessages() bool {
	return a.protocol == "anthropic"
}

func (a *HTTPAgent) completeAnthropic(ctx context.Context, messages []ChatMessage, withTools bool, meta dumpSentMeta) (completion, error) {
	if len(meta.Messages) == 0 {
		meta.Messages = messages
	}
	body := map[string]any{"model": a.currentModel(), "max_tokens": a.currentLimit().MaxOutputTokens}
	system, converted, err := anthropicMessages(messages)
	if err != nil {
		return completion{}, err
	}
	if system != "" {
		body["system"] = system
	}
	body["messages"] = converted
	if withTools {
		tools := a.tools
		knowledge := a.knowledgeHandler()
		if tools == nil && a.shell != nil {
			tools = serverShellTools
		}
		if a.office != nil {
			tools = append(append([]map[string]any(nil), tools...), officeTools...)
		}
		if knowledge != nil {
			tools = append(append([]map[string]any(nil), tools...), knowledgeTools...)
		}
		if a.repo != nil {
			tools = append(append([]map[string]any(nil), tools...), repoTools...)
		}
		if a.recallHandler() != nil {
			tools = append(append([]map[string]any(nil), tools...), recallChatTools...)
		}
		if convertedTools := anthropicTools(tools); len(convertedTools) > 0 {
			body["tools"] = convertedTools
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return completion{}, fmt.Errorf("序列化请求失败：%w", err)
	}
	release, err := a.currentLimiter().Acquire(ctx, estimateMessagesTokens(messages)+a.currentLimit().MaxOutputTokens)
	if err != nil {
		return completion{}, err
	}
	defer release()
	start := time.Now()
	res, err := a.doAnthropicComplete(ctx, data, meta)
	if err == nil {
		return res, nil
	}
	if res.status == 0 {
		return completion{}, err
	}
	if res.status == http.StatusBadRequest && strings.Contains(strings.ToLower(res.body), "max_tokens") {
		// max_tokens is required by the Anthropic API; deleting it guarantees
		// another 400. Lower it instead.
		body["max_tokens"] = 4096
		data, _ = json.Marshal(body)
		res, err = a.doAnthropicComplete(ctx, data, meta)
		if err == nil {
			return res, nil
		}
		if res.status == 0 {
			return completion{}, err
		}
	}
	log.Printf("[anthropic] %s HTTP %d: %s", a.currentModel(), res.status, truncateForLog(res.body, 400))
	if retryableHTTPStatus(res.status) && time.Since(start) < httpRetryMaxElapsed && ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return completion{}, ctx.Err()
		case <-time.After(httpRetryDelay):
		}
		res, err = a.doAnthropicComplete(ctx, data, meta)
		if err == nil {
			return res, nil
		}
	}
	// A retry can fail at the transport layer; status 0 means there is no HTTP
	// response to classify. Keep the transport error instead of reporting HTTP 0.
	if res.status == 0 && err != nil {
		return completion{}, err
	}
	return completion{status: res.status, body: res.body}, &HTTPStatusError{Status: res.status, Body: res.body, RetryAfter: res.retryAfter}
}

func (a *HTTPAgent) doAnthropicComplete(ctx context.Context, data []byte, meta dumpSentMeta) (completion, error) {
	a.dumpSentRequest(meta, data)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(data))
	if err != nil {
		return completion{}, fmt.Errorf("创建请求失败：%w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", anthropicVersion)
	if a.apiKey != "" {
		req.Header.Set("x-api-key", a.apiKey)
		req.Header.Set("Authorization", "Bearer "+a.apiKey)
	}
	for k, v := range a.headers {
		req.Header.Set(k, v)
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// ⚠ 同 http_agent.go：必须 %w 带上 context.DeadlineExceeded（批 13 · N13-12）。
			return completion{}, fmt.Errorf("模型响应超时，请稍后再试：%w", context.DeadlineExceeded)
		}
		return completion{}, fmt.Errorf("HTTP 请求失败：%w", err)
	}
	a.logIdentityNoneOnOutbound(meta)
	defer resp.Body.Close()
	body, err := readHTTPResponse(resp.Body)
	if err != nil {
		return completion{status: resp.StatusCode}, fmt.Errorf("读取响应失败：%w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return completion{status: resp.StatusCode, body: string(body), retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}, fmt.Errorf("接口返回 HTTP %d", resp.StatusCode)
	}
	var result struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return completion{}, fmt.Errorf("解析响应失败：%w", err)
	}
	var content []string
	var calls []ToolCall
	for _, block := range result.Content {
		switch block.Type {
		case "text":
			content = append(content, block.Text)
		case "tool_use":
			var tool ToolCall
			tool.ID = block.ID
			tool.Type = "function"
			tool.Function.Name = block.Name
			tool.Function.Arguments = string(block.Input)
			calls = append(calls, tool)
		}
	}
	finish := "stop"
	switch result.StopReason {
	case "tool_use":
		finish = "tool_calls"
	case "max_tokens":
		finish = "length"
	}
	return completion{content: strings.Join(content, "\n"), toolCalls: calls, finishReason: finish}, nil
}

func anthropicMessages(messages []ChatMessage) (string, []anthropicMessage, error) {
	var system []string
	var out []anthropicMessage
	for _, msg := range messages {
		switch strings.ToLower(msg.Role) {
		case "system":
			blocks, err := anthropicContentBlocks(msg.Content)
			if err != nil {
				return "", nil, err
			}
			var texts []string
			for _, block := range blocks {
				if block.Type != "text" {
					return "", nil, fmt.Errorf("Anthropic Messages 协议不支持在 system 消息中发送附件")
				}
				if block.Text != "" {
					texts = append(texts, block.Text)
				}
			}
			if len(texts) > 0 {
				system = append(system, strings.Join(texts, "\n"))
			}
		case "assistant":
			blocks, err := anthropicContentBlocks(msg.Content)
			if err != nil {
				return "", nil, err
			}
			for _, block := range blocks {
				if block.Type != "text" {
					return "", nil, fmt.Errorf("Anthropic Messages 协议不支持在 assistant 消息中发送附件")
				}
			}
			for _, call := range msg.ToolCalls {
				blocks = append(blocks, anthropicBlock{Type: "tool_use", ID: call.ID, Name: call.Function.Name, Input: json.RawMessage(call.Function.Arguments)})
			}
			if len(blocks) > 0 {
				appendAnthropicMessage(&out, "assistant", blocks)
			}
		case "tool":
			blocks, err := anthropicContentBlocks(msg.Content)
			if err != nil {
				return "", nil, err
			}
			var content any
			if text, ok := msg.Content.(string); ok {
				content = text
			} else if len(blocks) > 0 {
				content = blocks
			}
			appendAnthropicMessage(&out, "user", []anthropicBlock{{Type: "tool_result", ToolUseID: msg.ToolCallID, Content: content}})
		default:
			blocks, err := anthropicContentBlocks(msg.Content)
			if err != nil {
				return "", nil, err
			}
			if len(blocks) > 0 {
				appendAnthropicMessage(&out, "user", blocks)
			}
		}
	}
	return strings.Join(system, "\n"), out, nil
}

func appendAnthropicMessage(messages *[]anthropicMessage, role string, blocks []anthropicBlock) {
	if len(*messages) > 0 && (*messages)[len(*messages)-1].Role == role {
		(*messages)[len(*messages)-1].Content = append((*messages)[len(*messages)-1].Content, blocks...)
		return
	}
	*messages = append(*messages, anthropicMessage{Role: role, Content: blocks})
}

func anthropicTools(tools []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		function, _ := tool["function"].(map[string]any)
		if function == nil {
			continue
		}
		out = append(out, map[string]any{
			"name":         function["name"],
			"description":  function["description"],
			"input_schema": function["parameters"],
		})
	}
	return out
}

type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicBlock struct {
	Type      string                `json:"type"`
	Text      string                `json:"text,omitempty"`
	Source    *anthropicImageSource `json:"source,omitempty"`
	ID        string                `json:"id,omitempty"`
	Name      string                `json:"name,omitempty"`
	Input     json.RawMessage       `json:"input,omitempty"`
	ToolUseID string                `json:"tool_use_id,omitempty"`
	Content   any                   `json:"content,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

func anthropicContentBlocks(content any) ([]anthropicBlock, error) {
	switch value := content.(type) {
	case nil:
		return nil, nil
	case string:
		if value == "" {
			return nil, nil
		}
		return []anthropicBlock{{Type: "text", Text: value}}, nil
	case []chatContentPart:
		blocks := make([]anthropicBlock, 0, len(value))
		for i, item := range value {
			switch item.Type {
			case "text":
				if item.Text != "" {
					blocks = append(blocks, anthropicBlock{Type: "text", Text: item.Text})
				}
			case "image_url":
				if item.ImageURL == nil || strings.TrimSpace(item.ImageURL.URL) == "" {
					return nil, fmt.Errorf("Anthropic 图片附件第 %d 个内容块缺少 image_url", i+1)
				}
				block, err := anthropicImageBlockFromDataURL(item.ImageURL.URL)
				if err != nil {
					return nil, fmt.Errorf("转换 Anthropic 图片附件失败：%w", err)
				}
				blocks = append(blocks, block)
			case "video_url":
				return nil, fmt.Errorf("Anthropic Messages 协议不支持视频附件（第 %d 个内容块）", i+1)
			default:
				return nil, fmt.Errorf("Anthropic Messages 协议不支持内容块类型 %q", item.Type)
			}
		}
		return blocks, nil
	case []Attachment:
		blocks := make([]anthropicBlock, 0, len(value))
		for _, attachment := range value {
			mediaType := attachmentMediaType(attachment)
			if strings.HasPrefix(mediaType, "video/") {
				return nil, fmt.Errorf("Anthropic Messages 协议不支持视频附件 %q", attachment.Name)
			}
			if !strings.HasPrefix(mediaType, "image/") {
				return nil, fmt.Errorf("Anthropic Messages 协议不支持附件类型 %q", mediaType)
			}
			data, err := os.ReadFile(attachment.Path)
			if err != nil {
				return nil, fmt.Errorf("读取附件 %q 失败：%w", attachment.Path, err)
			}
			block, err := anthropicImageBlockFromData(mediaType, base64.StdEncoding.EncodeToString(data))
			if err != nil {
				return nil, fmt.Errorf("转换附件 %q 失败：%w", attachment.Path, err)
			}
			blocks = append(blocks, block)
		}
		return blocks, nil
	default:
		return nil, fmt.Errorf("Anthropic Messages 协议不支持消息内容类型 %T", content)
	}
}

func attachmentMediaType(attachment Attachment) string {
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(attachment.MIMEType, ";")[0]))
	if mediaType == "" {
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(mime.TypeByExtension(filepath.Ext(attachment.Path)), ";")[0]))
	}
	return mediaType
}

func anthropicImageBlockFromDataURL(rawURL string) (anthropicBlock, error) {
	header, data, ok := strings.Cut(rawURL, ",")
	if !ok || !strings.HasPrefix(strings.ToLower(header), "data:") {
		return anthropicBlock{}, fmt.Errorf("图片必须是 data URL")
	}
	metadata := strings.Split(header[len("data:"):], ";")
	if len(metadata) == 0 {
		return anthropicBlock{}, fmt.Errorf("图片 data URL 缺少媒体类型")
	}
	isBase64 := false
	for _, parameter := range metadata[1:] {
		if strings.EqualFold(strings.TrimSpace(parameter), "base64") {
			isBase64 = true
			break
		}
	}
	if !isBase64 {
		return anthropicBlock{}, fmt.Errorf("图片 data URL 必须使用 base64 编码")
	}
	return anthropicImageBlockFromData(metadata[0], data)
}

func anthropicImageBlockFromData(mediaType, data string) (anthropicBlock, error) {
	mediaType = strings.ToLower(strings.TrimSpace(strings.Split(mediaType, ";")[0]))
	switch mediaType {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
	default:
		return anthropicBlock{}, fmt.Errorf("Anthropic Messages 协议不支持图片类型 %q", mediaType)
	}
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return anthropicBlock{}, fmt.Errorf("图片 base64 数据无效：%w", err)
	}
	if len(decoded) == 0 {
		return anthropicBlock{}, fmt.Errorf("图片数据不能为空")
	}
	return anthropicBlock{
		Type: "image",
		Source: &anthropicImageSource{
			Type:      "base64",
			MediaType: mediaType,
			Data:      base64.StdEncoding.EncodeToString(decoded),
		},
	}, nil
}
