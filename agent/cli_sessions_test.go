package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestCLISessionsLegacyFormatCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	writeCLISessionTestJSON(t, path, map[string]string{"legacy": "legacy-session"})

	a := newCLISessionTestAgent(t, "claude", path)
	if got := a.sessions["legacy"]; got != "legacy-session" {
		t.Fatalf("legacy session not loaded: got %q", got)
	}

	a.sessions["new"] = "new-session"
	before := time.Now().Unix()
	saveCLISessionTestAgent(a)
	after := time.Now().Unix()

	all := readCLISessionTestSessions(t, path)
	want := map[string]string{"legacy": "legacy-session", "new": "new-session"}
	if len(all) != 1 || !reflect.DeepEqual(all["claude"], want) {
		t.Fatalf("legacy mappings not migrated: got %#v, want claude=%#v", all, want)
	}
	activity := readCLISessionTestActivity(t, sessionsActivityFilePath(path))
	for conversationID := range want {
		lastActive := activity["claude"][conversationID]
		if lastActive < before || lastActive > after {
			t.Fatalf("activity for %q = %d, want within [%d, %d]", conversationID, lastActive, before, after)
		}
	}
	assertCLISessionTestFileMode(t, path)
	assertCLISessionTestFileMode(t, sessionsActivityFilePath(path))
}

func TestCLISessionSaveRefreshesStaleActivity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	writeCLISessionTestJSON(t, path, cliSessionMap{"claude": {"conversation": "session"}})
	writeCLISessionTestJSON(t, sessionsActivityFilePath(path), cliSessionActivity{
		"claude": {"conversation": time.Now().Unix() - int64((91*24*time.Hour)/time.Second)},
	})
	a := &CLIAgent{
		name:         "claude",
		sessionsPath: path,
		sessions:     map[string]string{"conversation": "session"},
	}

	before := time.Now().Unix()
	saveCLISessionTestAgent(a)
	after := time.Now().Unix()

	all := readCLISessionTestSessions(t, path)
	if got := all["claude"]["conversation"]; got != "session" {
		t.Fatalf("successfully saved session was expired: %q", got)
	}
	lastActive := readCLISessionTestActivity(t, sessionsActivityFilePath(path))["claude"]["conversation"]
	if lastActive < before || lastActive > after {
		t.Fatalf("refreshed activity = %d, want within [%d, %d]", lastActive, before, after)
	}
}

func TestCLISessionsExpireAfter90Days(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	now := time.Now().Unix()
	writeCLISessionTestJSON(t, path, cliSessionMap{
		"claude": {
			"stale":     "stale-session",
			"recent":    "recent-session",
			"no-record": "new-session",
		},
		"codex": {"stale-other-agent": "other-session"},
	})
	writeCLISessionTestJSON(t, sessionsActivityFilePath(path), cliSessionActivity{
		"claude": {
			"stale":  now - int64((91*24*time.Hour)/time.Second),
			"recent": now - int64(time.Hour/time.Second),
		},
		"codex": {
			"stale-other-agent": now - int64((91*24*time.Hour)/time.Second),
		},
		"gone": {"orphan": now - int64((91*24*time.Hour)/time.Second)},
	})

	a := newCLISessionTestAgent(t, "claude", path)
	wantSessions := map[string]string{"recent": "recent-session", "no-record": "new-session"}
	if !reflect.DeepEqual(a.sessions, wantSessions) {
		t.Fatalf("loaded sessions = %#v, want %#v", a.sessions, wantSessions)
	}

	all := readCLISessionTestSessions(t, path)
	if !reflect.DeepEqual(all["claude"], wantSessions) {
		t.Fatalf("persisted claude sessions = %#v, want %#v", all["claude"], wantSessions)
	}
	if _, ok := all["codex"]; ok {
		t.Fatalf("stale codex session was not removed: %#v", all["codex"])
	}
	activity := readCLISessionTestActivity(t, sessionsActivityFilePath(path))
	wantActivity := map[string]int64{"recent": now - int64(time.Hour/time.Second)}
	if !reflect.DeepEqual(activity["claude"], wantActivity) {
		t.Fatalf("persisted activity = %#v, want %#v", activity["claude"], wantActivity)
	}
	if _, ok := activity["codex"]; ok {
		t.Fatalf("stale codex activity was not removed: %#v", activity["codex"])
	}
	if _, ok := activity["gone"]; ok {
		t.Fatalf("stale orphan activity was not removed: %#v", activity["gone"])
	}
}

