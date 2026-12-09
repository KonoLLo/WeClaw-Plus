package main

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/account"
)

// -------------------------------------------------------------- B2 针（cmd）--
//
// 方案 §2.4 要求首启打印那一行"该段自此失效"。这根针钉住三件事：
// 文案逐字（脚本与人工都按它排故）、只在真写了东西时打、失败时不打。
// 摘掉 logLegacyMigration 里的 log.Print 那行，或把条件写成恒真 ⇒ 本针红。

const migrateInvalidateLine = "[migrate] config.json 的服务商与能力开关已迁入数据库，该段自此失效"

func captureStartLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})
	fn()
	return buf.String()
}

func TestLogLegacyMigrationAnnouncesInvalidatedSection(t *testing.T) {
	out := captureStartLog(t, func() {
		logLegacyMigration(account.MigrationResult{Copied: []string{"zhipu", "gemini"}}, nil)
	})
	if !strings.Contains(out, migrateInvalidateLine+"\n") {
		t.Fatalf("首启缺少失效宣告，实际输出：\n%s", out)
	}
	if !strings.Contains(out, "[account] legacy providers migrated: copied=[zhipu gemini] existing=[] unmapped=[]") {
		t.Fatalf("原有 migrated 明细行漂移：\n%s", out)
	}

	// 只写了能力开关（一个 Key 都没迁）也必须宣告失效——否则 B4 删读取没有凭据。
	out = captureStartLog(t, func() {
		logLegacyMigration(account.MigrationResult{Switches: []string{"account-1/shell=0"}}, nil)
	})
	if !strings.Contains(out, migrateInvalidateLine) {
		t.Fatalf("只迁开关时未宣告失效：\n%s", out)
	}

	// 什么都没写（库里早就有）＝第二遍重启，不得刷屏。
	out = captureStartLog(t, func() {
		logLegacyMigration(account.MigrationResult{Existing: []string{"zhipu"}, Skipped: []string{"deepseek"}}, nil)
	})
	if strings.Contains(out, "[migrate]") {
		t.Fatalf("幂等重启仍打失效宣告：\n%s", out)
	}

	out = captureStartLog(t, func() {
		logLegacyMigration(account.MigrationResult{}, errors.New("密钥库不可用"))
	})
	if !strings.Contains(out, "Warning: legacy provider migration failed: 密钥库不可用") {
		t.Fatalf("失败分支文案漂移：\n%s", out)
	}
	if strings.Contains(out, "[migrate]") {
		t.Fatalf("迁移失败却宣告失效：\n%s", out)
	}
}
