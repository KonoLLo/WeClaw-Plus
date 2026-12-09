package main

// 入口内移（阶段①第 1 批，评审 Q1-A）：装配根就是 cmd 包本身，
// 仓库根不再有 main.go，避免 internal/* 反向 import cmd 把入口态带回业务层。
func main() {
	Execute()
}
