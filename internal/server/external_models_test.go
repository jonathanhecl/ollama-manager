package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gense/ollama-manager/internal/ollama"
)

func TestExternalModelsStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "external_models.json")

	store := newExternalModelsStore(path)
	if err := store.Load(); err != nil {
		t.Fatalf("unexpected load error: %v", err)
	}

	if store.IsExternal("my-model") {
		t.Errorf("expected false for nonexistent model")
	}

	err := store.Register("my-model", "http://localhost:8000/v1", "secret-key", []string{"completion", "vision"}, false)
	if err != nil {
		t.Fatalf("register failed: %v", err)
	}

	if !store.IsExternal("my-model") {
		t.Errorf("expected true for registered model")
	}
	if !store.IsExternal("my-model:latest") {
		t.Errorf("expected true for registered model with :latest suffix")
	}

	rec, ok := store.Get("my-model")
	if !ok || rec.URL != "http://localhost:8000/v1" || rec.APIKey != "secret-key" || rec.Disabled {
		t.Errorf("get returned invalid record: %+v", rec)
	}

	// Test toggle disabled / paused
	disabled, err := store.ToggleDisabled("my-model")
	if err != nil || !disabled {
		t.Errorf("expected disabled=true, got disabled=%v, err=%v", disabled, err)
	}
	rec, _ = store.Get("my-model")
	if !rec.Disabled {
		t.Errorf("record should be disabled")
	}
	disabled, err = store.ToggleDisabled("my-model")
	if err != nil || disabled {
		t.Errorf("expected disabled=false after 2nd toggle, got disabled=%v, err=%v", disabled, err)
	}

	// Test reload from disk
	store2 := newExternalModelsStore(path)
	if err := store2.Load(); err != nil {
		t.Fatalf("load store2 failed: %v", err)
	}
	if !store2.IsExternal("my-model") {
		t.Errorf("store2 did not retain registered model")
	}

	// Test unregister
	if err := store.Unregister("my-model"); err != nil {
		t.Fatalf("unregister failed: %v", err)
	}
	if store.IsExternal("my-model") {
		t.Errorf("model still present after unregister")
	}
}

