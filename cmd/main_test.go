package main

// 批 8 补件三：cmd 包的 prompt-dump 落盘目录隔离（与 agent/main_test.go 同形）。
//
// 背景：cmd/minimax_test.go 会建 agent 并触达 Chat 路径，而 `promptDumpEnabled()`
// 默认开 ⇒ 未设 WECLAW_PROMPT_DUMP_DIR 时会写进真实 `~/.weclaw/prompt-dump/`。
//
// ⚠ 只做环境隔离，不改任何断言、不改任何生产行为。

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "weclaw-prompt-dump-cmd-test")
	if err != nil {
		_ = os.Setenv("WECLAW_PROMPT_DUMP", "false")
	} else {
		_ = os.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
		defer os.RemoveAll(dir)
	}
	os.Exit(m.Run())
}
