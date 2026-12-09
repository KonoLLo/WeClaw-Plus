package messaging

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 批 10（R11）：主动引擎守门针 + 计数等式。
//
// 形状要求（前置件 §⑥ / 队长 §1）：
//   - 每道门一个用例，只改一个维度使该门成为唯一生效门；
//   - 断言三件：(a) send 未调；(b) 该门计数位 > 0（值断言）；(c) 其余七道全为 0；
//   - 等式必须从 runProactiveOnceAt 全链跑，不许直接插终态记录（批 4 老坑）。
//
// ⚠ A10 防御：所有断言都是**具体计数值**（==1 / ==0），不是"非 nil / > 0"这种标量；
// 夹具一律给非零且可区分的维度（gap / score / count / last_sent 都有确定值）。
// ⚠ A5 防御：计数位与 oxyz_proactive_state 同 scope（account_id=1 + ScopedUserID）。

func openGateDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// seedGateUser 造一个用户：距上次互动 gap、是否插 Weight:2 的 trigger 事件。
// 缺省维度（gap=7h、withEvent=true）下全门通过、score=4 ≥ 3。
func seedGateUser(t *testing.T, db *store.DB, user string, now time.Time, gap time.Duration, withEvent bool) string {
	t.Helper()
	return seedGateUserForAccount(t, db, 1, user, now, gap, withEvent)
}

// seedGateUserForAccount 同上，但可指定账号（批 12 P1-23 分桶测试需要多账号）。
func seedGateUserForAccount(t *testing.T, db *store.DB, accountID int64, user string, now time.Time, gap time.Duration, withEvent bool) string {
	t.Helper()
	userID := store.ScopedUserID(accountID, user)
	if err := db.AppendArchive(accountID, userID, "user", "今天好累", "", now.Add(-gap)); err != nil {
		t.Fatal(err)
	}
	if err := db.TouchActivity(accountID, userID, now.Add(-gap)); err != nil {
		t.Fatal(err)
	}
	if withEvent {
		if err := db.InsertZEvents(accountID, userID, []store.ZEvent{{
			Day: now.Format("2006-01-02"), Title: "公司临时加班", Kind: "work", Stage: "trigger", Weight: 2,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SaveAgentOrigin(accountID, userID, store.AgentOrigin{BaseTags: `{"base":"高冷"}`}, "test"); err != nil {
		t.Fatal(err)
	}
	// proactiveLastAsk 是包级 sync.Map：用例之间会串，用完即删。
	t.Cleanup(func() { proactiveLastAsk.Delete(fmt.Sprintf("%d/%s", accountID, userID)) })
	return userID
}

func newGateEnv(t *testing.T, user string, now time.Time, gap time.Duration, withEvent bool) (*store.DB, string) {
	t.Helper()
	db := openGateDB(t)
	return db, seedGateUser(t, db, user, now, gap, withEvent)
}

type gateRun struct {
	report    proactiveRoundReport
	sendCalls int
	stub      *proactiveStub
}

// runGateTick 跑一轮完整 tick（reset → 全链 → 读本轮增量报告）。
// botFor 传空串：send 失败时不写待发队列文件，避免碰真实 ~/.weclaw。
func runGateTick(
	t *testing.T,
	db *store.DB,
	now time.Time,
	reply string,
	allow func(int64) bool,
	listUsers func() ([]store.ArchiveUser, error),
	sendErr error,
) gateRun {
	t.Helper()
	proactiveStatsReset()
	proactiveLastRoundReset()
	stub := &proactiveStub{reply: reply}
	sendCalls := 0
	runProactiveOnceAt(db,
		func(int64) agent.Agent { return stub },
		func(int64) string { return "" },
		func(int64, string, string) error { sendCalls++; return sendErr },
		allow, time.Local, now, listUsers, defaultProactiveLimits())
	return gateRun{report: proactiveLastRoundReport(), sendCalls: sendCalls, stub: stub}
}

// assertOnlyGate 断言 (a) send 未调 (b) 该门计数 == 1 (c) 其余七道 == 0 (d) 等式成立。
func assertOnlyGate(t *testing.T, r gateRun, gate string) {
	t.Helper()
	if r.sendCalls != 0 {
		t.Fatalf("(a) 被门 %s 挡住时 send 不得被调用，实际 %d 次", gate, r.sendCalls)
	}
	if got := r.report.Stats.gate(gate); got != 1 {
		t.Fatalf("(b) 门 %s 计数 = %d, want 1（stats=%+v）", gate, got, r.report.Stats)
	}
	for _, name := range proactiveAllGateNames() {
		if name == gate {
			continue
		}
		if got := r.report.Stats.gate(name); got != 0 {
			t.Fatalf("(c) 门 %s 必须为 0，实际 %d（一次挡不得记成多门）", name, got)
		}
	}
	if r.report.Stats.Passed != 0 {
		t.Fatalf("被门 %s 挡住时 passed 必须为 0，实际 %d", gate, r.report.Stats.Passed)
	}
	if r.report.Stats.exitSum() != 0 {
		t.Fatalf("被门 %s 挡住时四类出口必须全 0，实际 %+v", gate, r.report.Stats.Exits)
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("(d) 等式不成立：%v", r.report.Violations)
	}
}

// assertPassed 断言"全门通过、进入判定并被模型婉拒"这一侧的确定读数。
func assertPassed(t *testing.T, r gateRun) {
	t.Helper()
	if r.sendCalls != 0 {
		t.Fatalf("模型婉拒时 send 不得被调用，实际 %d 次", r.sendCalls)
	}
	if r.report.Stats.Passed != 1 {
		t.Fatalf("passed = %d, want 1", r.report.Stats.Passed)
	}
	for _, name := range proactiveAllGateNames() {
		if got := r.report.Stats.gate(name); got != 0 {
			t.Fatalf("全门通过时门 %s 必须为 0，实际 %d", name, got)
		}
	}
	if got := r.report.Stats.exit(proactiveExitDeclined); got != 1 {
		t.Fatalf("declined = %d, want 1", got)
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("等式不成立：%v", r.report.Violations)
	}
}

func gateNow() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) }

// ── 八道门：每门一个用例 ────────────────────────────────────────────────

func TestProactiveGateQuietHours(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.Local)
	db, _ := newGateEnv(t, "wx-g-quiet", now, 7*time.Hour, true)
	r := runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil)
	assertOnlyGate(t, r, proactiveGateQuietHours)
	if r.report.Stats.Ticks != 0 || r.report.Looped {
		t.Fatalf("整轮门不得消耗 tick：ticks=%d looped=%v", r.report.Stats.Ticks, r.report.Looped)
	}
}

