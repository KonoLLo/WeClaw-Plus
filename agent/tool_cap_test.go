package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCompleteWithToolsSummarizesAfterRoundCap(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls <= 2 {
			args, _ := json.Marshal(map[string]string{"command": "echo ok"})
			quoted, _ := json.Marshal(string(args))
			_, _ = w.Write([]byte(fmt.Sprintf(
				`{"choices":[{"message":{"content":"","tool_calls":[{"id":"t%d","type":"function","function":{"name":"server_shell","arguments":%s}}]},"finish_reason":"tool_calls"}]}`,
				calls, string(quoted))))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"已总结"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	agent := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0, "")})
	reply, err := agent.completeWithToolsLimit(context.Background(), "conv", []ChatMessage{{Role: "user", Content: "do it"}}, 2)
	if err != nil || reply != "已总结" {
		t.Fatalf("reply=%q err=%v calls=%d", reply, err, calls)
	}
	if calls != 3 {
		t.Fatalf("calls=%d, want 2 tool rounds plus 1 summary request", calls)
	}
}
