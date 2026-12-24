package messaging

import (
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestJobStatusViewUsesPersistedVocabulary(t *testing.T) {
	execution := map[string]string{
		taskStatusQueued: "排队中", taskStatusRunning: "运行中", taskStatusSucceeded: "已完成",
		taskStatusFailed: "失败", taskStatusCanceled: "已停止", taskStatusInterrupted: "已中断", "retrying": "重试中",
	}
	delivery := map[string]string{
		taskDeliveryPending: "待发送", taskDeliverySent: "记录为已发送",
		taskDeliveryFailed: "未全部确认", taskDeliverySending: "进行中或状态等待恢复",
	}
	for state, wantState := range execution {
		for deliveryState, wantDelivery := range delivery {
			task := store.Task{Status: state, DeliveryStatus: deliveryState, Result: "fixture result not verification", Retryable: true}
			view := jobStatusView(task)
			if view.Execution != wantState || view.Delivery != wantDelivery || view.Verification != "未单独记录" {
				t.Fatalf("incorrect view for recorded status: %+v", view)
			}
		}
	}
	// Inputs not recognized as metadata must not be displayed as raw content.
	view := jobStatusView(store.Task{Status: "fixture unknown", DeliveryStatus: "fixture unknown"})
	if view.Execution != "未知" || view.Delivery != "未知" {
		t.Fatalf("unknown state interpreted as a result: %+v", view)
	}
}
