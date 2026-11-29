package messaging

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestHandlerDataUserScopesAccount(t *testing.T) {
	h := NewHandler(nil, nil)
	if got := h.dataUser("wx-1"); got != "wx-1" {
		t.Fatalf("unbound handler user=%q", got)
	}
	h.SetAccountID(3)
	if got := h.dataUser("wx-1"); got != "account:3/user:wx-1" {
		t.Fatalf("scoped user=%q", got)
	}
	if got := h.AccountID(); got != 3 {
		t.Fatalf("account id=%d", got)
	}
}

func TestAccountManagementRequiresBoundOwner(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("bot-owner", "wx-owner", "Owner", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.SetAccountID(account.ID)
	h.SetAccountStore(db)
	if !h.isAccountOwner(db, "wx-owner") {
		t.Fatal("bound owner should manage the account")
	}
	if h.isAccountOwner(db, "wx-other") {
		t.Fatal("another allowed user must not inherit account administration")
	}
}

func TestCronRouteFollowsJobBot(t *testing.T) {
	defaultClient := ilink.NewClient(&ilink.Credentials{ILinkBotID: "bot-a"})
	otherClient := ilink.NewClient(&ilink.Credentials{ILinkBotID: "bot-b"})
	s := NewCronScheduler(nil, defaultClient, "", func(string) agent.Agent { return nil })
	if client, _, ok := s.route(CronJob{}); !ok || client != defaultClient {
		t.Fatal("jobs without a bot must use the default client")
	}
	s.SetRouteResolver(func(botID string) (*ilink.Client, func(string) agent.Agent, bool) {
		if botID != "bot-b" {
			return nil, nil, false
		}
		return otherClient, func(string) agent.Agent { return nil }, true
	})
	if client, _, ok := s.route(CronJob{BotID: "bot-b"}); !ok || client != otherClient {
		t.Fatal("job must run through the client of the account that created it")
	}
	if client, _, ok := s.route(CronJob{BotID: "bot-z"}); ok || client != nil {
		t.Fatal("unknown bot must fail closed")
	}
}
