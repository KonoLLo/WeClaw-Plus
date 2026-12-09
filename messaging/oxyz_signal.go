package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	chainSignalTimeout  = 1500 * time.Millisecond
	signalImpulseTTL    = 90 * time.Minute
	signalImpulseHeal   = 0.08
	signalImpulseHurt   = -0.08
	signalImpulseEnergy = 15
	chainHurtCooldown   = 30 * time.Minute
)

type chainTurnEffect struct {
	suppressChain         bool
	suppressNegativeDrama bool
	stateFact             string
	recoveryFact          string
	hurtFact              string
}

type chainSignalResult struct {
	ChainID    string  `json:"chain_id"`
	Signal     string  `json:"signal"`
	Confidence float64 `json:"confidence"`
}

// applyChainSignal runs a small semantic classifier only while an open event
// chain exists. It never blocks the main reply longer than 1.5s and never
// writes a scripted line: it only closes/suppresses a chain and returns facts.
func (h *Handler) applyChainSignal(ctx context.Context, userID, text string, chatter agent.CleanChatter) chainTurnEffect {
	if h == nil || h.usage == nil || chatter == nil || strings.TrimSpace(text) == "" {
		return chainTurnEffect{}
	}
	now := time.Now().In(h.timeLocation())
	today := now.Format("2006-01-02")
	chains, err := h.usage.ListOpenEventChains(h.AccountID(), userID, today, now)
	if err != nil {
		return chainTurnEffect{}
	}
	if len(chains) == 0 {
		return h.applyBaselineComfortSignal(ctx, userID, text, chatter)
	}
	chainFact, _ := json.Marshal(chains)
	prompt := fmt.Sprintf(`你是事件链信号分类器。只判断用户这句话对当前开放事件链的作用，不写台词，不解释。
开放链：%s
用户原话：%s
只输出 JSON：{"chain_id":"chain-id","signal":"none|heal|hurt|share|close","confidence":0.0}
- heal：关心、安慰、帮助解决（如“快吃药”“多喝热水”）。
- close：明确表示事情已经解决/结束。
- hurt：攻击、冷落、否定。
- share：用户分享自身状态，与链无关。
- none：其他。`, string(chainFact), text)

	sctx, cancel := context.WithTimeout(ctx, chainSignalTimeout)
	defer cancel()
	started := time.Now()
	raw, err := chatter.ChatClean(sctx, prompt)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			log.Printf("[oxyz-signal] timeout user=%s latency=%s", userID, time.Since(started))
		}
		return chainTurnEffect{}
	}
	var res chainSignalResult
	if err := parseJSONObject(raw, &res); err != nil {
		log.Printf("[oxyz-signal] parse_failed user=%s", userID)
		return chainTurnEffect{}
	}
	if res.Confidence < 0.6 {
		log.Printf("[oxyz-signal] low_confidence user=%s signal=%s confidence=%.2f", userID, res.Signal, res.Confidence)
		return chainTurnEffect{}
	}
	var chain *store.OpenEventChain
	for i := range chains {
		if chains[i].ID == res.ChainID {
			chain = &chains[i]
			break
		}
	}
	if chain == nil {
		return chainTurnEffect{}
	}
	log.Printf("[oxyz-signal] user=%s chain=%s signal=%s confidence=%.2f latency=%s",
		userID, chain.ID, res.Signal, res.Confidence, time.Since(started))

	signal := strings.ToLower(strings.TrimSpace(res.Signal))
	until := now.Add(signalImpulseTTL)
	switch signal {
	case "heal", "close":
		unlockSecret := false
		if relation, ok, _ := h.usage.GetRelationState(h.AccountID(), userID); ok && relationStageLevel(relation.Stage) >= 2 {
			unlockSecret = true
		}
		applied, err := h.usage.CloseEventChainWithSignal(h.AccountID(), userID, chain.ID, signal,
			text, signalImpulseHeal, signalImpulseEnergy, until, now, unlockSecret)
		if err != nil || !applied {
			return chainTurnEffect{}
		}
		if err := h.accelerateIllness(h.AccountID(), userID, now); err != nil {
			log.Printf("[life] illness acceleration failed account_id=%d: %v", h.AccountID(), err)
		}
		h.applyLifeImmediateCare(h.AccountID(), userID, now)
		return chainTurnEffect{
			suppressChain:         true,
			suppressNegativeDrama: true,
			stateFact:             h.comfortNeutralStateFact(h.AccountID(), userID),
			recoveryFact:          "Z:精神状态有了些许恢复",
		}
	case "hurt":
		effect := chainTurnEffect{
			suppressChain: true,
			stateFact:     chainStateFact(chain.Kind),
		}
		bucket := now.Truncate(chainHurtCooldown).Format("200601021504")
		key := chain.ID + ":" + bucket
		applied, _, err := h.usage.ApplyChainHurtSignal(h.AccountID(), userID, chain.ID, signal,
			text, key, signalImpulseHurt, until, now)
		if err == nil && applied {
			effect.hurtFact = "Y:情绪受挫"
		}
		return effect
	default:
		return chainTurnEffect{}
	}
}

