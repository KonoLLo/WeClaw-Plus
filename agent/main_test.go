package agent

// 批 8 补件三：把整个 agent 包的 prompt-dump 落盘目录**强制隔离**到临时目录。
//
// 背景（队长 18:4x 实测）：`~/.weclaw/prompt-dump/prompt-dump.jsonl` 被测试写进真实 home
// ——160 行 / 426049 B / mtime 18:31:48。根因是 `promptDumpEnabled()` **默认开**
// （符号 promptDumpEnabled，agent/prompt_dump.go，当时 :13-22），而本包 13 个测试文件里只有 2 个
// （outbound_constraints_test.go、prompt_dump_test.go）设了 `WECLAW_PROMPT_DUMP_DIR`；
// 其余 11 个只要建 HTTPAgent 并调 PromptAssembler.Build / Chat 就会写真实目录。
//
// 为什么用 TestMain 而不是逐个测试加 t.Setenv：
//   - 逐个加要改 11 个文件、几十个测试函数，且**下一批新增的测试会再漏**；
//   - TestMain 是包级一次性兜底，新测试自动受保护；
//   - 已经自己设了 t.Setenv 的测试不受影响（t.Setenv 在用例内覆盖）。
//
// ⚠ 本文件只做环境隔离，**不改任何断言、不改任何生产行为**。
// ⚠ 显式关掉也是合法选项，但那样「dump 默认开」这条生产语义就测不到了；
//   这里选隔离目录，保留默认开的语义。

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "weclaw-prompt-dump-test")
	if err != nil {
		// 拿不到临时目录就显式关掉，绝不让测试写进真实 home。
		_ = os.Setenv("WECLAW_PROMPT_DUMP", "false")
	} else {
		_ = os.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
		defer os.RemoveAll(dir)
	}
	os.Exit(m.Run())
}
