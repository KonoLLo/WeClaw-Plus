package messaging

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

const videoGenDeadline = 5*time.Minute + 30*time.Second

// videoCmdPrefixes force a generation call regardless of wording.
var videoCmdPrefixes = []string{"/视频", "/video"}

// 生成一段视频 / 做个视频 / 拍个视频 / 来段视频

// English keeps the whole sentence: "generate a video of a fox" is already a
// usable prompt. Only explicit video wording triggers it.
var engVideoRe = regexp.MustCompile(`(?i)\b(?:generate|create|make|produce)\b[^.!?\n]{0,40}\bvideo\b`)

// detectVideoRequest reports whether this message asks for a video, and
// returns the prompt with the trigger wording stripped off.
func detectVideoRequest(text string) (prompt string, ok bool) {
	t := strings.TrimSpace(text)
	if t == "" {
		return "", false
	}
	low := strings.ToLower(t)
	for _, p := range videoCmdPrefixes {
		lp := strings.ToLower(p)
		if low == lp {
			return "", true
		}
		if strings.HasPrefix(low, lp+" ") {
			return cleanPrompt(t[len(lp):]), true
		}
	}
	// 命令只认 /视频、/video；自然语交给聊天模型。
	return "", false
}

// extractVideoSize pulls "1920x1080"-style hints out of the text and snaps
// them to a documented CogVideoX size.
func extractVideoSize(text string) (size, rest string) {
	loc := imageSizeRe.FindStringSubmatchIndex(text)
	if loc == nil {
		return "", text
	}
	size = agent.NormalizeVideoSize(text[loc[2]:loc[3]] + "x" + text[loc[4]:loc[5]])
	rest = cleanPrompt(strings.TrimSpace(text[:loc[0]] + " " + text[loc[1]:]))
	return size, rest
}

func (h *Handler) handleVideoRequest(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, prompt, size, clientID string) {
	if h.videoGen == nil {
		// P1-62：以前这里裸 return，用户等 1-2 分钟也等不到一句话。
		log.Printf("[video] generator unavailable for %s, replying with hint", msg.FromUserID)
		_ = SendTextReply(ctx, client, msg.FromUserID, videoCapMissingReply, msg.ContextToken, clientID)
		return
	}
	if prompt == "" {
		SendTextReply(ctx, client, msg.FromUserID,
			"要生成什么视频？直接说 生成一段海边日落的视频，或者 /视频 海边日落，也可以带尺寸 1920x1080",
			msg.ContextToken, clientID)
		return
	}
	if size == "" {
		size = h.videoGen.Size()
	}
	if err := SendTextReply(ctx, client, msg.FromUserID,
		"视频开始生成，免费模型一般 1-2 分钟，有结果就直接发你。", msg.ContextToken, clientID); err != nil {
		log.Printf("[video] ack failed: %v", err)
	}

	userID := h.dataUser(msg.FromUserID)
	taskCtx, finish, taskID := h.beginTaskWithKind(ctx, userID, "video", "生成视频", encodeTaskPayload(map[string]any{"prompt": prompt, "size": size}), true, nil)
	status := taskStatusSucceeded
	var taskErr error
	defer func() { finish(status, taskErr) }()
	vctx, cancel := context.WithTimeout(taskCtx, videoGenDeadline)
	defer cancel()
	start := time.Now()
	url, err := h.videoGen.GenerateVideo(vctx, prompt, size)
	if taskCtx.Err() != nil {
		status = taskStatusCanceled
		log.Printf("[video] generation canceled for %s", msg.FromUserID)
		return
	}
	if err != nil {
		status = taskStatusFailed
		taskErr = err
		log.Printf("[video] generate failed: %v", err)
		reply := "这次视频没生成出来：" + err.Error()
		if strings.Contains(err.Error(), "1301") || strings.Contains(err.Error(), "敏感") {
			reply = "这次被平台内容审核拦了，换个描述再试一次（动作写温和些，比如“橘猫在草地上看蝴蝶”）。"
		}
		SendTextReply(ctx, client, msg.FromUserID, reply, msg.ContextToken, clientID)
		return
	}
	if err := deliverTaskResult(ctx, h.taskCenter, client, msg.FromUserID, msg.ContextToken, clientID, userID, taskID, taskDeliveryResult{
		MediaURL: url,
		Text:     fmt.Sprintf("%s · %s · %s · %.0fs", h.videoGen.Model(), size, prompt, time.Since(start).Seconds()),
	}, h.countOutbound); err != nil {
		log.Printf("[video] result delivery failed for %s: %v", msg.FromUserID, err)
	}
}
