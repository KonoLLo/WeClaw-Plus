package agent

import "testing"

func TestRemovedShellFilesIgnoresRegenerableDirs(t *testing.T) {
	before := map[string]shellFileState{
		"/w/main.go":             {Size: 10},
		"/w/README.md":           {Size: 5},
		"/w/node_modules/a.js":   {Size: 100},
		"/w/dist/app.js":         {Size: 50},
		"/w/target/debug/app":    {Size: 80},
		"/w/__pycache__/mod.pyc": {Size: 20},
		"/w/src/keep.go":         {Size: 7},
	}
	after := map[string]shellFileState{
		"/w/src/keep.go": {Size: 7},
	}
	summary := removedShellFiles(before, after)
	if summary.Count != 2 {
		t.Fatalf("removed count = %d, want 2 (main.go + README.md): %+v", summary.Count, summary)
	}
	if summary.Bytes != 15 {
		t.Fatalf("removed bytes = %d, want 15", summary.Bytes)
	}
	if len(summary.Sample) != 2 {
		t.Fatalf("sample = %v", summary.Sample)
	}
}

func TestRemovedShellFilesHandlesNilSnapshot(t *testing.T) {
	if summary := removedShellFiles(nil, map[string]shellFileState{}); summary.Count != 0 {
		t.Fatalf("nil before snapshot should report nothing, got %+v", summary)
	}
}
