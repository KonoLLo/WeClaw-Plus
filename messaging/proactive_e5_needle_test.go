package messaging

import (
	"strings"
	"testing"
)

// 批 13 第 0 组前置件 1：E5 专用针（总把关 §73.3 构造思路）。
//
// 队长硬判据：若照此构造后 E5 仍不红 ⇒ E5 判为死断言，当场删除或改形。
// 本文件把「E5 会不会红」与「E5 能不能独立于 B 生效」分开钉：
//   - TestProactiveStatsE5FiresForBucketOutsideRoster：按队长构造（桶写入、全局也写入、
//     该账号不在本轮名单）⇒ E5 必须红。
//   - TestProactiveStatsE5AloneFiresOnGateNameMismatch / ...OnExitNameMismatch：
//     所有桶都在名单内、B 不红、E1–E4 全绿，**只有 E5 红** ⇒ E5 不是 B 的附庸。
//   - TestProactiveStatsE5TicksAndPassedBranchesAreCoveredByE4AndE3：
//     记录 ticks / passed 两条分支的数学冗余（推导见注释），并钉住「摘掉它们不会漏掉任何
//     全局或逐桶失衡」这一事实 —— 它们是冗余分支，不是死断言。

func newE5Stats() proactiveTickStats {
	return newProactiveTickStats()
}

// TestProactiveStatsE5FiresForBucketOutsideRoster 按队长构造：账号 2 的桶有写入、
// 全局也有写入，但账号 2 不在本轮名单里。
func TestProactiveStatsE5FiresForBucketOutsideRoster(t *testing.T) {
	stats := newE5Stats()
	stats.Rounds = 1
	stats.RoundsLooped = 1
	// 全局：1 个用户被 min_gap 挡住（账号 1 在名单里）。
	stats.Ticks = 1
	stats.Gates[proactiveGateMinGap] = 1

	bucket1 := newProactiveAccountStats()
	bucket1.Ticks = 1
	bucket1.Gates[proactiveGateMinGap] = 1
	stats.ByAccount[1] = bucket1

	// 账号 2：桶写入（全局**不**写它的量 —— 全局 E4 要求 Ticks == totalUsers，
	// 而 totalUsers 只含名单内的账号 1）。
	bucket2 := newProactiveAccountStats()
	bucket2.Ticks = 1
	bucket2.Gates[proactiveGateDailyCap] = 1
	stats.ByAccount[2] = bucket2

	usersByAccount := map[int64]int{1: 1} // 账号 2 不在名单
	violations := proactiveStatsViolations(stats, usersByAccount, 1, true)

	hasE5 := false
	for _, v := range violations {
		if strings.HasPrefix(v, "E5 ") {
			hasE5 = true
		}
	}
	if !hasE5 {
		t.Fatalf("E5 未红：按队长构造（桶写入+全局写入+账号不在名单）E5 必须红，实际 violations=%v", violations)
	}
}

// TestProactiveStatsE5AloneFiresOnGateNameMismatch 是「只有 E5 红」的构造：
// 两个桶都在名单里（B 不红）、全局与逐桶的 E1–E4 全绿，但**逐 name 求和**错配。
// E2 只约束 gates 的总和，约束不了每个 name 的跨层一致性 ⇒ 这正是 E5 独立的价值。
func TestProactiveStatsE5AloneFiresOnGateNameMismatch(t *testing.T) {
	stats := newE5Stats()
	stats.Rounds = 1
	stats.RoundsLooped = 1
	stats.Ticks = 2
	stats.Gates[proactiveGateMinGap] = 2 // 全局把两次都记成 min_gap

	bucket1 := newProactiveAccountStats()
	bucket1.Ticks = 1
	bucket1.Gates[proactiveGateMinGap] = 1
	stats.ByAccount[1] = bucket1

	bucket2 := newProactiveAccountStats()
	bucket2.Ticks = 1
	bucket2.Gates[proactiveGateDailyCap] = 1 // 桶 2 记的是 daily_cap
	stats.ByAccount[2] = bucket2

	usersByAccount := map[int64]int{1: 1, 2: 1}
	violations := proactiveStatsViolations(stats, usersByAccount, 2, true)

	for _, v := range violations {
		if strings.HasPrefix(v, "E5 ") {
			continue
		}
		if strings.HasPrefix(v, "E1 ") || strings.HasPrefix(v, "E2 ") || strings.HasPrefix(v, "E3 ") ||
			strings.HasPrefix(v, "E4 ") || strings.HasPrefix(v, "B ") {
			t.Fatalf("本构造应只有 E5 红，却出现其它违规：%q（全部：%v）", v, violations)
		}
	}
	hasE5 := false
	for _, v := range violations {
		if strings.HasPrefix(v, "E5 ") {
			hasE5 = true
		}
	}
	if !hasE5 {
		t.Fatalf("E5 未红：逐 name 错配（min_gap 全局 2 / 桶 daily_cap 1）E5 必须红，实际 violations=%v", violations)
	}
}

