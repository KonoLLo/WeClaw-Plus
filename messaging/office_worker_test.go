package messaging

import (
	"runtime"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
)

func TestOfficeWorkerDefaultsAndFDStripping(t *testing.T) {
	editor, err := NewOfficeEditor(config.OfficeConfig{Enabled: true}, nil)
	if err != nil || editor == nil {
		t.Fatalf("editor: %v", err)
	}
	if got, want := editor.workerMode(), runtime.GOOS != "windows"; got != want {
		t.Fatalf("default worker mode = %v, want %v", got, want)
	}
	clone := editor.ForRoots([]string{t.TempDir()})
	if clone.workerHost != editor.workerHost {
		t.Fatal("account clones must share one resident worker")
	}

	off := false
	disabled, err := NewOfficeEditor(config.OfficeConfig{Enabled: true, Worker: &off}, nil)
	if err != nil || disabled.workerMode() {
		t.Fatalf("explicit worker=false must disable the worker: %v", err)
	}

	clean := withoutOfficeFDs(map[string]any{
		"action": "apply", "path": "/tmp/a.docx", "input_fd": 3, "output_fd": 4,
	})
	if _, ok := clean["input_fd"]; ok {
		t.Fatal("input_fd leaked into the worker request")
	}
	if _, ok := clean["output_fd"]; ok {
		t.Fatal("output_fd leaked into the worker request")
	}
	if clean["action"] != "apply" || clean["path"] != "/tmp/a.docx" {
		t.Fatalf("unexpected cleaned request: %#v", clean)
	}
}

func TestOfficeWorkerBackoffCapsAtSixteenMinutes(t *testing.T) {
	want := []time.Duration{
		time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 16 * time.Minute, 16 * time.Minute,
	}
	for i, expected := range want {
		if got := officeWorkerBackoff(i + 1); got != expected {
			t.Fatalf("failures=%d backoff=%s want %s", i+1, got, expected)
		}
	}
	if got := officeWorkerBackoff(0); got != officeWorkerRetryInterval {
		t.Fatalf("zero failures = %s", got)
	}
}