func TestProbeExternalModel(t *testing.T) {
	var gotMethod, gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, `{"error":{"message":"unauthorized"}}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		gotMethod, gotPath = r.Method, r.URL.Path
		if r.Method != http.MethodGet {
			http.Error(w, "unexpected request", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
			"id":                "test-model",
			"owned_by":          "omlx",
			"vision":            true,
			"context_length":    131072,
			"reasoning_efforts": []string{"off", "low", "high"},
			"reasoning_default": "low",
		}}})
	}))
	defer ts.Close()

	ctx := context.Background()
	res, err := ProbeExternalModel(ctx, ts.URL, "test-key", "test-model")
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}

	if gotMethod != http.MethodGet || gotPath != "/v1/models" {
		t.Fatalf("probe must only GET /v1/models, got %s %s", gotMethod, gotPath)
	}
	if !res.Connected {
		t.Errorf("expected connected=true")
	}
	if !res.Thinking {
		t.Errorf("expected thinking=true from reasoning_efforts")
	}
	if !res.Vision {
		t.Errorf("expected vision=true from vision flag")
	}
	if !res.Tools {
		t.Errorf("expected tools=true by default")
	}
	if res.Provider != "oMLX" || res.MaxContext != 131072 {
		t.Errorf("provider/context mismatch: %+v", res)
	}
	for _, want := range []string{"completion", "vision", "thinking", "tools"} {
		found := false
		for _, c := range res.Capabilities {
			if c == want {
				found = true
			}
		}
		if !found {
			t.Errorf("capabilities %v missing %q", res.Capabilities, want)
		}
	}
}

func TestChatExternalStreaming(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		// Chunk 1: Thinking delta
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"thinking step 1\"}}]}\n\n")
		flusher.Flush()

		// Chunk 2: Content delta
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello from external!\"}}]}\n\n")
		flusher.Flush()

		// Chunk 3: Done
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer ts.Close()

	srv := &Server{
		externalModels: newExternalModelsStore(""),
	}
	_ = srv.externalModels.Register("ext-model", ts.URL, "api-key", []string{"completion", "thinking"}, false)

	var chunks []ollama.ChatChunk
	err := srv.chatWithModel(context.Background(), ollama.ChatRequest{
		Model: "ext-model",
		Messages: []ollama.ChatMessage{
			{Role: "user", Content: "Hello"},
		},
	}, func(c ollama.ChatChunk) error {
		chunks = append(chunks, c)
		return nil
	})

	if err != nil {
		t.Fatalf("chatWithModel error: %v", err)
	}

	if len(chunks) < 3 {
		t.Fatalf("expected at least 3 chunks, got %d", len(chunks))
	}

	if chunks[0].Message.Thinking != "thinking step 1" {
		t.Errorf("chunk 0 thinking mismatch: got %q", chunks[0].Message.Thinking)
	}
	if chunks[1].Message.Content != "Hello from external!" {
		t.Errorf("chunk 1 content mismatch: got %q", chunks[1].Message.Content)
	}
	if !chunks[len(chunks)-1].Done {
		t.Errorf("last chunk expected done=true")
	}
}

func TestChatExternalThinkingLevels(t *testing.T) {
	var receivedReq openAIChatRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&receivedReq)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()

	srv := &Server{
		externalModels: newExternalModelsStore(""),
	}
	_ = srv.externalModels.Register("ext-thinking-model", ts.URL, "api-key", []string{"completion", "thinking"}, false)

	cases := []struct {
		thinkLevel   ollama.ThinkLevel
		wantEnabled  *bool
		wantReason   string
		wantKwargsOn bool
	}{
		{
			thinkLevel:   "off",
			wantEnabled:  func() *bool { b := false; return &b }(),
			wantReason:   "none",
			wantKwargsOn: false,
		},
		{
			thinkLevel:   "low",
			wantEnabled:  func() *bool { b := true; return &b }(),
			wantReason:   "low",
			wantKwargsOn: true,
		},
		{
			thinkLevel:   "medium",
			wantEnabled:  func() *bool { b := true; return &b }(),
			wantReason:   "medium",
			wantKwargsOn: true,
		},
		{
			thinkLevel:   "high",
			wantEnabled:  func() *bool { b := true; return &b }(),
			wantReason:   "high",
			wantKwargsOn: true,
		},
		{
			thinkLevel:   "max",
			wantEnabled:  func() *bool { b := true; return &b }(),
			wantReason:   "high",
			wantKwargsOn: true,
		},
	}

	for _, tc := range cases {
		lvl := tc.thinkLevel
		err := srv.chatWithModel(context.Background(), ollama.ChatRequest{
			Model: "ext-thinking-model",
			Think: &lvl,
			Messages: []ollama.ChatMessage{
				{Role: "user", Content: "Hi"},
			},
		}, func(c ollama.ChatChunk) error { return nil })

		if err != nil {
			t.Fatalf("level %s failed: %v", tc.thinkLevel, err)
		}

		if receivedReq.EnableThinking == nil || *receivedReq.EnableThinking != *tc.wantEnabled {
			t.Errorf("level %s: enable_thinking = %v, want %v", tc.thinkLevel, receivedReq.EnableThinking, *tc.wantEnabled)
		}
		if receivedReq.ReasoningEffort != tc.wantReason {
			t.Errorf("level %s: reasoning_effort = %q, want %q", tc.thinkLevel, receivedReq.ReasoningEffort, tc.wantReason)
		}
		if receivedReq.ChatTemplateKwargs == nil {
			t.Errorf("level %s: missing chat_template_kwargs", tc.thinkLevel)
		} else if receivedReq.ChatTemplateKwargs["enable_thinking"] != tc.wantKwargsOn {
			t.Errorf("level %s: chat_template_kwargs.enable_thinking = %v, want %v", tc.thinkLevel, receivedReq.ChatTemplateKwargs["enable_thinking"], tc.wantKwargsOn)
		}
	}
}

func TestExternalSameNameCoexistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "external_models.json")
	store := newExternalModelsStore(path)

	r1, err := store.Upsert("", "shared-model", "http://a.example/v1", "key-a", nil, false, "oMLX")
	if err != nil {
		t.Fatalf("upsert 1: %v", err)
	}
	r2, err := store.Upsert("", "shared-model", "http://b.example/v1", "key-b", nil, false, "vLLM")
	if err != nil {
		t.Fatalf("upsert 2: %v", err)
	}
	if r1.ID == r2.ID {
		t.Fatalf("expected distinct IDs, both got %q", r1.ID)
	}
	if r1.ID != "shared-model" {
		t.Fatalf("first entry should keep raw name ID, got %q", r1.ID)
	}
	if !strings.HasPrefix(r2.ID, "shared-model@ext-") {
		t.Fatalf("second entry expected hashed ID, got %q", r2.ID)
	}
	all := store.All()
	if len(all) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(all))
	}

	store2 := newExternalModelsStore(path)
	if err := store2.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	got1, ok := store2.Get(r1.ID)
	if !ok || got1.ID != r1.ID || got1.Name != "shared-model" || got1.Provider != "oMLX" || got1.APIKey != "key-a" {
		t.Fatalf("reloaded entry 1 mismatch: %+v", got1)
	}
	got2, ok := store2.Get(r2.ID)
	if !ok || got2.ID != r2.ID || got2.Provider != "vLLM" || got2.APIKey != "key-b" {
		t.Fatalf("reloaded entry 2 mismatch: %+v", got2)
	}
}

func TestExternalPairUpdateSameNormalizedURL(t *testing.T) {
	store := newExternalModelsStore("")
	r1, err := store.Upsert("", "m", "http://a.example/v1/", "k1", nil, false, "")
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	r2, err := store.Upsert("", "m", "http://a.example/v1", "k2", nil, false, "")
	if err != nil {
		t.Fatalf("upsert same pair: %v", err)
	}
	if r2.ID != r1.ID {
		t.Fatalf("expected same ID %q, got %q", r1.ID, r2.ID)
	}
	if len(store.All()) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(store.All()))
	}
	rec, _ := store.Get(r1.ID)
	if rec.APIKey != "k2" {
		t.Fatalf("expected updated key k2, got %q", rec.APIKey)
	}
}

func TestExternalCredentialIsolation(t *testing.T) {
	store := newExternalModelsStore("")
	a, _ := store.Upsert("", "m", "http://a.example/v1", "key-a", nil, false, "")
	b, _ := store.Upsert("", "m", "http://b.example/v1", "key-b", nil, false, "")
	if _, err := store.Upsert(b.ID, "m-renamed", "http://b.example/v1", "", nil, false, ""); err != nil {
		t.Fatalf("edit B: %v", err)
	}
	recB, _ := store.Get(b.ID)
	if recB.APIKey != "key-b" {
		t.Fatalf("B key corrupted: %q", recB.APIKey)
	}
	if _, err := store.Upsert(b.ID, "m-renamed", "http://c.example/v1", "", nil, false, ""); err != nil {
		t.Fatalf("endpoint edit B: %v", err)
	}
	recB, _ = store.Get(b.ID)
	if recB.APIKey != "key-b" {
		t.Fatalf("endpoint change with blank key must keep stored key, got %q", recB.APIKey)
	}
	recA, _ := store.Get(a.ID)
	if recA.APIKey != "key-a" || recA.Name != "m" {
		t.Fatalf("A must be untouched: %+v", recA)
	}
	c, err := store.Upsert("", "new", "http://c.example/v1", maskedAPIKey, nil, false, "")
	if err != nil {
		t.Fatalf("upsert new: %v", err)
	}
	if c.APIKey != "" {
		t.Fatalf("masked key must not persist as a real key, got %q", c.APIKey)
	}
}

func TestExternalToggleDeleteIndependent(t *testing.T) {
	store := newExternalModelsStore("")
	a, _ := store.Upsert("", "m", "http://a.example/v1", "ka", nil, false, "")
	b, _ := store.Upsert("", "m", "http://b.example/v1", "kb", nil, false, "")
	if _, err := store.ToggleDisabled(a.ID); err != nil {
		t.Fatalf("toggle: %v", err)
	}
	recA, _ := store.Get(a.ID)
	recB, _ := store.Get(b.ID)
	if !recA.Disabled || recB.Disabled {
		t.Fatalf("toggle hit wrong entry: A=%+v B=%+v", recA, recB)
	}
	if err := store.Unregister(a.ID); err != nil {
		t.Fatalf("unregister: %v", err)
	}
	if store.IsExternal(a.ID) {
		t.Fatalf("A should be gone")
	}
	if !store.IsExternal(b.ID) {
		t.Fatalf("B must remain")
	}
}

func TestExternalEditPreservesIDAndConflicts(t *testing.T) {
	store := newExternalModelsStore("")
	a, _ := store.Upsert("", "m", "http://a.example/v1", "ka", nil, false, "")
	b, _ := store.Upsert("", "m", "http://b.example/v1", "kb", nil, false, "")
	createdA := a.CreatedAt

	b2, err := store.Upsert(b.ID, "other-name", "http://c.example/v1", "", nil, false, "")
	if err != nil {
		t.Fatalf("edit B: %v", err)
	}
	if b2.ID != b.ID {
		t.Fatalf("ID must be preserved, got %q want %q", b2.ID, b.ID)
	}
	if b2.APIKey != "kb" {
		t.Fatalf("endpoint change with blank key must keep old key, got %q", b2.APIKey)
	}

	if _, err := store.Upsert(b.ID, "m", "http://a.example/v1", "", nil, false, ""); !errors.Is(err, errExternalPairConflict) {
		t.Fatalf("expected pair conflict, got %v", err)
	}
	if len(store.All()) != 2 {
		t.Fatalf("conflict must not remove entries, got %d", len(store.All()))
	}
	if _, err := store.Upsert("no-such-id", "x", "http://x/v1", "", nil, false, ""); !errors.Is(err, errExternalNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
	recA, _ := store.Get(a.ID)
	if recA.CreatedAt != createdA {
		t.Fatalf("CreatedAt changed: %v -> %v", createdA, recA.CreatedAt)
	}
}

func TestExternalLegacyLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "external_models.json")
	legacy := `{"models":{"old-model":{"name":"old-model","url":"http://x/v1","api_key":"k","created_at":"2024-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newExternalModelsStore(path)
	if err := store.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	rec, ok := store.Get("old-model")
	if !ok || rec.ID != "old-model" {
		t.Fatalf("legacy ID must come from map key: %+v", rec)
	}
}

func openAIModelsServer(t *testing.T, ownedBy any, extra map[string]any, auth string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth != "" && r.Header.Get("Authorization") != "Bearer "+auth {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			entry := map[string]any{"id": "m"}
			if ownedBy != nil {
				entry["owned_by"] = ownedBy
			}
			for k, v := range extra {
				entry[k] = v
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{entry}})
		default:
			http.Error(w, "nope", http.StatusNotFound)
		}
	}))
}

