//go:build archcheck_canary

// Package canary 是 archcheck 的正对照：这里的符号故意不接线，
// 扫描必须把它们全部判成死代码；抓不到 = 量具失效。
// 目录在 testdata/ 下（go build ./... 不编译），并加 build tag 双保险，
// 保证它不会进生产二进制。
package canary

type canaryHolder struct{}

// archcheckCanary 包级函数正对照。
func archcheckCanary() {}

// Canary 方法正对照（覆盖 receiver 二元组路径）。
func (canaryHolder) Canary() {}

// archcheckIfaceCanary 是"接口可达"正对照：零直接引用，但实现了
// archcheckIface ⇒ 必须被判 iface_reachable。被判 dead 说明接口索引失效。
// 签名故意带包内命名类型 archcheckIfaceResult：只有这样，跨 GOOS 类型实例
// 混用才会让 types.Implements 变 false（无参无返回值的签名跨实例仍 Identical，
// 测不出这个缺陷）。
type archcheckIfaceResult struct{ N int }

type archcheckIface interface {
	archcheckIfaceCanary() archcheckIfaceResult
}

type archcheckIfaceHolder struct{}

func (archcheckIfaceHolder) archcheckIfaceCanary() archcheckIfaceResult {
	return archcheckIfaceResult{}
}
