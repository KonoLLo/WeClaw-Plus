// Command archcheck 是闸门①的量具：找出"生产零调用"的符号。
//
// 口径（评审闸门①）：非测试命中只剩"函数定义行 + 注释行" = 零生产调用。
// 本工具用 go/types 求真实引用（注释天然不在 AST 引用里），并按
// (包, receiver 类型, 方法名) 三元组统计，避免"同名不同类型互相顶替"。
//
// 自证（§5.0）：
//   - canary 正对照：testdata/canary 里的符号故意不接线，必须被判死代码；
//   - 反向正对照：--expect-alive 里的符号必须有生产引用，被判死即假阳。
//     两者任一失败 ⇒ 退出码 2，表示"量具失效"，不得用它宣布全绿。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

type symKey struct {
	Pkg  string
	Recv string
	Name string
}

func (k symKey) String() string {
	if k.Recv == "" {
		return k.Pkg + "." + k.Name
	}
	return k.Pkg + "." + k.Recv + "." + k.Name
}

type def struct {
	Key       symKey
	File      string
	Line      int
	RecvNamed *types.Named
	Goos      string
	PkgID     string
}

type use struct {
	File   string
	Line   int
	InTest bool
}

type scanResult struct {
	defs map[symKey]*def
	uses map[symKey]map[string]*use // 去重键：file:line
	// 接口索引按 GOOS 分开：不同 GOOS 各加载一份类型实例，跨实例做
	// types.Implements 会恒为 false（类型标识不同），混在一起会把
	// "接口可达" 全部判成假阳。
	ifaces map[string]ifaceIndex
	goos   string
	errs   []string
}

// ifaceInfo 是一个接口类型及其可读名字。匿名接口没有名字，用位置标识。
// pkgID 记录它来自哪个包实例（Tests:true 时同一路径会有 [test] 变体实例）。
type ifaceInfo struct {
	it    *types.Interface
	name  string
	pkgID string
}

// ifaceIndex 按方法名分桶，避免对每个零引用方法遍历全部接口。
type ifaceIndex map[string][]ifaceInfo

type report struct {
	Root          string   `json:"root"`
	Dead          []string `json:"dead"`
	TestOnly      []string `json:"test_only"`
	Iface         []string `json:"iface_reachable"`
	AliveCount    int      `json:"alive_count"`
	CanaryDead    []string `json:"canary_dead"`
	CanaryIface   []string `json:"canary_iface"`
	CanaryMiss    []string `json:"canary_missed"`
	CanarySkipped bool     `json:"canary_skipped"`
	FalsePos      []string `json:"false_positives"`
	ExpectIface   []string `json:"expect_iface_ok"`
	LoadErrs      []string `json:"load_errors"`
	Explain       []string `json:"explain,omitempty"`
}

const loadMode = packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
	packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps

