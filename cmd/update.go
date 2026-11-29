package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/spf13/cobra"
)

// githubRepo is this fork, not upstream: "weclaw upgrade" must never pull an
// official binary over the customized build.
const githubRepo = "KonoLLo/WeClaw-Plus"

func releaseAssetFilenames(goos, goarch string) []string {
	suffix := ""
	if goos == "windows" {
		suffix = ".exe"
	}
	return []string{
		fmt.Sprintf("WeClaw-Plus_%s_%s%s", goos, goarch, suffix),
		fmt.Sprintf("weclaw_%s_%s%s", goos, goarch, suffix),
	}
}

func init() {
	rootCmd.AddCommand(updateCmd)
	rootCmd.AddCommand(upgradeCmd)
	rootCmd.AddCommand(versionCmd)
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the current version",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Printf("weclaw %s (%s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
	},
}

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update weclaw to the latest version and restart",
	RunE:  runUpdate,
}

var upgradeCmd = &cobra.Command{
	Use:   "upgrade",
	Short: "Update weclaw to the latest version and restart (alias for update)",
	RunE:  runUpdate,
}

func runUpdate(cmd *cobra.Command, args []string) error {
	// 1. Get latest version
	fmt.Println("Checking for updates...")
	latest, err := getLatestVersion()
	if err != nil {
		return fmt.Errorf("failed to check latest version: %w", err)
	}

	if cmp, ok := compareVersions(Version, latest); ok {
		if cmp == 0 {
			fmt.Printf("Already up to date (%s)\n", Version)
			return nil
		}
		if cmp > 0 {
			fmt.Printf("Local build %s is newer than latest release %s, nothing to do\n", Version, latest)
			return nil
		}
	} else if latest == Version {
		fmt.Printf("Already up to date (%s)\n", Version)
		return nil
	}

	fmt.Printf("Current: %s -> Latest: %s (github.com/%s)\n", Version, latest, githubRepo)

	// 2. Download new binary. Prefer the WeClaw-Plus asset name and fall back
	// to the legacy name so old releases and old clients keep upgrading.
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	var (
		tmpFile string
		url     string
		lastErr error
	)
	for _, filename := range releaseAssetFilenames(goos, goarch) {
		url = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", githubRepo, latest, filename)
		fmt.Printf("Downloading %s...\n", url)
		tmpFile, err = downloadFile(url)
		if err != nil {
			lastErr = err
			continue
		}
		expected, checksumErr := downloadChecksum(url + ".sha256")
		if checksumErr != nil {
			_ = os.Remove(tmpFile)
			tmpFile = ""
			lastErr = checksumErr
			continue
		}
		if err := verifySHA256(tmpFile, expected); err != nil {
			_ = os.Remove(tmpFile)
			return fmt.Errorf("update refused: %w", err)
		}
		break
	}
	if tmpFile == "" {
		return fmt.Errorf("download failed: %w", lastErr)
	}
	defer os.Remove(tmpFile)

	// 3. Back up and replace current binary
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find executable: %w", err)
	}
	// Resolve symlinks
	if resolved, err := resolveSymlink(exePath); err == nil {
		exePath = resolved
	}
	backupPath, err := backupBinary(exePath)
	if err != nil {
		return fmt.Errorf("backup current binary: %w", err)
	}

	pid, pidErr := readPid()
	backgroundRunning := pidErr == nil && processExists(pid)
	if backgroundRunning && !processMatchesExecutable(pid, exePath) {
		return fmt.Errorf("PID 文件中的进程 %d 不属于当前 weclaw，已取消替换", pid)
	}
	systemdRunning := false
	if !backgroundRunning && runtime.GOOS == "linux" {
		var stopErr error
		systemdRunning, stopErr = stopSystemdService()
		if stopErr != nil {
			return fmt.Errorf("stop weclaw.service: %w", stopErr)
		}
	}
	if backgroundRunning {
		fmt.Println("Stopping old process...")
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Signal(os.Interrupt)
		}
		for i := 0; i < 20; i++ {
			if !processExists(pid) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if processExists(pid) {
			return fmt.Errorf("旧进程 %d 未停止，已取消升级", pid)
		}
		_ = os.Remove(pidFile())
	}

	dbBackup, err := backupDatabase()
	if err != nil {
		_ = resumeService(backgroundRunning, systemdRunning)
		return fmt.Errorf("backup database failed: %w", err)
	}
	if dbBackup != "" {
		fmt.Printf("Database backup: %s\n", dbBackup)
	}
	if err := replaceBinary(tmpFile, exePath); err != nil {
		_ = resumeService(backgroundRunning, systemdRunning)
		return fmt.Errorf("replace binary: %w", err)
	}

	// Clear macOS quarantine/provenance attributes to avoid Gatekeeper killing the binary
	if runtime.GOOS == "darwin" {
		exec.Command("xattr", "-d", "com.apple.quarantine", exePath).Run()
		exec.Command("xattr", "-d", "com.apple.provenance", exePath).Run()
	}

	fmt.Printf("Updated to %s (backup: %s)\n", latest, backupPath)

	// 4. Start the replaced binary and roll back when it fails.
	if backgroundRunning {
		fmt.Println("Starting new version...")
		if err := runDaemon(); err != nil {
			return rollbackUpdate(backupPath, dbBackup, exePath, false, err)
		}
		if !waitForDaemon(15 * time.Second) {
			return rollbackUpdate(backupPath, dbBackup, exePath, false, fmt.Errorf("new daemon did not stay running"))
		}
	} else if systemdRunning {
		fmt.Println("Starting weclaw.service...")
		if err := startSystemdService(); err != nil {
			return rollbackUpdate(backupPath, dbBackup, exePath, true, err)
		}
		if !waitForSystemdActive(15 * time.Second) {
			return rollbackUpdate(backupPath, dbBackup, exePath, true, fmt.Errorf("weclaw.service did not become active"))
		}
	} else {
		fmt.Println("Update complete. Run 'weclaw start' to start.")
	}

	return nil
}

