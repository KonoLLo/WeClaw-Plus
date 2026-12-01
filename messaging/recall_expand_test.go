package messaging

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
)

type expandStub struct {
	reply string
	err   error
}

func (s expandStub) ChatClean(context.Context, string) (string, error) { return s.reply, s.err }

func boolPointer(v bool) *bool { return &v }

func TestNeedsRecallExpansion(t *testing.T) {
	for _, text := range []string{"上次那个好吃的", "之前说的店", "那天我们去哪了"} {
		if !needsRecallExpansion(text) {
			t.Fatalf("%q should trigger expansion", text)
		}
	}
	for _, text := range []string{"帮我写个函数", "今天好累"} {
		if needsRecallExpansion(text) {
			t.Fatalf("%q should not trigger expansion", text)
		}
	}
}

func TestExpandRecallQueryParsesAndFilters(t *testing.T) {
	got := expandRecallQuery(context.Background(), expandStub{reply: `前缀 {"keywords":["草莓冰淇淋","西湖","", "这个关键词实在是太长了不要它"]} 后缀`}, "上次那个好吃的")
	if len(got) != 2 || got[0] != "草莓冰淇淋" || got[1] != "西湖" {
		t.Fatalf("keywords = %#v", got)
	}
	if bad := expandRecallQuery(context.Background(), expandStub{reply: "不是 JSON"}, "上次那个"); bad != nil {
		t.Fatalf("invalid output should yield nil, got %#v", bad)
	}
}

func TestPrefetchArchiveExpandsOnlyOnMiss(t *testing.T) {
	h, db := newRecallHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	userID := "account:1/user:u1"
	if err := db.AppendArchive(1, userID, "user", "上次买的棉花糖很好吃", "m1", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// 首轮关键词命中时不应再调用模型。
	hit := h.prefetchArchive(context.Background(), userID, "上次那个棉花糖", expandStub{reply: `{"keywords":["不该被调用"]}`})
	if !strings.Contains(hit, "棉花糖") {
		t.Fatalf("direct hit lost: %q", hit)
	}

	// 首轮落空→扩写后命中。
	missThenHit := h.prefetchArchive(context.Background(), userID, "那个甜品", expandStub{reply: `{"keywords":["棉花糖"]}`})
	if !strings.Contains(missThenHit, "棉花糖") {
		t.Fatalf("expanded recall missed: %q", missThenHit)
	}

	// 扩写失败时安静返回空。
	if got := h.prefetchArchive(context.Background(), userID, "那个甜品", expandStub{reply: "xxxx"}); got != "" {
		t.Fatalf("failed expansion should yield empty, got %q", got)
	}
}

func TestPrefetchArchiveSkipsExpansionWhenDisabled(t *testing.T) {
	h, db := newRecallHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true), Expand: boolPointer(false)})
	userID := "account:1/user:u1"
	if err := db.AppendArchive(1, userID, "user", "上次买的棉花糖很好吃", "m1", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := h.prefetchArchive(context.Background(), userID, "那个甜品", expandStub{reply: `{"keywords":["棉花糖"]}`}); got != "" {
		t.Fatalf("disabled expansion still recalled: %q", got)
	}
}
