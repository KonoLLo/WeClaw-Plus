package messaging

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/config"
)

// P1-28：快照读数必须能说出“哪一段被丢/被截”，包括 effect.* 无 cap 的尾部硬切形状。
func TestSnapshotStatsReportDropsAndHardCut(t *testing.T) {
	parts := []snapPart{
		{name: "O", text: "O:鲸鱼娘", priority: 95, order: 10, hard: true},
		{name: "Z:今天", text: strings.Repeat("甲", 100), priority: 65, order: 80},
		{name: "X:关系", text: "X:关系", priority: 75, order: 60},
	}
	out, stats := assembleSnapshot(parts, 30, 30)
	if n := utf8.RuneCountInString(out); n != stats.runes || n > 30 {
		t.Fatalf("runes=%d stats=%d out=%d（都须 ≤30 且一致）", n, stats.runes, n)
	}
	if strings.Join(stats.dropped, ",") != "Z:今天" {
		t.Fatalf("dropped = %v, want [Z:今天]", stats.dropped)
	}
	if len(stats.truncated) != 0 {
		t.Fatalf("truncated = %v, want 空（大段整段丢，不截半句）", stats.truncated)
	}
	if stats.parts != 3 || stats.cap != 30 || stats.hardCut {
		t.Fatalf("stats 头 = %+v", stats)
	}

	// effect.* 无 cap：硬段自身越顶 ⇒ 尾部硬切必须标出来，runes 正好等于 cap。
	hard := []snapPart{
		{name: "O", text: "O:鲸", priority: 95, order: 10, hard: true},
		{name: "effect:state", text: "S:" + strings.Repeat("丙", 100), priority: 88, order: 25, hard: true},
	}
	cut, cutStats := assembleSnapshot(hard, 40, 40)
	if !cutStats.hardCut {
		t.Fatalf("硬段越顶必须标 hard_cut=true：%+v", cutStats)
	}
	if cutStats.runes != 40 {
		t.Fatalf("runes = %d, want 40（硬切到封顶）", cutStats.runes)
	}
	if strings.Join(cutStats.dropped, ",") != "effect:state" {
		t.Fatalf("dropped = %v, want [effect:state]", cutStats.dropped)
	}
	if !strings.Contains(cut, "O:鲸") {
		t.Fatalf("硬切不能吃掉前面的硬段: %q", cut)
	}
}

// 统一读数行的字面量形状（改字段/改顺序 ⇒ 红）。
func TestSnapshotReadoutLineLiteral(t *testing.T) {
	stats := snapStats{wired: true, runes: 296, cap: 300, parts: 7, dropped: []string{"Z:心里", "X:关系"}}
	want := "[snapshot] account_id=3 user_id=account:3/user:wx-u class=chat wired=true kept=30 fetched=381 cap=30 max_history=15 snap_runes=296 snap_hard=300 snap_parts=7 dropped=Z:心里,X:关系 truncated=- hard_cut=false"
	if got := snapshotReadoutLine(3, "account:3/user:wx-u", snapshotClassDaily, 30, 381, 30, 15, stats, true); got != want {
		t.Fatalf("读数行不符：\n got %s\nwant %s", got, want)
	}
}

type noHistoryAgent struct{}

// P1-28b：两条早退路径都必须显式 wired=false，不能靠“读数全 0”让人猜。
func TestSnapshotWiredMarker(t *testing.T) {
	// ① usage 缺失 ⇒ oxyzSnapshotWithEffect 早退，wired 必须为 false。
	h := NewHandler(nil, nil)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	_, stats := h.oxyzSnapshotWithEffect("wx-u", "在忙", chainTurnEffect{}, snapshotClassDaily)
	if stats.wired {
		t.Fatalf("usage=nil 早退必须 wired=false：%+v", stats)
	}
	line := snapshotReadoutLine(1, "wx-u", snapshotClassDaily, 0, 0, 0, 0, stats, false)
	if !strings.Contains(line, "wired=false") {
		t.Fatalf("早退读数行缺未接标记：%s", line)
	}

	// ② 不实现 HistoryStats 的假 agent ⇒ historyOK=false，行里同样必须未接。
	_, _, _, _, ok := snapshotHistoryStats(noHistoryAgent{}, "wx-u")
	if ok {
		t.Fatal("不实现 HistoryStats 的 agent 不得被判为可读")
	}
	wiredStats := snapStats{wired: true}
	if snapshotWired(ok, wiredStats) {
		t.Fatal("历史读数不可读时整体必须判未接")
	}
	line = snapshotReadoutLine(1, "wx-u", snapshotClassDaily, 0, 0, 0, 0, wiredStats, snapshotWired(ok, wiredStats))
	if !strings.Contains(line, "wired=false") {
		t.Fatalf("假 agent 读数行缺未接标记：%s", line)
	}
	// 正对照：两条链路都通时才允许 wired=true。
	if !snapshotWired(true, wiredStats) {
		t.Fatal("两条链路都通时必须 wired=true")
	}
}

// 接线针：handler 必须把读数行打出来（摘掉 log.Printf ⇒ 红）。
func TestHandlerLogsSnapshotReadout(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "handler.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	logged := 0
	formatted := 0
	wiredCalls := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "snapshotReadoutLine" {
			formatted++
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "snapshotWired" {
			wiredCalls++
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == "Printf" && len(call.Args) > 1 {
			for _, arg := range call.Args[1:] {
				inner, ok := arg.(*ast.CallExpr)
				if !ok {
					continue
				}
				if id, ok := inner.Fun.(*ast.Ident); ok && id.Name == "snapshotReadoutLine" {
					logged++
				}
			}
		}
		return true
	})
	if formatted != 1 || logged != 1 || wiredCalls != 1 {
		t.Fatalf("snapshotReadoutLine 调用=%d，其中被 log.Printf 输出=%d，snapshotWired 调用=%d，want 1/1/1", formatted, logged, wiredCalls)
	}
}
