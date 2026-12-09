package messaging

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	lifeGiftCategory      = "gift"
	lifeGiftSource        = "gift_estimated"
	lifeGiftRefusalKind   = "gift_refusal"
	lifeGiftMaxPerDay     = 2
	lifeGiftLedgerTimeout = 5 * time.Second
	// 送礼/买不起事件只用于当天可见，不参与“本周目标”的标题选举。
	lifeGiftHint        = "gift"
	lifeGiftRefusalHint = "gift_refusal"
)

// giftDecisionContext 只提供模型做决定所需的事实，不替模型下结论。
func giftDecisionContext(db *store.DB, accountID int64, userID, today string, now time.Time) string {
	if db == nil {
		return "（无）"
	}
	balance := "无钱包"
	if wallet, ok, err := db.GetLifeWallet(accountID, userID); err == nil && ok {
		balance = fmt.Sprintf("%d 分", wallet.BalanceCents)
	}
	recent := "（无）"
	if txs, err := db.ListLifeTransactions(accountID, userID, 50); err == nil {
		var items []string
		floor := now.AddDate(0, 0, -7).Format("2006-01-02")
		for _, tx := range txs {
			if tx.Category != lifeGiftCategory || tx.Day < floor {
				continue
			}
			items = append(items, tx.Description)
			if len(items) >= 3 {
				break
			}
		}
		if len(items) > 0 {
			recent = strings.Join(items, "；")
		}
	}
	schedule := "（今天没有日程）"
	if blocks, err := db.ListLifeSchedule(accountID, userID, today); err == nil && len(blocks) > 0 {
		var parts []string
		for _, block := range blocks {
			if len(parts) >= 6 {
				break
			}
			title := strings.TrimSpace(block.Title)
			if title == "" {
				title = strings.TrimSpace(block.Kind)
			}
			if title != "" {
				parts = append(parts, fmt.Sprintf("%s-%s %s", formatLifeClock(block.StartMin), formatLifeClock(block.EndMin), title))
			}
		}
		if len(parts) > 0 {
			schedule = strings.Join(parts, "；")
		}
	}
	known := "（无）"
	if records, err := db.ListMemoryEntries(); err == nil {
		var wishes, others []string
		for i := len(records) - 1; i >= 0 && len(wishes) < 4 && len(others) < 4; i-- {
			record := records[i]
			if record.UserID != userID || record.Entry.Basis == memoryAssistantOnlyBasis {
				continue
			}
			text := truncateRunes(strings.TrimSpace(record.Entry.Text), 40)
			if text == "" {
				continue
			}
			if memoryLooksLikeWish(text) {
				wishes = append(wishes, text)
			} else {
				others = append(others, text)
			}
		}
		texts := append(wishes, others...)
		if len(texts) > 0 {
			known = strings.Join(texts, "；")
		}
	}
	relation := "（未知）"
	if state, ok, err := db.GetRelationState(accountID, userID); err == nil && ok {
		relation = fmt.Sprintf("认识第%d天", state.ActiveDays)
		if state.StreakDays > 1 {
			relation += fmt.Sprintf("，连续%d天", state.StreakDays)
		}
	}
	return fmt.Sprintf("钱包余额：%s\n关系：%s\n最近送过：%s\n今天的日程：%s\n她记得你说过：%s",
		balance, relation, recent, schedule, known)
}