func TestProactiveGateListUsersFailed(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-g-listfail", now, 7*time.Hour, true)
	stub := func() ([]store.ArchiveUser, error) { return nil, fmt.Errorf("注入：名单读取失败") }
	r := runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, stub, nil)
	assertOnlyGate(t, r, proactiveGateListUsersFailed)
	if r.report.Stats.Ticks != 0 || r.report.Looped {
		t.Fatalf("整轮门不得消耗 tick：ticks=%d looped=%v", r.report.Stats.Ticks, r.report.Looped)
	}
}

func TestProactiveGateAccountNotAllowed(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-g-notallowed", now, 7*time.Hour, true)
	r := runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`,
		func(int64) bool { return false }, db.ListArchiveUsers, nil)
	assertOnlyGate(t, r, proactiveGateAccountNotAllowed)
	if r.report.Stats.Ticks != 1 {
		t.Fatalf("tick 必须在 allow 之前计数：ticks=%d, want 1", r.report.Stats.Ticks)
	}
}

func TestProactiveGateDailyCap(t *testing.T) {
	now := gateNow()
	db, userID := newGateEnv(t, "wx-g-cap", now, 7*time.Hour, true)
	if err := db.SaveProactiveState(1, userID, store.ProactiveState{
		Day: now.Format("2006-01-02"), Cap: 5, Count: 5,
	}); err != nil {
		t.Fatal(err)
	}
	r := runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil)
	assertOnlyGate(t, r, proactiveGateDailyCap)
}

func TestProactiveGateMinInterval(t *testing.T) {
	now := gateNow()
	db, userID := newGateEnv(t, "wx-g-interval", now, 7*time.Hour, true)
	if err := db.SaveProactiveState(1, userID, store.ProactiveState{
		Day: now.Format("2006-01-02"), Cap: 5, Count: 0, LastSent: now.Add(-30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	r := runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil)
	assertOnlyGate(t, r, proactiveGateMinInterval)
}

func TestProactiveGateMinGap(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-g-gap", now, 5*time.Hour, true)
	r := runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil)
	assertOnlyGate(t, r, proactiveGateMinGap)
}

func TestProactiveGateLowScore(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-g-score", now, 7*time.Hour, false)
	r := runGateTick(t, db, now, `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil)
	assertOnlyGate(t, r, proactiveGateLowScore)
}

func TestProactiveGateAskInterval(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-g-ask", now, 7*time.Hour, true)
	// 第一轮：全门通过并 Store 冷却起点。
	first := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
	if got := first.report.Stats.gate(proactiveGateAskInterval); got != 0 {
		t.Fatalf("首轮 ask_interval 必须为 0，实际 %d", got)
	}
	if first.report.Stats.Passed != 1 {
		t.Fatalf("首轮必须进入判定：passed=%d", first.report.Stats.Passed)
	}
	// 第二轮：now+1h 落在 2h 冷却窗内。
	second := runGateTick(t, db, now.Add(time.Hour), `{"send":true,"text":"不该出现"}`, nil, db.ListArchiveUsers, nil)
	assertOnlyGate(t, second, proactiveGateAskInterval)
}

// ── 等式：必须从 tick 全链跑 ────────────────────────────────────────────

