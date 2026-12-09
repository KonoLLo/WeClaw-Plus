package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func p122NoopEnsureUser(t *testing.T) {
	t.Helper()
	original := accountEnsureUser
	accountEnsureUser = func(int64) error { return nil }
	t.Cleanup(func() { accountEnsureUser = original })
}

func p122Account(t *testing.T, db *store.DB, botID string) store.Account {
	t.Helper()
	account, err := db.RegisterAccount(botID, "wx-"+botID, botID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func p122Provider(t *testing.T, db *store.DB, vault *secrets.Vault, accountID int64, providerID, endpoint, key, model string) {
	t.Helper()
	if key != "" {
		material, err := vault.Encrypt(accountID, providerID, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetAccountSecret(accountID, providerID, material); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.UpsertAccountProvider(accountID, providerID, endpoint, provider.ProtocolOpenAI, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddAccountModel(accountID, providerID, model, model, "manual"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountModelSelection(accountID, providerID, model); err != nil {
		t.Fatal(err)
	}
}

func p122OpenAIReply(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + text + `"},"finish_reason":"stop"}]}`))
}

// 账号路径启用 fallback 后，503 必须换到本账号自己的备用 provider 并重发成功；
// 备用请求的 Authorization 必须是该账号的 key，不是全局 legacy key。
func TestP122AccountPathFallbackSwitchesOn503AndUsesOwnKey(t *testing.T) {
	p122NoopEnsureUser(t)
	mgr, db, vault := newRuntimeTestManager(t)
	account := p122Account(t, db, "bot-fallback")

	var primaryCalls int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer primary.Close()

	authCh := make(chan string, 1)
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case authCh <- r.Header.Get("Authorization"):
		default:
		}
		p122OpenAIReply(w, "fallback ok")
	}))
	defer fallback.Close()

	p122Provider(t, db, vault, account.ID, "gemini", primary.URL, "acct-gemini-key", "gemini-own")
	p122Provider(t, db, vault, account.ID, "glm", fallback.URL, "acct-glm-key", "glm-own")

	ag := mgr.createAgent(context.Background(), account, "gemini")
	if _, ok := ag.(*agent.RoutingAgent); !ok {
		t.Fatalf("账号路径没有挂上降级路由：%T", ag)
	}
	conversationID := "account-fallback-user"
	if _, err := ag.Chat(context.Background(), conversationID, "hello"); err == nil {
		t.Fatal("主 provider 503 时必须返回 FallbackRequiredError")
	} else {
		var fallbackErr *agent.FallbackRequiredError
		if !errors.As(err, &fallbackErr) {
			t.Fatalf("503 没进入降级审批：%v", err)
		}
	}
	if atomic.LoadInt32(&primaryCalls) == 0 {
		t.Fatal("主 provider 没有被调用（夹具失效）")
	}

	resolver, ok := ag.(interface {
		ResolveFallback(context.Context, string, string, string) (string, error)
	})
	if !ok {
		t.Fatal("agent 不支持 ResolveFallback")
	}
	reply, err := resolver.ResolveFallback(context.Background(), conversationID, "switch", "glm")
	if err != nil || reply != "fallback ok" {
		t.Fatalf("切到备用 provider 后重发失败：reply=%q err=%v", reply, err)
	}
	select {
	case auth := <-authCh:
		if auth != "Bearer acct-glm-key" {
			t.Fatalf("备用请求没用本账号 glm key：%q", auth)
		}
		if strings.Contains(auth, "global-key") {
			t.Fatalf("备用请求借了全局 legacy key：%q", auth)
		}
	default:
		t.Fatal("备用 provider 没收到重发请求")
	}
}

// 空备用集：只有主 provider 时必须留在主 agent，不许静默借别的账号。
func TestP122AccountPathEmptyFallbackStaysPrimaryAndDoesNotBorrow(t *testing.T) {
	p122NoopEnsureUser(t)
	mgr, db, vault := newRuntimeTestManager(t)
	account := p122Account(t, db, "bot-empty")

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer primary.Close()
	var otherCalls int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&otherCalls, 1)
		p122OpenAIReply(w, "other account")
	}))
	defer other.Close()

	p122Provider(t, db, vault, account.ID, "gemini", primary.URL, "acct-gemini-key", "gemini-own")
	otherAccount := p122Account(t, db, "bot-other")
	p122Provider(t, db, vault, otherAccount.ID, "glm", other.URL, "other-account-key", "glm-own")

	seen := captureLog(t)
	ag := mgr.createAgent(context.Background(), account, "gemini")
	if _, ok := ag.(*agent.RoutingAgent); ok {
		t.Fatal("备用集为空时不应构造 RoutingAgent")
	}
	if _, err := ag.Chat(context.Background(), "account-empty-user", "hello"); err == nil {
		t.Fatal("主 provider 503 时应返回错误")
	} else {
		var fallbackErr *agent.FallbackRequiredError
		if errors.As(err, &fallbackErr) {
			t.Fatalf("备用集为空时不应进入降级审批：%v", err)
		}
	}
	if atomic.LoadInt32(&otherCalls) != 0 {
		t.Fatal("空备用集却调用了别的账号 provider（跨账号借 Key）")
	}
	want := `[agent] no fallback configured (agent="gemini", account_id=` + strconv.FormatInt(account.ID, 10) + `, providers=1)`
	if !strings.Contains(seen(), want) {
		t.Fatalf("空集必须留 no fallback 行；要 %q，实得：\n%s", want, seen())
	}
}

// 备用 provider 存在但没有本账号 key：必须跳过并留日志，不能回落到主 Key。
func TestP122AccountPathFallbackSkipsProviderWithoutOwnKey(t *testing.T) {
	p122NoopEnsureUser(t)
	mgr, db, vault := newRuntimeTestManager(t)
	account := p122Account(t, db, "bot-nokey")

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer primary.Close()
	var otherCalls int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&otherCalls, 1)
		p122OpenAIReply(w, "should not be called")
	}))
	defer other.Close()

	p122Provider(t, db, vault, account.ID, "gemini", primary.URL, "acct-gemini-key", "gemini-own")
	p122Provider(t, db, vault, account.ID, "glm", other.URL, "", "glm-own")

	seen := captureLog(t)
	ag := mgr.createAgent(context.Background(), account, "gemini")
	if _, ok := ag.(*agent.RoutingAgent); ok {
		t.Fatal("备用 provider 没有本账号 key 时不应构造 RoutingAgent")
	}
	if _, err := ag.Chat(context.Background(), "account-nokey-user", "hello"); err == nil {
		t.Fatal("主 provider 503 时应返回错误")
	}
	if atomic.LoadInt32(&otherCalls) != 0 {
		t.Fatal("无 key 的备用 provider 仍被调用（疑似回落到主 Key）")
	}
	want := `[agent] account fallback skipped (account_id=` + strconv.FormatInt(account.ID, 10) + `, provider="glm"): no usable key/model`
	if !strings.Contains(seen(), want) {
		t.Fatalf("无 key 的备用 provider 必须显式跳过；要 %q，实得：\n%s", want, seen())
	}
}
