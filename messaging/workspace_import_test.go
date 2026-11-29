package messaging

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeTestZip(t *testing.T, entries map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "demo.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNormalizeGitHubRepo(t *testing.T) {
	valid := map[string]string{
		"https://github.com/owner/repo":      "https://github.com/owner/repo",
		"https://github.com/owner/repo.git":  "https://github.com/owner/repo",
		"github.com/owner/repo/":             "https://github.com/owner/repo",
		"https://github.com/my-org/my_repo":  "https://github.com/my-org/my_repo",
		"https://github.com/owner/repo.name": "https://github.com/owner/repo.name",
	}
	for input, want := range valid {
		got, _, err := normalizeGitHubRepo(input)
		if err != nil || got != want {
			t.Errorf("normalizeGitHubRepo(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	invalid := []string{
		"http://github.com/owner/repo",
		"https://gitlab.com/owner/repo",
		"https://github.com/owner",
		"https://github.com/owner/repo/tree/main",
		"https://user@github.com/owner/repo",
		"https://github.com/owner/repo?x=1",
		"git@github.com:owner/repo.git",
	}
	for _, input := range invalid {
		if _, _, err := normalizeGitHubRepo(input); err == nil {
			t.Errorf("normalizeGitHubRepo(%q) should fail", input)
		}
	}
}

func TestImportProcessEnvExcludesSecrets(t *testing.T) {
	t.Setenv("WECLAW_TEST_API_KEY", "must-not-leak")
	env := strings.Join(importProcessEnv(), "\n")
	if strings.Contains(env, "must-not-leak") || strings.Contains(env, "WECLAW_TEST_API_KEY") {
		t.Fatalf("import environment leaked secrets: %s", env)
	}
}

func TestExtractZipArchiveRejectsSymlinkParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink permissions vary on Windows")
	}
	dest := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dest, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	archive := writeTestZip(t, map[string]string{"link/escaped.txt": "bad"})
	if _, _, err := extractZipArchive(context.Background(), archive, dest, workspaceMaxImportBytes); err == nil {
		t.Fatal("zip extraction through a symlink parent should fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("file escaped extraction root: %v", err)
	}
}

func TestExtractZipRejectsTraversalAndSymlinks(t *testing.T) {
	ctx := context.Background()

	badPath := writeTestZip(t, map[string]string{"../evil.txt": "x"})
	if _, _, err := extractZipArchive(ctx, badPath, t.TempDir(), workspaceMaxImportBytes); err == nil || !strings.Contains(err.Error(), "不安全路径") {
		t.Fatalf("traversal zip error = %v", err)
	}

	linkZip := filepath.Join(t.TempDir(), "link.zip")
	f, err := os.Create(linkZip)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	h := &zip.FileHeader{Name: "link"}
	h.SetMode(os.ModeSymlink | 0o777)
	w, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("/etc/passwd"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := extractZipArchive(ctx, linkZip, t.TempDir(), workspaceMaxImportBytes); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("symlink zip error = %v", err)
	}
}
