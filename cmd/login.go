package main

import (
	"context"
	"fmt"
	"log"
	"os/signal"
	"syscall"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(loginCmd)
}

var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "通过扫码添加一个微信机器人账号",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()

		creds, err := doLogin(ctx)
		if err != nil {
			return err
		}
		if err := syncAccountRegistry([]ilink.StoredCredential{localStoredCredential(creds)}); err != nil {
			log.Printf("Warning: account registered but registry sync failed: %v", err)
		}
		fmt.Printf("账号 %s 已添加。运行 `weclaw accounts list` 查看编号和角色；请重启 WeClaw 服务后加载新账号。\n", creds.ILinkBotID)
		return nil
	},
}
