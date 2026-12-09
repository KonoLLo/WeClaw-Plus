package messaging

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// lifeWorkMissed reports whether today's work block was skipped for sleep or
// illness. A missed day must not emit a "今天白班" fact.
func lifeWorkMissed(db *store.DB, accountID int64, userID string, day time.Time) bool {
	if db == nil {
		return false
	}
	status := db.GetOXYZJobStatus(accountID, userID, store.LifeWorkMissedKind, day.Format("2006-01-02"))
	return status == store.LifeWorkMissedSleep || status == store.LifeWorkMissedIllness
}

// markIllnessWorkMissed 让生病日出勤日留下缺勤标记（结算据此扣一天工资）。
// 只标今天且只标一次：睡过头已经标过的日子不覆盖，非排班日不标。
func markIllnessWorkMissed(db *store.DB, accountID int64, userID string, now time.Time) {
	if db == nil {
		return
	}
	state, ok, err := db.GetLifeState(accountID, userID)
	if err != nil || !ok || !lifeIllnessActive(state) {
		return
	}
	job, ok, err := db.GetActiveLifeJob(accountID, userID)
	if err != nil || !ok || job.Status != "active" || !job.WorksOn(now) {
		return
	}
	day := now.Format("2006-01-02")
	if db.GetOXYZJobStatus(accountID, userID, store.LifeWorkMissedKind, day) != "" {
		return
	}
	if err := db.MarkOXYZJobAt(accountID, userID, store.LifeWorkMissedKind, day, store.LifeWorkMissedIllness, now); err != nil {
		log.Printf("[life] illness work_missed save failed account_id=%d: %v", accountID, err)
	}
}

const lifeWorkMissedPaidKind = "work_missed_wage"

// runLifeWorkMissedWage settles today's missed-day deduction after the plan
// and illness marker exist. ref key stays day:wage_miss, so the nightly
// settlement catch-up and this immediate path can never double-charge; the
// ledger clamps to the available balance instead of going negative.
func runLifeWorkMissedWage(ctx context.Context, db *store.DB, cfg config.LifeConfig, accountID int64, userID string, now time.Time) (bool, error) {
	if db == nil || !cfg.EconomyEnabled() {
		return false, nil
	}
	day := now.Format("2006-01-02")
	status := db.GetOXYZJobStatus(accountID, userID, store.LifeWorkMissedKind, day)
	if status != store.LifeWorkMissedSleep && status != store.LifeWorkMissedIllness {
		return false, nil
	}
	job, ok, err := db.GetActiveLifeJob(accountID, userID)
	if err != nil || !ok || job.Status != "active" || !job.WorksOn(now) {
		return false, err
	}
	amount := job.DailyWageCents(now)
	if amount <= 0 {
		return false, nil
	}
	if _, ok, err := db.GetLifeWallet(accountID, userID); err != nil || !ok {
		return false, err
	}
	claimed, err := db.RunClaimedOXYZJobAt(accountID, userID, lifeWorkMissedPaidKind, day, now, func() error {
		_, _, err := db.ApplyLifeLedger(ctx, accountID, userID, store.LifeLedgerEntry{
			Day:         day,
			AmountCents: -amount,
			Category:    "wage_miss",
			Description: "缺勤扣薪",
			Source:      "settle",
			RefKey:      day + ":wage_miss",
		})
		return err
	})
	if err != nil {
		return claimed, err
	}
	if claimed {
		log.Printf("[life] work_missed wage account:%d/user:%s day=%s status=%s amount=%d",
			accountID, userID, day, status, -amount)
	}
	return claimed, nil
}

func lifeWorkShiftText(job store.LifeJob) string {
	end := formatLifeClock(job.EndMin)
	switch {
	case job.StartMin < 6*60:
		return "今天夜班，早上才回来"
	case job.StartMin < 12*60:
		return "今天白班，" + end + " 下班"
	default:
		return "今天晚班，" + end + " 下班"
	}
}

func formatLifeClock(minutes int) string {
	if minutes < 0 {
		minutes = 0
	}
	minutes %= 24 * 60
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

func lifeSleepBlock(block store.LifeBlock) bool {
	return block.Need == "sleep" || strings.Contains(block.Kind, "睡") || strings.Contains(block.Title, "睡")
}

func lifeBlocksOverlap(aStart, aEnd, bStart, bEnd int) bool {
	return aStart < bEnd && bStart < aEnd
}

// ensureLifeWorkBlock inserts the active job's work block. If the work window
// overlaps sleep, the work block yields and missed=true is returned; the caller
// records work_missed for P1-4 wage handling.
func ensureLifeWorkBlock(blocks []store.LifeBlock, job store.LifeJob, day time.Time) ([]store.LifeBlock, bool) {
	if job.Status != "active" || !job.WorksOn(day) {
		return blocks, false
	}
	start, end := job.StartMin, job.EndMin
	if end <= start {
		return blocks, false
	}
	for _, block := range blocks {
		if lifeSleepBlock(block) && lifeBlocksOverlap(block.StartMin, block.EndMin, start, end) {
			return blocks, true
		}
	}
	result := make([]store.LifeBlock, 0, len(blocks)+1)
	for _, block := range blocks {
		if !lifeBlocksOverlap(block.StartMin, block.EndMin, start, end) {
			result = append(result, block)
			continue
		}
		result = append(result, subtractLifeBlock(block, start, end)...)
	}
	hours := float64(end-start) / 60
	result = append(result, store.LifeBlock{
		StartMin:   start,
		EndMin:     end,
		Kind:       "work",
		Need:       "work",
		Title:      job.Title,
		Location:   "工作地点",
		EnergyCost: int(hours * 4),
		Visibility: "public",
	})
	return capLifeBlocks(result), false
}

func subtractLifeBlock(block store.LifeBlock, start, end int) []store.LifeBlock {
	if !lifeBlocksOverlap(block.StartMin, block.EndMin, start, end) {
		return []store.LifeBlock{block}
	}
	var out []store.LifeBlock
	if block.StartMin < start {
		before := block
		before.EndMin = start
		out = append(out, before)
	}
	if block.EndMin > end {
		after := block
		after.StartMin = end
		out = append(out, after)
	}
	return out
}

func capLifeBlocks(blocks []store.LifeBlock) []store.LifeBlock {
	sort.SliceStable(blocks, func(i, j int) bool {
		return blocks[i].StartMin < blocks[j].StartMin
	})
	if len(blocks) > 16 {
		kept := make([]store.LifeBlock, 0, 16)
		for _, block := range blocks {
			if block.Kind == "work" || lifeSleepBlock(block) {
				kept = append(kept, block)
			}
		}
		for _, block := range blocks {
			if len(kept) >= 16 {
				break
			}
			if block.Kind == "work" || lifeSleepBlock(block) {
				continue
			}
			kept = append(kept, block)
		}
		blocks = kept
		sort.SliceStable(blocks, func(i, j int) bool {
			return blocks[i].StartMin < blocks[j].StartMin
		})
	}
	for i := range blocks {
		blocks[i].BlockID = i + 1
	}
	return blocks
}