func TestProactiveStatsEquationsHoldFromFullChain(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-eq", now, 7*time.Hour, true)
	r := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
	s := r.report.Stats
	if s.Rounds != 1 || s.RoundsLooped != 1 || s.Ticks != 1 || s.Passed != 1 {
		t.Fatalf("整轮读数不符：rounds=%d looped=%d ticks=%d passed=%d", s.Rounds, s.RoundsLooped, s.Ticks, s.Passed)
	}
	if r.report.Users != 1 || !r.report.Looped {
		t.Fatalf("名单读数不符：users=%d looped=%v", r.report.Users, r.report.Looped)
	}
	if got := s.exit(proactiveExitDeclined); got != 1 {
		t.Fatalf("declined = %d, want 1", got)
	}
	if got := s.exit(proactiveExitSent); got != 0 {
		t.Fatalf("sent = %d, want 0", got)
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("等式不成立：%v", r.report.Violations)
	}
	// 累加型计数器：再跑一轮（不 reset），用「两次读数差」证明计数确实在涨
	// （行存在≠刚撞过）。now+3h 越过 2h 的 ask_interval 冷却窗。
	before := proactiveStatsSnapshot()
	runProactiveOnceAt(db, func(int64) agent.Agent { return &proactiveStub{reply: `{"send":false}`} },
		func(int64) string { return "" }, func(int64, string, string) error { return nil },
		nil, time.Local, now.Add(3*time.Hour), db.ListArchiveUsers, defaultProactiveLimits())
	after := proactiveStatsSnapshot()
	if after.Rounds-before.Rounds != 1 {
		t.Fatalf("两次读数差 rounds = %d, want 1", after.Rounds-before.Rounds)
	}
	if after.Ticks-before.Ticks != 1 {
		t.Fatalf("两次读数差 ticks = %d, want 1", after.Ticks-before.Ticks)
	}
}

// 两用户一轮：一道每用户门挡一个、另一个进入判定 ⇒ 证明等式是「每用户」而非「每轮」。
func TestProactiveStatsEquationsWithTwoUsers(t *testing.T) {
	now := gateNow()
	db := openGateDB(t)
	seedGateUser(t, db, "wx-two-blocked", now, 5*time.Hour, true) // min_gap 挡
	seedGateUser(t, db, "wx-two-passed", now, 7*time.Hour, true)  // 全门通过
	r := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
	s := r.report.Stats
	if s.Ticks != 2 || r.report.Users != 2 {
		t.Fatalf("ticks=%d users=%d, want 2/2", s.Ticks, r.report.Users)
	}
	if got := s.gate(proactiveGateMinGap); got != 1 {
		t.Fatalf("min_gap = %d, want 1", got)
	}
	if s.Passed != 1 || s.exit(proactiveExitDeclined) != 1 {
		t.Fatalf("passed=%d declined=%d, want 1/1", s.Passed, s.exit(proactiveExitDeclined))
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("等式不成立：%v", r.report.Violations)
	}
}

// ── 四类出口各自独立 ────────────────────────────────────────────────────

func TestProactiveExitDecideFailed(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-exit-decide", now, 7*time.Hour, true)
	// 模型返回非 JSON ⇒ proactiveDecide 返回 err。
	r := runGateTick(t, db, now, `不是JSON`, nil, db.ListArchiveUsers, nil)
	if r.sendCalls != 0 {
		t.Fatalf("decide 失败时 send 不得被调用：%d", r.sendCalls)
	}
	s := r.report.Stats
	if s.Passed != 1 || s.exit(proactiveExitDecideFailed) != 1 {
		t.Fatalf("passed=%d decide_failed=%d, want 1/1", s.Passed, s.exit(proactiveExitDecideFailed))
	}
	if s.exit(proactiveExitDeclined) != 0 || s.exit(proactiveExitSent) != 0 || s.exit(proactiveExitSendFailed) != 0 {
		t.Fatalf("decide 失败不得记进其他出口：%+v", s.Exits)
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("等式不成立：%v", r.report.Violations)
	}
}

func TestProactiveExitSendFailed(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-exit-send", now, 7*time.Hour, true)
	r := runGateTick(t, db, now, `{"send":true,"text":"在忙吗"}`, nil, db.ListArchiveUsers, fmt.Errorf("注入：发送失败"))
	s := r.report.Stats
	if r.sendCalls != 1 {
		t.Fatalf("send 必须被调用一次：%d", r.sendCalls)
	}
	if s.exit(proactiveExitSendFailed) != 1 || s.exit(proactiveExitSent) != 0 {
		t.Fatalf("send_failed=%d sent=%d, want 1/0", s.exit(proactiveExitSendFailed), s.exit(proactiveExitSent))
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("等式不成立：%v", r.report.Violations)
	}
}

func TestProactiveExitSent(t *testing.T) {
	now := gateNow()
	db, _ := newGateEnv(t, "wx-exit-sent", now, 7*time.Hour, true)
	r := runGateTick(t, db, now, `{"send":true,"text":"在忙吗"}`, nil, db.ListArchiveUsers, nil)
	s := r.report.Stats
	if r.sendCalls != 1 {
		t.Fatalf("send 必须被调用一次：%d", r.sendCalls)
	}
	if s.exit(proactiveExitSent) != 1 || s.exit(proactiveExitSendFailed) != 0 || s.exit(proactiveExitDeclined) != 0 {
		t.Fatalf("sent=%d send_failed=%d declined=%d, want 1/0/0",
			s.exit(proactiveExitSent), s.exit(proactiveExitSendFailed), s.exit(proactiveExitDeclined))
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("等式不成立：%v", r.report.Violations)
	}
}