const baselineSignalCooldown = 30 * time.Minute

// applyBaselineComfortSignal covers the case where the low mood comes from
// baseline state (low Y, fatigue, broke) instead of an open event chain.
// It runs at most once per 30 minutes and only grants a short impulse.
func (h *Handler) applyBaselineComfortSignal(ctx context.Context, userID, text string, chatter agent.CleanChatter) chainTurnEffect {
	if h == nil || h.usage == nil || chatter == nil || strings.TrimSpace(text) == "" {
		return chainTurnEffect{}
	}
	accountID := h.AccountID()
	now := time.Now().In(h.timeLocation())
	yState, ok, _ := h.usage.GetYState(accountID, userID)
	if !ok {
		return chainTurnEffect{}
	}
	low := yState.Valence <= -0.3 || yState.Energy < 20
	if !low {
		if profile, ok, _ := h.usage.GetLifeProfile(accountID, userID); ok && profile.WealthState == "broke" {
			low = true
		}
	}
	if !low {
		if life, ok, _ := h.usage.GetLifeState(accountID, userID); ok && life.Fatigue >= 80 {
			low = true
		}
	}
	if !low {
		return chainTurnEffect{}
	}
	bucket := now.Truncate(baselineSignalCooldown).Format("200601021504")
	key := "baseline:" + bucket
	if h.usage.OXYZJobDone(accountID, userID, "baseline_signal", key) {
		return chainTurnEffect{}
	}

	prompt := fmt.Sprintf(`你是用户情绪信号分类器。当前没有具体事件链，只判断用户这句话对助手低落状态的作用。
用户原话：%s
只输出 JSON：{"signal":"heal|hurt|none","confidence":0.0}
- heal：用户在关心、安慰、哄或帮助解决情绪（如“别不开心了”“我给你点外卖”）。
- hurt：攻击、冷落、否定。
- none：其他。`, text)
	sctx, cancel := context.WithTimeout(ctx, chainSignalTimeout)
	defer cancel()
	started := time.Now()
	raw, err := chatter.ChatClean(sctx, prompt)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			log.Printf("[oxyz-signal] baseline timeout user=%s latency=%s", userID, time.Since(started))
		}
		return chainTurnEffect{}
	}
	var res chainSignalResult
	if err := parseJSONObject(raw, &res); err != nil {
		log.Printf("[oxyz-signal] baseline parse_failed user=%s", userID)
		return chainTurnEffect{}
	}
	signal := strings.ToLower(strings.TrimSpace(res.Signal))
	if res.Confidence < 0.6 {
		log.Printf("[oxyz-signal] baseline low_confidence user=%s signal=%s confidence=%.2f", userID, signal, res.Confidence)
		return chainTurnEffect{}
	}
	if signal != "heal" {
		return chainTurnEffect{}
	}
	until := now.Add(signalImpulseTTL)
	applied, err := h.usage.ApplyBaselineSignal(accountID, userID, signal, text, signalImpulseHeal, signalImpulseEnergy, until, now)
	if err != nil || !applied {
		return chainTurnEffect{}
	}
	if err := h.accelerateIllness(accountID, userID, now); err != nil {
		log.Printf("[life] illness acceleration failed account_id=%d: %v", accountID, err)
	}
	// 只有真正 heal 才占用 30 分钟额度；hurt/none 不吞掉后续服软。
	if err := h.usage.MarkOXYZJob(accountID, userID, "baseline_signal", key, "done"); err != nil {
		log.Printf("[oxyz-signal] baseline mark failed user=%s: %v", userID, err)
	}
	log.Printf("[oxyz-signal] baseline heal user=%s confidence=%.2f latency=%s", userID, res.Confidence, time.Since(started))
	return chainTurnEffect{
		suppressNegativeDrama: true,
		stateFact:             h.comfortNeutralStateFact(accountID, userID),
		recoveryFact:          "Z:心情有了些许回暖",
	}
}

// comfortNeutralStateFact 在压制负面戏剧点时保留一条中性物理事实，
// 避免模型只看到低能量却不知道原因。
func (h *Handler) comfortNeutralStateFact(accountID int64, userID string) string {
	var parts []string
	if life, ok, _ := h.usage.GetLifeState(accountID, userID); ok {
		if life.Fatigue >= 80 {
			parts = append(parts, "身体有些沉重")
		}
		if life.Health <= 20 {
			parts = append(parts, "身体不太舒服")
		}
	}
	if profile, ok, _ := h.usage.GetLifeProfile(accountID, userID); ok {
		if profile.WealthState == "broke" || profile.WealthState == "tight" {
			parts = append(parts, "手头有点紧")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Z:" + strings.Join(parts, "，")
}

func chainStateFact(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "health", "weather":
		return "Z:身体状态不佳"
	case "money":
		return "Z:手头有点紧"
	case "social", "romance", "family":
		return "Z:情绪状态不佳"
	default:
		return "Z:精神状态不佳"
	}
}
