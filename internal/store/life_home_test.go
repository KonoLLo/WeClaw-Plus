package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestDecodeLifeItemsToleratesLegacyShapes(t *testing.T) {
	if items := DecodeLifeItems("not-json"); len(items) != 0 {
		t.Fatalf("invalid json -> %#v", items)
	}
	if items := DecodeLifeItems(`["搪瓷杯","小台灯"]`); len(items) != 2 || items[0].Name != "搪瓷杯" {
		t.Fatalf("string array -> %#v", items)
	}
	if items := DecodeLifeItems(`[{"name":"搪瓷杯","from":"gift"}]`); len(items) != 1 || items[0].From != "gift" {
		t.Fatalf("object array -> %#v", items)
	}
}

func TestMergeLifeItemsDedupesMovesAndCaps(t *testing.T) {
	raw := ""
	for i := 0; i < lifeItemsCap+1; i++ {
		raw = MergeLifeItems(raw, []string{"item-" + string(rune('a'+i))}, "own", "2026-12-04")
	}
	items := DecodeLifeItems(raw)
	if len(items) != lifeItemsCap {
		t.Fatalf("cap=%d want %d", len(items), lifeItemsCap)
	}
	if items[0].Name != "item-b" {
		t.Fatalf("oldest should be dropped, got %q", items[0].Name)
	}
	raw = MergeLifeItems(raw, []string{"item-c"}, "gift", "2026-12-05")
	items = DecodeLifeItems(raw)
	if len(items) != lifeItemsCap {
		t.Fatalf("re-add grew list: %d", len(items))
	}
	seen := 0
	for _, item := range items {
		if item.Name == "item-c" {
			seen++
			if item.From != "gift" || item.Day != "2026-12-05" {
				t.Fatalf("re-add did not refresh: %#v", item)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("item-c appears %d times", seen)
	}
	if items[len(items)-1].Name != "item-c" {
		t.Fatalf("re-added item should move to tail, got %q", items[len(items)-1].Name)
	}
}

func TestMergeLifeHomeKeepsOldWhenEmpty(t *testing.T) {
	raw := MergeLifeHome("", "海边的旧公寓", "2026-12-04")
	if home := DecodeLifeHome(raw); home.Place != "海边的旧公寓" || home.Day != "2026-12-04" {
		t.Fatalf("home=%#v", home)
	}
	if again := MergeLifeHome(raw, "  ", "2026-12-05"); again != raw {
		t.Fatalf("empty place must keep old home: %s", again)
	}
}

func TestLifeProfileRoundtripHomeAndItems(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "life-home.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := LifeProfile{
		WorldKind: "modern_human", WealthState: "comfortable", Payday: 5, IncomeLevel: "medium",
		HomeJSON:  MergeLifeHome("", "海边的旧公寓", "2026-12-04"),
		ItemsJSON: MergeLifeItems("", []string{"搪瓷杯", "小台灯"}, "own", "2026-12-04"),
	}
	if err := db.SaveLifeProfile(1, "u1", profile); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.GetLifeProfile(1, "u1")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if DecodeLifeHome(got.HomeJSON).Place != "海边的旧公寓" {
		t.Fatalf("home_json=%s", got.HomeJSON)
	}
	var items []LifeItem
	if err := json.Unmarshal([]byte(got.ItemsJSON), &items); err != nil || len(items) != 2 {
		t.Fatalf("items=%s err=%v", got.ItemsJSON, err)
	}
}