// ── 语义测试（立项目的）────────────────────────────────────────────────

// 检查器自测：tick>0 且门全 0 且四类出口全 0 ⇒ 必须判异常。
//
// ⚠ 这是**纯函数检查器**的单测，不替代摘线实验：异常态在全链上不可达（任何用户要么撞门
// 要么进入判定），所以"真链上会不会漏"由文档 §摘线 里的针证明（摘掉门与 passed 的写入
// ⇒ TestProactiveStatsEquationsHoldFromFullChain 红）。
// oneAccountStats 造一份「单账号、全门通过、模型婉拒」的**自洽**计数（全局 + 桶），
// 便于只改一处制造单点违规。批 12 分桶后，检查器会同时跑全局与逐桶等式。
func oneAccountStats() (proactiveTickStats, map[int64]int) {
	s := newProactiveTickStats()
	s.Rounds = 1
	s.RoundsLooped = 1
	s.Ticks = 1
	s.Passed = 1
	s.Exits[proactiveExitDeclined] = 1
	bucket := newProactiveAccountStats()
	bucket.Ticks = 1
	bucket.Passed = 1
	bucket.Exits[proactiveExitDeclined] = 1
	s.ByAccount[1] = bucket
	return s, map[int64]int{1: 1}
}

func TestProactiveStatsCheckerFlagsSilentHole(t *testing.T) {
	// 正对照：自洽的一轮不得被误判，否则下面每条都是恒真断言。
	ok, okUsers := oneAccountStats()
	if got := proactiveStatsViolations(ok, okUsers, 1, true); len(got) != 0 {
		t.Fatalf("正常一轮被误判：%v", got)
	}
	// tick>0 且门全 0 且四类出口全 0 ⇒ 必须判异常（立项目的）。
	hole := newProactiveTickStats()
	hole.Rounds = 1
	hole.RoundsLooped = 1
	hole.Ticks = 1
	holeBucket := newProactiveAccountStats()
	holeBucket.Ticks = 1
	hole.ByAccount[1] = holeBucket
	if got := proactiveStatsViolations(hole, map[int64]int{1: 1}, 1, true); len(got) == 0 {
		t.Fatal("tick>0 且门全 0 且出口全 0 必须被判异常，实际无违规")
	}
	// 反向对照：摘掉 tick 写入（ticks=0 但名单非空）必须被 E4 抓住。
	noTick := newProactiveTickStats()
	noTick.Rounds = 1
	noTick.RoundsLooped = 1
	if got := proactiveStatsViolations(noTick, map[int64]int{1: 1}, 1, true); len(got) == 0 {
		t.Fatal("ticks 写入被摘掉（ticks=0 但 users=1）必须被 E4 判异常")
	}
	// E1 单点：rounds 与（整轮门 + 进循环轮数）对不上，且其余等式都成立。
	e1 := newProactiveTickStats()
	e1.Rounds = 1
	e1.RoundsLooped = 1
	e1.Gates[proactiveGateQuietHours] = 1
	got := proactiveStatsViolations(e1, map[int64]int{}, 0, false)
	if len(got) != 1 || !strings.HasPrefix(got[0], "E1") {
		t.Fatalf("E1 必须且只能判出 rounds=1 != roundGates=1 + roundsLooped=1，实际：%v", got)
	}
	// E3 单点：passed 与四类出口对不上（全局与桶各一条），其余等式都成立。
	e3, e3Users := oneAccountStats()
	e3.Exits[proactiveExitDeclined] = 0
	b3 := e3.ByAccount[1]
	b3.Exits[proactiveExitDeclined] = 0
	e3.ByAccount[1] = b3
	got = proactiveStatsViolations(e3, e3Users, 1, true)
	if len(got) != 2 {
		t.Fatalf("E3 必须判出全局与桶各一条，实际 %d 条：%v", len(got), got)
	}
	for _, v := range got {
		if !strings.HasPrefix(v, "E3") {
			t.Fatalf("E3 用例里只应有 E3 违规，实际：%v", got)
		}
	}
	// 「同摘 tick + passed」（出口仍在）：E2 退化为 0==0+0 仍成立，
	// 但 E3 与 E4（全局与桶）都会红 ⇒ 这一形状有多道防线。
	bothOff := newProactiveTickStats()
	bothOff.Rounds = 1
	bothOff.RoundsLooped = 1
	bothOff.Exits[proactiveExitDeclined] = 1
	bBoth := newProactiveAccountStats()
	bBoth.Exits[proactiveExitDeclined] = 1
	bothOff.ByAccount[1] = bBoth
	got = proactiveStatsViolations(bothOff, map[int64]int{1: 1}, 1, true)
	if len(got) < 2 {
		t.Fatalf("同摘 tick+passed 时 E3 与 E4 都必须红，实际违规数=%d：%v", len(got), got)
	}
	// 「同摘全部每用户计数」（tick + 门 + passed + 出口全摘）：E1/E2/E3/E5 全部退化为恒等
	// ⇒ **只有 E4 会红**（全局一条 + 逐桶一条）。这就是 E4 不得删的理由（总把关 19:3x 裁定）。
	allOff := newProactiveTickStats()
	allOff.Rounds = 1
	allOff.RoundsLooped = 1
	got = proactiveStatsViolations(allOff, map[int64]int{1: 1}, 1, true)
	if len(got) == 0 {
		t.Fatal("全部每用户计数被同摘时必须由 E4 抓住，实际无违规")
	}
	for _, v := range got {
		if !strings.HasPrefix(v, "E4") {
			t.Fatalf("全部每用户计数被同摘时必须且只能由 E4 抓住，实际：%v", got)
		}
	}
	// 批 12：只摘某账号的桶写入（全局计数不动）⇒ 全局 E1–E4 全成立，
	// 只有 **per-bucket E4** 与 **E5** 会红。摘掉这两条就等于把分桶防线弄没。
	bucketOff, bucketOffUsers := oneAccountStats()
	delete(bucketOff.ByAccount, 1)
	got = proactiveStatsViolations(bucketOff, bucketOffUsers, 1, true)
	if len(got) == 0 {
		t.Fatal("只摘某账号桶写入时必须被 per-bucket E4 / E5 抓住，实际无违规")
	}
	hasE5 := false
	for _, v := range got {
		if strings.HasPrefix(v, "E5") {
			hasE5 = true
		}
	}
	if !hasE5 {
		t.Fatalf("只摘某账号桶写入时 E5（桶和≠全局）必须红，实际：%v", got)
	}
}

