package main

// B5／P1-13 能力解析的行为针（不依赖 GOOS 的 shell 对象构造）。
//
// ⚠ 12-09 口径变更（B4／P1-59）：原"三层"里的最上层 `config.server_shell.enabled` 全局 AND
// 已删除——那个值在启动期由 migrateEnabledSwitches 物化进账号三态列，运行时再读一次就是
// 同一事实的第二处权威。本文件末两段因此从"全局关＝全员拒"改成"config 不再参与判定"。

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
	// ↓ B4／P1-59 改写的最后一段：原来这里断言"全局未装 ⇒ 任何人都不许放行"。
	// 该 AND 层已删，config 顶层 enabled 自此只作 migrateEnabledSwitches 的迁移输入，
	// 所以库里显式 on 的账号必须仍然放行、显式 off 的必须仍然拒绝。
	// 摘线形状＝把 `if !services.cfg.ServerShell.Enabled { return false }` 加回
	// accountShellChecker ⇒ 本段第一根断言红。
	if err := db.SetAccountShellSwitch(user.ID, &on); err != nil {
		t.Fatal(err)
	}
	mgr.services.cfg.ServerShell.Enabled = false
	if !mgr.shellChecker(user.ID)() {
		t.Fatal("库里已显式 on 的账号被 config 顶层 enabled 压住＝全局 AND 层没退场")
	}
	if !mgr.shellChecker(legacyDefaultAccountID)() {
		t.Fatal("管理员的身份默认也不许再受 config 顶层 enabled 影响")
	}
	if err := db.SetAccountShellSwitch(user.ID, &off); err != nil {
		t.Fatal(err)
	}
	if mgr.shellChecker(user.ID)() {
		t.Fatal("库里显式 off 却放行＝账号三态不再是唯一权威")
	}
}
