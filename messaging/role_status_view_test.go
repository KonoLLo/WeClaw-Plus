package messaging

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestRoleStatusViewUsesExistingState(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetUsageStore(db)
	h.SetRelationManager(NewRelationManager(db, nil))
	// Static display fixture only: leave the Life engine disabled.
	h.oxyz.Enabled = true
	user := h.dataUser("fixture")
	other := h.dataUser("fixture-other")
	if err := db.SaveYState(1, user, store.YState{Valence: -0.3, Energy: 41}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRelationState(1, user, store.RelationState{Stage: "熟悉", ActiveDays: 3}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, other, store.YState{Valence: 0.9, Energy: 99}); err != nil {
		t.Fatal(err)
	}
	got := h.buildRoleStatus(user)
	want := "角色模拟状态\n心情：有点低落；体力：41\n关系：熟悉，已认识 3 天"
	if got != want {
		t.Fatalf("status view = %q want %q", got, want)
	}
	if otherGot := h.buildRoleStatus(other); strings.Contains(otherGot, "熟悉") || !strings.Contains(otherGot, "关系：暂无记录") {
		t.Fatalf("missing relationship misrepresented: %q", otherGot)
	}
	if state, ok, err := db.GetYState(1, user); err != nil || !ok || state.Energy != 41 || state.Valence != -0.3 {
		t.Fatal("status formatting must not mutate existing Y data")
	}
	h.oxyz.Enabled = false
	if got := h.buildRoleStatus(user); got != "角色状态未启用。" {
		t.Fatalf("disabled status = %q", got)
	}
}

func TestRoleStatusViewShowsReadFailureWithoutInventingState(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	h.SetUsageStore(db)
	h.SetRelationManager(NewRelationManager(db, nil))
	h.oxyz.Enabled = true
	db.Close()
	got := h.buildRoleStatus(h.dataUser("fixture"))
	if !strings.Contains(got, "部分角色状态暂不可读取。") || strings.Contains(got, "心情：") || strings.Contains(got, "关系：") {
		t.Fatalf("failed read presented as state: %q", got)
	}
}
