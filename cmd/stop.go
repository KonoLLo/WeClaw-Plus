package main

import (
	"fmt"
	"runtime"

	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(stopCmd)
}

var stopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop the background weclaw process",
	RunE: func(cmd *cobra.Command, args []string) error {
		if runtime.GOOS == "linux" {
			attempted, err := stopSystemdService()
			if err != nil {
				return err
			}
			if attempted {
				fmt.Println("weclaw.service stopped")
				return nil
			}
		}
		stopAllWeclaw()
		fmt.Println("weclaw stopped")
		return nil
	},
}