func TestFetchExternalListingInfoContext(t *testing.T) {
	ctx := context.Background()
	endpointOf := func(ts *httptest.Server) string {
		return normalizeOpenAIEndpoint(ts.URL)
	}

	cases := []struct {
		name  string
		extra map[string]any
		want  int64
	}{
		{"max_model_len", map[string]any{"max_model_len": 262144}, 262144},
		{"max_context_length", map[string]any{"max_context_length": 32768}, 32768},
		{"context_length", map[string]any{"context_length": 8192}, 8192},
		{"n_ctx", map[string]any{"n_ctx": 4096}, 4096},
		{"nested meta.n_ctx", map[string]any{"meta": map[string]any{"n_ctx": 2048}}, 2048},
		{"max_model_len wins over others", map[string]any{"max_model_len": 131072, "context_length": 8192}, 131072},
		{"none advertised", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := openAIModelsServer(t, "omlx", tc.extra, "")
			defer ts.Close()
			info := fetchExternalListingInfo(ctx, endpointOf(ts), "", "m")
			if info.MaxContext != tc.want {
				t.Fatalf("MaxContext = %d, want %d", info.MaxContext, tc.want)
			}
			if info.Provider != "oMLX" {
				t.Fatalf("Provider = %q, want oMLX", info.Provider)
			}
		})
	}

	// Unknown model id must not be guessed from the listing.
	ts := openAIModelsServer(t, "omlx", map[string]any{"max_model_len": 262144}, "")
	defer ts.Close()
	if got := fetchExternalListingInfo(ctx, endpointOf(ts), "", "other"); got.MaxContext != 0 || got.Provider != "" {
		t.Fatalf("unknown id must yield zero info, got %+v", got)
	}
}

func TestFetchExternalListingCapabilities(t *testing.T) {
	ctx := context.Background()
	endpointOf := func(ts *httptest.Server) string {
		return normalizeOpenAIEndpoint(ts.URL)
	}
	boolPtr := func(v bool) *bool { return &v }
	same := func(a, b *bool) bool {
		if a == nil || b == nil {
			return a == nil && b == nil
		}
		return *a == *b
	}

	cases := []struct {
		name         string
		extra        map[string]any
		wantVision   *bool
		wantThinking *bool
		wantTools    *bool
	}{
		{
			name: "refuseless metadata",
			extra: map[string]any{
				"vision":            true,
				"reasoning_efforts": []string{"off", "low", "high"},
				"reasoning_default": "low",
			},
			wantVision:   boolPtr(true),
			wantThinking: boolPtr(true),
		},
		{
			name: "explicit vision false is authoritative",
			extra: map[string]any{
				"vision":            false,
				"reasoning_efforts": []string{"low"},
			},
			wantVision:   boolPtr(false),
			wantThinking: boolPtr(true),
		},
		{
			name:         "only off effort means no thinking",
			extra:        map[string]any{"reasoning_efforts": []string{"off"}},
			wantThinking: boolPtr(false),
		},
		{
			name: "capabilities array",
			extra: map[string]any{
				"capabilities": []string{"completion", "tools", "vision", "thinking"},
			},
			wantVision:   boolPtr(true),
			wantThinking: boolPtr(true),
			wantTools:    boolPtr(true),
		},
		{
			name: "architecture input modalities",
			extra: map[string]any{
				"architecture": map[string]any{"input_modalities": []string{"text", "image"}},
			},
			wantVision: boolPtr(true),
		},
		{
			name: "architecture text only",
			extra: map[string]any{
				"architecture": map[string]any{"modality": "text"},
			},
			wantVision: boolPtr(false),
		},
		{
			name:         "reasoning bool flag",
			extra:        map[string]any{"reasoning": true},
			wantThinking: boolPtr(true),
		},
		{
			name:  "no metadata",
			extra: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := openAIModelsServer(t, "omlx", tc.extra, "")
			defer ts.Close()
			info := fetchExternalListingInfo(ctx, endpointOf(ts), "", "m")
			if !same(info.Vision, tc.wantVision) {
				t.Fatalf("Vision = %v, want %v", info.Vision, tc.wantVision)
			}
			if !same(info.Thinking, tc.wantThinking) {
				t.Fatalf("Thinking = %v, want %v", info.Thinking, tc.wantThinking)
			}
			if !same(info.Tools, tc.wantTools) {
				t.Fatalf("Tools = %v, want %v", info.Tools, tc.wantTools)
			}
		})
	}
}

func TestCreateExternalModelDerivesCapabilitiesFromListing(t *testing.T) {
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			http.Error(w, "unexpected request", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
			"id":                "deepseek-v4.1-flash-abliterated",
			"owned_by":          "refuseless",
			"vision":            true,
			"context_length":    1048576,
			"reasoning_efforts": []string{"off", "low", "medium", "high"},
			"reasoning_default": "low",
		}}})
	}))
	defer ext.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	body := fmt.Sprintf(`{"name":"deepseek-v4.1-flash-abliterated","url":%q}`, ext.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr := httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("create status %d: %s", rr.Code, rr.Body.String())
	}
	rec, ok := srv.externalModels.Get("deepseek-v4.1-flash-abliterated")
	if !ok {
		t.Fatalf("model not stored")
	}
	for _, want := range []string{"completion", "vision", "thinking", "tools"} {
		found := false
		for _, c := range rec.Capabilities {
			if c == want {
				found = true
			}
		}
		if !found {
			t.Errorf("capabilities %v missing %q", rec.Capabilities, want)
		}
	}
	if rec.ContextLength != 1048576 {
		t.Errorf("ContextLength = %d, want 1048576", rec.ContextLength)
	}
	wantEfforts := []string{"off", "low", "medium", "high"}
	if !equalStringSlices(rec.ReasoningEfforts, wantEfforts) {
		t.Errorf("ReasoningEfforts = %v, want %v", rec.ReasoningEfforts, wantEfforts)
	}
	if rec.ReasoningDefault != "low" {
		t.Errorf("ReasoningDefault = %q, want %q", rec.ReasoningDefault, "low")
	}
}

func TestChatExternalStagedThinkingFallback(t *testing.T) {
	cases := []struct {
		name           string
		reject         func(body map[string]any) bool
		wantAttempts   int
		wantLastEffort string
		wantHasKwargs  bool
	}{
		{
			name: "stage 2 keeps reasoning_effort and chat_template_kwargs",
			reject: func(body map[string]any) bool {
				_, hasThinking := body["thinking"]
				return hasThinking
			},
			wantAttempts:   2,
			wantLastEffort: "high",
			wantHasKwargs:  true,
		},
		{
			name: "stage 3 keeps reasoning_effort only",
			reject: func(body map[string]any) bool {
				_, hasThinking := body["thinking"]
				_, hasKwargs := body["chat_template_kwargs"]
				return hasThinking || hasKwargs
			},
			wantAttempts:   3,
			wantLastEffort: "high",
			wantHasKwargs:  false,
		},
		{
			name: "stage 4 falls back to minimal core payload",
			reject: func(body map[string]any) bool {
				_, hasThinking := body["thinking"]
				_, hasKwargs := body["chat_template_kwargs"]
				_, hasEffort := body["reasoning_effort"]
				return hasThinking || hasKwargs || hasEffort
			},
			wantAttempts:   4,
			wantLastEffort: "",
			wantHasKwargs:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts []map[string]any
			var mu sync.Mutex
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				attempts = append(attempts, body)
				mu.Unlock()
				if tc.reject(body) {
					http.Error(w, `{"error":{"message":"unsupported parameter"}}`, http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"}}]}\n\ndata: [DONE]\n\n")
			}))
			defer ts.Close()

			srv := &Server{externalModels: newExternalModelsStore("")}
			_ = srv.externalModels.Register("ext-model", ts.URL, "", []string{"completion", "thinking"}, false)

			lvl := ollama.ThinkLevel("high")
			err := srv.chatWithModel(context.Background(), ollama.ChatRequest{
				Model:    "ext-model",
				Think:    &lvl,
				Messages: []ollama.ChatMessage{{Role: "user", Content: "Hi"}},
			}, func(c ollama.ChatChunk) error { return nil })
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(attempts) != tc.wantAttempts {
				t.Fatalf("attempts = %d, want %d", len(attempts), tc.wantAttempts)
			}
			last := attempts[len(attempts)-1]
			gotEffort, _ := last["reasoning_effort"].(string)
			if gotEffort != tc.wantLastEffort {
				t.Fatalf("last reasoning_effort = %q, want %q", gotEffort, tc.wantLastEffort)
			}
			_, hasKwargs := last["chat_template_kwargs"]
			if hasKwargs != tc.wantHasKwargs {
				t.Fatalf("last has chat_template_kwargs = %v, want %v", hasKwargs, tc.wantHasKwargs)
			}
		})
	}
}

