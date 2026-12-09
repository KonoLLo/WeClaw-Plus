package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/account"
	"github.com/fastclaw-ai/weclaw/internal/retention"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type databaseQuotaSource struct {
	db *store.DB
}

func (s databaseQuotaSource) StorageQuota(accountID int64) (int64, bool, error) {
	configured, err := s.db.GetStorageQuota(accountID)
	if err != nil {
		return 0, false, err
	}
	account, ok, err := s.db.GetAccount(accountID)
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return 0, false, fmt.Errorf("账号 %d 不存在", accountID)
	}
	return configured, account.IsAdmin, nil
}

// hardQuotaApplicable 单独成变量：非 Linux 整段跳过，测试里置真即可走失败分支。
var hardQuotaApplicable = func() bool { return runtime.GOOS == "linux" }
var hardQuotaEnsureUser = account.EnsureAccountUser
var hardQuotaListAccounts = func(db *store.DB) ([]store.Account, error) { return db.ListAccounts() }
var hardQuotaApply = func(manager *storage.Manager, accountID int64) error {
	return manager.ApplyHardQuota(accountID)
}

// ReconcileHardQuotas 为每个活跃账号下发文件系统硬配额，返回中文告警；空串＝已生效或本平台不适用。
//
// 为什么不返回 error：硬配额只是磁盘护栏。全新 Linux 机最常见的状态是「装了 quota 包、
// 挂了 usrquota，但没 quotacheck/quotaon」，此时 setquota 抛的是底层英文报错，
// 而机器人整体不启动对用户毫无价值（12-09 新机首次安装即死在此，见台账 §四六八）。
func ReconcileHardQuotas(db *store.DB, manager *storage.Manager) string {
	if !hardQuotaApplicable() || db == nil || manager == nil {
		return ""
	}
	accounts, err := hardQuotaListAccounts(db)
	if err != nil {
		return fmt.Sprintf("账号列表读取失败，磁盘硬配额未生效：%v", err)
	}
	for _, item := range accounts {
		if item.Status != "active" {
			continue
		}
		if err := hardQuotaEnsureUser(item.ID); err != nil {
			return fmt.Sprintf("账号 %d 的 OS 用户初始化失败，磁盘硬配额未生效：%v", item.ID, err)
		}
		if err := hardQuotaApply(manager, item.ID); err != nil {
			return fmt.Sprintf("账号 %d 的磁盘硬配额未生效：%v；Linux 启用步骤：安装 quota 包 → quotacheck -ugm / → quotaon -av，并在 /etc/fstab 根分区挂载选项加 usrquota（仅本次开机 remount 会随重启失效）", item.ID, err)
		}
	}
	return ""
}

func StartStorageRetention(ctx context.Context, db *store.DB, manager *storage.Manager) {
	if db == nil {
		return
	}
	run := func() {
		if _, err := retention.PruneBackups(weclawDir()); err != nil {
			log.Printf("[storage] backup retention failed: %v", err)
		}
		deployBackups := filepath.Join(filepath.Dir(weclawDir()), "weclaw-backups")
		if _, err := retention.PruneDeploymentBackups(deployBackups); err != nil {
			log.Printf("[storage] deployment backup retention failed: %v", err)
		}
		if _, err := retention.CleanupTree(filepath.Join(weclawDir(), "quarantine"), 30*24*time.Hour); err != nil {
			log.Printf("[storage] quarantine retention failed: %v", err)
		}
		if _, err := retention.CleanupTree(filepath.Join(weclawDir(), "tts"), 14*24*time.Hour); err != nil && !os.IsNotExist(err) {
			log.Printf("[storage] legacy voice retention failed: %v", err)
		}
		accounts, err := db.ListAccounts()
		if err != nil {
			log.Printf("[storage] list accounts for retention failed: %v", err)
			return
		}
		for _, account := range accounts {
			if manager == nil {
				continue
			}
			if _, err := retention.CleanupTree(filepath.Join(manager.AccountRoot(account.ID), "shell"), 30*24*time.Hour); err != nil {
				log.Printf("[storage] shell retention failed for account %d: %v", account.ID, err)
			}
			if _, err := retention.CleanupTree(filepath.Join(manager.AccountRoot(account.ID), "files", "tts"), 14*24*time.Hour); err != nil && !os.IsNotExist(err) {
				log.Printf("[storage] voice retention failed for account %d: %v", account.ID, err)
			}
		}
	}
	run()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

func newStorageManager(db *store.DB) *storage.Manager {
	if db == nil {
		return nil
	}
	return &storage.Manager{
		QuotaSource: databaseQuotaSource{db: db},
		SharedFiles: db.StorageFiles,
	}
}
