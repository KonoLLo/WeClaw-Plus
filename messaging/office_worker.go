package messaging

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	officeWorkerStartTimeout  = 20 * time.Second
	officeWorkerRetryInterval = time.Minute
	officeWorkerMaxBackoff    = 16 * time.Minute
	officeWorkerMaxResponse   = 64 << 20
)

var errOfficeWorkerSkipped = errors.New("office worker unavailable")

// officeWorker is the resident sidecar process. It only accepts inline file
// bytes, so it never touches account directories itself: path resolution and
// output creation stay in Go where the file handles are verified.
type officeWorker struct {
	port   int
	token  string
	client *http.Client
	cmd    *exec.Cmd
	done   chan struct{}
}

type officeWorkerHost struct {
	mu       sync.Mutex
	worker   *officeWorker
	nextTry  time.Time
	failures int
}

func newOfficeWorkerHost() *officeWorkerHost {
	return &officeWorkerHost{}
}

func (h *officeWorkerHost) acquire(python, script string) (*officeWorker, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if w := h.worker; w != nil {
		if w.alive() {
			return w, nil
		}
		w.stop()
		h.worker = nil
	}
	if !h.nextTry.IsZero() && time.Now().Before(h.nextTry) {
		return nil, errOfficeWorkerSkipped
	}
	w, err := startOfficeWorker(python, script)
	if err != nil {
		h.failures++
		backoff := officeWorkerBackoff(h.failures)
		h.nextTry = time.Now().Add(backoff)
		log.Printf("[office] worker start failed (%d in a row), retry in %s: %v", h.failures, backoff, err)
		return nil, err
	}
	h.failures = 0
	h.nextTry = time.Time{}
	h.worker = w
	return w, nil
}

// officeWorkerBackoff 限制连续失败的重启频率：1→2→4→8→16 分钟封顶，
// 成功后清零；不设永久停用，避免一次环境故障把 Office 功能整个关掉。
func officeWorkerBackoff(failures int) time.Duration {
	if failures <= 1 {
		return officeWorkerRetryInterval
	}
	backoff := officeWorkerRetryInterval
	for i := 1; i < failures; i++ {
		if backoff >= officeWorkerMaxBackoff/2 {
			return officeWorkerMaxBackoff
		}
		backoff *= 2
	}
	if backoff > officeWorkerMaxBackoff {
		return officeWorkerMaxBackoff
	}
	return backoff
}

func (h *officeWorkerHost) discard(w *officeWorker) {
	h.mu.Lock()
	if h.worker == w {
		h.worker = nil
	}
	h.mu.Unlock()
	w.stop()
}

func startOfficeWorker(python, script string) (*officeWorker, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	rawToken := make([]byte, 16)
	if _, err := rand.Read(rawToken); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(rawToken)

	// The token travels through the environment: /proc/<pid>/cmdline is world
	// readable, so passing it as an argument would hand local users write access.
	cmd := exec.Command(python, script, "--serve", strconv.Itoa(port))
	cmd.Env = append(os.Environ(), "WECLAW_OFFICE_TOKEN="+token)
	cmd.Stdout = io.Discard
	var stderr bytes.Buffer
	cmd.Stderr = &officeLimitWriter{writer: &stderr, remaining: 8 << 10}
	w := &officeWorker{
		port: port, token: token, cmd: cmd, done: make(chan struct{}),
		client: &http.Client{},
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	safego.SafeGo("office_worker:startOfficeWorker", func() {
		_ = cmd.Wait()
		close(w.done)
	})

	deadline := time.Now().Add(officeWorkerStartTimeout)
	for {
		if w.health(2 * time.Second) {
			log.Printf("[office] worker ready on 127.0.0.1:%d", port)
			return w, nil
		}
		select {
		case <-w.done:
			return nil, fmt.Errorf("Office 常驻进程启动失败：%s", strings.TrimSpace(stderr.String()))
		default:
		}
		if time.Now().After(deadline) {
			w.stop()
			return nil, fmt.Errorf("Office 常驻进程启动超时：%s", strings.TrimSpace(stderr.String()))
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func (w *officeWorker) alive() bool {
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

func (w *officeWorker) stop() {
	if w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
	}
}

func (w *officeWorker) health(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/health", w.port), nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-Office-Token", w.token)
	resp, err := w.client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (w *officeWorker) run(ctx context.Context, request map[string]any) ([]byte, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/run", w.port), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Office-Token", w.token)
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, officeWorkerMaxResponse))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Office 常驻进程返回状态 %d", resp.StatusCode)
	}
	return data, nil
}
