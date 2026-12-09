package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type evidenceRepoHandler struct{ testCommands []string }

func (f *evidenceRepoHandler) WorkspaceImport(context.Context, string, string) (string, error) {
	return "", nil
}
func (f *evidenceRepoHandler) RepoTree(context.Context, string, int) (string, error) { return "", nil }
func (f *evidenceRepoHandler) RepoSearch(context.Context, string, string, int) (string, error) {
	return "", nil
}
func (f *evidenceRepoHandler) RepoRead(context.Context, string, int, int) (string, error) {
	return "", nil
}
func (f *evidenceRepoHandler) FileWrite(context.Context, string, string) (string, error) {
	return "written", nil
}
func (f *evidenceRepoHandler) TestRun(_ context.Context, command string) (string, error) {
	f.testCommands = append(f.testCommands, command)
	return "Ran 4 tests in 0.003s\nOK", nil
}

func testRunCallJSON(command string) string {
	args, _ := json.Marshal(map[string]string{"command": command})
	quoted, _ := json.Marshal(string(args))
	return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"t1","type":"function","function":{"name":"test_run","arguments":` + string(quoted) + `}}]},"finish_reason":"tool_calls"}]}`
}

func contentReplyJSON(text string) string {
	encoded, _ := json.Marshal(text)
	return `{"choices":[{"message":{"content":` + string(encoded) + `},"finish_reason":"stop"}]}`
}

// A restated success from an earlier round used to fail the whole project.
func TestVibeSessionGivesOneCorrectiveRoundBeforeFailing(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	calls := 0
	var sawCorrection bool
	repo := &evidenceRepoHandler{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		switch calls {
		case 1:
			_, _ = w.Write([]byte(contentReplyJSON("单元测试全部通过")))
		case 2:
			var request struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			for _, message := range request.Messages {
				if strings.Contains(message.Content, "请现在实际调用工具完成这一步") {
					sawCorrection = true
				}
			}
			_, _ = w.Write([]byte(testRunCallJSON("python3 -m unittest discover")))
		default:
			_, _ = w.Write([]byte(contentReplyJSON("单元测试全部通过")))
		}
	}))
	defer server.Close()

	primary := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test"})
	session, err := primary.NewVibeSession(t.TempDir(), "", VibeSessionOptions{Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := session.Chat(context.Background(), "写测试并运行")
	if err != nil {
		t.Fatalf("corrective round should recover the step: %v", err)
	}
	if !sawCorrection {
		t.Fatal("model never received the corrective instruction")
	}
	if reply != "单元测试全部通过" || calls != 3 {
		t.Fatalf("reply=%q calls=%d", reply, calls)
	}
	if len(repo.testCommands) != 1 || repo.testCommands[0] != "python3 -m unittest discover" {
		t.Fatalf("test_run commands = %v", repo.testCommands)
	}
}

func TestVibeSessionStillUnverifiedAfterCorrectiveRound(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(contentReplyJSON("单元测试全部通过")))
	}))
	defer server.Close()

	primary := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test"})
	session, err := primary.NewVibeSession(t.TempDir(), "", VibeSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = session.Chat(context.Background(), "写测试并运行")
	if !errors.Is(err, ErrNoToolCall) {
		t.Fatalf("err=%v, want ErrNoToolCall sentinel", err)
	}
	if !strings.Contains(err.Error(), "已自动提醒一次仍未执行") {
		t.Fatalf("err should record the retry, got %q", err.Error())
	}
	if calls != 2 {
		t.Fatalf("expected exactly one corrective round, calls=%d", calls)
	}
}

func TestMergeToolReportsKeepsFirstRoundEvidence(t *testing.T) {
	primary := ToolExecutionReport{
		Requested: 1, Failed: 1,
		ByTool: map[string]ToolStats{"server_shell": {Requested: 1, Failed: 1, Commands: []string{"python3 todo.py"}}},
	}
	extra := ToolExecutionReport{
		Requested: 1, Executed: 1,
		ByTool: map[string]ToolStats{"test_run": {Requested: 1, Executed: 1, Commands: []string{"python3 -m unittest discover"}}},
	}
	merged := mergeToolReports(primary, extra)
	if merged.Requested != 2 || merged.Executed != 1 || merged.Failed != 1 {
		t.Fatalf("merged counters: %+v", merged)
	}
	if got := merged.ForTool("server_shell").Commands; len(got) != 1 || got[0] != "python3 todo.py" {
		t.Fatalf("shell commands lost: %v", got)
	}
	if !containsTestCommand(merged.ForTool("test_run").Commands) {
		t.Fatal("test evidence from the second round missing")
	}
	if _, valid := ValidateTestReply("单元测试全部通过", merged); !valid {
		t.Fatal("merged report should validate a test claim")
	}
}
