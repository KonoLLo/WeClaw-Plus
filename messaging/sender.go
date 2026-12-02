package messaging

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/google/uuid"
)

const typingTicketTTL = 2 * time.Minute

type typingTicketCacheEntry struct {
	ticket    string
	expiresAt time.Time
}

var (
	typingTicketCache sync.Map
	nowFunc           = time.Now
)

// NewClientID generates a new unique client ID for message correlation.
func NewClientID() string {
	return uuid.New().String()
}

// SendTypingState sends a typing indicator to a user via the iLink sendtyping API.
// It first fetches a typing_ticket via getconfig, then sends the typing status.
func SendTypingState(ctx context.Context, client *ilink.Client, userID, contextToken string) error {
	if cachedTicket := getCachedTypingTicket(userID); cachedTicket != "" {
		if err := client.SendTyping(ctx, userID, cachedTicket, ilink.TypingStatusTyping); err == nil {
			log.Printf("[sender] sent typing indicator to %s", userID)
			return nil
		}
		invalidateCachedTypingTicket(userID)
	}

	// Get typing ticket
	configResp, err := client.GetConfig(ctx, userID, contextToken)
	if err != nil {
		return fmt.Errorf("获取输入状态配置失败：%w", err)
	}
	if configResp.Ret != 0 {
		return fmt.Errorf("获取配置失败：ret=%d，errmsg=%s", configResp.Ret, configResp.ErrMsg)
	}
	if configResp.TypingTicket == "" {
		return fmt.Errorf("配置接口没有返回 typing_ticket")
	}

	// Send typing
	if err := client.SendTyping(ctx, userID, configResp.TypingTicket, ilink.TypingStatusTyping); err != nil {
		return fmt.Errorf("发送输入状态失败：%w", err)
	}
	cacheTypingTicket(userID, configResp.TypingTicket)

	log.Printf("[sender] sent typing indicator to %s", userID)
	return nil
}

func getCachedTypingTicket(userID string) string {
	if userID == "" {
		return ""
	}

	v, ok := typingTicketCache.Load(userID)
	if !ok {
		return ""
	}

	entry, ok := v.(typingTicketCacheEntry)
	if !ok || entry.ticket == "" || !nowFunc().Before(entry.expiresAt) {
		typingTicketCache.Delete(userID)
		return ""
	}

	return entry.ticket
}

func cacheTypingTicket(userID, ticket string) {
	if userID == "" || ticket == "" {
		return
	}

	typingTicketCache.Store(userID, typingTicketCacheEntry{
		ticket:    ticket,
		expiresAt: nowFunc().Add(typingTicketTTL),
	})
}

func invalidateCachedTypingTicket(userID string) {
	if userID == "" {
		return
	}
	typingTicketCache.Delete(userID)
}

func formatOutgoingText(text string) string {
	return MarkdownToPlainText(wechatLines(sanitizeUserReply(text)))
}

// SendTextReply sends a text reply to a user through the iLink API.
// If clientID is empty, a new one is generated.
func sendTextPayload(ctx context.Context, client *ilink.Client, toUserID, text, contextToken string) error {
	// Every standalone text message needs a fresh client_id. Reusing the
	// inbound ID makes later async notices in the same task disappear in WeChat.
	clientID := NewClientID()
	if contextToken == "" {
		token, err := ilink.LoadContextToken(client.BotID(), toUserID)
		if err != nil {
			return fmt.Errorf("加载会话令牌失败：%w", err)
		}
		contextToken = token
	}

	req := buildSendMessageRequest(client, toUserID, contextToken, clientID, []ilink.MessageItem{
		{
			Type: ilink.ItemTypeText,
			TextItem: &ilink.TextItem{
				Text: text,
			},
		},
	})

	if err := sendMessageRequest(ctx, client, req); err != nil {
		return err
	}

	log.Printf("[sender] sent reply to %s: %q", toUserID, truncate(text, 50))
	return nil
}

func SendTextReply(ctx context.Context, client *ilink.Client, toUserID, text, contextToken, _ string) error {
	return sendTextPayload(ctx, client, toUserID, formatOutgoingText(text), contextToken)
}

