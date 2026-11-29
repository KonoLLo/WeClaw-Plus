package agent

import (
	"strings"
	"testing"
)

func TestMessageWithAttachmentFallbackMentionsResend(t *testing.T) {
	got := MessageWithAttachmentFallback("看看这个", []Attachment{
		{Name: "a.png", Path: "/tmp/a.png", MIMEType: "image/png"},
	})
	if !strings.Contains(got, "/tmp/a.png") {
		t.Fatalf("attachment path missing: %q", got)
	}
	if !strings.Contains(got, "重新发送") {
		t.Fatalf("resend instruction missing: %q", got)
	}
}
