package messaging

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/concurrency"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

//go:embed office_sidecar.py
var officeSidecarScript []byte

type officeLimitWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *officeLimitWriter) Write(data []byte) (int, error) {
	length := len(data)
	if int64(length) > w.remaining {
		data = data[:w.remaining]
	}
	n, err := w.writer.Write(data)
	w.remaining -= int64(n)
	return length, err
}

type OfficeEditor struct {
	cfg        config.OfficeConfig
	roots      []string
	storage    *storage.Manager
	initMu     *sync.Mutex
	pathLocks  *sync.Map
	ready      bool
	python     string
	scriptPath string
	workerHost *officeWorkerHost
}

var defaultOfficeStorage = struct {
	sync.RWMutex
	manager *storage.Manager
}{}

func setDefaultOfficeStorageManager(manager *storage.Manager) {
	defaultOfficeStorage.Lock()
	defaultOfficeStorage.manager = manager
	defaultOfficeStorage.Unlock()
}

func (e *OfficeEditor) AddRoots(roots ...string) {
	if e == nil {
		return
	}
	e.initMu.Lock()
	e.roots = append(e.roots, roots...)
	e.initMu.Unlock()
	log.Printf("[office] added allowed roots=%v", roots)
}

func (e *OfficeEditor) allowedRoots() []string {
	e.initMu.Lock()
	defer e.initMu.Unlock()
	return append([]string(nil), e.roots...)
}

func (e *OfficeEditor) SetStorageManager(manager *storage.Manager) {
	if e == nil {
		return
	}
	e.initMu.Lock()
	e.storage = manager
	e.initMu.Unlock()
}

func (e *OfficeEditor) storageManager() *storage.Manager {
	if e == nil {
		return nil
	}
	e.initMu.Lock()
	manager := e.storage
	e.initMu.Unlock()
	if manager != nil {
		return manager
	}
	defaultOfficeStorage.RLock()
	manager = defaultOfficeStorage.manager
	defaultOfficeStorage.RUnlock()
	return manager
}

func (e *OfficeEditor) checkQuota(ctx context.Context) error {
	manager := e.storageManager()
	if manager == nil {
		return nil
	}
	userID := agent.QuotaUserIDFromContext(ctx)
	accountID, _, err := store.ParseScopedUserID(userID)
	if err != nil {
		return wrapQuotaError(fmt.Errorf("无法确定 Office 操作所属账号：%w", err))
	}
	return wrapQuotaError(manager.CheckWrite(accountID, 0))
}

func NewOfficeEditor(cfg config.OfficeConfig, roots []string) (*OfficeEditor, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.MaxFileMB <= 0 {
		cfg.MaxFileMB = 20
	}
	if cfg.VenvDir == "" {
		if runtime.GOOS == "windows" {
			cfg.VenvDir = filepath.Join(os.Getenv("LOCALAPPDATA"), "WeClaw", "office-venv")
		} else {
			cfg.VenvDir = "/opt/weclaw-office-venv"
		}
	}
	if cfg.Python == "" {
		if runtime.GOOS == "windows" {
			cfg.Python = "python"
		} else {
			cfg.Python = "python3"
		}
	}
	if cfg.Worker == nil {
		enabled := runtime.GOOS != "windows"
		cfg.Worker = &enabled
	}
	return &OfficeEditor{cfg: cfg, roots: roots, initMu: &sync.Mutex{}, pathLocks: &sync.Map{}, workerHost: newOfficeWorkerHost()}, nil
}

func (e *OfficeEditor) workerMode() bool {
	return e.workerHost != nil && e.cfg.Worker != nil && *e.cfg.Worker
}

func (e *OfficeEditor) ForRoots(roots []string) *OfficeEditor {
	if e == nil {
		return nil
	}
	e.initMu.Lock()
	defer e.initMu.Unlock()
	return &OfficeEditor{
		cfg: e.cfg, roots: append([]string(nil), roots...), storage: e.storage, ready: e.ready,
		initMu: e.initMu, pathLocks: e.pathLocks,
		python: e.python, scriptPath: e.scriptPath, workerHost: e.workerHost,
	}
}

