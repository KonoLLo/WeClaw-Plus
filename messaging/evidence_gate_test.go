package messaging

import "testing"

func TestIsRecallQuery(t *testing.T) {
	yes := []string{
		"上次我们去吃的那家店叫什么",
		"那天你说的那个电影是啥",
		"你还记得我提过想学吉他吗",
		"之前你推荐的那本书",
		"去年生日我说过想要什么来着",
		"有一回我们聊到的那个网站",
		"我上次说的那家冰淇淋店在哪",
		"咱们约好的那个时间还记得吗",
		"你之前告诉过我怎么配置吗",
	}
	for _, text := range yes {
		if !isRecallQuery(text) {
			t.Fatalf("should be recall query: %q", text)
		}
	}
	no := []string{
		"今天吃什么",
		"下次去杭州玩",
		"明天帮我写个脚本",
		"刚才说的那个我没听清",
		"以前我不这样",
		"帮我写个 Python 脚本",
		"/archive",
		"晚安",
		"现在几点了",
	}
	for _, text := range no {
		if isRecallQuery(text) {
			t.Fatalf("should NOT be recall query: %q", text)
		}
	}
}

func TestHasConcreteDetail(t *testing.T) {
	yes := []string{
		"你那天说的是“草莓味”的",
		"上周三我们去过南山路那家店",
		"12月3日你提过要去杭州",
		"那杯冰淇淋花了30块",
		"当时是晚上10点",
	}
	for _, text := range yes {
		if !hasConcreteDetail(text) {
			t.Fatalf("should contain concrete detail: %q", text)
		}
	}
	no := []string{
		"我记得还不错",
		"好像是吧",
		"这个我不确定",
		"嗯嗯",
	}
	for _, text := range no {
		if hasConcreteDetail(text) {
			t.Fatalf("should NOT contain concrete detail: %q", text)
		}
	}
}
