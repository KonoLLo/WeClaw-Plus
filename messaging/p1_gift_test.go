package messaging

import (
	"bytes"
	"encoding/json"
	"log"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func giftPlanReply(gift map[string]any) string {
	payload := map[string]any{"activity": "在家", "physical_energy": 60}
	if gift != nil {
		payload["gifts"] = []map[string]any{gift}
	}
	blob, _ := json.Marshal(payload)
	return string(blob)
}

func seedGiftWallet(t *testing.T, db *store.DB, userID, today string, balance int64) {
	t.Helper()
	if err := db.SaveLifeProfile(1, userID, store.LifeProfile{WorldKind: "modern_human", WealthState: "comfortable"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLifeWallet(1, userID, store.LifeWallet{
		Currency: "元", BalanceCents: balance, DailyCostCents: 1000,
		RentCents: 3000, RentDay: 2, LastSettledDay: today,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGiftDecisionContextCarriesFactorsNotTasks(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-context", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)
	if _, err := db.SyncMemoryEntries(userID, []store.MemoryEntry{{
		Text: "我想要一个新键盘", Source: "auto", Category: "profile", Layer: "profile",
		Basis: "explicit", CreatedAt: now,
	}}, nil); err != nil {
		t.Fatal(err)
	}

	got := giftDecisionContext(db, 1, userID, today, now)
	for _, want := range []string{"100000 分", "新键盘", "最近送过", "今天的日程"} {
		if !strings.Contains(got, want) {
			t.Fatalf("gift context 缺 %q：%q", want, got)
		}
	}
}

// 愿望只是“她知道的事”，代码不得因为愿望存在就自动送礼。
func TestGiftNotTriggeredByWishMemoryAlone(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-noauto", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)
	if _, err := db.SyncMemoryEntries(userID, []store.MemoryEntry{{
		Text: "我想要一个新键盘", Source: "auto", Category: "profile", Layer: "profile",
		Basis: "explicit", CreatedAt: now,
	}}, nil); err != nil {
		t.Fatal(err)
	}
	stub := &proactiveStub{reply: giftPlanReply(nil)}

	if err := runZPlanWithEventsAndGifts(db, stub, 1, userID, now, today,
		rand.New(rand.NewSource(7)), false, true); err != nil {
		t.Fatal(err)
	}
	if txs, _ := db.ListLifeTransactions(1, userID, 10); len(txs) != 0 {
		t.Fatalf("没有模型决定却自动送礼：%+v", txs)
	}
	if events, _ := db.ListLifeSocialEventsBetween(1, userID, today, today, 10); len(events) != 0 {
		t.Fatalf("没有模型决定却产生礼物事件：%+v", events)
	}
}

func TestGiftAppliesLedgerAndRelationshipEventOnce(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-apply", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)
	reply := giftPlanReply(map[string]any{
		"wish": "新键盘", "item": "机械键盘", "price_cents": 30000, "send": true,
	})
	stub := &proactiveStub{reply: reply}

	for i := 0; i < 2; i++ {
		if err := runZPlanWithEventsAndGifts(db, stub, 1, userID, now, today,
			rand.New(rand.NewSource(7)), false, true); err != nil {
			t.Fatalf("第 %d 次 plan 失败：%v", i+1, err)
		}
	}

	wallet, ok, err := db.GetLifeWallet(1, userID)
	if err != nil || !ok || wallet.BalanceCents != 70000 {
		t.Fatalf("余额应只扣一次：wallet=%+v ok=%v err=%v", wallet, ok, err)
	}
	txs, err := db.ListLifeTransactions(1, userID, 20)
	if err != nil {
		t.Fatal(err)
	}
	gifts := 0
	for _, tx := range txs {
		if tx.Category != lifeGiftCategory {
			continue
		}
		gifts++
		if tx.AmountCents != -30000 || tx.Source != lifeGiftSource || tx.RefKey != "gift:"+today+":新键盘" {
			t.Fatalf("礼物流水不对：%+v", tx)
		}
	}
	if gifts != 1 {
		t.Fatalf("礼物流水数=%d, want 1（%+v）", gifts, txs)
	}

	events, err := db.ListLifeSocialEventsBetween(1, userID, today, today, 10)
	if err != nil {
		t.Fatal(err)
	}
	foundSocial := false
	for _, event := range events {
		if event.Kind == lifeGiftCategory && strings.Contains(event.Summary, "机械键盘") {
			foundSocial = true
		}
	}
	if !foundSocial {
		t.Fatalf("缺“她为你做过的事”：%+v", events)
	}
	profile, _, _ := db.GetLifeProfile(1, userID)
	if strings.Contains(profile.ItemsJSON, "机械键盘") {
		t.Fatalf("礼物不得写进她的家当：%s", profile.ItemsJSON)
	}
	zEvents, err := db.ListZEvents(1, userID, today, "trigger")
	if err != nil {
		t.Fatal(err)
	}
	foundEvent := false
	for _, event := range zEvents {
		if event.Kind == "life" && strings.Contains(event.Title, "机械键盘") {
			foundEvent = true
			if event.ExpiresDay != today {
				t.Fatalf("送礼事件应只活当天：expires=%q", event.ExpiresDay)
			}
		}
	}
	if !foundEvent {
		t.Fatalf("缺可见的送礼事件：%+v", zEvents)
	}
}

// 夜间装配针：economy 打开时，z_plan 的 gift 决定必须走到负账与关系事件。
// 被静默丢弃的 gift 字段要能从日志归因，但日志不得带 item/wish 正文。
func TestGiftDroppedOutputsAreLoggedWithoutContent(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-drop-log", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	if err := applyLifeGifts(db, 1, userID, today, []lifeGiftOutput{
		{Wish: "秘密愿望", Item: "", PriceCents: 100, Send: true},
		{Wish: "", Item: "秘密键盘", PriceCents: 0, Send: true},
	}, now); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"reason=empty_item", "reason=invalid_price"} {
		if !strings.Contains(out, want) {
			t.Fatalf("丢弃原因没有落日志 %q：%q", want, out)
		}
	}
	for _, banned := range []string{"秘密愿望", "秘密键盘"} {
		if strings.Contains(out, banned) {
			t.Fatalf("日志泄露了 gift 正文 %q：%q", banned, out)
		}
	}
}

// 代码闸门：一天最多 2 件；第 3 条模型决定不得产生流水。
func TestGiftDailyCapStopsThirdGift(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-cap", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)
	payload := map[string]any{"activity": "在家", "physical_energy": 60, "gifts": []map[string]any{
		{"wish": "键盘", "item": "键盘", "price_cents": 10000, "send": true},
		{"wish": "台灯", "item": "台灯", "price_cents": 10000, "send": true},
		{"wish": "杯子", "item": "杯子", "price_cents": 10000, "send": true},
	}}
	blob, _ := json.Marshal(payload)
	stub := &proactiveStub{reply: string(blob)}

	if err := runZPlanWithEventsAndGifts(db, stub, 1, userID, now, today,
		rand.New(rand.NewSource(7)), false, true); err != nil {
		t.Fatal(err)
	}

	txs, err := db.ListLifeTransactions(1, userID, 20)
	if err != nil {
		t.Fatal(err)
	}
	gifts := 0
	for _, tx := range txs {
		if tx.Category == lifeGiftCategory {
			gifts++
		}
	}
	if gifts != lifeGiftMaxPerDay {
		t.Fatalf("礼物流水数=%d, want %d（%+v）", gifts, lifeGiftMaxPerDay, txs)
	}
	wallet, _, _ := db.GetLifeWallet(1, userID)
	if wallet.BalanceCents != 80000 {
		t.Fatalf("余额应只扣 2 件：%d", wallet.BalanceCents)
	}
}

func TestGiftNightlyAssemblyAppliesWhenEconomyOn(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-nightly", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: giftPlanReply(map[string]any{
		"wish": "新键盘", "item": "机械键盘", "price_cents": 30000, "send": true,
	})}

	runP140NightlyOnce(t, db, stub, now, config.LifeConfig{Economy: boolPtr(true)})

	txs, err := db.ListLifeTransactions(1, userID, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tx := range txs {
		if tx.Category == lifeGiftCategory && tx.RefKey == "gift:"+today+":新键盘" {
			found = true
		}
	}
	if !found {
		t.Fatalf("夜间 z_plan 的送礼决定没有落账：%+v", txs)
	}
}

// 夜间装配针：economy 关闭时，即使模型输出送礼决定也不得动钱。
func TestGiftNightlyAssemblySkipsWhenEconomyOff(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-nightly-off", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)
	_ = db.MarkOXYZJob(1, userID, "y_next", today, "done")
	stub := &proactiveStub{reply: giftPlanReply(map[string]any{
		"wish": "新键盘", "item": "机械键盘", "price_cents": 30000, "send": true,
	})}

	runP140NightlyOnce(t, db, stub, now, config.LifeConfig{Economy: boolPtr(false)})

	if txs, _ := db.ListLifeTransactions(1, userID, 10); len(txs) != 0 {
		t.Fatalf("economy=false 的夜间循环动了钱：%+v", txs)
	}
}

func TestGiftRespectsEconomySwitch(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-economy-off", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 100000)
	stub := &proactiveStub{reply: giftPlanReply(map[string]any{
		"wish": "新键盘", "item": "机械键盘", "price_cents": 30000, "send": true,
	})}

	if err := runZPlanWithEventsAndGifts(db, stub, 1, userID, now, today,
		rand.New(rand.NewSource(7)), false, false); err != nil {
		t.Fatal(err)
	}

	if txs, _ := db.ListLifeTransactions(1, userID, 10); len(txs) != 0 {
		t.Fatalf("economy 关闭时不得动钱：%+v", txs)
	}
	if events, _ := db.ListLifeSocialEventsBetween(1, userID, today, today, 10); len(events) != 0 {
		t.Fatalf("economy 关闭时不得产生礼物事件：%+v", events)
	}
}

func TestGiftUnaffordableDoesNotGoNegative(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	db, userID := newProactiveEnv(t, "gift-broke", now)
	today := now.Format("2006-01-02")
	seedGiftWallet(t, db, userID, today, 10000)
	stub := &proactiveStub{reply: giftPlanReply(map[string]any{
		"wish": "新键盘", "item": "机械键盘", "price_cents": 30000, "send": true,
	})}

	if err := runZPlanWithEventsAndGifts(db, stub, 1, userID, now, today,
		rand.New(rand.NewSource(7)), false, true); err != nil {
		t.Fatal(err)
	}

	wallet, _, _ := db.GetLifeWallet(1, userID)
	if wallet.BalanceCents != 10000 {
		t.Fatalf("买不起不应扣钱：%d", wallet.BalanceCents)
	}
	if txs, _ := db.ListLifeTransactions(1, userID, 10); len(txs) != 0 {
		t.Fatalf("买不起不应有流水：%+v", txs)
	}
	zEvents, _ := db.ListZEvents(1, userID, today, "trigger")
	found := false
	for _, event := range zEvents {
		if event.Kind == "money" && strings.Contains(event.Title, "买不起") {
			found = true
		}
	}
	if !found {
		t.Fatalf("买不起应留下可见事件：%+v", zEvents)
	}
}
