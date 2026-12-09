package main

// B3／P0-8 的**枚举针**：全仓 goroutine 启动必须经唯一入口 internal/safego。
// 这套针测的是"是否经过唯一入口"，不是数字符串——**新增一处裸 `go` 绕过即红**，
// 但按评审纪律它**不得当唯一证据**：真行为针见 messaging/safego_behavior_b3_test.go。

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	bareGoRe   = regexp.MustCompile(`^[ \t]*go (func|[A-Za-z_])`)
	safegoRe   = regexp.MustCompile(`safego\.(SafeGo|SafeGoLoop|Run1|Run2)\("([^"]*)"`)
	funcDeclRe = regexp.MustCompile(`^func (?:\([^)]*\) )?([A-Za-z_]\w*)`)
)

type scanResult struct {
	bare    []string // file:line
	calls   []string // name
	files   int
	visited int
}

// walkGoSources 扫全仓非测试 .go（口径与指纹口径一致：排除 cmd/archcheck 与 dist／vendor）。
func walkGoSources(t *testing.T) scanResult {
	t.Helper()
	root := ".."
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skipf("读不到仓库根（%v），枚举针跳过", err)
	}
	res := scanResult{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch filepath.Base(path) {
			case "dist", "vendor", ".git", "archcheck", "node_modules", "_probe":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		res.visited++
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		rel := strings.ReplaceAll(strings.TrimPrefix(filepath.ToSlash(path), "../"), "./", "")
		for i, line := range strings.Split(string(raw), "\n") {
			if bareGoRe.MatchString(line) {
				res.bare = append(res.bare, rel+":"+itoa(i+1))
			}
			for _, m := range safegoRe.FindAllStringSubmatch(line, -1) {
				res.calls = append(res.calls, m[2])
			}
		}
		_ = funcDeclRe
		return nil
	})
	if err != nil {
		t.Fatalf("遍历源码树失败：%v", err)
	}
	return res
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// E1 量具自证＋唯一入口：非测试代码里裸 `go` 只能有**一处**，且必须是 safego 自己。
func TestB3E1BareGoOnlyInsideSafeGo(t *testing.T) {
	res := walkGoSources(t)
	// 口径自证：本批实测非测试 .go＝223 个（`find . -name '*.go' -not -name '*_test.go' | wc -l`）。
	// 低于 220 说明根目录或排除名单漂了，此时"0 命中"不能当证据。
	if res.visited < 220 {
		t.Fatalf("只扫到 %d 个非测试 .go 文件（本批基线 223），量具不成立，后续读数作废", res.visited)
	}
	if len(res.bare) != 1 {
		t.Fatalf("全仓非测试裸 `go` 启动点=%d 处 %v，want 1（唯一入口＝internal/safego）", len(res.bare), res.bare)
	}
	if !strings.HasSuffix(res.bare[0], "internal/safego/safego.go:41") && !strings.Contains(res.bare[0], "internal/safego/safego.go") {
		t.Fatalf("唯一的裸 go 不在 safego 里：%s", res.bare[0])
	}
	t.Logf("扫描 %d 个 .go／裸 go 唯一处=%s／safego 调用点=%d", res.visited, res.bare[0], len(res.calls))
}

// E2 收口总数：调用点必须等于实测 64（新增站点不接＝红；漏接＝红）。
// 12-06 P1-38 新增 `persona:explicitOriginRefresh` 异步站，校准值 62→63；
// 12-06 P1-27 B 新增 `agent:summary_backfill` 异步站，校准值 63→64。
func TestB3E2CallSiteCount(t *testing.T) {
	res := walkGoSources(t)
	if len(res.calls) != 64 {
		t.Fatalf("safego 启动点=%d，want 64（B3 卡片口径：12-06 起含 persona 显式重抽站与摘要回灌站）", len(res.calls))
	}
}

// E3 归属纪律：name 不得为空、不得是"goroutine"这类无归属值，必须是 `文件:函数[:东西]` 形状。
func TestB3E3EveryNameIsAttributed(t *testing.T) {
	res := walkGoSources(t)
	for _, name := range res.calls {
		if strings.TrimSpace(name) == "" {
			t.Fatalf("存在空 name（读数没有归属＝哑探针）")
		}
		if name == "goroutine" || !strings.Contains(name, ":") {
			t.Fatalf("name=%q 无归属：必须带 `文件:函数` 前缀", name)
		}
		parts := strings.Split(name, ":")
		for _, part := range parts {
			if strings.TrimSpace(part) == "" {
				t.Fatalf("name=%q 有空段", name)
			}
		}
	}
}

