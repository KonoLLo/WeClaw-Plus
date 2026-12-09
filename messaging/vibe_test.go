package messaging

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/storage"
)

func TestVibeElevationFailsClosedWithoutCurrentPrivilege(t *testing.T) {
	m := &VibeManager{cfg: config.VibeConfig{AllowElevation: true}}
	m.SetPrivilegedResolver(func(string) bool { return false })
	task := &vibeTask{meta: vibeProjectMeta{UserID: "account:1/user:owner"}}
	if _, err := m.requestElevation(context.Background(), task, "id", "test"); err == nil {
		t.Fatal("unprivileged elevation request was accepted")
	}
}

type vibeFakeSearcher struct{}

func (vibeFakeSearcher) Name() string { return "fake" }
func (vibeFakeSearcher) Search(context.Context, string) (string, []agent.SearchResult, error) {
	return "answer", []agent.SearchResult{{Title: "doc", URL: "https://example.com", Content: "content"}}, nil
}

func TestVibeRecoveryMarksInterruptedProject(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "project")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := vibeProjectMeta{ID: "p1", UserID: scopedU1, Status: "executing", UpdatedAt: time.Now()}
	data, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "project.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &VibeManager{cfg: config.VibeConfig{Root: root}, tasks: make(map[string]*vibeTask)}
	manager.recoverInterruptedProjects()
	data, err := os.ReadFile(filepath.Join(dir, "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got vibeProjectMeta
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "interrupted" {
		t.Fatalf("status=%q, want interrupted", got.Status)
	}
}

func TestVibeSearchBudget(t *testing.T) {
	manager := &VibeManager{cfg: config.VibeConfig{WebSearch: "model", MaxSearchCalls: 1}, search: vibeFakeSearcher{}}
	task := &vibeTask{}
	got, err := manager.searchVibe(context.Background(), task, "query")
	if err != nil || !strings.Contains(got, "https://example.com") {
		t.Fatalf("search result=%q err=%v", got, err)
	}
	if _, err := manager.searchVibe(context.Background(), task, "query"); err == nil {
		t.Fatal("search budget was not enforced")
	}
}

func TestVibeQuotaGateRejectsProjectBeforeCreatingFiles(t *testing.T) {
	root := t.TempDir()
	bodies := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies <- string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	defer server.Close()
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: server.URL})
	manager := &VibeManager{cfg: config.VibeConfig{Root: root}, tasks: make(map[string]*vibeTask)}
	calls := 0
	manager.SetQuotaChecker(func(userID string, bytes int64) error {
		calls++
		if userID != scopedU1 || bytes != 0 {
			t.Fatalf("quota check userID=%q bytes=%d", userID, bytes)
		}
		return errors.New("账号配额不足")
	})
	manager.startProject(context.Background(), client, ilink.WeixinMessage{FromUserID: "u1", ContextToken: "ctx"}, "创建项目", "client", 1, &fakeAgent{})
	if calls != 1 {
		t.Fatalf("quota calls=%d, want 1", calls)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected project created files: entries=%v err=%v", entries, err)
	}
	if len(manager.tasks) != 0 {
		t.Fatal("rejected project registered a task")
	}
	select {
	case body := <-bodies:
		if !strings.Contains(body, quotaExceededMessage) {
			t.Fatalf("quota failure was not shown to user: %s", body)
		}
	default:
		t.Fatal("quota failure did not send a user reply")
	}
}

type vibePlanAgent struct {
	*fakeAgent
	reply string
}

func (a *vibePlanAgent) ChatClean(context.Context, string) (string, error) {
	return a.reply, nil
}

