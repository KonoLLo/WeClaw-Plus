package messaging

import (
	"context"
	"errors"
	"testing"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestAccountLoginReservationIsSingleFlight(t *testing.T) {
	h := NewHandler(nil, nil)
	callbacks := AccountLoginCallbacks{FetchQR: func(context.Context) (string, string, error) { return "https://example.test/qr.png", "poll-token", nil }}
	state, err := h.reserveAccountLogin(context.Background(), callbacks)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		state.cancel()
		h.loginMu.Lock()
		h.accountLogin = nil
		h.loginMu.Unlock()
	}()
	if state.qrImage == "" || state.qrToken != "poll-token" || state.ctx == nil {
		t.Fatalf("state=%#v", state)
	}
	if _, err := h.reserveAccountLogin(context.Background(), callbacks); err == nil {
		t.Fatal("a second login must be rejected while one is pending")
	}
	state.cancel()
	select {
	case <-state.ctx.Done():
	default:
		t.Fatal("cancel must stop the login context")
	}
}

func TestAccountLoginFetchFailureDoesNotReserve(t *testing.T) {
	h := NewHandler(nil, nil)
	callbacks := AccountLoginCallbacks{FetchQR: func(context.Context) (string, string, error) { return "", "", errors.New("offline") }}
	if _, err := h.reserveAccountLogin(context.Background(), callbacks); err == nil {
		t.Fatal("fetch failure should be returned")
	}
	if h.accountLogin != nil {
		t.Fatal("failed fetch must not leave a pending login")
	}
}

func TestEncodeQRPNGProducesImage(t *testing.T) {
	png, err := encodeQRPNG("https://liteapp.weixin.qq.com/q/abc?qrcode=def&bot_type=3")
	if err != nil {
		t.Fatal(err)
	}
	if len(png) < 200 || string(png[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("not a png: %d bytes", len(png))
	}
	if _, item := classifyMedia("application/octet-stream", "https://cdn/x", png); item != ilink.ItemTypeImage {
		t.Fatal("encoded qr must classify as image")
	}
}
