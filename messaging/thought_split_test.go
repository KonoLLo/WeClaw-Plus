package messaging

import "testing"

func TestSplitThoughtReply(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		thought string
		reply   string
		leak    bool
	}{
		{"plain", "你好呀", "", "你好呀", false},
		{"normal", "<thought>想发火但忍住了</thought><reply>哦。</reply>", "想发火但忍住了", "哦。", false},
		{"nested", "<thought>我是AI但得扮演她</thought><reply><thought>他好烦</thought>我没事。</reply>", "我是AI但得扮演她\n他好烦", "我没事。", false},
		{"empty thought", "<thought></thought><reply>嗯。</reply>", "", "嗯。", false},
		{"thought only", "<thought>算了</thought>", "算了", "", true},
		{"unclosed thought", "<thought>不说</thought><reply>嗨", "", "", true},
		{"no close thought", "<thought>不说 嗨", "", "", true},
		{"empty reply", "<thought>嗯</thought><reply></reply>", "", "", true},
		{"punct reply", "<thought>嗯</thought><reply>……</reply>", "", "", true},
		{"reply inside", "<reply>前<thought>x</thought>后</reply>", "x", "前后", false},
		{"trailing text", "<reply>你好</reply>尾巴", "", "你好", false},
	}
	for _, tc := range cases {
		thought, reply, err := splitThoughtReply(tc.raw)
		if tc.leak {
			if err == nil {
				t.Fatalf("%s: expected error, got thought=%q reply=%q", tc.name, thought, reply)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error %v", tc.name, err)
		}
		if thought != tc.thought || reply != tc.reply {
			t.Fatalf("%s: got thought=%q reply=%q, want %q / %q", tc.name, thought, reply, tc.thought, tc.reply)
		}
	}
}