func (e *OfficeEditor) EnsureReady() error {
	e.initMu.Lock()
	defer e.initMu.Unlock()
	if e.ready {
		return nil
	}
	if err := os.MkdirAll(e.cfg.VenvDir, 0o700); err != nil {
		return err
	}
	createCtx, cancelCreate := context.WithTimeout(context.Background(), 3*time.Minute)
	create := exec.CommandContext(createCtx, e.cfg.Python, "-m", "venv", e.cfg.VenvDir)
	create.WaitDelay = 3 * time.Second
	var createOutput bytes.Buffer
	create.Stdout = &officeLimitWriter{writer: &createOutput, remaining: 64 << 10}
	create.Stderr = &officeLimitWriter{writer: &createOutput, remaining: 64 << 10}
	if err := create.Run(); err != nil {
		cancelCreate()
		return fmt.Errorf("创建 Office venv 失败：%v %s", err, strings.TrimSpace(createOutput.String()))
	}
	cancelCreate()
	python := filepath.Join(e.cfg.VenvDir, "bin", "python")
	if runtime.GOOS == "windows" {
		python = filepath.Join(e.cfg.VenvDir, "Scripts", "python.exe")
	}
	installCtx, cancelInstall := context.WithTimeout(context.Background(), 5*time.Minute)
	install := exec.CommandContext(installCtx, python, "-m", "pip", "install", "--disable-pip-version-check", "openpyxl", "python-docx")
	install.WaitDelay = 3 * time.Second
	var installOutput bytes.Buffer
	install.Stdout = &officeLimitWriter{writer: &installOutput, remaining: 64 << 10}
	install.Stderr = &officeLimitWriter{writer: &installOutput, remaining: 64 << 10}
	if err := install.Run(); err != nil {
		cancelInstall()
		return fmt.Errorf("安装 Office 依赖失败：%v %s", err, strings.TrimSpace(installOutput.String()))
	}
	cancelInstall()
	script := filepath.Join(e.cfg.VenvDir, "office_sidecar.py")
	if err := os.WriteFile(script, officeSidecarScript, 0o600); err != nil {
		return err
	}
	e.python = python
	e.scriptPath = script
	e.ready = true
	return nil
}

func (e *OfficeEditor) resolvePath(path string, mustExist bool) (string, string, string, error) {
	if strings.TrimSpace(path) == "" {
		return "", "", "", fmt.Errorf("文件路径为空")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", "", err
	}
	candidate := abs
	if mustExist {
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", "", "", err
		}
		candidate = real
	} else {
		parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
		if err != nil {
			return "", "", "", err
		}
		candidate = filepath.Join(parent, filepath.Base(abs))
	}
	for _, root := range e.allowedRoots() {
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(realRoot, candidate)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return realRoot, rel, candidate, nil
		}
	}
	return "", "", "", fmt.Errorf("文件不在允许的 Office 目录内")
}

func openOfficeInput(root, rel string) (*os.File, error) {
	rootHandle, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer rootHandle.Close()
	info, err := rootHandle.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("不是普通 Office 文件")
	}
	file, err := rootHandle.Open(rel)
	if err != nil {
		return nil, err
	}
	openedInfo, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		file.Close()
		return nil, fmt.Errorf("Office 文件在读取前发生变化")
	}
	return file, nil
}

