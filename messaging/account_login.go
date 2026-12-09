package messaging

import (
	"context"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"rsc.io/qr"
)

const accountLoginTTL = 5 * time.Minute

type AccountLoginCallbacks struct {
	FetchQR      func(context.Context) (imageURL, pollToken string, err error)
	Poll         func(context.Context, string, func(string)) (*ilink.Credentials, error)
	SaveAndStart func(*ilink.Credentials) (int64, error)
}

type accountLoginState struct {
	ctx     context.Context
	cancel  context.CancelFunc
	qrImage string
	qrToken string
}

func (h *Handler) SetAccountLoginCallbacks(callbacks AccountLoginCallbacks) {
	h.mu.Lock()
	h.loginCallbacks = &callbacks
	h.mu.Unlock()
}

func (h *Handler) reserveAccountLogin(ctx context.Context, callbacks AccountLoginCallbacks) (*accountLoginState, error) {
	h.loginMu.Lock()
	defer h.loginMu.Unlock()
	if h.accountLogin != nil {
		return nil, fmt.Errorf("已有一个扫码添加任务在进行")
	}
	qrImage, qrToken, err := callbacks.FetchQR(ctx)
	if err != nil {
		return nil, err
	}
	loginCtx, cancel := context.WithTimeout(context.Background(), accountLoginTTL)
	state := &accountLoginState{ctx: loginCtx, cancel: cancel, qrImage: qrImage, qrToken: qrToken}
	h.accountLogin = state
	return state, nil
}

func (h *Handler) startAccountLogin(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	h.mu.RLock()
	callbacks := h.loginCallbacks
	h.mu.RUnlock()
	if callbacks == nil || callbacks.FetchQR == nil || callbacks.Poll == nil || callbacks.SaveAndStart == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "当前进程没有启用微信扫码添加账号。", msg.ContextToken, clientID)
		return
	}
	state, err := h.reserveAccountLogin(ctx, *callbacks)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, err.Error()+"；/账号 cancel 可取消。", msg.ContextToken, clientID)
		return
	}

	if state.qrImage != "" {
		if err := sendLoginQRCode(ctx, client, msg.FromUserID, state.qrImage, msg.ContextToken); err != nil {
			log.Printf("[accounts] send QR image failed: %v", err)
		}
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, "请用需要添加的微信扫描二维码并在手机确认。5 分钟内有效；/账号 cancel 可取消。", msg.ContextToken, clientID)

	safego.SafeGo("account_login:startAccountLogin:Lock", func() {
		defer func() {
			h.loginMu.Lock()
			if h.accountLogin == state {
				h.accountLogin = nil
			}
			h.loginMu.Unlock()
			state.cancel()
		}()
		creds, err := callbacks.Poll(state.ctx, state.qrToken, nil)
		if err != nil {
			_ = SendTextReply(context.Background(), client, msg.FromUserID, "扫码添加已结束："+err.Error(), msg.ContextToken, clientID)
			return
		}
		if !h.AccountPolicy().Admin {
			_ = SendTextReply(context.Background(), client, msg.FromUserID, "扫码已完成，但当前账号已不再是管理员，未保存新凭据。", msg.ContextToken, clientID)
			return
		}
		accountID, err := callbacks.SaveAndStart(creds)
		if err != nil {
			_ = SendTextReply(context.Background(), client, msg.FromUserID, "扫码成功但启动账号失败："+err.Error(), msg.ContextToken, clientID)
			return
		}
		text := fmt.Sprintf("新账号已绑定并启动，编号 %d。\n\n新账号默认关闭生图、生视频和 Vibe；请让账号主人发送 /setup 配置自己的服务商和密钥。管理员可用 /账号 feature %d all on 开启全部功能。", accountID, accountID)
		_ = SendTextReply(context.Background(), client, msg.FromUserID, text, msg.ContextToken, clientID)
	})
}

func (h *Handler) cancelAccountLogin(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	h.loginMu.Lock()
	state := h.accountLogin
	if state != nil {
		state.cancel()
		h.accountLogin = nil
	}
	h.loginMu.Unlock()
	text := "当前没有进行中的扫码添加任务。"
	if state != nil {
		text = "已取消扫码添加，未保存任何新凭据。"
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, text, msg.ContextToken, clientID)
}

func accountCommandName(trimmed string) string {
	fields := strings.Fields(trimmed)
	if len(fields) > 1 {
		return strings.ToLower(fields[1])
	}
	return ""
}

// sendLoginQRCode 把 iLink 给的扫码地址渲染成真正的二维码图片再发送。
// 上游的 qrcode_img_content 是一个由微信客户端渲染的网页地址，直接下载只会得到 HTML。
func sendLoginQRCode(ctx context.Context, client *ilink.Client, toUserID, content, contextToken string) error {
	png, err := encodeQRPNG(content)
	if err != nil {
		return fmt.Errorf("生成二维码失败：%w", err)
	}
	return sendMediaData(ctx, client, toUserID, "wx-login-qrcode.png", "qrcode", png, "image/png", contextToken)
}

func encodeQRPNG(content string) ([]byte, error) {
	code, err := qr.Encode(content, qr.M)
	if err != nil {
		return nil, err
	}
	return code.PNG(), nil
}
