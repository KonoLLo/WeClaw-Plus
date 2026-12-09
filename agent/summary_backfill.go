package agent

import (
	"context"
	"log"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/safego"
)

// These are vars so tests can shorten the asynchronous path. Production values
// are deliberately conservative: one restore may summarize a few batches, and
// failures wait before another model call.
var (
	summaryBackfillCooldown    = 10 * time.Minute
	summaryBackfillMaxBatches  = 3
	summaryBackfillBatchTokens = 6000
	summaryBackfillStartDelay  = 2 * time.Second
	summaryBackfillIdleWait    = 10 * time.Second
	summaryBackfillTimeout     = 2 * time.Minute
)

// preserveSummaryForSession keeps the persisted summary across restart or a
// persona refresh, but clears it when /resume switches to another session.
// Legacy summary files have no session id; attach the current one on first
// read instead of dropping a summary the user already earned.
func (a *HTTPAgent) preserveSummaryForSession(conversationID, sessionID string) {
	if sessionID == "" {
		return
	}
	state := a.loadSummaryState(conversationID)
	if state.SessionID == "" {
		if state.Text == "" && state.Attempts == 0 {
			return
		}
		a.updateSummaryState(conversationID, func(latest *summaryState) {
			if latest.SessionID == "" {
				latest.SessionID = sessionID
			}
		})
		return
	}
	if state.SessionID == sessionID {
		return
	}
	a.clearSummary(conversationID)
	log.Printf("[context] summary_scope_reset conversation=%s old_session=%s new_session=%s",
		conversationID, state.SessionID, sessionID)
}

func summaryBackfillKey(conversationID, sessionID string) string {
	return conversationID + "\x00" + sessionID
}

func (a *HTTPAgent) beginSummaryBackfill(conversationID, sessionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.summaryBackfill == nil {
		a.summaryBackfill = make(map[string]bool)
	}
	key := summaryBackfillKey(conversationID, sessionID)
	if a.summaryBackfill[key] {
		return false
	}
	a.summaryBackfill[key] = true
	return true
}

func (a *HTTPAgent) endSummaryBackfill(key string) {
	a.mu.Lock()
	delete(a.summaryBackfill, key)
	a.mu.Unlock()
}

func (a *HTTPAgent) conversationBusy(conversationID string) bool {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	turn := a.turns[conversationID]
	return turn != nil && turn.refs > 0
}

