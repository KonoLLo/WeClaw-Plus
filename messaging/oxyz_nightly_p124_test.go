package messaging

// P1-24：life_backfill 的终态必须从 DB 读、如实落库。
// 摘线口径：把 MarkOXYZJob("done") 放回 if 链外 ⇒ 两根针都会红。

import (
	"context"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
)

func runP124(t *testing.T, user string, withOrigin bool, reply string) (status string) {
	t.Helper()
	now := time.Date(2026, 12, 2, 23, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, user, now)
	today := now.Format("2006-01-02")
	if !withOrigin {
		if _, err := db.SQL().Exec(`DELETE FROM agent_origin WHERE account_id=1 AND user_id=?`, userID); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.MarkOXYZJob(1, userID, "z_plan", today, "done"); err != nil {
		t.Fatal(err)
	}
	stub := &proactiveStub{reply: reply}
	runNightlyOnceAt(context.Background(), db, func(int64) agent.Agent { return stub }, time.Local, false,
		func(int64) config.LifeConfig { return config.LifeConfig{} }, now)
	return db.GetOXYZJobStatus(1, userID, "life_backfill", today)
}

func TestB5P124BackfillErrorIsFailedNotDone(t *testing.T) {
	// zPlanStub 回非法 JSON ⇒ runZPlanBackfill 返回错误 ⇒ 终态必须是 failed。
	if got := runP124(t, "wx-b5-fail", true, `{"activity":`); got != "failed" {
		t.Fatalf("backfill 失败必须记 failed，实得 %q（被覆盖成 done 就是本缺陷）", got)
	}
}

func TestB5P124NoOriginStaysSkipped(t *testing.T) {
	if got := runP124(t, "wx-b5-skip", false, `{}`); got != "skipped" {
		t.Fatalf("无 origin 必须保持 skipped，实得 %q", got)
	}
}
