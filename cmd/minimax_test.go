package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
)

type minimaxTransport func(*http.Request) (*http.Response, error)

// wantOutboundConstraints 是批 7 R4 之后**实际发送**的 system 段尾部约束（P1-20 起含任务回复）。
// 写成字面量而不调生产函数：摘掉任何一条、或把【场景推进】混进来，这个测试必须变红。
const wantOutboundConstraints = "【事实约束】你的回复必须是经过本轮提供的事实推演得出的回答，不得自行添加额外事实。时间、地点、人物关系、数量、系统状态、记忆内容等事实，只能依据本轮上下文中明确给出的信息；复述、引用或回答任何涉及双方的事实（偏好、请求、承诺、约定、计划、所有权、关系、事件）时，必须保留原句的主体、对象、动作方向、条件和“请求/答应/计划/已完成”的状态。不得对调主体和对象，不得把请求当答应、把愿望当事实、把计划当已发生；找不到依据就说“记不清/不确定”或向对方确认，不要用自己的理解重写。语气、动作、内心描写可以自由发挥，但不得把猜测写成已经发生的事实。" +
	"\n\n【整体回应】把本轮用户消息当成一个整体来理解，不要因为一句话里有多个分句就拆成两轮、分别回应；不要写“你后面补充的”“你刚才说”这类分句提示，除非用户确实发了多条独立消息。先理解整句意思，再给一个连贯的反应。" +
	"\n\n【任务回复】当用户在让你做事、查信息、排错或要结果时，第一句先给结论或一句必要的追问，不要用“请稍等”“我马上查”这类空承诺开头；没有实际结果就先直说没查到或需要对方提供什么信息，不要编造数据；动作、表情、环境等旁白只用于闲聊和角色扮演，干活时不用写旁白。" +
	"\n\n【回复长度】日常聊天与角色扮演按场景自然展开，保留必要的动作、环境和心理描写；不要为了凑长度重复，也不要机械压缩成短句。代码、排错、任务和重要说明保持完整，不为缩短而省略关键内容。" +
	"\n\n【规则优先级】事实与安全类规则优先于人设；语气与风格仍由人设决定。" +
	"\n\n与用户交流时请使用简体中文；代码、命令、路径、模型名等专有名词可保留原文。"

