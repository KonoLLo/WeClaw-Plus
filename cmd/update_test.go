package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestReleaseAssetFilenamesPreferPlusAndKeepLegacyAlias(t *testing.T) {
	for _, test := range []struct {
		goos string
		want []string
	}{
		{goos: "linux", want: []string{"WeClaw-Plus_linux_amd64", "weclaw_linux_amd64"}},
		{goos: "windows", want: []string{"WeClaw-Plus_windows_amd64.exe", "weclaw_windows_amd64.exe"}},
	} {
		got := releaseAssetFilenames(test.goos, "amd64")
		if len(got) != len(test.want) || got[0] != test.want[0] || got[1] != test.want[1] {
			t.Fatalf("releaseAssetFilenames(%q)=%v, want %v", test.goos, got, test.want)
		}
	}
}

func TestVerifySHA256(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw")
	data := []byte("signed-binary")
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	expected := hex.EncodeToString(sum[:])
	if err := verifySHA256(path, expected); err != nil {
		t.Fatalf("valid checksum rejected: %v", err)
	}
	if err := verifySHA256(path, fmt.Sprintf("%064x", 0)); err == nil {
		t.Fatal("mismatched checksum accepted")
	}
}

func TestDownloadLimitedFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer server.Close()
	if _, err := downloadLimitedFile(server.URL, 5); err == nil {
		t.Fatal("oversized download was accepted")
	}
	path, err := downloadLimitedFile(server.URL, 20)
	if err != nil {
		t.Fatalf("small download failed: %v", err)
	}
	defer os.Remove(path)
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "0123456789" {
		t.Fatalf("downloaded data = %q err=%v", data, err)
	}
}

func TestDownloadChecksum(t *testing.T) {
	sum := sha256.Sum256([]byte("binary"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s  weclaw_linux_amd64\n", hex.EncodeToString(sum[:]))
	}))
	defer server.Close()
	got, err := downloadChecksum(server.URL)
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("checksum = %q err=%v", got, err)
	}
}

func TestBackupAndRestoreBinary(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "weclaw")
	if err := os.WriteFile(dst, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	backup, err := backupBinary(dst)
	if err != nil {
		t.Fatalf("backup failed: %v", err)
	}
	if err := os.WriteFile(dst, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := restoreBinary(backup, dst); err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "old" {
		t.Fatalf("restored data = %q err=%v", data, err)
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"1.2.9", "1.2.9", 0, true},
		{"v1.2.9", "1.2.9", 0, true},
		{"1.2.9", "v1.3.0", -1, true},
		{"1.3.0", "1.2.10", 1, true},
		{"1.2", "1.2.1", -1, true},
		{"dev", "1.3.0", 0, false},
		{"1.3.0", "1.3.0-rc1", 0, false},
	}
	for _, c := range cases {
		got, ok := compareVersions(c.a, c.b)
		if got != c.want || ok != c.ok {
			t.Errorf("compareVersions(%q,%q) = (%d,%v), want (%d,%v)", c.a, c.b, got, ok, c.want, c.ok)
		}
	}
}
