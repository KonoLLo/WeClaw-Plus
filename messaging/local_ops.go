package messaging

import "strings"

// localOpsSubjects mark questions about the machine WeClaw runs on. Those must
// reach the model with server_shell, not a web search (a search answers "what
// is ECS health" instead of checking this host).
var localOpsSubjects = []string{
	"服务器", "本机", "这台机器", "这台服务器", "主机", "云服务器", "ecs",
	"磁盘", "内存", "cpu", "负载", "进程", "端口", "日志", "运行时间",
}

var localOpsSignals = []string{
	"健康", "状态", "占用", "满了", "跑满", "高", "低", "挂", "崩", "重启", "卡",
	"检查", "查看", "查一下", "看看", "多少", "剩余", "可用", "使用率", "top", "df", "free",
	"systemctl", "journalctl", "docker", "nginx", "mysql", "mariadb", "redis", "ssh", "uptime",
}

// localOpsStrongPhrases are unambiguous on their own.
var localOpsStrongPhrases = []string{
	"服务器", "本机", "这台机器", "这台服务器", "systemctl", "journalctl",
	"docker ps", "df -h", "free -h", "uptime", "进程占用", "端口占用",
}

// isLocalOpsQuery reports whether the message asks about this host's runtime
// state. Such questions should go to the model (which has server_shell) rather
// than the web-search shortcut.
func isLocalOpsQuery(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	for _, phrase := range localOpsStrongPhrases {
		if strings.Contains(t, phrase) {
			return true
		}
	}
	subject := false
	for _, word := range localOpsSubjects {
		if strings.Contains(t, word) {
			subject = true
			break
		}
	}
	if !subject {
		return false
	}
	for _, signal := range localOpsSignals {
		if strings.Contains(t, signal) {
			return true
		}
	}
	return false
}
