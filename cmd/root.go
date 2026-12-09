package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// Version is set at build time via -ldflags.
var Version = "dev"

var rootCmd = &cobra.Command{
	Use:     "weclaw",
	Short:   "WeClaw·Plus — WeChat AI agent bridge",
	Long:    "WeClaw·Plus：个人增强版微信 AI Agent 桥接服务，含命令行控制、智能搜索、多账号隔离与服务器 Shell 能力。",
	Version: Version,
	RunE:    runStart, // default command is start
}

// Execute runs the root command. A no-argument launch on Windows (double-click)
// gets the console welcome window and runs in the foreground instead of the
// background daemon, so the window stays open and shows the logs.
func Execute() {
	if isDoubleClickLaunch() {
		runConsoleMode()
		return
	}
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