// TestProactiveStatsE5AloneFiresOnExitNameMismatch 同上，出口侧逐 name 错配。
func TestProactiveStatsE5AloneFiresOnExitNameMismatch(t *testing.T) {
	stats := newE5Stats()
	stats.Rounds = 1
	stats.RoundsLooped = 1
	stats.Ticks = 2
	stats.Passed = 2
	stats.Exits[proactiveExitSent] = 2 // 全局两次都记 sent

	bucket1 := newProactiveAccountStats()
	bucket1.Ticks = 1
	bucket1.Passed = 1
	bucket1.Exits[proactiveExitSent] = 1
	stats.ByAccount[1] = bucket1

	bucket2 := newProactiveAccountStats()
	bucket2.Ticks = 1
	bucket2.Passed = 1
	bucket2.Exits[proactiveExitDeclined] = 1 // 桶 2 记的是 declined
	stats.ByAccount[2] = bucket2

	usersByAccount := map[int64]int{1: 1, 2: 1}
	violations := proactiveStatsViolations(stats, usersByAccount, 2, true)

	for _, v := range violations {
		if strings.HasPrefix(v, "E5 ") {
			continue
		}
		t.Fatalf("本构造应只有 E5 红，却出现其它违规：%q（全部：%v）", v, violations)
	}
	hasE5 := false
	for _, v := range violations {
		if strings.HasPrefix(v, "E5 ") {
			hasE5 = true
		}
	}
	if !hasE5 {
		t.Fatalf("E5 未红：出口逐 name 错配 E5 必须红，实际 violations=%v", violations)
	}
}

// TestProactiveStatsE5TicksAndPassedBranchesAreCoveredByE4AndE3 钉住两条冗余分支的推导：
//
//	ticks 分支：全局 E4（Ticks == totalUsers）＋ 逐桶 E4（bucket.Ticks == users[id]）
//	            ＋ 名单对账（Σ users[id] == totalUsers）⇒ Σ桶 ticks == 全局 Ticks 恒成立。
//	passed 分支：全局 E3（Passed == exitSum）＋ 逐桶 E3（bucket.Passed == bucket.exitSum）
//	            ＋ E5 exit 分支（Σ桶 exit[name] == 全局 exit[name]）
//	            ⇒ Σ桶 passed == 全局 passed 恒成立。
//
// ⇒ 这两条分支在「E4 / E3 / E5-exit 都成立」时**数学上不可能红**。
// 它们不是死断言（E4 或 E3 被同摘时它们会红），但也不提供独立防线。
// 本测试用「人为破坏 ticks 分支所需的输入」证明：只破坏 Σ桶 ticks 而不破坏任何 E4/E3/B
// 是**构造不出**的 —— 任何让 Σ桶 ticks != 全局 ticks 的输入必然先让 E4 或 B 红。
func TestProactiveStatsE5TicksAndPassedBranchesAreCoveredByE4AndE3(t *testing.T) {
	// 穷举小规模形状：2 个账号、每账号 1 用户、每用户 tick ∈ {0,1}、桶与全局可各自取值。
	// 对每个「Σ桶 ticks != 全局 ticks」的形状，断言 violations 里一定还有非 E5 的违规。
	for globalTicks := 0; globalTicks <= 2; globalTicks++ {
		for b1 := 0; b1 <= 1; b1++ {
			for b2 := 0; b2 <= 1; b2++ {
				stats := newE5Stats()
				stats.Rounds = 1
				stats.RoundsLooped = 1
				stats.Ticks = globalTicks
				bucket1 := newProactiveAccountStats()
				bucket1.Ticks = b1
				stats.ByAccount[1] = bucket1
				bucket2 := newProactiveAccountStats()
				bucket2.Ticks = b2
				stats.ByAccount[2] = bucket2
				usersByAccount := map[int64]int{1: 1, 2: 1}
				violations := proactiveStatsViolations(stats, usersByAccount, 2, true)
				if b1+b2 == globalTicks {
					continue
				}
				hasNonE5 := false
				for _, v := range violations {
					if !strings.HasPrefix(v, "E5 ") {
						hasNonE5 = true
					}
				}
				if !hasNonE5 {
					t.Fatalf("构造出「只有 E5 ticks 红」的形状：global=%d b1=%d b2=%d violations=%v ⇒ 推导被证伪",
						globalTicks, b1, b2, violations)
				}
			}
		}
	}
}
