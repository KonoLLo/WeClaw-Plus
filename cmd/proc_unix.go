//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func notifyContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
}

func setSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func processExists(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

func signalTerminate(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}

func processMatchesExecutable(pid int, exePath string) bool {
	if pid <= 0 {
		return false
	}
	actual, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
	if err != nil {
		return false
	}
	return sameExecutablePath(strings.TrimSuffix(actual, " (deleted)"), exePath)
}

func killByName(exePath string) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() || !processMatchesExecutable(pid, exePath) {
			continue
		}
		if process, err := os.FindProcess(pid); err == nil {
			_ = signalTerminate(process)
		}
	}
}