func TestDetectExternalProvider(t *testing.T) {
	ctx := context.Background()
	endpointOf := func(ts *httptest.Server) string {
		return normalizeOpenAIEndpoint(ts.URL)
	}

	ts := openAIModelsServer(t, "omlx", nil, "secret")
	defer ts.Close()
	if got := detectExternalProvider(ctx, endpointOf(ts), "secret", "m"); got != "oMLX" {
		t.Fatalf("omlx canonicalization failed: %q", got)
	}
	if got := detectExternalProvider(ctx, endpointOf(ts), "wrong-key", "m"); got != "" {
		t.Fatalf("auth failure must yield empty, got %q", got)
	}

	for _, ownedBy := range []any{"system", " SYSTEM ", "", nil, 42} {
		ts := openAIModelsServer(t, ownedBy, nil, "")
		if got := detectExternalProvider(ctx, endpointOf(ts), "", "m"); got != "" {
			t.Fatalf("owned_by=%v must yield empty provider, got %q", ownedBy, got)
		}
		ts.Close()
	}

	ts = openAIModelsServer(t, "vLLM", nil, "")
	defer ts.Close()
	if got := detectExternalProvider(ctx, endpointOf(ts), "", "m"); got != "vLLM" {
		t.Fatalf("provider name must be preserved, got %q", got)
	}
	if got := detectExternalProvider(ctx, endpointOf(ts), "", "different-model"); got != "" {
		t.Fatalf("mismatched model id must yield empty, got %q", got)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("{not json"))
	}))
	defer bad.Close()
	if got := detectExternalProvider(ctx, endpointOf(bad), "", "m"); got != "" {
		t.Fatalf("malformed JSON must yield empty, got %q", got)
	}

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/leak", http.StatusFound)
	}))
	defer redir.Close()
	if got := detectExternalProvider(ctx, endpointOf(redir), "secret", "m"); got != "" {
		t.Fatalf("redirects must not be followed, got %q", got)
	}
}

func TestHandleTestExternalModelUsesStoredKey(t *testing.T) {
	var mu sync.Mutex
	var bad []string
	var calls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		if got := r.Header.Get("Authorization"); got != "Bearer real-key" {
			bad = append(bad, got)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer ts.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	rec, _ := srv.externalModels.Upsert("", "m", ts.URL, "real-key", nil, false, "")

	body := fmt.Sprintf(`{"id":%q,"name":"m","url":%q,"api_key":""}`, rec.ID, ts.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/external-models/test", strings.NewReader(body))
	rr := httptest.NewRecorder()
	srv.handleTestExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["ok"] != true {
		t.Fatalf("probe failed: %v", resp)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls == 0 {
		t.Fatalf("probe never reached the endpoint")
	}
	if len(bad) > 0 {
		t.Fatalf("requests without stored key: %v", bad)
	}
}

// Editing a model must keep its stored key usable even when the endpoint host
// changes (rotating tunnels, moving a server), both for a test probe and for
// the save that follows.
func TestHandleTestExternalModelKeepsStoredKeyOnHostChange(t *testing.T) {
	var mu sync.Mutex
	var auths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer ts.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	rec, _ := srv.externalModels.Upsert("", "m", "http://old-host.example/v1", "real-key", nil, false, "")

	body := fmt.Sprintf(`{"id":%q,"name":"m","url":%q,"api_key":""}`, rec.ID, ts.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/external-models/test", strings.NewReader(body))
	rr := httptest.NewRecorder()
	srv.handleTestExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["ok"] != true {
		t.Fatalf("probe failed: %v", resp)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(auths) == 0 {
		t.Fatalf("probe never reached the endpoint")
	}
	for _, g := range auths {
		if g != "Bearer real-key" {
			t.Fatalf("host change must reuse the stored key, got %q", g)
		}
	}
}

func TestExternalHandlersProviderAndKeySafety(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, nil, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)

	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "m", "owned_by": "omlx"}}})
			return
		}
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer ext.Close()

	body := fmt.Sprintf(`{"name":"m","url":%q,"api_key":"sk-live"}`, ext.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr := httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("create status %d: %s", rr.Code, rr.Body.String())
	}
	var created map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &created)
	newID, _ := created["id"].(string)
	if newID != "m" {
		t.Fatalf("first entry ID should be raw name, got %q", newID)
	}

	ext2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer ext2.Close()

	body = fmt.Sprintf(`{"name":"m","url":%q,"api_key":"k2"}`, ext2.URL)
	req = httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr = httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("create 2 status %d: %s", rr.Code, rr.Body.String())
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &created)
	id2, _ := created["id"].(string)
	if id2 == "" || id2 == newID {
		t.Fatalf("second entry needs distinct ID, got %q", id2)
	}
	if rn, _ := created["name"].(string); rn != "m" {
		t.Fatalf("remote name must stay m, got %q", rn)
	}

	body = fmt.Sprintf(`{"id":"ghost","name":"m","url":%q}`, ext2.URL)
	req = httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr = httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}

	body = fmt.Sprintf(`{"id":%q,"name":"m","url":%q}`, id2, ext.URL)
	req = httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr = httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rr.Code, rr.Body.String())
	}
	if len(srv.externalModels.All()) != 2 {
		t.Fatalf("conflict must not mutate store")
	}

	req = httptest.NewRequest(http.MethodGet, "/api/external-models", nil)
	rr = httptest.NewRecorder()
	srv.handleListExternalModels(rr, req)
	var list struct {
		Models []ExternalModelRecord `json:"models"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &list)
	var first *ExternalModelRecord
	for i := range list.Models {
		if list.Models[i].APIKey == "sk-live" {
			t.Fatalf("API key leaked in list response")
		}
		if list.Models[i].ID == newID {
			first = &list.Models[i]
		}
	}
	if first == nil || first.Provider != "oMLX" {
		t.Fatalf("provider must be exposed in list: %+v", list.Models)
	}
	if first.Name != "m" || first.ID != newID {
		t.Fatalf("list must expose id+remote name: %+v", first)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/models/"+newID, nil)
	req.SetPathValue("name", newID)
	rr = httptest.NewRecorder()
	srv.handleShowModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("show status %d: %s", rr.Code, rr.Body.String())
	}
	var detail modelDetail
	_ = json.Unmarshal(rr.Body.Bytes(), &detail)
	if detail.Name != newID || detail.RemoteName != "m" || detail.Provider != "oMLX" || !detail.IsExternal {
		t.Fatalf("detail must expose ID/remote_name/provider: %+v", detail)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/models", nil)
	rr = httptest.NewRecorder()
	srv.handleListModels(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("list models status %d: %s", rr.Code, rr.Body.String())
	}
	var merged struct {
		Models []modelView `json:"models"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &merged)
	seen := map[string]modelView{}
	for _, mv := range merged.Models {
		if mv.IsExternal {
			seen[mv.Name] = mv
		}
	}
	mv1, ok1 := seen[newID]
	mv2, ok2 := seen[id2]
	if !ok1 || !ok2 {
		t.Fatalf("merged list must include both external IDs: %+v", seen)
	}
	if mv1.RemoteName != "m" || mv1.Provider != "oMLX" {
		t.Fatalf("modelView must expose remote_name/provider: %+v", mv1)
	}
	if mv2.RemoteName != "m" {
		t.Fatalf("modelView remote_name mismatch: %+v", mv2)
	}
}

