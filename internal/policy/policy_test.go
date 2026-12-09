package policy

import "testing"

func boolPtr(v bool) *bool { return &v }

func TestResolveThreeStates(t *testing.T) {
	cases := []struct {
		name     string
		account  *bool
		identity bool
		want     bool
	}{
		{"未设置走身份默认-开", nil, true, true},
		{"未设置走身份默认-关", nil, false, false},
		{"账号显式开覆盖身份关", boolPtr(true), false, true},
		{"账号显式关覆盖身份开", boolPtr(false), true, false},
	}
	for _, c := range cases {
		if got := Resolve(c.account, c.identity); got != c.want {
			t.Fatalf("%s: Resolve=%v want %v", c.name, got, c.want)
		}
	}
}

func TestIdentityDefaultIsAdminOnly(t *testing.T) {
	if !IdentityDefault(true) {
		t.Fatal("admin identity default must be on")
	}
	if IdentityDefault(false) {
		t.Fatal("non-admin identity default must be companion_only (off)")
	}
}
