// Package workview is a pure view of existing Work status records. It has no
// access to tasks, agents, workspaces, tools, credentials or authorization.
// Display values must never be used as permission or execution decisions.
package workview

// StatusView distinguishes recorded execution state from recorded delivery
// state. A status record alone contains no independent verification evidence.
type StatusView struct {
	Execution    string
	Delivery     string
	Verification string
}

// TaskStatus maps the existing persisted status vocabulary to display labels.
// Unknown values are not echoed or treated as successful. No state transitions
// or external actions occur.
func TaskStatus(execution, delivery string) StatusView {
	return StatusView{
		Execution:    executionLabel(execution),
		Delivery:     deliveryLabel(delivery),
		Verification: "未单独记录",
	}
}

func executionLabel(status string) string {
	switch status {
	case "queued":
		return "排队中"
	case "running":
		return "运行中"
	case "succeeded":
		return "已完成"
	case "failed":
		return "失败"
	case "canceled":
		return "已停止"
	case "interrupted":
		return "已中断"
	case "retrying":
		return "重试中"
	case "":
		return "未记录"
	default:
		return "未知"
	}
}

func deliveryLabel(status string) string {
	switch status {
	case "pending":
		return "待发送"
	case "sent":
		return "记录为已发送"
	case "failed":
		return "未全部确认"
	case "sending":
		return "进行中或状态等待恢复"
	case "":
		return "未记录"
	default:
		return "未知"
	}
}