func main() {
	root := flag.String("root", ".", "module root")
	canaryDir := flag.String("canary", "", "canary package dir (absolute or relative to cwd); empty = skip self-proof (run is then TOOL-INVALID)")
	canaryTag := flag.String("canary-tag", "archcheck_canary", "build tag that enables the canary package")
	expectAlive := flag.String("expect-alive", "", "comma separated symbol names that MUST have direct production references (dead/test_only/iface_reachable all count as false positive)")
	expectIface := flag.String("expect-iface", "", "comma separated symbol names that MUST be judged iface_reachable")
	explain := flag.String("explain", "", "print the judgement path for every symbol with this name")
	goosList := flag.String("goos", "windows,linux,darwin", "GOOS values to scan and merge (platform-specific files)")
	selfcheck := flag.Bool("selfcheck", false, "print only assertions and counts")
	scanImportsOnly := flag.Bool("scan-imports-only", false, "only print module-internal import edges (out + reverse) and exit")
	jsonOut := flag.String("json", "", "write full result as JSON to this path")
	flag.Parse()

	if *scanImportsOnly {
		ir, err := scanImports(*root, splitList(*goosList))
		if err != nil {
			fmt.Fprintf(os.Stderr, "archcheck: %v\n", err)
			os.Exit(2)
		}
		if *jsonOut != "" {
			blob, err := json.MarshalIndent(ir, "", "  ")
			if err != nil {
				fmt.Fprintf(os.Stderr, "archcheck: json: %v\n", err)
				os.Exit(2)
			}
			if err := os.WriteFile(*jsonOut, blob, 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "archcheck: write json: %v\n", err)
				os.Exit(2)
			}
		}
		printImportReport(ir)
		return
	}

	rep, err := run(*root, *canaryDir, *canaryTag, splitList(*expectAlive), splitList(*expectIface), *explain, splitList(*goosList))
	if err != nil {
		fmt.Fprintf(os.Stderr, "archcheck: %v\n", err)
		os.Exit(2)
	}
	if *jsonOut != "" {
		blob, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "archcheck: json: %v\n", err)
			os.Exit(2)
		}
		if err := os.WriteFile(*jsonOut, blob, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "archcheck: write json: %v\n", err)
			os.Exit(2)
		}
	}

	if rep.CanarySkipped {
		fmt.Println("canary: SKIPPED(未自证)")
	}
	fmt.Printf("root=%s alive=%d dead=%d test_only=%d iface_reachable=%d\n",
		rep.Root, rep.AliveCount, len(rep.Dead), len(rep.TestOnly), len(rep.Iface))
	if len(rep.LoadErrs) > 0 {
		fmt.Printf("load_errors=%d\n", len(rep.LoadErrs))
		for i, e := range rep.LoadErrs {
			if i >= 5 {
				fmt.Printf("  ... %d more\n", len(rep.LoadErrs)-5)
				break
			}
			fmt.Printf("  %s\n", e)
		}
	}
	if !*selfcheck {
		printList("DEAD (prod=0 test=0)", rep.Dead)
		printList("TEST-ONLY (prod=0 test>0)", rep.TestOnly)
		printList("IFACE-REACHABLE (prod=0, 实现接口, 需人工确认)", rep.Iface)
	}
	if !rep.CanarySkipped {
		fmt.Printf("canary: caught=%d iface=%d missed=%d\n", len(rep.CanaryDead), len(rep.CanaryIface), len(rep.CanaryMiss))
		for _, s := range rep.CanaryDead {
			fmt.Printf("  caught %s\n", s)
		}
		for _, s := range rep.CanaryIface {
			fmt.Printf("  iface %s\n", s)
		}
		for _, s := range rep.CanaryMiss {
			fmt.Printf("  MISSED %s\n", s)
		}
	}
	fmt.Printf("expect-alive: false_positives=%d\n", len(rep.FalsePos))
	for _, s := range rep.FalsePos {
		fmt.Printf("  FALSE-POSITIVE %s\n", s)
	}
	fmt.Printf("expect-iface: ok=%d\n", len(rep.ExpectIface))
	for _, s := range rep.ExpectIface {
		fmt.Printf("  iface-ok %s\n", s)
	}
	for _, s := range rep.Explain {
		fmt.Printf("explain %s\n", s)
	}

	if len(rep.CanaryMiss) > 0 || len(rep.FalsePos) > 0 || rep.CanarySkipped {
		fmt.Println("RESULT: TOOL-INVALID (量具自证失败，不得据此宣布全绿)")
		os.Exit(2)
	}
	if len(rep.Dead) > 0 || len(rep.TestOnly) > 0 {
		fmt.Println("RESULT: RED")
		os.Exit(1)
	}
	fmt.Println("RESULT: GREEN")
}

func printList(title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Printf("%s: %d\n", title, len(items))
	for _, s := range items {
		fmt.Printf("  %s\n", s)
	}
}