func TestVibeVerifyCommandAvailability(t *testing.T) {
	if vibeVerifyCommandAvailable("weclaw-command-that-does-not-exist") {
		t.Fatal("missing command should be unavailable")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !vibeVerifyCommandAvailable(executable) {
		t.Fatalf("current test executable should be available: %s", executable)
	}
}

func TestVibeEnsureVerifyCommandsUpdatesExistingPlan(t *testing.T) {
	root := t.TempDir()
	task := &vibeTask{meta: vibeProjectMeta{
		ID:      "p1",
		WorkDir: root,
		Plan:    VibePlan{Summary: "demo", Steps: []string{"step"}, Verify: []string{"weclaw-command-that-does-not-exist"}},
	}}
	manager := &VibeManager{}
	planner := &vibePlanAgent{
		fakeAgent: &fakeAgent{},
		reply:     `["git diff --check"]`,
	}
	if err := manager.ensureVibeVerifyCommands(context.Background(), task, planner); err != nil {
		t.Fatal(err)
	}
	if got := task.meta.Plan.Verify; len(got) != 1 || got[0] != "git diff --check" {
		t.Fatalf("verify commands=%v, want git diff --check", got)
	}
}

func TestVibeEnsureVerifyCommandsFallsBackToUnittest(t *testing.T) {
	if vibeVerifyCommandAvailable("pytest") || vibeVerifyCommandAvailable("python3 -m pytest") {
		t.Skip("pytest is available in this environment")
	}
	if !vibeVerifyCommandAvailable("python3 -m unittest discover") {
		t.Skip("python3 unittest is unavailable in this environment")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "test_sample.py"), []byte("def test_ok():\n    assert True\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := &vibeTask{meta: vibeProjectMeta{
		ID:      "p1",
		WorkDir: root,
		Plan:    VibePlan{Summary: "demo", Steps: []string{"step"}, Verify: []string{"pytest"}},
	}}
	manager := &VibeManager{}
	if err := manager.ensureVibeVerifyCommands(context.Background(), task, nil); err != nil {
		t.Fatal(err)
	}
	if got := task.meta.Plan.Verify; len(got) != 1 || got[0] != "python3 -m unittest discover" {
		t.Fatalf("verify commands=%v, want python3 -m unittest discover", got)
	}
}

func TestVibeInitDevlogCreatesProjectContext(t *testing.T) {
	root := t.TempDir()
	task := &vibeTask{meta: vibeProjectMeta{
		ID:          "p1",
		Name:        "demo",
		Requirement: "创建一个待办工具",
		WorkDir:     root,
		CreatedAt:   time.Now(),
	}}
	manager := &VibeManager{}
	if err := manager.initDevlog(task); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "DEVLOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"# demo · DEVLOG", "项目 ID：p1", "## 原始需求", "创建一个待办工具", "## 执行记录", "项目创建"} {
		if !strings.Contains(text, want) {
			t.Fatalf("DEVLOG missing %q:\n%s", want, text)
		}
	}
}

func TestVibeProjectShellUsesScopedQuotaUser(t *testing.T) {
	manager := &VibeManager{}
	calls := 0
	manager.SetQuotaChecker(func(userID string, bytes int64) error {
		calls++
		if userID != scopedU1 || bytes != 0 {
			t.Fatalf("quota check userID=%q bytes=%d", userID, bytes)
		}
		return nil
	})
	if err := manager.newShell(scopedU1, t.TempDir()).QuotaChecker(scopedU1); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("quota calls=%d, want 1", calls)
	}
}

type vibeQuotaSession struct {
	chats int
}

func (s *vibeQuotaSession) Chat(context.Context, string) (string, error) {
	s.chats++
	return "done", nil
}

type vibeQuotaAgent struct {
	*fakeAgent
	session *vibeQuotaSession
}

func (a *vibeQuotaAgent) NewVibeSession(string, string, ...agent.VibeSessionOptions) (agent.VibeChatter, error) {
	return a.session, nil
}

