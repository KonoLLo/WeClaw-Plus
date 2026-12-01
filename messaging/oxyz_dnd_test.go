package messaging

import (
	"testing"
)

func TestDetectDND(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"等会不要打扰我", true},
		{"别打扰我", true},
		{"半小时别烦我", true},
		{"让我静静", true},
		{"我在忙", false},
		{"你继续", false},
		{"今天好累", false},
	}
	for _, tc := range cases {
		if phrase, ok := detectDND(tc.text); ok != tc.want {
			t.Fatalf("%q: ok=%v want %v", tc.text, ok, tc.want)
		} else if ok && phrase == "" {
			t.Fatalf("%q: missing matched phrase", tc.text)
		}
	}
}