// symName 从 "pkg.Recv.Name  [file:line]  via X" 里取出最后一段方法名。
func symName(label string) string {
	name := label
	if i := strings.Index(name, "  ["); i >= 0 {
		name = name[:i]
	}
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// expectsIface 判断 canary 标签里的符号是否"期望被判 iface_reachable"。
// 约定：方法名以 archcheckIface 开头。
func expectsIface(label string) bool {
	return strings.HasPrefix(symName(label), "archcheckIface")
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// resolveCanary 把 canary 目录解析成 (模块根, 包 pattern)。canary 与 -root
// 解耦：给绝对路径（或相对当前工作目录的路径），从它向上找 go.mod 当模块根。
func resolveCanary(dir string) (string, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", "", fmt.Errorf("canary dir not found: %s", abs)
	}
	root := abs
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			return "", "", fmt.Errorf("no go.mod above %s", abs)
		}
		root = parent
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return "", "", err
	}
	return root, "./" + filepath.ToSlash(rel), nil
}

func run(root, canaryDir, canaryTag string, expectAlive, expectIface []string, explain string, goosList []string) (*report, error) {
	rep := &report{Root: root}
	main, err := scan(root, "./...", nil, goosList)
	if err != nil {
		return nil, err
	}
	rep.LoadErrs = append(rep.LoadErrs, main.errs...)
	dead, testOnly, iface, alive := classify(main)
	rep.Dead, rep.TestOnly, rep.Iface, rep.AliveCount = dead, testOnly, iface, len(alive)

	if explain != "" {
		rep.Explain = explainSymbol(main, explain)
	}

	if canaryDir == "" {
		// 未自证的读数不能当闸门依据：判 v1 时把自证关掉是唯一不报错的跑法，
		// 必须显式标出来并判 TOOL-INVALID。
		rep.CanarySkipped = true
	} else {
		cRoot, cPattern, err := resolveCanary(canaryDir)
		if err != nil {
			return nil, fmt.Errorf("canary: %w", err)
		}
		cs, err := scan(cRoot, cPattern, []string{"-tags=" + canaryTag}, goosList)
		if err != nil {
			return nil, fmt.Errorf("canary: %w", err)
		}
		rep.LoadErrs = append(rep.LoadErrs, cs.errs...)
		cDead, cTestOnly, cIface, cAlive := classify(cs)
		for _, s := range cDead {
			if expectsIface(s) {
				rep.CanaryMiss = append(rep.CanaryMiss, s+" (期望 iface_reachable，被判 dead)")
			} else {
				rep.CanaryDead = append(rep.CanaryDead, s)
			}
		}
		for _, s := range cTestOnly {
			rep.CanaryMiss = append(rep.CanaryMiss, s+" (期望 dead，被判 test_only)")
		}
		for _, s := range cIface {
			if expectsIface(s) {
				rep.CanaryIface = append(rep.CanaryIface, s)
			} else {
				rep.CanaryMiss = append(rep.CanaryMiss, s+" (期望 dead，被判 iface_reachable)")
			}
		}
		for _, s := range cAlive {
			rep.CanaryMiss = append(rep.CanaryMiss, s+" (被判 alive)")
		}
		if len(cs.defs) == 0 {
			rep.CanaryMiss = append(rep.CanaryMiss, "canary 包里一个符号都没加载到")
		}
	}

	want := map[string]bool{}
	for _, n := range expectAlive {
		want[n] = true
	}
	// 存在性断言：符号必须真的被加载到。否则名字拼错也会"0 假阳"，
	// 那是假通过——量具必须能证明自己看见了目标。
	loaded := map[string]bool{}
	for k := range main.defs {
		loaded[k.Name] = true
	}
	for n := range want {
		if !loaded[n] {
			rep.FalsePos = append(rep.FalsePos, n+" (未加载到该符号，0 假阳属假通过)")
		}
	}
	// iface_reachable 也是 prod=0：只有直接生产引用才算"活"，否则 expect-alive
	// 会对接口可达的符号静默放过（SetKnowledgeTool 就吃过这个亏）。
	for _, s := range append(append(append([]string{}, rep.Dead...), rep.TestOnly...), rep.Iface...) {
		if want[symName(s)] {
			rep.FalsePos = append(rep.FalsePos, s)
		}
	}

	wantIface := map[string]bool{}
	for _, n := range expectIface {
		wantIface[n] = true
	}
	gotIface := map[string]bool{}
	for _, s := range rep.Iface {
		if n := symName(s); wantIface[n] {
			gotIface[n] = true
			rep.ExpectIface = append(rep.ExpectIface, s)
		}
	}
	for n := range wantIface {
		if !loaded[n] {
			rep.FalsePos = append(rep.FalsePos, n+" (未加载到该符号，0 假阳属假通过)")
			continue
		}
		if !gotIface[n] {
			rep.FalsePos = append(rep.FalsePos, n+" (期望 iface_reachable，实际未判)")
		}
	}
	sort.Strings(rep.Dead)
	sort.Strings(rep.TestOnly)
	sort.Strings(rep.Iface)
	sort.Strings(rep.CanaryDead)
	sort.Strings(rep.CanaryIface)
	sort.Strings(rep.CanaryMiss)
	sort.Strings(rep.FalsePos)
	return rep, nil
}

