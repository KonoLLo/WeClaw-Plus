package agent

import "testing"

func TestLimitersSharedAcrossAgentInstances(t *testing.T) {
	first := NewHTTPAgent(HTTPAgentConfig{Endpoint: "https://limiter-shared.test", APIKey: "key-a", Model: "model-a"})
	second := NewHTTPAgent(HTTPAgentConfig{Endpoint: "https://limiter-shared.test", APIKey: "key-a", Model: "model-a"})
	if first.currentLimiter() != second.currentLimiter() {
		t.Fatal("same endpoint/key/model must share one limiter")
	}

	otherKey := NewHTTPAgent(HTTPAgentConfig{Endpoint: "https://limiter-shared.test", APIKey: "key-b", Model: "model-a"})
	if first.currentLimiter() == otherKey.currentLimiter() {
		t.Fatal("different keys must not share a limiter")
	}

	otherModel := NewHTTPAgent(HTTPAgentConfig{Endpoint: "https://limiter-shared.test", APIKey: "key-a", Model: "model-b"})
	if first.currentLimiter() == otherModel.currentLimiter() {
		t.Fatal("different models must not share a limiter")
	}
}
