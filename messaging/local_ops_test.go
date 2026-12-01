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
	if _, ok := detectSearchRequest("帮我查一下今天的天气"); ok {
		t.Fatal("natural wording must no longer trigger search; use /搜")
	}
	if _, ok := detectSearchRequest("/search 服务器健康状况"); !ok {
		t.Fatal("explicit /search must always search")
	}
	if _, ok := detectSearchRequest("/搜 服务器状态"); !ok {
		t.Fatal("explicit /搜 must always search")
	}
}

func TestIsLocalOpsStatusQuery(t *testing.T) {
	yes := []string{
		"小鱼，帮我看看服务器状态~",
		"小鱼再帮我查一下服务器的网络状况",
		"磁盘满了吗",
		"内存还剩多少",
		"看看 docker 容器",
	}
	for _, text := range yes {
		if !isLocalOpsStatusQuery(text) {
			t.Fatalf("should force host check: %q", text)
		}
	}
	no := []string{
		"推荐一台便宜服务器",
		"服务器多少钱一个月",
		"怎么写日志文件",
		"学习一下 systemctl 原理",
		"帮我看看这个方案",
	}
	for _, text := range no {
		if isLocalOpsStatusQuery(text) {
			t.Fatalf("must not force host check: %q", text)
		}
	}
}
