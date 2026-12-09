package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProcessMatchesExecutableRejectsWrongPath(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !processMatchesExecutable(os.Getpid(), exe) {
		t.Fatal("current process executable path should match")
	}
	wrong := filepath.Join(filepath.Dir(exe), "not-weclaw-test-binary")
	if processMatchesExecutable(os.Getpid(), wrong) {
		t.Fatal("wrong executable path must not match")
	}
	if processMatchesExecutable(0, exe) {
		t.Fatal("invalid PID must not match")
	}
}
