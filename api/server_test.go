package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func authorizedRequest(method, target, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	return req
}

func TestAPIDeliveryStatusDistinguishesPartialAndFailed(t *testing.T) {
	tests := []struct {
		text, media string
		failures    int
		status      string
		code        int
	}{
		{"sent", "skipped", 0, "ok", http.StatusOK},
		{"queued", "skipped", 0, "queued", http.StatusOK},
		{"sent", "failed", 1, "partial", http.StatusBadGateway},
		{"queued", "failed", 1, "partial", http.StatusBadGateway},
		{"failed", "failed", 2, "failed", http.StatusBadGateway},
	}
	for _, tt := range tests {
		status, code := apiDeliveryStatus(tt.text, tt.media, tt.failures)
		if status != tt.status || code != tt.code {
			t.Errorf("status(%q,%q,%d)=(%q,%d), want (%q,%d)", tt.text, tt.media, tt.failures, status, code, tt.status, tt.code)
		}
	}
}

func TestHandleSendRejectsLocalMediaPath(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "test-token")
	s := NewServer(nil, "127.0.0.1:0")
	req := authorizedRequest(http.MethodPost, "/api/send", `{"to":"user","media_url":"/root/.weclaw/config.json"}`)
	rec := httptest.NewRecorder()
	s.handleSend(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleSendRejectsOversizedBody(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "test-token")
	s := NewServer(nil, "127.0.0.1:0")
	body := `{"to":"user","text":"` + strings.Repeat("a", 1<<20) + `"}`
	req := authorizedRequest(http.MethodPost, "/api/send", body)
	rec := httptest.NewRecorder()
	s.handleSend(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleSendRejectsPrivateMediaURL(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "test-token")
	s := NewServer(nil, "127.0.0.1:0")
	req := authorizedRequest(http.MethodPost, "/api/send", `{"to":"user","media_url":"http://127.0.0.1:8080/secret"}`)
	rec := httptest.NewRecorder()
	s.handleSend(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleSendRequiresConfiguredToken(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "test-token")
	s := NewServer(nil, "127.0.0.1:0")
	req := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"to":"user","text":"hi"}`))
	rec := httptest.NewRecorder()
	s.handleSend(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"to":"user","text":"hi"}`))
	req.Header.Set("Authorization", "Bearer test-token")
	rec = httptest.NewRecorder()
	s.handleSend(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("authorized request reached handler: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAPIRejectsAnyListenWithoutToken(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:18011", "0.0.0.0:18011"} {
		t.Setenv("WECLAW_API_TOKEN", "")
		s := NewServer(nil, addr)
		if err := s.Run(context.Background()); err == nil {
			t.Fatalf("listen %s without token must fail", addr)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"to":"user","text":"hi"}`))
		rec := httptest.NewRecorder()
		s.handleSend(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unconfigured handler status=%d, want 503", rec.Code)
		}
	}
}

func TestHandleSendDefaultBotDoesNotUseFirstClient(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "test-token")
	s := NewServer([]*ilink.Client{ilink.NewClient(&ilink.Credentials{ILinkBotID: "bot-a"})}, "127.0.0.1:0")
	s.SetDefaultBot("bot-b")
	called := ""
	s.SetAccounts(func(botID string) (*ilink.Client, *sync.Map, bool) {
		called = botID
		return nil, nil, false
	})
	req := authorizedRequest(http.MethodPost, "/api/send", `{"to":"user","text":"hi"}`)
	rec := httptest.NewRecorder()
	s.handleSend(rec, req)
	if called != "bot-b" || rec.Code != http.StatusNotFound {
		t.Fatalf("called=%q status=%d body=%s", called, rec.Code, rec.Body.String())
	}
}

func TestHandleSendRejectsUnknownBot(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "test-token")
	s := NewServer([]*ilink.Client{ilink.NewClient(&ilink.Credentials{ILinkBotID: "bot-a"})}, "127.0.0.1:0")
	req := authorizedRequest(http.MethodPost, "/api/send", `{"to":"user","text":"hi","bot_id":"bot-b"}`)
	rec := httptest.NewRecorder()
	s.handleSend(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 without a resolver; body=%s", rec.Code, rec.Body.String())
	}

	s.SetAccounts(func(botID string) (*ilink.Client, *sync.Map, bool) { return nil, nil, false })
	req = authorizedRequest(http.MethodPost, "/api/send", `{"to":"user","text":"hi","bot_id":"bot-b"}`)
	rec = httptest.NewRecorder()
	s.handleSend(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for an unbound account; body=%s", rec.Code, rec.Body.String())
	}
}
