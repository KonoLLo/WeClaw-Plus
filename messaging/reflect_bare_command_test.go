package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 2026-12-07 现网缺陷：用户发裸 `/复盘`，现网回的是「用法：/复盘 查看状态；…」。
// 根因是 handleReflectCommand 用 TrimPrefix 取参：前缀不匹配时 TrimPrefix 原样返回整串，
// 裸 `/mem reflect` 的 arg 被自己覆盖成 "/mem reflect"，落 default 分支。
// 下面三根针全部从 HandleMessage 进（commandnorm.Normalize → handleReflectCommand），
// 断言绑用户侧出站文本的字面量，不调任何生产函数算期望值。

const (
	// 出站文本经 MarkdownToPlainText，用户侧实际看到的是空行分隔的三行。
	reflectBareWantStatus = "最近复盘：\n\n日 2026-12-06：已完成\n\n失败任务可回复 /复盘 retry 重置。"
	reflectBareWantRetry  = "已重置 1 条失败任务，下一轮复盘会自动重跑（含历史日窗）。"
	reflectBareUsageLine  = "用法：/复盘 查看状态；/复盘 retry 重置失败任务。"
)

func newReflectBareHandler(t *testing.T) (*Handler, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "reflect-bare.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := newAgentErrorHandler(t, &fakeAgent{infoName: "reflect-bare"})
	h.SetUsageStore(db)
	return h, db
}

func reflectBareScopedUser() string { return store.ScopedUserID(7, "user") }

func reflectBareLastOutbound(t *testing.T, probe *outboundProbe) string {
	t.Helper()
	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("没有出站文本")
	}
	return texts[len(texts)-1]
}

// 针 1：裸 `/复盘`（中文别名，经 Normalize 归一成 `/mem reflect`）必须走 status 分支。
func TestReflectBareChineseAliasShowsStatusList(t *testing.T) {
	h, db := newReflectBareHandler(t)
	if err := db.SetReflectionState(7, reflectBareScopedUser(), "day", "2026-12-06", "done", 0, time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/复盘"))

	got := reflectBareLastOutbound(t, probe)
	if !strings.HasPrefix(got, "最近复盘：") {
		t.Fatalf("裸 /复盘 没有走 status 分支，出站=%q", got)
	}
	if got != reflectBareWantStatus {
		t.Fatalf("裸 /复盘 出站不是字面量:\n got=%q\nwant=%q", got, reflectBareWantStatus)
	}
	if strings.Contains(got, reflectBareUsageLine) {
		t.Fatalf("裸 /复盘 落回了 default 用法行：%q", got)
	}
}

// 针 2：裸 `/mem reflect`（归一后的英文形）同样必须走 status 分支。
func TestReflectBareEnglishFormShowsStatusList(t *testing.T) {
	h, db := newReflectBareHandler(t)
	if err := db.SetReflectionState(7, reflectBareScopedUser(), "day", "2026-12-06", "done", 0, time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/mem reflect"))

	got := reflectBareLastOutbound(t, probe)
	if !strings.HasPrefix(got, "最近复盘：") {
		t.Fatalf("裸 /mem reflect 没有走 status 分支，出站=%q", got)
	}
	if got != reflectBareWantStatus {
		t.Fatalf("裸 /mem reflect 出站不是字面量:\n got=%q\nwant=%q", got, reflectBareWantStatus)
	}
	if strings.Contains(got, reflectBareUsageLine) {
		t.Fatalf("裸 /mem reflect 落回了 default 用法行：%q", got)
	}
}

// 针 3：`/复盘 retry` 仍必须走 retry 分支（防止把别的分支改坏）。
func TestReflectRetryBranchStillWorks(t *testing.T) {
	h, db := newReflectBareHandler(t)
	if err := db.SetReflectionState(7, reflectBareScopedUser(), "day", "2026-12-05", "failed", 3, time.Time{}, "复盘模型失败"); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/复盘 retry"))

	got := reflectBareLastOutbound(t, probe)
	if got != reflectBareWantRetry {
		t.Fatalf("/复盘 retry 出站不是字面量:\n got=%q\nwant=%q", got, reflectBareWantRetry)
	}
}