// E4 name 全仓唯一：两个站点共用一个 name ⇒ "哪条循环崩了"问不出来。
func TestB3E4NamesAreUnique(t *testing.T) {
	res := walkGoSources(t)
	seen := map[string]int{}
	for _, name := range res.calls {
		seen[name]++
	}
	var dup []string
	for name, n := range seen {
		if n > 1 {
			dup = append(dup, name+"×"+itoa(n))
		}
	}
	if len(dup) > 0 {
		t.Fatalf("name 重复：%v（每个读出来的值都要有归属）", dup)
	}
	if len(seen) != 64 {
		t.Fatalf("唯一 name 数=%d, want 64（12-06 P1-38 persona 显式重抽站＋P1-27 B 摘要回灌站）", len(seen))
	}
}

// E5–E9 五个具名站点：该处必须由 safego 启动（**逐根锚点，命中数＝1**）。
// 把其中任何一处改回裸 `go` ⇒ 对应锚点数变 0 ⇒ 红。
func TestB3E5NamedSitesGoThroughSafeGo(t *testing.T) {
	want := map[string]string{
		"oxyz_nightly:StartOXYZNightly":     "messaging/oxyz_nightly.go",
		"oxyz_proactive:StartOXYZProactive": "messaging/oxyz_proactive.go",
		"cron:Start":                        "messaging/cron.go",
		"heartbeat:Start":                   "messaging/heartbeat.go",
		"start:runStart:reflection.Start":   "cmd/start.go",
		"agent:summary_backfill":            "agent/summary_backfill.go",
	}
	res := walkGoSources(t)
	set := map[string]int{}
	for _, name := range res.calls {
		set[name]++
	}
	for name, file := range want {
		if set[name] != 1 {
			t.Fatalf("站点 %s（应在 %s）的 safego 启动点命中 %d 次，want 1", name, file, set[name])
		}
	}
}

// E6 批 B3-b：退出打点（SafeGoLoop）**只许**落在 C 类常驻循环上（评审 12-05 09:0x 限定形状）。
// 两个方向都要咬：① 16 个具名循环必须都在；② 热路径站点一律不许用（否则每条消息刷一行，
// 把 [panic-guard] 淹掉）。摘线口径：把任一循环改回 SafeGo ⇒ ①红；把热路径改成 SafeGoLoop ⇒ ②红。
func TestB3E6LoopExitOnlyOnResidentLoops(t *testing.T) {
	want := map[string]bool{
		"account_runtime:Start:StartMediaCleanup":       true,
		"start:runStart:StartMaintenance":               true,
		"start:runStart:StartArchiveColdStorage":        true,
		"start:runStart:StartStorageRetention":          true,
		"start:runStart:checkpointManager.StartCleanup": true,
		"start:runStart:vibe.StartCleanup":              true,
		"start:runStart:StartOXYZNightly":               true,
		"start:runStart:StartOXYZProactive":             true,
		"start:runStart:StartMediaCleanup":              true,
		"monitor:ensureWorker:worker":                   true,
		"async_writer:newAsyncWriter:run":               true,
		"disk_alert:StartDiskAlert":                     true,
		"heartbeat:Start":                               true,
		"oxyz_nightly:StartOXYZNightly":                 true,
		"oxyz_proactive:StartOXYZProactive":             true,
		"workspace_import:cloneGitHubRepository":        true,
		// B7-lite：三条常驻循环从 SafeGo 升级为 SafeGoLoop（补 start/exit 成对可见性）。
		"start:runStart:reflection.Start":    true,
		"start:runStart:cronScheduler.Start": true,
		"start:runStart:hbRunner.Start":      true,
	}
	hotPath := map[string]bool{
		"handler:broadcastToAgents":                       true,
		"handler:sendToDefaultAgent":                      true,
		"handler:HandleMessage:FlushPendingNotifications": true,
	}
	re := regexp.MustCompile(`safego\.SafeGoLoop\("([^"]+)"`)
	got := map[string]int{}
	walkErr := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch filepath.Base(p) {
			case "dist", "vendor", ".git", "archcheck", "node_modules", "_probe":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
			got[m[1]]++
		}
		return nil
	})
	if walkErr != nil {
		t.Skipf("遍历失败：%v", walkErr)
	}
	if len(got) != len(want) {
		t.Fatalf("SafeGoLoop 站点数=%d，want %d（实得：%v）", len(got), len(want), got)
	}
	for name, n := range got {
		if n != 1 {
			t.Fatalf("%q 用了 %d 次 SafeGoLoop（应为 1）", name, n)
		}
		if hotPath[name] {
			t.Fatalf("%q 是每回合热路径，禁止打退出日志（会淹掉 [panic-guard]）", name)
		}
		if !want[name] {
			t.Fatalf("多出来的 SafeGoLoop 站点：%q（只许 19 个 C 类循环）", name)
		}
	}
}