// scan 按 GOOS 逐个加载再合并。平台特定文件（如 //go:build linux）在单一
// GOOS 下不参与编译，它的引用会丢 ⇒ 假阳。合并取并集是安全方向：宁可少报，
// 不可误报。
func scan(root, pattern string, buildFlags, goosList []string) (*scanResult, error) {
	merged := newScanResult("")
	for _, goos := range goosList {
		cfg := &packages.Config{Mode: loadMode, Dir: root, Tests: true, BuildFlags: buildFlags}
		cfg.Env = append(os.Environ(), "GOOS="+goos)
		pkgs, err := packages.Load(cfg, pattern)
		if err != nil {
			return nil, fmt.Errorf("GOOS=%s: %w", goos, err)
		}
		mergeScan(merged, scanPkgs(pkgs, goos))
		merged.goos = goos
		if obj := types.Universe.Lookup("error"); obj != nil {
			if named, ok := obj.Type().(*types.Named); ok {
				if it, ok := named.Underlying().(*types.Interface); ok {
					merged.addIface(it, "error", "universe")
				}
			}
		}
	}
	return merged, nil
}

func newScanResult(goos string) *scanResult {
	return &scanResult{
		defs:   map[symKey]*def{},
		uses:   map[symKey]map[string]*use{},
		ifaces: map[string]ifaceIndex{},
		goos:   goos,
	}
}

func mergeScan(dst, src *scanResult) {
	for k, v := range src.defs {
		if _, ok := dst.defs[k]; !ok {
			dst.defs[k] = v
		}
	}
	for k, us := range src.uses {
		if dst.uses[k] == nil {
			dst.uses[k] = map[string]*use{}
		}
		for id, u := range us {
			dst.uses[k][id] = u
		}
	}
	for goos, idx := range src.ifaces {
		dst.ifaces[goos] = idx
	}
	seen := map[string]bool{}
	for _, e := range dst.errs {
		seen[e] = true
	}
	for _, e := range src.errs {
		if !seen[e] {
			dst.errs = append(dst.errs, e)
			seen[e] = true
		}
	}
}

func scanPkgs(pkgs []*packages.Package, goos string) *scanResult {
	res := newScanResult(goos)
	for _, p := range pkgs {
		for _, e := range p.Errors {
			res.errs = append(res.errs, e.Pos+": "+e.Msg)
		}
		if p.TypesInfo == nil || p.Fset == nil {
			continue
		}
		for _, f := range p.Syntax {
			pos := p.Fset.Position(f.Pos())
			if ast.IsGenerated(f) {
				continue
			}
			inTest := strings.HasSuffix(pos.Filename, "_test.go")
			collectDefs(p, f, pos.Filename, inTest, res)
			collectUses(p, f, pos.Filename, inTest, res)
		}
	}
	packages.Visit(pkgs, func(p *packages.Package) bool {
		if p.Types == nil {
			return true
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			named, ok := tn.Type().(*types.Named)
			if !ok {
				continue
			}
			it, ok := named.Underlying().(*types.Interface)
			if !ok {
				continue
			}
			label := name
			if named.Obj().Pkg() != nil {
				label = named.Obj().Pkg().Path() + "." + name
			}
			res.addIface(it, label, p.ID)
		}
		return true
	}, nil)
	return res
}

