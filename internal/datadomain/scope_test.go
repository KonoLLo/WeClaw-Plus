package datadomain_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/datadomain"
)

func owner(t *testing.T, id int64, raw string) datadomain.Owner {
	t.Helper()
	o, err := datadomain.NewOwner(id, raw)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func scope(t *testing.T, o datadomain.Owner, d datadomain.Domain) datadomain.Scope {
	t.Helper()
	s, err := datadomain.NewScope(o, d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func session(t *testing.T, s datadomain.Scope, id string) datadomain.Session {
	t.Helper()
	key, err := datadomain.NewSession(s, id)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestScopeSeparatesAccountUserAndDomain(t *testing.T) {
	a := owner(t, 1, "fixture-user")
	b := owner(t, 2, "fixture-user")
	c := owner(t, 1, "fixture-other")
	scopes := []datadomain.Scope{
		scope(t, a, datadomain.Companion),
		scope(t, a, datadomain.Work),
		scope(t, b, datadomain.Companion),
		scope(t, c, datadomain.Companion),
		scope(t, a, datadomain.Legacy),
	}
	for i, x := range scopes {
		for j, y := range scopes {
			if got := x.SameDataScope(y); got != (i == j) {
				t.Errorf("scope matrix [%d,%d] = %v", i, j, got)
			}
		}
	}
}

func TestSessionMatrixDoesNotCollapseScopes(t *testing.T) {
	a := owner(t, 1, "fixture")
	b := owner(t, 2, "fixture")
	c := scope(t, a, datadomain.Companion)
	w := scope(t, a, datadomain.Work)
	keys := []datadomain.Session{
		session(t, c, "fixture-session"),
		session(t, c, "fixture-other"),
		session(t, w, "fixture-session"),
		session(t, scope(t, b, datadomain.Companion), "fixture-session"),
		session(t, scope(t, a, datadomain.Legacy), "fixture-session"),
	}
	for i, x := range keys {
		for j, y := range keys {
			if got := x.SameSession(y); got != (i == j) {
				t.Errorf("session matrix [%d,%d] = %v", i, j, got)
			}
		}
	}
}

func TestDomainRequiresExplicitClassification(t *testing.T) {
	o := owner(t, 1, "fixture")
	for _, d := range []datadomain.Domain{"", "unknown", "Work", " work"} {
		if _, err := datadomain.NewScope(o, d); !errors.Is(err, datadomain.ErrInvalidDomain) {
			t.Errorf("invalid domain should be rejected")
		}
	}
	for _, d := range []datadomain.Domain{datadomain.Companion, datadomain.Work, datadomain.Legacy} {
		s := scope(t, o, d)
		if s.Domain() != d {
			t.Fatalf("classification changed")
		}
		if s.IsActiveDomain() != (d != datadomain.Legacy) {
			t.Errorf("unexpected active domain classification")
		}
	}
}

func TestIdentityValidationAndZeroValues(t *testing.T) {
	for _, tc := range []struct {
		id   int64
		user string
	}{
		{0, "fixture"}, {-1, "fixture"}, {1, ""}, {1, " "},
		{1, "fixture\x00value"}, {1, "account:1/user:fixture"},
	} {
		if _, err := datadomain.NewOwner(tc.id, tc.user); !errors.Is(err, datadomain.ErrInvalidOwner) {
			t.Error("invalid owner accepted")
		}
	}
	var invalidOwner datadomain.Owner
	var invalidScope datadomain.Scope
	var invalidSession datadomain.Session
	if _, err := datadomain.NewScope(invalidOwner, datadomain.Companion); !errors.Is(err, datadomain.ErrInvalidOwner) {
		t.Error("zero owner accepted")
	}
	if _, err := datadomain.NewSession(invalidScope, "fixture"); !errors.Is(err, datadomain.ErrInvalidScope) {
		t.Error("zero scope accepted")
	}
	if invalidScope.SameDataScope(invalidScope) || invalidSession.SameSession(invalidSession) || invalidScope.IsActiveDomain() {
		t.Error("zero value treated as valid")
	}
	s := scope(t, owner(t, 1, "fixture"), datadomain.Work)
	for _, id := range []string{"", " ", "fixture\x00session"} {
		if _, err := datadomain.NewSession(s, id); !errors.Is(err, datadomain.ErrInvalidSession) {
			t.Error("invalid session accepted")
		}
	}
}

func TestOpaqueIdentifiersAreNotNormalized(t *testing.T) {
	a := owner(t, 1, "fixture/甲")
	b := owner(t, 1, "fixture/甲 ")
	c := scope(t, a, datadomain.Companion)
	d := scope(t, b, datadomain.Companion)
	if c.SameDataScope(d) || a.UserID() != "fixture/甲" || b.UserID() != "fixture/甲 " || a.AccountID() != 1 {
		t.Error("opaque owner identifiers changed or merged")
	}
	x := session(t, c, "fixture/会话")
	y := session(t, c, "fixture/会话 ")
	if x.SameSession(y) || x.ID() != "fixture/会话" || !x.Scope().SameDataScope(c) {
		t.Error("opaque session identifiers changed or merged")
	}
}

func TestValidationErrorsDoNotEchoIdentifiers(t *testing.T) {
	_, err := datadomain.NewOwner(0, "private-fixture")
	if got := fmt.Sprint(err); got != datadomain.ErrInvalidOwner.Error() {
		t.Errorf("unexpected error shape")
	}
}
