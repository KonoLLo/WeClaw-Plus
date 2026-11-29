package messaging

import (
	"strings"
	"testing"
)

func TestDetectIndirectImageRequest(t *testing.T) {
	prompt, ok := detectImageRequest("小鱼，你觉得你长什么样子的呀。画给我看看。")
	if !ok || !strings.Contains(prompt, "小鱼") {
		t.Fatalf("indirect image request = %q ok=%v", prompt, ok)
	}
	prompt, ok = detectImageRequest("画给我瞧瞧一只戴帽子的橘猫")
	if !ok || prompt != "一只戴帽子的橘猫" {
		t.Fatalf("indirect prompt = %q ok=%v", prompt, ok)
	}
	if _, ok := detectImageRequest("我刚才让你画的那只猫挺好看"); ok {
		t.Fatal("ordinary chat about a previous drawing should not trigger image generation")
	}
}

func TestDetectImageTable(t *testing.T) {
	for _, s := range []string{
		"画一只戴帽子的橘猫",
		"帮我画一张雪景",
		"给我生图：赛博朋克夜市",
		"出图",
		"/图 一只戴帽子的橘猫",
		"/图",
		"draw me a cat",
		"generate an image of a fox",
		"今天天气怎么样",
		"你好",
		"这句话里的图是什么意思",
		"我刚才让你画的那只猫挺好看",
		"帮我看看这个方案",
		"模型有哪些",
		"这个视频里的人物是谁",
		"给我生图：赛博朋克夜市",
		"生一张海报",
		"draw me a cat",
		"please draw a fox in the snow",
	} {
		p, ok := detectImageRequest(s)
		t.Logf("%-24q ok=%-5v prompt=%q", s, ok, p)
	}
}
