package messaging

import "testing"

func TestBlockedFeatureRejectsVibeWithUnicodeWhitespace(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{Vibe: false})
	for _, text := range []string{
		"/vibe 做一个网站",
		"/vibe\u3000做一个网站",
		"/vibe\t做一个网站",
		"/vibe：做一个网站",
		"/vibe",
	} {
		if got := h.blockedFeature(text); got != "Vibe" {
			t.Fatalf("blockedFeature(%q) = %q, want Vibe", text, got)
		}
	}
	h.SetAccountPolicy(AccountPolicy{Vibe: true})
	for _, text := range []string{"/vibe\u3000做一个网站", "/vibe 做一个网站"} {
		if got := h.blockedFeature(text); got != "" {
			t.Fatalf("enabled Vibe was blocked for %q: %q", text, got)
		}
	}
}
