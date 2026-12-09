package messaging

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// post_tick 的键只能在结算成功后落 done；失败要清占位，当天还能重试。
func TestPostTickSettlementFailureNotDoneAndRetries(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "posttick-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user := "u1"
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	if err := db.SaveLifeProfile(1, user, store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, user, store.LifeWallet{
		Currency: "元", BalanceCents: 100000, DailyCostCents: 1000,
		RentCents: 3000, RentDay: 2, LastSettledDay: "2026-12-04",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLifeJob(1, user, store.LifeJob{
		Title: "值守", Kind: "duty", IncomeCents: 0, PaydayDay: 10,
		WorkDays: "1,2,3,4,5", StartMin: 540, EndMin: 1080,
	}); err != nil {
		t.Fatal(err)
	}

	oldHook := lifePostTickSettleHook
	lifePostTickSettleHook = func(int64, string, string) error { return errors.New("settlement failed") }
	t.Cleanup(func() { lifePostTickSettleHook = oldHook })

	claimed, err := runLifePostTickSettle(context.Background(), db, config.LifeConfig{}, 1, user, now)
	if err == nil || !claimed {
		t.Fatalf("失败结算应返回错误且已占位：claimed=%v err=%v", claimed, err)
	}
	if got := db.GetOXYZJobStatus(1, user, "post_tick", now.Format("2006-01-02")); got != "" {
		t.Fatalf("结算失败后键不得落成 done：%q", got)
	}

	lifePostTickSettleHook = nil
	claimed, err = runLifePostTickSettle(context.Background(), db, config.LifeConfig{}, 1, user, now)
	if err != nil || !claimed {
		t.Fatalf("同日重试应成功：claimed=%v err=%v", claimed, err)
	}
	if got := db.GetOXYZJobStatus(1, user, "post_tick", now.Format("2006-01-02")); got != "done" {
		t.Fatalf("成功结算后键应为 done：%q", got)
	}
	wallet, ok, err := db.GetLifeWallet(1, user)
	if err != nil || !ok || wallet.LastSettledDay != "2026-12-05" {
		t.Fatalf("重试未完成结算：wallet=%+v ok=%v err=%v", wallet, ok, err)
	}
}

// R-1：买不起事件也必须“事件写成后才落 done”；失败要清占位并可当天重试。
func TestGiftRefusalFailureClearsClaimAndRetries(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "gift-refusal-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user := "u1"
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	today := now.Format("2006-01-02")
	period := today + ":键盘"

	oldHook := lifeGiftEventHook
	lifeGiftEventHook = func(int64, string, store.ZEvent) error { return errors.New("event insert failed") }
	t.Cleanup(func() { lifeGiftEventHook = oldHook })

	markGiftRefusal(db, 1, user, today, "键盘", "键盘", "想要键盘", now)
	if got := db.GetOXYZJobStatus(1, user, lifeGiftRefusalKind, period); got != "" {
		t.Fatalf("事件失败后不得留 done/pending：%q", got)
	}
	if events, _ := db.ListZEvents(1, user, today, "trigger"); len(events) != 0 {
		t.Fatalf("事件失败却写进了事件：%+v", events)
	}

	lifeGiftEventHook = nil
	markGiftRefusal(db, 1, user, today, "键盘", "键盘", "想要键盘", now)
	if got := db.GetOXYZJobStatus(1, user, lifeGiftRefusalKind, period); got != "done" {
		t.Fatalf("重试成功后应为 done：%q", got)
	}
	events, err := db.ListZEvents(1, user, today, "trigger")
	if err != nil || len(events) != 1 || events[0].Kind != "money" {
		t.Fatalf("重试没有写出买不起事件：%+v err=%v", events, err)
	}
}