func rollbackUpdate(backupPath, dbBackup, exePath string, systemd bool, cause error) error {
	log.Printf("update rollback: %v", cause)
	if systemd {
		_ = exec.Command("systemctl", "stop", "weclaw").Run()
	}
	stopAllWeclaw()

	dbPath, dbErr := store.DefaultDBPath()
	databaseChanged := true
	if dbErr == nil {
		if changed, err := databaseChangedSinceBackup(dbBackup, dbPath); err == nil {
			databaseChanged = changed
		} else {
			log.Printf("update rollback: cannot verify database state, preserving current database: %v", err)
		}
	}
	if databaseChanged {
		log.Printf("update rollback: database changed after backup; keeping new binary and data")
		if systemd {
			_ = exec.Command("systemctl", "start", "weclaw").Run()
		} else {
			_ = runDaemon()
		}
		return fmt.Errorf("update failed (%v); automatic binary rollback skipped to avoid losing new data, current database and new binary were kept", cause)
	}

	if err := restoreBinary(backupPath, exePath); err != nil {
		return fmt.Errorf("update failed (%v), rollback also failed: %w", cause, err)
	}
	if systemd {
		if err := exec.Command("systemctl", "start", "weclaw").Run(); err != nil {
			return fmt.Errorf("update failed (%v), restored binary but service start failed: %w", cause, err)
		}
	} else if err := runDaemon(); err != nil {
		return fmt.Errorf("update failed (%v), restored binary but daemon start failed: %w", cause, err)
	}
	return fmt.Errorf("update failed and was rolled back: %w", cause)
}

