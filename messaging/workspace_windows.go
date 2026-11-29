//go:build windows

package messaging

import (
	"os"
	"os/exec"
)

func chownWorkspacePath(string, string) error {
	return nil
}

func chownWorkspaceFile(*os.File, string) error {
	return nil
}

func configureWorkspaceCommand(cmd *exec.Cmd, _ string) error {
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat", "NO_COLOR=1", "TERM=dumb", "CLICOLOR=0")
	return nil
}
