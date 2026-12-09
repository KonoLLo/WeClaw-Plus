package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// 批 13 · A13：`isModelUnavailable` 与 `ClassifyAgentError` 必须同源。
//
// ⚠ 这里**不能**用「摘掉 isModelUnavailable 里的 ClassifyAgentError 调用 ⇒ 红」当针：
// 两者的判据逐字等价（429 / >=500 / *RateLimitError），摘掉后行为不变 ⇒ 那根针必然 GREEN，
// 属等价重构（不得写「摘线已验」）。
// 真正能红的是把判据改错（例如 `return false`），本测试钉住语义本身。
func TestIsModelUnavailableDelegatesToClassifier(t *testing.T) {
	cases := []struct {
		name          string
		err           error
		wantRetryable bool
		wantKind      string
	}{
		{"429", &HTTPStatusError{Status: 429}, true, AgentErrorRateLimit},
		{"500", &HTTPStatusError{Status: 500}, true, AgentErrorServer},
		{"503", &HTTPStatusError{Status: 503}, true, AgentErrorServer},
		{"599", &HTTPStatusError{Status: 599}, true, AgentErrorServer},
		{"401", &HTTPStatusError{Status: 401}, false, AgentErrorAuth},
		{"403", &HTTPStatusError{Status: 403}, false, AgentErrorAuth},
		{"400", &HTTPStatusError{Status: 400}, false, AgentErrorClient},
		{"限流器", &RateLimitError{Reason: "rpm"}, true, AgentErrorRateLimit},
		{"超时", fmt.Errorf("模型响应超时，请稍后再试：%w", context.DeadlineExceeded), false, AgentErrorTimeout},
		{"裸文本", errors.New("503 bad gateway"), false, AgentErrorUnknown},
		{"nil", nil, false, AgentErrorUnknown},
	}
	for _, c := range cases {
		retryable, kind := ClassifyAgentError(c.err)
		if retryable != c.wantRetryable || kind != c.wantKind {
			t.Fatalf("%s: ClassifyAgentError = (%t, %q), want (%t, %q)",
				c.name, retryable, kind, c.wantRetryable, c.wantKind)
		}
		if got := isModelUnavailable(c.err); got != retryable {
			t.Fatalf("%s: isModelUnavailable = %t，与 ClassifyAgentError 的 retryable=%t 不同源",
				c.name, got, retryable)
		}
	}
}

// TestClassifyAgentErrorIgnoresTextThatMerelyMentionsStatus 是 A13 的行为红针：
// 判据是类型 + 状态码，body 里带 503 字样的 4xx 不得被当成上游故障。
func TestClassifyAgentErrorIgnoresTextThatMerelyMentionsStatus(t *testing.T) {
	err := &HTTPStatusError{Status: 400, Body: `{"error":{"message":"upstream 503 in text"}}`}
	retryable, kind := ClassifyAgentError(err)
	if retryable {
		t.Fatalf("400 不得判可重试：kind=%s", kind)
	}
	if kind != AgentErrorClient {
		t.Fatalf("kind = %q, want %q", kind, AgentErrorClient)
	}
	if isModelUnavailable(err) {
		t.Fatal("isModelUnavailable 不得把 400 判成模型不可用")
	}
}
