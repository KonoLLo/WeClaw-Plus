package messaging

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryAssistantOnlyVisibilityAcrossReadPoints(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	now := time.Now().UTC()
	old := MemoryEntry{
		ID: 101, Text: "助手给用户留了旧饭团", Source: memorySourceAuto,
		Category: memoryCategoryNote, Layer: "event", Basis: memoryAssistantOnlyBasis,
		CreatedAt: now.Add(-4 * 24 * time.Hour),
	}
	recent := MemoryEntry{
		ID: 102, Text: "助手给用户留了新饭团", Source: memorySourceAuto,
		Category: memoryCategoryNote, Layer: "event", Basis: memoryAssistantOnlyBasis,
		CreatedAt: now.Add(-2 * 24 * time.Hour),
	}
	long := MemoryEntry{
		ID: 103, Text: "用户喜欢喝美式", Source: memorySourceAuto,
		Category: memoryCategoryProfile, Layer: "profile", Basis: "explicit",
		CreatedAt: now.Add(-30 * 24 * time.Hour),
	}
	store.mu.Lock()
	store.data.Users[scopedU1] = []MemoryEntry{old, recent, long}
	store.mu.Unlock()

	list := store.List(scopedU1)
	if len(list) != 2 {
		t.Fatalf("List should hide expired assistant_only: %#v", list)
	}
	if list[0].ID != 102 || list[1].ID != 103 {
		t.Fatalf("List wrong entries: %#v", list)
	}

	matches := store.Find(scopedU1, "饭团")
	if len(matches) != 1 || matches[0].ID != 102 {
		t.Fatalf("Find should hide expired assistant_only: %#v", matches)
	}

	if text := formatMemoryList(list, 1); strings.Contains(text, "旧饭团") || !strings.Contains(text, "新饭团") {
		t.Fatalf("/记忆 list visibility wrong: %s", text)
	}
	if text := formatMemoryForExtraction(list); strings.Contains(text, "旧饭团") || !strings.Contains(text, "新饭团") {
		t.Fatalf("reflection existing visibility wrong: %s", text)
	}
	if text, _ := formatMemoryPrompt(list, "饭团"); strings.Contains(text, "旧饭团") || !strings.Contains(text, "新饭团") {
		t.Fatalf("chat prompt visibility wrong: %s", text)
	}
	if !memoryVisible(long, now) {
		t.Fatal("30-day explicit memory must stay visible")
	}
}

