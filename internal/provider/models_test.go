package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListModelsGeminiNative(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "gemini-key" {
			t.Fatalf("missing x-goog-api-key: %q", r.Header.Get("x-goog-api-key"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-3.5-flash","displayName":"Gemini 3.5 Flash"},{"name":"models/gemini-3.1-flash-lite"}]}`))
	}))
	defer server.Close()

	models, err := ListModels(context.Background(), ProtocolOpenAI, server.URL+"/v1beta/models", "gemini-key")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "gemini-3.1-flash-lite" || models[1].ID != "gemini-3.5-flash" {
		t.Fatalf("models = %+v", models)
	}
	if models[1].DisplayName != "Gemini 3.5 Flash" {
		t.Fatalf("display = %q", models[1].DisplayName)
	}
}

func TestListModelsOpenAICompatible(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer openai-key" {
			t.Fatalf("missing bearer auth: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"glm-4.7-flash","name":"GLM 4.7 Flash"}]}`))
	}))
	defer server.Close()

	models, err := ListModels(context.Background(), ProtocolOpenAI, server.URL, "openai-key")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "glm-4.7-flash" || models[0].DisplayName != "GLM 4.7 Flash" {
		t.Fatalf("models = %+v", models)
	}
}