func (f minimaxTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// Exercise detection, saved configuration, the startup factory and the actual
// serialized HTTP request without contacting a provider or launching agents.
func TestMinimaxPresetHTTPRequest(t *testing.T) {
	const global = "https://api.minimax.io/v1/chat/completions"
	const china = "https://api.minimaxi.com/v1/chat/completions"
	const custom = "https://proxy.example.com/v1/chat/completions"
	for _, tc := range []struct {
		name, region, model, endpoint, wantModel, wantEndpoint string
		savedAgent                                             string
		saved                                                  bool
	}{
		{name: "global default", wantModel: "MiniMax-M3.1-Flash", wantEndpoint: global},
		{name: "China default", region: "cn_zh", wantModel: "MiniMax-M3.1-Flash", wantEndpoint: china},
		{name: "unknown region", region: "unknown", wantModel: "MiniMax-M3.1-Flash", wantEndpoint: global},
		{name: "M3", model: "MiniMax-M3", wantModel: "MiniMax-M3", wantEndpoint: global},
		{name: "China M3", region: "cn_zh", model: "MiniMax-M3", wantModel: "MiniMax-M3", wantEndpoint: china},
		{name: "explicit legacy", model: "MiniMax-M2.7", wantModel: "MiniMax-M2.7", wantEndpoint: global},
		{name: "custom route", model: "custom-model", endpoint: custom + "/", wantModel: "custom-model", wantEndpoint: custom},
		{name: "saved M3", saved: true, model: "MiniMax-M3", wantModel: "MiniMax-M3", wantEndpoint: custom},
		{name: "saved legacy", saved: true, model: "MiniMax-M2.7", wantModel: "MiniMax-M2.7", wantEndpoint: custom},
		{name: "saved custom", saved: true, model: "custom-model", wantModel: "custom-model", wantEndpoint: custom},
		{name: "saved non-MiniMax default", saved: true, savedAgent: "custom-http", model: "custom-model", wantModel: "custom-model", wantEndpoint: custom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PATH", t.TempDir())
			t.Setenv("OPENCLAW_GATEWAY_URL", "")
			t.Setenv("WECLAW_DEFAULT_AGENT", "")
			t.Setenv("MINIMAX_API_KEY", "test-key")
			t.Setenv("MINIMAX_REGION", tc.region)
			t.Setenv("MINIMAX_MODEL", tc.model)
			t.Setenv("MINIMAX_BASE_URL", tc.endpoint)

			cfg := config.DefaultConfig()
			agentName := "minimax"
			if tc.savedAgent != "" {
				agentName = tc.savedAgent
			}
			var saved config.AgentConfig
			if tc.saved {
				saved = config.AgentConfig{
					Type: "http", Endpoint: custom, APIKey: "saved-test-key", Model: tc.model,
					Headers:      map[string]string{"X-Custom": "preserved"},
					SystemPrompt: "Saved instructions", MaxHistory: 4,
					Aliases: []string{"saved-alias"},
				}
				cfg.Agents[agentName] = saved
				cfg.DefaultAgent = agentName
				if err := config.Save(cfg); err != nil {
					t.Fatal(err)
				}
				var err error
				cfg, err = config.Load()
				if err != nil {
					t.Fatal(err)
				}
				// New environment defaults must not migrate saved agent settings.
				t.Setenv("MINIMAX_MODEL", "MiniMax-M3.1-Flash")
			}
			config.DetectAndConfigure(cfg)
			if cfg.DefaultAgent != agentName {
				t.Fatalf("default agent = %q, want %q", cfg.DefaultAgent, agentName)
			}
			if tc.saved && !reflect.DeepEqual(cfg.Agents[agentName], saved) {
				t.Fatalf("saved configuration changed: %#v", cfg.Agents[agentName])
			}
			if tc.savedAgent != "" && cfg.Agents["minimax"].Model != "MiniMax-M3.1-Flash" {
				t.Fatal("expected the MiniMax preset alongside the saved default agent")
			}

			var requests []map[string]any
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			http.DefaultTransport = minimaxTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.String() != tc.wantEndpoint {
					t.Errorf("request = %s %s, want POST %s", r.Method, r.URL, tc.wantEndpoint)
				}
				wantKey := "test-key"
				if tc.saved {
					wantKey = "saved-test-key"
					if r.Header.Get("X-Custom") != "preserved" {
						t.Error("saved custom header was lost")
					}
				}
				if r.Header.Get("Authorization") != "Bearer "+wantKey || r.Header.Get("Content-Type") != "application/json" {
					t.Error("unexpected authentication or content type")
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				requests = append(requests, payload)
				if payload["model"] != tc.wantModel {
					t.Errorf("model = %v, want %s", payload["model"], tc.wantModel)
				}
				// The preset leaves thinking/effort at the API defaults. In
				// particular it must not disable Flash thinking or inject tiers.
				for _, field := range []string{"thinking", "reasoning_effort", "reasoning_split", "service_tier"} {
					if _, exists := payload[field]; exists {
						t.Errorf("unexpected request field %q", field)
					}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"reply"}}]}`)),
				}, nil
			})

			ag := createAgentByName(context.Background(), cfg, cfg.DefaultAgent, nil, "", false, legacyDefaultAccountID, nil, "")
			if ag == nil {
				t.Fatal("startup did not create the HTTP agent")
			}
			for _, prompt := range []string{"first", "second"} {
				reply, err := ag.Chat(context.Background(), "conversation", prompt)
				if err != nil || reply != "reply" {
					t.Fatalf("Chat = %q, %v", reply, err)
				}
			}
			if len(requests) != 2 {
				t.Fatalf("request count = %d, want 2", len(requests))
			}
			wantMessages := []any{
				map[string]any{"role": "user", "content": "first"},
				map[string]any{"role": "assistant", "content": "reply"},
				map[string]any{"role": "user", "content": "second"},
			}
			// 批 7 R4 去掉了 `if systemPrompt != ""` 守卫：人设为空时 system 段仍然
			// 存在（只剩五条约束）；有人设时人设在前、五条在后。
			wantSystem := wantOutboundConstraints
			if tc.saved {
				wantSystem = "Saved instructions\n\n" + wantOutboundConstraints
			}
			wantMessages = append([]any{map[string]any{"role": "system", "content": wantSystem}}, wantMessages...)
			if !reflect.DeepEqual(requests[1]["messages"], wantMessages) {
				t.Fatalf("conversation history = %#v, want %#v", requests[1]["messages"], wantMessages)
			}
		})
	}
}
