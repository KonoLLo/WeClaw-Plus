package main

import (
	"fmt"

	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/spf13/cobra"
)

var dbSplitCmd = &cobra.Command{
	Use:   "db-split",
	Short: "把单文件数据库拆成 core / memory / logs 三个文件",
	Long: `在维护窗口内执行（先停止服务）。

  weclaw db-split                      # 复制到同级 split/ 目录并校验，保留核心库副本
  weclaw db-split --purge-core         # 校验通过后清理核心库中的冗余表
  weclaw db-split --dir /root/.weclaw/split

拆分完成后，在 config.json 设置 "storage": {"split": true, "dir": "..."} 并重启。
失败可重跑（按 rowid 断点续传，幂等）；回退 = 恢复备份的 weclaw.db 并把 split 改回 false。`,
	RunE: func(cmd *cobra.Command, args []string) error {
		source, _ := cmd.Flags().GetString("source")
		dir, _ := cmd.Flags().GetString("dir")
		purge, _ := cmd.Flags().GetBool("purge-core")
		if source == "" {
			path, err := store.DefaultDBPath()
			if err != nil {
				return err
			}
			source = path
		}
		report, err := store.SplitDatabase(store.SplitOptions{Source: source, Dir: dir, PurgeCore: purge})
		if err != nil {
			return err
		}
		fmt.Printf("拆库完成：%s\n", source)
		fmt.Printf("  core   = %s\n  memory = %s\n  logs   = %s\n",
			report.Layout.Core, report.Layout.Memory, report.Layout.Logs)
		for _, item := range report.Tables {
			fmt.Printf("  %-22s %6d 行  校验和 %d\n", item.Table, item.TargetRows, item.TargetChecksum)
		}
		if report.Purged {
			fmt.Println("已清理核心库中的冗余表。")
		} else {
			fmt.Println("核心库仍保留副本（未清理）；确认无误后可加 --purge-core 重跑。")
		}
		fmt.Println("下一步：config.json 设置 storage.split=true，然后重启服务。")
		return nil
	},
}

func init() {
	dbSplitCmd.Flags().String("source", "", "源数据库路径（默认 ~/.weclaw/weclaw.db）")
	dbSplitCmd.Flags().String("dir", "", "拆分目标目录（默认源库同级的 split/）")
	dbSplitCmd.Flags().Bool("purge-core", false, "校验通过后从核心库删除已迁移的表数据")
	rootCmd.AddCommand(dbSplitCmd)
}
