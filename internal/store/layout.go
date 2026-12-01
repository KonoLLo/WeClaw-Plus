package store

import (
	"fmt"
	"path/filepath"
)

// Layout describes the on-disk database files. Split=false means all three
// paths point at the single legacy file.
type Layout struct {
	Split  bool
	Core   string
	Memory string
	Logs   string
}

// SplitPaths resolves the layout. dir defaults to <core dir>/split.
func SplitPaths(enabled bool, dir, corePath string) (Layout, error) {
	if corePath == "" {
		return Layout{}, fmt.Errorf("核心数据库路径为空")
	}
	if !enabled {
		return Layout{Split: false, Core: corePath, Memory: corePath, Logs: corePath}, nil
	}
	if dir == "" {
		dir = filepath.Join(filepath.Dir(corePath), "split")
	}
	layout := Layout{
		Split:  true,
		Core:   corePath,
		Memory: filepath.Join(dir, "memory.db"),
		Logs:   filepath.Join(dir, "logs.db"),
	}
	if layout.Core == layout.Memory || layout.Core == layout.Logs || layout.Memory == layout.Logs {
		return Layout{}, fmt.Errorf("拆库路径冲突：%s / %s / %s", layout.Core, layout.Memory, layout.Logs)
	}
	return layout, nil
}

func OpenLayout(layout Layout) (*DB, error) {
	if !layout.Split {
		return Open(layout.Core)
	}
	return OpenSplit(layout.Core, layout.Memory, layout.Logs)
}

// ReadOnlyPath returns the file background readers should use: the memory DB in
// split mode (archive, memories), the single file otherwise.
func (l Layout) ReadOnlyPath() string {
	if l.Split {
		return l.Memory
	}
	return l.Core
}
