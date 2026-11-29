package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestUsageSummaryAggregatesPerUserAndModel(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	events := []UsageEvent{
		{UserID: scopedU1, Agent: "http", Model: "m1", Kind: "chat", InputTokens: 100, OutputTokens: 20, Success: true, CreatedAt: now.Add(-time.Hour)},
		{UserID: scopedU1, Agent: "http", Model: "m1", Kind: "chat", InputTokens: 200, OutputTokens: 40, ToolCalls: 2, ToolFailures: 1, Success: true, CreatedAt: now.Add(-2 * time.Hour)},
		{UserID: scopedU1, Agent: "vibe", Model: "m2", Kind: "vibe", InputTokens: 50, OutputTokens: 10, Success: false, CreatedAt: now.Add(-3 * time.Hour)},
		{UserID: scopedU2, Agent: "http", Model: "m1", Kind: "chat", InputTokens: 999, OutputTokens: 999, Success: true, CreatedAt: now},
		{UserID: scopedU1, Agent: "http", Model: "m1", Kind: "chat", InputTokens: 7, OutputTokens: 7, Success: true, CreatedAt: now.Add(-40 * 24 * time.Hour)},
	}
	for _, event := range events {
		if err := db.RecordUsage(event); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := db.UsageSummarySince(scopedU1, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if summary.Requests != 3 || summary.Failures != 1 {
		t.Fatalf("requests=%d failures=%d", summary.Requests, summary.Failures)
	}
	if summary.InputTokens != 350 || summary.OutputTokens != 70 {
		t.Fatalf("input=%d output=%d", summary.InputTokens, summary.OutputTokens)
	}
	if summary.ToolCalls != 2 || summary.ToolFailures != 1 {
		t.Fatalf("toolCalls=%d toolFailures=%d", summary.ToolCalls, summary.ToolFailures)
	}
	if len(summary.Models) != 2 || summary.Models[0].Model != "m1" || summary.Models[0].Requests != 2 {
		t.Fatalf("models=%#v", summary.Models)
	}
}

func TestCleanupUsageDropsOldEvents(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	for _, event := range []UsageEvent{
		{UserID: scopedU1, Model: "m1", Kind: "chat", CreatedAt: now.Add(-40 * 24 * time.Hour)},
		{UserID: scopedU1, Model: "m1", Kind: "chat", CreatedAt: now},
	} {
		if err := db.RecordUsage(event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CleanupUsage(30 * 24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	summary, err := db.UsageSummarySince(scopedU1, now.Add(-365*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if summary.Requests != 1 {
		t.Fatalf("requests=%d, want 1", summary.Requests)
	}
}