// applyLifeGifts 只落模型已经做出的决定：不因为愿望存在就自动送。
// 钱走 v2 唯一的 life_wallet/life_transactions 路径，拒绝则只留一条可见事件。
func applyLifeGifts(db *store.DB, accountID int64, userID, today string, gifts []lifeGiftOutput, now time.Time) error {
	if db == nil || len(gifts) == 0 {
		return nil
	}
	wallet, ok, err := db.GetLifeWallet(accountID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	balance := wallet.BalanceCents
	appliedCount := 0
	for _, gift := range gifts {
		if appliedCount >= lifeGiftMaxPerDay {
			break
		}
		item := truncateRunes(strings.TrimSpace(gift.Item), 30)
		if item == "" {
			log.Printf("[life] gift output dropped reason=empty_item wish_runes=%d", len([]rune(gift.Wish)))
			continue
		}
		wish := truncateRunes(strings.TrimSpace(gift.Wish), 40)
		key := giftWishKey(wish, item)
		ref := fmt.Sprintf("gift:%s:%s", today, key)
		if !gift.Send {
			if strings.EqualFold(strings.TrimSpace(gift.Reason), "insufficient") {
				markGiftRefusal(db, accountID, userID, today, key, item, wish, now)
			}
			continue
		}
		if gift.PriceCents <= 0 {
			log.Printf("[life] gift output dropped reason=invalid_price item_runes=%d", len([]rune(item)))
			continue
		}
		if gift.PriceCents > balance {
			markGiftRefusal(db, accountID, userID, today, key, item, wish, now)
			continue
		}
		entry := store.LifeLedgerEntry{
			Day:         today,
			AmountCents: -gift.PriceCents,
			Category:    lifeGiftCategory,
			Description: "给用户买" + item + "（估价）",
			Source:      lifeGiftSource,
			RefKey:      ref,
			StrictDebit: true,
		}
		ctx, cancel := context.WithTimeout(context.Background(), lifeGiftLedgerTimeout)
		updated, applied, err := db.ApplyLifeLedger(ctx, accountID, userID, entry)
		cancel()
		if err != nil {
			log.Printf("[life] gift ledger failed account:%d item_runes=%d: %v", accountID, len([]rune(item)), err)
			continue
		}
		if !applied {
			continue
		}
		balance = updated.BalanceCents
		appliedCount++

		summary := "她给你买了" + item
		if wish != "" {
			summary += "，因为你说过想要" + wish
		}
		if _, err := db.RecordLifeSocialEvent(accountID, userID, today, "你", lifeGiftCategory, summary, lifeGiftCategory, now); err != nil {
			log.Printf("[life] gift social event failed account:%d: %v", accountID, err)
		}
		detail := ""
		if wish != "" {
			detail = "因为你说过想要" + wish
		}
		if err := db.InsertZEvents(accountID, userID, []store.ZEvent{{
			Day: today, Title: summary, Kind: "life", Stage: "trigger",
			Status: "active", Weight: 3, Detail: detail, ExpiresDay: today, ChainHint: lifeGiftHint,
		}}); err != nil {
			log.Printf("[life] gift event failed account:%d: %v", accountID, err)
		}
	}
	return nil
}

// memoryLooksLikeWish 只决定哪条记忆优先排进“她知道的”上下文，
// 不触发送礼；送不送仍由模型输出的 gifts 决定。
func memoryLooksLikeWish(text string) bool {
	for _, cue := range []string{"想要", "想买", "希望", "要是能", "想要个"} {
		if strings.Contains(text, cue) {
			return true
		}
	}
	return false
}

func giftWishKey(wish, item string) string {
	key := strings.Join(strings.Fields(wish), "")
	if key == "" {
		key = strings.Join(strings.Fields(item), "")
	}
	return truncateRunes(key, 20)
}

// lifeGiftEventHook is nil in production; tests force a failed event insert.
var lifeGiftEventHook func(accountID int64, userID string, event store.ZEvent) error

// markGiftRefusal 让“这个月买不起”也能被看见；同一愿望同一天只记一次。
// 事件写入失败会清掉占位，避免“当天键已 done、事件却永远丢了”。
func markGiftRefusal(db *store.DB, accountID int64, userID, today, key, item, wish string, now time.Time) {
	if db == nil {
		return
	}
	title := "她算了算，这个月买不起" + item
	detail := ""
	if wish != "" {
		detail = "你说过想要" + wish
	}
	event := store.ZEvent{
		Day: today, Title: title, Kind: "money", Stage: "trigger",
		Status: "active", Weight: 2, Detail: detail, ExpiresDay: today, ChainHint: lifeGiftRefusalHint,
	}
	if _, err := db.RunClaimedOXYZJobAt(accountID, userID, lifeGiftRefusalKind, today+":"+key, now, func() error {
		if lifeGiftEventHook != nil {
			return lifeGiftEventHook(accountID, userID, event)
		}
		return db.InsertZEvents(accountID, userID, []store.ZEvent{event})
	}); err != nil {
		log.Printf("[life] gift refusal event failed account:%d: %v", accountID, err)
	}
}