// addIface 按方法名把接口登记进当前 GOOS 的索引。
func (r *scanResult) addIface(it *types.Interface, label, pkgID string) {
	if it.NumMethods() == 0 {
		return
	}
	idx := r.ifaces[r.goos]
	if idx == nil {
		idx = ifaceIndex{}
		r.ifaces[r.goos] = idx
	}
	for i := 0; i < it.NumMethods(); i++ {
		name := it.Method(i).Name()
		idx[name] = append(idx[name], ifaceInfo{it: it, name: label, pkgID: pkgID})
	}
}

func collectDefs(p *packages.Package, f *ast.File, file string, inTest bool, res *scanResult) {
	if inTest {
		return
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name == nil {
			continue
		}
		if fn.Name.Name == "init" || fn.Name.Name == "main" {
			continue
		}
		obj, ok := p.TypesInfo.Defs[fn.Name].(*types.Func)
		if !ok {
			continue
		}
		key, recv, ok := keyOf(obj)
		if !ok {
			continue
		}
		res.defs[key] = &def{Key: key, File: file, Line: p.Fset.Position(fn.Pos()).Line, RecvNamed: recv, Goos: res.goos, PkgID: p.ID}
	}
}

func collectUses(p *packages.Package, f *ast.File, file string, inTest bool, res *scanResult) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.InterfaceType:
			// 匿名接口（var x interface{ Foo() }）不在任何包 scope 里，
			// 只靠遍历 scope 会漏掉它的实现者 ⇒ 假阳。
			if t := p.TypesInfo.TypeOf(x); t != nil {
				if it, ok := t.(*types.Interface); ok && it.NumMethods() > 0 {
					res.addIface(it, fmt.Sprintf("anonymous@%s:%d", filepath.Base(file), p.Fset.Position(x.Pos()).Line), p.ID)
				}
			}
		case *ast.Ident:
			obj := p.TypesInfo.Uses[x]
			if obj == nil {
				return true
			}
			key, _, ok := keyOf(obj)
			if !ok {
				return true
			}
			line := p.Fset.Position(x.Pos()).Line
			if res.uses[key] == nil {
				res.uses[key] = map[string]*use{}
			}
			res.uses[key][fmt.Sprintf("%s:%d", file, line)] = &use{File: file, Line: line, InTest: inTest}
		}
		return true
	})
}

// keyOf 把对象映射成 (包, receiver 类型, 方法名)；只收函数与方法。
func keyOf(obj types.Object) (symKey, *types.Named, bool) {
	fn, ok := obj.(*types.Func)
	if !ok {
		return symKey{}, nil, false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return symKey{}, nil, false
	}
	if sig.Recv() != nil {
		t := sig.Recv().Type()
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
		}
		named, ok := t.(*types.Named)
		if !ok || named.Obj().Pkg() == nil {
			return symKey{}, nil, false
		}
		return symKey{Pkg: named.Obj().Pkg().Path(), Recv: named.Obj().Name(), Name: fn.Name()}, named, true
	}
	if fn.Pkg() == nil {
		return symKey{}, nil, false // 内建函数
	}
	return symKey{Pkg: fn.Pkg().Path(), Name: fn.Name()}, nil, true
}

func classify(res *scanResult) (dead, testOnly, iface, alive []string) {
	for key, d := range res.defs {
		prod, test := 0, 0
		for _, u := range res.uses[key] {
			if u.InTest {
				test++
			} else {
				prod++
			}
		}
		label := fmt.Sprintf("%s  [%s:%d]", key.String(), filepath.Base(d.File), d.Line)
		switch {
		case prod > 0:
			alive = append(alive, label)
		case test > 0:
			testOnly = append(testOnly, label)
		default:
			if via, ok := ifaceReachable(d, res); ok {
				iface = append(iface, label+"  via "+via)
			} else {
				dead = append(dead, label)
			}
		}
	}
	return dead, testOnly, iface, alive
}

