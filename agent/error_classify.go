package agent

import (
	"context"
	"errors"
	"strings"
)

// 错误分类取值表（批 13 · P1-22A）。
//
// ⚠ A13：本表是**唯一**来源。三个消费方全部经 ClassifyAgentError 取判据，不得各自再写一份：
//   - 本包 router.go 的 isModelUnavailable（只看 retryable）
//   - messaging 的 classifyAgentError（薄封装，转调本函数）
//   - messaging 的 friendlyAgentError（按 kind 出模板句）
//
// 判据是「类型 + 状态码」，不是错误文本。旧的 `strings.Contains(msg, "503")` 判据已删：
// 它会把「body 里恰好带 503 字样的 4xx 错误」误判成上游故障（批 13 N13-10 针）。
const (
	AgentErrorRateLimit     = "rate_limit"
	AgentErrorServer        = "server_error"
	AgentErrorTimeout       = "timeout"
	AgentErrorAuth          = "auth"
	AgentErrorContextLength = "context_length"
	AgentErrorClient        = "client_error"
	AgentErrorUnknown       = "unknown"
)

// ClassifyAgentError 是唯一的错误分类本体。
//
// retryable 只对 rate_limit / server_error 为 true —— 与 isModelUnavailable 的旧语义
// （`Status == 429 || Status >= 500`，或 `*RateLimitError`）逐字等价，本批不扩它的范围：
// 超时不算「模型不可用」，否则 legacy 路径的 provider 降级会在超时也触发（那是 P1-22B）。
//
// ⚠ 例外：context_length 是**唯一**仍看错误文本的分支。理由：provider 的
// 「上下文超长」错误没有任何类型化来源（两个 agent 都只把 HTTP 状态码包成
// *HTTPStatusError），删掉这条判据会让「用 /new 开个新会话再试？」这句永远不出。
// 保留它是为了不丢功能；等上游把它类型化后应改成类型判据。
func ClassifyAgentError(err error) (retryable bool, kind string) {
	if err == nil {
		return false, AgentErrorUnknown
	}
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		switch {
		case statusErr.Status == 429:
			return true, AgentErrorRateLimit
		case statusErr.Status >= 500:
			return true, AgentErrorServer
		case statusErr.Status == 401 || statusErr.Status == 403:
			return false, AgentErrorAuth
		case statusErr.Status >= 400:
			return false, AgentErrorClient
		default:
			return false, AgentErrorUnknown
		}
	}
	var rateErr *RateLimitError
	if errors.As(err, &rateErr) {
		return true, AgentErrorRateLimit
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return false, AgentErrorTimeout
	}
	if isContextLengthMessage(err.Error()) {
		return false, AgentErrorContextLength
	}
	return false, AgentErrorUnknown
}

// isContextLengthMessage 是上面那条例外的实现，只认「上下文超长」这一类措辞。
func isContextLengthMessage(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "context length") ||
		strings.Contains(lower, "context_length") ||
		strings.Contains(lower, "maximum context")
}
