package messaging

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// B7-lite 接线针：handler 必须把本轮档位经 ctx 传给 agent（否则 dump 缺 budget_class）。
func TestHandlerPassesBudgetClassIntoContext(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "handler.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	withClass := 0
	assignOK := false
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithBudgetClass" {
				withClass++
				if len(node.Args) != 2 {
					t.Fatalf("WithBudgetClass 参数数 = %d, want 2", len(node.Args))
				}
				if id, ok := node.Args[1].(*ast.Ident); !ok || id.Name != "budgetClass" {
					t.Fatalf("WithBudgetClass 第 2 参不是 budgetClass（档位必须与快照封顶同源）")
				}
			}
		case *ast.AssignStmt:
			if len(node.Lhs) != 1 || len(node.Rhs) != 1 {
				return true
			}
			lhs, ok := node.Lhs[0].(*ast.Ident)
			if !ok || lhs.Name != "budgetClass" {
				return true
			}
			call, ok := node.Rhs[0].(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "snapshotClassForMessage" {
				assignOK = true
			}
		}
		return true
	})
	if withClass != 1 {
		t.Fatalf("handler.go 里 agent.WithBudgetClass 调用点 = %d, want 1", withClass)
	}
	if !assignOK {
		t.Fatal("budgetClass 必须来自 snapshotClassForMessage（同一判据只算一次）")
	}
}

// P2-8 探针 1：搜索摘要长度回归（auto_search 调用点，截断语义从 n+1 改为 ≤n 后仍守 700）。
func TestAutoSearchDigestHonors700(t *testing.T) {
	stub := &proactiveStub{reply: strings.Repeat("事", 800)}
	out := autoSearchDigest(context.Background(), stub, "问题", agent.DeepSearchBundle{})
	if n := utf8.RuneCountInString(out); n != 700 {
		t.Fatalf("搜索摘要 = %d rune, want 700（≤n 语义应正好 699 字+…）", n)
	}
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("搜索摘要应以省略号收尾: %q", out[len(out)-5:])
	}
}

// P2-8 探针 2：人生块字段长度回归（lifeSocialView 的 obligation／private_text 均 ≤40）。
func TestLifeViewFieldsHonor40(t *testing.T) {
	h, db := newLifeHandler(t)
	userID := "account:1/user:b7lite-life"
	saveLifeProfile(t, db, userID, "comfortable")
	long := strings.Repeat("她", 100)
	if err := db.ReplaceLifeSocialTies(1, userID, []store.LifeSocialTie{
		{Name: "小磷", Role: "朋友", Closeness: 80, Obligation: long, ObligationAt: time.Now().Add(2 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: long, Visibility: "close"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "知己"}); err != nil {
		t.Fatal(err)
	}
	view := h.lifeSocialView(1, userID, time.Now())
	for name, field := range map[string]string{"obligation": view.Obligation, "private_text": view.PrivateText} {
		if field == "" {
			t.Fatalf("%s 丢失（夹具未命中关系档）", name)
		}
		if n := utf8.RuneCountInString(field); n != 40 {
			t.Fatalf("%s = %d rune, want 40（cap 40 的 ≤n 语义）: %q", name, n, field)
		}
	}
}
