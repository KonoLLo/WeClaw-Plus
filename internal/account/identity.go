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

func AccountRoot(accountID int64) string {
	if accountID <= 0 {
		return ""
	}
	return fmt.Sprintf("%s/account-%d", accountRootParent, accountID)
}
