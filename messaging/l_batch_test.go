package messaging

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newLHandler(t *testing.T) (*Handler, *store.DB, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetUsageStore(db)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPtr(true), SnapshotMaxRunes: 480, SnapshotHardMaxRunes: 480})
	user := store.ScopedUserID(1, "wx-l")
	if err := db.SaveAgentOrigin(1, user, store.AgentOrigin{BaseTags: `{"base":"鲸鱼少女","traits":["嘴硬心软"]}`}, "test"); err != nil {
		t.Fatal(err)
	}
	return h, db, user
}

func boolPtr(b bool) *bool { return &b }

// T5：V: 段必须出现（本周目标＋前两天做过的事），且预算不够时先丢 V、不砍 Z:今天。
func TestVSegmentInjectsGoalAndRecentDoings(t *testing.T) {
	h, db, user := newLHandler(t)
	now := time.Now().In(time.Local)
	_, week := now.ISOWeek()
	weekKey := time.Now().In(time.Local).Format("2006") + "-W" + pad2(week)
	if _, _, err := db.EnsureWeeklyGoal(1, user, weekKey, "学会做三菜一汤", now); err != nil {
		t.Fatal(err)
	}
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	if err := db.InsertZEvents(1, user, []store.ZEvent{
		{Day: yesterday, Title: "煮了一锅白米粥", Kind: "life", Stage: "trigger", Status: "done", Weight: 1},
		{Day: now.Format("2006-01-02"), Title: "今天想整理数据", Kind: "life", Stage: "trigger", Status: "active", Weight: 2},
	}); err != nil {
		t.Fatal(err)
	}
	snap := h.oxyzSnapshot(user, "在干嘛")
	if !strings.Contains(snap, "V:") || !strings.Contains(snap, "三菜一汤") {
		t.Fatalf("V 段缺本周目标：%s", snap)
	}
	if !strings.Contains(snap, "白米粥") {
		t.Fatalf("V 段缺最近做过的事：%s", snap)
	}
	if !strings.Contains(snap, "Z:今天") {
		t.Fatalf("Z:今天 被挤掉：%s", snap)
	}
	if utf8.RuneCountInString(snap) > 480 {
		t.Fatalf("快照 %d rune 超 480", utf8.RuneCountInString(snap))
	}

	// 缩到 200 的硬顶：V 应先被丢，Z:今天 必须还在。
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPtr(true), SnapshotMaxRunes: 60, SnapshotHardMaxRunes: 60})
	tight, stats := h.oxyzSnapshotWithEffect(user, "在干嘛", chainTurnEffect{}, snapshotClassDaily)
	if strings.Contains(tight, "V:") {
		t.Fatalf("预算不足时 V 段应被丢弃：%s", tight)
	}
	if !strings.Contains(tight, "Z:今天") {
		t.Fatalf("V 被丢时不应连坐 Z:今天：%s", tight)
	}
	if len(stats.dropped) == 0 {
		t.Fatalf("丢弃必须记账：%+v", stats)
	}
}

