package messaging

import (
	"context"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
)

const (
	unknownCommandReply  = "命令不存在，请用 /help 查看命令表。"
	featureDisabledReply = "功能未开启，请联系管理员开启对应功能后使用此命令。"
	// P1-62：能力实例为 nil 时以前直接静默，这两条把它变成屏幕上看得见的回执。
	// 只说"没接上"这个事实与用户可以做的事，不承诺自动重试。
	imageCapMissingReply = "生图能力这会儿没接上（没配生图服务商，或这个功能没开），这张画不出来。"
	videoCapMissingReply = "生视频能力这会儿没接上（没配生视频服务商，或这个功能没开），这段生成不了。"
	// 退修③（评审 22:1x）：失败回执走的是微信＝对外面。原始错误会带 URL／响应正文
	// （cdn.go:241 `从 CDN 下载失败：%w` 包的是 http.Client 的 `Get "https://…"`，
	// :247 还会把响应 body 原样拼进来），所以屏幕上只说类别，原文留在紧邻的 log 里。
	imageSaveFailedNotice = "图片没接到（保存失败），这条我不猜内容。"
	// P1-72（最后一批 B）：视频侧同族收敛——旧形状 `fmt.Sprintf("视频保存失败：%v", err)`
	// 与退修③是同一种漏法（下载与落盘两条路都在），同样只说类别、原文进紧邻 log。
	videoSaveFailedNotice = "视频没接到（下载或保存失败），这条我不猜内容。"
	// videoMissingTurnNote 是"视频这一路没成、但同条文字仍要派发"时给她的声明，
	// 三个失败分支共用（缺地址／下载失败／落盘失败），别让某一路悄悄少说一句。
	videoMissingTurnNote = "（这条消息里的视频我没收到，不要猜测视频内容。）"
)

func (h *Handler) shouldRejectUnknownSlash(trimmed string, agentNames []string) bool {
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	// Hermes owns its native slash commands; let them pass through.
	if h.defaultAgentUsesNativeCommands() {
		return false
	}
	for _, name := range agentNames {
		if h.isKnownAgent(name) {
			return false
		}
	}
	return true
}

func (h *Handler) replyUnknownCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	_ = SendTextReply(ctx, client, msg.FromUserID, unknownCommandReply, msg.ContextToken, clientID)
}
