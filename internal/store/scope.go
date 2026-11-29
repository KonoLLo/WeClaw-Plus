package store

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseScopedUserID validates the canonical account/user key used at every
// user-facing store boundary. Raw WeChat IDs are deliberately rejected here:
// treating them as account 1 would silently reintroduce cross-account access.
func ParseScopedUserID(userID string) (int64, string, error) {
	const prefix = "account:"
	if !strings.HasPrefix(userID, prefix) {
		return 0, "", fmt.Errorf("用户数据键缺少账号命名空间")
	}
	rest := strings.TrimPrefix(userID, prefix)
	separator := strings.IndexByte(rest, '/')
	if separator <= 0 || !strings.HasPrefix(rest[separator:], "/user:") {
		return 0, "", fmt.Errorf("用户数据键格式无效")
	}
	accountID, err := strconv.ParseInt(rest[:separator], 10, 64)
	if err != nil || accountID <= 0 {
		return 0, "", fmt.Errorf("用户数据键账号编号无效")
	}
	rawUserID := strings.TrimPrefix(rest[separator:], "/user:")
	if rawUserID == "" {
		return 0, "", fmt.Errorf("用户数据键微信用户为空")
	}
	return accountID, rawUserID, nil
}

func scopedAccountID(userID string) (int64, error) {
	accountID, _, err := ParseScopedUserID(userID)
	return accountID, err
}
