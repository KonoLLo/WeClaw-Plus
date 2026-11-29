package messaging

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func lastVoiceDir(userID string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	sum := sha256.Sum256([]byte(userID))
	return filepath.Join(home, ".weclaw", "tts", fmt.Sprintf("%x", sum[:12]))
}

// SaveLastVoice keeps the most recent clip for one scoped account user.
func SaveLastVoice(userID string, mp3 []byte, text string) (string, error) {
	return SaveLastVoiceWithStorage(userID, mp3, text, nil)
}

func SaveLastVoiceWithStorage(userID string, mp3 []byte, text string, manager *storage.Manager) (string, error) {
	dir := lastVoiceDir(userID)
	accountID, _, parseErr := store.ParseScopedUserID(userID)
	if manager != nil && parseErr == nil && accountID > 0 {
		sum := sha256.Sum256([]byte(userID))
		dir = filepath.Join(manager.AccountRoot(accountID), "files", "tts", fmt.Sprintf("%x", sum[:12]))
	}
	write := func() error {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		path := filepath.Join(dir, "voice.mp3")
		if err := os.WriteFile(path, mp3, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "voice.txt"), []byte(time.Now().Format(time.RFC3339)+"\n"+text+"\n"), 0o600); err != nil {
			_ = os.Remove(path)
			return err
		}
		if manager != nil && parseErr == nil && accountID > 0 {
			if err := chownGeneratedAccountFile(accountID, path); err != nil {
				return err
			}
			if err := chownGeneratedAccountFile(accountID, filepath.Join(dir, "voice.txt")); err != nil {
				return err
			}
		}
		return nil
	}
	if manager != nil && parseErr == nil && accountID > 0 {
		if err := manager.WriteWithQuota(accountID, int64(len(mp3))+8192, write); err != nil {
			return "", err
		}
	} else if err := write(); err != nil {
		return "", err
	}
	return filepath.Join(dir, "voice.mp3"), nil
}

func LastVoicePath(userID string) string {
	return filepath.Join(lastVoiceDir(userID), "voice.mp3")
}
