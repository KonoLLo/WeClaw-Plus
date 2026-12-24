// Package companion contains pure views of the Companion domain. These views
// render supplied simulation state; they do not acquire data, advance time,
// infer relationships, send messages or change the simulation.
package companion

import (
	"fmt"
	"math"
	"strings"
)

// RoleStatus contains only values intended for the existing status display.
// A nil pointer means no mood or relationship data was supplied; zero values
// inside a supplied status are meaningful and not a missing-value sentinel.
type RoleStatus struct {
	Enabled         bool
	LifeSnapshot    string
	Mood            *MoodStatus
	Relation        *RelationStatus
	RelationMissing bool // a successful read found no existing record
	Partial         bool // a known source could not be read
}

type MoodStatus struct {
	Valence float64
	Energy  int
}

type RelationStatus struct {
	Stage      string
	ActiveDays int
}

// FormatRoleStatus is a deterministic view, not a simulation update. It marks
// the data as role simulation and does not invent any unavailable state.
func FormatRoleStatus(status RoleStatus) string {
	if !status.Enabled {
		return "角色状态未启用。"
	}
	lines := make([]string, 0, 4)
	partial := status.Partial
	if line := strings.TrimSpace(strings.TrimPrefix(status.LifeSnapshot, "Z:")); line != "" {
		lines = append(lines, "现在："+line)
	}
	if mood := status.Mood; mood != nil {
		if math.IsNaN(mood.Valence) || math.IsInf(mood.Valence, 0) {
			partial = true
		} else {
			lines = append(lines, fmt.Sprintf("心情：%s；体力：%d", roleValenceLabel(mood.Valence), mood.Energy))
		}
	}
	if relation := status.Relation; relation != nil {
		if strings.TrimSpace(relation.Stage) == "" || relation.ActiveDays < 0 {
			partial = true
		} else {
			lines = append(lines, fmt.Sprintf("关系：%s，已认识 %d 天", relation.Stage, relation.ActiveDays))
		}
	} else if status.RelationMissing {
		lines = append(lines, "关系：暂无记录")
	}
	if partial {
		lines = append(lines, "部分角色状态暂不可读取。")
	}
	if len(lines) == 0 {
		return "暂无可显示的角色模拟状态。"
	}
	return "角色模拟状态\n" + strings.Join(lines, "\n")
}

func roleValenceLabel(v float64) string {
	switch {
	case v >= 0.3:
		return "心情不错"
	case v <= -0.3:
		return "有点低落"
	default:
		return "比较平静"
	}
}
