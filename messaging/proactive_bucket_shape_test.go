package messaging

import (
	"strings"
	"testing"
)

// 批 13 第 0 组前置件 2：把 oxyz_proactive_stats.go:477 那句注释改成与实测一致。
//
// 原注释写「只摘某账号桶 ⇒ 全局 E1–E4 全部仍成立」，总把关 P3 实测「全局 E2 也红」。
// 本文件把**两种**「只摘某账号桶的写入」的形状都跑一遍，钉住各自真实的红绿分布：
//
//	形状 A（批 12 P1b）：该账号的桶**完全不写**，全局照写
//	                   ⇒ 全局 E1–E4 全绿，只有 per-bucket E4 与 E5 红。
//	形状 B（总把关 P3）：该账号的 **tick 只写桶不写全局**，门与出口仍写全局
//	                   ⇒ 全局 E2 与全局 E4 都红。
//
// 两条都成立 ⇒ 注释必须同时写明，不能只写形状 A。
func TestProactiveStatsBucketOnlyUnwireShapes(t *testing.T) {
	t.Run("形状A_桶完全不写_全局照写", func(t *testing.T) {
		stats := newProactiveTickStats()
		stats.Rounds = 1
		stats.RoundsLooped = 1
		stats.Ticks = 2
		stats.Gates[proactiveGateMinGap] = 1
		stats.Passed = 1
		stats.Exits[proactiveExitSent] = 1

		bucket1 := newProactiveAccountStats()
		bucket1.Ticks = 1
		bucket1.Gates[proactiveGateMinGap] = 1
		stats.ByAccount[1] = bucket1
		// 账号 2 的桶完全不写。

		usersByAccount := map[int64]int{1: 1, 2: 1}
		violations := proactiveStatsViolations(stats, usersByAccount, 2, true)
		got := map[string]bool{}
		for _, v := range violations {
			got[strings.SplitN(v, " ", 2)[0]] = true
		}
		// 全局 E1–E4 必须全绿。
		for _, want := range []string{"E1", "E2", "E3", "E4"} {
			if hasGlobal(violations, want) {
				t.Fatalf("形状 A 的全局 %s 不该红：%v", want, violations)
			}
		}
		// per-bucket E4 与 E5 必须红。
		if !hasBucket(violations, "E4") {
			t.Fatalf("形状 A 的 per-bucket E4 必须红：%v", violations)
		}
		if !got["E5"] {
			t.Fatalf("形状 A 的 E5 必须红：%v", violations)
		}
	})

	t.Run("形状B_tick只写桶不写全局", func(t *testing.T) {
		stats := newProactiveTickStats()
		stats.Rounds = 1
		stats.RoundsLooped = 1
		stats.Ticks = 1 // 账号 2 的 tick 没写全局
		stats.Gates[proactiveGateMinGap] = 1
		stats.Passed = 1
		stats.Exits[proactiveExitSent] = 1

		bucket1 := newProactiveAccountStats()
		bucket1.Ticks = 1
		bucket1.Gates[proactiveGateMinGap] = 1
		stats.ByAccount[1] = bucket1
		bucket2 := newProactiveAccountStats()
		bucket2.Ticks = 1
		bucket2.Passed = 1
		bucket2.Exits[proactiveExitSent] = 1
		stats.ByAccount[2] = bucket2

		usersByAccount := map[int64]int{1: 1, 2: 1}
		violations := proactiveStatsViolations(stats, usersByAccount, 2, true)
		if !hasGlobal(violations, "E2") {
			t.Fatalf("形状 B 的全局 E2 必须红（总把关 P3 实测）：%v", violations)
		}
		if !hasGlobal(violations, "E4") {
			t.Fatalf("形状 B 的全局 E4 必须红：%v", violations)
		}
	})
}

// hasGlobal 判断 violations 里有没有**全局**（不带 account= 标签）的某条等式。
func hasGlobal(violations []string, prefix string) bool {
	for _, v := range violations {
		if strings.HasPrefix(v, prefix+" ") && !strings.Contains(v, "account=") {
			return true
		}
	}
	return false
}

// hasBucket 判断 violations 里有没有带 account= 标签的某条等式。
func hasBucket(violations []string, prefix string) bool {
	for _, v := range violations {
		if strings.HasPrefix(v, prefix+" ") && strings.Contains(v, "account=") {
			return true
		}
	}
	return false
}
