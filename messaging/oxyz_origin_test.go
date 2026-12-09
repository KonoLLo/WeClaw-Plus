package messaging

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type originExtractStub struct {
	mu    sync.Mutex
	calls int
	failN int
	reply string
}

func (s *originExtractStub) Chat(context.Context, string, string) (string, error) { return "", nil }
func (s *originExtractStub) ResetSession(context.Context, string) (string, error) { return "", nil }
func (s *originExtractStub) Info() agent.AgentInfo                                { return agent.AgentInfo{} }
func (s *originExtractStub) SetCwd(string)                                        {}

func (s *originExtractStub) ChatClean(context.Context, string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls <= s.failN {
		return "", fmt.Errorf("模型抖动")
	}
	return s.reply, nil
}

func (s *originExtractStub) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func waitForOriginCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("条件在 %s 内未满足", timeout)
}

func newOriginRetryEnv(t *testing.T, user string, stub *originExtractStub) (*Handler, *store.DB, string) {
	t.Helper()
	h, db, _ := newSnapshotHandler(t)
	userID := store.ScopedUserID(1, user)
	h.SetDefaultAgent("origin-stub", stub)
	h.SetPersona(func() string {
		return "她是一只高冷的鲸鱼娘，嘴硬心软，怕缺水。"
	}, func(string) error { return nil })
	return h, db, userID
}

// 失败后必须能重试：一次性 latch 会让这个用户永久没有原点。
func TestEnsureOriginRetriesAfterExtractFailure(t *testing.T) {
	stub := &originExtractStub{
		failN: 1,
		reply: `{"base":"高冷","traits":["嘴硬心软"],"race":"鲸鱼娘","weakness":"缺水","anchors":["绝不提分手"]}`,
	}
	h, db, userID := newOriginRetryEnv(t, "wx-origin-retry", stub)
	old := oxyzOriginRetryCooldown
	oxyzOriginRetryCooldown = 0
	defer func() { oxyzOriginRetryCooldown = old }()

	h.ensureOriginFromPersona(userID)
	// 等的是**终态读数**（库里有没有这一行），不是模型调用次数：按 calls 等待在 -race 下会
	// 先返回、写库还没落，读回来是"没有"（假红）。
	waitForOriginCondition(t, 2*time.Second, func() bool {
		_, ok, _ := db.GetAgentOrigin(1, userID)
		return ok
	})
	if stub.Calls() < 1 {
		t.Fatalf("提炼一次都没发起，calls=%d", stub.Calls())
	}
	// 批 13B R-7：提炼失败不再"什么都不落"，而是落一份**静态兜底 origin**（带 derived=static 标记），
	// 让"账号连身份都没有"不再发生；下一次冷却过后仍会补一次真提炼（下面第二段）。
	fallback, ok, err := db.GetAgentOrigin(1, userID)
	if err != nil || !ok {
		t.Fatal("提取失败时应落静态兜底 origin")
	}
	if !isStaticOrigin(fallback) {
		t.Fatalf("兜底 origin 必须带静态标记：%+v", fallback)
	}

	h.ensureOriginFromPersona(userID)
	waitForOriginCondition(t, 2*time.Second, func() bool {
		origin, ok, _ := db.GetAgentOrigin(1, userID)
		return ok && !isStaticOrigin(origin)
	})
	if stub.Calls() != 2 {
		t.Fatalf("失败后应重试一次，calls=%d", stub.Calls())
	}
	origin, ok, err := db.GetAgentOrigin(1, userID)
	if err != nil || !ok || origin.RawInput == "" {
		t.Fatalf("重试成功后应落库: %+v ok=%v err=%v", origin, ok, err)
	}
}

// 冷却内的重复消息不重新发起 40 秒模型调用。
func TestEnsureOriginRespectsRetryCooldown(t *testing.T) {
	stub := &originExtractStub{failN: 100}
	h, _, userID := newOriginRetryEnv(t, "wx-origin-cooldown", stub)
	old := oxyzOriginRetryCooldown
	oxyzOriginRetryCooldown = time.Hour
	defer func() { oxyzOriginRetryCooldown = old }()

	h.ensureOriginFromPersona(userID)
	waitForOriginCondition(t, 2*time.Second, func() bool { return stub.Calls() >= 1 })
	h.ensureOriginFromPersona(userID)
	time.Sleep(150 * time.Millisecond)
	if stub.Calls() != 1 {
		t.Fatalf("冷却内不应重试，calls=%d", stub.Calls())
	}
}

// 原点与当前素材逐字一致时不调模型（避免每条消息一次 40 秒提取）。
// 批 13B R-3 把这根的判据从"origin 存在即跳过"改成"origin 与当前 persona 一致才跳过"——
// 前者正是"改人设半生效"的 P0 根因。
func TestEnsureOriginSkipsWhenOriginExists(t *testing.T) {
	stub := &originExtractStub{reply: `{"base":"高冷"}`}
	h, db, userID := newOriginRetryEnv(t, "wx-u", stub)
	origin, ok, err := db.GetAgentOrigin(1, userID)
	if err != nil || !ok {
		t.Fatalf("夹具原点没落库: ok=%v err=%v", ok, err)
	}
	origin.RawInput = strings.TrimSpace(h.personaMaterial())
	if err := db.SaveAgentOrigin(1, userID, origin, "test"); err != nil {
		t.Fatal(err)
	}
	h.ensureOriginFromPersona(userID)
	time.Sleep(150 * time.Millisecond)
	if stub.Calls() != 0 {
		t.Fatalf("原点与素材一致时不应调用模型，calls=%d", stub.Calls())
	}
}
