package messaging

import (
	"context"
	"log"
	"path/filepath"
	"strings"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

// isArtifactSendCommand only accepts explicit slash commands; natural language
// must never trigger a file resend.
func isArtifactSendCommand(text string) bool {
	switch strings.TrimSpace(text) {
	case "/send", "/发我":
		return true
	default:
		return false
	}
}

// handleArtifactSendRequest resends registered shell artifacts for /send.
func (h *Handler) handleArtifactSendRequest(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID, text string) bool {
	if !isArtifactSendCommand(text) {
		return false
	}
	userID := h.dataUser(msg.FromUserID)
	artifacts := agent.TakeShellArtifacts(userID)
	if len(artifacts) == 0 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "没有可发送的产出物。", msg.ContextToken, clientID)
		return true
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
