package agent

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func init() {
	// The helper runs as the CLI child, so accept the flags chatClaude passes
	// before the test harness parses its own arguments.
	flag.String("p", "", "")
	flag.String("output-format", "", "")
	flag.Bool("verbose", false, "")
	flag.String("resume", "", "")
}

func TestCLIAgentHelperProcess(t *testing.T) {
	scenario := os.Getenv("WECLAW_CLI_HELPER_SCENARIO")
	if scenario == "" {
		return
	}

	if err := os.WriteFile(os.Getenv("WECLAW_CLI_HELPER_PID_FILE"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(2)
	}

	switch scenario {
	case "is-error":
		fmt.Println(`{"type":"assistant","session_id":"discarded-session","message":{"content":[{"type":"text","text":"partial"}]}}`)
		fmt.Println(`{"type":"result","result":"failed","is_error":true}`)
		select {}
	case "scanner-error":
		fmt.Println(strings.Repeat("x", cliScannerMaxLineBytes+1))
		select {}
	case "success":
		argsFile, err := os.OpenFile(os.Getenv("WECLAW_CLI_HELPER_ARGS_FILE"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			os.Exit(2)
		}
		if err := json.NewEncoder(argsFile).Encode(os.Args[1:]); err != nil {
			_ = argsFile.Close()
			os.Exit(2)
		}
		_ = argsFile.Close()
		fmt.Println(`{"type":"assistant","session_id":"session-123","message":{"content":[{"type":"text","text":"hello "}]}}`)
		fmt.Println(`{"type":"assistant","message":{"content":[{"type":"text","text":"world"}]}}`)
		fmt.Println(`{"type":"result","result":""}`)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func TestCLIAgentIsErrorKillsAndReapsProcess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	pidFile := filepath.Join(home, "helper.pid")

	a := NewCLIAgent(newCLIAgentHelperConfig("is-error", pidFile, ""))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result, err := a.Chat(ctx, "conversation", "test")
	if err == nil || !strings.Contains(err.Error(), "返回错误：failed") {
		t.Fatalf("expected CLI result error, got result %q, err %v", result, err)
	}
	assertCLIAgentHelperProcessExited(t, pidFile)

	if _, err := os.Stat(a.sessionsPath); !os.IsNotExist(err) {
		t.Fatalf("failed invocation must not persist a session, stat err = %v", err)
	}
}

func TestCLIAgentScannerErrorKillsAndReapsProcess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	pidFile := filepath.Join(home, "helper.pid")

	a := NewCLIAgent(newCLIAgentHelperConfig("scanner-error", pidFile, ""))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result, err := a.Chat(ctx, "conversation", "test")
	if err == nil || !strings.Contains(err.Error(), "输出失败") || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("expected scanner error, got result %q, err %v", result, err)
	}
	assertCLIAgentHelperProcessExited(t, pidFile)
}

func TestCLIAgentPreservesStreamingResultAndSessionResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	pidFile := filepath.Join(home, "helper.pid")
	argsFile := filepath.Join(home, "args.jsonl")
	cfg := newCLIAgentHelperConfig("success", pidFile, argsFile)

	a := NewCLIAgent(cfg)
	result, err := a.Chat(context.Background(), "conversation", "first")
	if err != nil {
		t.Fatalf("first Chat: %v", err)
	}
	if result != "hello world" {
		t.Fatalf("expected assistant text fallback, got %q", result)
	}

	// Recreate the agent to verify the session was persisted and loaded.
	a = NewCLIAgent(cfg)
	result, err = a.Chat(context.Background(), "conversation", "second")
	if err != nil {
		t.Fatalf("second Chat: %v", err)
	}
	if result != "hello world" {
		t.Fatalf("expected assistant text fallback on resume, got %q", result)
	}

	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read helper args: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected two helper invocations, got %d: %s", len(lines), data)
	}
	var firstArgs, secondArgs []string
	if err := json.Unmarshal([]byte(lines[0]), &firstArgs); err != nil {
		t.Fatalf("decode first args: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &secondArgs); err != nil {
		t.Fatalf("decode second args: %v", err)
	}
	if hasCLIArg(firstArgs, "--resume") {
		t.Fatalf("first invocation unexpectedly resumed a session: %v", firstArgs)
	}
	if !hasCLIArgValue(secondArgs, "--resume", "session-123") {
		t.Fatalf("second invocation did not resume saved session: %v", secondArgs)
	}
}

func newCLIAgentHelperConfig(scenario, pidFile, argsFile string) CLIAgentConfig {
	executable, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return CLIAgentConfig{
		Name:    "claude",
		Command: executable,
		Args:    []string{"-test.run=^TestCLIAgentHelperProcess$"},
		Env: map[string]string{
			"WECLAW_CLI_HELPER_SCENARIO":  scenario,
			"WECLAW_CLI_HELPER_PID_FILE":  pidFile,
			"WECLAW_CLI_HELPER_ARGS_FILE": argsFile,
		},
	}
}

func hasCLIArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func hasCLIArgValue(args []string, name, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name && args[i+1] == value {
			return true
		}
	}
	return false
}

func assertCLIAgentHelperProcessExited(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read helper pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse helper pid: %v", err)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		// On Windows, FindProcess fails when the process no longer exists.
		return
	}
	defer process.Release()
	if err := process.Kill(); err == nil {
		// Kill also succeeds for an unreaped zombie on Unix, so collect it
		// before reporting the failure to avoid leaking the helper process.
		_, _ = process.Wait()
		t.Errorf("CLI helper process %d was still running or unreaped", pid)
	}
}
