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

func ReconcileHardQuotas(db *store.DB, manager *storage.Manager) error {
	if runtime.GOOS != "linux" || db == nil || manager == nil {
		return nil
	}
	accounts, err := db.ListAccounts()
	if err != nil {
		return err
	}
	for _, item := range accounts {
		if item.Status != "active" {
			continue
		}
		if err := account.EnsureAccountUser(item.ID); err != nil {
			return fmt.Errorf("初始化账号 %d OS 用户失败：%w", item.ID, err)
		}
		if err := manager.ApplyHardQuota(item.ID); err != nil {
			return fmt.Errorf("应用账号 %d 文件系统硬配额失败：%w", item.ID, err)
		}
	}
	return nil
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
