package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ------------------------------------------------------------- B2 针（store）--
//
// B2 需要"一次只写一列三态"的写入口：整份 SetAccountFeatures 会把没被点名的能力
// 的 NULL 一起物化（P2-9 的原坑）。这几根针钉住单列语义与白名单。

func newFeatureSwitchDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSetAccountFeatureSwitchWritesOnlyOneColumn(t *testing.T) {
	db := newFeatureSwitchDB(t)
	admin, err := db.RegisterAccount("bot-1", "wx-1", "Owner", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if err := db.SetAccountFeatureSwitch(admin.ID, "vibe", &off); err != nil {
		t.Fatal(err)
	}
	s, err := db.GetAccountSettings(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.VibeOverride == nil || *s.VibeOverride != false {
		t.Fatalf("vibe_override=%v，期望显式 false", s.VibeOverride)
	}
	if s.VibeEnabled {
		t.Fatal("显式关掉的项目能力仍判为开")
	}
	// 其余三列必须还是 NULL（管理员身份默认：生图/生视频/服务器命令开）。
	if s.ImageOverride != nil || s.VideoOverride != nil || s.ShellOverride != nil {
		t.Fatalf("其它列被连带物化：image=%v video=%v shell=%v", s.ImageOverride, s.VideoOverride, s.ShellOverride)
	}
	if !s.ImageEnabled || !s.VideoEnabled || !s.ShellEnabled {
		t.Fatalf("身份默认被破坏：%v %v %v", s.ImageEnabled, s.VideoEnabled, s.ShellEnabled)
	}
}

// 白名单必须真的挡住任意列名（列名要拼进 SQL）。
func TestSetAccountFeatureSwitchRejectsUnknownFeature(t *testing.T) {
	db := newFeatureSwitchDB(t)
	acc, err := db.RegisterAccount("bot-1", "wx-1", "Owner", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	on := true
	err = db.SetAccountFeatureSwitch(acc.ID, "office", &on)
	if err == nil {
		t.Fatal("office 没有三态列，必须被拒")
	}
	if !strings.HasPrefix(err.Error(), "未知的能力开关：office") {
		t.Fatalf("错误文案漂移：%v", err)
	}
	if _, err := db.GetAccountSettings(acc.ID); err != nil {
		t.Fatal(err)
	}
}

// nil＝回到身份默认（与 SetAccountShellSwitch 同语义，wrapper 不能改变它）。
func TestSetAccountFeatureSwitchNilReturnsToIdentityDefault(t *testing.T) {
	db := newFeatureSwitchDB(t)
	if _, err := db.RegisterAccount("bot-1", "wx-1", "Owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	// 第一个账号自动是管理员，这里用第二个（非管理员）来验身份默认＝关。
	user, err := db.RegisterAccount("bot-2", "wx-2", "Two", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if user.IsAdmin {
		t.Fatal("夹具前提不成立：第二个账号应是普通用户")
	}
	on := true
	if err := db.SetAccountFeatureSwitch(user.ID, "shell", &on); err != nil {
		t.Fatal(err)
	}
	s, err := db.GetAccountSettings(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.ShellOverride == nil || !*s.ShellOverride || !s.ShellEnabled {
		t.Fatalf("显式 shell=1 未生效：%v %v", s.ShellOverride, s.ShellEnabled)
	}
	if err := db.SetAccountShellSwitch(user.ID, nil); err != nil {
		t.Fatal(err)
	}
	s, err = db.GetAccountSettings(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.ShellOverride != nil {
		t.Fatalf("nil 没把列打回 NULL：%v", s.ShellOverride)
	}
	if s.ShellEnabled {
		t.Fatal("普通用户回到身份默认后仍判为开（应为关）")
	}
}