func (a *HTTPAgent) waitSummaryBackfillIdle(conversationID string, maxWait time.Duration) bool {
	deadline := time.Now().Add(maxWait)
	for {
		if !a.conversationBusy(conversationID) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// maybeBackfillSummary is called only from RestoreHistory. It never performs a
// model call synchronously; no backlog still writes one line so "0" is a
// measured zero rather than a missing probe.
func (a *HTTPAgent) maybeBackfillSummary(conversationID, sessionID string, kept int, older []ChatMessage, meta []HistoryMessageMeta) {
	state := a.loadSummaryState(conversationID)
	if len(older) == 0 {
		logSummaryBackfill(kept, 0, 0, "no_backlog", state, sessionID, 0, 0)
		return
	}
	if len(meta) != len(older) {
		logSummaryBackfill(kept, 0, len(older), "no_meta", state, sessionID, 0, 0)
		return
	}
	start := summaryBackfillStart(state, meta)
	if start >= len(older) {
		logSummaryBackfill(kept, 0, 0, "covered", state, sessionID, meta[0].ID, meta[len(meta)-1].ID)
		return
	}
	from, to := meta[start].ID, meta[len(meta)-1].ID
	if state.LastAttemptUnix > 0 &&
		time.Since(time.Unix(state.LastAttemptUnix, 0)) < summaryBackfillCooldown {
		logSummaryBackfill(kept, 0, len(older)-start, "cooldown", state, sessionID, from, to)
		return
	}
	if !a.beginSummaryBackfill(conversationID, sessionID) {
		logSummaryBackfill(kept, 0, len(older)-start, "busy", state, sessionID, from, to)
		return
	}
	remaining := len(older) - start
	key := summaryBackfillKey(conversationID, sessionID)
	safego.SafeGo("agent:summary_backfill", func() {
		defer a.endSummaryBackfill(key)
		if summaryBackfillStartDelay > 0 {
			time.Sleep(summaryBackfillStartDelay)
		}
		if !a.waitSummaryBackfillIdle(conversationID, summaryBackfillIdleWait) {
			state := a.loadSummaryState(conversationID)
			logSummaryBackfill(kept, 0, remaining, "turn_busy", state, sessionID, from, to)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), summaryBackfillTimeout)
		defer cancel()
		a.runSummaryBackfill(ctx, conversationID, sessionID, kept, older[start:], meta[start:])
	})
}

func (a *HTTPAgent) runSummaryBackfill(ctx context.Context, conversationID, sessionID string, kept int, older []ChatMessage, meta []HistoryMessageMeta) {
	state := a.loadSummaryState(conversationID)
	if !a.summaryScopeMatches(conversationID, sessionID) {
		from, to := int64(0), int64(0)
		if len(meta) > 0 {
			from, to = meta[0].ID, meta[len(meta)-1].ID
		}
		logSummaryBackfill(kept, 0, len(older), "scope_changed", state, sessionID, from, to)
		return
	}
	start := summaryBackfillStart(state, meta)
	compacted := 0
	batches := 0
	for batches < summaryBackfillMaxBatches {
		base := a.loadSummaryState(conversationID)
		start = summaryBackfillStart(base, meta)
		if start >= len(older) {
			break
		}
		end, batch, batchMeta := takeSummaryBatch(older, meta, start, summaryBackfillBatchTokens)
		if end <= start {
			break
		}
		summary, err := a.summarizeOlder(ctx, base.Text, batch)
		if !a.summaryScopeMatches(conversationID, sessionID) {
			state = a.loadSummaryState(conversationID)
			logSummaryBackfill(kept, compacted, len(older)-start, "scope_changed", state, sessionID,
				batchMeta[0].ID, batchMeta[len(batchMeta)-1].ID)
			return
		}
		now := time.Now().Unix()
		a.updateSummaryState(conversationID, func(latest *summaryState) {
			latest.Attempts++
			if err != nil {
				latest.ErrorCount++
				latest.LastError = truncateToRunes(err.Error(), 200)
			} else {
				mergeSummaryText(latest, base, summary)
				if latest.SessionID == "" {
					latest.SessionID = sessionID
				}
				latest.LastError = ""
				mergeSummaryCoverage(latest, batchMeta[0], batchMeta[len(batchMeta)-1], len(batch))
			}
			latest.LastAttemptUnix = now
			latest.UpdatedUnix = now
		})
		if err != nil {
			state = a.loadSummaryState(conversationID)
			logSummaryBackfill(kept, compacted, len(older)-start, "error", state, sessionID,
				batchMeta[0].ID, batchMeta[len(batchMeta)-1].ID)
			return
		}
		compacted += len(batch)
		start = end
		batches++
	}
	state = a.loadSummaryState(conversationID)
	remaining := len(older) - start
	reason := "ok"
	if remaining > 0 {
		reason = "partial"
	}
	from, to := int64(0), int64(0)
	if len(meta) > 0 {
		from, to = meta[0].ID, meta[len(meta)-1].ID
	}
	logSummaryBackfill(kept, compacted, remaining, reason, state, sessionID, from, to)
}

func summaryBackfillStart(state summaryState, meta []HistoryMessageMeta) int {
	start := 0
	if state.CoveredToMessageID > 0 {
		for start < len(meta) && meta[start].ID <= state.CoveredToMessageID {
			start++
		}
	}
	return start
}

func takeSummaryBatch(older []ChatMessage, meta []HistoryMessageMeta, start, maxTokens int) (int, []ChatMessage, []HistoryMessageMeta) {
	if start >= len(older) {
		return start, nil, nil
	}
	used := 0
	end := start
	for end < len(older) {
		cost := 4 + estimateContentTokens(older[end].Content)
		if end > start && maxTokens > 0 && used+cost > maxTokens {
			break
		}
		used += cost
		end++
	}
	return end, older[start:end], meta[start:end]
}

func logSummaryBackfill(kept, compacted, skipped int, reason string, state summaryState, sessionID string, from, to int64) {
	log.Printf("[context] summary_backfill kept=%d compacted=%d skipped=%d reason=%s attempts=%d errors=%d session=%s from=%d to=%d",
		kept, compacted, skipped, reason, state.Attempts, state.ErrorCount, sessionID, from, to)
}
