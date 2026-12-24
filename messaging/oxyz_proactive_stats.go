package messaging

import (
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 批 10（R11）：主动引擎可观测性计数位。
// 批 12（P1-23）：**按 accountID 分桶** —— v1 现网是每账号一条 `gate summary … account=N`，
// 批 10 只打一条全局 `tick summary` ⇒ 「账号 2 那位本周为什么没被主动找」仍然答不出（相对 v1 的回退）。
//
// 目的：把「她为什么没主动来」（被某道门挡住）与「引擎根本没跑」（零轮次）区分开，
// **并且能说出是哪个账号**。
//
// 形状：包级累加计数器 + 每轮增量报告。**不落库**——v1 的 `oxyz_proactive_gate_stats`
// 精确列定义拿不到，且新增表属 schema 变更（批 12 硬约束：零 DDL）。
// 累加型计数器的判据只能是「两次读数差」（行存在≠刚撞过），故测试一律 reset→跑→读增量。
//
// 计数位分两层（原因见 proactiveStatsViolations 的 E1/E2）：
//   - 整轮层：rounds / rounds_looped / quiet_hours / list_users_failed（**没有账号维度，不进桶**）
//   - 每用户层：ticks / 每用户门 / passed / 各类出口（**每账号一个桶**）
//
// ⚠ 本文件只加读数，不改任何判定：门的位置、顺序、阈值全部原样（队长裁定 §⑤ 选 B）。

const (
	proactiveGateQuietHours        = "quiet_hours"
	proactiveGateListUsersFailed   = "list_users_failed"
	proactiveGateAccountNotAllowed = "account_not_allowed"
	proactiveGateDND               = "dnd"
	proactiveGateStateUnavailable  = "state_unavailable"
	proactiveGateDailyCap          = "daily_cap"
	proactiveGateMinInterval       = "min_interval"
	proactiveGateMinGap            = "min_gap"
	proactiveGateLowScore          = "low_score"
	proactiveGateAskInterval       = "ask_interval"
)

const (
	proactiveExitDecideFailed = "decide_failed"
	proactiveExitStateBlocked = "state_blocked"
	proactiveExitDeclined     = "declined"
	proactiveExitSendFailed   = "send_failed"
	proactiveExitSent         = "sent"
)

// proactiveRoundGates 是整轮 return 的门：它们发生在用户循环之前，不消耗 tick，也没有账号维度。
var proactiveRoundGates = []string{proactiveGateQuietHours, proactiveGateListUsersFailed}

// proactiveUserGates 是每用户 continue 的门，含判定前的 account_not_allowed。
var proactiveUserGates = []string{
	proactiveGateAccountNotAllowed,
	proactiveGateDND,
	proactiveGateStateUnavailable,
	proactiveGateDailyCap,
	proactiveGateMinInterval,
	proactiveGateMinGap,
	proactiveGateLowScore,
	proactiveGateAskInterval,
}

// proactiveExitNames 是判定后的出口。
var proactiveExitNames = []string{
	proactiveExitDecideFailed,
	proactiveExitStateBlocked,
	proactiveExitDeclined,
	proactiveExitSendFailed,
	proactiveExitSent,
}

// proactiveAccountSummaryLimit 是每轮账号行的硬上限（批 12 §1.7）：
// 1 条全局 + ≤32 条账号行，防账号数异常增长刷屏。**写死，不做成配置**。
const proactiveAccountSummaryLimit = 32

func proactiveAllGateNames() []string {
	names := make([]string, 0, len(proactiveRoundGates)+len(proactiveUserGates))
	names = append(names, proactiveRoundGates...)
	names = append(names, proactiveUserGates...)
	return names
}

// assertProactiveGateName / assertProactiveExitName：门名/出口名白名单（批 12 §1.8）。
//
// 不校验的话，表外名字会写进 map，但 gateBreakdown 与两个 sum 都不计它
// ⇒ 日志里看不见、等式会红但读数缺，A13 同族（取值表与校验不同源）。
// 表外值直接 panic：这是编程错误，生产调用点全用常量，恒不触发。
func assertProactiveName(kind, name string, allowed []string) {
	for _, candidate := range allowed {
		if candidate == name {
			return
		}
	}
	panic("proactive: 未知" + kind + "名 " + name + "（不在取值表内）")
}

// proactiveAccountStats 是单个账号的桶：只含每用户层（整轮门没有账号，不进桶）。
type proactiveAccountStats struct {
	Ticks  int
	Passed int
	Gates  map[string]int // 只预填 proactiveUserGates
	Exits  map[string]int // proactiveExitNames
}

func newProactiveAccountStats() proactiveAccountStats {
	bucket := proactiveAccountStats{Gates: map[string]int{}, Exits: map[string]int{}}
	for _, name := range proactiveUserGates {
		bucket.Gates[name] = 0
	}
	for _, name := range proactiveExitNames {
		bucket.Exits[name] = 0
	}
	return bucket
}

func (b proactiveAccountStats) clone() proactiveAccountStats {
	out := proactiveAccountStats{
		Ticks:  b.Ticks,
		Passed: b.Passed,
		Gates:  make(map[string]int, len(b.Gates)),
		Exits:  make(map[string]int, len(b.Exits)),
	}
	for name, hits := range b.Gates {
		out.Gates[name] = hits
	}
	for name, hits := range b.Exits {
		out.Exits[name] = hits
	}
	return out
}

func (b proactiveAccountStats) userGateSum() int {
	sum := 0
	for _, name := range proactiveUserGates {
		sum += b.Gates[name]
	}
	return sum
}

func (b proactiveAccountStats) exitSum() int {
	sum := 0
	for _, name := range proactiveExitNames {
		sum += b.Exits[name]
	}
	return sum
}

func (b proactiveAccountStats) gateBreakdown() string {
	parts := make([]string, 0, len(proactiveUserGates))
	for _, name := range proactiveUserGates {
		parts = append(parts, name+"="+strconv.Itoa(b.Gates[name]))
	}
	return strings.Join(parts, " ")
}

func (b proactiveAccountStats) exitBreakdown() string {
	parts := make([]string, 0, len(proactiveExitNames))
	for _, name := range proactiveExitNames {
		parts = append(parts, name+"="+strconv.Itoa(b.Exits[name]))
	}
	return strings.Join(parts, " ")
}

// proactiveTickStats 是累加计数快照。
type proactiveTickStats struct {
	Rounds       int
	RoundsLooped int
	Ticks        int
	Passed       int
	Gates        map[string]int
	Exits        map[string]int
	// ByAccount 批 12：每账号桶。**只含每用户层**；整轮门不归任何账号。
	ByAccount map[int64]proactiveAccountStats
}

func newProactiveTickStats() proactiveTickStats {
	stats := proactiveTickStats{Gates: map[string]int{}, Exits: map[string]int{}, ByAccount: map[int64]proactiveAccountStats{}}
	for _, name := range proactiveAllGateNames() {
		stats.Gates[name] = 0
	}
	for _, name := range proactiveExitNames {
		stats.Exits[name] = 0
	}
	return stats
}

// bucket 取（或初始化）某账号的桶。map 值不可寻址，调用方改完必须写回。
func (s *proactiveTickStats) bucket(accountID int64) proactiveAccountStats {
	if bucket, ok := s.ByAccount[accountID]; ok {
		return bucket
	}
	return newProactiveAccountStats()
}

func (s proactiveTickStats) clone() proactiveTickStats {
	out := proactiveTickStats{
		Rounds:       s.Rounds,
		RoundsLooped: s.RoundsLooped,
		Ticks:        s.Ticks,
		Passed:       s.Passed,
		Gates:        make(map[string]int, len(s.Gates)),
		Exits:        make(map[string]int, len(s.Exits)),
		ByAccount:    make(map[int64]proactiveAccountStats, len(s.ByAccount)),
	}
	for name, hits := range s.Gates {
		out.Gates[name] = hits
	}
	for name, hits := range s.Exits {
		out.Exits[name] = hits
	}
	for id, bucket := range s.ByAccount {
		out.ByAccount[id] = bucket.clone()
	}
	return out
}

// minus 返回本轮增量（两次读数差）。累加型计数器只能这样判「刚撞过」。
//
// ⚠ 批 12 §1.5：分桶后**必须遍历 `before ∪ after` 的 key 并集**。
// 只遍历 after（或只遍历 out 这个新建的空 map）会漏掉「上一轮有、本轮无」的账号桶
// ⇒ 那些账号的增量恒为 0 甚至整桶缺失 ⇒ E5（桶和 == 全局）假绿。
func (s proactiveTickStats) minus(before proactiveTickStats) proactiveTickStats {
	out := newProactiveTickStats()
	out.Rounds = s.Rounds - before.Rounds
	out.RoundsLooped = s.RoundsLooped - before.RoundsLooped
	out.Ticks = s.Ticks - before.Ticks
	out.Passed = s.Passed - before.Passed
	for name := range out.Gates {
		out.Gates[name] = s.Gates[name] - before.Gates[name]
	}
	for name := range out.Exits {
		out.Exits[name] = s.Exits[name] - before.Exits[name]
	}
	ids := map[int64]struct{}{}
	for id := range s.ByAccount {
		ids[id] = struct{}{}
	}
	for id := range before.ByAccount {
		ids[id] = struct{}{}
	}
	for id := range ids {
		after := s.ByAccount[id]
		prior := before.ByAccount[id]
		bucket := newProactiveAccountStats()
		bucket.Ticks = after.Ticks - prior.Ticks
		bucket.Passed = after.Passed - prior.Passed
		for name := range bucket.Gates {
			bucket.Gates[name] = after.Gates[name] - prior.Gates[name]
		}
		for name := range bucket.Exits {
			bucket.Exits[name] = after.Exits[name] - prior.Exits[name]
		}
		out.ByAccount[id] = bucket
	}
	return out
}

func (s proactiveTickStats) gate(name string) int { return s.Gates[name] }

func (s proactiveTickStats) exit(name string) int { return s.Exits[name] }

func (s proactiveTickStats) roundGateSum() int {
	sum := 0
	for _, name := range proactiveRoundGates {
		sum += s.Gates[name]
	}
	return sum
}

func (s proactiveTickStats) userGateSum() int {
	sum := 0
	for _, name := range proactiveUserGates {
		sum += s.Gates[name]
	}
	return sum
}

func (s proactiveTickStats) exitSum() int {
	sum := 0
	for _, name := range proactiveExitNames {
		sum += s.Exits[name]
	}
	return sum
}

// gateBreakdown 按固定顺序渲染门计数，供日志与断言失败信息使用。
func (s proactiveTickStats) gateBreakdown() string {
	parts := make([]string, 0, len(proactiveAllGateNames()))
	for _, name := range proactiveAllGateNames() {
		parts = append(parts, name+"="+strconv.Itoa(s.Gates[name]))
	}
	return strings.Join(parts, " ")
}

func (s proactiveTickStats) exitBreakdown() string {
	parts := make([]string, 0, len(proactiveExitNames))
	for _, name := range proactiveExitNames {
		parts = append(parts, name+"="+strconv.Itoa(s.Exits[name]))
	}
	return strings.Join(parts, " ")
}

// accountIDs 返回「名单账号 ∪ 已有桶」的升序集合（确定性输出，测试可断言）。
func (s proactiveTickStats) accountIDs(usersByAccount map[int64]int) []int64 {
	seen := map[int64]struct{}{}
	for id := range usersByAccount {
		seen[id] = struct{}{}
	}
	for id := range s.ByAccount {
		seen[id] = struct{}{}
	}
	ids := make([]int64, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// formatRoundSummary / formatAccountSummary 是**纯函数**（批 12 §1.5 针 2 要求）：
// 日志断言不能只读内存结构，必须能断言字符串；这两个函数由 publishProactiveRound 真调用（A11）。
func formatRoundSummary(delta proactiveTickStats, totalUsers int) string {
	return "tick summary: rounds=" + strconv.Itoa(delta.Rounds) +
		" rounds_looped=" + strconv.Itoa(delta.RoundsLooped) +
		" ticks=" + strconv.Itoa(delta.Ticks) +
		" users=" + strconv.Itoa(totalUsers) +
		" passed=" + strconv.Itoa(delta.Passed) +
		" gates{" + delta.gateBreakdown() + "}" +
		" exits{" + delta.exitBreakdown() + "}"
}

func formatAccountSummary(accountID int64, bucket proactiveAccountStats, users int) string {
	return "tick summary account=" + strconv.FormatInt(accountID, 10) +
		": ticks=" + strconv.Itoa(bucket.Ticks) +
		" users=" + strconv.Itoa(users) +
		" passed=" + strconv.Itoa(bucket.Passed) +
		" gates{" + bucket.gateBreakdown() + "}" +
		" exits{" + bucket.exitBreakdown() + "}"
}

var (
	proactiveStatsMu sync.Mutex
	proactiveStats   = newProactiveTickStats()
)

func proactiveStatsSnapshot() proactiveTickStats {
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	return proactiveStats.clone()
}

func proactiveStatsReset() {
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats = newProactiveTickStats()
}

func recordProactiveRound() {
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats.Rounds++
}

func recordProactiveRoundsLooped() {
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats.RoundsLooped++
}

func recordProactiveTick(accountID int64) {
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats.Ticks++
	bucket := proactiveStats.bucket(accountID)
	bucket.Ticks++
	proactiveStats.ByAccount[accountID] = bucket
}

func recordProactivePassed(accountID int64) {
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats.Passed++
	bucket := proactiveStats.bucket(accountID)
	bucket.Passed++
	proactiveStats.ByAccount[accountID] = bucket
}

// recordProactiveRoundGate 只记整轮门（quiet_hours / list_users_failed）：全局，无账号维度。
func recordProactiveRoundGate(name string) {
	assertProactiveName("整轮门", name, proactiveRoundGates)
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats.Gates[name]++
}

// recordProactiveUserGate 记每用户门：全局 + 该账号桶。
func recordProactiveUserGate(accountID int64, name string) {
	assertProactiveName("每用户门", name, proactiveUserGates)
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats.Gates[name]++
	bucket := proactiveStats.bucket(accountID)
	bucket.Gates[name]++
	proactiveStats.ByAccount[accountID] = bucket
}

func recordProactiveExit(accountID int64, name string) {
	assertProactiveName("出口", name, proactiveExitNames)
	proactiveStatsMu.Lock()
	defer proactiveStatsMu.Unlock()
	proactiveStats.Exits[name]++
	bucket := proactiveStats.bucket(accountID)
	bucket.Exits[name]++
	proactiveStats.ByAccount[accountID] = bucket
}

// proactiveUsersByAccount 由**名单切片**现算每账号用户数（批 12 §1.4 纪律）。
//
// ⚠⚠ **只能由 users 切片现算，不得由计数器或 ByAccount 的 key 推导。**
// 否则 per-bucket E4（bucket.Ticks == usersByAccount[id]）与桶计数**同源**
// ⇒ 退化成 `0 == 0` 假绿，把 E4 这道「唯一能抓整段摘掉写入」的防线弄没。
func proactiveUsersByAccount(users []store.ArchiveUser) map[int64]int {
	out := map[int64]int{}
	for _, user := range users {
		out[user.AccountID]++
	}
	return out
}

// proactiveRoundReport 是单轮报告：增量计数 + 本轮名单长度 + 等式自检结果。
type proactiveRoundReport struct {
	Stats          proactiveTickStats
	Users          int
	UsersByAccount map[int64]int
	Looped         bool
	Violations     []string
}

var (
	proactiveLastRoundMu sync.Mutex
	proactiveLastRound   = proactiveRoundReport{Stats: newProactiveTickStats()}
)

func proactiveLastRoundReport() proactiveRoundReport {
	proactiveLastRoundMu.Lock()
	defer proactiveLastRoundMu.Unlock()
	report := proactiveLastRound
	report.Stats = report.Stats.clone()
	report.UsersByAccount = make(map[int64]int, len(proactiveLastRound.UsersByAccount))
	for id, n := range proactiveLastRound.UsersByAccount {
		report.UsersByAccount[id] = n
	}
	report.Violations = append([]string(nil), report.Violations...)
	return report
}

func proactiveLastRoundReset() {
	proactiveLastRoundMu.Lock()
	defer proactiveLastRoundMu.Unlock()
	proactiveLastRound = proactiveRoundReport{Stats: newProactiveTickStats()}
}

// proactiveStatsViolations 返回等式不成立的说明；全部成立时返回 nil。
//
// 五条等式（批 12：E1 全局；E2/E3/E4 **逐桶各算一遍并全局保留**；E5 新增）：
//
//	E1 整轮层（全局）：rounds == roundGateSum + roundsLooped
//	   门 1/2 在用户循环**之前**整轮 return，不消耗 tick，也没有账号维度。
//	E2 每用户层：ticks == userGateSum + passed（全局 ＋ 逐桶）
//	E3 出口层：passed == exitSum（全局 ＋ 逐桶）
//	E4 名单对账：looped ⇒ ticks == users（全局 ＋ 逐桶）
//	E5 桶和对账：Σ桶 == 全局（Ticks / Passed / 每道每用户门 / 每个出口）
//
// ⚠⚠ **E4 不得删**（总把关 19:3x 裁定）。它是**唯一**能抓住
// 「循环里所有每用户计数位被同摘」的防线：那种情况下 E2 退化为 `0 == 0 + 0`、
// E3 退化为 `0 == 0`、E1 仍成立 ⇒ 只有 E4 会红。
// ⚠ 边界更正（批 11 实测）：只同摘 `tick`+`passed`（出口仍在）时 E3 也会红；
// E4 的不可替代性体现在「连出口与门一起摘」那种形状上。
// ⚠ 分桶后 E4 **多一道**：per-bucket E4 抓「只摘某账号桶的写入」。
// ——「只摘某账号桶的写入」有**两种形状**，红绿分布不同（批 13 第 0 组实测，
// 见 messaging/proactive_bucket_shape_test.go）：
//
//	形状 A：该账号的**桶完全不写**、全局照写
//	        ⇒ 全局 E1–E4 **全部仍成立**，只有 per-bucket E4 与 E5 会红。
//	形状 B：该账号的 **tick 只写桶不写全局**，门与出口仍写全局
//	        ⇒ 全局 **E2 与 E4 都会红**（`E2 ticks=1 != userGates=1+passed=1`）。
//
// ⚠ 早先这里只写了形状 A（"全局 E1–E4 全部仍成立"），会误导后人以为全局等式在
// 任何「只摘某账号桶」下都绿 —— 总把关 P3 实测形状 B 下全局 E2 也红。
// ⇒ 因此 `usersByAccount` 必须由名单切片现算（见 proactiveUsersByAccount）。
func proactiveStatsViolations(s proactiveTickStats, usersByAccount map[int64]int, totalUsers int, looped bool) []string {
	var out []string
	if s.Rounds != s.roundGateSum()+s.RoundsLooped {
		out = append(out, "E1 rounds="+strconv.Itoa(s.Rounds)+" != roundGates="+strconv.Itoa(s.roundGateSum())+"+roundsLooped="+strconv.Itoa(s.RoundsLooped))
	}
	if s.Ticks != s.userGateSum()+s.Passed {
		out = append(out, "E2 ticks="+strconv.Itoa(s.Ticks)+" != userGates="+strconv.Itoa(s.userGateSum())+"+passed="+strconv.Itoa(s.Passed))
	}
	if s.Passed != s.exitSum() {
		out = append(out, "E3 passed="+strconv.Itoa(s.Passed)+" != exits="+strconv.Itoa(s.exitSum()))
	}
	if looped && s.Ticks != totalUsers {
		out = append(out, "E4 ticks="+strconv.Itoa(s.Ticks)+" != users="+strconv.Itoa(totalUsers))
	}

	// —— 逐桶 E2/E3/E4 + 名单外桶 ——
	for _, id := range s.accountIDs(usersByAccount) {
		bucket, hasBucket := s.ByAccount[id]
		users, inList := usersByAccount[id]
		tag := "account=" + strconv.FormatInt(id, 10)
		if !inList {
			out = append(out, "B "+tag+" 有桶但不在本轮名单里（桶写入串账号）")
			continue
		}
		if !hasBucket {
			bucket = newProactiveAccountStats()
		}
		if bucket.Ticks != bucket.userGateSum()+bucket.Passed {
			out = append(out, "E2 "+tag+" ticks="+strconv.Itoa(bucket.Ticks)+" != userGates="+strconv.Itoa(bucket.userGateSum())+"+passed="+strconv.Itoa(bucket.Passed))
		}
		if bucket.Passed != bucket.exitSum() {
			out = append(out, "E3 "+tag+" passed="+strconv.Itoa(bucket.Passed)+" != exits="+strconv.Itoa(bucket.exitSum()))
		}
		if looped && bucket.Ticks != users {
			out = append(out, "E4 "+tag+" ticks="+strconv.Itoa(bucket.Ticks)+" != users="+strconv.Itoa(users))
		}
	}

	// —— E5 桶和 == 全局 ——
	sumTicks, sumPassed := 0, 0
	sumGates := map[string]int{}
	sumExits := map[string]int{}
	for _, bucket := range s.ByAccount {
		sumTicks += bucket.Ticks
		sumPassed += bucket.Passed
		for name, hits := range bucket.Gates {
			sumGates[name] += hits
		}
		for name, hits := range bucket.Exits {
			sumExits[name] += hits
		}
	}
	if sumTicks != s.Ticks {
		out = append(out, "E5 Σ桶ticks="+strconv.Itoa(sumTicks)+" != 全局ticks="+strconv.Itoa(s.Ticks))
	}
	if sumPassed != s.Passed {
		out = append(out, "E5 Σ桶passed="+strconv.Itoa(sumPassed)+" != 全局passed="+strconv.Itoa(s.Passed))
	}
	for _, name := range proactiveUserGates {
		if sumGates[name] != s.Gates[name] {
			out = append(out, "E5 Σ桶gate["+name+"]="+strconv.Itoa(sumGates[name])+" != 全局="+strconv.Itoa(s.Gates[name]))
		}
	}
	for _, name := range proactiveExitNames {
		if sumExits[name] != s.Exits[name] {
			out = append(out, "E5 Σ桶exit["+name+"]="+strconv.Itoa(sumExits[name])+" != 全局="+strconv.Itoa(s.Exits[name]))
		}
	}
	// 整轮门触发（looped=false）时所有桶必须为空（整轮门不归任何账号）。
	if !looped && len(s.ByAccount) > 0 {
		out = append(out, "B 整轮未进循环却有账号桶："+strconv.Itoa(len(s.ByAccount))+" 个")
	}
	return out
}

// publishProactiveRound 计算本轮增量、跑等式自检、写日志。
// 由 runProactiveOnceAt 的 defer 调用 ⇒ 整轮 return 的两条门也留读数。
//
// ⚠ defer 的语义必须保留（总把关 19:3x 裁定）：调用方传进来的 `usersByAccount` / `totalUsers` / `looped`
// 是**当时值**，但 defer 闭包在函数退出时才求值 —— 循环中途 panic 也会先把这一轮
// **不平衡的汇总打出去**（ticks/gates/passed/exits 停在 panic 那一刻）。
// 这是「引擎半路死」在日志里**唯一的痕迹**；**不要改成「panic 就不打」**。
// ⚠ `usersByAccount` **只能在 defer 闭包里由 users 切片现算**（见 proactiveUsersByAccount）。
func publishProactiveRound(before proactiveTickStats, usersByAccount map[int64]int, totalUsers int, looped bool) {
	delta := proactiveStatsSnapshot().minus(before)
	report := proactiveRoundReport{
		Stats:          delta,
		Users:          totalUsers,
		UsersByAccount: usersByAccount,
		Looped:         looped,
		Violations:     proactiveStatsViolations(delta, usersByAccount, totalUsers, looped),
	}
	proactiveLastRoundMu.Lock()
	proactiveLastRound = report
	proactiveLastRoundMu.Unlock()

	// 汇总无条件打（v1「0 命中时汇总日志本身不打」正是无法归因的成因之一）。
	log.Printf("[oxyz-proactive] %s", formatRoundSummary(delta, totalUsers))
	ids := delta.accountIDs(usersByAccount)
	for index, id := range ids {
		if index >= proactiveAccountSummaryLimit {
			log.Printf("[oxyz-proactive] ... %d more accounts truncated", len(ids)-proactiveAccountSummaryLimit)
			break
		}
		bucket, ok := delta.ByAccount[id]
		if !ok {
			bucket = newProactiveAccountStats()
		}
		log.Printf("[oxyz-proactive] %s", formatAccountSummary(id, bucket, usersByAccount[id]))
	}
	if len(report.Violations) > 0 {
		log.Printf("[oxyz-proactive] STATS INVARIANT VIOLATED: %s", strings.Join(report.Violations, "；"))
	}
}
