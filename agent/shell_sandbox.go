package agent

import (
	"strings"
)

const (
	sandboxAuto     = "auto"
	sandboxRequired = "required"
	sandboxOff      = "off"

	sandboxPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

// sandboxSystemDirs are the only host paths exposed read-only inside the Vibe
// sandbox. Everything else (other accounts, /root, /var, /run) stays hidden.
var sandboxSystemDirs = []string{"/usr", "/lib", "/lib64", "/bin", "/sbin", "/etc"}

// shellSandboxEnvKeys is the whitelist copied from the cleaned shell env.
var shellSandboxEnvKeys = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ"}

func normalizeSandboxMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case sandboxAuto, "":
		return sandboxAuto
	case sandboxRequired:
		return sandboxRequired
	case sandboxOff, "none", "disabled", "false":
		return sandboxOff
	default:
		return sandboxAuto
	}
}

// buildShellSandboxArgs assembles the bubblewrap invocation. It is pure so the
// mount layout can be asserted in tests on any platform.
func buildShellSandboxArgs(workDir, homeDir, user string, systemDirs []string, command string) []string {
	args := []string{
		"--die-with-parent",
		"--unshare-all",
		"--share-net",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
	}
	for _, dir := range systemDirs {
		args = append(args, "--ro-bind", dir, dir)
	}
	args = append(args, "--bind", workDir, workDir)
	if homeDir != "" && !isSameOrChild(homeDir, workDir) {
		args = append(args, "--bind", homeDir, homeDir)
	}
	args = append(args, "--chdir", workDir, "--clearenv")
	env := map[string]string{
		"PATH":   sandboxPath,
		"LANG":   "C.UTF-8",
		"LC_ALL": "C.UTF-8",
		"TZ":     "UTC",
	}
	if homeDir != "" {
		env["HOME"] = homeDir
	}
	if user != "" {
		env["USER"] = user
		env["LOGNAME"] = user
	}
	for _, key := range shellSandboxEnvKeys {
		if value, ok := env[key]; ok {
			args = append(args, "--setenv", key, value)
		}
	}
	args = append(args, "--", "/bin/sh", "-c", command)
	return args
}

func isSameOrChild(path, parent string) bool {
	if path == parent {
		return true
	}
	sep := "/"
	return strings.HasPrefix(path, strings.TrimSuffix(parent, sep)+sep)
}

func shellEnvValue(env []string, key string) string {
	prefix := key + "="
	for _, pair := range env {
		if strings.HasPrefix(pair, prefix) {
			return strings.TrimPrefix(pair, prefix)
		}
	}
	return ""
}
