package messaging

import (
	"context"
	"log"
	"path/filepath"
	"strings"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func isArtifactSendRequest(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, "?？") {
		return false
	}
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "怎么") || strings.HasPrefix(lower, "如何") || strings.HasPrefix(lower, "为什么") {
		return false
	}
	for _, phrase := range []string{"发给我", "发送给我", "发文件", "发送文件", "把文件发", "把产出物发", "把生成的文件发"} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

// handleArtifactSendRequest resends registered shell artifacts, but only when
// the message actually asks for files. Any other text must fall through to the
// model; otherwise a stray message would dump the whole registration list.
func (h *Handler) handleArtifactSendRequest(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID, text string) bool {
	if !isArtifactSendRequest(text) {
		return false
	}
	userID := h.dataUser(msg.FromUserID)
	artifacts := agent.TakeShellArtifacts(userID)
	if len(artifacts) == 0 {
		return false
	}

	var sent []string
	var failed []agent.ShellArtifact
	for _, artifact := range artifacts {
		if !isAllowedAttachmentPath(artifact.Path, []string{artifact.Root}) {
			log.Printf("[shell] rejected artifact outside workdir for %s: %s", msg.FromUserID, artifact.Path)
			failed = append(failed, artifact)
			continue
		}
		h.registerArtifact(userID, artifact.Path, "shell")
		if err := SendMediaFromPath(ctx, client, msg.FromUserID, artifact.Path, msg.ContextToken); err != nil {
			log.Printf("[shell] failed to send artifact for %s: %v", msg.FromUserID, err)
			failed = append(failed, artifact)
			continue
		}
		sent = append(sent, filepath.Base(artifact.Path))
	}
	if len(failed) > 0 {
		agent.RestoreShellArtifacts(userID, failed)
	}

	lines := make([]string, 0, len(sent)+1)
	if len(sent) > 0 {
		lines = append(lines, "已发送产出物："+strings.Join(sent, "、"))
	}
	if len(failed) > 0 {
		names := make([]string, 0, len(failed))
		for _, artifact := range failed {
			names = append(names, filepath.Base(artifact.Path))
		}
		lines = append(lines, "以下文件发送失败，已保留以便重试："+strings.Join(names, "、"))
	}
	reply := strings.Join(lines, "\n")
	if reply == "" {
		reply = "没有可发送的产出物。"
	}
	if err := SendTextReply(ctx, client, msg.FromUserID, reply, msg.ContextToken, clientID); err != nil {
		log.Printf("[shell] failed to send artifact summary to %s: %v", msg.FromUserID, err)
	}
	return true
}
