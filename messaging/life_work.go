package messaging

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func lifeJobWorksOn(job store.LifeJob, day time.Time) bool {
	weekday := int(day.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	for _, token := range strings.Split(job.WorkDays, ",") {
		if strings.TrimSpace(token) == fmt.Sprintf("%d", weekday) {
			return true
		}
	}
	return false
}

// lifeWorkMissed reports whether today's work block was skipped for sleep.
// A missed day must not emit a "今天白班" fact.
func lifeWorkMissed(db *store.DB, accountID int64, userID string, day time.Time) bool {
	if db == nil {
		return false
	}
	return db.GetOXYZJobStatus(accountID, userID, "work_missed", day.Format("2006-01-02")) == "sleep_overlap"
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
	if job.Status != "active" || !lifeJobWorksOn(job, day) {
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
