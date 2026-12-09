package account

import "fmt"

const (
	accountUserNamePrefix = "weclaw"
	accountRootParent     = "/home/vibework"
)

func AccountUsername(accountID int64) string {
	if accountID <= 0 {
		return ""
	}
	return fmt.Sprintf("%s%d", accountUserNamePrefix, accountID)
}

func AccountHome(accountID int64) string {
	if accountID <= 0 {
		return ""
	}
	return fmt.Sprintf("/home/%s", AccountUsername(accountID))
}

// RootParent 是账号根目录的父目录：`accounts` 的目录布局与 vibe 工作目录必须同源，
// 否则同一个账号在项目目录里生成的文件会落到另一棵树（B4／P1-59 的唯一权威）。
func RootParent() string { return accountRootParent }

func AccountRoot(accountID int64) string {
	if accountID <= 0 {
		return ""
	}
	return fmt.Sprintf("%s/account-%d", accountRootParent, accountID)
}
