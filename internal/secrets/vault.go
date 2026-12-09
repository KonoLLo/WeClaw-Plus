package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const keyBytes = 32

// Vault encrypts account API keys with a local machine-bound key file. It is
// intentionally dependency-free so WeClaw remains a single binary.
type Vault struct {
	path string
	key  []byte
}

// Material is what the account_secrets table stores.
type Material struct {
	Nonce       []byte
	Ciphertext  []byte
	KeyVersion  int
	Fingerprint string
}

// Open loads an existing key or creates a 0600 key file.
func Open(dir string) (*Vault, error) {
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("无法定位用户目录：%w", err)
		}
		dir = filepath.Join(home, ".weclaw")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建密钥目录失败：%w", err)
	}
	path := filepath.Join(dir, "account-vault.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, keyBytes)
		if _, err := rand.Read(key); err != nil {
			return nil, fmt.Errorf("生成账号密钥主密钥失败：%w", err)
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			// Another opener won the creation race; use its key instead of
			// overwriting it with the independently generated key.
			key, err = readCompleteVaultKey(path)
			if err != nil {
				return nil, fmt.Errorf("读取账号密钥主密钥失败：%w", err)
			}
		} else if err != nil {
			return nil, fmt.Errorf("保存账号密钥主密钥失败：%w", err)
		} else {
			if _, err := file.Write(key); err != nil {
				_ = file.Close()
				return nil, fmt.Errorf("保存账号密钥主密钥失败：%w", err)
			}
			if err := file.Close(); err != nil {
				return nil, fmt.Errorf("保存账号密钥主密钥失败：%w", err)
			}
			_ = os.Chmod(path, 0o600)
		}
	} else if err != nil {
		return nil, fmt.Errorf("读取账号密钥主密钥失败：%w", err)
	} else if len(key) != keyBytes {
		key, err = readCompleteVaultKey(path)
		if err != nil {
			return nil, fmt.Errorf("读取账号密钥主密钥失败：%w", err)
		}
	}
	if len(key) != keyBytes {
		return nil, errors.New("账号密钥主密钥长度无效")
	}
	return &Vault{path: path, key: key}, nil
}

func readCompleteVaultKey(path string) ([]byte, error) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		key, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if len(key) == keyBytes {
			return key, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("账号密钥主密钥长度无效")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (v *Vault) Path() string {
	if v == nil {
		return ""
	}
	return v.path
}

func (v *Vault) Encrypt(accountID int64, providerID, apiKey string) (Material, error) {
	if v == nil || len(v.key) != keyBytes {
		return Material{}, errors.New("账号密钥库未初始化")
	}
	if accountID <= 0 {
		return Material{}, errors.New("账号编号无效")
	}
	if providerID == "" {
		return Material{}, errors.New("服务商编号不能为空")
	}
	if apiKey == "" {
		return Material{}, errors.New("API Key 不能为空")
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return Material{}, fmt.Errorf("初始化 API Key 加密失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return Material{}, fmt.Errorf("初始化 API Key 加密模式失败：%w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return Material{}, fmt.Errorf("生成 API Key 随机数失败：%w", err)
	}
	aad := aad(accountID, providerID, 1)
	ciphertext := gcm.Seal(nil, nonce, []byte(apiKey), aad)
	return Material{
		Nonce:       nonce,
		Ciphertext:  ciphertext,
		KeyVersion:  1,
		Fingerprint: v.Fingerprint(apiKey),
	}, nil
}

func (v *Vault) Decrypt(accountID int64, providerID string, material Material) (string, error) {
	if v == nil || len(v.key) != keyBytes {
		return "", errors.New("账号密钥库未初始化")
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return "", fmt.Errorf("解密 API Key 失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("解密 API Key 失败：%w", err)
	}
	version := material.KeyVersion
	if version == 0 {
		version = 1
	}
	plain, err := gcm.Open(nil, material.Nonce, material.Ciphertext, aad(accountID, providerID, version))
	if err != nil {
		return "", fmt.Errorf("解密 API Key 失败（密钥库或账号绑定可能已变更）：%w", err)
	}
	return string(plain), nil
}

// Fingerprint is keyed by the vault master key so the database can reject key
// reuse without storing a value that can be reversed independently.
func (v *Vault) Fingerprint(apiKey string) string {
	mac := hmac.New(sha256.New, v.key)
	_, _ = mac.Write([]byte(apiKey))
	return hex.EncodeToString(mac.Sum(nil))
}

func (v *Vault) FingerprintDisplay(fingerprint string) string {
	if len(fingerprint) <= 12 {
		return fingerprint
	}
	return fingerprint[:8] + "…" + fingerprint[len(fingerprint)-4:]
}

// Encode/Decode helpers keep CLI output and future exports simple.
func EncodeMaterial(material Material) (string, string, error) {
	nonce := base64.StdEncoding.EncodeToString(material.Nonce)
	cipherText := base64.StdEncoding.EncodeToString(material.Ciphertext)
	if nonce == "" || cipherText == "" {
		return "", "", errors.New("加密结果无效")
	}
	return nonce, cipherText, nil
}

func DecodeMaterial(nonce, cipherText string) (Material, error) {
	nonceBytes, err := base64.StdEncoding.DecodeString(nonce)
	if err != nil {
		return Material{}, err
	}
	cipherBytes, err := base64.StdEncoding.DecodeString(cipherText)
	if err != nil {
		return Material{}, err
	}
	return Material{Nonce: nonceBytes, Ciphertext: cipherBytes, KeyVersion: 1}, nil
}

func aad(accountID int64, providerID string, version int) []byte {
	return []byte(fmt.Sprintf("weclaw-account-vault-v%d|%d|%s", version, accountID, providerID))
}
