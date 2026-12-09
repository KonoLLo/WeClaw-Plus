package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestAppendAccountHelpListsSubcommands(t *testing.T) {
	var out bytes.Buffer
	appendAccountHelp(&out, accountsCmd)
	text := out.String()
	for _, want := range []string{
		"weclaw accounts list",
		"weclaw accounts show <账号编号>",
		"weclaw accounts promote <账号编号>",
		"weclaw accounts demote <账号编号>",
	} {
		if !bytes.Contains(out.Bytes(), []byte(want)) {
			t.Fatalf("help missing %q:\n%s", want, text)
		}
	}
}

func TestWriteAccountTable(t *testing.T) {
	var out bytes.Buffer
	writeAccountTable(&out, []store.Account{{
		ID: 1, BotID: "bot-1", OwnerUserID: "wx-1", IsAdmin: true, Status: "active",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}})
	text := out.String()
	if !bytes.Contains(out.Bytes(), []byte("管理员")) || !bytes.Contains(out.Bytes(), []byte("bot-1")) {
		t.Fatalf("unexpected table:\n%s", text)
	}
}