func TestExternalCreateHandlerCredentialSafety(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, nil, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)

	var mu sync.Mutex
	var extAAuths []string
	var extACalls int
	extA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		extACalls++
		extAAuths = append(extAAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer extA.Close()
	extB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer extB.Close()

	body := fmt.Sprintf(`{"name":"m","url":%q,"api_key":"keyA"}`, extA.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr := httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("create A: %d %s", rr.Code, rr.Body.String())
	}
	a, _ := srv.externalModels.Get("m")

	body = fmt.Sprintf(`{"name":"m","url":%q,"api_key":"keyB"}`, extB.URL)
	req = httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr = httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("create B: %d %s", rr.Code, rr.Body.String())
	}
	var idB string
	for k := range srv.externalModels.All() {
		if k != a.ID {
			idB = k
		}
	}
	if idB == "" {
		t.Fatalf("second entry missing")
	}

	mu.Lock()
	extACalls = 0
	extAAuths = nil
	mu.Unlock()
	body = fmt.Sprintf(`{"id":%q,"name":"m","url":%q}`, idB, extA.URL)
	req = httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr = httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rr.Code, rr.Body.String())
	}
	mu.Lock()
	if extACalls != 0 {
		t.Fatalf("conflict must not perform network calls: %d", extACalls)
	}
	mu.Unlock()

	mu.Lock()
	extAAuths = nil
	mu.Unlock()
	body = fmt.Sprintf(`{"id":%q,"name":"m2","url":%q,"api_key":""}`, a.ID, extA.URL)
	req = httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr = httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rr.Code, rr.Body.String())
	}
	mu.Lock()
	if len(extAAuths) == 0 || extAAuths[0] != "Bearer keyA" {
		t.Fatalf("same-endpoint rename must reuse stored key: %v", extAAuths)
	}
	mu.Unlock()
	recA, _ := srv.externalModels.Get(a.ID)
	if recA.APIKey != "keyA" || recA.Name != "m2" {
		t.Fatalf("rename must keep key: %+v", recA)
	}

	var extBAuths []string
	extB2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		extBAuths = append(extBAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer extB2.Close()

	body = fmt.Sprintf(`{"id":%q,"name":"m2","url":%q,"api_key":%q}`, a.ID, extB2.URL, maskedAPIKey)
	req = httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr = httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("endpoint move: %d %s", rr.Code, rr.Body.String())
	}
	mu.Lock()
	for _, g := range extBAuths {
		if g == "Bearer "+maskedAPIKey {
			t.Fatalf("masked placeholder must never be sent as a key: %v", extBAuths)
		}
	}
	mu.Unlock()
	recA, _ = srv.externalModels.Get(a.ID)
	if recA.APIKey != "keyA" {
		t.Fatalf("editing a model must keep its stored key across endpoint changes, got %q", recA.APIKey)
	}
	if len(extBAuths) == 0 || extBAuths[0] != "Bearer keyA" {
		t.Fatalf("endpoint move must probe with the stored key: %v", extBAuths)
	}
}

func TestExternalRefreshProviders(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.Error(w, "nope", http.StatusNotFound)
			return
		}
		mu.Lock()
		calls++
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "m", "owned_by": "omlx"}}})
	}))
	defer ext.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "external_models.json")
	store := newExternalModelsStore(path)
	rec, err := store.Upsert("", "m", ext.URL, "", nil, false, "")
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	store.RefreshProviders(context.Background())
	got, _ := store.Get(rec.ID)
	if got.Provider != "oMLX" {
		t.Fatalf("refresh must populate provider, got %q", got.Provider)
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("expected 1 detection call, got %d", calls)
	}
	mu.Unlock()

	store2 := newExternalModelsStore(path)
	if err := store2.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got, _ := store2.Get(rec.ID); got.Provider != "oMLX" {
		t.Fatalf("provider must persist, got %q", got.Provider)
	}

	var failedCalls int
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		failedCalls++
		mu.Unlock()
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer failed.Close()
	rec3, err := store.Upsert("", "m3", failed.URL, "", nil, false, "")
	if err != nil {
		t.Fatalf("upsert 3: %v", err)
	}
	store.RefreshProviders(context.Background())
	mu.Lock()
	if failedCalls != 1 {
		t.Fatalf("unknown provider record must be checked once, got %d calls", failedCalls)
	}
	mu.Unlock()
	if got, _ := store.Get(rec3.ID); got.Provider != "" {
		t.Fatalf("failed detection must leave provider unknown, got %q", got.Provider)
	}
	store.RefreshProviders(context.Background())
	mu.Lock()
	if failedCalls != 1 {
		t.Fatalf("failed check must be throttled 5min, got %d calls", failedCalls)
	}
	mu.Unlock()
}

func TestExternalRefreshProvidersSkipsChangedRecords(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	entered := make(chan struct{}, 1)
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "m", "owned_by": "omlx"}}})
	}))
	defer ext.Close()
	defer releaseOnce.Do(func() { close(release) })

	store := newExternalModelsStore("")
	rec, _ := store.Upsert("", "m", ext.URL, "", nil, false, "")

	done := make(chan struct{})
	go func() {
		store.RefreshProviders(context.Background())
		close(done)
	}()
	<-entered
	if _, err := store.Upsert(rec.ID, "m", "http://moved.example/v1", "", nil, false, ""); err != nil {
		t.Fatalf("mid-flight upsert: %v", err)
	}
	releaseOnce.Do(func() { close(release) })
	<-done

	got, _ := store.Get(rec.ID)
	if got.Provider != "" {
		t.Fatalf("changed record must not absorb stale provider, got %q", got.Provider)
	}

	release2 := make(chan struct{})
	var release2Once sync.Once
	entered2 := make(chan struct{}, 1)
	ext2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered2 <- struct{}{}:
		default:
		}
		<-release2
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "m", "owned_by": "omlx"}}})
	}))
	defer ext2.Close()
	defer release2Once.Do(func() { close(release2) })
	rec2, _ := store.Upsert("", "m", ext2.URL, "", nil, false, "")
	done2 := make(chan struct{})
	go func() {
		store.RefreshProviders(context.Background())
		close(done2)
	}()
	<-entered2
	if err := store.Unregister(rec2.ID); err != nil {
		t.Fatalf("mid-flight unregister: %v", err)
	}
	release2Once.Do(func() { close(release2) })
	<-done2
	if store.IsExternal(rec2.ID) {
		t.Fatalf("deleted record must stay deleted")
	}
}