// SendMarkdownReply sends preformatted markdown without wrapping the whole
// message in a code block or doubling line breaks inside fenced sections.
func SendMarkdownReply(ctx context.Context, client *ilink.Client, toUserID, text, contextToken, _ string) error {
	body := strings.TrimSpace(MarkdownToPlainText(sanitizeUserReply(text)))
	return sendTextPayload(ctx, client, toUserID, body, contextToken)
}

// SendMessageItem sends one structured iLink item as a standalone message.
func SendMessageItem(ctx context.Context, client *ilink.Client, toUserID string, item ilink.MessageItem, contextToken, clientID string) error {
	if clientID == "" {
		clientID = NewClientID()
	}

	req := buildSendMessageRequest(client, toUserID, contextToken, clientID, []ilink.MessageItem{item})
	if err := sendMessageRequest(ctx, client, req); err != nil {
		return err
	}

	log.Printf("[sender] sent item type=%d to %s", item.Type, toUserID)
	return nil
}

// SendToolCallStart sends an openclaw-weixin 2.4.x tool-call progress start item.
func SendToolCallStart(ctx context.Context, client *ilink.Client, toUserID, toolName, toolCallID, contextToken, clientID string) error {
	item := ilink.MessageItem{
		Type:         ilink.ItemTypeToolCallStart,
		CreateTimeMs: nowMillis(),
		IsCompleted:  false,
		ToolCallStartItem: &ilink.ToolCallStartItem{
			ToolName:   toolName,
			ToolCallID: toolCallID,
		},
	}
	return SendMessageItem(ctx, client, toUserID, item, contextToken, clientID)
}

// SendToolCallResult sends an openclaw-weixin 2.4.x tool-call progress result item.
func SendToolCallResult(ctx context.Context, client *ilink.Client, toUserID, toolName, toolCallID, status, contextToken, clientID string) error {
	item := ilink.MessageItem{
		Type:         ilink.ItemTypeToolCallResult,
		CreateTimeMs: nowMillis(),
		IsCompleted:  true,
		ToolCallResultItem: &ilink.ToolCallResultItem{
			ToolName:   toolName,
			ToolCallID: toolCallID,
			Status:     normalizeToolStatus(status),
		},
	}
	return SendMessageItem(ctx, client, toUserID, item, contextToken, clientID)
}

func buildSendMessageRequest(client *ilink.Client, toUserID, contextToken, clientID string, items []ilink.MessageItem) *ilink.SendMessageRequest {
	return &ilink.SendMessageRequest{
		Msg: ilink.SendMsg{
			FromUserID:   client.BotID(),
			ToUserID:     toUserID,
			ClientID:     clientID,
			MessageType:  ilink.MessageTypeBot,
			MessageState: ilink.MessageStateFinish,
			ItemList:     items,
			ContextToken: contextToken,
		},
		BaseInfo: ilink.BuildBaseInfo(),
	}
}

func sendMessageRequest(ctx context.Context, client *ilink.Client, req *ilink.SendMessageRequest) error {
	resp, err := client.SendMessage(ctx, req)
	if err != nil {
		return fmt.Errorf("发送消息失败：%w", err)
	}

	if resp.Ret != 0 {
		return fmt.Errorf("发送消息失败：ret=%d，errmsg=%s", resp.Ret, resp.ErrMsg)
	}
	rememberOutboundText(client, req, resp)
	return nil
}

func rememberOutboundText(client *ilink.Client, req *ilink.SendMessageRequest, resp *ilink.SendMessageResponse) {
	if client == nil || req == nil || resp == nil || resp.MessageID == "" {
		return
	}
	var bodies []string
	for _, item := range req.Msg.ItemList {
		if item.Type == ilink.ItemTypeText && item.TextItem != nil {
			if text := strings.TrimSpace(item.TextItem.Text); text != "" {
				bodies = append(bodies, text)
			}
		}
	}
	if len(bodies) == 0 {
		return
	}
	rememberQuoteMessage(client.BotID(), req.Msg.ToUserID, "outbound", strings.Join(bodies, "\n\n"), resp.MessageID.String())
}

func nowMillis() int64 {
	return time.Now().UnixMilli()
}

func normalizeToolStatus(status string) string {
	switch status {
	case "completed", "failed", "blocked":
		return status
	default:
		return "unknown"
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
