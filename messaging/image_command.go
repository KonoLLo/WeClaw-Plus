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

const imageGenDeadline = 150 * time.Second

// imageCmdPrefixes force a drawing call regardless of wording.
var imageCmdPrefixes = []string{"/图", "/img", "/image"}

// 1440x720 / 1440×720 / 1440*720, anywhere in the message.
var imageSizeRe = regexp.MustCompile(`(?i)(\d{3,4})\s*[x×*]\s*(\d{3,4})`)

// extractImageSize pulls "1600x900"-style hints out of the text and snaps them
// to a documented CogView size.
func extractImageSize(text string) (size, rest string) {
	loc := imageSizeRe.FindStringSubmatchIndex(text)
	if loc == nil {
		return "", text
	}
	size = agent.NormalizeImageSize(text[loc[2]:loc[3]] + "x" + text[loc[4]:loc[5]])
	rest = cleanPrompt(strings.TrimSpace(text[:loc[0]] + " " + text[loc[1]:]))
	return size, rest
}

// 画一张图 / 帮我生成图片 / 出图
var drawNounRe = regexp.MustCompile(`(?:帮我|给我|请|麻烦)?(?:画|生成|生|制作|绘制|出|来)(?:一|1|两|2|几)?[张幅个]?图(?:片)?`)

// 画一只戴帽子的橘猫（没有"图"字，但动词开头就是要画）
var drawVerbLeadRe = regexp.MustCompile(`^(?:帮我|给我|请|麻烦)?(?:画|绘制)(?:一|1|两|2)?[张幅个只头尾]?`)

var drawIndirectRe = regexp.MustCompile(`(?:画|绘制)(?:给我|让我)(?:看看|瞧瞧|看一下|看下)?`)
var promptParticleRe = regexp.MustCompile(`^(?:吗|呢|啊|呀|吧|嘛|。|！|!)+$`)

// English keeps the whole sentence: "generate an image of a fox" is already a
// usable prompt once the request wording is stripped.
var engPoliteRe = regexp.MustCompile(`(?i)^(?:please |can you |could you |hey |i want you to )+`)
var engNounRe = regexp.MustCompile(`(?i)\b(?:draw|generate|create|make)\b[^.!?\n]{0,40}\b(?:image|picture|pic|illustration|avatar|wallpaper)\b`)
var engVerbLeadRe = regexp.MustCompile(`(?i)^(?:draw|sketch|illustrate)\s+`)
var engIndirectRe = regexp.MustCompile(`(?i)^(?:me|us)\s+`)

// detectImageRequest reports whether this message is a drawing request, and
// returns the prompt with the trigger wording stripped off.
func detectImageRequest(text string) (prompt string, ok bool) {
	t := strings.TrimSpace(text)
	if t == "" {
		return "", false
	}
	low := strings.ToLower(t)
	for _, p := range imageCmdPrefixes {
		lp := strings.ToLower(p)
		if low == lp {
			return "", true
		}
		if strings.HasPrefix(low, lp+" ") {
			return strings.TrimSpace(t[len(lp):]), true
		}
	}
	// Long prose is chat, not a prompt.
	if len([]rune(t)) > 120 {
		return "", false
	}
	if loc := drawNounRe.FindStringIndex(t); loc != nil {
		if rest := strings.TrimSpace(t[loc[1]:]); rest != "" {
			return cleanPrompt(rest), true
		}
		if before := strings.TrimSpace(t[:loc[0]]); before != "" {
			return cleanPrompt(before), true
		}
		return "", true
	}
	if loc := drawIndirectRe.FindStringIndex(t); loc != nil {
		before := cleanPrompt(t[:loc[0]])
		after := cleanPrompt(t[loc[1]:])
		if after != "" && !promptParticleRe.MatchString(after) {
			return after, true
		}
		if before != "" {
			return before, true
		}
		return "", true
	}
	eng := strings.TrimSpace(engPoliteRe.ReplaceAllString(t, ""))
	if engVerbLeadRe.MatchString(eng) {
		rest := strings.TrimSpace(engIndirectRe.ReplaceAllString(strings.TrimSpace(engVerbLeadRe.ReplaceAllString(eng, "")), ""))
		if rest != "" {
			return rest, true
		}
		return eng, true
	}
	if engNounRe.MatchString(eng) {
		return eng, true
	}
	if loc := drawVerbLeadRe.FindStringIndex(t); loc != nil && loc[0] == 0 {
		if rest := strings.TrimSpace(t[loc[1]:]); rest != "" {
			return cleanPrompt(rest), true
		}
	}
	return "", false
}

