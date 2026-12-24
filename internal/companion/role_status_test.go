package companion_test

import (
	"math"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/companion"
)

func TestRoleStatusViewDisplaysProvidedSimulationState(t *testing.T) {
	state := companion.RoleStatus{
		Enabled:      true,
		LifeSnapshot: "Z:模拟场景",
		Mood:         &companion.MoodStatus{Valence: 0.30, Energy: 62},
		Relation:     &companion.RelationStatus{Stage: "熟悉", ActiveDays: 5},
	}
	want := "角色模拟状态\n现在：模拟场景\n心情：心情不错；体力：62\n关系：熟悉，已认识 5 天"
	if got := companion.FormatRoleStatus(state); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if state.LifeSnapshot != "Z:模拟场景" || state.Mood.Energy != 62 || state.Relation.Stage != "熟悉" {
		t.Fatal("display mutated its input")
	}
}

func TestRoleStatusViewMoodThresholds(t *testing.T) {
	for _, tc := range []struct {
		v     float64
		label string
	}{
		{0.30, "心情不错"}, {0.2999, "比较平静"},
		{-0.30, "有点低落"}, {-0.2999, "比较平静"},
		{0, "比较平静"},
	} {
		got := companion.FormatRoleStatus(companion.RoleStatus{Enabled: true, Mood: &companion.MoodStatus{Valence: tc.v, Energy: 10}})
		if !strings.Contains(got, "心情："+tc.label+"；体力：10") {
			t.Errorf("unexpected threshold display for %v: %q", tc.v, got)
		}
	}
}

func TestRoleStatusDisabledAndMissing(t *testing.T) {
	if got := companion.FormatRoleStatus(companion.RoleStatus{Mood: &companion.MoodStatus{Valence: 0.4, Energy: 0}}); got != "角色状态未启用。" {
		t.Fatalf("disabled status exposed data: %q", got)
	}
	if got := companion.FormatRoleStatus(companion.RoleStatus{Enabled: true}); got != "暂无可显示的角色模拟状态。" {
		t.Fatalf("missing status invented a value: %q", got)
	}
	if got := companion.FormatRoleStatus(companion.RoleStatus{Enabled: true, RelationMissing: true}); got != "角色模拟状态\n关系：暂无记录" {
		t.Fatalf("missing relation status not explicit: %q", got)
	}
}

func TestRoleStatusPartialAndInvalidRead(t *testing.T) {
	got := companion.FormatRoleStatus(companion.RoleStatus{Enabled: true, Mood: &companion.MoodStatus{Valence: 0, Energy: 2}, Partial: true})
	if !strings.Contains(got, "体力：2") || !strings.Contains(got, "部分角色状态暂不可读取。") || strings.Contains(got, "关系：") {
		t.Fatalf("partial data fabricated or discarded: %q", got)
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		got := companion.FormatRoleStatus(companion.RoleStatus{Enabled: true, Mood: &companion.MoodStatus{Valence: bad, Energy: 2}})
		if strings.Contains(got, "心情：") || !strings.Contains(got, "部分角色状态暂不可读取。") {
			t.Fatalf("invalid mood presented as data: %q", got)
		}
	}
	got = companion.FormatRoleStatus(companion.RoleStatus{Enabled: true, Relation: &companion.RelationStatus{Stage: " ", ActiveDays: 0}})
	if strings.Contains(got, "已认识") || !strings.Contains(got, "部分角色状态暂不可读取。") {
		t.Fatalf("missing relation invented a stage: %q", got)
	}
}
