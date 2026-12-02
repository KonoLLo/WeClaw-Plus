package messaging

import "strings"

type helpFeature int

const (
	helpFeatureNone helpFeature = iota
	helpFeatureImage
	helpFeatureVideo
	helpFeatureVibe
)

type helpEntry struct {
	EN      string
	ZH      string
	Basic   bool
	Admin   bool
	Feature helpFeature
}

type helpSection struct {
	TitleEN string
	TitleZH string
	Entries []helpEntry
}

func (e helpEntry) visible(policy AccountPolicy) bool {
	if e.Admin && !policy.Admin {
		return false
	}
	switch e.Feature {
	case helpFeatureImage:
		return policy.CanImage()
	case helpFeatureVideo:
		return policy.CanVideo()
	case helpFeatureVibe:
		return policy.CanVibe()
	default:
		return true
	}
}

var helpSections = []helpSection{
	{
		TitleEN: "Help",
		TitleZH: "帮助",
		Entries: []helpEntry{
			{EN: "/help - show this menu", ZH: "/帮助 - 查看命令菜单", Basic: true},
		},
	},
	{
		TitleEN: "Main",
		TitleZH: "主命令",
		Entries: []helpEntry{
			{EN: "/new - start a new conversation", ZH: "/新会话 - 开始新会话", Basic: true},
			{EN: "/cont [number] - continue an old conversation", ZH: "/继续会话 [编号] - 查看并继续旧会话", Basic: true},
			{EN: "/char [text|clear] - view, set, or clear the persona", ZH: "/人设 [内容|清空] - 查看、设置或清空人设", Basic: true},
			{EN: "/stat - show her current state", ZH: "/状态 - 查看角色当前状态", Basic: true},
			{EN: "/mem [page] - show long-term memory", ZH: "/记忆 [页码] - 查看长期记忆", Basic: true},
			{EN: "/note <text> - remember something", ZH: "/记住 <内容> - 记住一件事", Basic: true},
			{EN: "/forget <number|keyword> - delete a memory", ZH: "/忘记 <编号或关键词> - 删除记忆", Basic: true},
			{EN: "/stop - stop the current reply", ZH: "/停止 - 停止当前回复", Basic: true},
		},
	},
	{
		TitleEN: "More",
		TitleZH: "更多",
		Entries: []helpEntry{
			{EN: "/mod [name|number] - choose a model", ZH: "/模型 [名称|编号] - 查看或切换模型"},
			{EN: "/mod t - test model availability", ZH: "/模型 测试 - 测试模型连接"},
			{EN: "/voice - list voices", ZH: "/换声音 - 查看可选声音"},
			{EN: "/setup - configure a provider", ZH: "/配置服务商 - 配置服务商"},
			{EN: "/web <keyword> - web search", ZH: "/搜索 <关键词> - 联网搜索"},
			{EN: "/read <url> - read a web page", ZH: "/阅读 <链接> - 读取网页并总结"},
			{EN: "/img <prompt> - generate an image", ZH: "/画图 <描述> - 生成图片", Feature: helpFeatureImage},
			{EN: "/vid <prompt> - generate a video", ZH: "/视频 <描述> - 生成视频", Feature: helpFeatureVideo},
			{EN: "/say <text> - text to speech", ZH: "/语音 <文字> - 文字转语音"},
			{EN: "/rem <time> <content> - create a reminder", ZH: "/提醒 <时间> <内容> - 创建提醒"},
			{EN: "/send - send recent artifacts", ZH: "/发我 - 发送最近产物"},
			{EN: "/resend - resend the latest inbound image", ZH: "/发图 - 重发最近一张入站图片"},
			{EN: "/rev - show reflection status; /rev retry - retry", ZH: "/复盘 - 查看复盘状态；/复盘 retry - 重试失败复盘"},
			{EN: "/src [number|name] - list or switch search source", ZH: "/搜索源 [编号|名称] - 查看或切换搜索源"},
			{EN: "/vibe <request> - Vibe project", ZH: "/项目 <需求> - 长期项目任务", Feature: helpFeatureVibe},
		},
	},
	{
		TitleEN: "Admin",
		TitleZH: "管理员",
		Entries: []helpEntry{
			{EN: "/job - background and scheduled tasks", ZH: "/任务 - 后台任务与定时任务", Admin: true},
			{EN: "/file - export, knowledge base, artifacts, undo", ZH: "/文件 - 导出、资料、产物、撤销", Admin: true},
			{EN: "/acct - account management", ZH: "/账号 - 账号管理", Admin: true},
			{EN: "/usage - usage stats", ZH: "/用量 - 用量统计", Admin: true},
			{EN: "/disk - disk usage; /disk quota ...", ZH: "/磁盘 - 磁盘用量；/磁盘 quota ...", Admin: true},
			{EN: "/agent - configure assistants", ZH: "/助手 - 助手配置", Admin: true},
			{EN: "/dir - working directory", ZH: "/目录 - 工作目录", Admin: true},
			{EN: "/relation - view/reset relationship", ZH: "/关系 - 查看/重置关系状态", Admin: true},
			{EN: "/diag - technical status and context budget", ZH: "/诊断 - 技术状态与上下文预算", Admin: true},
		},
	},
}

func renderHelp(policy AccountPolicy, lang string, full bool) string {
	title := "WeClaw·Plus 常用命令"
	if lang == "zh" {
		title = "WeClaw·Plus 中文命令"
	} else if full {
		title = "WeClaw·Plus 完整命令"
	}

	var b strings.Builder
	b.WriteString("## ")
	b.WriteString(title)
	for _, section := range helpSections {
		var sectionLines []string
		for _, entry := range section.Entries {
			if !entry.visible(policy) {
				continue
			}
			if !full && !entry.Basic {
				continue
			}
			line := entry.EN
			if lang == "zh" {
				line = entry.ZH
			} else {
				line = chineseHelpLine(entry)
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
			sectionLines = append(sectionLines, line)
		}
		if len(sectionLines) == 0 {
			continue
		}
		b.WriteString("\n\n## ")
		b.WriteString(section.TitleZH)
		b.WriteString("\n\n```text\n")
		b.WriteString(strings.Join(sectionLines, "\n"))
		b.WriteString("\n```")
	}
	return b.String()
}

// chineseHelpLine keeps the English command token but renders the description in Chinese.
func chineseHelpLine(entry helpEntry) string {
	enCmd, _, ok := strings.Cut(entry.EN, " - ")
	_, zhDesc, okDesc := strings.Cut(entry.ZH, " - ")
	if !ok || !okDesc {
		return entry.EN
	}
	zhCmd, _, _ := strings.Cut(entry.ZH, " ")
	enToken, _, _ := strings.Cut(enCmd, " ")
	if zhCmd != "" && enToken != "" {
		zhDesc = strings.ReplaceAll(zhDesc, zhCmd, enToken)
	}
	return enCmd + " - " + zhDesc
}
