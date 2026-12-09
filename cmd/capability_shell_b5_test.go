package main

// B5／P1-13 三层解析的行为针（不依赖 GOOS 的 shell 对象构造）。

import (
	"testing"
	"time"
)

func TestB5ShellCheckerThreeLayers(t *testing.T) {
	mgr, db, _ := newRuntimeTestManager(t)
	if _, err := db.RegisterAccount("bot-admin", "wx-admin", "Admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	user, err := db.RegisterAccount("bot-u", "wx-u", "U", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	mgr.services.cfg.ServerShell.Enabled = true
	on := true
	check := mgr.shellChecker(user.ID)

	if check() {
		t.Fatal("非管理员未设置（NULL）必须走身份默认 companion_only ⇒ false")
	}
	if err := db.SetAccountShellSwitch(user.ID, &on); err != nil {
		t.Fatal(err)
	}
	if !check() {
		t.Fatal("账号显式 on 必须放行")
	}
	off := false
	if err := db.SetAccountShellSwitch(user.ID, &off); err != nil {
		t.Fatal(err)
	}
	if check() {
		t.Fatal("账号显式 off 必须拒绝")
	}
	if !mgr.shellChecker(legacyDefaultAccountID)() {
		t.Fatal("管理员（账号 1）身份默认必须放行")
	}
	mgr.services.cfg.ServerShell.Enabled = false
	if mgr.shellChecker(legacyDefaultAccountID)() {
		t.Fatal("全局未装（ServerShell.Enabled=false）时任何人都不许放行")
	}
}
