package messaging

import "testing"

func TestSalvageThoughtReply(t *testing.T) {
	thought, reply := salvageThoughtReply("<thought>这家伙又在使唤我\n<reply>好啦，我这就去看。</reply>")
	if thought == "" || reply != "好啦，我这就去看。" {
		t.Fatalf("thought=%q reply=%q", thought, reply)
	}

	thought, reply = salvageThoughtReply("<thought>完整内心</thought><reply>可见回复</reply>")
	if thought != "完整内心" || reply != "可见回复" {
		t.Fatalf("thought=%q reply=%q", thought, reply)
	}

	if _, reply := salvageThoughtReply("<thought>只有内心没有回复"); reply != "" {
		t.Fatalf("unclosed thought without reply must be empty, got %q", reply)
	}

	if _, reply := salvageThoughtReply("普通的一句话"); reply != "普通的一句话" {
		t.Fatalf("plain text = %q", reply)
	}
}
