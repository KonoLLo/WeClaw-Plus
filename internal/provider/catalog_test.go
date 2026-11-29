package provider

import "testing"

func TestCatalogMatchesOfficialEndpoints(t *testing.T) {
	c := Default()
	cases := map[string]string{
		"https://api.openai.com/v1/chat/completions":                               "openai",
		"https://generativelanguage.googleapis.com/v1beta/openai/chat/completions": "gemini",
		"https://api.anthropic.com/v1/messages":                                    "anthropic",
		"https://api.x.ai/v1/chat/completions":                                     "xai",
		"https://open.bigmodel.cn/api/paas/v4/chat/completions":                    "zhipu",
		"https://api.minimax.cn/v1/chat/completions":                               "minimax",
		"https://api.minimax.io/v1/chat/completions":                               "minimax_intl",
	}
	for endpoint, want := range cases {
		got, ok := c.MatchEndpoint(endpoint)
		if !ok || got.ID != want {
			t.Fatalf("MatchEndpoint(%q)=%#v,%v want %s", endpoint, got, ok, want)
		}
	}
}

func TestNormalizeChatEndpointAcceptsBaseAndFullURLs(t *testing.T) {
	cases := map[string]string{
		"https://api.deepseek.com":                     "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/v1":                  "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/v1/chat/completions": "https://api.deepseek.com/v1/chat/completions",
	}
	for raw, want := range cases {
		got, err := NormalizeChatEndpoint("deepseek", raw)
		if err != nil || got != want {
			t.Fatalf("NormalizeChatEndpoint(%q)=%q,%v want %q", raw, got, err, want)
		}
	}
	if _, err := NormalizeChatEndpoint("anthropic", "https://api.anthropic.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := NormalizeChatEndpoint("custom", "http://127.0.0.1:8000/v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := NormalizeChatEndpoint("custom", "http://example.com/v1"); err == nil {
		t.Fatal("remote HTTP endpoint should be rejected")
	}
}

func TestModelsURLForDerivedChatURL(t *testing.T) {
	c := Default()
	got, err := c.ModelsURLFor("custom", "https://gateway.example.com/openai/v1/chat/completions")
	if err != nil || got != "https://gateway.example.com/openai/v1/models" {
		t.Fatalf("models url=%q err=%v", got, err)
	}
}
