package store

import (
	"path/filepath"
	"testing"
	"time"
)

// L1：v9 老库早退分支也必须补建 life_goals（新装/升级两条路径都能读回）。
func TestLifeGoalsTableSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	user := ScopedUserID(1, "wx-goal")
	if _, _, err := db.EnsureWeeklyGoal(1, user, "2026-W49", "学会做三菜一汤", now); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatalf("重开失败（早退分支缺 life_goals？）：%v", err)
	}
	defer db.Close()
	goal, ok, err := db.GetWeeklyGoal(1, user, "2026-W49")
	if err != nil || !ok || goal.Title != "学会做三菜一汤" {
		t.Fatalf("重开后读不回目标：%+v ok=%v err=%v", goal, ok, err)
	}
}
