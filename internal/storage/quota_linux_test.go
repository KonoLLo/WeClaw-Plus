//go:build linux

package storage

import (
	"runtime"
	"testing"
)

func TestApplyHardQuotaUsesKilobyteLimits(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux quota test")
	}
	original := runSetQuota
	defer func() { runSetQuota = original }()
	var gotUser string
	var gotSoft, gotHard int64
	var gotMount string
	runSetQuota = func(user string, soft, hard int64, mount string) error {
		gotUser, gotSoft, gotHard, gotMount = user, soft, hard, mount
		return nil
	}
	mount := t.TempDir()
	if err := ApplyHardQuota("weclaw1", 200<<20, mount); err != nil {
		t.Fatal(err)
	}
	if gotUser != "weclaw1" || gotSoft != 184320 || gotHard != 204800 || gotMount != "/" {
		t.Fatalf("quota args user=%q soft=%d hard=%d mount=%q", gotUser, gotSoft, gotHard, gotMount)
	}
	if err := ApplyHardQuota("bad;name", 1, "/"); err == nil {
		t.Fatal("unsafe username accepted")
	}
}
