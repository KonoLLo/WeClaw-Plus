package main

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/spf13/cobra"
)

const legacyDefaultAccountID int64 = 1

var accountsCmd = &cobra.Command{
	Use:   "accounts",
	Short: "管理 WeClaw 微信账号",
	Long:  "查看账号编号和角色，任命或免去唯一管理员。账号编号按首次成功绑定顺序分配，不会复用。",
}

var accountDemoteYes bool

// shellEquipNote 只给"关→开"这一个方向：server_shell 是 agent 构造期按 shellGate 装备的
// （cmd/start.go:1250），所以开当轮不生效；反向"开→关"当轮就生效（执行前每次重读库，
// agent/server_shell.go:150），提重启反而是错的。
// shell 与 all 两个分支共用这一串，不许出现第二种写法。
const shellEquipNote = "（重启服务后装备生效）"

func init() {
	rootCmd.AddCommand(accountsCmd)
	accountsCmd.AddCommand(accountsListCmd, accountsShowCmd, accountsPromoteCmd, accountsDemoteCmd, accountsFeatureCmd, accountsQuotaCmd)
	accountsDemoteCmd.Flags().BoolVar(&accountDemoteYes, "yes", false, "确认免去唯一管理员并进入无管理员状态")
	extendRootHelp(accountsCmd)
}

var accountsListCmd = &cobra.Command{
	Use:   "list",
	Short: "查看全部账号",
	RunE: func(cmd *cobra.Command, args []string) error {
		db, err := openAccountStore()
		if err != nil {
			return err
		}
		defer db.Close()
		accounts, err := listSyncedAccounts(db)
		if err != nil {
			return err
		}
		writeAccountTable(cmd.OutOrStdout(), accounts)
		return nil
	},
}

var accountsShowCmd = &cobra.Command{
	Use:   "show <账号编号>",
	Short: "查看单个账号详情",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := parseAccountID(args[0])
		if err != nil {
			return err
		}
		db, err := openAccountStore()
		if err != nil {
			return err
		}
		defer db.Close()
		if _, err := listSyncedAccounts(db); err != nil {
			return err
		}
		account, ok, err := db.GetAccount(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("账号 %d 不存在", id)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "编号：%d\n机器人 ID：%s\nOwner：%s\n角色：%s\n状态：%s\n绑定时间：%s\n更新时间：%s\n",
			account.ID, account.BotID, account.OwnerUserID, accountRole(account), account.Status,
			account.CreatedAt.Local().Format("2006-01-02 15:04:05"), account.UpdatedAt.Local().Format("2006-01-02 15:04:05"))
		return nil
	},
}

var accountsPromoteCmd = &cobra.Command{
	Use:   "promote <账号编号>",
	Short: "任命唯一管理员（自动免去原管理员）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := parseAccountID(args[0])
		if err != nil {
			return err
		}
		db, err := openAccountStore()
		if err != nil {
			return err
		}
		defer db.Close()
		if _, err := listSyncedAccounts(db); err != nil {
			return err
		}
		previous, hadPrevious, err := db.GetAdminAccount()
		if err != nil {
			return err
		}
		account, err := db.SetAdminAccount(id, &store.AccountAudit{
			ActorUserID:     "cli",
			Action:          "accounts.promote",
			TargetAccountID: &id,
			Success:         true,
			Detail:          fmt.Sprintf("actor=cli previous=%d", accountIDValue(previous, hadPrevious)),
		})
		if err != nil {
			return err
		}
		if hadPrevious && previous.ID != account.ID {
			fmt.Fprintf(cmd.OutOrStdout(), "管理员已从账号 %d 转移到账号 %d。\n", previous.ID, account.ID)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "账号 %d 已成为唯一管理员。\n", account.ID)
		return nil
	},
}

var accountsDemoteCmd = &cobra.Command{
	Use:   "demote <账号编号>",
	Short: "免去管理员（允许进入无管理员状态）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := parseAccountID(args[0])
		if err != nil {
			return err
		}
		if !accountDemoteYes {
			return errors.New("免去唯一管理员会使系统暂时无人管理，请追加 --yes 确认")
		}
		db, err := openAccountStore()
		if err != nil {
			return err
		}
		defer db.Close()
		if _, err := listSyncedAccounts(db); err != nil {
			return err
		}
		if err := db.ClearAdminAccount(id, &store.AccountAudit{
			ActorUserID:     "cli",
			Action:          "accounts.demote",
			TargetAccountID: &id,
			Success:         true,
			Detail:          "actor=cli confirmed=yes",
		}); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "账号 %d 的管理员身份已免去，当前没有管理员。\n", id)
		return nil
	},
}

