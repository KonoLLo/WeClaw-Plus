package messaging

import (
	"compress/gzip"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	archiveColdAfterDays = 180
	archiveColdInterval  = 6 * time.Hour
	archiveColdBatch     = 100
)

// StartArchiveColdStorage compresses old archive rows into gzip files and
// clears their inline text. The FTS index keeps its entries, so recall still
// finds them and the reader decompresses on demand.
func StartArchiveColdStorage(ctx context.Context, db *store.DB) {
	if db == nil {
		return
	}
	dir, err := archiveColdDir()
	if err != nil {
		log.Printf("[archive] cold storage disabled: %v", err)
		return
	}
	run := func() { coldStoreOnce(db, dir) }
	run()
	ticker := time.NewTicker(archiveColdInterval)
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

func archiveColdDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".weclaw", "archive-cold")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func coldStoreOnce(db *store.DB, dir string) {
	before := time.Now().AddDate(0, 0, -archiveColdAfterDays)
	total := 0
	for {
		rows, err := db.ColdArchiveCandidates(before, archiveColdBatch)
		if err != nil {
			log.Printf("[archive] cold candidate query failed: %v", err)
			return
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			// 按账号分目录：冷存文件与其他账号物理隔离。
			path := filepath.Join(dir, fmt.Sprintf("%d", row.AccountID), row.CreatedAt.Format("2006-01"), fmt.Sprintf("%d.gz", row.ID))
			if err := writeColdArchive(path, row.Text); err != nil {
				log.Printf("[archive] cold write for row %d failed: %v", row.ID, err)
				continue
			}
			if err := db.MarkArchiveCold(row.ID, path, coldPreview(row.Text)); err != nil {
				_ = os.Remove(path)
				log.Printf("[archive] cold mark for row %d failed: %v", row.ID, err)
				continue
			}
			total++
		}
		if len(rows) < archiveColdBatch {
			break
		}
	}
	if total > 0 {
		log.Printf("[archive] cold-stored %d row(s) older than %d days", total, archiveColdAfterDays)
	}
}

// coldPreview keeps the first 120 runes inline so that 1–2 字关键词删除仍能命中
// 冷存行（trigram 索引要求至少 3 个字）。
func coldPreview(text string) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= 120 {
		return string(runes)
	}
	return string(runes[:120])
}

func writeColdArchive(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(file)
	if _, err := zw.Write([]byte(text)); err != nil {
		zw.Close()
		file.Close()
		os.Remove(tmp)
		return err
	}
	if err := zw.Close(); err != nil {
		file.Close()
		os.Remove(tmp)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
