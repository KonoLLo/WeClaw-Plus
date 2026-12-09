package messaging

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type chainSignalStub struct {
	reply string
}

func (s chainSignalStub) ChatClean(context.Context, string) (string, error) {
	return s.reply, nil
}

func TestChainSignalHealClosesAndRecovers(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SaveZState(1, userID, store.ZState{CurrentActivity: "在家", PhysicalEnergy: 50}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, userID, store.YState{Valence: 0, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeState(1, userID, store.LifeState{Fatigue: 85, Hydration: 80, Health: 100}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	effect := h.applyChainSignal(context.Background(), userID, "快吃药", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"heal","confidence":0.9}`,
	})
	if !effect.suppressChain || !effect.suppressNegativeDrama || !strings.Contains(effect.stateFact, "身体有些沉重") || effect.recoveryFact == "" {
		t.Fatalf("effect=%#v", effect)
	}
	zState, _, _ := db.GetZState(1, userID)
	if zState.PhysicalEnergy != 60 {
		t.Fatalf("energy=%d, want 60", zState.PhysicalEnergy)
	}
	yState, _, _ := db.GetYState(1, userID)
	if yState.Valence < 0.049 || yState.Valence > 0.051 {
		t.Fatalf("valence=%v, want ~0.05", yState.Valence)
	}
	if chains, _ := db.ListOpenEventChains(1, userID, today, now); len(chains) != 0 {
		t.Fatalf("chain should be closed: %#v", chains)
	}
	impulse, ok, err := db.GetActiveImpulse(1, userID, now)
	if err != nil || !ok || impulse.Valence < 0.079 || impulse.Valence > 0.081 || impulse.Energy != signalImpulseEnergy {
		t.Fatalf("impulse=%+v ok=%v err=%v, want valence +0.08 energy %d", impulse, ok, err, signalImpulseEnergy)
	}
	highlights, err := db.ListPendingSignalHighlights(1, userID, 10)
	if err != nil || len(highlights) != 1 {
		t.Fatalf("highlights=%#v err=%v", highlights, err)
	}
	if highlights[0].Signal != "heal" || highlights[0].UserText != "快吃药" || highlights[0].ChainID != "c1" {
		t.Fatalf("highlight=%#v", highlights[0])
	}
	if other, ok, _ := db.GetActiveImpulse(2, userID, now); ok || other.Valence != 0 || other.Energy != 0 {
		t.Fatalf("impulse leaked across accounts: %+v %v", other, ok)
	}
}

func TestChainSignalHurtKeepsChainAndCapsCooldown(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SaveYState(1, userID, store.YState{Valence: 0, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	stub := chainSignalStub{reply: `{"chain_id":"c1","signal":"hurt","confidence":0.9}`}
	effect := h.applyChainSignal(context.Background(), userID, "你怎么这么烦", stub)
	if !effect.suppressChain || effect.stateFact == "" || effect.hurtFact == "" {
		t.Fatalf("effect=%#v", effect)
	}
	yState, _, _ := db.GetYState(1, userID)
	if yState.Valence > -0.099 || yState.Valence < -0.101 {
		t.Fatalf("valence=%v, want -0.1", yState.Valence)
	}
	if chains, _ := db.ListOpenEventChains(1, userID, today, now); len(chains) != 1 {
		t.Fatalf("hurt must keep chain open: %#v", chains)
	}
	effect = h.applyChainSignal(context.Background(), userID, "滚", stub)
	if effect.hurtFact != "" {
		t.Fatalf("cooldown should suppress repeated hurt fact: %#v", effect)
	}
	yState, _, _ = db.GetYState(1, userID)
	if yState.Valence > -0.099 {
		t.Fatalf("cooldown must prevent repeated deduction: %v", yState.Valence)
	}
	impulse, ok, _ := db.GetActiveImpulse(1, userID, now)
	if !ok || impulse.Valence < -0.081 || impulse.Valence > -0.079 || impulse.Energy != 0 {
		t.Fatalf("hurt impulse=%+v ok=%v, want valence -0.08 energy 0", impulse, ok)
	}
	highlights, _ := db.ListPendingSignalHighlights(1, userID, 10)
	if len(highlights) != 1 || highlights[0].Signal != "hurt" {
		t.Fatalf("cooldown must not write a second highlight: %#v", highlights)
	}
}

func TestChainImpulseExpiresAndDoesNotAccumulateUntil(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SaveYState(1, userID, store.YState{Valence: 0, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveZState(1, userID, store.ZState{CurrentActivity: "在家", PhysicalEnergy: 50}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
		{Day: today, Title: "头疼", Stage: "trigger", Kind: "health", ChainID: "c2", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	firstUntil := now.Add(signalImpulseTTL)
	if _, err := db.CloseEventChainWithSignal(1, userID, "c1", "heal", "快吃药", signalImpulseHeal, signalImpulseEnergy, firstUntil, now, false); err != nil {
		t.Fatal(err)
	}
	later := now.Add(45 * time.Minute)
	secondUntil := later.Add(signalImpulseTTL)
	if _, err := db.CloseEventChainWithSignal(1, userID, "c2", "heal", "多休息", signalImpulseHeal, signalImpulseEnergy, secondUntil, later, false); err != nil {
		t.Fatal(err)
	}
	var stored int64
	if err := db.SQL().QueryRow(`SELECT until FROM y_impulse_state WHERE account_id=? AND user_id=?`, 1, userID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != secondUntil.Unix() {
		t.Fatalf("until=%d, want overwrite to %d (not accumulated)", stored, secondUntil.Unix())
	}
	if _, ok, _ := db.GetActiveImpulse(1, userID, secondUntil.Add(time.Minute)); ok {
		t.Fatal("impulse must expire after the refreshed TTL")
	}
}

type countingSignalStub struct {
	reply   string
	replies []string
	calls   int
}

func (s *countingSignalStub) ChatClean(context.Context, string) (string, error) {
	index := s.calls
	s.calls++
	if index < len(s.replies) {
		return s.replies[index], nil
	}
	return s.reply, nil
}

func TestBaselineComfortHurtDoesNotConsumeHealBucket(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	if err := db.SaveYState(1, userID, store.YState{Valence: -0.5, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	stub := &countingSignalStub{replies: []string{
		`{"signal":"hurt","confidence":0.9}`,
		`{"signal":"heal","confidence":0.9}`,
	}}
	if effect := h.applyChainSignal(context.Background(), userID, "滚", stub); effect.recoveryFact != "" {
		t.Fatalf("hurt must not comfort: %#v", effect)
	}
	if _, ok, _ := db.GetActiveImpulse(1, userID, now); ok {
		t.Fatal("hurt must not write impulse")
	}
	effect := h.applyChainSignal(context.Background(), userID, "对不起我错了，抱抱", stub)
	if stub.calls != 2 || effect.recoveryFact == "" {
		t.Fatalf("later heal must not be swallowed: calls=%d effect=%#v", stub.calls, effect)
	}
	if impulse, ok, _ := db.GetActiveImpulse(1, userID, now); !ok || impulse.Valence < 0.079 {
		t.Fatalf("heal impulse=%+v ok=%v", impulse, ok)
	}
}

func TestBaselineComfortSignalLowMood(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	if err := db.SaveYState(1, userID, store.YState{Valence: -0.5, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	stub := &countingSignalStub{reply: `{"signal":"heal","confidence":0.9}`}
	effect := h.applyChainSignal(context.Background(), userID, "宝宝别不开心了，我给你点外卖", stub)
	if stub.calls != 1 || !effect.suppressNegativeDrama || effect.recoveryFact == "" {
		t.Fatalf("calls=%d effect=%#v", stub.calls, effect)
	}
	impulse, ok, err := db.GetActiveImpulse(1, userID, now)
	if err != nil || !ok || impulse.Valence < 0.079 || impulse.Valence > 0.081 || impulse.Energy != signalImpulseEnergy {
		t.Fatalf("impulse=%+v ok=%v err=%v, want valence +0.08 energy %d", impulse, ok, err, signalImpulseEnergy)
	}
	highlights, err := db.ListPendingSignalHighlights(1, userID, 10)
	if err != nil || len(highlights) != 1 || highlights[0].Signal != "heal" || highlights[0].ChainID != "" {
		t.Fatalf("highlights=%#v err=%v", highlights, err)
	}
	// 同一 30 分钟桶内不再调用分类器或叠加。
	effect = h.applyChainSignal(context.Background(), userID, "别难过了", stub)
	if stub.calls != 1 || effect.recoveryFact != "" {
		t.Fatalf("second call calls=%d effect=%#v", stub.calls, effect)
	}
}

func TestBaselineComfortSignalSkipsStableMood(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	if err := db.SaveYState(1, userID, store.YState{Valence: 0.2, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	stub := &countingSignalStub{reply: `{"signal":"heal","confidence":0.9}`}
	effect := h.applyChainSignal(context.Background(), userID, "宝宝别不开心了", stub)
	if stub.calls != 0 || effect.recoveryFact != "" {
		t.Fatalf("stable mood must not call baseline classifier: calls=%d effect=%#v", stub.calls, effect)
	}
}

func TestBaselineComfortSignalTriggersOnBrokeAndFatigue(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, db *store.DB, userID string)
	}{
		{"broke", func(t *testing.T, db *store.DB, userID string) {
			saveLifeProfile(t, db, userID, "broke")
		}},
		{"fatigue", func(t *testing.T, db *store.DB, userID string) {
			if err := db.SaveLifeState(1, userID, store.LifeState{Fatigue: 85, Hydration: 80, Health: 100}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, db, userID := newSnapshotHandler(t)
			now := time.Now().In(h.timeLocation())
			if err := db.SaveYState(1, userID, store.YState{Valence: 0.2, Energy: 60, LastUpdate: now}); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, db, userID)
			stub := &countingSignalStub{reply: `{"signal":"heal","confidence":0.9}`}
			effect := h.applyChainSignal(context.Background(), userID, "别硬撑了，我陪你", stub)
			if stub.calls != 1 || effect.recoveryFact == "" {
				t.Fatalf("calls=%d effect=%#v", stub.calls, effect)
			}
			if impulse, ok, _ := db.GetActiveImpulse(1, userID, now); !ok || impulse.Valence < 0.079 {
				t.Fatalf("impulse=%+v ok=%v", impulse, ok)
			}
		})
	}
}

func TestComfortNeutralStateFact(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	if err := db.SaveLifeState(1, userID, store.LifeState{Fatigue: 85, Hydration: 80, Health: 100}); err != nil {
		t.Fatal(err)
	}
	if got := h.comfortNeutralStateFact(1, userID); got != "Z:身体有些沉重" {
		t.Fatalf("fatigue fact = %q", got)
	}
	saveLifeProfile(t, db, userID, "broke")
	got := h.comfortNeutralStateFact(1, userID)
	if !strings.Contains(got, "身体有些沉重") || !strings.Contains(got, "手头有点紧") {
		t.Fatalf("combined neutral fact = %q", got)
	}
}

func TestChainSignalHealUnlocksSecretAtFamiliarStage(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	effect := h.applyChainSignal(context.Background(), userID, "快吃药", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"heal","confidence":0.9}`,
	})
	if !effect.suppressChain {
		t.Fatalf("effect=%#v", effect)
	}
	facts, err := db.ListLifePrivateFacts(1, userID)
	if err != nil || len(facts) != 1 || facts[0].Visibility != "familiar" {
		t.Fatalf("secret should downgrade to familiar: %#v err=%v", facts, err)
	}
	view := h.lifeSocialView(1, userID, now)
	if view.Secret || view.PrivateText != "她欠了三个月房租" {
		t.Fatalf("unlocked secret should be readable at 熟络: %#v", view)
	}
	if db.SecretUnlockAt(1, userID).IsZero() {
		t.Fatal("unlock must record a cooldown timestamp")
	}
}

func TestChainSignalCloseUnlocksSecretAndCooldown(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	h.applyChainSignal(context.Background(), userID, "事情已经解决了", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"close","confidence":0.9}`,
	})
	facts, err := db.ListLifePrivateFacts(1, userID)
	if err != nil || len(facts) != 1 || facts[0].Visibility != "familiar" {
		t.Fatalf("close should unlock secret: %#v err=%v", facts, err)
	}
	if db.SecretUnlockAt(1, userID).IsZero() {
		t.Fatal("close unlock must record the 7-day cooldown timestamp")
	}
}

func TestChainSignalHealUnlocksSecretBeforeSnapshot(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	h.SetLifeConfig(config.LifeConfig{Enabled: boolPointer(true)})
	saveLifeProfile(t, db, userID, "comfortable")
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	effect := h.applyChainSignal(context.Background(), userID, "快吃药", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"heal","confidence":0.9}`,
	})
	snap, _ := h.oxyzSnapshotWithEffect(userID, "快吃药", effect, snapshotClassForMessage("快吃药"))
	if !strings.Contains(snap, "她欠了三个月房租") {
		t.Fatalf("unlocked secret should be readable in the same-turn snapshot: %s", snap)
	}
}