// textWithoutSize keeps the size hint from confusing the trigger regexes.
func textWithoutSize(text string) string {
	if _, rest := extractImageSize(text); rest != text {
		return rest
	}
	return text
}

func cleanPrompt(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "，,。.:：;；、 ")
	s = strings.TrimRight(s, "，,。.!！?？:：;；、 ")
	return strings.Join(strings.Fields(s), " ")
}

func (h *Handler) buildImagePrompt(ctx context.Context, userID, request string) string {
	ag := h.getDefaultAgent()
	persona, ok := ag.(agent.PersonaChatter)
	if !ok {
		return request
	}
	promptCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	instruction := "根据你的人设和下面的用户请求，写一段直接用于文生图模型的提示词。" +
		"只描述画面主体、外观、服装、姿势、表情、构图、风格和光线；不要旁白、不要解释、不要 Markdown，不超过 200 字。\n\n用户请求：" + request
	description, err := persona.ChatWithPersona(promptCtx, instruction)
	if err != nil {
		log.Printf("[image] persona prompt rewrite failed for %s: %v", userID, err)
		return request
	}
	description = strings.TrimSpace(description)
	description = strings.Trim(description, "\"'“”")
	description = strings.TrimPrefix(description, "```")
	description = strings.TrimSuffix(description, "```")
	description = strings.TrimSpace(description)
	if description == "" {
		return request
	}
	if runes := []rune(description); len(runes) > 500 {
		description = string(runes[:500])
	}
	log.Printf("[image] persona prompt for %s: %q", userID, truncate(description, 200))
	return description
}

func (h *Handler) handleImageRequest(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, prompt, size, clientID string) {
	if h.imageGen == nil {
		return
	}
	if prompt == "" {
		SendTextReply(ctx, client, msg.FromUserID,
			"要画什么？直接说 画一只戴帽子的橘猫，或者 /图 一只戴帽子的橘猫",
			msg.ContextToken, clientID)
		return
	}
	if size == "" {
		size = h.imageGen.Size()
	}
	userID := h.dataUser(msg.FromUserID)
	taskCtx, finish, taskID := h.beginTaskWithKind(ctx, userID, "image", "生图", encodeTaskPayload(map[string]any{"prompt": prompt, "size": size}), true, nil)
	status := taskStatusSucceeded
	var taskErr error
	defer func() { finish(status, taskErr) }()
	gctx, cancel := context.WithTimeout(taskCtx, imageGenDeadline)
	defer cancel()
	start := time.Now()
	log.Printf("[image] request detected for %s: %q size=%s", msg.FromUserID, truncate(prompt, 120), size)
	imagePrompt := h.buildImagePrompt(gctx, userID, prompt)
	url, err := h.imageGen.GenerateImage(gctx, imagePrompt, size)
	if taskCtx.Err() != nil {
		status = taskStatusCanceled
		log.Printf("[image] generation canceled for %s", msg.FromUserID)
		return
	}
	if err != nil {
		status = taskStatusFailed
		taskErr = err
		log.Printf("[image] generate failed: %v", err)
		SendTextReply(ctx, client, msg.FromUserID, "这次没画出来："+err.Error(), msg.ContextToken, clientID)
		return
	}
	log.Printf("[image] generated for %s in %s, sending media", msg.FromUserID, time.Since(start).Round(time.Millisecond))
	if err := deliverTaskResult(ctx, h.taskCenter, client, msg.FromUserID, msg.ContextToken, clientID, userID, taskID, taskDeliveryResult{
		MediaURL: url,
		Text:     fmt.Sprintf("%s · %s · %.0fs", h.imageGen.Model(), size, time.Since(start).Seconds()),
	}); err != nil {
		log.Printf("[image] result delivery failed for %s: %v", msg.FromUserID, err)
	}
}
