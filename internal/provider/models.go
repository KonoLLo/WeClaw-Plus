package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Model is a provider model as returned by the standard listing endpoint.
type Model struct {
	ID          string
	DisplayName string
}

// ListModels authenticates against the provider's /models endpoint. A failure
// is informational: free providers may not expose the endpoint, and setup can
// still accept a manually entered model name.
func ListModels(ctx context.Context, protocol, modelsURL, apiKey string) ([]Model, error) {
	if strings.TrimSpace(modelsURL) == "" {
		return nil, fmt.Errorf("模型列表地址为空")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("API Key 为空")
	}
	requestCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建模型列表请求失败：%w", err)
	}
	if protocol == ProtocolAnthropic {
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if isGeminiModelsURL(modelsURL) {
		req.Header.Set("x-goog-api-key", apiKey)
	} else {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接模型列表：%w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("读取模型列表失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("模型列表返回 HTTP %d：%s", resp.StatusCode, compactResponse(body))
	}
	var payload struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Title       string `json:"title"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
		Models []struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("模型列表不是有效 JSON：%w", err)
	}
	seen := make(map[string]struct{}, len(payload.Data)+len(payload.Models))
	out := make([]Model, 0, len(payload.Data)+len(payload.Models))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		name := firstNonEmpty(item.DisplayName, item.Title, item.Name, id)
		out = append(out, Model{ID: id, DisplayName: name})
	}
	for _, item := range payload.Models {
		id := strings.TrimPrefix(strings.TrimSpace(item.Name), "models/")
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		name := firstNonEmpty(item.DisplayName, id)
		out = append(out, Model{ID: id, DisplayName: name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func isGeminiModelsURL(modelsURL string) bool {
	u, err := url.Parse(strings.TrimSpace(modelsURL))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, "generativelanguage.googleapis.com") ||
		strings.Contains(strings.ToLower(u.Path), "/v1beta/models")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func compactResponse(body []byte) string {
	text := strings.TrimSpace(string(body))
	text = strings.ReplaceAll(text, "\n", " ")
	if len([]rune(text)) > 220 {
		return string([]rune(text)[:220]) + "…"
	}
	return text
}