func TestChatExternalDuplicateRouting(t *testing.T) {
	makeExt := func(tag string, gotModel chan string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req openAIChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			select {
			case gotModel <- req.Model:
			default:
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", tag)
			fmt.Fprintf(w, "data: [DONE]\n\n")
		}))
	}
	modelsA := make(chan string, 4)
	modelsB := make(chan string, 4)
	srvA := makeExt("resp-A", modelsA)
	defer srvA.Close()
	srvB := makeExt("resp-B", modelsB)
	defer srvB.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	a, _ := srv.externalModels.Upsert("", "dup", srvA.URL, "", nil, false, "")
	b, _ := srv.externalModels.Upsert("", "dup", srvB.URL, "", nil, false, "")
	if a.ID == b.ID {
		t.Fatalf("duplicates need distinct IDs")
	}

	chat := func(id string) (string, string) {
		var content, lastModel string
		err := srv.chatWithModel(context.Background(), ollama.ChatRequest{
			Model:    id,
			Messages: []ollama.ChatMessage{{Role: "user", Content: "hi"}},
		}, func(c ollama.ChatChunk) error {
			content += c.Message.Content
			lastModel = c.Model
			return nil
		})
		if err != nil {
			t.Fatalf("chat %s: %v", id, err)
		}
		return content, lastModel
	}

	contentA, routeA := chat(a.ID)
	contentB, routeB := chat(b.ID)
	modelA := <-modelsA
	modelB := <-modelsB
	if modelA != "dup" || modelB != "dup" {
		t.Fatalf("upstream must receive the remote model name: A=%q B=%q", modelA, modelB)
	}
	if contentA != "resp-A" || contentB != "resp-B" {
		t.Fatalf("routing mixed up: A=%q B=%q", contentA, contentB)
	}
	if routeA != a.ID || routeB != b.ID {
		t.Fatalf("stream chunks must carry routing ID: %q %q", routeA, routeB)
	}
}

func TestGatewayExposesDuplicateExternalIDs(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, nil, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)

	a, _ := srv.externalModels.Upsert("", "dup", "http://a.example/v1", "", nil, false, "")
	b, _ := srv.externalModels.Upsert("", "dup", "http://b.example/v1", "", nil, false, "")

	names, err := srv.gatewayExposedModels(context.Background())
	if err != nil {
		t.Fatalf("gatewayExposedModels: %v", err)
	}
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	if !set[a.ID] || !set[b.ID] {
		t.Fatalf("gateway must expose both routing IDs %q %q: %v", a.ID, b.ID, names)
	}

	entries, err := srv.gatewayExposedEntries(context.Background(), nil)
	if err != nil {
		t.Fatalf("gatewayExposedEntries: %v", err)
	}
	var ea, eb *gatewayExposedEntry
	for i := range entries {
		if entries[i].Name == a.ID {
			ea = &entries[i]
		}
		if entries[i].Name == b.ID {
			eb = &entries[i]
		}
	}
	if ea == nil || eb == nil || ea.External == nil || eb.External == nil {
		t.Fatalf("gateway entries must include both externals: %+v", entries)
	}
	if ea.External.Name != "dup" || eb.External.Name != "dup" {
		t.Fatalf("upstream remote name must stay dup: %+v %+v", ea.External, eb.External)
	}
}

func TestExternalModelArtifacts(t *testing.T) {
	srv := &Server{
		externalModels: newExternalModelsStore(""),
	}
	_ = srv.externalModels.Register("qwen38-27b-ablitEXT", "http://localhost:8000/v1", "key", []string{"completion", "tools"}, false)

	ctx := context.Background()
	digest := srv.artifactModelDigest(ctx, "qwen38-27b-ablitEXT")
	if digest != "qwen38-27b-ablitEXT" {
		t.Fatalf("expected digest 'qwen38-27b-ablitEXT', got %q", digest)
	}

	count, bytes := srv.artifactInfoForModel(ctx, "qwen38-27b-ablitEXT")
	if count != 0 || bytes != 0 {
		t.Errorf("expected 0 artifacts initially, got count=%d bytes=%d", count, bytes)
	}
}

func TestChatExternalParallelToolCallsAndToolCallID(t *testing.T) {
	var mu sync.Mutex
	var recordedReqs []openAIChatRequest
	callNum := 0

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		callNum++
		cur := callNum
		recordedReqs = append(recordedReqs, req)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		if cur == 1 {
			// Stream 3 parallel tool calls across fragmented SSE chunks.
			chunks := []string{
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c0","type":"function","function":{"name":"web_search","arguments":"{\"query\":"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"flux\"}"}},{"index":1,"id":"c1","type":"function","function":{"name":"web_fetch","arguments":"{\"url\":\"http"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"://example.com\"}"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":2,"id":"c2","type":"function","function":{"name":"research_plan","arguments":"{\"steps\":[]}"}}]}}]}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
				flusher.Flush()
			}
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}

		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"All 3 tools paired.\"}}]}\n\ndata: [DONE]\n\n")
		flusher.Flush()
	}))
	defer ts.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	_ = srv.externalModels.Register("ext-tools", ts.URL, "api-key", []string{"completion", "tools"}, false)

	var merged []ollama.ToolCall
	var lastChunk ollama.ChatChunk
	err := srv.chatWithModel(context.Background(), ollama.ChatRequest{
		Model: "ext-tools",
		Messages: []ollama.ChatMessage{
			{Role: "user", Content: "Run parallel tools"},
		},
	}, func(c ollama.ChatChunk) error {
		lastChunk = c
		if len(c.Message.ToolCalls) > 0 {
			merged = mergeStreamedToolCalls(merged, c.Message.ToolCalls)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("first chatWithModel failed: %v", err)
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged parallel tool calls, got %d: %+v", len(merged), merged)
	}
	wantNames := []string{"web_search", "web_fetch", "research_plan"}
	wantArgs := []string{`{"query":"flux"}`, `{"url":"http://example.com"}`, `{"steps":[]}`}
	for i := range wantNames {
		if merged[i].Function.Name != wantNames[i] {
			t.Fatalf("tool[%d].Name = %q, want %q", i, merged[i].Function.Name, wantNames[i])
		}
		if string(merged[i].Function.Arguments) != wantArgs[i] {
			t.Fatalf("tool[%d].Arguments = %q, want %q", i, string(merged[i].Function.Arguments), wantArgs[i])
		}
	}
	if len(lastChunk.Message.ToolCalls) != 3 {
		t.Fatalf("final Done chunk should retain all 3 tool calls, got %d", len(lastChunk.Message.ToolCalls))
	}

	// Now send tool outputs back to the external server and verify matching tool_call_id & name.
	err = srv.chatWithModel(context.Background(), ollama.ChatRequest{
		Model: "ext-tools",
		Messages: []ollama.ChatMessage{
			{Role: "user", Content: "Run parallel tools"},
			{Role: "assistant", ToolCalls: merged},
			{Role: "tool", ToolName: "web_search", Content: "search res"},
			{Role: "tool", ToolName: "web_fetch", Content: "fetch res"},
			{Role: "tool", ToolName: "research_plan", Content: "plan res"},
		},
	}, func(ollama.ChatChunk) error { return nil })
	if err != nil {
		t.Fatalf("second chatWithModel failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(recordedReqs) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(recordedReqs))
	}
	msgs := recordedReqs[1].Messages
	if len(msgs) != 5 {
		t.Fatalf("expected 5 outbound messages, got %d", len(msgs))
	}
	asstCalls := msgs[1].ToolCalls
	if len(asstCalls) != 3 {
		t.Fatalf("expected 3 outbound assistant tool calls, got %d", len(asstCalls))
	}
	for i := 0; i < 3; i++ {
		if asstCalls[i].ID == "" {
			t.Fatalf("assistant tool_calls[%d].ID is empty", i)
		}
		toolMsg := msgs[2+i]
		if toolMsg.Role != "tool" || toolMsg.ToolCallID != asstCalls[i].ID || toolMsg.Name != wantNames[i] {
			t.Fatalf("toolMsg[%d] = {Role:%q Name:%q ToolCallID:%q}, want matching ID %q and name %q",
				i, toolMsg.Role, toolMsg.Name, toolMsg.ToolCallID, asstCalls[i].ID, wantNames[i])
		}
	}
}

func TestChatExternalParallelToolCallsIndexCollisionAndMalformedHistory(t *testing.T) {
	var mu sync.Mutex
	var recordedReqs []openAIChatRequest

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		recordedReqs = append(recordedReqs, req)
		cur := len(recordedReqs)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		if cur == 1 {
			// Two distinct tool calls that both report index:0 with distinct IDs.
			chunks := []string{
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c0","type":"function","function":{"name":"web_search","arguments":"{\"query\":"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a\"}"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"web_search","arguments":"{\"query\":"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"b\"}"}}]}}]}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
				flusher.Flush()
			}
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}

		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		flusher.Flush()
	}))
	defer ts.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	_ = srv.externalModels.Register("ext-collide", ts.URL, "api-key", []string{"completion", "tools"}, false)

	var lastChunk ollama.ChatChunk
	err := srv.chatWithModel(context.Background(), ollama.ChatRequest{
		Model:    "ext-collide",
		Messages: []ollama.ChatMessage{{Role: "user", Content: "Search both"}},
	}, func(c ollama.ChatChunk) error {
		if c.Done {
			lastChunk = c
		}
		return nil
	})
	if err != nil {
		t.Fatalf("first chatWithModel failed: %v", err)
	}
	if len(lastChunk.Message.ToolCalls) != 2 {
		t.Fatalf("expected 2 separate tool calls on index:0 collision, got %d: %+v", len(lastChunk.Message.ToolCalls), lastChunk.Message.ToolCalls)
	}
	if string(lastChunk.Message.ToolCalls[0].Function.Arguments) != `{"query":"a"}` ||
		string(lastChunk.Message.ToolCalls[1].Function.Arguments) != `{"query":"b"}` {
		t.Fatalf("colliding tool call arguments corrupted: %+v", lastChunk.Message.ToolCalls)
	}

	// Outbound malformed tool call arguments in history must normalize to "{}".
	err = srv.chatWithModel(context.Background(), ollama.ChatRequest{
		Model: "ext-collide",
		Messages: []ollama.ChatMessage{
			{Role: "user", Content: "hi"},
			{
				Role:     "assistant",
				Thinking: "thought",
				Content:  "</think>answer",
				ToolCalls: []ollama.ToolCall{{
					Type: "function",
					Function: struct {
						Index     int             `json:"index,omitempty"`
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					}{Name: "web_search", Arguments: json.RawMessage(`{"query":"broken`)},
				}},
			},
			{Role: "tool", ToolName: "web_search", Content: "err"},
		},
	}, func(ollama.ChatChunk) error { return nil })
	if err != nil {
		t.Fatalf("second chatWithModel failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(recordedReqs) != 2 {
		t.Fatalf("expected 2 recorded requests, got %d", len(recordedReqs))
	}
	sentAsst := recordedReqs[1].Messages[1]
	if len(sentAsst.ToolCalls) != 1 || sentAsst.ToolCalls[0].Function.Arguments != "{}" {
		t.Fatalf("expected malformed outbound arguments normalized to {}, got %+v", sentAsst.ToolCalls)
	}
	if s, _ := sentAsst.Content.(string); strings.Contains(s, "</think>") {
		t.Fatalf("expected stray </think> stripped from outbound assistant content, got %q", s)
	}
}