// ifaceReachable 判断一个零引用的方法是否实现了某个接口——接口方法常由
// 反射或接口变量调用（json.Unmarshaler、fmt.Stringer、sort.Interface…），
// 文本扫描找不到调用点，判死会是假阳。
// explainSymbol 打印某个符号的判定依据：引用点与接口可达性检查结果。
func explainSymbol(res *scanResult, name string) []string {
	var out []string
	for key, d := range res.defs {
		if key.Name != name {
			continue
		}
		prod, test := 0, 0
		var refs []string
		for _, u := range res.uses[key] {
			if u.InTest {
				test++
			} else {
				prod++
			}
			refs = append(refs, fmt.Sprintf("ref %s:%d test=%v", u.File, u.Line, u.InTest))
		}
		sort.Strings(refs)
		out = append(out, fmt.Sprintf("%s def=%s:%d pkgID=%s goos=%s prod=%d test=%d", key.String(), d.File, d.Line, d.PkgID, d.Goos, prod, test))
		out = append(out, refs...)
		if d.RecvNamed != nil {
			for _, cand := range res.ifaces[d.Goos][name] {
				ok := implements(d.RecvNamed, cand.it)
				out = append(out, fmt.Sprintf("iface[%s] %s pkgID=%s implements=%v complete=%v nmethods=%d", d.Goos, cand.name, cand.pkgID, ok, cand.it.Complete(), cand.it.NumMethods()))
				if !ok {
					ms := types.NewMethodSet(types.NewPointer(d.RecvNamed))
					for i := 0; i < cand.it.NumMethods(); i++ {
						want := cand.it.Method(i)
						wantSig := types.TypeString(want.Type(), nil)
						gotSig := "<missing>"
						for j := 0; j < ms.Len(); j++ {
							if ms.At(j).Obj().Name() == want.Name() {
								gotSig = types.TypeString(ms.At(j).Obj().Type(), nil)
								break
							}
						}
						out = append(out, fmt.Sprintf("  method %s want=%s got=%s", want.Name(), wantSig, gotSig))
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// implements 判断 t 是否实现 it。Tests:true 时同一包路径会加载出多个类型
// 实例（普通实例与 [test] 变体），跨实例做 types.Implements 恒为 false，
// 因此再退到签名文本比较。代价：不同包的同名同签名类型会被当成同一个，
// 方向是"宁可少报死代码"。
func implements(t *types.Named, it *types.Interface) bool {
	if types.Implements(t, it) || types.Implements(types.NewPointer(t), it) {
		return true
	}
	return implementsLoose(t, it) || implementsLoose(types.NewPointer(t), it)
}

func implementsLoose(t types.Type, it *types.Interface) bool {
	ms := types.NewMethodSet(t)
	for i := 0; i < it.NumMethods(); i++ {
		want, ok := it.Method(i).Type().(*types.Signature)
		if !ok {
			return false
		}
		found := false
		for j := 0; j < ms.Len(); j++ {
			got, ok := ms.At(j).Obj().Type().(*types.Signature)
			if !ok {
				continue
			}
			if ms.At(j).Obj().Name() == it.Method(i).Name() && sigEqualLoose(want, got) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// sigEqualLoose 只比参数与返回类型序列，不比参数名：接口声明常常省略参数名
// （ProbeModels(context.Context)），实现却带名字（ProbeModels(ctx context.Context)），
// 直接比较 types.TypeString 会恒不相等。
func sigEqualLoose(a, b *types.Signature) bool {
	if a.Variadic() != b.Variadic() {
		return false
	}
	return tupleEqual(a.Params(), b.Params()) && tupleEqual(a.Results(), b.Results())
}

func tupleEqual(a, b *types.Tuple) bool {
	if a.Len() != b.Len() {
		return false
	}
	for i := 0; i < a.Len(); i++ {
		if types.TypeString(a.At(i).Type(), nil) != types.TypeString(b.At(i).Type(), nil) {
			return false
		}
	}
	return true
}

func ifaceReachable(d *def, res *scanResult) (string, bool) {
	if d.RecvNamed == nil {
		return "", false
	}
	for _, cand := range res.ifaces[d.Goos][d.Key.Name] {
		if implements(d.RecvNamed, cand.it) {
			return cand.name, true
		}
	}
	return "", false
}

// importReport 是 -scan-imports-only 的产物：模块内部包的出边与反向边。
type importReport struct {
	Root     string              `json:"root"`
	Module   string              `json:"module"`
	Goos     []string            `json:"goos"`
	Packages []string            `json:"packages"`
	Out      map[string][]string `json:"out"`
	In       map[string][]string `json:"in"`
}

func modulePath(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module ")), nil
		}
	}
	return "", fmt.Errorf("no module line in %s", filepath.Join(root, "go.mod"))
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// scanImports 只取模块内 import 边，不做类型分析，所以不需要 canary 自证。
func scanImports(root string, goosList []string) (*importReport, error) {
	mod, err := modulePath(root)
	if err != nil {
		return nil, err
	}
	rep := &importReport{
		Root:   root,
		Module: mod,
		Goos:   goosList,
		Out:    map[string][]string{},
		In:     map[string][]string{},
	}
	seen := map[string]bool{}
	for _, goos := range goosList {
		cfg := &packages.Config{
			Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps | packages.NeedFiles,
			Dir:  root,
		}
		cfg.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
		pkgs, err := packages.Load(cfg, "./...")
		if err != nil {
			return nil, err
		}
		packages.Visit(pkgs, func(p *packages.Package) bool {
			if p.PkgPath == "" || !strings.HasPrefix(p.PkgPath, mod) {
				return true
			}
			seen[p.PkgPath] = true
			for imp := range p.Imports {
				if !strings.HasPrefix(imp, mod) {
					continue
				}
				rep.Out[p.PkgPath] = appendUnique(rep.Out[p.PkgPath], imp)
				rep.In[imp] = appendUnique(rep.In[imp], p.PkgPath)
			}
			return true
		}, nil)
	}
	for k := range rep.Out {
		sort.Strings(rep.Out[k])
	}
	for k := range rep.In {
		sort.Strings(rep.In[k])
	}
	for p := range seen {
		rep.Packages = append(rep.Packages, p)
	}
	sort.Strings(rep.Packages)
	return rep, nil
}

func printImportReport(ir *importReport) {
	edges := 0
	for _, v := range ir.Out {
		edges += len(v)
	}
	fmt.Printf("module=%s packages=%d edges=%d goos=%s\n",
		ir.Module, len(ir.Packages), edges, strings.Join(ir.Goos, ","))

	fmt.Println("== out (pkg -> imports) ==")
	for _, p := range ir.Packages {
		imps := ir.Out[p]
		fmt.Printf("%s (%d)\n", p, len(imps))
		for _, i := range imps {
			fmt.Printf("  -> %s\n", i)
		}
	}

	fmt.Println("== in (pkg <- imported by) ==")
	keys := make([]string, 0, len(ir.In))
	for k := range ir.In {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%s\n", k)
		for _, by := range ir.In[k] {
			fmt.Printf("  <- %s\n", by)
		}
	}

	fmt.Println("== cmd/* 反向边（谁 import 了 cmd）==")
	found := false
	for _, p := range ir.Packages {
		if !strings.HasPrefix(p, ir.Module+"/cmd") {
			continue
		}
		found = true
		by := ir.In[p]
		if len(by) == 0 {
			fmt.Printf("%s <- (none)\n", p)
			continue
		}
		fmt.Printf("%s <- %s\n", p, strings.Join(by, ", "))
	}
	if !found {
		fmt.Println("(模块内没有 cmd/* 包)")
	}
}
