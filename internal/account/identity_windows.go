//go:build windows

package account

// EnsureAccountUser is a no-op on Windows, where server_shell降权 is not
// supported. Linux production uses identity_unix.go.
func EnsureAccountUser(int64) error { return nil }