func TestVibeQuotaGateRejectsBeforeEachStep(t *testing.T) {
	session := &vibeQuotaSession{}
	manager := &VibeManager{cfg: config.VibeConfig{TimeoutMinutes: 1}, tasks: make(map[string]*vibeTask)}
	calls := 0
	manager.SetQuotaChecker(func(userID string, bytes int64) error {
		calls++
		if userID != scopedU1 || bytes != 0 {
			t.Fatalf("quota check userID=%q bytes=%d", userID, bytes)
		}
		if calls == 2 {
			return errors.New("数据盘预留空间不足")
		}
		return nil
	})
	task := &vibeTask{meta: vibeProjectMeta{
		ID: "p1", UserID: scopedU1, Status: "executing", WorkDir: t.TempDir(),
		Plan: VibePlan{Steps: []string{"第一步"}},
	}}
	manager.tasks[scopedU1] = task
	manager.runTask(context.Background(), scopedU1, task, &vibeQuotaAgent{fakeAgent: &fakeAgent{}, session: session}, 0)
	if calls != 2 || session.chats != 0 {
		t.Fatalf("quota calls=%d session chats=%d", calls, session.chats)
	}
	if task.meta.Status != "failed" || !strings.Contains(task.meta.LastError, quotaExceededMessage) {
		t.Fatalf("task was not explicitly failed: %#v", task.meta)
	}
}

type vibeNarrateSession struct {
	chats   int
	errs    []error
	remarks []string
}

func (s *vibeNarrateSession) Chat(_ context.Context, prompt string) (string, error) {
	s.remarks = append(s.remarks, prompt)
	err := s.errs[s.chats]
	s.chats++
	return "", err
}

type vibeNarrateAgent struct {
	*fakeAgent
	session *vibeNarrateSession
}

func (a *vibeNarrateAgent) NewVibeSession(string, string, ...agent.VibeSessionOptions) (agent.VibeChatter, error) {
	return a.session, nil
}

// A narrated-but-unverified step must not stall the project when the system can
// obtain the evidence itself.
func TestVibeRunsVerificationItselfWhenModelOnlyNarrates(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	workDir := t.TempDir()
	if out, err := exec.Command("git", "-C", workDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(workDir, "todo.py"), []byte("print('ok')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &vibeNarrateSession{errs: []error{
		fmt.Errorf("%w：本轮没有运行任何测试或构建命令", agent.ErrUnverifiedClaim),
		errors.New("boom"),
	}}
	notices := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	defer notices.Close()
	manager := &VibeManager{cfg: config.VibeConfig{TimeoutMinutes: 1}, tasks: make(map[string]*vibeTask)}
	task := &vibeTask{
		client: ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: notices.URL}),
		msg:    ilink.WeixinMessage{FromUserID: "user-1"},
		meta: vibeProjectMeta{
			ID: "p1", UserID: scopedU1, Status: "executing", WorkDir: workDir,
			Plan: VibePlan{Steps: []string{"第一步", "第二步"}, Verify: []string{"git diff --check"}},
		},
	}
	manager.tasks[scopedU1] = task
	manager.runTask(context.Background(), scopedU1, task, &vibeNarrateAgent{fakeAgent: &fakeAgent{}, session: session}, 0)
	if session.chats != 2 {
		t.Fatalf("session chats=%d, want the second step to run after system verification", session.chats)
	}
	devlog, err := os.ReadFile(filepath.Join(workDir, "DEVLOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(devlog), "系统代跑验证") {
		t.Fatalf("DEVLOG missing the system-run verification record:\n%s", devlog)
	}
	if task.meta.Status != "failed" || !strings.Contains(task.meta.LastError, "boom") {
		t.Fatalf("second step should still fail normally: status=%q lastError=%q", task.meta.Status, task.meta.LastError)
	}
}

func TestVibeSkipDirsCoverBuildOutputs(t *testing.T) {
	for _, name := range []string{"target", "dist", "build", "out", "obj", "bin", ".gradle", "node_modules", ".git", "logs"} {
		if !isVibeSkipDir(name) || !skipPackDir(name) {
			t.Fatalf("%s must be skipped for scan and packaging", name)
		}
	}
	if isVibeSkipDir("src") {
		t.Fatal("source directory must not be skipped")
	}
}

