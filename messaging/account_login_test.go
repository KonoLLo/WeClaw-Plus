package messaging

import (
	"context"
	"errors"
	"testing"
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
