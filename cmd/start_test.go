package main

import (
	"os"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
)

// 12-09 口径变更：缺 WECLAW_API_TOKEN 不再拒绝启动，而是自动生成并落盘
// （见 ensureAPIToken 与 p157_first_run_test.go 的完整针）。
func TestRequireAPIToken(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "configured-token")
	if err := ensureAPIToken(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("WECLAW_API_TOKEN"); got != "configured-token" {
		t.Fatalf("显式环境值必须优先，实际被改成 %q", got)
	}
}

func TestKeyForGeneratorEndpoint(t *testing.T) {
	cfg := &config.Config{
		DefaultAgent: "gemini",
		Agents: map[string]config.AgentConfig{
			"gemini": {
				Type:     "http",
				Endpoint: "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions",
				APIKey:   "google-key",
			},
			"glm": {
				Type:     "http",
				Endpoint: "https://open.bigmodel.cn/api/paas/v4/chat/completions",
				APIKey:   "zhipu-key",
			},
		},
	}
	// The Zhipu image endpoint must pick the GLM agent key, not Gemini's.
	if got := keyForGeneratorEndpoint(cfg, agent.DefaultImageEndpoint); got != "zhipu-key" {
		t.Fatalf("image endpoint key = %q, want zhipu-key", got)
	}
	if got := keyForGeneratorEndpoint(cfg, agent.DefaultVideoEndpoint); got != "zhipu-key" {
		t.Fatalf("video endpoint key = %q, want zhipu-key", got)
	}

	// When the default agent shares the host it wins deterministically.
	cfg.DefaultAgent = "glm"
	if got := keyForGeneratorEndpoint(cfg, agent.DefaultImageEndpoint); got != "zhipu-key" {
		t.Fatalf("default glm key = %q, want zhipu-key", got)
	}

	// No agent on that host: keep the legacy default-agent fallback.
	cfg.DefaultAgent = "gemini"
	if got := keyForGeneratorEndpoint(cfg, "https://example.com/v1/images"); got != "google-key" {
		t.Fatalf("legacy fallback = %q, want google-key", got)
	}

	// No usable agent at all.
	empty := &config.Config{DefaultAgent: "nope", Agents: map[string]config.AgentConfig{}}
	if got := keyForGeneratorEndpoint(empty, agent.DefaultImageEndpoint); got != "" {
		t.Fatalf("empty config key = %q, want empty", got)
	}
}

func TestReleaseWorkflowBuildsDocumentedBinaries(t *testing.T) {
	workflow, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		// 重构树第 0 步只复制 .go/.py 源码，.github/、service/、README.md、Dockerfile
		// 等非源码文件不在树内。文件「不存在」不等于回归，故跳过并打印原因；
		// 文件一旦存在，下面的断言照常执行（内容回归仍会红）。
		t.Skipf("skip: ../.github/workflows/release.yml 不可读（重构树未复制非源码文件）：%v", err)
	}
	text := string(workflow)
	for _, want := range []string{"needs: test", "go-version: '1.25'", "go test ./...", "go vet ./...", "BINARY=\"WeClaw-Plus_", "go build", ".sha256", "workflow_dispatch", "github.event.inputs.tag"} {
		if !strings.Contains(text, want) {
			t.Fatalf("release workflow missing %q", want)
		}
	}
	for _, forbidden := range []string{"tar -czf", "zip -q", "LEGACY=", "weclaw_${{ matrix.goos }}", "checksums.txt"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("release workflow still contains %q", forbidden)
		}
	}
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Skipf("skip: ../README.md 不可读（重构树未复制非源码文件）：%v", err)
	}
	for _, want := range []string{"WeClaw-Plus_linux_amd64", "WeClaw-Plus_windows_amd64.exe", "KonoLLo × QoderCN", "个人定制版", "Fork 后启用 Actions", "gh workflow run Release"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing documented item %q", want)
		}
	}
}

func TestShippedStartTemplatesUseForeground(t *testing.T) {
	unit, err := os.ReadFile("../service/weclaw.service")
	if err != nil {
		// 同上：重构树未复制非源码文件，缺失即跳过并打印原因。
		t.Skipf("skip: ../service/weclaw.service 不可读（重构树未复制非源码文件）：%v", err)
	}
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/weclaw start -f") {
		t.Fatal("systemd template must run in foreground")
	}
	dockerfile, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Skipf("skip: ../Dockerfile 不可读（重构树未复制非源码文件）：%v", err)
	}
	if !strings.Contains(string(dockerfile), `CMD ["start", "-f"]`) {
		t.Fatal("Docker template must run in foreground")
	}
}