func TestExternalEditReDerivesCapabilitiesFromMetadata(t *testing.T) {
	phase := 0
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			http.Error(w, "unexpected request", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		entry := map[string]any{"id": "m"}
		if phase == 0 {
			entry["vision"] = true
			entry["reasoning_efforts"] = []string{"off", "low", "high"}
		} else {
			// Provider explicitly disables thinking and is silent about vision/tools.
			entry["reasoning_efforts"] = []string{"off"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{entry}})
	}))
	defer ext.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	if err := srv.externalModels.Register("m", ext.URL, "", []string{"completion", "tools", "vision"}, false); err != nil {
		t.Fatalf("register: %v", err)
	}
	save := func() ExternalModelRecord {
		body := fmt.Sprintf(`{"id":"m","name":"m","url":%q}`, ext.URL)
		req := httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
		rr := httptest.NewRecorder()
		srv.handleCreateExternalModel(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("save status %d: %s", rr.Code, rr.Body.String())
		}
		rec, ok := srv.externalModels.Get("m")
		if !ok {
			t.Fatalf("record missing after save")
		}
		return rec
	}

	rec := save()
	for _, want := range []string{"completion", "tools", "vision", "thinking"} {
		if !capabilityListContains(rec.Capabilities, want) {
			t.Errorf("first save capabilities %v missing %q", rec.Capabilities, want)
		}
	}
	if !equalStringSlices(rec.ReasoningEfforts, []string{"off", "low", "high"}) {
		t.Errorf("ReasoningEfforts = %v, want advertised list", rec.ReasoningEfforts)
	}

	phase = 1
	rec = save()
	if capabilityListContains(rec.Capabilities, "thinking") {
		t.Errorf("provider explicitly disabled thinking, capabilities = %v", rec.Capabilities)
	}
	if !capabilityListContains(rec.Capabilities, "vision") || !capabilityListContains(rec.Capabilities, "tools") {
		t.Errorf("manual capabilities for fields the provider is silent about must be preserved, got %v", rec.Capabilities)
	}
}