func TestVibeSubstantialFilesIgnoresBuildOutput(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "target"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ path, body string }{
		{filepath.Join("target", "app.class"), "x"},
		{"DEVLOG.md", "x"},
		{"project.json", "{}"},
	} {
		if err := os.WriteFile(filepath.Join(root, item.path), []byte(item.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if vibeHasSubstantialFiles(root) {
		t.Fatal("build output must not count as substantial source")
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !vibeHasSubstantialFiles(root) {
		t.Fatal("source file was not counted")
	}
}

func TestVibeSubstantialFilesUsesGitIgnore(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "target"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "target", "app.class"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if vibeHasSubstantialFiles(root) {
		t.Fatal("gitignored build output counted as substantial")
	}
	if err := os.WriteFile(filepath.Join(root, "app.py"), []byte("print(1)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !vibeHasSubstantialFiles(root) {
		t.Fatal("tracked source file was missed")
	}
}

func TestVibePythonTestDirsFindsSubdirectories(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "test_cases"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		filepath.Join("test_cases", "test_case_1.py"): "import unittest\n",
		filepath.Join("test_cases", "helper_test.py"): "import unittest\n",
		"main.py":                                "print('x')\n",
		filepath.Join(".git", "test_ignored.py"): "x\n",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dirs := vibePythonTestDirs(root)
	if len(dirs) != 1 || dirs[0] != "test_cases" {
		t.Fatalf("dirs = %v, want [test_cases]", dirs)
	}
}

func TestRunVibeVerificationFallsBackToTestSubdirectory(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	python := ""
	for _, candidate := range []string{"python3", "python"} {
		path, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		// Windows ships a Store stub named python3 that exits 9009.
		if out, runErr := exec.Command(path, "-c", "print(1)").CombinedOutput(); runErr == nil && strings.Contains(string(out), "1") {
			python = candidate
			break
		}
	}
	if python == "" {
		t.Skip("python not available")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "test_cases"), 0o700); err != nil {
		t.Fatal(err)
	}
	testFile := "import unittest\n\nclass T(unittest.TestCase):\n    def test_ok(self):\n        self.assertTrue(True)\n"
	if err := os.WriteFile(filepath.Join(root, "test_cases", "test_case_1.py"), []byte(testFile), 0o600); err != nil {
		t.Fatal(err)
	}
	shell := agent.NewServerShell(0, 0, "")
	shell.WorkDir = root
	planned := python + " -m unittest discover"
	actual, out, err := runVibeVerification(context.Background(), shell, "u1", planned)
	if err != nil {
		t.Fatalf("fallback should pass: err=%v out=%q", err, out)
	}
	if actual == planned || !strings.Contains(actual, "-s test_cases") {
		t.Fatalf("actual command = %q, want discover -s test_cases", actual)
	}
	if !strings.Contains(out, "Ran 1 test") {
		t.Fatalf("output = %q, want one test executed", out)
	}
}

func TestVibeReportsNonUnittestTestFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "test_cases"), 0o700); err != nil {
		t.Fatal(err)
	}
	bare := "def test_project_initialization():\n    assert 'project' in os.listdir('.')\n"
	if err := os.WriteFile(filepath.Join(root, "test_cases", "test_case_1.py"), []byte(bare), 0o600); err != nil {
		t.Fatal(err)
	}
	if vibePythonTestsUseUnittest(root) {
		t.Fatal("bare test function must not count as unittest test")
	}
	if err := os.WriteFile(filepath.Join(root, "test_cases", "test_case_1.py"), []byte("import unittest\n\nclass T(unittest.TestCase):\n    def test_ok(self):\n        pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !vibePythonTestsUseUnittest(root) {
		t.Fatal("TestCase class should be detected")
	}
}

func TestNormalizeVibeVerifyResultRejectsZeroTests(t *testing.T) {
	if _, err := normalizeVibeVerifyResult("Ran 0 tests in 0.000s\n\nOK", nil); err == nil {
		t.Fatal("zero-test unittest run must not count as verification")
	}
	if _, err := normalizeVibeVerifyResult("Ran 4 tests in 0.003s\n\nOK", nil); err != nil {
		t.Fatalf("real test run was rejected: %v", err)
	}
}

func TestVibeRejectsMetadataOnlyProjectDuringSystemVerification(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	workDir := t.TempDir()
	if out, err := exec.Command("git", "-C", workDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	for _, name := range []string{"DEVLOG.md", "project.json"} {
		if err := os.WriteFile(filepath.Join(workDir, name), []byte("metadata"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if vibeHasSubstantialFiles(workDir) {
		t.Fatal("metadata-only project must not count as substantive output")
	}
	session := &vibeNarrateSession{errs: []error{
		fmt.Errorf("%w：本轮没有运行任何测试或构建命令", agent.ErrUnverifiedClaim),
		errors.New("must not reach step two"),
	}}
	notices := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	defer notices.Close()
	manager := &VibeManager{cfg: config.VibeConfig{TimeoutMinutes: 1}, tasks: make(map[string]*vibeTask)}
	task := &vibeTask{
		client: ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: notices.URL}),
		msg:    ilink.WeixinMessage{FromUserID: "user-1"},
		meta: vibeProjectMeta{
			ID: "p1", UserID: scopedU1, Status: "executing", WorkDir: workDir,
			Plan: VibePlan{Steps: []string{"第一步", "第二步"}, Verify: []string{"git diff --check"}},
		},
	}
	manager.tasks[scopedU1] = task
	manager.runTask(context.Background(), scopedU1, task, &vibeNarrateAgent{fakeAgent: &fakeAgent{}, session: session}, 0)
	if session.chats != 1 {
		t.Fatalf("session chats=%d, metadata-only project must not advance", session.chats)
	}
	if task.meta.Status != "paused" || !strings.Contains(task.meta.LastError, "实际产出文件") {
		t.Fatalf("metadata-only project should pause with a clear reason: status=%q error=%q", task.meta.Status, task.meta.LastError)
	}
	devlog, err := os.ReadFile(filepath.Join(workDir, "DEVLOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(devlog), "系统直接运行验证命令并通过") {
		t.Fatal("metadata-only project must not record a successful system verification")
	}
}

func TestHandlerVibeQuotaInjectionUsesLateStorageManager(t *testing.T) {
	manager := &VibeManager{}
	handler := NewHandler(nil, nil)
	handler.SetVibeManager(manager)
	storageManager := &storage.Manager{
		RootParent: t.TempDir(), HomeParent: t.TempDir(), ReserveBytes: 1,
		QuotaSource: artifactTestQuotaSource{},
	}
	if err := os.MkdirAll(storageManager.AccountRoot(1), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storageManager.AccountRoot(1), "used"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler.SetStorageManager(storageManager)
	defer handler.SetStorageManager(nil)
	if err := manager.checkQuota(scopedU1, 0); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("injected Vibe quota error=%v", err)
	}
}

type vibePlannerFake struct {
	*fakeAgent
	replies []string
	calls   int
}

func (f *vibePlannerFake) ChatClean(_ context.Context, _ string) (string, error) {
	index := f.calls
	f.calls++
	if index >= len(f.replies) {
		index = len(f.replies) - 1
	}
	return f.replies[index], nil
}

func TestParseVibePlan(t *testing.T) {
	plan, err := parseVibePlan("```json\n{\"summary\":\"待办工具\",\"steps\":[\"建模\",\"测试\"],\"verify_commands\":[\"go test ./...\"]}\n```")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Summary != "待办工具" || len(plan.Steps) != 2 || len(plan.Verify) != 1 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
}

func TestParseVibePlanCleansMinorJSONIssues(t *testing.T) {
	reply := "```json\n{\"summary\":\"目标,}\",\"steps\":[\"第一步\",],\"verify_commands\":[],}\n```"
	plan, err := parseVibePlan(reply)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Summary != "目标,}" || len(plan.Steps) != 1 {
		t.Fatalf("unexpected plan: %#v", plan)
	}
}

func TestParseVibePlanRejectsInvalid(t *testing.T) {
	for _, reply := range []string{
		"",
		"没有 JSON",
		`{"summary":"","steps":["步骤"]}`,
		`{"summary":"目标","steps":[]}`,
		`{"summary":"目标","steps":["步骤"],"verify_commands":["rm -rf /"]}`,
	} {
		if _, err := parseVibePlan(reply); err == nil {
			t.Fatalf("invalid plan accepted: %q", reply)
		}
	}
}

func TestPlanTaskRetriesThenSucceeds(t *testing.T) {
	planner := &vibePlannerFake{fakeAgent: &fakeAgent{}, replies: []string{
		"bad",
		"```json\n{\"summary\":\"目标\",\"steps\":[\"第一步\",\"第二步\"],\"verify_commands\":[\"go test ./...\"]}\n```",
	}}
	manager := &VibeManager{}
	task := &vibeTask{meta: vibeProjectMeta{Requirement: "做点东西", Status: "planning", WorkDir: t.TempDir()}}
	manager.planTask(context.Background(), "u1", task, planner)
	if planner.calls != 2 {
		t.Fatalf("planner calls=%d, want 2", planner.calls)
	}
	if task.meta.Status != "awaiting_confirmation" || len(task.meta.Plan.Steps) != 2 {
		t.Fatalf("task meta=%#v", task.meta)
	}
}

type vibeBlockingPlanner struct {
	*fakeAgent
	started      chan struct{}
	release      chan struct{}
	ignoreCancel bool
}

func (f *vibeBlockingPlanner) ChatClean(ctx context.Context, _ string) (string, error) {
	close(f.started)
	if f.ignoreCancel {
		<-f.release
		return `{"summary":"目标","steps":["第一步"],"verify_commands":[]}`, nil
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-f.release:
		return `{"summary":"目标","steps":["第一步"],"verify_commands":[]}`, nil
	}
}

func TestPlanTaskStopCancelsPlanning(t *testing.T) {
	for _, ignoreCancel := range []bool{false, true} {
		t.Run(fmt.Sprintf("ignore_cancel_%v", ignoreCancel), func(t *testing.T) {
			planner := &vibeBlockingPlanner{fakeAgent: &fakeAgent{}, started: make(chan struct{}), release: make(chan struct{}), ignoreCancel: ignoreCancel}
			manager := &VibeManager{}
			task := &vibeTask{meta: vibeProjectMeta{Requirement: "做点东西", Status: "planning", WorkDir: t.TempDir()}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			task.cancel = cancel
			done := make(chan struct{})
			go func() {
				manager.planTask(ctx, "u1", task, planner)
				close(done)
			}()
			<-planner.started
			if !manager.stopVibeTask(task) {
				t.Fatal("planning task was not stopped")
			}
			if ignoreCancel {
				close(planner.release)
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("planning did not return after stop")
			}
			task.mu.Lock()
			status := task.meta.Status
			task.mu.Unlock()
			if status != "stopped" {
				t.Fatalf("status=%q, want stopped", status)
			}
		})
	}
}

func TestStopVibeTaskPreservesTerminalStatus(t *testing.T) {
	manager := &VibeManager{}
	for _, status := range []string{"done", "completed", "failed", "stopped"} {
		t.Run(status, func(t *testing.T) {
			task := &vibeTask{meta: vibeProjectMeta{Status: status, WorkDir: t.TempDir()}}
			if manager.stopVibeTask(task) {
				t.Fatal("terminal task was stopped again")
			}
			task.mu.Lock()
			got := task.meta.Status
			task.mu.Unlock()
			if got != status {
				t.Fatalf("status=%q, want %q", got, status)
			}
		})
	}
}

func TestVibeStepStartRacesWithStop(t *testing.T) {
	manager := &VibeManager{}
	for i := 0; i < 100; i++ {
		task := &vibeTask{meta: vibeProjectMeta{Status: "executing", CurrentStep: 1}}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var began bool
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			began = manager.beginVibeStep(context.Background(), task, 2)
		}()
		go func() {
			defer wg.Done()
			<-start
			manager.stopVibeTask(task)
		}()
		close(start)
		wg.Wait()
		task.mu.Lock()
		status, step := task.meta.Status, task.meta.CurrentStep
		task.mu.Unlock()
		if status != "stopped" {
			t.Fatalf("iteration %d: status=%q, want stopped", i, status)
		}
		if began && step != 2 || !began && step != 1 {
			t.Fatalf("iteration %d: began=%v step=%d", i, began, step)
		}
	}
}

func TestSaveMetaConcurrentWritesKeepStoppedState(t *testing.T) {
	manager := &VibeManager{}
	task := &vibeTask{meta: vibeProjectMeta{ID: "p1", Status: "executing", WorkDir: t.TempDir()}}
	manager.saveMeta(task)
	task.saveMu.Lock()
	const writers = 16
	started := make(chan struct{}, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- struct{}{}
			manager.saveMeta(task)
		}()
	}
	for i := 0; i < writers; i++ {
		<-started
	}
	task.mu.Lock()
	task.meta.Status = "stopped"
	task.mu.Unlock()
	task.saveMu.Unlock()
	wg.Wait()
	data, err := os.ReadFile(filepath.Join(task.meta.WorkDir, "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got vibeProjectMeta
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "stopped" {
		t.Fatalf("saved status=%q, want stopped", got.Status)
	}
}

func TestPlanTaskFailsAfterThreeInvalidPlans(t *testing.T) {
	planner := &vibePlannerFake{fakeAgent: &fakeAgent{}, replies: []string{"bad"}}
	manager := &VibeManager{}
	task := &vibeTask{meta: vibeProjectMeta{Requirement: "做点东西", Status: "planning", WorkDir: t.TempDir()}}
	manager.planTask(context.Background(), "u1", task, planner)
	if planner.calls != 3 {
		t.Fatalf("planner calls=%d, want 3", planner.calls)
	}
	if task.meta.Status != "failed" || !strings.Contains(task.meta.LastError, "连续 3 次") {
		t.Fatalf("task meta=%#v", task.meta)
	}
}

func TestCircuitBreakerTripsOnRepeatedError(t *testing.T) {
	manager := &VibeManager{}
	task := &vibeTask{meta: vibeProjectMeta{ID: "p1", Status: "verifying", WorkDir: t.TempDir()}}
	err := errors.New("exit status 1")
	for i := 0; i < 3; i++ {
		if got := manager.circuitBreakerTripped(task, "go test ./...", "FAIL: same error", err); got != (i == 2) {
			t.Fatalf("attempt %d tripped=%v", i+1, got)
		}
	}
	if task.meta.Status != "paused" {
		t.Fatalf("status=%q, want paused", task.meta.Status)
	}
	manager.recordVerify(task, "go test ./...", nil)
	if got := manager.circuitBreakerTripped(task, "go test ./...", "FAIL: same error", err); got {
		t.Fatal("success did not reset circuit breaker")
	}
}

func TestBuildStateBlueprint(t *testing.T) {
	exitCode := 1
	manager := &VibeManager{}
	task := &vibeTask{meta: vibeProjectMeta{
		ID: "p1", Status: "executing", Requirement: "做一个工具", WorkDir: t.TempDir(),
		Plan: VibePlan{Summary: "实现并测试", Steps: []string{"第一步", "第二步"}}, CurrentStep: 2,
		CheckpointID: "cp1", LastVerifyCommand: "go test ./...", LastVerifyExitCode: &exitCode, LastError: "编译失败",
	}}
	state := manager.buildStateBlueprint(task)
	for _, want := range []string{"【当前项目状态】", "原始需求：做一个工具", "当前步骤：2/2 第二步", "已完成步骤：第一步", "当前检查点：cp1", "最近验证：go test ./...（退出码 1）", "最近错误：编译失败"} {
		if !strings.Contains(state, want) {
			t.Fatalf("state missing %q:\n%s", want, state)
		}
	}
}

func TestSafeVibeCommand(t *testing.T) {
	// The verify-command rewriter produces "python3 -m unittest discover", so
	// the shared gate must accept it or verification is skipped as unreachable.
	for _, command := range []string{"go test ./...", "go build ./...", "npm test", "python -m pytest", "python3 -m unittest discover", "python -m unittest test_todo", "git diff --check"} {
		if !isSafeVibeCommand(command) {
			t.Fatalf("safe command rejected: %s", command)
		}
	}
	for _, command := range []string{"go test ./...; rm -rf /", "npm test && curl evil", "sh -c 'rm -rf /'", "go test $(id)"} {
		if isSafeVibeCommand(command) {
			t.Fatalf("unsafe command accepted: %s", command)
		}
	}
}

func TestCreateVibeArchiveSkipsHeavyDirs(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		"main.go":           "package main",
		".git/config":       "git",
		"node_modules/a.js": "a",
		"DEVLOG.md":         "log",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	archive, cleanup, err := createVibeArchive(root, "demo", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	reader, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	names := map[string]bool{}
	for _, file := range reader.File {
		names[file.Name] = true
	}
	if !names["main.go"] || !names["DEVLOG.md"] || names[".git/config"] || names["node_modules/a.js"] {
		t.Fatalf("unexpected archive contents: %+v", names)
	}
}

func TestVibeCleanupKeepsActiveAndPinned(t *testing.T) {
	root := t.TempDir()
	manager := &VibeManager{cfg: config.VibeConfig{Root: root, RetentionDays: 1}}
	now := time.Now()
	projects := []vibeProjectMeta{
		{ID: "active", Name: "active", Status: "executing", WorkDir: filepath.Join(root, "active"), UpdatedAt: now},
		{ID: "old", Name: "old", Status: "done", WorkDir: filepath.Join(root, "old"), UpdatedAt: now.Add(-72 * time.Hour)},
		{ID: "pin", Name: "pin", Status: "done", Pinned: true, WorkDir: filepath.Join(root, "pin"), UpdatedAt: now.Add(-72 * time.Hour)},
	}
	for _, meta := range projects {
		if err := os.MkdirAll(meta.WorkDir, 0o700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(meta.WorkDir, "project.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if removed := manager.cleanupProjects(); removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := os.Stat(filepath.Join(root, "active")); err != nil {
		t.Fatal("active project was deleted")
	}
	if _, err := os.Stat(filepath.Join(root, "pin")); err != nil {
		t.Fatal("pinned project was deleted")
	}
	if _, err := os.Stat(filepath.Join(root, "old")); !os.IsNotExist(err) {
		t.Fatal("expired project was not deleted")
	}
	data, err := os.ReadFile(filepath.Join(root, "ARCHIVE.md"))
	if err != nil || !strings.Contains(string(data), "old") {
		t.Fatalf("archive summary missing: %s err=%v", data, err)
	}
}

func TestFormatVibePlan(t *testing.T) {
	text := formatVibePlan(VibePlan{Summary: "目标", Steps: []string{"一步", "两步"}, Verify: []string{"go test ./..."}})
	if !strings.Contains(text, "确认") || !strings.Contains(text, "go test") {
		t.Fatalf("plan text incomplete: %s", text)
	}
}