func TestCLISessionsConcurrentAgentsPreserveEachOther(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	const agentCount = 12
	agents := make([]*CLIAgent, 0, agentCount)
	for i := 0; i < agentCount; i++ {
		agents = append(agents, &CLIAgent{
			name:         fmt.Sprintf("agent-%d", i),
			sessionsPath: path,
			sessions:     map[string]string{"conversation": fmt.Sprintf("session-%d", i)},
		})
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	before := time.Now().Unix()
	for _, a := range agents {
		wg.Add(1)
		go func(a *CLIAgent) {
			defer wg.Done()
			<-start
			saveCLISessionTestAgent(a)
		}(a)
	}
	close(start)
	wg.Wait()
	after := time.Now().Unix()

	all := readCLISessionTestSessions(t, path)
	activity := readCLISessionTestActivity(t, sessionsActivityFilePath(path))
	if len(all) != agentCount || len(activity) != agentCount {
		t.Fatalf("lost agent data: sessions=%d activity=%d, want %d", len(all), len(activity), agentCount)
	}
	for i, a := range agents {
		wantSession := fmt.Sprintf("session-%d", i)
		if got := all[a.name]["conversation"]; got != wantSession {
			t.Errorf("sessions[%q] = %q, want %q", a.name, got, wantSession)
		}
		lastActive := activity[a.name]["conversation"]
		if lastActive < before || lastActive > after {
			t.Errorf("activity[%q] = %d, want within [%d, %d]", a.name, lastActive, before, after)
		}
	}
}

func TestCLISessionResetRemovesActivity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := &CLIAgent{
		name:         "claude",
		sessionsPath: path,
		sessions:     map[string]string{"reset": "session-reset", "keep": "session-keep"},
	}
	b := &CLIAgent{
		name:         "codex",
		sessionsPath: path,
		sessions:     map[string]string{"other": "session-other"},
	}
	saveCLISessionTestAgent(a)
	saveCLISessionTestAgent(b)

	if _, err := a.ResetSession(context.Background(), "reset"); err != nil {
		t.Fatalf("ResetSession: %v", err)
	}
	all := readCLISessionTestSessions(t, path)
	if _, ok := all["claude"]["reset"]; ok {
		t.Fatalf("reset session still persisted: %#v", all["claude"])
	}
	if got := all["claude"]["keep"]; got != "session-keep" {
		t.Fatalf("remaining session = %q, want session-keep", got)
	}
	if got := all["codex"]["other"]; got != "session-other" {
		t.Fatalf("other agent's session = %q, want session-other", got)
	}
	activity := readCLISessionTestActivity(t, sessionsActivityFilePath(path))
	if _, ok := activity["claude"]["reset"]; ok {
		t.Fatalf("reset activity still persisted: %#v", activity["claude"])
	}
	if _, ok := activity["claude"]["keep"]; !ok {
		t.Fatalf("remaining activity missing: %#v", activity["claude"])
	}
	if _, ok := activity["codex"]["other"]; !ok {
		t.Fatalf("other agent's activity missing: %#v", activity["codex"])
	}

	if _, err := a.ResetSession(context.Background(), "keep"); err != nil {
		t.Fatalf("ResetSession last conversation: %v", err)
	}
	all = readCLISessionTestSessions(t, path)
	activity = readCLISessionTestActivity(t, sessionsActivityFilePath(path))
	if _, ok := all["claude"]; ok {
		t.Fatalf("empty agent sessions still persisted: %#v", all["claude"])
	}
	if _, ok := activity["claude"]; ok {
		t.Fatalf("empty agent activity still persisted: %#v", activity["claude"])
	}
	if got := all["codex"]["other"]; got != "session-other" {
		t.Fatalf("other agent's session changed after final reset: %q", got)
	}
}

func TestCLISessionsCorruptFilesAreNotOverwritten(t *testing.T) {
	tests := []struct {
		name        string
		corruptPath func(string) string
	}{
		{
			name: "sessions",
			corruptPath: func(path string) string {
				return path
			},
		},
		{
			name: "activity",
			corruptPath: func(path string) string {
				return sessionsActivityFilePath(path)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sessions.json")
			activityPath := sessionsActivityFilePath(path)
			writeCLISessionTestJSON(t, path, cliSessionMap{"claude": {"old": "old-session"}})
			writeCLISessionTestJSON(t, activityPath, cliSessionActivity{
				"claude": {"old": time.Now().Unix() - int64((91*24*time.Hour)/time.Second)},
			})
			corruptPath := tt.corruptPath(path)
			if err := os.WriteFile(corruptPath, []byte(`{"broken":`), 0o600); err != nil {
				t.Fatalf("write corrupt file: %v", err)
			}
			corruptData, err := os.ReadFile(corruptPath)
			if err != nil {
				t.Fatalf("read corrupt file: %v", err)
			}

			a := &CLIAgent{name: "claude", sessionsPath: path, sessions: make(map[string]string)}
			a.loadSessions()
			a.sessions["new"] = "new-session"
			saveCLISessionTestAgent(a)

			got, err := os.ReadFile(corruptPath)
			if err != nil {
				t.Fatalf("read corrupt file after save: %v", err)
			}
			if string(got) != string(corruptData) {
				t.Fatalf("corrupt file was overwritten: got %q, want %q", got, corruptData)
			}
			if tt.name == "activity" {
				sessionsData, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read sessions file: %v", err)
				}
				var all cliSessionMap
				if err := json.Unmarshal(sessionsData, &all); err != nil {
					t.Fatalf("sessions file damaged: %v", err)
				}
				if !reflect.DeepEqual(all["claude"], map[string]string{"old": "old-session"}) {
					t.Fatalf("sessions file changed despite corrupt activity: %#v", all["claude"])
				}
			}
		})
	}
}

func newCLISessionTestAgent(t *testing.T, name, path string) *CLIAgent {
	t.Helper()
	a := &CLIAgent{name: name, sessionsPath: path, sessions: make(map[string]string)}
	a.loadSessions()
	return a
}

func saveCLISessionTestAgent(a *CLIAgent) {
	a.mu.Lock()
	a.saveSessions()
	a.mu.Unlock()
}

func writeCLISessionTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create test directory: %v", err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal test JSON: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write test JSON: %v", err)
	}
}

func readCLISessionTestSessions(t *testing.T, path string) cliSessionMap {
	t.Helper()
	var all cliSessionMap
	readCLISessionTestJSON(t, path, &all)
	return all
}

func readCLISessionTestActivity(t *testing.T, path string) cliSessionActivity {
	t.Helper()
	var activity cliSessionActivity
	readCLISessionTestJSON(t, path, &activity)
	return activity
}

func readCLISessionTestJSON(t *testing.T, path string, target any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func assertCLISessionTestFileMode(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode for %s = %04o, want 0600", path, got)
	}
}
