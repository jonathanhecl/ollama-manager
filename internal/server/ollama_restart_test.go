package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gense/ollama-manager/internal/config"
)

func TestIsLocalOllamaURL(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"http://localhost:11434", true},
		{"http://127.0.0.1:11434", true},
		{"http://[::1]:11434", true},
		{"https://localhost:443", true},
		{"http://example.com:11434", false},
		{"http://192.168.1.20:11434", false},
		{"", false},
		{"://bad", false},
	}
	for _, tc := range cases {
		if got := isLocalOllamaURL(tc.raw); got != tc.want {
			t.Errorf("isLocalOllamaURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestHandleRestartOllamaUsesHook(t *testing.T) {
	called := false
	srv := &Server{
		restartOllama: func(ctx context.Context) (ollamaRestartResult, error) {
			called = true
			return ollamaRestartResult{PID: 1234, WaitedMS: 42, Strategy: "test", OldPIDs: []int{9}}, nil
		},
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/ollama/restart", nil)
	srv.handleRestartOllama(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	if !called {
		t.Fatal("restart hook was not called")
	}
	var res ollamaRestartResult
	if err := json.Unmarshal(rr.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !res.OK || res.PID != 1234 || res.WaitedMS != 42 || res.Strategy != "test" {
		t.Fatalf("unexpected response: %+v", res)
	}
}

func TestHandleRestartOllamaRejectsRemoteInstance(t *testing.T) {
	called := false
	srv := &Server{
		cfg: &config.Config{OllamaURL: "http://example.com:11434"},
		restartOllama: func(ctx context.Context) (ollamaRestartResult, error) {
			called = true
			return ollamaRestartResult{}, nil
		},
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/ollama/restart", nil)
	srv.handleRestartOllama(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rr.Code, rr.Body.String())
	}
	if called {
		t.Fatal("restart hook must not run for remote Ollama")
	}
	if !strings.Contains(rr.Body.String(), "only supported for a local instance") {
		t.Fatalf("unexpected body: %s", rr.Body.String())
	}
}

func TestHandleRestartOllamaReturnsBadGatewayOnFailure(t *testing.T) {
	srv := &Server{
		restartOllama: func(ctx context.Context) (ollamaRestartResult, error) {
			return ollamaRestartResult{}, errors.New("boom")
		},
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/ollama/restart", nil)
	srv.handleRestartOllama(rr, req)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "boom") {
		t.Fatalf("unexpected body: %s", rr.Body.String())
	}
}