func (e *OfficeEditor) OfficeInspect(ctx context.Context, path string) (string, error) {
	root, rel, path, err := e.resolvePath(path, true)
	if err != nil {
		return "", err
	}
	input, err := openOfficeInput(root, rel)
	if err != nil {
		return "", err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > int64(e.cfg.MaxFileMB)<<20 {
		return "", fmt.Errorf("文件超过 %dMB", e.cfg.MaxFileMB)
	}
	if e.workerMode() {
		raw, err := io.ReadAll(io.LimitReader(input, info.Size()+1))
		if err != nil {
			return "", err
		}
		return e.run(ctx, map[string]any{
			"action": "inspect", "path": path,
			"data": base64.StdEncoding.EncodeToString(raw),
		})
	}
	request := map[string]any{"action": "inspect", "path": path}
	var files []*os.File
	if runtime.GOOS != "windows" {
		request["input_fd"] = 3
		files = append(files, input)
	}
	return e.run(ctx, request, files...)
}

func assignOfficeOutput(ctx context.Context, path string) error {
	userID := agent.QuotaUserIDFromContext(ctx)
	if userID == "" {
		return nil
	}
	accountID, _, err := store.ParseScopedUserID(userID)
	if err != nil {
		return fmt.Errorf("无法确定 Office 输出所属账号：%w", err)
	}
	return chownGeneratedAccountFile(accountID, path)
}

func (e *OfficeEditor) OfficeApplyEdits(ctx context.Context, path, output string, edits []map[string]any) (string, error) {
	inputRoot, inputRel, path, err := e.resolvePath(path, true)
	if err != nil {
		return "", err
	}
	input, err := openOfficeInput(inputRoot, inputRel)
	if err != nil {
		return "", err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > int64(e.cfg.MaxFileMB)<<20 {
		return "", fmt.Errorf("文件超过 %dMB", e.cfg.MaxFileMB)
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".xlsm" && !e.cfg.AllowXlsmWrite {
		return "", fmt.Errorf("默认不允许写回 .xlsm")
	}
	if ext == ".docm" && !e.cfg.AllowDocmWrite {
		return "", fmt.Errorf("默认不允许写回 .docm")
	}
	if output == "" {
		output = strings.TrimSuffix(path, ext) + "_修改后" + ext
	} else if !filepath.IsAbs(output) {
		output = filepath.Join(filepath.Dir(path), output)
	}
	outputRoot, outputRel, output, err := e.resolvePath(output, false)
	if err != nil {
		return "", err
	}
	if output == path {
		return "", fmt.Errorf("不能覆盖原文件")
	}
	if err := e.checkQuota(ctx); err != nil {
		return "", err
	}
	lock, _ := e.pathLocks.LoadOrStore(output, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	if e.workerMode() {
		inputBytes, err := io.ReadAll(io.LimitReader(input, info.Size()+1))
		if err != nil {
			return "", err
		}
		raw, err := e.dispatch(ctx, map[string]any{
			"action": "apply", "path": path, "edits": edits,
			"data": base64.StdEncoding.EncodeToString(inputBytes),
		})
		if err != nil {
			return "", err
		}
		response, err := decodeOfficeResponse(raw)
		if err != nil {
			return "", err
		}
		if !response.OK {
			return "", fmt.Errorf("Office 编辑失败：%s", response.Error)
		}
		result, err := base64.StdEncoding.DecodeString(response.Data)
		if err != nil || len(result) == 0 {
			return "", fmt.Errorf("Office 处理进程没有返回结果文件")
		}
		if err := writeOfficeOutput(outputRoot, outputRel, result); err != nil {
			return "", err
		}
		if err := assignOfficeOutput(ctx, output); err != nil {
			_ = os.Remove(output)
			return "", err
		}
		return "[[office-file:" + output + "]]", nil
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Lstat(output); err == nil {
			return "", fmt.Errorf("输出文件已存在，请换一个文件名")
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if _, err := e.run(ctx, map[string]any{"action": "apply", "path": path, "output": output, "edits": edits}); err != nil {
			_ = os.Remove(output)
			return "", err
		}
		if err := assignOfficeOutput(ctx, output); err != nil {
			_ = os.Remove(output)
			return "", err
		}
		return "[[office-file:" + output + "]]", nil
	}
	rootHandle, err := os.OpenRoot(outputRoot)
	if err != nil {
		return "", err
	}
	defer rootHandle.Close()
	if _, err := rootHandle.Lstat(outputRel); err == nil {
		return "", fmt.Errorf("输出文件已存在，请换一个文件名")
	} else if !os.IsNotExist(err) {
		return "", err
	}
	outputFile, err := rootHandle.OpenFile(outputRel, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := e.run(ctx, map[string]any{
		"action": "apply", "path": path, "output": output, "input_fd": 3, "output_fd": 4, "edits": edits,
	}, input, outputFile); err != nil {
		outputFile.Close()
		_ = rootHandle.Remove(outputRel)
		return "", err
	}
	if err := outputFile.Close(); err != nil {
		_ = rootHandle.Remove(outputRel)
		return "", err
	}
	if err := assignOfficeOutput(ctx, output); err != nil {
		_ = rootHandle.Remove(outputRel)
		return "", err
	}
	return "[[office-file:" + output + "]]", nil
}

type officeResponse struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error"`
	Result any    `json:"result"`
	Data   string `json:"data"`
}

func decodeOfficeResponse(raw []byte) (*officeResponse, error) {
	var response officeResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("Office 处理进程返回无效：%v", err)
	}
	return &response, nil
}

func writeOfficeOutput(root, rel string, data []byte) error {
	rootHandle, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer rootHandle.Close()
	if _, err := rootHandle.Lstat(rel); err == nil {
		return fmt.Errorf("输出文件已存在，请换一个文件名")
	} else if !os.IsNotExist(err) {
		return err
	}
	file, err := rootHandle.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		_ = rootHandle.Remove(rel)
		return err
	}
	if err := file.Close(); err != nil {
		_ = rootHandle.Remove(rel)
		return err
	}
	return nil
}

func (e *OfficeEditor) run(ctx context.Context, request map[string]any, files ...*os.File) (string, error) {
	raw, err := e.dispatch(ctx, request, files...)
	if err != nil {
		return "", err
	}
	response, err := decodeOfficeResponse(raw)
	if err != nil {
		return "", err
	}
	if !response.OK {
		return "", fmt.Errorf("Office 编辑失败：%s", response.Error)
	}
	if response.Result != nil {
		data, _ := json.MarshalIndent(response.Result, "", "  ")
		return string(data), nil
	}
	return "Office 文件已保存。", nil
}

// dispatch prefers the resident worker and falls back to a one-shot process.
// Worker transport failures must never surface to the user: the same request
// is simply replayed against a fresh interpreter.
func (e *OfficeEditor) dispatch(ctx context.Context, request map[string]any, files ...*os.File) ([]byte, error) {
	if err := e.checkQuota(ctx); err != nil {
		return nil, err
	}
	release, err := concurrency.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("系统繁忙，请稍后重试：%w", err)
	}
	defer release()
	if err := e.EnsureReady(); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	var raw []byte
	if e.workerMode() {
		worker, err := e.workerHost.acquire(e.python, e.scriptPath)
		if err != nil {
			if !errors.Is(err, errOfficeWorkerSkipped) {
				log.Printf("[office] 常驻 worker 未就绪，改用单次进程：%v", err)
			}
		} else {
			raw, err = worker.run(runCtx, withoutOfficeFDs(request))
			if err != nil {
				log.Printf("[office] 常驻 worker 请求失败，改用单次进程：%v", err)
				e.workerHost.discard(worker)
				raw = nil
			}
		}
	}
	if raw == nil {
		raw, err = e.execProcess(runCtx, request, files)
		if err != nil {
			return nil, err
		}
	}
	if err := e.checkQuota(ctx); err != nil {
		return nil, err
	}
	return raw, nil
}

func withoutOfficeFDs(request map[string]any) map[string]any {
	clean := make(map[string]any, len(request))
	for key, value := range request {
		if key == "input_fd" || key == "output_fd" {
			continue
		}
		clean[key] = value
	}
	return clean
}

func (e *OfficeEditor) execProcess(runCtx context.Context, request map[string]any, files []*os.File) ([]byte, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(runCtx, e.python, e.scriptPath)
	cmd.ExtraFiles = files
	cmd.Stdin = bytes.NewReader(data)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("Office 处理进程执行失败：%v %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
