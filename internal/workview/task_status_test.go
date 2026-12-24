package workview_test

import (
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/workview"
)

func TestStatusLabels(t *testing.T) {
	executions := map[string]string{
		"queued": "排队中", "running": "运行中", "succeeded": "已完成",
		"failed": "失败", "canceled": "已停止", "interrupted": "已中断",
		"retrying": "重试中", "": "未记录", "fixture-unknown": "未知",
	}
	deliveries := map[string]string{
		"pending": "待发送", "sent": "记录为已发送", "failed": "未全部确认",
		"sending": "进行中或状态等待恢复", "": "未记录", "fixture-unknown": "未知",
	}
	for execution, executionLabel := range executions {
		for delivery, deliveryLabel := range deliveries {
			got := workview.TaskStatus(execution, delivery)
			if got.Execution != executionLabel || got.Delivery != deliveryLabel {
				t.Errorf("recorded states [%q,%q] produced %+v", execution, delivery, got)
			}
			if got.Verification != "未单独记录" {
				t.Error("status metadata must not imply verification")
			}
		}
	}
}

func TestCompletedDoesNotImplyConfirmedDelivery(t *testing.T) {
	for _, delivery := range []string{"", "pending", "failed", "sending", "unexpected"} {
		got := workview.TaskStatus("succeeded", delivery)
		if got.Execution != "已完成" || got.Delivery == "记录为已发送" || got.Verification != "未单独记录" {
			t.Fatalf("independent state was fabricated: %+v", got)
		}
	}
}