func TestMemoryAssistantOnlyExpiryOracle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := NewMemoryStore(path)
	if err != nil {
		t.Fatal(err)
	}
	userID := "account:1/user:probe"
	type row struct {
		text  string
		basis string
		ageD  int
		cat   string
	}
	rows := []row{
		{"她特意给用户留了饭", memoryAssistantOnlyBasis, 4, "note"},
		{"用户今天休息", "explicit", 4, "note"},
		{"用户昨天脚崴了", "explicit", 1, "note"},
		{"她特意给用户留了温水", memoryAssistantOnlyBasis, 4, "profile"},
	}
	ids := make(map[int]int64)
	for i, r := range rows {
		entry, _, err := s.UpsertAuto(userID, MemoryLearnedFact{
			Text: r.text, Category: r.cat, Layer: "event",
			Basis: r.basis, Confidence: 0.8, Occurrences: 1,
		})
		if err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
		if entry.Basis != r.basis {
			t.Fatalf("basis mutated on save %d: got=%q want=%q", i, entry.Basis, r.basis)
		}
		ids[i] = entry.ID
	}
	for i, r := range rows {
		stamp := time.Now().AddDate(0, 0, -r.ageD).Unix()
		if _, err := s.db.SQL().Exec("UPDATE memory_entries SET created_at=? WHERE id=?", stamp, ids[i]); err != nil {
			t.Fatalf("age %d: %v", i, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewMemoryStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()

	records, err := reloaded.db.ListMemoryEntries()
	if err != nil {
		t.Fatal(err)
	}
	dbBasis := map[string]string{}
	for _, record := range records {
		dbBasis[record.Entry.Text] = record.Entry.Basis
	}
	if dbBasis["她特意给用户留了饭"] != memoryAssistantOnlyBasis {
		t.Fatalf("assistant_only basis did not survive DB round-trip: %q", dbBasis["她特意给用户留了饭"])
	}

	list := reloaded.List(userID)
	seen := map[string]bool{}
	for _, entry := range list {
		seen[entry.Text] = true
	}
	if seen["她特意给用户留了饭"] || seen["她特意给用户留了温水"] {
		t.Fatal("4-day assistant_only must not appear in List")
	}
	if !seen["用户今天休息"] || !seen["用户昨天脚崴了"] {
		t.Fatalf("explicit memories must stay visible: %#v", list)
	}
	if text := formatMemoryList(list, 1); strings.Contains(text, "留了饭") || strings.Contains(text, "留了温水") {
		t.Fatalf("/记忆 must hide expired assistant_only: %s", text)
	}
	if text := formatMemoryForExtraction(list); strings.Contains(text, "留了饭") || strings.Contains(text, "留了温水") {
		t.Fatalf("reflection existing must hide expired assistant_only: %s", text)
	}
}

func TestExpiredAssistantOnlyEvictedBeforeExplicit(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	now := time.Now().UTC()
	entries := make([]MemoryEntry, 0, memoryAutoMaxPerUser)
	for i := 0; i < memoryAutoMaxPerUser-1; i++ {
		entries = append(entries, MemoryEntry{
			ID: int64(i + 1), Text: fmt.Sprintf("过期假叙事%d", i), Source: memorySourceAuto,
			Category: memoryCategoryNote, Layer: "event", Basis: memoryAssistantOnlyBasis,
			Confidence: 0.6, CreatedAt: now.Add(-4 * 24 * time.Hour),
		})
	}
	explicit := MemoryEntry{
		ID: 900, Text: "用户长期事实", Source: memorySourceAuto,
		Category: memoryCategoryNote, Layer: "event", Basis: "explicit",
		Confidence: 0.6, CreatedAt: now.Add(-30 * 24 * time.Hour),
	}
	store.mu.Lock()
	store.data.Users[scopedU1] = append(entries, explicit)
	store.mu.Unlock()

	entry, isNew, err := store.UpsertAuto(scopedU1, MemoryLearnedFact{
		Text: "用户的新事实", Category: "note", Layer: "event", Basis: "explicit",
	})
	if err != nil || !isNew {
		t.Fatalf("new fact blocked by expired assistant_only: entry=%#v isNew=%v err=%v", entry, isNew, err)
	}
	list := store.List(scopedU1)
	seen := map[string]bool{}
	for _, e := range list {
		seen[e.Text] = true
	}
	if !seen["用户长期事实"] || !seen["用户的新事实"] {
		t.Fatalf("explicit or new memory missing after eviction: %#v", list)
	}
	for _, e := range store.data.Users[scopedU1] {
		if e.ID == 1 {
			t.Fatal("expired assistant_only was not the eviction victim")
		}
	}
	if len(store.data.Users[scopedU1]) != memoryAutoMaxPerUser {
		t.Fatalf("entry count changed unexpectedly: %d", len(store.data.Users[scopedU1]))
	}
}

func TestAssistantOnlyBasisRoundTripAndDedupe(t *testing.T) {
	store := openTestMemoryStore(t, filepath.Join(t.TempDir(), "memory.db"))
	entry, isNew, err := store.UpsertAuto(scopedU1, MemoryLearnedFact{
		Text: "助手给用户留了饭团", Category: "note", Layer: "event", Basis: memoryAssistantOnlyBasis,
	})
	if err != nil || !isNew {
		t.Fatalf("save assistant_only: entry=%#v isNew=%v err=%v", entry, isNew, err)
	}
	if entry.Basis != memoryAssistantOnlyBasis {
		t.Fatalf("basis mutated on save: %q", entry.Basis)
	}
	records, err := store.db.ListMemoryEntries()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, record := range records {
		if record.Entry.ID == entry.ID {
			found = true
			if record.Entry.Basis != memoryAssistantOnlyBasis {
				t.Fatalf("basis mutated on read: %q", record.Entry.Basis)
			}
		}
	}
	if !found {
		t.Fatal("assistant_only entry not persisted")
	}

	store.mu.Lock()
	for i := range store.data.Users[scopedU1] {
		if store.data.Users[scopedU1][i].ID == entry.ID {
			store.data.Users[scopedU1][i].CreatedAt = time.Now().UTC().Add(-4 * 24 * time.Hour)
		}
	}
	store.mu.Unlock()

	again, isNew, err := store.UpsertAuto(scopedU1, MemoryLearnedFact{
		Text: "助手给用户留了饭团", Category: "note", Layer: "event", Basis: memoryAssistantOnlyBasis,
	})
	if err != nil || !isNew {
		t.Fatalf("expired assistant_only must not dedupe into invisible row: entry=%#v isNew=%v err=%v", again, isNew, err)
	}
	if again.ID == entry.ID {
		t.Fatal("expired assistant_only row was reused by dedupe")
	}

	replaced, isNew, err := store.UpsertAuto(scopedU1, MemoryLearnedFact{
		Text: "助手又给用户留了饭团", Category: "note", Layer: "event", Basis: memoryAssistantOnlyBasis,
		ReplacesID: entry.ID,
	})
	if err != nil || !isNew {
		t.Fatalf("expired assistant_only must not accept replaces_id: entry=%#v isNew=%v err=%v", replaced, isNew, err)
	}
	if replaced.ID == entry.ID {
		t.Fatal("expired assistant_only row was updated by replaces_id")
	}
}
