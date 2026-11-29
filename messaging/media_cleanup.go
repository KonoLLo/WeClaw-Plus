package messaging

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"
)

const (
	incomingMediaRetention = 14 * 24 * time.Hour
	mediaCleanupInterval   = time.Hour
)

func (h *Handler) StartMediaCleanup(ctx context.Context) {
	h.cleanupIncomingMedia()
	ticker := time.NewTicker(mediaCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.cleanupIncomingMedia()
		}
	}
}

func (h *Handler) cleanupIncomingMedia() {
	root := filepath.Join(h.mediaSaveDir(), "incoming")
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	cutoff := time.Now().Add(-incomingMediaRetention)
	removed := 0
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			return nil
		}
		if err := os.Remove(path); err == nil {
			removed++
			_ = os.Remove(filepath.Dir(path))
		}
		return nil
	})
	if removed > 0 {
		log.Printf("[media] removed %d expired inbound file(s)", removed)
	}
	if h.artifacts != nil {
		accountID := h.AccountID()
		if accountID <= 0 {
			log.Printf("[artifacts] skip expired cleanup: account id unknown")
			return
		}
		if count, err := h.artifacts.CleanAccount(accountID); err != nil {
			log.Printf("[artifacts] expired cleanup failed: %v", err)
		} else if count > 0 {
			log.Printf("[artifacts] removed %d expired record(s)", count)
		}
	}
}