func TestChainSignalHealKeepsSecretBelowFamiliarStage(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "认识"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	h.applyChainSignal(context.Background(), userID, "快吃药", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"heal","confidence":0.9}`,
	})
	facts, err := db.ListLifePrivateFacts(1, userID)
	if err != nil || len(facts) != 1 || facts[0].Visibility != "secret" {
		t.Fatalf("secret must stay locked below 熟络: %#v err=%v", facts, err)
	}
}

func TestChainSignalHurtDoesNotUnlockSecret(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	if err := db.SetRelationState(1, userID, store.RelationState{Stage: "熟络"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveYState(1, userID, store.YState{Valence: 0, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceLifePrivateFacts(1, userID, []store.LifePrivateFact{
		{Text: "她欠了三个月房租", Visibility: "secret", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
	h.applyChainSignal(context.Background(), userID, "你怎么这么烦", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"hurt","confidence":0.9}`,
	})
	facts, err := db.ListLifePrivateFacts(1, userID)
	if err != nil || len(facts) != 1 || facts[0].Visibility != "secret" {
		t.Fatalf("hurt must not unlock secret: %#v err=%v", facts, err)
	}
}

func TestChainHurtImpulseOverwritesAfterCooldown(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	if err := db.SaveYState(1, userID, store.YState{Valence: 0, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	firstKey := "c1:" + now.Truncate(chainHurtCooldown).Format("200601021504")
	if applied, cooldown, err := db.ApplyChainHurtSignal(1, userID, "c1", "hurt", "滚",
		firstKey, signalImpulseHurt, now.Add(signalImpulseTTL), now); err != nil || !applied || cooldown {
		t.Fatalf("first hurt failed: applied=%v cooldown=%v err=%v", applied, cooldown, err)
	}
	later := now.Add(35 * time.Minute)
	secondKey := "c1:" + later.Truncate(chainHurtCooldown).Format("200601021504")
	secondUntil := later.Add(signalImpulseTTL)
	if applied, cooldown, err := db.ApplyChainHurtSignal(1, userID, "c1", "hurt", "别说了",
		secondKey, signalImpulseHurt, secondUntil, later); err != nil || !applied || cooldown {
		t.Fatalf("second hurt after cooldown failed: applied=%v cooldown=%v err=%v", applied, cooldown, err)
	}
	impulse, ok, err := db.GetActiveImpulse(1, userID, later)
	if err != nil || !ok || impulse.Valence < -0.081 || impulse.Valence > -0.079 {
		t.Fatalf("impulse must be overwritten to -0.08, got %+v ok=%v err=%v", impulse, ok, err)
	}
	var storedUntil int64
	if err := db.SQL().QueryRow(`SELECT until FROM y_impulse_state WHERE account_id=? AND user_id=?`, 1, userID).Scan(&storedUntil); err != nil {
		t.Fatal(err)
	}
	if storedUntil != secondUntil.Unix() {
		t.Fatalf("until=%d, want refreshed %d, not accumulated", storedUntil, secondUntil.Unix())
	}
}

// 装配测试：药费必须经 applyChainSignal 的 heal 分支真正落到账本与死信表。
// 摘掉 oxyz_signal.go 里 applyLifeImmediateCare 那行调用，本组测试必须变红。
func newCareSignalHandler(t *testing.T) (*Handler, *store.DB, string) {
	t.Helper()
	h, db, userID := newSnapshotHandler(t)
	h.SetLifeConfig(config.LifeConfig{Enabled: boolPointer(true)})
	saveLifeProfile(t, db, userID, "comfortable")
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	profile, _, err := db.GetLifeProfile(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnsureLifeWallet(1, userID, profile, today); err != nil {
		t.Fatal(err)
	}
	return h, db, userID
}

func insertCareChains(t *testing.T, db *store.DB, userID, today string) {
	t.Helper()
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: today, Title: "嗓子疼", Stage: "trigger", Kind: "health", ChainID: "c1", ChainOpen: true, ExpiresDay: today},
		{Day: today, Title: "头疼", Stage: "trigger", Kind: "health", ChainID: "c2", ChainOpen: true, ExpiresDay: today},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestChainHealChargesMedicineOncePerDay(t *testing.T) {
	h, db, userID := newCareSignalHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	before, _, err := db.GetLifeWallet(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	insertCareChains(t, db, userID, today)

	h.applyChainSignal(context.Background(), userID, "快吃药", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"heal","confidence":0.9}`,
	})
	h.applyChainSignal(context.Background(), userID, "多休息", chainSignalStub{
		reply: `{"chain_id":"c2","signal":"heal","confidence":0.9}`,
	})

	txs, err := db.ListLifeTransactions(1, userID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(txs) != 1 || txs[0].Category != "medicine" || txs[0].AmountCents != -lifeCareMedicineCents {
		t.Fatalf("want exactly one medicine debit, got %#v", txs)
	}
	if txs[0].RefKey != today+lifeCareMedicineRefPref || txs[0].Source != "immediate" {
		t.Fatalf("ref/source wrong: %#v", txs[0])
	}
	after, _, err := db.GetLifeWallet(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	if after.BalanceCents != before.BalanceCents-lifeCareMedicineCents {
		t.Fatalf("balance=%d, want %d", after.BalanceCents, before.BalanceCents-lifeCareMedicineCents)
	}
	if pending, alerts, err := db.CountLifeDeadletters(1, userID); err != nil || pending != 0 || alerts != 0 {
		t.Fatalf("successful charge must not leave dead letters: pending=%d alert=%d err=%v", pending, alerts, err)
	}
	if other, ok, _ := db.GetLifeWallet(2, userID); ok {
		t.Fatalf("wallet leaked across accounts: %+v", other)
	}
}

func TestChainHealInsufficientBalanceEnqueuesDeadletterThenReplays(t *testing.T) {
	h, db, userID := newCareSignalHandler(t)
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	wallet, _, err := db.GetLifeWallet(1, userID)
	if err != nil {
		t.Fatal(err)
	}
	wallet.BalanceCents = 0
	if err := db.SaveLifeWallet(1, userID, wallet); err != nil {
		t.Fatal(err)
	}
	insertCareChains(t, db, userID, today)

	h.applyChainSignal(context.Background(), userID, "快吃药", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"heal","confidence":0.9}`,
	})

	if txs, _ := db.ListLifeTransactions(1, userID, 10); len(txs) != 0 {
		t.Fatalf("insufficient balance must not write a transaction: %#v", txs)
	}
	if after, _, _ := db.GetLifeWallet(1, userID); after.BalanceCents != 0 {
		t.Fatalf("balance must stay 0 (no partial debit, no debt): %d", after.BalanceCents)
	}
	pending, alerts, err := db.CountLifeDeadletters(1, userID)
	if err != nil || pending != 1 || alerts != 0 {
		t.Fatalf("/诊断 死信计数应为 pending=1 alert=0: pending=%d alert=%d err=%v", pending, alerts, err)
	}

	// 补足余额后，夜间重放应把这行变成 done 并真正扣款。
	wallet.BalanceCents = 10000
	if err := db.SaveLifeWallet(1, userID, wallet); err != nil {
		t.Fatal(err)
	}
	if _, err := runLifeLedgerReplay(context.Background(), db, config.LifeConfig{}, 1, userID, now); err != nil {
		t.Fatal(err)
	}
	pending, alerts, err = db.CountLifeDeadletters(1, userID)
	if err != nil || pending != 0 || alerts != 0 {
		t.Fatalf("replay should clear the dead letter: pending=%d alert=%d err=%v", pending, alerts, err)
	}
	txs, err := db.ListLifeTransactions(1, userID, 10)
	if err != nil || len(txs) != 1 || txs[0].Category != "medicine" {
		t.Fatalf("replay must write the medicine debit: %#v err=%v", txs, err)
	}
	after, _, err := db.GetLifeWallet(1, userID)
	if err != nil || after.BalanceCents != 10000-lifeCareMedicineCents {
		t.Fatalf("balance after replay=%+v err=%v, want %d", after, err, 10000-lifeCareMedicineCents)
	}
}

func TestChainHealMedicineSkippedWhenEconomyOff(t *testing.T) {
	h, db, userID := newCareSignalHandler(t)
	off := false
	h.SetLifeConfig(config.LifeConfig{Enabled: boolPointer(true), Economy: &off})
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	insertCareChains(t, db, userID, today)

	h.applyChainSignal(context.Background(), userID, "快吃药", chainSignalStub{
		reply: `{"chain_id":"c1","signal":"heal","confidence":0.9}`,
	})

	if txs, _ := db.ListLifeTransactions(1, userID, 10); len(txs) != 0 {
		t.Fatalf("economy off must not charge: %#v", txs)
	}
	if pending, alerts, err := db.CountLifeDeadletters(1, userID); err != nil || pending != 0 || alerts != 0 {
		t.Fatalf("economy off must not enqueue: pending=%d alert=%d err=%v", pending, alerts, err)
	}
	if status := db.GetOXYZJobStatus(1, userID, lifeCareMedicineKind, today); status != "" {
		t.Fatalf("economy off must not claim the day key: %q", status)
	}
}

func TestPurgeStaleSignalHighlights(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	old := now.Add(-31 * 24 * time.Hour)
	insert := func(text string, at time.Time, consumed int) {
		t.Helper()
		if _, err := db.SQL().Exec(`INSERT INTO signal_highlights(account_id, user_id, chain_id, signal, user_text, created_at, consumed)
			VALUES(1, ?, 'c1', 'heal', ?, ?, ?)`, userID, text, at.Unix(), consumed); err != nil {
			t.Fatal(err)
		}
	}
	insert("旧未消费", old, 0)
	insert("旧已消费", old, 1)
	insert("超期已消费", now.Add(-200*24*time.Hour), 1)
	insert("新的未消费", now, 0)
	purged, err := db.PurgeStaleSignalHighlights(1, userID,
		now.Add(-signalHighlightRetention), now.Add(-signalHighlightConsumedRetention))
	if err != nil || purged != 2 {
		t.Fatalf("purged=%d err=%v, want 2", purged, err)
	}
	pending, err := db.ListPendingSignalHighlights(1, userID, 10)
	if err != nil || len(pending) != 1 || pending[0].UserText != "新的未消费" {
		t.Fatalf("pending=%#v err=%v", pending, err)
	}
	var consumedOld int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM signal_highlights WHERE account_id=? AND user_id=? AND consumed=1`,
		1, userID).Scan(&consumedOld); err != nil || consumedOld != 1 {
		t.Fatalf("recent consumed row should stay: count=%d err=%v", consumedOld, err)
	}
}

func TestChainHurtCooldownRollsBackWithoutYState(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	now := time.Now().In(h.timeLocation())
	until := now.Add(signalImpulseTTL)
	key := "c1:cooldown"
	applied, cooldown, err := db.ApplyChainHurtSignal(1, userID, "c1", "hurt", "滚", key, signalImpulseHurt, until, now)
	if err != nil || applied || cooldown {
		t.Fatalf("missing Y state should not apply: applied=%v cooldown=%v err=%v", applied, cooldown, err)
	}
	if err := db.SaveYState(1, userID, store.YState{Valence: 0, Energy: 60, LastUpdate: now}); err != nil {
		t.Fatal(err)
	}
	applied, cooldown, err = db.ApplyChainHurtSignal(1, userID, "c1", "hurt", "滚", key, signalImpulseHurt, until, now)
	if err != nil || !applied || cooldown {
		t.Fatalf("cooldown marker must roll back with the failed transaction: applied=%v cooldown=%v err=%v", applied, cooldown, err)
	}
}
