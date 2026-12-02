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
			{EN: "/cont [编号] - continue an old conversation", ZH: "/继续会话 [编号] - 查看并继续旧会话", Basic: true},
			{EN: "/char - show the current persona", ZH: "/人设 - 查看当前人设", Basic: true},
			{EN: "/setchar <内容> - update the persona", ZH: "/设置人设 <内容> - 修改人设", Basic: true},
			{EN: "/stat - show her current state", ZH: "/状态 - 查看角色当前状态", Basic: true},
			{EN: "/mem [页码] - show long-term memory", ZH: "/记忆 [页码] - 查看长期记忆", Basic: true},
			{EN: "/note <内容> - remember something", ZH: "/记住 <内容> - 记住一件事", Basic: true},
			{EN: "/forget <编号或关键词> - delete a memory", ZH: "/忘记 <编号或关键词> - 删除记忆", Basic: true},
			{EN: "/stop - stop the current reply", ZH: "/停止 - 停止当前回复", Basic: true},
		},
	},
	{
		TitleEN: "More",
		TitleZH: "更多",
		Entries: []helpEntry{
			{EN: "/delchar - clear the persona", ZH: "/重置人设 - 清空人设（需确认）"},
			{EN: "/mod [名称|编号] - choose a model", ZH: "/换模型 [名称|编号] - 选择模型"},
			{EN: "/mod t - test model availability", ZH: "/模型测试 - 测试模型连接"},
			{EN: "/voice - list voices", ZH: "/换声音 - 查看可选声音"},
			{EN: "/setup - configure a provider", ZH: "/配置服务商 - 配置服务商"},
			{EN: "/web <关键词> - web search", ZH: "/搜索 <关键词> - 联网搜索"},
			{EN: "/read <链接> - read a web page", ZH: "/阅读 <链接> - 读取网页并总结"},
			{EN: "/img <描述> - generate an image", ZH: "/画图 <描述> - 生成图片", Feature: helpFeatureImage},
			{EN: "/vid <描述> - generate a video", ZH: "/视频 <描述> - 生成视频", Feature: helpFeatureVideo},
			{EN: "/say <文字> - text to speech", ZH: "/语音 <文字> - 文字转语音"},
			{EN: "/rem <时间> <内容> - create a reminder", ZH: "/提醒 <时间> <内容> - 创建提醒"},
			{EN: "/send - send recent artifacts", ZH: "/发我 - 发送最近产物"},
			{EN: "/resend - resend the latest inbound image", ZH: "/发图 - 重发最近一张入站图片"},
			{EN: "/rev - show reflection status; /rev retry - retry", ZH: "/复盘 - 查看复盘状态；/复盘 retry - 重试失败复盘"},
			{EN: "/src [编号|名称] - list or switch search source", ZH: "/搜索源 [编号|名称] - 查看或切换搜索源"},
			{EN: "/vibe <需求> - Vibe project", ZH: "/项目 <需求> - Vibe 长任务", Feature: helpFeatureVibe},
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

	lines := []string{title}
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
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
			sectionLines = append(sectionLines, line)
		}
		if len(sectionLines) == 0 {
			continue
		}
		sectionTitle := section.TitleEN
		if lang == "zh" {
			sectionTitle = section.TitleZH
		}
		lines = append(lines, sectionTitle)
		lines = append(lines, sectionLines...)
	}
	return wechatLines(strings.Join(lines, "\n"))
}