// ── 生产侧归因靠的是汇总日志：必须无条件打，且违规要喊 ──────────────────

func captureProactiveLog(t *testing.T, run func()) string {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	run()
	return buf.String()
}

func TestProactiveTickSummaryAlwaysLogged(t *testing.T) {
	// (1) 整轮被 quiet_hours 挡：汇总必须照打（v1「0 命中时汇总日志本身不打」正是无法归因的成因）。
	quietNow := time.Date(2026, 12, 2, 3, 0, 0, 0, time.Local)
	quietDB, _ := newGateEnv(t, "wx-log-quiet", quietNow, 7*time.Hour, true)
	quietOut := captureProactiveLog(t, func() {
		runGateTick(t, quietDB, quietNow, `{"send":false}`, nil, quietDB.ListArchiveUsers, nil)
	})
	if !strings.Contains(quietOut, "tick summary:") {
		t.Fatalf("整轮被挡时汇总日志必须照打，实际：%q", quietOut)
	}
	if !strings.Contains(quietOut, "quiet_hours=1") || !strings.Contains(quietOut, "rounds=1") {
		t.Fatalf("汇总必须带整轮读数：%q", quietOut)
	}

	// (2) 名单读取失败：同样必须留读数。
	now := gateNow()
	failDB, _ := newGateEnv(t, "wx-log-listfail", now, 7*time.Hour, true)
	failOut := captureProactiveLog(t, func() {
		runGateTick(t, failDB, now, `{"send":false}`, nil,
			func() ([]store.ArchiveUser, error) { return nil, fmt.Errorf("注入：名单读取失败") }, nil)
	})
	if !strings.Contains(failOut, "list_users_failed=1") {
		t.Fatalf("名单失败必须留读数：%q", failOut)
	}

	// (3) 正常一轮：必须带 passed 与出口读数，且不得喊违规。
	okDB, _ := newGateEnv(t, "wx-log-ok", now, 7*time.Hour, true)
	okOut := captureProactiveLog(t, func() {
		runGateTick(t, okDB, now, `{"send":false}`, nil, okDB.ListArchiveUsers, nil)
	})
	if !strings.Contains(okOut, "passed=1") || !strings.Contains(okOut, "declined=1") {
		t.Fatalf("正常一轮必须带 passed/出口读数：%q", okOut)
	}
	if strings.Contains(okOut, "STATS INVARIANT VIOLATED") {
		t.Fatalf("正常一轮不得喊违规：%q", okOut)
	}
}

// 违规日志针：publishProactiveRound 传入与当前计数器对不上的 before ⇒ 增量必为负
// ⇒ E1 不成立 ⇒ 必须喊。本测试只覆盖「发布器会不会喊」，不替代全链等式断言。
func TestProactiveViolationIsLogged(t *testing.T) {
	proactiveStatsReset()
	proactiveLastRoundReset()
	t.Cleanup(func() {
		proactiveStatsReset()
		proactiveLastRoundReset()
	})
	before := newProactiveTickStats()
	before.Rounds = 5
	out := captureProactiveLog(t, func() { publishProactiveRound(before, map[int64]int{}, 0, false) })
	if !strings.Contains(out, "STATS INVARIANT VIOLATED") {
		t.Fatalf("等式不成立时必须喊违规，实际：%q", out)
	}
	if len(proactiveLastRoundReport().Violations) == 0 {
		t.Fatal("等式不成立时报告里必须带 Violations")
	}
}

// ── 阈值单一常量位：行为值断言（不改值，只钉住"只有这一处定义"）──────────