func waitForSystemdActive(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, err := exec.Command("systemctl", "is-active", "weclaw").Output()
		if err == nil && strings.TrimSpace(string(out)) == "active" {
			time.Sleep(2 * time.Second)
			out, err = exec.Command("systemctl", "is-active", "weclaw").Output()
			return err == nil && strings.TrimSpace(string(out)) == "active" && waitForHealthyAPI(timeout)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func waitForDaemon(timeout time.Duration) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pid, err := readPid(); err == nil && processMatchesExecutable(pid, exe) {
			time.Sleep(2 * time.Second)
			newPID, err := readPid()
			return err == nil && processMatchesExecutable(newPID, exe) && waitForHealthyAPI(timeout)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func waitForHealthyAPI(timeout time.Duration) bool {
	addr := "127.0.0.1:18011"
	if cfg, err := config.Load(); err == nil && strings.TrimSpace(cfg.APIAddr) != "" {
		addr = strings.TrimSpace(cfg.APIAddr)
	}
	if strings.TrimSpace(apiAddrFlag) != "" {
		addr = strings.TrimSpace(apiAddrFlag)
	}
	addr = strings.Replace(addr, "0.0.0.0:", "127.0.0.1:", 1)
	addr = strings.Replace(addr, "[::]:", "[::1]:", 1)
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://" + addr + "/health")
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 16))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == "ok" {
				return true
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// compareVersions compares dotted numeric versions with an optional leading
// "v". It reports false when either side is not numeric, so callers can fall
// back to plain string comparison.
func compareVersions(a, b string) (int, bool) {
	parse := func(s string) ([3]int, bool) {
		s = strings.TrimPrefix(strings.TrimSpace(s), "v")
		var out [3]int
		parts := strings.Split(s, ".")
		if len(parts) == 0 || len(parts) > 3 {
			return out, false
		}
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				return out, false
			}
			out[i] = n
		}
		return out, true
	}
	av, ok := parse(a)
	if !ok {
		return 0, false
	}
	bv, ok := parse(b)
	if !ok {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if av[i] != bv[i] {
			if av[i] < bv[i] {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

func stopSystemdService() (bool, error) {
	out, err := exec.Command("systemctl", "is-active", "weclaw").Output()
	if err != nil || strings.TrimSpace(string(out)) != "active" {
		return false, nil
	}
	if err := exec.Command("systemctl", "stop", "weclaw").Run(); err != nil {
		return true, fmt.Errorf("stop weclaw.service: %w", err)
	}
	return true, nil
}

func startSystemdService() error {
	cmd := exec.Command("systemctl", "start", "weclaw")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("start weclaw.service: %w", err)
	}
	return nil
}

func resumeService(background, systemd bool) error {
	if background {
		return runDaemon()
	}
	if systemd {
		return startSystemdService()
	}
	return nil
}

// restartSystemdService reports whether a running unit was found and whether
// its restart succeeded. A failed restart must trigger rollback, not be treated
// as "service not managed".
func restartSystemdService() (bool, error) {
	out, err := exec.Command("systemctl", "is-active", "weclaw").Output()
	if err != nil || strings.TrimSpace(string(out)) != "active" {
		return false, nil
	}
	fmt.Println("Restarting weclaw service...")
	cmd := exec.Command("systemctl", "restart", "weclaw")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return true, fmt.Errorf("restart weclaw.service: %w", err)
	}
	return true, nil
}

func getLatestVersion() (string, error) {
	// Use HTTP redirect instead of API to avoid rate limits
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(fmt.Sprintf("https://github.com/%s/releases/latest", githubRepo))
	if err != nil {
		return "", err
	}
	resp.Body.Close()

	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("no redirect from GitHub releases/latest")
	}
	parts := strings.Split(loc, "/tag/")
	if len(parts) != 2 || parts[1] == "" {
		return "", fmt.Errorf("unexpected redirect URL: %s", loc)
	}
	return parts[1], nil
}

const maxUpdateBinaryBytes = 128 << 20

func downloadFile(rawURL string) (string, error) {
	return downloadLimitedFile(rawURL, maxUpdateBinaryBytes)
}

func downloadLimitedFile(rawURL string, maxBytes int64) (string, error) {
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(rawURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	tmp, err := os.CreateTemp("", "weclaw-update-*")
	if err != nil {
		return "", err
	}
	cleanup := func() {
		tmp.Close()
		os.Remove(tmp.Name())
	}
	if _, err := io.Copy(tmp, io.LimitReader(resp.Body, maxBytes+1)); err != nil {
		cleanup()
		return "", err
	}
	info, err := tmp.Stat()
	if err != nil {
		cleanup()
		return "", err
	}
	if info.Size() > maxBytes {
		cleanup()
		return "", fmt.Errorf("下载文件超过 %d 字节", maxBytes)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

func downloadChecksum(rawURL string) (string, error) {
	path, err := downloadLimitedFile(rawURL, 4096)
	if err != nil {
		return "", err
	}
	defer os.Remove(path)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return "", fmt.Errorf("校验文件为空")
	}
	expected := strings.ToLower(fields[0])
	decoded, err := hex.DecodeString(expected)
	if err != nil || len(decoded) != sha256.Size {
		return "", fmt.Errorf("校验文件不是有效的 SHA256")
	}
	return expected, nil
}

func verifySHA256(path, expected string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != strings.ToLower(expected) {
		return fmt.Errorf("SHA256 不匹配：期望 %s，实际 %s", expected, actual)
	}
	return nil
}

func backupBinary(dst string) (string, error) {
	backup := dst + ".bak-" + time.Now().Format("20060102-150405")
	if err := copyFile(dst, backup, 0o755); err != nil {
		return "", err
	}
	return backup, nil
}

func restoreBinary(backup, dst string) error {
	if runtime.GOOS == "windows" {
		old := dst + ".rollback-old"
		_ = os.Remove(old)
		if err := os.Rename(dst, old); err != nil {
			return err
		}
		if err := copyFile(backup, dst, 0o755); err != nil {
			_ = os.Rename(old, dst)
			return err
		}
		return nil
	}
	return copyFile(backup, dst, 0o755)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".weclaw-copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

func replaceBinary(src, dst string) error {
	if runtime.GOOS == "windows" {
		old := dst + ".old"
		_ = os.Remove(old)
		if err := os.Rename(dst, old); err != nil {
			return fmt.Errorf("cannot move old binary aside: %w", err)
		}
		if err := copyFile(src, dst, 0o755); err != nil {
			_ = os.Rename(old, dst)
			return fmt.Errorf("cannot install new binary: %w", err)
		}
		return nil
	}
	return copyFile(src, dst, 0o755)
}

func resolveSymlink(path string) (string, error) {
	for {
		target, err := os.Readlink(path)
		if err != nil {
			return path, nil
		}
		if !strings.HasPrefix(target, "/") {
			// Relative symlink
			dir := path[:strings.LastIndex(path, "/")+1]
			target = dir + target
		}
		path = target
	}
}
