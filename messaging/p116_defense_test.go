package messaging

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

type p116RetellStub struct {
	reply  string
	prompt string
}

func (s *p116RetellStub) ChatClean(_ context.Context, prompt string) (string, error) {
	s.prompt = prompt
	return s.reply, nil
}

func TestP116DefenseFieldWins(t *testing.T) {
	origin := store.AgentOrigin{
		BaseTags:      `{"base":"高冷","traits":[],"defense":"冷战"}`,
		EvolvedTraits: "[]",
	}
	if got := inferDefense(true, origin, store.YState{Energy: 60}); got != "冷战" {
		t.Fatalf("defense 字段 = %q, want 冷战", got)
	}
}

// 主针：不含旧判定词，仅 traits 有近义标签，仍要给防御态。
func TestP116DefenseFromSynonymTrait(t *testing.T) {
	origin := store.AgentOrigin{
		BaseTags:      `{"base":"高冷","traits":["刀子嘴豆腐心"]}`,
		EvolvedTraits: "[]",
	}
	if got := inferDefense(true, origin, store.YState{Energy: 60}); got != "嘴硬" {
		t.Fatalf("近义标签 = %q, want 嘴硬", got)
	}
}

// 兼容层：现网 acct1 的历史 origin 没有 defense 键，只含原判定词。
func TestP116LegacyOriginKeepsDefense(t *testing.T) {
	origin := store.AgentOrigin{
		BaseTags:      `{"base":"傲娇","traits":[]}`,
		EvolvedTraits: "[]",
	}
	if got := inferDefense(true, origin, store.YState{Energy: 60}); got != "嘴硬" {
		t.Fatalf("历史 origin = %q, want 嘴硬", got)
	}
}

func TestP116DefenseBeatsFatigue(t *testing.T) {
	origin := store.AgentOrigin{
		BaseTags:      `{"base":"高冷","traits":[],"defense":"冷战"}`,
		EvolvedTraits: "[]",
	}
	if got := inferDefense(true, origin, store.YState{Energy: 10}); got != "冷战" {
		t.Fatalf("人设 defense 应优先于疲惫: %q", got)
	}
}

func TestP116EnergyZeroStillTired(t *testing.T) {
	origin := store.AgentOrigin{
		BaseTags:      `{"base":"高冷","traits":[]}`,
		EvolvedTraits: "[]",
	}
	if got := inferDefense(true, origin, store.YState{Energy: 0}); got != "疲惫少话" {
		t.Fatalf("Energy=0 应算真累: %q", got)
	}
}

func TestP116NoDefenseSourcesYieldsEmpty(t *testing.T) {
	origin := store.AgentOrigin{
		BaseTags:      `{"base":"高冷","traits":[]}`,
		EvolvedTraits: "[]",
	}
	if got := inferDefense(true, origin, store.YState{Energy: 60, Valence: -0.9}); got != "" {
		t.Fatalf("没有 defense/近义词仍给了防御态: %q", got)
	}
}

func TestP116NoOriginGetsNoDefense(t *testing.T) {
	origin := store.AgentOrigin{
		BaseTags:      `{"base":"傲娇","traits":[]}`,
		EvolvedTraits: "[]",
	}
	if got := inferDefense(false, origin, store.YState{Energy: 10}); got != "" {
		t.Fatalf("无 origin 仍给防御态: %q", got)
	}
}

func TestP116ExtractionPersistsDefense(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"高冷","traits":[],"defense":"装没事"}`}
	h, _, _ := newIdentityHandler(t, stub)
	origin, _, err := h.extractOrigin(context.Background(), "她嘴上说没事，其实很在意。")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(origin.BaseTags, `"defense":"装没事"`) {
		t.Fatalf("defense 没落到 BaseTags: %q", origin.BaseTags)
	}
	if got := inferDefense(true, origin, store.YState{Energy: 60}); got != "装没事" {
		t.Fatalf("新链路 = %q, want 装没事", got)
	}
}

func TestP116ExtractionWithoutDefenseDoesNotCrash(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"高冷","traits":["傲娇"]}`}
	h, _, _ := newIdentityHandler(t, stub)
	origin, _, err := h.extractOrigin(context.Background(), "她是一只高冷又傲娇的鲸鱼娘，嘴硬心软。")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(origin.BaseTags, `"defense"`) {
		t.Fatalf("模型没输出 defense 却写了键: %q", origin.BaseTags)
	}
	if got := inferDefense(true, origin, store.YState{Energy: 60}); got != "嘴硬" {
		t.Fatalf("缺 defense 时兼容层没兜住: %q", got)
	}
}

// 防止结构体注释里的示例值再次和判定词共振。
func TestP116StoreCommentHasNoHardcodedDefenseWord(t *testing.T) {
	src, err := os.ReadFile("../internal/store/oxyz.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "傲娇") {
		t.Fatal("internal/store/oxyz.go 仍含旧判定词，注释会继续和 inferDefense 共振")
	}
}

// 针接在 runRetell 真实调用点：没有 Y 行时不能因为零值 Energy 被误判疲惫。
func TestP116NightlyNoYRowUsesDefaultEnergy(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := store.ScopedUserID(1, "wx-p116-nightly")
	if err := db.SaveAgentOrigin(1, userID, store.AgentOrigin{
		BaseTags: `{"base":"高冷"}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SyncMemoryEntries(userID, []store.MemoryEntry{{
		Text: "用户昨天说今天要早起", Source: memorySourceAuto,
		CreatedAt: time.Now().Add(-40 * 24 * time.Hour),
	}}, nil); err != nil {
		t.Fatal(err)
	}
	stub := &p116RetellStub{reply: `{"text":"他当时答应过要早起，我却记成了他赖床。"}`}
	if err := runRetell(db, stub, 1, userID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stub.prompt, "当前的防御机制：无") {
		t.Fatalf("无 Y 行时应回落默认能量、不标疲惫：%q", stub.prompt)
	}
	if strings.Contains(stub.prompt, "疲惫少话") {
		t.Fatalf("无 Y 行被误判为疲惫：%q", stub.prompt)
	}
}