var accountsFeatureCmd = &cobra.Command{
	Use:   "feature <账号编号> <image|video|vibe|shell|all> <on|off>",
	Short: "设置账号功能权限",
	Args:  cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := parseAccountID(args[0])
		if err != nil {
			return err
		}
		db, err := openAccountStore()
		if err != nil {
			return err
		}
		defer db.Close()
		if _, err := listSyncedAccounts(db); err != nil {
			return err
		}
		account, ok, err := db.GetAccount(id)
		if err != nil || !ok {
			return fmt.Errorf("账号 %d 不存在", id)
		}
		if account.IsAdmin {
			return fmt.Errorf("管理员始终拥有全部功能，无需设置开关")
		}
		settings, err := db.GetAccountSettings(id)
		if err != nil {
			return err
		}
		enabled, err := parseFeatureState(args[2])
		if err != nil {
			return err
		}
		switch strings.ToLower(args[1]) {
		case "image", "生图":
			settings.ImageEnabled = enabled
		case "video", "生视频":
			settings.VideoEnabled = enabled
		case "vibe", "项目":
			settings.VibeEnabled = enabled
		case "shell", "服务器命令":
			if err := db.SetAccountShellSwitch(id, &enabled); err != nil {
				return err
			}
			// ⚠ 只在"关→开"时需要重启：server_shell 工具是 agent 构造期按 shellGate 装备的；
			// 反过来"开→关"当轮就生效（执行前每次重读库，agent/server_shell.go:150）。
			// 不加这句＝文案承诺了结构上当下兑现不了的动作。
			tail := "。"
			if enabled {
				tail = shellEquipNote + "。"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "账号 %d 的 shell 已设为 %s%s\n", id, map[bool]string{true: "on", false: "off"}[enabled], tail)
			return nil
		case "all", "全部":
			settings.ImageEnabled, settings.VideoEnabled, settings.VibeEnabled = enabled, enabled, enabled
			if err := db.SetAccountFeatures(id, settings.ImageEnabled, settings.VideoEnabled, settings.VibeEnabled); err != nil {
				return err
			}
			if err := db.SetAccountShellSwitch(id, &enabled); err != nil {
				return err
			}
			// all 含 shell，所以时机那句与 shell 分支同一串：只在"关→全开"时提重启。
			tail := "。"
			if enabled {
				tail = shellEquipNote + "。"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "账号 %d 的 image/video/vibe/shell 已全部设为 %s%s\n", id, map[bool]string{true: "on", false: "off"}[enabled], tail)
			return nil
		default:
			return fmt.Errorf("功能只能是 image、video、vibe、shell 或 all")
		}
		if err := db.SetAccountFeatures(id, settings.ImageEnabled, settings.VideoEnabled, settings.VibeEnabled); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "账号 %d 的 %s 已设为 %s。\n", id, args[1], map[bool]string{true: "on", false: "off"}[enabled])
		return nil
	},
}

var accountsQuotaCmd = &cobra.Command{
	Use:   "quota <账号编号> <字节数>",
	Short: "设置账号磁盘配额（0 恢复角色默认值）",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := parseAccountID(args[0])
		if err != nil {
			return err
		}
		quota, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || quota < 0 {
			return fmt.Errorf("配额字节数必须是非负整数")
		}
		db, err := openAccountStore()
		if err != nil {
			return err
		}
		defer db.Close()
		if err := db.SetStorageQuota(id, quota); err != nil {
			return err
		}
		if runtime.GOOS == "linux" {
			if err := newStorageManager(db).ApplyHardQuota(id); err != nil {
				return fmt.Errorf("配额已保存，但文件系统硬配额应用失败：%w", err)
			}
		}
		if quota == 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "账号 %d 已恢复角色默认磁盘配额。\n", id)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "账号 %d 磁盘配额已设为 %d 字节。\n", id, quota)
		}
		return nil
	},
}

func parseFeatureState(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "enable", "enabled", "开", "开启":
		return true, nil
	case "off", "disable", "disabled", "关", "关闭":
		return false, nil
	default:
		return false, fmt.Errorf("状态只能是 on 或 off")
	}
}

func openAccountStore() (*store.DB, error) {
	dbPath, err := store.DefaultDBPath()
	if err != nil {
		return nil, fmt.Errorf("无法定位账号数据库：%w", err)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("无法打开账号数据库：%w", err)
	}
	return db, nil
}

func listSyncedAccounts(db *store.DB) ([]store.Account, error) {
	if err := syncStoredAccounts(db); err != nil {
		return nil, err
	}
	return db.ListAccounts()
}

func parseAccountID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("账号编号必须是大于 0 的整数")
	}
	return id, nil
}

func writeAccountTable(out io.Writer, accounts []store.Account) {
	if len(accounts) == 0 {
		fmt.Fprintln(out, "暂无已绑定账号。")
		return
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "编号\t状态\t角色\t机器人 ID\tOwner\t最后更新")
	for _, account := range accounts {
		botID := account.BotID
		if botID == "" {
			botID = "待绑定"
		}
		owner := account.OwnerUserID
		if owner == "" {
			owner = "-"
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", account.ID, account.Status, accountRole(account), botID, owner,
			account.UpdatedAt.Local().Format("01-02 15:04:05"))
	}
	_ = w.Flush()
}

func accountRole(account store.Account) string {
	if account.IsAdmin {
		return "管理员"
	}
	return "普通账号"
}

func accountIDValue(account store.Account, ok bool) int64 {
	if !ok {
		return 0
	}
	return account.ID
}

func extendRootHelp(accounts *cobra.Command) {
	original := rootCmd.HelpFunc()
	rootCmd.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		original(cmd, args)
		if cmd != cmd.Root() || len(args) != 0 {
			return
		}
		appendAccountHelp(cmd.OutOrStdout(), accounts)
	})
}

func appendAccountHelp(out io.Writer, accounts *cobra.Command) {
	fmt.Fprintln(out)
	fmt.Fprintln(out, "账号管理：")
	subcommands := accounts.Commands()
	sort.Slice(subcommands, func(i, j int) bool { return subcommands[i].Use < subcommands[j].Use })
	for _, sub := range subcommands {
		name := strings.ReplaceAll(sub.Use, "[flags]", "")
		name = strings.TrimSpace(strings.TrimSuffix(name, "..."))
		fmt.Fprintf(out, "  weclaw accounts %s\t%s\n", name, sub.Short)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "完整帮助：weclaw help accounts")
}