func TestProactiveThresholdsSingleSource(t *testing.T) {
	t.Run("quiet_hours 边界 7 挡 / 8 过", func(t *testing.T) {
		for _, c := range []struct {
			hour int
			gate string
		}{{7, proactiveGateQuietHours}, {8, ""}} {
			now := time.Date(2026, 12, 2, c.hour, 0, 0, 0, time.Local)
			db, _ := newGateEnv(t, fmt.Sprintf("wx-th-q%d", c.hour), now, 7*time.Hour, true)
			r := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
			if c.gate == "" {
				assertPassed(t, r)
			} else {
				assertOnlyGate(t, r, c.gate)
			}
		}
	})

	t.Run("min_gap 边界 5h59m 挡 / 6h01m 过", func(t *testing.T) {
		for _, c := range []struct {
			gap  time.Duration
			gate string
		}{{5*time.Hour + 59*time.Minute, proactiveGateMinGap}, {6*time.Hour + time.Minute, ""}} {
			now := gateNow()
			db, _ := newGateEnv(t, fmt.Sprintf("wx-th-g%d", int(c.gap.Minutes())), now, c.gap, true)
			r := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
			if c.gate == "" {
				assertPassed(t, r)
			} else {
				assertOnlyGate(t, r, c.gate)
			}
		}
	})

	t.Run("ask_score 边界 2 挡 / 3 过", func(t *testing.T) {
		now := gateNow()
		// score=2：事件 +4 在 dormant(>72h) 下扣 2 ⇒ 2（P1-10 后 Streak 分支已变 +3，不能再拿它造 2）。
		dbLow, _ := newGateEnv(t, "wx-th-s2", now, 80*time.Hour, true)
		assertOnlyGate(t, runGateTick(t, dbLow, now, `{"send":false}`, nil, dbLow.ListArchiveUsers, nil), proactiveGateLowScore)
		// score=3：冲突未和解且超过 24h。
		dbHigh, highID := newGateEnv(t, "wx-th-s3", now, 7*time.Hour, false)
		if err := dbHigh.SetRelationState(1, highID, store.RelationState{
			LastConflictAt: now.Add(-25 * time.Hour), ActiveDays: 5,
		}); err != nil {
			t.Fatal(err)
		}
		assertPassed(t, runGateTick(t, dbHigh, now, `{"send":false}`, nil, dbHigh.ListArchiveUsers, nil))
		// P1-10：Streak≥3 的“想念” +3 必须能独享过线（摘回 +2 ⇒ 本用例红）。
		dbStreak, streakID := newGateEnv(t, "wx-th-s3-streak", now, 7*time.Hour, false)
		if err := dbStreak.SetRelationState(1, streakID, store.RelationState{StreakDays: 3, ActiveDays: 5}); err != nil {
			t.Fatal(err)
		}
		assertPassed(t, runGateTick(t, dbStreak, now, `{"send":false}`, nil, dbStreak.ListArchiveUsers, nil))
	})

	t.Run("daily_cap 边界 5 挡 / 4 过", func(t *testing.T) {
		now := gateNow()
		for _, c := range []struct {
			count int
			gate  string
		}{{5, proactiveGateDailyCap}, {4, ""}} {
			db, userID := newGateEnv(t, fmt.Sprintf("wx-th-c%d", c.count), now, 7*time.Hour, true)
			if err := db.SaveProactiveState(1, userID, store.ProactiveState{
				Day: now.Format("2006-01-02"), Cap: 5, Count: c.count,
			}); err != nil {
				t.Fatal(err)
			}
			r := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
			if c.gate == "" {
				assertPassed(t, r)
			} else {
				assertOnlyGate(t, r, c.gate)
			}
		}
	})

	t.Run("min_interval 边界 89min 挡 / 91min 过", func(t *testing.T) {
		now := gateNow()
		for _, c := range []struct {
			ago  time.Duration
			gate string
		}{{89 * time.Minute, proactiveGateMinInterval}, {91 * time.Minute, ""}} {
			db, userID := newGateEnv(t, fmt.Sprintf("wx-th-i%d", int(c.ago.Minutes())), now, 7*time.Hour, true)
			if err := db.SaveProactiveState(1, userID, store.ProactiveState{
				Day: now.Format("2006-01-02"), Cap: 5, Count: 0, LastSent: now.Add(-c.ago),
			}); err != nil {
				t.Fatal(err)
			}
			r := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
			if c.gate == "" {
				assertPassed(t, r)
			} else {
				assertOnlyGate(t, r, c.gate)
			}
		}
	})

	t.Run("ask_interval 边界 1h59m 挡 / 2h01m 过", func(t *testing.T) {
		for _, c := range []struct {
			after time.Duration
			gate  string
		}{{time.Hour + 59*time.Minute, proactiveGateAskInterval}, {2*time.Hour + time.Minute, ""}} {
			now := gateNow()
			db, _ := newGateEnv(t, fmt.Sprintf("wx-th-a%d", int(c.after.Minutes())), now, 7*time.Hour, true)
			runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
			r := runGateTick(t, db, now.Add(c.after), `{"send":false}`, nil, db.ListArchiveUsers, nil)
			if c.gate == "" {
				assertPassed(t, r)
			} else {
				assertOnlyGate(t, r, c.gate)
			}
		}
	})
}

