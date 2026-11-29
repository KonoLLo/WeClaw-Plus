package agent

import (
	"strings"
	"testing"
)

func TestBuildShellSandboxArgsMountsOnlyIntendedPaths(t *testing.T) {
	args := buildShellSandboxArgs(
		"/home/vibework/account-1/projects/p1",
		"/home/weclaw1",
		"weclaw1",
		[]string{"/usr", "/lib", "/etc"},
		"echo hi",
	)
	joined := strings.Join(args, "\x00")

	for _, want := range []string{
		"--ro-bind\x00/usr\x00/usr",
		"--ro-bind\x00/etc\x00/etc",
		"--bind\x00/home/vibework/account-1/projects/p1\x00/home/vibework/account-1/projects/p1",
		"--bind\x00/home/weclaw1\x00/home/weclaw1",
		"--chdir\x00/home/vibework/account-1/projects/p1",
		"--clearenv",
		"--setenv\x00HOME\x00/home/weclaw1",
		"--setenv\x00USER\x00weclaw1",
		"--unshare-all",
		"--share-net",
		"--die-with-parent",
		"--\x00/bin/sh\x00-c\x00echo hi",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("sandbox args missing %q\nargs: %v", want, args)
		}
	}

	for _, forbidden := range []string{"--ro-bind\x00/root", "--bind\x00/\x00/", "--ro-bind\x00/var"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("sandbox leaks %q\nargs: %v", forbidden, args)
		}
	}
	for i := 0; i+2 < len(args); i++ {
		if (args[i] == "--bind" || args[i] == "--ro-bind") && (args[i+1] == "/" || args[i+2] == "/") {
			t.Fatalf("sandbox must not bind root: %v", args[i:i+3])
		}
	}
}

func TestBuildShellSandboxArgsSkipsHomeInsideWorkDir(t *testing.T) {
	args := buildShellSandboxArgs("/work/project", "/work/project", "weclaw1", nil, "ls")
	joined := strings.Join(args, "\x00")
	if strings.Count(joined, "--bind\x00/work/project\x00/work/project") != 1 {
		t.Fatalf("home inside work dir should not be bound twice: %v", args)
	}
	if strings.Contains(joined, "--setenv\x00HOME\x00/work/project") == false {
		t.Fatalf("HOME should still point at the work dir: %v", args)
	}
}

func TestNormalizeSandboxMode(t *testing.T) {
	cases := map[string]string{
		"":         sandboxAuto,
		"auto":     sandboxAuto,
		" ATO ":    sandboxAuto,
		"required": sandboxRequired,
		"off":      sandboxOff,
		"disabled": sandboxOff,
		"junk":     sandboxAuto,
	}
	for input, want := range cases {
		if got := normalizeSandboxMode(input); got != want {
			t.Fatalf("normalizeSandboxMode(%q)=%q want %q", input, got, want)
		}
	}
}

func TestServerShellSandboxModeDefaultsOff(t *testing.T) {
	if got := (&ServerShell{}).sandboxMode(); got != sandboxOff {
		t.Fatalf("empty mode should be off for chat shells, got %q", got)
	}
	if got := (&ServerShell{SandboxMode: "auto"}).sandboxMode(); got != sandboxAuto {
		t.Fatalf("auto mode not honored: %q", got)
	}
}
