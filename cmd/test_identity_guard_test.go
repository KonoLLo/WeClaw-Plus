package main

import (
	"os/user"
	"testing"
)

// 该夹具需要 root 创建 /home/weclaw2 账号目录；非 root 无法 chmod 到固定 UID。
func skipIfNotRoot(t *testing.T) {
	t.Helper()
	u, err := user.Current()
	if err != nil || u.Uid != "0" {
		t.Skip("夹具需要 root 创建 /home/weclaw2 账号目录")
	}
}
