package messaging

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestUpsertAutoKeepsMultiplePreferences(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	user := scopedU1
	facts := []MemoryLearnedFact{
		{Text: "用户喜欢吃冰淇淋", Category: memoryCategoryProfile, Layer: "profile", Basis: "explicit", Confidence: 0.8},
		{Text: "用户喜欢吃棉花糖", Category: memoryCategoryProfile, Layer: "profile", Basis: "explicit", Confidence: 0.8},
		{Text: "用户喜欢吃草莓", Category: memoryCategoryProfile, Layer: "profile", Basis: "explicit", Confidence: 0.8},
	}
	for _, fact := range facts {
		if _, _, err := store.UpsertAuto(user, fact); err != nil {
			t.Fatalf("upsert %q: %v", fact.Text, err)
		}
	}
	entries := store.List(user)
	if len(entries) != 3 {
		t.Fatalf("multiple preferences must coexist, got %d entries: %+v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Layer != "profile" {
			t.Fatalf("preference layer = %q", e.Layer)
		}
	}
}

func TestUpsertAutoSingleEventStaysEvent(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	user := scopedU1
	entry, _, err := store.UpsertAuto(user, MemoryLearnedFact{
		Text: "用户今天吃了冰淇淋", Category: memoryCategoryNote, Layer: "event", Basis: "behavior", Confidence: 0.6,
	})
	if err != nil {
		t.Fatal(err)
	}
	if entry.Layer != "event" {
		t.Fatalf("single action must stay event, got %q", entry.Layer)
	}
	if memoryLooksLikePreference(entry.Text) {
		t.Fatal("test text should not look like a preference")
	}
}

func TestMarkHitIncrementsCounters(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	user := scopedU1
	entry, _, err := store.UpsertAuto(user, MemoryLearnedFact{Text: "用户喜欢喝美式", Category: memoryCategoryProfile, Layer: "profile"})
	if err != nil {
		t.Fatal(err)
	}
	store.MarkHit(user, []int64{entry.ID})
	store.MarkHit(user, []int64{entry.ID})
	entries := store.List(user)
	if len(entries) != 1 || entries[0].HitCount != 2 || entries[0].LastHitAt == nil {
		t.Fatalf("hit counters = %+v", entries)
	}
}

func TestEvictionKeepsProfileAndDropsLowestEvent(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	user := scopedU1
	now := time.Now().UTC()
	store.mu.Lock()
	entries := make([]MemoryEntry, 0, memoryAutoMaxPerUser)
	entries = append(entries, MemoryEntry{
		ID: 1, Text: "用户喜欢喝咖啡", Source: memorySourceAuto, Category: memoryCategoryProfile,
		Layer: "profile", Confidence: 0.9, CreatedAt: now,
	})
	for i := 0; i < memoryAutoMaxPerUser-1; i++ {
		entries = append(entries, MemoryEntry{
			ID: int64(i + 2), Text: fmt.Sprintf("用户某天提到的事情 %d", i), Source: memorySourceAuto,
			Category: memoryCategoryNote, Layer: "event", Confidence: 0.5, CreatedAt: now.Add(-time.Duration(i+1) * time.Hour),
		})
	}
	store.data.Users[user] = entries
	store.mu.Unlock()

	if _, _, err := store.UpsertAuto(user, MemoryLearnedFact{Text: "用户今天看了电影", Category: memoryCategoryNote, Layer: "event"}); err != nil {
		t.Fatalf("upsert should evict an event, got %v", err)
	}
	after := store.List(user)
	if len(after) != memoryAutoMaxPerUser {
		t.Fatalf("entries after eviction = %d", len(after))
	}
	foundProfile := false
	for _, e := range after {
		if e.ID == 1 && e.Layer == "profile" {
			foundProfile = true
		}
	}
	if !foundProfile {
		t.Fatal("profile entry must survive eviction")
	}
}
