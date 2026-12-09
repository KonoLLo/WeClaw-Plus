package messaging

import "testing"

// 针 (C)-1：标签识别必须大小写不敏感，并容忍空格与属性。
func TestSplitThoughtReplyCaseInsensitiveAndTolerant(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		thought string
		reply   string
		leak    bool
	}{
		{"upper", "<THOUGHT>内心</THOUGHT><REPLY>可见</REPLY>", "内心", "可见", false},
		{"mixed", "<Thought>内心</Thought><Reply>可见</Reply>", "内心", "可见", false},
		{"spaces", "< thought >内心</ thought >< reply >可见</ reply >", "内心", "可见", false},
		{"attrs", `<reply tone="soft">可见</reply>`, "", "可见", false},
		{"close attrs", "<thought>内心</thought ><reply>可见</reply >", "内心", "可见", false},
		{"not a tag", "<thoughtful>这不是标签</thoughtful>", "", "<thoughtful>这不是标签</thoughtful>", false},
		{"upper unclosed", "<THOUGHT>内心</THOUGHT><REPLY>可见", "", "", true},
	}
	for _, tc := range cases {
		thought, reply, err := splitThoughtReply(tc.raw)
		if tc.leak {
			if err == nil {
				t.Fatalf("%s: 期望报错, got thought=%q reply=%q", tc.name, thought, reply)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: 意外报错 %v", tc.name, err)
		}
		if thought != tc.thought || reply != tc.reply {
			t.Fatalf("%s: got thought=%q reply=%q, want %q / %q", tc.name, thought, reply, tc.thought, tc.reply)
		}
	}
}

// 针 (C)-2：兜底路径同样必须大小写不敏感。
func TestSalvageThoughtReplyCaseInsensitive(t *testing.T) {
	thought, reply := salvageThoughtReply("<THOUGHT>内心戏\n<REPLY>可见回复</REPLY>")
	if thought == "" || reply != "可见回复" {
		t.Fatalf("thought=%q reply=%q", thought, reply)
	}
	if _, reply := salvageThoughtReply("<THOUGHT>只有内心没有回复"); reply != "" {
		t.Fatalf("未闭合且无 reply 必须为空, got %q", reply)
	}
}

// 针 (C)-3：剥离必须无条件执行 —— OXYZ 关闭（零值 Handler）也必须剥。
// 若把 h.oxyzSettings().Enabled 门加回去，这里立刻红。
func TestStripInnerMonologueRunsWithOxyzDisabled(t *testing.T) {
	h := &Handler{}
	if h.oxyzSettings().Enabled {
		t.Fatal("前置条件不成立：OXYZ 应为关闭态")
	}
	got := h.stripInnerMonologue("u", "<THOUGHT>内心</THOUGHT><REPLY>可见</REPLY>", false)
	if got != "可见" {
		t.Fatalf("OXYZ 关闭时未剥离: got %q", got)
	}
	// 无标签的普通回复必须原样通过。
	if got := h.stripInnerMonologue("u", "普通回复", false); got != "普通回复" {
		t.Fatalf("普通回复被改动: %q", got)
	}
	// 只有标点、且没有标签时不得被兜底替换（避免误伤表情/省略号回复）。
	if got := h.stripInnerMonologue("u", "……", false); got != "……" {
		t.Fatalf("纯标点回复被兜底替换: %q", got)
	}
}
