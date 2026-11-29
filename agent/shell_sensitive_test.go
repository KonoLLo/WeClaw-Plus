package agent

import (
	"os"
	"os/exec"
	"testing"
)

func TestSensitiveShellCommandCatchesWildcardVaultPaths(t *testing.T) {
	for _, command := range []string{
		"cat /root/.weclaw/account-vault.key",
		"cat /root/.we*aw/account-vault.key",
		"cat /root/.we'claw'/account-vault.key",
		`cat /root/.we"claw"/account-vault.key`,
		"cat ~/.weclaw/account-vault.key",
		"cat /proc/self/environ",
	} {
		if !sensitiveShellCommand(command) {
			t.Fatalf("sensitive command not detected: %s", command)
		}
	}
	for _, command := range []string{"ls -la", "go test ./...", "cat ./README.md"} {
		if sensitiveShellCommand(command) {
			t.Fatalf("ordinary command flagged sensitive: %s", command)
		}
	}
}

func TestNeedsShellConfirmationSeesWrappedCommands(t *testing.T) {
	dangerous := []string{
		"xargs -r rm -rf ./build",
		"xargs -n 1 rm -f",
		"ls | xargs -I {} rm {}",
		"find . -name '*.go' -execdir rm -f {} +",
		"find . -name '*.go' -exec rm {} \\;",
		"git clean -fdx",
		"git reset --hard HEAD",
		"git checkout -- .",
		"dd if=/dev/zero of=note.txt",
	}
	for _, command := range dangerous {
		if !needsShellConfirmation(command) {
			t.Fatalf("wrapped destructive command slipped past confirmation: %s", command)
		}
	}
	safe := []string{
		"find . -name '*.go' -exec ls {} +",
		"echo hi | xargs -n 1 echo",
		"git status",
		"ls -la",
	}
	for _, command := range safe {
		if needsShellConfirmation(command) {
			t.Fatalf("safe command required confirmation: %s", command)
		}
	}
}

func TestConfigureShellIdentityRejectsRootWithoutUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root")
	}
	if err := configureShellIdentity(&exec.Cmd{}, ""); err == nil {
		t.Fatal("empty shell user accepted while running as root")
	}
}