func TestExternalModelViewExposesAdvertisedReasoningEfforts(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, nil, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)

	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.Error(w, "nope", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
			"id":                "m",
			"owned_by":          "refuseless",
			"vision":            true,
			"reasoning_efforts": []string{"off", "low", "medium", "high", "xhigh", "max"},
			"reasoning_default": "low",
		}}})
	}))
	defer ext.Close()

	body := fmt.Sprintf(`{"name":"m","url":%q}`, ext.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/external-models", strings.NewReader(body))
	rr := httptest.NewRecorder()
	srv.handleCreateExternalModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("create status %d: %s", rr.Code, rr.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/models", nil)
	rr = httptest.NewRecorder()
	srv.handleListModels(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("list models status %d: %s", rr.Code, rr.Body.String())
	}
	var merged struct {
		Models []modelView `json:"models"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &merged); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	var found *modelView
	for i := range merged.Models {
		if merged.Models[i].IsExternal && merged.Models[i].Name == "m" {
			found = &merged.Models[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("external model m missing from /api/models")
	}
	if found.Thinking == nil {
		t.Fatalf("modelView must expose advertised thinking metadata for external models")
	}
	if len(found.Thinking.Values) != 6 {
		t.Fatalf("thinking.values = %v, want 6 advertised efforts", found.Thinking.Values)
	}
	if found.Thinking.Default != "low" {
		t.Fatalf("thinking.default = %v, want low", found.Thinking.Default)
	}
}

func TestChatExternalUsesAdvertisedReasoningEffort(t *testing.T) {
	var received openAIChatRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()

	srv := &Server{externalModels: newExternalModelsStore("")}
	if err := srv.externalModels.Register("ext-adv", ts.URL, "", []string{"completion", "thinking"}, false); err != nil {
		t.Fatalf("register: %v", err)
	}
	srv.externalModels.SetReasoningConfig("ext-adv", []string{"off", "low", "medium", "high", "xhigh", "max"}, "low")

	cases := []struct {
		level       ollama.ThinkLevel
		wantEffort  string
		wantEnabled bool
	}{
		{level: "off", wantEffort: "off", wantEnabled: false},
		{level: "max", wantEffort: "max", wantEnabled: true},
		{level: "xhigh", wantEffort: "xhigh", wantEnabled: true},
	}
	for _, tc := range cases {
		lvl := tc.level
		err := srv.chatWithModel(context.Background(), ollama.ChatRequest{
			Model:    "ext-adv",
			Think:    &lvl,
			Messages: []ollama.ChatMessage{{Role: "user", Content: "Hi"}},
		}, func(ollama.ChatChunk) error { return nil })
		if err != nil {
			t.Fatalf("level %s: %v", tc.level, err)
		}
		if received.ReasoningEffort != tc.wantEffort {
			t.Errorf("level %s: reasoning_effort = %q, want advertised %q", tc.level, received.ReasoningEffort, tc.wantEffort)
		}
		if got, _ := received.ChatTemplateKwargs["reasoning_effort"].(string); got != tc.wantEffort {
			t.Errorf("level %s: chat_template_kwargs.reasoning_effort = %q, want %q", tc.level, got, tc.wantEffort)
		}
		if received.EnableThinking == nil || *received.EnableThinking != tc.wantEnabled {
			t.Errorf("level %s: enable_thinking = %v, want %v", tc.level, received.EnableThinking, tc.wantEnabled)
		}
	}
}

func TestProbeExternalModelReportsUnknownModel(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
			"id":                "listed-model",
			"owned_by":          "vllm",
			"context_length":    32768,
			"vision":            true,
			"reasoning_efforts": []string{"low", "high"},
		}}})
	}))
	defer ts.Close()

	found, err := ProbeExternalModel(context.Background(), ts.URL, "", "listed-model")
	if err != nil {
		t.Fatalf("probe exact failed: %v", err)
	}
	if !found.ModelFound {
		t.Fatalf("exact model should be reported as found: %+v", found)
	}

	missing, err := ProbeExternalModel(context.Background(), ts.URL, "", "gemma4-26b-a4b")
	if err != nil {
		t.Fatalf("probe missing failed: %v", err)
	}
	if missing.ModelFound {
		t.Fatalf("unknown model must report model_found=false: %+v", missing)
	}
	if !missing.Connected {
		t.Errorf("connection itself is still alive for unknown models")
	}
}

func TestListExternalModelsReturnsServiceIDs(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
			map[string]any{"id": "z-model", "owned_by": "vllm", "context_length": 131072, "vision": true},
			map[string]any{"id": "a-model", "owned_by": "omlx", "context_length": 32768, "reasoning_efforts": []string{"low"}},
		}})
	}))
	defer ts.Close()

	models, err := ListExternalModels(context.Background(), ts.URL, "")
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("models = %d, want 2: %+v", len(models), models)
	}
	if models[0].ID != "a-model" || models[1].ID != "z-model" {
		t.Fatalf("models should be sorted by id: %+v", models)
	}
	if models[0].Provider != "oMLX" || len(models[0].ReasoningEfforts) == 0 {
		t.Errorf("metadata not derived for a-model: %+v", models[0])
	}
	if models[1].MaxContext != 131072 || !capabilityListContains(models[1].Capabilities, "vision") {
		t.Errorf("metadata not derived for z-model: %+v", models[1])
	}
}

func TestHandleDiscoverExternalModels(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
			"id":             "gemma4-26b-a4b",
			"owned_by":       "vllm",
			"context_length": 262144,
		}}})
	}))
	defer ts.Close()

	srv := &Server{}
	body := strings.NewReader(`{"url":"` + ts.URL + `","api_key":""}`)
	req := httptest.NewRequest(http.MethodPost, "/api/external-models/discover", body)
	rec := httptest.NewRecorder()
	srv.handleDiscoverExternalModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK     bool                     `json:"ok"`
		Models []ExternalModelDiscovery `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid response: %v (%s)", err, rec.Body.String())
	}
	if !out.OK || len(out.Models) != 1 || out.Models[0].ID != "gemma4-26b-a4b" {
		t.Fatalf("unexpected discovery response: %+v", out)
	}
}

func TestProbeExternalModelDetectsVisionFromModelType(t *testing.T) {
	gotPath := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"vision-model","owned_by":"omlx","model_type":"vlm","max_model_len":262144},
			{"id":"text-model","owned_by":"omlx","model_type":"llm","max_model_len":131072}
		]}`))
	}))
	defer ts.Close()
	ctx := context.Background()

	vres, err := ProbeExternalModel(ctx, ts.URL, "", "vision-model")
	if err != nil {
		t.Fatalf("probe vision-model: %v", err)
	}
	if gotPath != "/v1/models" {
		t.Fatalf("path = %q, want /v1/models", gotPath)
	}
	if !vres.Vision {
		t.Error("model_type=vlm must set vision capability")
	}
	if !vres.ModelFound {
		t.Error("model_type=vlm probe should report model_found=true")
	}
	if vres.MaxContext != 262144 {
		t.Errorf("max_context = %d, want 262144", vres.MaxContext)
	}
	if !capabilityListContains(vres.Capabilities, "vision") {
		t.Errorf("capabilities = %v, want vision", vres.Capabilities)
	}

	tres, err := ProbeExternalModel(ctx, ts.URL, "", "text-model")
	if err != nil {
		t.Fatalf("probe text-model: %v", err)
	}
	if tres.Vision {
		t.Error("model_type=llm must not set vision capability")
	}

	ures, err := ProbeExternalModel(ctx, ts.URL, "", "missing-model")
	if err != nil {
		t.Fatalf("probe missing-model: %v", err)
	}
	if ures.ModelFound {
		t.Error("missing model should report model_found=false")
	}
}

func TestListExternalModelsEnrichesFromOMLXStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"gemma4-26b-a4b","owned_by":"omlx","model_type":"vlm","max_model_len":262144}
			]}`))
		case "/v1/models/status":
			_, _ = w.Write([]byte(`[
				{"id":"gemma4-26b-a4b","engine_type":"vlm","model_type":"vlm","max_context_window":262144,"model_context_length":262144,"thinking_default":false,"reasoning_levels":["off","on"],"is_helper":false},
				{"id":"helper-draft","engine_type":"llm","model_type":"llm","max_context_window":8192,"reasoning_levels":[],"is_helper":true}
			]`))
		case "/admin/api/models":
			_, _ = w.Write([]byte(`[
				{"id":"gemma4-26b-a4b","owned_by":"omlx","engine_type":"vlm","model_type":"vlm","reasoning_levels":["off","on"],"reasoning_effort_options":["low","medium","high"],"reasoning_effort_default":"low","is_helper":false}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	ctx := context.Background()
	res, err := ProbeExternalModel(ctx, ts.URL, "test-key", "gemma4-26b-a4b")
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if !res.ModelFound || !res.Vision || !res.Thinking || !res.Tools {
		t.Fatalf("probe caps = %+v, want found/vision/thinking/tools", res)
	}
	if res.MaxContext != 262144 {
		t.Fatalf("max_context = %d, want 262144", res.MaxContext)
	}

	list, err := ListExternalModels(ctx, ts.URL, "test-key")
	if err != nil {
		t.Fatalf("ListExternalModels failed: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("models = %+v, want only the non-helper model", list)
	}
	m := list[0]
	if m.ID != "gemma4-26b-a4b" || !capabilityListContains(m.Capabilities, "vision") || !capabilityListContains(m.Capabilities, "thinking") {
		t.Fatalf("discovery = %+v, want vision+thinking for vlm with reasoning levels", m)
	}
	if m.MaxContext != 262144 {
		t.Fatalf("discovery context = %d, want 262144", m.MaxContext)
	}
	if !containsAnyFold(m.ReasoningEfforts, "low") || m.ReasoningDefault != "low" {
		t.Fatalf("reasoning config = %v default %q, want efforts from admin listing", m.ReasoningEfforts, m.ReasoningDefault)
	}
}