// ── 批 12（P1-23）：按账号分桶 ──────────────────────────────────────────

// 两个账号同处一轮：账号 1 被 min_gap 挡、账号 2 全门通过。
// 断言全局读数 + **每账号桶读数** + 等式（含 E5）全部成立。
func TestProactiveStatsByAccountTwoAccounts(t *testing.T) {
	now := gateNow()
	db := openGateDB(t)
	seedGateUserForAccount(t, db, 1, "wx-acc1-blocked", now, 5*time.Hour, true)
	seedGateUserForAccount(t, db, 2, "wx-acc2-passed", now, 7*time.Hour, true)

	r := runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
	s := r.report.Stats

	if s.Ticks != 2 || s.Passed != 1 || s.gate(proactiveGateMinGap) != 1 {
		t.Fatalf("全局读数不符：ticks=%d passed=%d min_gap=%d", s.Ticks, s.Passed, s.gate(proactiveGateMinGap))
	}
	if r.report.UsersByAccount[1] != 1 || r.report.UsersByAccount[2] != 1 || r.report.Users != 2 {
		t.Fatalf("名单分桶不符：%v users=%d", r.report.UsersByAccount, r.report.Users)
	}
	b1, ok1 := s.ByAccount[1]
	if !ok1 || b1.Ticks != 1 || b1.Passed != 0 || b1.Gates[proactiveGateMinGap] != 1 {
		t.Fatalf("账号 1 桶读数不符：ok=%v %+v", ok1, b1)
	}
	b2, ok2 := s.ByAccount[2]
	if !ok2 || b2.Ticks != 1 || b2.Passed != 1 || b2.Exits[proactiveExitDeclined] != 1 {
		t.Fatalf("账号 2 桶读数不符：ok=%v %+v", ok2, b2)
	}
	if b1.Gates[proactiveGateMinGap] != 1 || b2.Gates[proactiveGateMinGap] != 0 {
		t.Fatalf("门不得串账号：acc1=%d acc2=%d", b1.Gates[proactiveGateMinGap], b2.Gates[proactiveGateMinGap])
	}
	if len(r.report.Violations) != 0 {
		t.Fatalf("等式（含 E5）不成立：%v", r.report.Violations)
	}
}

func countSubstring(text, needle string) int {
	return strings.Count(text, needle)
}

// 每轮必须恰好 1 条全局行 + 每个名单账号恰好 1 条账号行，且 `account=` 标签值必须等于夹具账号。
func TestProactiveAccountSummaryLogs(t *testing.T) {
	now := gateNow()
	db := openGateDB(t)
	seedGateUserForAccount(t, db, 1, "wx-log-a1", now, 7*time.Hour, true)
	seedGateUserForAccount(t, db, 2, "wx-log-a2", now, 5*time.Hour, true)

	out := captureProactiveLog(t, func() {
		runGateTick(t, db, now, `{"send":false}`, nil, db.ListArchiveUsers, nil)
	})
	if got := countSubstring(out, "tick summary: "); got != 1 {
		t.Fatalf("全局汇总行必须恰好 1 条，实际 %d 条：%q", got, out)
	}
	if got := countSubstring(out, "tick summary account="); got != 2 {
		t.Fatalf("账号行必须等于名单账号数 2，实际 %d 条：%q", got, out)
	}
	for _, id := range []int64{1, 2} {
		needle := fmt.Sprintf("tick summary account=%d: ", id)
		if got := countSubstring(out, needle); got != 1 {
			t.Fatalf("账号 %d 的行必须恰好 1 条且标签值正确，实际 %d 条：%q", id, got, out)
		}
	}
	// 账号 1 全门通过 ⇒ 账号行必须带 passed=1；账号 2 被 min_gap 挡 ⇒ 账号行不得带 passed。
	if !strings.Contains(out, "tick summary account=1: ticks=1 users=1 passed=1") {
		t.Fatalf("账号 1 行必须带 ticks=1 users=1 passed=1：%q", out)
	}
	if !strings.Contains(out, "tick summary account=2: ticks=1 users=1 passed=0") {
		t.Fatalf("账号 2 行必须带 ticks=1 users=1 passed=0：%q", out)
	}
}

// 门名 / 出口名白名单：表外值必须 panic（批 12 §1.8，A13 同族）。
func TestProactiveGateNameWhitelist(t *testing.T) {
	proactiveStatsReset()
	t.Cleanup(func() { proactiveStatsReset() })
	mustPanic := func(label string, fn func()) {
		defer func() {
			if recover() == nil {
				t.Fatalf("%s：表外值必须 panic（否则会写进 map 却不被任何 sum/日志计入）", label)
			}
		}()
		fn()
	}
	mustPanic("每用户门", func() { recordProactiveUserGate(1, "不存在的门") })
	mustPanic("整轮门", func() { recordProactiveRoundGate("不存在的门") })
	mustPanic("出口", func() { recordProactiveExit(1, "不存在的出口") })
	// 正对照：表内值不得 panic（否则上面三条是恒真断言）。
	recordProactiveUserGate(1, proactiveGateMinGap)
	recordProactiveRoundGate(proactiveGateQuietHours)
	recordProactiveExit(1, proactiveExitSent)
	if got := proactiveStatsSnapshot(); got.gate(proactiveGateMinGap) != 1 || got.exit(proactiveExitSent) != 1 {
		t.Fatalf("表内值必须被正常计数：%+v", got)
	}
}

