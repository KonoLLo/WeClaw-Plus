package messaging

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// P0-12 ①：persona 被改短到不足 origin 原文 1/3 时，不得重抽、不得落静态兜底、不得改写库。
// 摘掉这道门 ⇒ stub.Calls()>0 或 origin 被覆盖 ⇒ 本用例红。
func TestP012ConflictGateBlocksShortPersona(t *testing.T) {
	stub := &originExtractStub{reply: `{"base":"高冷"}`}
	h, db, userID := newSnapshotHandler(t)
	h.SetDefaultAgent("origin-stub", stub)
	long := strings.Repeat("旧", 2267)
	short := strings.Repeat("短", 15)
	h.SetPersona(func() string { return short }, func(string) error { return nil })
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		RawInput: long, BaseTags: `{"base":"旧"}`, WorldDict: `{}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	before, ok, err := db.GetAgentOrigin(1, userID)
	if err != nil || !ok {
		t.Fatalf("夹具 origin 未落库: ok=%v err=%v", ok, err)
	}
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldWriter)

	h.ensureOriginFromPersona(userID)
	time.Sleep(150 * time.Millisecond)

	if got := stub.Calls(); got != 0 {
		t.Fatalf("短素材不得触发重抽，calls=%d", got)
	}
	after, ok, err := db.GetAgentOrigin(1, userID)
	if err != nil || !ok {
		t.Fatalf("origin 读回失败: ok=%v err=%v", ok, err)
	}
	if after.Version != before.Version || after.RawInput != long {
		t.Fatalf("冲突门未挡住写库：version %d→%d，raw 长度 %d→%d",
			before.Version, after.Version, len([]rune(before.RawInput)), len([]rune(after.RawInput)))
	}
	if !strings.Contains(logs.String(), "IDENTITY_SOURCE_CONFLICT") {
		t.Fatalf("缺 IDENTITY_SOURCE_CONFLICT 打点：%q", logs.String())
	}
}

// P0-12 ②：等长正对照——persona 与 raw 逐字一致时仍走原来的“已同步”早退，不被冲突门误挡。
func TestP012EqualPersonaKeepsSyncedPath(t *testing.T) {
	stub := &originExtractStub{reply: `{"base":"新"}`}
	h, db, userID := newSnapshotHandler(t)
	h.SetDefaultAgent("origin-stub", stub)
	persona := strings.Repeat("同", 120)
	h.SetPersona(func() string { return persona }, func(string) error { return nil })
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		RawInput: persona, BaseTags: `{"base":"旧"}`, WorldDict: `{}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldWriter)

	h.ensureOriginFromPersona(userID)
	time.Sleep(100 * time.Millisecond)

	if got := stub.Calls(); got != 0 {
		t.Fatalf("等长且一致应早退，calls=%d", got)
	}
	if strings.Contains(logs.String(), "IDENTITY_SOURCE_CONFLICT") {
		t.Fatalf("等长正对照被冲突门误挡：%q", logs.String())
	}
}

// P0-12 ② 的第二面：等长但内容不同 ⇒ 冲突门不应触发，原有重抽路径必须还活着。
func TestP012EqualLengthDifferentPersonaStillReextracts(t *testing.T) {
	stub := &originExtractStub{reply: `{"base":"新"}`}
	h, db, userID := newSnapshotHandler(t)
	h.SetDefaultAgent("origin-stub", stub)
	persona := strings.Repeat("新", 120)
	h.SetPersona(func() string { return persona }, func(string) error { return nil })
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		RawInput: strings.Repeat("旧", 120), BaseTags: `{"base":"旧"}`, WorldDict: `{}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	old := oxyzOriginRetryCooldown
	oxyzOriginRetryCooldown = 0
	defer func() { oxyzOriginRetryCooldown = old }()

	h.ensureOriginFromPersona(userID)
	waitForOriginCondition(t, 2*time.Second, func() bool { return stub.Calls() >= 1 })
}

// P0-12 ③：冷却键的参数顺序必须是 (accountID, userID, persona)，且生产调用点也照此传。
// 函数本体的单测不算；这里钉的是 oxyz_origin.go 里两处生产调用。
func TestP012OriginAttemptKeyArgOrder(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "oxyz_origin.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"accountID", "userID", "persona"}
	calls := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, ok := call.Fun.(*ast.Ident)
		if !ok || ident.Name != "originAttemptKey" {
			return true
		}
		calls++
		if len(call.Args) != 3 {
			t.Fatalf("originAttemptKey 参数数=%d，want 3", len(call.Args))
		}
		for i, arg := range call.Args {
			argIdent, ok := arg.(*ast.Ident)
			if !ok || argIdent.Name != want[i] {
				t.Fatalf("originAttemptKey 第 %d 参不是 %s（实际 %T）", i+1, want[i], arg)
			}
		}
		return true
	})
	if calls != 2 {
		t.Fatalf("生产调用点=%d，want 2（Load/Store 各一）", calls)
	}
}
