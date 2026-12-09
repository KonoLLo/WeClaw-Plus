package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/messaging"
)

// Server provides an HTTP API for sending messages.
type Server struct {
	clients       []*ilink.Client
	routeBot      func(botID string) (*ilink.Client, *sync.Map, bool)
	defaultBotID  string
	token         string
	addr          string
	contextTokens *sync.Map // userID -> contextToken (from the message handler)
}

// SetContextTokens wires the handler's per-user context-token cache so
// proactive pushes carry the token iLink requires for delivery.
func (s *Server) SetContextTokens(m *sync.Map) {
	s.contextTokens = m
}

// SetAccounts installs a resolver for per-bot clients and context-token
// caches. A request that names "bot_id" is sent through that bot's client with
// that handler's reply context; without it the first bound account is used.
// Resolution is lazy because account runtimes start after the API server.
func (s *Server) SetAccounts(route func(botID string) (*ilink.Client, *sync.Map, bool)) {
	s.routeBot = route
}

// SetDefaultBot pins unqualified API sends to one account and its token cache.
func (s *Server) SetDefaultBot(botID string) {
	s.defaultBotID = strings.TrimSpace(botID)
}

// NewServer creates an API server.
func NewServer(clients []*ilink.Client, addr string) *Server {
	if addr == "" {
		addr = "127.0.0.1:18011"
	}
	return &Server{clients: clients, addr: addr, token: strings.TrimSpace(os.Getenv("WECLAW_API_TOKEN"))}
}

// SendRequest is the JSON body for POST /api/send.
type SendRequest struct {
	To           string `json:"to"`
	Text         string `json:"text,omitempty"`
	MediaURL     string `json:"media_url,omitempty"`     // image/video/file URL
	ContextToken string `json:"context_token,omitempty"` // optional explicit iLink context token
	BotID        string `json:"bot_id,omitempty"`        // optional bound account selector
}

// Run starts the HTTP server. Blocks until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	if s.token == "" {
		return fmt.Errorf("启动 API 必须设置 WECLAW_API_TOKEN（本机监听也需要认证）")
	}
	if _, _, err := net.SplitHostPort(s.addr); err != nil {
		return fmt.Errorf("invalid API listen address: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/send", s.handleSend)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "ok")
	})

	srv := &http.Server{
		Addr:              s.addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}

	safego.SafeGo("server:Run", func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	})

	log.Printf("[api] listening on %s", s.addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func apiDeliveryStatus(textStatus, mediaStatus string, failureCount int) (string, int) {
	if failureCount > 0 {
		if textStatus != "sent" && textStatus != "queued" && mediaStatus != "sent" {
			return "failed", http.StatusBadGateway
		}
		return "partial", http.StatusBadGateway
	}
	if textStatus == "queued" {
		return "queued", http.StatusOK
	}
	return "ok", http.StatusOK
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	if s.token == "" {
		http.Error(w, "API authentication is not configured", http.StatusServiceUnavailable)
		return
	}
	provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(s.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req SendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.To == "" {
		http.Error(w, `"to" is required`, http.StatusBadRequest)
		return
	}
	if req.Text == "" && req.MediaURL == "" {
		http.Error(w, `"text" or "media_url" is required`, http.StatusBadRequest)
		return
	}
	if req.MediaURL != "" {
		if err := messaging.ValidateRemoteMediaURL(req.MediaURL); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	if len(s.clients) == 0 {
		http.Error(w, "no accounts configured", http.StatusServiceUnavailable)
		return
	}

	// Route through the named bot when the caller knows which account owns the
	// conversation; each account has its own client and reply context cache.
	client := s.clients[0]
	tokens := s.contextTokens
	botID := strings.TrimSpace(req.BotID)
	if botID == "" {
		botID = s.defaultBotID
	}
	if botID != "" {
		if s.routeBot == nil {
			http.Error(w, "account routing is not configured", http.StatusServiceUnavailable)
			return
		}
		botClient, botTokens, ok := s.routeBot(botID)
		if !ok || botClient == nil {
			http.Error(w, "unknown bot_id: no client bound to this account", http.StatusNotFound)
			return
		}
		client = botClient
		tokens = botTokens
	}
	ctx := r.Context()

	// iLink requires the per-user context token for delivery; the reply
	// path caches it from each inbound message. Without it the API accepts
	// the send but WeChat never shows it. An explicit token in the request
	// takes precedence; if both are empty the sender falls back to the
	// token persisted on disk.
	contextToken := req.ContextToken
	if contextToken == "" && tokens != nil {
		if v, ok := tokens.Load(req.To); ok {
			contextToken, _ = v.(string)
		}
	}

	textStatus, mediaStatus := "skipped", "skipped"
	var deliveryFailures []string
	if req.Text != "" {
		if err := messaging.SendTextReply(ctx, client, req.To, req.Text, contextToken, ""); err != nil {
			log.Printf("[api] send text failed, queueing pending notification: %v", err)
			if qErr := messaging.EnqueuePendingNotification(client.BotID(), req.To, req.Text); qErr != nil {
				textStatus = "failed"
				deliveryFailures = append(deliveryFailures, "send text failed: "+err.Error()+"; queue failed: "+qErr.Error())
			} else {
				textStatus = "queued"
			}
		} else {
			textStatus = "sent"
			log.Printf("[api] sent text to %s (%d chars)", req.To, len([]rune(req.Text)))
		}

		imageFailures := 0
		for _, imgURL := range messaging.ExtractImageURLs(req.Text) {
			if err := messaging.SendMediaFromURL(ctx, client, req.To, imgURL, contextToken); err != nil {
				imageFailures++
				deliveryFailures = append(deliveryFailures, "extracted image: "+err.Error())
				log.Printf("[api] send extracted image failed: %v", err)
			} else {
				log.Printf("[api] sent extracted image to %s", req.To)
			}
		}
		if imageFailures > 0 {
			deliveryFailures = append(deliveryFailures, fmt.Sprintf("%d extracted image(s) failed", imageFailures))
		}
	}

	if req.MediaURL != "" {
		if err := messaging.SendMediaFromURL(ctx, client, req.To, req.MediaURL, contextToken); err != nil {
			mediaStatus = "failed"
			deliveryFailures = append(deliveryFailures, "send media failed: "+err.Error())
			log.Printf("[api] send media failed: %v", err)
		} else {
			mediaStatus = "sent"
			log.Printf("[api] sent media to %s", req.To)
		}
	}

	status, code := apiDeliveryStatus(textStatus, mediaStatus, len(deliveryFailures))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": status, "text_status": textStatus, "media_status": mediaStatus, "errors": deliveryFailures,
	})
}
