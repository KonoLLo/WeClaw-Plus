package messaging

import (
	"compress/gzip"
	"context"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	recallDefaultDays = 30
	recallMaxDays     = 3650
	recallSnippetMax  = 240
	coldReadMaxBytes  = 2 << 20
)

// RecallChat searches the archived lines of one conversation and returns a
// compact excerpt for the recall_chat tool.
func (h *Handler) RecallChat(ctx context.Context, conversationID, query string, days, limit int) (string, error) {
	if h == nil || h.usage == nil {
		return "", fmt.Errorf("回忆库未启用")
	}
	accountID, err := store.ScopedAccountID(conversationID)
	if err != nil {
		return "", err
	}
	if days <= 0 {
		days = recallDefaultDays
	}
	if days > recallMaxDays {
		days = recallMaxDays
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 10 {
		limit = 10
	}
	since := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	hits, err := h.usage.RecallArchive(accountID, conversationID, query, since, limit)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, hit := range hits {
		text := hit.Text
		if hit.IsCold {
			cold, err := readColdArchive(hit.ColdFile)
			if err != nil {
				text = "（该条原话已冷存，读取失败）"
			} else {
				text = cold
			}
		}
		role := "用户"
		if hit.Role == "assistant" {
			role = "你"
		}
		fmt.Fprintf(&b, "%s %s：%s\n", hit.CreatedAt.Format("2006-01-02 15:04"), role, truncateRecallSnippet(text))
	}
	return b.String(), nil
}

func readColdArchive(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("冷存路径为空")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	reader, err := gzip.NewReader(io.LimitReader(file, coldReadMaxBytes))
	if err != nil {
		return "", err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, coldReadMaxBytes))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func truncateRecallSnippet(text string) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= recallSnippetMax {
		return text
	}
	return string([]rune(text)[:recallSnippetMax]) + "…"
}

// prefetchKeywords drops filler words so short, vague messages ("那个好吃的")
// still have a chance of hitting the archive via LIKE fallback.
func prefetchKeywords(text string) string {
	for _, word := range []string{"那个", "这个", "上次", "上回", "说的", "说过", "什么", "来着", "一下", "帮我", "我们", "你还", "记得", "的", "了", "吗", "呢", "呀", "吧", "啊"} {
		text = strings.ReplaceAll(text, word, " ")
	}
	return strings.Join(strings.Fields(text), " ")
}

// prefetchArchive injects a short related-history excerpt for vague short
// messages. The first pass is bounded to 300ms; only on a miss does it spend
// a second model round expanding "那个好吃的" into concrete keywords.
func (h *Handler) prefetchArchive(ctx context.Context, userID, text string, chatter memoryCleanChatter) string {
	if h == nil || h.usage == nil {
		return ""
	}
	query := prefetchKeywords(text)
	if utf8.RuneCountInString(query) < 2 {
		return ""
	}
	accountID, err := store.ScopedAccountID(userID)
	if err != nil {
		return ""
	}
	since := time.Now().Add(-30 * 24 * time.Hour)
	snippet := h.recallSnippet(accountID, userID, []string{query}, since, 300*time.Millisecond)
	if snippet == "" && chatter != nil && h.oxyzSettings().Expand && needsRecallExpansion(text) {
		if keywords := expandRecallQuery(ctx, chatter, text); len(keywords) > 0 {
			snippet = h.recallSnippet(accountID, userID, keywords, since, 400*time.Millisecond)
		}
	}
	if strings.TrimSpace(snippet) == "" {
		return ""
	}
	return "【历史对话摘录（可能相关，未核实）：\n" + snippet + "】"
}

// needsRecallExpansion 标记“指代不清、单靠原词检索会漏”的消息。
func needsRecallExpansion(text string) bool {
	for _, marker := range []string{"那个", "这个", "上次", "上回", "之前", "那天", "那次", "说的", "说过", "来着", "前几天"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// expandRecallQuery 让模型把模糊指代换成具体检索词；只产出检索词，不生成回复。
func expandRecallQuery(ctx context.Context, chatter memoryCleanChatter, text string) []string {
	ctx, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer cancel()
	prompt := fmt.Sprintf(`用户说：「%s」
他想回忆的是哪件具体的事？只把这句话扩写成 2–4 个检索关键词（名词为主，每个 ≤8 字），不要解释。
只输出 JSON：{"keywords":["…","…"]}`, strings.TrimSpace(text))
	raw, err := chatter.ChatClean(ctx, prompt)
	if err != nil {
		return nil
	}
	var out struct {
		Keywords []string `json:"keywords"`
	}
	if err := parseJSONObject(raw, &out); err != nil {
		return nil
	}
	var keywords []string
	for _, word := range out.Keywords {
		word = strings.TrimSpace(word)
		if word == "" || utf8.RuneCountInString(word) > 12 {
			continue
		}
		keywords = append(keywords, word)
		if len(keywords) >= 4 {
			break
		}
	}
	return keywords
}

// recallSnippet 依次执行多个检索词，去重后最多取 4 条；整体有硬超时。
func (h *Handler) recallSnippet(accountID int64, userID string, queries []string, since time.Time, budget time.Duration) string {
	ch := make(chan string, 1)
	safego.SafeGo("recall_chat:recallSnippet", func() {
		var b strings.Builder
		seen := map[string]bool{}
		count := 0
		for _, query := range queries {
			if strings.TrimSpace(query) == "" {
				continue
			}
			hits, err := h.usage.RecallArchive(accountID, userID, query, since, 4)
			if err != nil {
				continue
			}
			for _, hit := range hits {
				key := hit.CreatedAt.Format("01-02 15:04") + "|" + hit.Role + "|" + hit.Text
				if seen[key] {
					continue
				}
				seen[key] = true
				content := hit.Text
				if hit.IsCold {
					cold, err := readColdArchive(hit.ColdFile)
					if err != nil {
						continue
					}
					content = cold
				}
				role := "用户"
				if hit.Role == "assistant" {
					role = "你"
				}
				fmt.Fprintf(&b, "%s %s：%s\n", hit.CreatedAt.Format("2006-01-02 15:04"), role, truncateRecallSnippet(content))
				count++
				if count >= 4 {
					break
				}
			}
			if count >= 4 {
				break
			}
		}
		ch <- b.String()
	})
	select {
	case got := <-ch:
		return got
	case <-time.After(budget):
		return ""
	}
}
