package messaging

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// P-found 打点：四类出站的判定出口要能计数，且拦下与放行分别可读。
func TestOutboundFeatureCountersDistinguishBlocked(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "outbound.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := NewHandler(nil, nil)
	h.usage = db
	h.SetAccountID(3)
	h.SetAccountPolicy(AccountPolicy{})
	today := time.Now().In(h.timeLocation()).Format("2006-01-02")
	count := func(kind string) int64 {
		t.Helper()
		n, err := db.AccountCounter(today, 3, "outbound."+kind)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	if got := h.blockedFeature("/画图 猫"); got != "生图" {
		t.Fatalf("image should be blocked, got %q", got)
	}
	if got := h.blockedFeature("/视频 海"); got != "生视频" {
		t.Fatalf("video should be blocked, got %q", got)
	}
	if got := h.blockedFeature("/vibe 做个网站"); got != "Vibe" {
		t.Fatalf("vibe should be blocked, got %q", got)
	}
	if got := count("image.request"); got != 1 {
		t.Fatalf("image.request=%d", got)
	}
	if got := count("image.blocked"); got != 1 {
		t.Fatalf("image.blocked=%d", got)
	}
	if got := count("video.blocked"); got != 1 {
		t.Fatalf("video.blocked=%d", got)
	}
	if got := count("vibe.blocked"); got != 1 {
		t.Fatalf("vibe.blocked=%d", got)
	}

	h.SetAccountPolicy(AccountPolicy{Image: true, Video: true, Vibe: true})
	if got := h.blockedFeature("/画图 猫"); got != "" {
		t.Fatalf("enabled image should pass, got %q", got)
	}
	if got := count("image.request"); got != 2 {
		t.Fatalf("allowed request must still count: %d", got)
	}
	if got := count("image.blocked"); got != 1 {
		t.Fatalf("allowed request must not count as blocked: %d", got)
	}
}

func TestOutboundMediaKind(t *testing.T) {
	if got := outboundMediaKind("https://x/a.mp4?x=1"); got != "video" {
		t.Fatalf("mp4 -> %q", got)
	}
	if got := outboundMediaKind("/tmp/cat.PNG"); got != "image" {
		t.Fatalf("png -> %q", got)
	}
}
