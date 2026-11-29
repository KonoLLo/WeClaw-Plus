package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGeminiVideoAnalyzerDeletesFileOnProcessingFailure(t *testing.T) {
	var deleted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload/v1beta/files":
			w.Header().Set("X-Goog-Upload-URL", "http://"+r.Host+"/upload")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = w.Write([]byte(`{"name":"files/1","uri":"https://files.example/1","state":"PROCESSING","mimeType":"video/mp4"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1beta/files/1":
			_, _ = w.Write([]byte(`{"name":"files/1","state":"FAILED","error":{"message":"bad video"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1beta/files/1":
			deleted = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(path, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	analyzer := NewGeminiVideoAnalyzer("key", "gemini-3.5-flash-lite", server.URL, 2, 5*time.Second)
	if _, err := analyzer.Analyze(context.Background(), path, "test"); err == nil {
		t.Fatal("expected processing failure")
	}
	if !deleted {
		t.Fatal("failed upload was not deleted")
	}
}

func TestGeminiVideoAnalyzerUploadsAndUnderstands(t *testing.T) {
	var generateBody map[string]any
	var deleted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload/v1beta/files":
			w.Header().Set("X-Goog-Upload-URL", "http://"+r.Host+"/upload")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"file":{"name":"files/1","uri":"https://files.example/1","state":"PROCESSING","mimeType":"video/mp4"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1beta/files/1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"files/1","uri":"https://files.example/1","state":"ACTIVE","mimeType":"video/mp4"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1beta/models/gemini-3.5-flash-lite:generateContent":
			_ = json.NewDecoder(r.Body).Decode(&generateBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"00:01 画面中出现一只猫"}]}}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1beta/files/1":
			deleted = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(path, []byte("fake-video"), 0o600); err != nil {
		t.Fatal(err)
	}
	analyzer := NewGeminiVideoAnalyzer("test-key", "gemini-3.5-flash-lite", server.URL, 2, 5*time.Second)
	answer, err := analyzer.Analyze(context.Background(), path, "视频里有什么？")
	if err != nil {
		t.Fatal(err)
	}
	if answer != "00:01 画面中出现一只猫" {
		t.Fatalf("answer=%q", answer)
	}
	contents := generateBody["contents"].([]any)
	parts := contents[0].(map[string]any)["parts"].([]any)
	video := parts[0].(map[string]any)
	if video["videoMetadata"].(map[string]any)["fps"] != float64(2) {
		t.Fatalf("video metadata=%#v", video)
	}
	if video["fileData"].(map[string]any)["fileUri"] != "https://files.example/1" {
		t.Fatalf("file data=%#v", video)
	}
	if !deleted {
		t.Fatal("uploaded file was not deleted")
	}
}
