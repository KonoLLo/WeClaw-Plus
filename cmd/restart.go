package main

import (
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(restartCmd)
}

var restartCmd = &cobra.Command{
	Use:   "restart",
	Short: "Restart the background weclaw process",
	RunE: func(cmd *cobra.Command, args []string) error {
		if runtime.GOOS == "linux" {
			attempted, err := restartSystemdService()
			if err != nil {
				return err
			}
			if attempted {
				fmt.Println("weclaw.service restarted")
				return nil
			}
		}
		// Stop if running
		pid, err := readPid()
		if err == nil && processExists(pid) {
			exe, exeErr := os.Executable()
			if exeErr != nil || !processMatchesExecutable(pid, exe) {
				return fmt.Errorf("PID %d 不属于当前 weclaw，已取消重启", pid)
			}
			fmt.Printf("Stopping weclaw (pid=%d)...\n", pid)
			if p, err := os.FindProcess(pid); err == nil {
				_ = signalTerminate(p)
			}
			for i := 0; i < 20; i++ {
				if !processExists(pid) {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			os.Remove(pidFile())
		}

		// Start
		fmt.Println("Starting weclaw...")
		return runDaemon()
	},
}
