// Package policy 是"账号能力开关"的唯一解析处（P2-1／P1-13）。
//
// 三层顺序固定：账号三态（nil＝未设置）→ 身份默认（管理员开、非管理员 companion_only）
// → 全局"装没装"（调用方用 AND 叠加，例如 server_shell 的全局 enabled）。
// 任何能力都不得在别处再写一份取值逻辑。
package policy

// Resolve 解析前两层。account 为 nil 表示账号没设置过（NULL），走身份默认。
func Resolve(account *bool, identityDefault bool) bool {
	if account != nil {
		return *account
	}
	return identityDefault
}

// IdentityDefault 是第二层：管理员默认全开，非管理员默认仅陪聊（companion_only）。
func IdentityDefault(isAdmin bool) bool {
	return isAdmin
}
