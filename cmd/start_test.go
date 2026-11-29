package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
)

func TestRequireAPIToken(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", " \t")
	if err := requireAPIToken(); err == nil {
		t.Fatal("blank API token must stop startup")
	}
	t.Setenv("WECLAW_API_TOKEN", "configured-token")
	if err := requireAPIToken(); err != nil {
		t.Fatal(err)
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

func TestReleaseWorkflowBuildsDocumentedArchives(t *testing.T) {
	workflow, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(workflow)
	for _, want := range []string{"needs: test", "go-version: '1.25'", "go test ./...", "go vet ./...", "WeClaw-Plus_${VERSION}", "weclaw_${{ matrix.goos }}", "workflow_dispatch", "github.event.inputs.tag"} {
		if !strings.Contains(text, want) {
			t.Fatalf("release workflow missing %q", want)
		}
	}
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"WeClaw-Plus_1.4.2_linux_amd64.tar.gz", "WeClaw-Plus_1.4.2_windows_amd64.zip", "KonoLLo × QoderCN", "个人定制版", "Fork 后启用 Actions", "gh workflow run Release"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing documented item %q", want)
		}
	}
}

func TestShippedStartTemplatesUseForeground(t *testing.T) {
	unit, err := os.ReadFile("../service/weclaw.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/weclaw start -f") {
		t.Fatal("systemd template must run in foreground")
	}
	dockerfile, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerfile), `CMD ["start", "-f"]`) {
		t.Fatal("Docker template must run in foreground")
	}
}
