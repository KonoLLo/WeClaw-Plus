package messaging

import (
	"strings"
	"testing"
)

func TestAccountPolicyDefaultsAndAdminBypass(t *testing.T) {
	h := NewHandler(nil, nil)
	if policy := h.AccountPolicy(); !policy.CanImage() || !policy.CanVideo() || !policy.CanVibe() {
		t.Fatalf("unbound legacy handler should retain all features: %#v", policy)
	}
	h.SetAccountPolicy(AccountPolicy{})
	if policy := h.AccountPolicy(); policy.CanImage() || policy.CanVideo() || policy.CanVibe() {
		t.Fatalf("ordinary account inherited disabled features: %#v", policy)
	}
	h.SetAccountPolicy(AccountPolicy{Admin: true})
	if policy := h.AccountPolicy(); !policy.CanImage() || !policy.CanVideo() || !policy.CanVibe() {
		t.Fatalf("admin should bypass feature flags: %#v", policy)
	}
}

func TestAccountPolicyLoaderFailureFailsClosed(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{Admin: true})
	h.SetAccountPolicyLoader(func() (AccountPolicy, bool) { return AccountPolicy{}, false })
	if policy := h.AccountPolicy(); policy.Admin || policy.CanImage() || policy.CanVideo() || policy.CanVibe() {
		t.Fatalf("loader failure must not retain admin policy: %#v", policy)
	}
}

func TestBlockedFeatureUsesExplicitCommandsAndNaturalMedia(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{})
	for input, want := range map[string]string{
		"/vibe 做一个网站": "Vibe",
		"/项目 status":  "Vibe",
		"/image 一只猫":  "生图",
		"画一只猫":        "生图",
		"/video 一段视频": "生视频",
		"生成一段视频":      "生视频",
	} {
		if got := h.blockedFeature(input); got != want {
			t.Fatalf("blockedFeature(%q)=%q, want %q", input, got, want)
		}
	}
	if got := h.blockedFeature("帮我做一个项目"); got != "" {
		t.Fatalf("natural language must not start Vibe, blocked=%q", got)
	}
	if got := h.blockedFeature("/model"); got != "" {
		t.Fatalf("basic model switching must stay available, blocked=%q", got)
	}
}

func TestAccountHelpFiltersAndMarksDisabledFeatures(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{Image: true})
	normal := h.buildAccountHelp("basic")
	if strings.Contains(normal, "/image") || strings.Contains(normal, "/video") || strings.Contains(normal, "/vibe") || strings.Contains(normal, "/accounts") {
		t.Fatalf("default-permission help leaked restricted commands:\n%s", normal)
	}
	all := h.buildAccountHelp("all")
	if !strings.Contains(all, "/image") || !strings.Contains(all, "/video") || !strings.Contains(all, "/vibe") {
		t.Fatalf("full help should list every capability:\n%s", all)
	}
	if strings.Contains(all, "/image <描述> - 生成图片（未开启") {
		t.Fatalf("enabled image should not be marked disabled:\n%s", all)
	}
	if !strings.Contains(all, "/video <描述> - 生成视频（未开启") || !strings.Contains(all, "/vibe <需求> - 生成方案，确认后自动执行并回传 ZIP（未开启") {
		t.Fatalf("disabled features should be marked in full help:\n%s", all)
	}
	if strings.Contains(all, "/accounts") {
		t.Fatalf("ordinary account help must not include account administration:\n%s", all)
	}
	chinese := h.buildAccountHelp("cn")
	if !strings.Contains(chinese, "/图 <描述> - 生成图片（也可用 /画）") || !strings.Contains(chinese, "联系管理员") {
		t.Fatalf("Chinese help should list all capabilities and mark disabled ones:\n%s", chinese)
	}
	h.SetAccountPolicy(AccountPolicy{Admin: true})
	admin := h.buildAccountHelp("all")
	if !strings.Contains(admin, "/accounts feature <编号>") {
		t.Fatalf("admin help should include every account subcommand:\n%s", admin)
	}
	adminCN := h.buildAccountHelp("cn")
	if !strings.Contains(adminCN, "/账号 feature <编号>") {
		t.Fatalf("admin Chinese help should include every account subcommand:\n%s", adminCN)
	}
}

func TestAccountPolicyLoaderReflectsChanges(t *testing.T) {
	h := NewHandler(nil, nil)
	policy := AccountPolicy{}
	h.SetAccountPolicyLoader(func() (AccountPolicy, bool) { return policy, true })
	if h.AccountPolicy().CanImage() {
		t.Fatal("initial policy should disable image")
	}
	policy.Image = true
	if !h.AccountPolicy().CanImage() {
		t.Fatal("policy loader should reflect updated settings")
	}
}
