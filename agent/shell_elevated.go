package agent

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var elevatedPackageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9+_.:-]*$`)

func parseElevatedCommand(command string) (string, []string, error) {
	fields := strings.Fields(command)
	if len(fields) < 2 {
		return "", nil, fmt.Errorf("elevated 命令缺少子命令")
	}
	name := fields[0]
	if name == "apt" || name == "apt-get" {
		action := fields[1]
		switch action {
		case "update", "upgrade", "install", "remove", "purge", "autoremove", "clean":
		default:
			return "", nil, fmt.Errorf("apt 操作不允许：%s", action)
		}
		for _, arg := range fields[2:] {
			if arg == "-y" {
				continue
			}
			if strings.HasPrefix(arg, "-") || !elevatedPackageName.MatchString(arg) {
				return "", nil, fmt.Errorf("apt 参数不安全：%s", arg)
			}
		}
		return name, fields[1:], nil
	}
	if name == "systemctl" || name == "docker" {
		parsed, ok, err := parsePrivilegedShellCommand(command)
		if err != nil {
			return "", nil, err
		}
		if !ok {
			return "", nil, fmt.Errorf("不支持 elevated 命令")
		}
		return parsed.Name, parsed.Args, nil
	}
	return "", nil, fmt.Errorf("不支持 elevated 命令：%s", name)
}

func (s *ServerShell) RunElevated(ctx context.Context, command string) (string, error) {
	if s == nil || !s.canRunPrivileged() {
		return "", fmt.Errorf("当前账号无权申请高权限运维命令")
	}
	command = strings.TrimSpace(command)
	if command == "" {
		return "", fmt.Errorf("命令为空")
	}
	for _, re := range blockedShellPatterns {
		if re.MatchString(command) {
			return "", fmt.Errorf("命令被安全策略拦截（可能损坏系统）：%s", command)
		}
	}
	if protectedShellCommand(command) {
		return "", fmt.Errorf("命令被安全策略拦截（受保护目标）：%s", command)
	}
	if sensitiveShellCommand(command) {
		return "", fmt.Errorf("命令被安全策略拦截（机器人凭据目录禁止访问）：%s", command)
	}
	name, args, err := parseElevatedCommand(command)
	if err != nil {
		return "", err
	}
	if (name == "apt" || name == "apt-get") && protectedShellServices.MatchString(command) {
		return "", fmt.Errorf("命令被安全策略拦截（受保护服务）：%s", command)
	}

	runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Env = privilegedShellEnv()
	configureShellProcessGroup(cmd)
	cmd.WaitDelay = 3 * time.Second
	out := &shellOutputBuffer{limit: s.MaxOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	runErr := cmd.Run()
	return s.finishExecution(runCtx, out, runErr)
}
