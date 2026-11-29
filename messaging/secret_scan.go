package messaging

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	secretScanMaxFileBytes = int64(1 << 20)
	secretScanMaxTotal     = int64(20 << 20)
)

var secretContentPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bghp_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
}

func secretFileNameHit(name string) bool {
	lower := strings.ToLower(name)
	base := filepath.Base(lower)
	switch base {
	case ".env", ".npmrc", ".pypirc", "id_rsa", "id_ed25519", "credentials", "credentials.json":
		return true
	}
	if strings.HasPrefix(base, ".env.") {
		return true
	}
	return strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key")
}

var secretQuarantineBase = mustWeClawHome

func scanAndQuarantineSecrets(root, userID string) ([]string, error) {
	quarantineRoot := ""
	var quarantined []string
	var scanned int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if skipPackDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		hit := secretFileNameHit(entry.Name())
		if !hit && info.Size() <= secretScanMaxFileBytes && scanned < secretScanMaxTotal {
			scanned += info.Size()
			data, err := readSmallTextFile(path, info.Size())
			if err == nil {
				for _, pattern := range secretContentPatterns {
					if pattern.Match(data) {
						hit = true
						break
					}
				}
			}
		}
		if !hit {
			return nil
		}
		if quarantineRoot == "" {
			sum := sha256.Sum256([]byte(userID))
			quarantineRoot = filepath.Join(secretQuarantineBase(), "quarantine", fmt.Sprintf("%x", sum[:6]), time.Now().Format("20060102-150405"))
			if err := os.MkdirAll(quarantineRoot, 0o700); err != nil {
				return fmt.Errorf("创建隔离目录失败：%w", err)
			}
		}
		dest := filepath.Join(quarantineRoot, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		if err := copyFilePrivate(path, dest); err != nil {
			return fmt.Errorf("隔离 %s 失败：%w", rel, err)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("移除待隔离文件 %s 失败：%w", rel, err)
		}
		quarantined = append(quarantined, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(quarantined)
	return quarantined, nil
}

func readSmallTextFile(path string, size int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, size))
	if err != nil {
		return nil, err
	}
	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	if strings.ContainsRune(string(head), 0) || !utf8.Valid(head) {
		return nil, fmt.Errorf("binary")
	}
	return data, nil
}

func copyFilePrivate(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func mustWeClawHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), ".weclaw")
	}
	return filepath.Join(home, ".weclaw")
}
