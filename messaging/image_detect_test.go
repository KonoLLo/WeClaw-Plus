package messaging

import "testing"

func TestDetectImageRequestSlashOnly(t *testing.T) {
	cases := []struct {
		text   string
		prompt string
		ok     bool
	}{
		{"/图 一只戴帽子的橘猫", "一只戴帽子的橘猫", true},
		{"/图", "", true},
		{"/img a fox", "a fox", true},
		{"画一只戴帽子的橘猫", "", false},
		{"帮我画一张雪景", "", false},
		{"给我生图：赛博朋克夜市", "", false},
		{"出图", "", false},
		{"draw me a cat", "", false},
		{"小鱼，你觉得你长什么样子的呀。画给我看看。", "", false},
	}
	for _, c := range cases {
		prompt, ok := detectImageRequest(c.text)
		if prompt != c.prompt || ok != c.ok {
			t.Errorf("detectImageRequest(%q) = (%q,%v), want (%q,%v)", c.text, prompt, ok, c.prompt, c.ok)
		}
	}
}
