//go:build !linux

package agent

import (
	"fmt"
	"os/exec"
)

func sandboxSupported() bool { return false }

func applyShellSandbox(cmd *exec.Cmd, command string) error {
	return fmt.Errorf("当前平台不支持 Vibe 沙箱（仅 Linux 提供 bubblewrap）")
}
