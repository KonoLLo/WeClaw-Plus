package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

type vibeSessionFactory interface {
	NewVibeSession(string, string, ...VibeSessionOptions) (VibeChatter, error)
}

var _ vibeSessionFactory = (*HTTPAgent)(nil)
var _ vibeSessionFactory = (*RoutingAgent)(nil)

func TestVibeSessionSearchAndElevationTools(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		switch calls {
		case 1:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"id":"s1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"go docs\"}"}}]},"finish_reason":"tool_calls"}]}`))
		case 2:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"id":"e1","type":"function","function":{"name":"vibe_request_elevation","arguments":"{\"command\":\"systemctl restart nginx\",\"reason\":\"reload\"}"}}]},"finish_reason":"tool_calls"}]}`))
		default:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"done"},"finish_reason":"stop"}]}`))
		}
	}))
	defer server.Close()
	primary := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test"})
	searched, elevated := false, false
	session, err := primary.NewVibeSession(t.TempDir(), "", VibeSessionOptions{
		Search: func(ctx context.Context, query string) (string, error) {
			searched = query == "go docs"
			return "source result", nil
		},
		Elevation: func(ctx context.Context, command, reason string) (string, error) {
			elevated = command == "systemctl restart nginx" && reason == "reload"
			return "approved", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := session.Chat(context.Background(), "do it")
	if err != nil || reply != "done" || !searched || !elevated || calls != 3 {
		t.Fatalf("reply=%q err=%v searched=%v elevated=%v calls=%d", reply, err, searched, elevated, calls)
	}
}

func TestVibeSessionUsesScopedUserIDForArtifacts(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	primary := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test"})
	session, err := primary.NewVibeSession(t.TempDir(), "", VibeSessionOptions{UserID: "account:1/user:u1"})
	if err != nil {
		t.Fatal(err)
	}
	concrete, ok := session.(*VibeSession)
	if !ok {
		t.Fatalf("session type=%T, want *VibeSession", session)
	}
	if concrete.conversationID != "account:1/user:u1" {
		t.Fatalf("conversationID=%q, want scoped user ID", concrete.conversationID)
	}
}

func TestVibeSessionUsesDedicatedPromptAndTools(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	command := "printf vibe-ok"
	if runtime.GOOS == "windows" {
		command = "echo vibe-ok"
	}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []json.RawMessage `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		if calls == 1 {
			if len(request.Tools) == 0 {
				t.Error("Vibe request must expose server_shell")
			}
			if len(request.Messages) == 0 || !strings.Contains(request.Messages[0].Content, "编程与办公自动化") {
				t.Errorf("dedicated Vibe prompt missing: %+v", request.Messages)
			}
			args, _ := json.Marshal(map[string]string{"command": command})
			quotedArgs, _ := json.Marshal(string(args))
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"id":"v1","type":"function","function":{"name":"server_shell","arguments":` + string(quotedArgs) + `}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"完成"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	primary := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test"})
	session, err := primary.NewVibeSession(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := session.Chat(context.Background(), "做一个工具")
	if err != nil || reply != "完成" || calls != 2 {
		t.Fatalf("reply=%q err=%v calls=%d", reply, err, calls)
	}
}