// minus() 必须遍历 before ∪ after 的 key 并集（批 12 §1.5）。
func TestProactiveMinusUnionCoversVanishedAccount(t *testing.T) {
	before := newProactiveTickStats()
	prior := newProactiveAccountStats()
	prior.Ticks = 3
	prior.Passed = 2
	prior.Exits[proactiveExitDeclined] = 2
	before.ByAccount[9] = prior
	before.Ticks = 3
	before.Passed = 2
	before.Exits[proactiveExitDeclined] = 2

	after := newProactiveTickStats()
	current := newProactiveAccountStats()
	current.Ticks = 1
	after.ByAccount[1] = current
	after.Ticks = 1

	delta := after.minus(before)
	gone, ok := delta.ByAccount[9]
	if !ok {
		t.Fatal("minus 必须遍历 before ∪ after 的 key 并集：「上一轮有、本轮无」的账号桶不能丢")
	}
	if gone.Ticks != -3 || gone.Passed != -2 || gone.Exits[proactiveExitDeclined] != -2 {
		t.Fatalf("消失账号的增量必须是原值的相反数，实际 %+v", gone)
	}
}

// proactiveUsersByAccount 只能由名单切片现算（批 12 §1.4 纪律）。
func TestProactiveUsersByAccountFromSlice(t *testing.T) {
	// 计数器里先造一个与名单**不一致**的诱饵桶：若实现从计数器/ByAccount 的 key 推导，
	// 本测试必红（这就是「usersByAccount 只能由名单切片现算」这条纪律的针）。
	proactiveStatsReset()
	t.Cleanup(func() { proactiveStatsReset() })
	recordProactiveTick(99)
	recordProactiveTick(99)
	users := []store.ArchiveUser{
		{AccountID: 1, UserID: "a"},
		{AccountID: 2, UserID: "b"},
		{AccountID: 1, UserID: "c"},
	}
	got := proactiveUsersByAccount(users)
	if len(got) != 2 || got[1] != 2 || got[2] != 1 {
		t.Fatalf("名单分桶不符：%v", got)
	}
	if len(proactiveUsersByAccount(nil)) != 0 {
		t.Fatal("空名单必须得到空分桶（不得由计数器或 ByAccount 的 key 推导）")
	}
}

// ── 批 12（P1-23b）：夜间推进每账号取生活配置 ───────────────────────────

func TestNightlyResolvesLifeConfigPerAccount(t *testing.T) {
	db := openGateDB(t)
	now := time.Date(2026, 12, 2, 23, 0, 0, 0, time.Local)
	u1 := seedGateUserForAccount(t, db, 1, "wx-night-a1", now, 7*time.Hour, true)
	u2 := seedGateUserForAccount(t, db, 2, "wx-night-a2", now, 7*time.Hour, true)
	for _, pair := range []struct {
		id  int64
		uid string
	}{{1, u1}, {2, u2}} {
		if err := db.SaveLifeProfile(pair.id, pair.uid, store.LifeProfile{
			WorldKind: "modern_human", WealthState: "comfortable",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SaveLifeJob(pair.id, pair.uid, store.LifeJob{
			Title: "工作", Kind: "job", IncomeCents: 10000, PaydayDay: 1,
			WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080, Status: "active",
		}); err != nil {
			t.Fatal(err)
		}
	}

	off, on := false, true
	var seen []int64
	lifeFor := func(accountID int64) config.LifeConfig {
		seen = append(seen, accountID)
		if accountID == 1 {
			return config.LifeConfig{Economy: &off}
		}
		return config.LifeConfig{Economy: &on}
	}

	stub := &proactiveStub{reply: `{"send":false}`}
	runNightlyOnceAt(context.Background(), db, func(int64) agent.Agent { return stub }, time.Local, false, lifeFor, now)

	// 接线断言：必须按每个用户的账号各取一次（针：换成固定全局值 ⇒ 本条必红）。
	if len(seen) != 2 || seen[0] != 1 || seen[1] != 2 {
		t.Fatalf("lifeFor 必须按账号各调用一次（顺序按名单），实际 %v", seen)
	}
	// 效果断言：每账号取值真生效 —— economy 开的账号建了钱包，关的没建。
	_, ok1, err1 := db.GetLifeWallet(1, u1)
	if err1 != nil {
		t.Fatalf("读账号 1 钱包失败：%v", err1)
	}
	_, ok2, err2 := db.GetLifeWallet(2, u2)
	if err2 != nil {
		t.Fatalf("读账号 2 钱包失败：%v", err2)
	}
	if ok1 {
		t.Fatal("账号 1 的 economy 被 resolver 关掉 ⇒ 不得建钱包")
	}
	if !ok2 {
		t.Fatal("账号 2 的 economy 被 resolver 打开 ⇒ 必须建钱包（每账号取值真生效）")
	}
}
