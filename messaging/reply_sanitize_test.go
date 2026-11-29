package messaging

import (
	"strings"
	"testing"
)

func TestSanitizeUserReplyHidesServerPaths(t *testing.T) {
	input := "文件已生成：/home/vibework/account-1/files/incoming/u/验收结果.docx\n备用路径 /root/.weclaw/config.json"
	got := sanitizeUserReply(input)
	if strings.Contains(got, "/home/") || strings.Contains(got, "/root/") {
		t.Fatalf("server path leaked: %q", got)
	}
	if !strings.Contains(got, "验收结果.docx") || !strings.Contains(got, "config.json") {
		t.Fatalf("filenames missing: %q", got)
	}
}
