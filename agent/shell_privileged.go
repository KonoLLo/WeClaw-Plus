package agent

import (
	"fmt"
	"path"
	"strings"
)

type privilegedShellCommand struct {
	Name string
	Args []string
}

func skipGlobalOptions(tokens []string, valueOptions map[string]bool) (int, error) {
	index := 1
	for index < len(tokens) {
		token := tokens[index]
		if token == "--" {
			index++
			break
		}
		if !strings.HasPrefix(token, "-") {
			break
		}
		name := token
		if before, _, ok := strings.Cut(token, "="); ok {
			name = before
			index++
			continue
		}
		if valueOptions[name] {
			if index+1 >= len(tokens) {
				return 0, fmt.Errorf("全局选项 %s 缺少参数", token)
			}
			index += 2
			continue
		}
		index++
	}
	if index >= len(tokens) {
		return 0, fmt.Errorf("命令缺少子命令")
	}
	return index, nil
}

func parsePrivilegedShellCommand(command string) (privilegedShellCommand, bool, error) {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return privilegedShellCommand{}, false, nil
	}
	name := path.Base(strings.ReplaceAll(fields[0], "\\", "/"))
	if name != "systemctl" && name != "docker" {
		return privilegedShellCommand{}, false, nil
	}
	tokens, err := splitShellWords(command)
	if err != nil {
		return privilegedShellCommand{}, true, err
	}
	var actionIndex int
	if name == "systemctl" {
		actionIndex, err = skipGlobalOptions(tokens, map[string]bool{
			"-p": true, "--property": true, "--value": true, "--state": true,
			"--type": true, "--signal": true, "--kill-who": true, "--job-mode": true,
			"--root": true, "--image": true, "--unit": true,
		})
	} else {
		actionIndex, err = skipGlobalOptions(tokens, map[string]bool{
			"--config": true, "--context": true, "--host": true, "-H": true,
			"--log-level": true, "-l": true, "--tlscacert": true, "--tlscert": true,
			"--tlskey": true,
		})
	}
	if err != nil {
		return privilegedShellCommand{}, true, err
	}
	action := tokens[actionIndex]
	if name == "systemctl" {
		if action == "edit" || action == "link" {
			return privilegedShellCommand{}, true, fmt.Errorf("systemctl %s 可能加载任意单元文件，server_shell 不允许执行", action)
		}
		switch action {
		case "start", "stop", "restart", "try-restart", "reload", "enable", "disable", "mask", "unmask", "kill", "set-property":
			for _, arg := range tokens[actionIndex+1:] {
				if strings.ContainsAny(arg, `/\\`) {
					return privilegedShellCommand{}, true, fmt.Errorf("systemctl %s 不接受路径参数", action)
				}
			}
		}
	}
	if name == "docker" {
		if action == "container" || action == "image" || action == "network" || action == "volume" {
			if actionIndex+1 >= len(tokens) {
				return privilegedShellCommand{}, true, fmt.Errorf("docker %s 缺少子命令", action)
			}
			actionIndex++
			action = tokens[actionIndex]
		}
		switch action {
		case "exec", "run", "build", "buildx", "compose", "stack", "swarm", "service", "plugin":
			return privilegedShellCommand{}, true, fmt.Errorf("docker %s 可能形成 root shell 或执行任意代码，server_shell 不允许执行", action)
		case "create", "cp", "save", "load", "import", "export":
			return privilegedShellCommand{}, true, fmt.Errorf("docker %s 可读写宿主机文件，server_shell 不允许执行", action)
		}
	}
	return privilegedShellCommand{Name: name, Args: tokens[1:]}, true, nil
}

func splitShellWords(command string) ([]string, error) {
	var tokens []string
	var current strings.Builder
	var quote byte
	escaped := false
	flush := func() {
		if current.Len() > 0 {
			tokens = append(tokens, current.String())
			current.Reset()
		}
	}
	for i := 0; i < len(command); i++ {
		ch := command[i]
		if escaped {
			current.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			next := byte(0)
			if i+1 < len(command) {
				next = command[i+1]
			}
			if next == 0 || next == ' ' || next == '\t' || next == '"' || next == '\'' || next == '\\' {
				escaped = true
				continue
			}
		}
		if ch == '$' || ch == '`' || ch == '\n' || ch == '\r' || ch == 0 {
			return nil, fmt.Errorf("server_shell 不允许变量替换、命令替换或换行")
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				current.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case ' ', '\t':
			flush()
		case ';', '|', '&', '<', '>', '(', ')':
			return nil, fmt.Errorf("server_shell 不允许管道、重定向或命令串联")
		default:
			current.WriteByte(ch)
		}
	}
	if escaped {
		return nil, fmt.Errorf("server_shell 命令以孤立的反斜杠结尾")
	}
	if quote != 0 {
		return nil, fmt.Errorf("server_shell 命令引号不完整")
	}
	flush()
	return tokens, nil
}
