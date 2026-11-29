package ilink

import "testing"

func TestGetUpdatesFailedChecksBothFields(t *testing.T) {
	cases := []struct {
		ret, code int
		want      bool
	}{
		{0, 0, false},
		{-1, 0, true},
		{0, -14, true},
		{-1, -14, true},
	}
	for _, c := range cases {
		if got := getUpdatesFailed(&GetUpdatesResponse{Ret: c.ret, ErrCode: c.code}); got != c.want {
			t.Fatalf("getUpdatesFailed(ret=%d, errcode=%d) = %v, want %v", c.ret, c.code, got, c.want)
		}
	}
	if !getUpdatesFailed(nil) {
		t.Fatal("nil response must be treated as failure")
	}
}