func pad2(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

// L1：同一周重复写入沿用同一目标（跨天延续）；进度只前进不回退。
func TestWeeklyGoalPersistsAcrossDaysMonotonicProgress(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user := store.ScopedUserID(1, "wx-goal")
	day1 := time.Date(2026, 12, 2, 4, 10, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	goal, created, err := db.EnsureWeeklyGoal(1, user, "2026-W49", "学会做三菜一汤", day1)
	if err != nil || !created {
		t.Fatalf("首日应新建 goal：%+v created=%v err=%v", goal, created, err)
	}
	again, created, err := db.EnsureWeeklyGoal(1, user, "2026-W49", "另一件事", day2)
	if err != nil || created || again.Title != "学会做三菜一汤" {
		t.Fatalf("次日应沿用旧 goal：%+v created=%v err=%v", again, created, err)
	}
	if err := db.SetGoalProgress(1, user, "2026-W49", 2); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGoalProgress(1, user, "2026-W49", 1); err != nil {
		t.Fatal(err)
	}
	cur, ok, err := db.GetWeeklyGoal(1, user, "2026-W49")
	if err != nil || !ok || cur.Progress != 2 {
		t.Fatalf("进度应只前进：%+v ok=%v err=%v", cur, ok, err)
	}
}

// L4：同一天 post_tick 只认一次；重复补跑不再发薪。
func TestPostTickRunsOncePerDay(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user := store.ScopedUserID(1, "wx-post")
	now := time.Now().In(time.Local)
	if err := db.SaveLifeProfile(1, user, store.LifeProfile{WorldKind: "深海", Payday: 1, IncomeLevel: "medium", WealthState: "medium"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.LifeConfig{Economy: boolPtr(false)}
	first, err := runLifePostTickSettle(nil, db, cfg, 1, user, now)
	if err != nil || !first {
		t.Fatalf("首跑应占位成功：%v %v", first, err)
	}
	second, err := runLifePostTickSettle(nil, db, cfg, 1, user, now)
	if err != nil || second {
		t.Fatalf("同日二跑不应再生效：%v %v", second, err)
	}
	profile, ok, err := db.GetLifeProfile(1, user)
	if err != nil || !ok {
		t.Fatalf("profile=%+v ok=%v err=%v", profile, ok, err)
	}
	if profile.WealthDay != "" {
		t.Fatalf("Economy 关闭时不应改财富：%+v", profile)
	}
}

// L4 正例：advanceWealth 同一天连续两次只结算一次。
func TestAdvanceWealthOncePerDay(t *testing.T) {
	h, db, user := newLHandler(t)
	now := time.Now().In(time.Local)
	profile, ok, err := db.GetLifeProfile(1, user)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		profile = store.LifeProfile{Payday: 1, IncomeLevel: "medium", WealthState: "comfortable"}
	}
	profile.WealthDay = ""
	profile.Payday = 1
	if err := db.SaveLifeProfile(1, user, profile); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`CREATE TABLE IF NOT EXISTS wealth_writes(n INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO wealth_writes(n) VALUES(0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`CREATE TRIGGER IF NOT EXISTS trg_wealth_write AFTER UPDATE ON life_profile
		BEGIN UPDATE wealth_writes SET n=n+1; END`); err != nil {
		t.Fatal(err)
	}
	first := h.advanceWealth(1, user, profile, now)
	second := h.advanceWealth(1, user, first, now)
	if first.WealthDay != now.Format("2006-01-02") {
		t.Fatalf("首次结算未落 day：%+v", first)
	}
	var writes int
	if err := db.SQL().QueryRow(`SELECT n FROM wealth_writes`).Scan(&writes); err != nil {
		t.Fatal(err)
	}
	if writes != 1 {
		t.Fatalf("同日两次 advanceWealth 写库 %d 次：first=%+v second=%+v", writes, first, second)
	}
}

// L1 写入路径：夜间任务必须把当天事件落成当周目标（跨天靠 week_key 复用）。
func TestNightlyCreatesWeeklyGoal(t *testing.T) {
	now := time.Date(2026, 12, 2, 23, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "wx-nightly-goal", now)
	today := now.Format("2006-01-02")
	_ = db.MarkOXYZJob(1, userID, "z_plan", today, "done")
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: `{"send":false}`}
	runNightlyOnceAt(t.Context(), db, func(int64) agent.Agent { return stub }, time.Local, false,
		func(int64) config.LifeConfig { return config.LifeConfig{} }, now)
	_, week := now.ISOWeek()
	weekKey := fmt.Sprintf("%d-W%02d", now.Year(), week)
	goal, ok, err := db.GetWeeklyGoal(1, userID, weekKey)
	if err != nil || !ok {
		t.Fatalf("夜间未建周目标：ok=%v err=%v", ok, err)
	}
	if strings.TrimSpace(goal.Title) == "" {
		t.Fatalf("目标标题为空：%+v", goal)
	}
}
