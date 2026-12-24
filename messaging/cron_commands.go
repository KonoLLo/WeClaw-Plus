package messaging

import (
	"fmt"
	"strings"
	"time"
)

const cronUsage = `用法：
  /任务 定时 list
  /任务 定时 add "<名称>" <时间规则> "<要执行的内容>"
  /任务 定时 delete <编号>
  /任务 定时 enable <编号>
  /任务 定时 disable <编号>

支持的定时规则：
  every:5m                    — 每 5 分钟执行一次
  every:24h                   — 每 24 小时执行一次
  at:2026-04-01T09:00:00      — 在指定时间执行一次
  */30 * * * *                — cron 表达式（每 30 分钟）
  0 9 * * 1-5                 — cron 表达式（工作日 9 点）`

// HandleCronCommand processes /cron subcommands.
// userID is the raw WeChat recipient and botID the account that created the
// job, so a later tick can reply through the same bound account.
func HandleCronCommand(store *CronStore, text, userID, botID string) string {
	parts := strings.Fields(text)
	if len(parts) < 2 {
		return cronUsage
	}
	sub := strings.ToLower(parts[1])

	switch sub {
	case "list":
		return cronList(store, userID, botID)
	case "add":
		return cronAdd(store, text, userID, botID)
	case "delete", "del", "rm":
		if len(parts) < 3 {
			return "用法：/任务 定时 delete <编号>"
		}
		return cronDelete(store, parts[2], userID, botID)
	case "enable":
		if len(parts) < 3 {
			return "用法：/任务 定时 enable <编号>"
		}
		return cronSetEnabled(store, parts[2], userID, botID, true)
	case "disable":
		if len(parts) < 3 {
			return "用法：/任务 定时 disable <编号>"
		}
		return cronSetEnabled(store, parts[2], userID, botID, false)
	default:
		return cronUsage
	}
}

func cronList(store *CronStore, userID, botID string) string {
	jobs := store.ListOwned(userID, botID)
	if len(jobs) == 0 {
		return "还没有配置任何定时任务。"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("定时任务（%d 个）\n\n", len(jobs)))
	for _, j := range jobs {
		status := "已启用"
		if !j.Enabled {
			status = "已停用"
		}
		next := "—"
		if !j.State.NextRunAt.IsZero() && j.Enabled {
			next = j.State.NextRunAt.Format("01/02 15:04")
		}
		lastRun := "从未运行"
		if !j.State.LastRunAt.IsZero() {
			lastRun = j.State.LastRunAt.Format("01/02 15:04")
		}
		sb.WriteString(fmt.Sprintf("[%s] %s (%s)\n", j.ID, j.Name, status))
		sb.WriteString(fmt.Sprintf("  时间规则：%s\n", j.Schedule))
		sb.WriteString(fmt.Sprintf("  执行内容：%s\n", truncateStr(j.Message, 60)))
		sb.WriteString(fmt.Sprintf("  下次运行：%s ｜ 上次运行：%s ｜ 已运行：%d 次\n", next, lastRun, j.State.RunCount))
		if j.Direct {
			switch j.State.LastStatus {
			case "sent":
				sb.WriteString("  最近处理：接口已确认发送（不代表已读）\n")
			case "ok":
				sb.WriteString("  最近处理：旧记录已处理（未区分发送与入队）\n")
			case "queued":
				sb.WriteString("  最近处理：当时已入队待补发（不代表送达）\n")
			case "error":
				sb.WriteString("  最近处理：失败\n")
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

// cronAdd parses: /cron add "name" schedule "message"
func cronAdd(store *CronStore, text, userID, botID string) string {
	name, schedule, message, err := parseCronAddArgs(text)
	if err != nil {
		return fmt.Sprintf("出错了：%v\n\n%s", err, cronUsage)
	}

	job := CronJob{
		Name:     name,
		Enabled:  true,
		Schedule: schedule,
		Message:  message,
		UserID:   userID,
		BotID:    botID,
	}

	if strings.HasPrefix(schedule, "at:") {
		job.State.DeleteAfter = true
	}

	parser := NewCronScheduler(nil, nil, "", nil)
	next, err := parser.ComputeNextRun(schedule, time.Now())
	if err != nil {
		return fmt.Sprintf("时间规则 %q 无效：%v", schedule, err)
	}
	job.State.NextRunAt = next

	if err := store.Add(job); err != nil {
		return fmt.Sprintf("添加定时任务失败：%v", err)
	}
	return fmt.Sprintf("已添加定时任务「%s」（下次运行：%s）", name, next.Format("01/02 15:04"))
}

func cronDelete(store *CronStore, id, userID, botID string) string {
	if err := store.DeleteOwned(id, userID, botID); err != nil {
		return fmt.Sprintf("出错了：%v", err)
	}
	return fmt.Sprintf("已删除定时任务 %s。", id)
}

func cronSetEnabled(store *CronStore, id, userID, botID string, enabled bool) string {
	if err := store.SetEnabledOwned(id, userID, botID, enabled); err != nil {
		return fmt.Sprintf("出错了：%v", err)
	}
	action := "已启用"
	if !enabled {
		action = "已停用"
	}
	return fmt.Sprintf("定时任务 %s %s。", id, action)
}

// parseCronAddArgs parses: /cron add "name" schedule "message"
func parseCronAddArgs(text string) (name, schedule, message string, err error) {
	after := strings.TrimSpace(text[len("/cron add"):])

	name, after, err = extractQuoted(after)
	if err != nil {
		return "", "", "", fmt.Errorf("名称必须用双引号括起来：%w", err)
	}

	after = strings.TrimSpace(after)
	if after == "" {
		return "", "", "", fmt.Errorf("缺少时间规则和执行内容")
	}

	lastQuote := strings.LastIndex(after, `"`)
	if lastQuote <= 0 {
		return "", "", "", fmt.Errorf("执行内容必须用双引号括起来")
	}
	secondLastQuote := strings.LastIndex(after[:lastQuote], `"`)
	if secondLastQuote < 0 {
		return "", "", "", fmt.Errorf("执行内容必须用双引号括起来")
	}

	schedule = strings.TrimSpace(after[:secondLastQuote])
	message = after[secondLastQuote+1 : lastQuote]

	if schedule == "" {
		return "", "", "", fmt.Errorf("缺少时间规则")
	}
	if message == "" {
		return "", "", "", fmt.Errorf("缺少执行内容")
	}

	return name, schedule, message, nil
}

func extractQuoted(s string) (quoted, rest string, err error) {
	s = strings.TrimSpace(s)
	if len(s) == 0 || s[0] != '"' {
		return "", "", fmt.Errorf("缺少开头的双引号")
	}
	end := strings.Index(s[1:], `"`)
	if end < 0 {
		return "", "", fmt.Errorf("缺少结尾的双引号")
	}
	return s[1 : end+1], s[end+2:], nil
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
