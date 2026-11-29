package messaging

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func newVibeReplyClient(t *testing.T) (*ilink.Client, <-chan string) {
	t.Helper()
	bodies := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		select {
		case bodies <- string(data):
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	t.Cleanup(server.Close)
	return ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot-1", BaseURL: server.URL}), bodies
}

func nextVibeReply(t *testing.T, bodies <-chan string) string {
	t.Helper()
	select {
	case body := <-bodies:
		return body
	case <-time.After(3 * time.Second):
		t.Fatal("Vibe command did not send a reply")
		return ""
	}
}

func writeVibeProject(t *testing.T, root, dir, id, userID, status string) string {
	t.Helper()
	path := filepath.Join(root, dir)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := vibeProjectMeta{
		ID:        id,
		UserID:    userID,
		Name:      id,
		Status:    status,
		WorkDir:   path,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "project.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVibeCommandRequirementPreservesChineseSingleToken(t *testing.T) {
	for input, want := range map[string]string{
		"/vibe 创建另一个测试项目":     "创建另一个测试项目",
		"/vibe 做一个 Python 工具": "做一个 Python 工具",
		"/vibe":               "",
	} {
		if got := vibeCommandRequirement(input); got != want {
			t.Fatalf("vibeCommandRequirement(%q)=%q, want %q", input, got, want)
		}
	}
}

func TestVibeUserLocksAreIndependent(t *testing.T) {
	manager := &VibeManager{}
	unlockFirst := manager.lockUser(scopedU1)
	defer unlockFirst()
	acquired := make(chan struct{})
	go func() {
		unlockSecond := manager.lockUser("account:1/user:u2")
		close(acquired)
		unlockSecond()
	}()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("one user's Vibe command lock blocked another user")
	}
}

func TestVibeRunningProjectBlocksOnlyItsOwner(t *testing.T) {
	root := t.TempDir()
	client, bodies := newVibeReplyClient(t)
	manager := &VibeManager{
		cfg:   config.VibeConfig{Root: root},
		tasks: map[string]*vibeTask{},
	}
	running := writeVibeProject(t, root, "running", "p1", scopedU1, "planning")
	manager.tasks[scopedU1] = &vibeTask{meta: vibeProjectMeta{ID: "p1", UserID: scopedU1, Status: "executing", WorkDir: running}}
	quotaCalls := 0
	manager.SetQuotaChecker(func(string, int64) error {
		quotaCalls++
		return context.Canceled
	})
	msg := ilink.WeixinMessage{FromUserID: "u1", ContextToken: "ctx"}

	manager.startProject(context.Background(), client, msg, "第一个新项目", "client", 1, &fakeAgent{})
	body := nextVibeReply(t, bodies)
	if !strings.Contains(body, "当前项目正在运行") || !strings.Contains(body, "/vibe pause") {
		t.Fatalf("running project was not blocked with guidance: %s", body)
	}
	if quotaCalls != 0 {
		t.Fatalf("blocked project still checked quota: calls=%d", quotaCalls)
	}

	otherUser := ilink.WeixinMessage{FromUserID: "u2", ContextToken: "ctx"}
	manager.startProject(context.Background(), client, otherUser, "第二个用户的新项目", "client", 1, &fakeAgent{})
	body = nextVibeReply(t, bodies)
	if !strings.Contains(body, "无法创建 Vibe 项目") {
		t.Fatalf("other user was incorrectly blocked by account owner's project: %s", body)
	}
	if quotaCalls != 1 {
		t.Fatalf("quota calls=%d, want 1 for the second user", quotaCalls)
	}
}

func TestVibePauseUnlocksNewProject(t *testing.T) {
	root := t.TempDir()
	client, bodies := newVibeReplyClient(t)
	manager := &VibeManager{
		cfg:   config.VibeConfig{Root: root},
		tasks: map[string]*vibeTask{},
	}
	canceled := false
	task := &vibeTask{
		meta:   vibeProjectMeta{ID: "p1", UserID: scopedU1, Status: "executing", WorkDir: writeVibeProject(t, root, "running", "p1", scopedU1, "executing")},
		cancel: func() { canceled = true },
	}
	manager.tasks[scopedU1] = task
	msg := ilink.WeixinMessage{FromUserID: "u1", ContextToken: "ctx"}

	manager.handleVibeCommand(context.Background(), client, msg, "/vibe pause", "client", 1, nil)
	body := nextVibeReply(t, bodies)
	if !strings.Contains(body, "已暂停") {
		t.Fatalf("pause reply missing: %s", body)
	}
	task.mu.Lock()
	status := task.meta.Status
	task.mu.Unlock()
	if status != "paused" || !canceled {
		t.Fatalf("task was not paused and canceled: status=%s canceled=%v", status, canceled)
	}

	quotaCalls := 0
	manager.SetQuotaChecker(func(string, int64) error {
		quotaCalls++
		return context.Canceled
	})
	manager.startProject(context.Background(), client, msg, "暂停后的新项目", "client", 1, &fakeAgent{})
	body = nextVibeReply(t, bodies)
	if !strings.Contains(body, "无法创建 Vibe 项目") {
		t.Fatalf("paused project still blocked a new project: %s", body)
	}
	if quotaCalls != 1 {
		t.Fatalf("quota calls=%d, want 1 after pausing", quotaCalls)
	}
}

func TestVibeSwitchRequiresNonRunningCurrentAndStaysWithinUser(t *testing.T) {
	root := t.TempDir()
	client, bodies := newVibeReplyClient(t)
	manager := &VibeManager{
		cfg:   config.VibeConfig{Root: root},
		tasks: map[string]*vibeTask{},
	}
	currentDir := writeVibeProject(t, root, "current", "p1", scopedU1, "executing")
	targetDir := writeVibeProject(t, root, "target", "p2", scopedU1, "paused")
	foreignDir := writeVibeProject(t, root, "foreign", "p3", "account:1/user:other", "paused")
	_ = foreignDir
	current := &vibeTask{meta: vibeProjectMeta{ID: "p1", UserID: scopedU1, Status: "executing", WorkDir: currentDir}}
	manager.tasks[scopedU1] = current
	msg := ilink.WeixinMessage{FromUserID: "u1", ContextToken: "ctx"}

	manager.handleVibeCommand(context.Background(), client, msg, "/vibe switch p2", "client", 1, nil)
	body := nextVibeReply(t, bodies)
	if !strings.Contains(body, "当前项目正在运行") {
		t.Fatalf("switch while running was not rejected: %s", body)
	}

	current.mu.Lock()
	current.meta.Status = "paused"
	current.mu.Unlock()
	manager.handleVibeCommand(context.Background(), client, msg, "/vibe switch p2", "client", 1, nil)
	body = nextVibeReply(t, bodies)
	if !strings.Contains(body, "已切换到项目 p2") {
		t.Fatalf("switch did not succeed: %s", body)
	}
	switched := manager.currentTask(scopedU1)
	if switched == nil || switched.meta.ID != "p2" || switched.meta.WorkDir != targetDir {
		t.Fatalf("unexpected switched task: %+v", switched)
	}
	if got := manager.loadActiveProjectID(scopedU1); got != "p2" {
		t.Fatalf("active project=%q, want p2", got)
	}

	manager.handleVibeCommand(context.Background(), client, msg, "/vibe switch p3", "client", 1, nil)
	body = nextVibeReply(t, bodies)
	if !strings.Contains(body, "未找到 Vibe 项目 p3") {
		t.Fatalf("foreign project was not rejected: %s", body)
	}
}

func TestVibeActiveProjectRestoresPerUser(t *testing.T) {
	root := t.TempDir()
	dir := writeVibeProject(t, root, "paused", "p1", scopedU1, "paused")
	manager := &VibeManager{cfg: config.VibeConfig{Root: root}, tasks: map[string]*vibeTask{}}
	if err := manager.saveActiveProject(scopedU1, "p1"); err != nil {
		t.Fatal(err)
	}
	restored := &VibeManager{cfg: config.VibeConfig{Root: root}, tasks: map[string]*vibeTask{}}
	task := restored.activeTask(scopedU1, nil, ilink.WeixinMessage{}, "")
	if task == nil || task.meta.ID != "p1" || task.meta.WorkDir != dir {
		t.Fatalf("active project was not restored: %+v", task)
	}
	if other := restored.activeTask("account:1/user:other", nil, ilink.WeixinMessage{}, ""); other != nil {
		t.Fatalf("active project leaked to another user: %+v", other)
	}
}

func TestVibeRestoreMarksOrphanedRunningProjectInterrupted(t *testing.T) {
	root := t.TempDir()
	writeVibeProject(t, root, "orphan", "p1", scopedU1, "executing")
	manager := &VibeManager{cfg: config.VibeConfig{Root: root}, tasks: map[string]*vibeTask{}}
	if err := manager.saveActiveProject(scopedU1, "p1"); err != nil {
		t.Fatal(err)
	}
	task := manager.activeTask(scopedU1, nil, ilink.WeixinMessage{}, "")
	if task == nil || task.meta.Status != "interrupted" {
		t.Fatalf("orphaned running project was not restored as interrupted: %+v", task)
	}
}
