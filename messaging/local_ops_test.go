package messaging

import "testing"

func TestIsLocalOpsQuery(t *testing.T) {
	yes := []string{
		"帮我查一下服务器当前健康状况",
		"看看服务器内存占用",
		"磁盘是不是满了",
		"本机负载怎么样",
		"systemctl status weclaw 正常吗",
		"docker ps 看看容器",
		"端口占用查一下",
		"服务器最近日志有没有报错",
	}
	for _, text := range yes {
		if !isLocalOpsQuery(text) {
			t.Fatalf("should be local ops: %q", text)
		}
	}
	no := []string{
		"查一下今天的天气",
		"搜一下 茅台股价",
		"如何学习 Go 语言",
		"推荐几本书",
		"帮我写个 Python 脚本",
	}
	for _, text := range no {
		if isLocalOpsQuery(text) {
			t.Fatalf("should not be local ops: %q", text)
		}
	}
}

func TestDetectSearchRequestSkipsLocalOps(t *testing.T) {
	if q, ok := detectSearchRequest("帮我查一下服务器当前健康状况"); ok {
		t.Fatalf("local ops question must go to the model, got query %q", q)
	}
	if _, ok := detectSearchRequest("帮我查一下今天的天气"); !ok {
		t.Fatal("weather question should still be a search")
	}
	if _, ok := detectSearchRequest("/search 服务器健康状况"); !ok {
		t.Fatal("explicit /search must always search")
	}
	if _, ok := detectSearchRequest("/搜 服务器状态"); !ok {
		t.Fatal("explicit /搜 must always search")
	}
}
