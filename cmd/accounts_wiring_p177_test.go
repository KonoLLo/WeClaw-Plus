package main

import (
	"os"
	"strings"
	"testing"
)

// 退修④ 的接线锚点：all 分支与 shell 分支必须共用 shellEquipNote 这一个字面源。
// 把任一处还原成第二串字面量＝本针红（静态针有牙，闸门②口径直接钉源码）。
func TestP177AllBranchSharesShellEquipNote(t *testing.T) {
	src, err := os.ReadFile("accounts.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	const allHead = `case "all", "全部":`
	allStart := strings.Index(body, allHead)
	if allStart < 0 {
		t.Fatal("找不到 all 分支＝命令形状被改")
	}
	end := strings.Index(body[allStart:], "default:")
	if end < 0 {
		t.Fatal("all 分支之后找不到 default 分支＝switch 形状被改")
	}
	allBlock := body[allStart : allStart+end]
	for _, want := range []string{
		`if err := db.SetAccountShellSwitch(id, &enabled); err != nil {`,
		`tail = shellEquipNote + "。"`,
		`已全部设为 %s%s\n`,
	} {
		if !strings.Contains(allBlock, want) {
			t.Fatalf("all 分支缺少 %q：\n%s", want, allBlock)
		}
	}
	if strings.Contains(allBlock, `tail = "（`) {
		t.Fatal("all 分支不得另写字面量括注＝会出现第二种写法")
	}
	if n := strings.Count(body, "const shellEquipNote = "); n != 1 {
		t.Fatalf("shellEquipNote 常量声明应恰 1 处，实际 %d", n)
	}
	if n := strings.Count(body, `tail = shellEquipNote + "。"`); n != 2 {
		t.Fatalf("引用 shellEquipNote 的分支应恰 2 处（shell＋all），实际 %d", n)
	}
}
