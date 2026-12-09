package secrets

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestVaultRoundTripAndAccountBinding(t *testing.T) {
	v, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	material, err := v.Encrypt(2, "gemini", "sk-test-123")
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.Decrypt(2, "gemini", material)
	if err != nil || got != "sk-test-123" {
		t.Fatalf("decrypt=%q err=%v", got, err)
	}
	if _, err := v.Decrypt(3, "gemini", material); err == nil {
		t.Fatal("ciphertext must be bound to account")
	}
	if _, err := v.Decrypt(2, "openai", material); err == nil {
		t.Fatal("ciphertext must be bound to provider")
	}
}

func TestVaultConcurrentOpenUsesSameKey(t *testing.T) {
	dir := t.TempDir()
	const openers = 32
	vaults := make([]*Vault, openers)
	errs := make([]error, openers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range vaults {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			vaults[i], errs[i] = Open(dir)
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("Open %d: %v", i, err)
		}
	}
	material, err := vaults[0].Encrypt(2, "gemini", "sk-concurrent")
	if err != nil {
		t.Fatal(err)
	}
	wantFingerprint := vaults[0].Fingerprint("sk-concurrent")
	for i, v := range vaults {
		got, err := v.Decrypt(2, "gemini", material)
		if err != nil || got != "sk-concurrent" {
			t.Fatalf("vault %d decrypt=%q err=%v", i, got, err)
		}
		if got := v.Fingerprint("sk-concurrent"); got != wantFingerprint {
			t.Fatalf("vault %d fingerprint differs from the creator's", i)
		}
	}
	info, err := os.Stat(vaults[0].Path())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("key file permissions=%o, want 600", info.Mode().Perm())
	}
}

func TestVaultReopensAndFingerprintStable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "weclaw")
	first, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	left := first.Fingerprint("sk-same")
	right := second.Fingerprint("sk-same")
	if left != right {
		t.Fatalf("fingerprint changed: %s != %s", left, right)
	}
	if first.FingerprintDisplay(left) == left {
		t.Fatal("display fingerprint should not expose full hash")
	}
}
