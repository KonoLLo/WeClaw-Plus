package messaging

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// B6-b1 验收：同一份内容在日常档（chat）与门禁档（gate）下产出**不同长度**。
// 前提是内容真的越过软目标（140）——否则两档等长，改没改都绿。
func TestSnapshotBudgetClassChangesOutboundLength(t *testing.T) {
	h, db, userID := newSnapshotHandler(t)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true), SnapshotMaxRunes: 140, SnapshotHardMaxRunes: 160})
	seedBudgetWindowContent(t, h, db, userID)

	daily, _ := h.oxyzSnapshotWithEffect(userID, "在忙", chainTurnEffect{}, snapshotClassDaily)
	gate, _ := h.oxyzSnapshotWithEffect(userID, "在忙", chainTurnEffect{}, snapshotClassGate)

	dailyRunes := utf8.RuneCountInString(daily)
	gateRunes := utf8.RuneCountInString(gate)
	// B6-b2 已把 truncateRunes 改为"至多 n"：两档都必须严格落在各自封顶内。
	if dailyRunes > 140 {
		t.Fatalf("日常档越过软目标: %d > 140", dailyRunes)
	}
	if gateRunes > 160 {
		t.Fatalf("门禁档越过硬顶: %d > 160", gateRunes)
	}
	// 输入若没越过软目标，两档必然等长 —— 这里既证明窗口预置生效，也证明档位真的接到封顶。
	if gateRunes <= dailyRunes {
		t.Fatalf("两档等长或倒挂，档位未生效: daily=%d gate=%d\n daily=%q\n gate=%q", dailyRunes, gateRunes, daily, gate)
	}
	if gate == daily {
		t.Fatal("两档输出文本相同，档位未生效")
	}
	// 门禁档必须真的用到软目标之上的余量（不是两边都被同一处截断）。
	if gateRunes <= 140 {
		t.Fatalf("门禁档没有用上硬顶余量: %d <= 140", gateRunes)
	}
	// 窗口判定：内容总长落在 (140,160]，门禁档应完整装下（无截断省略号）。
	if strings.Contains(gate, "…") {
		t.Fatalf("门禁档在窗口内不应截断: %q", gate)
	}
	t.Logf("同内容两档读数: daily=%d runes, gate=%d runes", dailyRunes, gateRunes)
}

func TestSnapshotClassForMessage(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"今天怎么样", snapshotClassDaily},
		{"在忙", snapshotClassDaily},
		{"帮我记住周三交报告", snapshotClassGate},
		{"记住：钥匙在抽屉里", snapshotClassGate},
		{"记一下：她怕冷", snapshotClassGate},
		{"忘记昨天那件事吧", snapshotClassGate},
		{"把那条删掉", snapshotClassGate},
	}
	for _, c := range cases {
		if got := snapshotClassForMessage(c.text); got != c.want {
			t.Fatalf("snapshotClassForMessage(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

// 默认值与双档取值钉死：任一改动（默认值回退、日常档不塌成软目标）都会红。
func TestSnapshotBudgetDefaultsAndClasses(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetOXYZConfig(config.OXYZConfig{})
	settings := h.oxyzSettings()
	if settings.SnapshotMaxRunes != 642 || settings.SnapshotHardMaxRunes != 662 {
		t.Fatalf("默认双值 = %d/%d, want 642/662", settings.SnapshotMaxRunes, settings.SnapshotHardMaxRunes)
	}
	if soft, hard := h.snapshotBudget(snapshotClassDaily); soft != 642 || hard != 642 {
		t.Fatalf("日常档 = %d/%d, want 642/642（软目标即封顶）", soft, hard)
	}
	if soft, hard := h.snapshotBudget(snapshotClassGate); soft != 642 || hard != 662 {
		t.Fatalf("门禁档 = %d/%d, want 642/662", soft, hard)
	}

	// 覆盖值走同一条 hardMax<softMax 抬平校正。
	h.SetOXYZConfig(config.OXYZConfig{SnapshotMaxRunes: 700, SnapshotHardMaxRunes: 650})
	if soft, hard := h.snapshotBudget(snapshotClassGate); soft != 700 || hard != 700 {
		t.Fatalf("校正后门禁档 = %d/%d, want 700/700", soft, hard)
	}
}

// seedBudgetWindowContent 造一份总长必定越过 160 的快照素材：
// 硬段（O/Y/Z）约 110+，软段（Z:今天 触发行）再叠 90。
func seedBudgetWindowContent(t *testing.T, h *Handler, db *store.DB, userID string) {
	t.Helper()
	if err := db.SaveYState(1, userID, store.YState{Valence: -0.6, Energy: 60, LastUpdate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveZState(1, userID, store.ZState{CurrentActivity: strings.Repeat("加班改方案", 8)}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().In(h.timeLocation()).Format("2006-01-02")
	// 内容总长刻意落在 (140,160]：日常档会截、门禁档应完整装下。
	if err := db.InsertZEvents(1, userID, []store.ZEvent{
		{Day: day, Title: strings.Repeat("被老板当众批评", 4), Kind: "life", Stage: "trigger", Weight: 3},
	}); err != nil {
		t.Fatal(err)
	}
}
