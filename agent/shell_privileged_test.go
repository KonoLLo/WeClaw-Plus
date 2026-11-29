package agent

import (
	"context"
	"strings"
	"testing"
)

func TestSplitShellWordsRejectsShellExpansion(t *testing.T) {
	for _, command := range []string{
		"docker ps; id",
		"docker ps | sh",
		"docker ps $(id)",
		"docker ps `id`",
		"docker ps > /tmp/out",
		"docker ps\nid",
	} {
		if _, err := splitShellWords(command); err == nil {
			t.Fatalf("splitShellWords(%q) should reject shell syntax", command)
		}
	}
}

func TestParsePrivilegedShellCommand(t *testing.T) {
	got, ok, err := parsePrivilegedShellCommand(`/usr/bin/systemctl restart "qzsz-server.service"`)
	if err != nil || !ok {
		t.Fatalf("parse = %+v ok=%v err=%v", got, ok, err)
	}
	if got.Name != "systemctl" || len(got.Args) != 2 || got.Args[0] != "restart" || got.Args[1] != "qzsz-server.service" {
		t.Fatalf("unexpected parsed command: %+v", got)
	}

	got, ok, err = parsePrivilegedShellCommand(`docker container restart api`)
	if err != nil || !ok || got.Name != "docker" || len(got.Args) != 3 {
		t.Fatalf("docker parse = %+v ok=%v err=%v", got, ok, err)
	}

	if _, ok, err = parsePrivilegedShellCommand("echo hello"); err != nil || ok {
		t.Fatalf("ordinary command should not be privileged: ok=%v err=%v", ok, err)
	}
}

func TestParsePrivilegedShellCommandRejectsRootShells(t *testing.T) {
	for _, command := range []string{
		"docker --host tcp://127.0.0.1:2375 run --rm alpine sh",
		"docker --context evil container exec api sh",
		"systemctl --no-pager edit weclaw",
		"systemctl --root /tmp edit weclaw",
		"docker container exec api sh",
		"docker run --rm alpine sh",
		"docker build /root",
		"docker compose up",
		"docker service create --name evil nginx",
		"docker buildx build .",
		"docker create -v /:/host alpine",
		"docker container cp api:/etc/passwd /tmp/passwd",
		"docker save -o /tmp/image.tar alpine",
		"docker image load -i /tmp/image.tar",
		"docker export -o /tmp/rootfs.tar api",
		"docker import /tmp/rootfs.tar",
		"systemctl edit weclaw",
		"systemctl link /tmp/evil.service",
		"systemctl restart /tmp/evil.service",
	} {
		if _, ok, err := parsePrivilegedShellCommand(command); err == nil || !ok {
			t.Fatalf("parsePrivilegedShellCommand(%q) = ok=%v err=%v, want rejection", command, ok, err)
		}
	}
}

func TestOrdinaryAccountCannotRunPrivilegedCommands(t *testing.T) {
	shell := NewServerShell(1, 1, "weclaw-test")
	if _, err := shell.RunElevated(context.Background(), "systemctl restart weclaw"); err == nil {
		t.Fatal("ordinary account must not run elevated commands")
	}
	if _, err := shell.RunFor(context.Background(), "u1", "docker ps"); err == nil {
		t.Fatal("ordinary account must not enter the privileged docker branch")
	}
}

func TestServerShellPrivilegeCheckerIsDynamic(t *testing.T) {
	shell := NewServerShell(1, 1, "weclaw-test")
	allowed := true
	shell.PrivilegeChecker = func() bool { return allowed }
	if !shell.canRunPrivileged() {
		t.Fatal("checker should allow privileged commands")
	}
	allowed = false
	if shell.canRunPrivileged() {
		t.Fatal("checker should revoke privileged commands without rebuilding the agent")
	}
}

func TestCleanShellEnvExcludesSecrets(t *testing.T) {
	t.Setenv("WECLAW_TEST_API_KEY", "super-secret")
	t.Setenv("WECLAW_GITHUB_TOKEN", "github-secret")
	env := strings.Join(cleanShellEnv("/tmp/weclaw-shell", "weclaw-shell"), "\n")
	if strings.Contains(env, "super-secret") || strings.Contains(env, "github-secret") {
		t.Fatalf("clean shell environment leaked secrets: %s", env)
	}
	if !strings.Contains(env, "HOME=/tmp/weclaw-shell") || !strings.Contains(env, "PATH=") {
		t.Fatalf("clean shell environment is missing required values: %s", env)
	}
}
