// Package datadomain defines value semantics for data ownership during M2.
// It intentionally does not authenticate a user, grant access, select a mode,
// route a message, access storage or launch a task. A caller must separately
// establish trusted account binding and user authorization before using data.
// The current runtime and persisted identifiers remain unchanged by this package.
package datadomain

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Domain is an explicit classification of data, not an authorization or a
// provider selection. Legacy is an inventory classification, not an active
// product mode; it must never automatically become Companion or Work.
type Domain string

const (
	Companion Domain = "companion"
	Work      Domain = "work"
	Legacy    Domain = "legacy"
)

var (
	ErrInvalidOwner   = errors.New("invalid data owner")
	ErrInvalidDomain  = errors.New("invalid data domain")
	ErrInvalidScope   = errors.New("invalid data scope")
	ErrInvalidSession = errors.New("invalid session identifier")
)

// Owner identifies a bound account and an opaque, raw transport user ID.
// It is not evidence that the account binding has been authenticated.
type Owner struct {
	accountID int64
	userID    string
}

// NewOwner validates the shape of trusted identity metadata. It deliberately
// does not resolve the account or check a registry. Already scoped strings are
// not accepted as raw transport IDs. Opaque values are not normalized.
func NewOwner(accountID int64, rawUserID string) (Owner, error) {
	if accountID <= 0 || !validOpaqueID(rawUserID) || strings.HasPrefix(rawUserID, "account:") {
		return Owner{}, ErrInvalidOwner
	}
	return Owner{accountID: accountID, userID: rawUserID}, nil
}

func (o Owner) AccountID() int64 { return o.accountID }
func (o Owner) UserID() string   { return o.userID }

func (o Owner) valid() bool {
	return o.accountID > 0 && validOpaqueID(o.userID) && !strings.HasPrefix(o.userID, "account:")
}

// Scope identifies the owner and classification of a piece of data.
type Scope struct {
	owner  Owner
	domain Domain
}

// NewScope never guesses a domain. Legacy must be deliberately supplied by
// the caller when identifying a known historical record without classification.
func NewScope(owner Owner, domain Domain) (Scope, error) {
	if !owner.valid() {
		return Scope{}, ErrInvalidOwner
	}
	if !validDomain(domain) {
		return Scope{}, ErrInvalidDomain
	}
	return Scope{owner: owner, domain: domain}, nil
}

func (s Scope) Owner() Owner   { return s.owner }
func (s Scope) Domain() Domain { return s.domain }

// IsActiveDomain describes classification only; it is not a permission check.
func (s Scope) IsActiveDomain() bool {
	return s.valid() && (s.domain == Companion || s.domain == Work)
}

func (s Scope) valid() bool {
	return s.owner.valid() && validDomain(s.domain)
}

// SameDataScope compares only valid ownership metadata. A match never grants
// access: account binding and user permissions must still be checked separately.
// Two invalid zero values are not considered the same scope.
func (s Scope) SameDataScope(other Scope) bool {
	return s.valid() && other.valid() && s == other
}

// Session adds an opaque session identifier to an explicitly classified scope.
// It does not create a session or establish that the ID exists in storage.
type Session struct {
	scope Scope
	id    string
}

func NewSession(scope Scope, id string) (Session, error) {
	if !scope.valid() {
		return Session{}, ErrInvalidScope
	}
	if !validOpaqueID(id) {
		return Session{}, ErrInvalidSession
	}
	return Session{scope: scope, id: id}, nil
}

func (s Session) Scope() Scope { return s.scope }
func (s Session) ID() string   { return s.id }

// SameSession compares validated metadata, not authorization or existence.
func (s Session) SameSession(other Session) bool {
	return validOpaqueID(s.id) && validOpaqueID(other.id) &&
		s.scope.SameDataScope(other.scope) && s.id == other.id
}

func validDomain(d Domain) bool {
	switch d {
	case Companion, Work, Legacy:
		return true
	default:
		return false
	}
}

// Reject blank or invalid text, without altering opaque identifiers. These
// identifiers are data only and are not filesystem paths or serialized keys.
func validOpaqueID(id string) bool {
	if strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
