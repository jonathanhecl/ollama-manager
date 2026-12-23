package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gense/ollama-manager/internal/ollama"
	"github.com/gense/ollama-manager/internal/tests"
)

// fakeOllamaChat serves canned /api/tags models and NDJSON /api/chat chunks.
func fakeOllamaChat(t *testing.T, tagNames []string, chunks []string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			models := make([]any, 0, len(tagNames))
			for _, n := range tagNames {
				models = append(models, map[string]any{"name": n})
			}
			writeJSON(w, http.StatusOK, map[string]any{"models": models})
		case "/api/chat":
			w.Header().Set("Content-Type", "application/x-ndjson")
			for _, c := range chunks {
				_, _ = w.Write([]byte(c + "\n"))
			}
		default:
			http.Error(w, "nope", http.StatusNotFound)
		}
	}))
}

func gatewayDo(t *testing.T, srv *Server, method, target, body, apiKey string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	rr := httptest.NewRecorder()
	srv.gatewayRoutes().ServeHTTP(rr, req)
	return rr
}

func TestGatewayModelsListsExposed(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, []string{"local-a", "local-b"}, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)

	stub := func(ctx context.Context) ([]ollama.Model, error) {
		return []ollama.Model{{Name: "local-a"}, {Name: "local-b"}}, nil
	}
	got, err := srv.gatewayExposedModelsWithLister(context.Background(), stub)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "local-a" || got[1] != "local-b" {
		t.Fatalf("exposed = %v", got)
	}

	// Disabled externals are hidden; enabled ones listed.
	if err := srv.externalModels.Register("ext-on", "http://x/v1", "", nil, false); err != nil {
		t.Fatal(err)
	}
	if err := srv.externalModels.Register("ext-off", "http://x/v1", "", nil, true); err != nil {
		t.Fatal(err)
	}
	got, _ = srv.gatewayExposedModelsWithLister(context.Background(), stub)
	for _, want := range []string{"local-a", "local-b", "ext-on"} {
		found := false
		for _, n := range got {
			if n == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("exposed = %v, want %q", got, want)
		}
	}
	for _, n := range got {
		if n == "ext-off" {
			t.Fatalf("disabled external listed: %v", got)
		}
	}

	// Allowlist filters.
	srv.cfg.Gateway.Models = []string{"ext-on"}
	got, _ = srv.gatewayExposedModelsWithLister(context.Background(), stub)
	if len(got) != 1 || got[0] != "ext-on" {
		t.Fatalf("allowlisted = %v", got)
	}
	// Explicit empty slice means 0 models exposed.
	srv.cfg.Gateway.Models = []string{}
	got, _ = srv.gatewayExposedModelsWithLister(context.Background(), stub)
	if len(got) != 0 {
		t.Fatalf("empty allowlist should expose 0 models, got %v", got)
	}
	srv.cfg.Gateway.Models = nil

	// :latest tolerance.
	if r := gatewayResolveModel("local-a:latest", []string{"local-a"}); r != "local-a" {
		t.Fatalf("resolve local-a:latest = %q", r)
	}
	if r := gatewayResolveModel("nope", []string{"local-a"}); r != "" {
		t.Fatalf("resolve nope = %q", r)
	}

	// HTTP shape.
	rr := gatewayDo(t, srv, http.MethodGet, "/v1/models", "", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["object"] != "list" {
		t.Fatalf("object = %v", out["object"])
	}
	data, _ := out["data"].([]any)
	if len(data) != 3 {
		t.Fatalf("data has %d entries: %v", len(data), out)
	}
	first := data[0].(map[string]any)
	if first["object"] != "model" || first["owned_by"] != "ollama-manager" || first["id"] == "" {
		t.Fatalf("bad model entry: %v", first)
	}
}

func TestGatewayAuth(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, nil, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)
	srv.cfg.Gateway.RequireAuth = true

	rr := gatewayDo(t, srv, http.MethodGet, "/v1/models", "", "")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("no key status = %d, want 401", rr.Code)
	}
	var errBody map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &errBody)
	if _, ok := errBody["error"].(map[string]any); !ok {
		t.Fatalf("error body not OpenAI-shaped: %v", errBody)
	}

	rr = gatewayDo(t, srv, http.MethodGet, "/v1/models", "", "wrong")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key status = %d, want 401", rr.Code)
	}

	rec, secret, err := srv.gatewayKeys.Create("t")
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID == "" {
		t.Fatalf("no id issued")
	}
	rr = gatewayDo(t, srv, http.MethodGet, "/v1/models", "", secret)
	if rr.Code != http.StatusOK {
		t.Fatalf("valid key status = %d, want 200", rr.Code)
	}

	srv.cfg.Gateway.RequireAuth = false
	rr = gatewayDo(t, srv, http.MethodGet, "/v1/models", "", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("auth disabled status = %d, want 200", rr.Code)
	}
}

func TestGatewayChatNonStream(t *testing.T) {
	chunks := []string{
		`{"model":"local-a","message":{"role":"assistant","content":"Hel"},"done":false}`,
		`{"model":"local-a","message":{"role":"assistant","content":"lo"},"done":false}`,
		`{"model":"local-a","message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":10,"eval_count":5}`,
	}
	ollamaSrv := fakeOllamaChat(t, []string{"local-a"}, chunks)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)

	// The fake /api/tags is empty; expose local-a via the allowlist so the
	// model check passes and chat goes to the fake Ollama server.
	srv.cfg.Gateway.Models = []string{"local-a"}

	rr := gatewayDo(t, srv, http.MethodPost, "/v1/chat/completions", `{"model":"local-a","messages":[{"role":"user","content":"hi"}],"stream":false}`, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["object"] != "chat.completion" {
		t.Fatalf("object = %v", out["object"])
	}
	choices := out["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "Hello" {
		t.Fatalf("content = %q", msg["content"])
	}
	if choices[0].(map[string]any)["finish_reason"] != "stop" {
		t.Fatalf("finish_reason = %v", choices[0])
	}
	usage := out["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(10) || usage["completion_tokens"] != float64(5) || usage["total_tokens"] != float64(15) {
		t.Fatalf("usage = %v", usage)
	}
}

func TestGatewayChatStream(t *testing.T) {
	chunks := []string{
		`{"model":"local-a","message":{"role":"assistant","content":"Hel"},"done":false}`,
		`{"model":"local-a","message":{"role":"assistant","content":"lo"},"done":false}`,
		`{"model":"local-a","message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":3,"eval_count":2}`,
	}
	ollamaSrv := fakeOllamaChat(t, []string{"local-a"}, chunks)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)
	srv.cfg.Gateway.Models = []string{"local-a"}

	rr := gatewayDo(t, srv, http.MethodPost, "/v1/chat/completions", `{"model":"local-a","messages":[{"role":"user","content":"hi"}],"stream":true}`, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	var deltas []string
	var finish string
	var sawRole, sawUsage, sawDone bool
	sc := bufio.NewScanner(strings.NewReader(rr.Body.String()))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if line == "data: [DONE]" {
			sawDone = true
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			t.Fatalf("bad SSE line: %q", line)
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatal(err)
		}
		if ev["object"] != "chat.completion.chunk" {
			t.Fatalf("object = %v", ev["object"])
		}
		choice := ev["choices"].([]any)[0].(map[string]any)
		delta := choice["delta"].(map[string]any)
		if r, _ := delta["role"].(string); r == "assistant" {
			sawRole = true
		}
		if c, _ := delta["content"].(string); c != "" {
			deltas = append(deltas, c)
		}
		if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
			finish = fr
		}
		if u, ok := ev["usage"].(map[string]any); ok && u != nil {
			sawUsage = true
			if u["prompt_tokens"] != float64(3) || u["completion_tokens"] != float64(2) {
				t.Fatalf("usage = %v", u)
			}
		}
	}
	if strings.Join(deltas, "") != "Hello" {
		t.Fatalf("deltas = %q", deltas)
	}
	if !sawRole || finish != "stop" || !sawUsage || !sawDone {
		t.Fatalf("role=%v finish=%q usage=%v done=%v", sawRole, finish, sawUsage, sawDone)
	}
}

func TestGatewayChatErrors(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, []string{"local-a"}, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)
	srv.cfg.Gateway.Models = []string{"local-a"}

	rr := gatewayDo(t, srv, http.MethodPost, "/v1/chat/completions", `{"messages":[]}`, "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing model status = %d, want 400", rr.Code)
	}
	rr = gatewayDo(t, srv, http.MethodPost, "/v1/chat/completions", `{"model":"nope","messages":[{"role":"user","content":"hi"}]}`, "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown model status = %d, want 404", rr.Code)
	}
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	if out["error"].(map[string]any)["code"] != "model_not_found" {
		t.Fatalf("body = %v", out)
	}
	rr = gatewayDo(t, srv, http.MethodPost, "/v1/chat/completions", `not json`, "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d, want 400", rr.Code)
	}
}

func TestGatewayInboundTranslation(t *testing.T) {
	in := gatewayChatRequest{Model: "m"}
	in.Messages = []gatewayInboundMessage{
		{Role: "system", Content: "be nice"},
		{Role: "user", Content: []any{
			map[string]any{"type": "text", "text": "see this"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAA"}},
			map[string]any{"type": "image_url", "image_url": "http://x/y.png"},
		}},
		{Role: "assistant", Content: nil, ToolCalls: []gatewayInboundToolCall{
			{ID: "c1", Type: "function", Function: struct {
				Name      string `json:"name"`
				Arguments any    `json:"arguments"`
			}{Name: "f", Arguments: map[string]any{"a": 1}}},
		}},
		{Role: "tool", Content: "ok", ToolCallID: "c1"},
	}
	temp := 0.5
	in.Temperature = &temp
	in.Tools = []any{"x"}
	in.ReasoningEffort = "low"

	req, err := gatewayToChatRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 4 {
		t.Fatalf("messages = %d", len(req.Messages))
	}
	if req.Messages[1].Content != "see this" {
		t.Fatalf("text = %q", req.Messages[1].Content)
	}
	if len(req.Messages[1].Images) != 2 || req.Messages[1].Images[0] != "AAA" || req.Messages[1].Images[1] != "http://x/y.png" {
		t.Fatalf("images = %v", req.Messages[1].Images)
	}
	tc := req.Messages[2].ToolCalls
	if len(tc) != 1 || tc[0].Function.Name != "f" || string(tc[0].Function.Arguments) != `{"a":1}` {
		t.Fatalf("tool_calls = %+v", tc)
	}
	if req.Messages[3].Role != "tool" || req.Messages[3].ToolName != "c1" {
		t.Fatalf("tool msg = %+v", req.Messages[3])
	}
	if req.Options["temperature"] != 0.5 {
		t.Fatalf("options = %v", req.Options)
	}
	if req.Think == nil || *req.Think != "low" {
		t.Fatalf("think = %v", req.Think)
	}

	// Developer role folds to system; string tool args pass through.
	in2 := gatewayChatRequest{Model: "m", Messages: []gatewayInboundMessage{{Role: "developer", Content: "x"}}}
	req2, err := gatewayToChatRequest(in2)
	if err != nil {
		t.Fatal(err)
	}
	if req2.Messages[0].Role != "system" {
		t.Fatalf("developer mapped to %q", req2.Messages[0].Role)
	}
	if _, err := gatewayToChatRequest(gatewayChatRequest{}); err == nil {
		t.Fatalf("expected error for empty request")
	}
}

func TestGatewayToolDeltaAccumulation(t *testing.T) {
	mkcall := func(idx int, args string) ollama.ToolCall {
		var tc ollama.ToolCall
		tc.Type = "function"
		tc.Function.Index = idx
		tc.Function.Name = "get_weather"
		tc.Function.Arguments = json.RawMessage(args)
		return tc
	}

	// External-style: each chunk re-sends accumulated arguments; the
	// tracker must converge on the full value.
	st := newGatewayStreamState("m")
	st.deltaToolCalls([]ollama.ToolCall{mkcall(0, `{"ci`)})
	st.deltaToolCalls([]ollama.ToolCall{mkcall(0, `{"city":"A`)})
	st.deltaToolCalls([]ollama.ToolCall{mkcall(0, `{"city":"ABC"}`)})
	if got := st.toolAcc[0].fullArgs; got != `{"city":"ABC"}` {
		t.Fatalf("accumulated = %q", got)
	}

	// The emitted deltas must concatenate to exactly the full arguments.
	st2 := newGatewayStreamState("m")
	var pieces []string
	nameCount := 0
	for _, snap := range []string{`{"ci`, `{"city":"A`, `{"city":"ABC"}`} {
		for _, d := range st2.deltaToolCalls([]ollama.ToolCall{mkcall(0, snap)}) {
			fn := d.(map[string]any)["function"].(map[string]any)
			if n, ok := fn["name"].(string); ok && n == "get_weather" {
				nameCount++
			}
			if a, ok := fn["arguments"].(string); ok {
				pieces = append(pieces, a)
			}
		}
	}
	if strings.Join(pieces, "") != `{"city":"ABC"}` {
		t.Fatalf("delta pieces = %q", pieces)
	}
	if nameCount != 1 {
		t.Fatalf("name emitted %d times, want 1", nameCount)
	}

	// Local-style fragments concatenate as well.
	st3 := newGatewayStreamState("m")
	var frags []string
	for _, frag := range []string{`{"a"`, `:1}`} {
		for _, d := range st3.deltaToolCalls([]ollama.ToolCall{mkcall(1, frag)}) {
			if a, ok := d.(map[string]any)["function"].(map[string]any)["arguments"].(string); ok {
				frags = append(frags, a)
			}
		}
	}
	if strings.Join(frags, "") != `{"a":1}` {
		t.Fatalf("fragment pieces = %q", frags)
	}
}

func TestGatewayExposedWithTestsStore(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, nil, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)
	// Unused here besides ensuring the store exists; groups don't gate the gateway.
	if _, err := srv.testsStore.CreateGroup(tests.Group{ID: "g1", Name: "G"}); err != nil {
		t.Fatal(err)
	}
	rr := gatewayDo(t, srv, http.MethodGet, "/v1/models", "", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestGatewayModelsEnrichedMetadata(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			writeJSON(w, http.StatusOK, map[string]any{
				"models": []any{
					map[string]any{
						"name":    "local-rich:latest",
						"model":   "local-rich:latest",
						"digest":  "dig-rich",
						"details": map[string]any{"format": "safetensors", "family": "qwen3"},
					},
					map[string]any{
						"name":    "local-plain:latest",
						"model":   "local-plain:latest",
						"digest":  "dig-plain",
						"details": map[string]any{"format": "gguf", "family": "llama"},
					},
				},
			})
		case "/api/show":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["name"] == "local-rich:latest" {
				writeJSON(w, http.StatusOK, map[string]any{
					"details":      map[string]any{"format": "safetensors", "family": "qwen3"},
					"model_info":   map[string]any{"general.architecture": "qwen3vl", "qwen3vl.context_length": 65536},
					"capabilities": []string{"completion", "tools", "thinking", "vision"},
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"details":      map[string]any{"format": "gguf", "family": "llama"},
				"model_info":   map[string]any{"general.architecture": "llama"},
				"capabilities": []string{"completion"},
			})
		default:
			http.Error(w, "nope", http.StatusNotFound)
		}
	}))
	defer ollamaSrv.Close()

	srv := newTestServer(t, ollamaSrv.URL)
	rec, err := srv.externalModels.Upsert("", "qwen4-35b-a3b", "http://omlx.local:8000/v1", "secret", []string{"completion", "tools", "thinking", "vision"}, false, "oMLX")
	if err != nil {
		t.Fatal(err)
	}
	srv.externalModels.SetContextLength(rec.ID, 131072)
	srv.externalModels.SetReasoningConfig(rec.ID, []string{"off", "low", "medium", "high"}, "medium")

	if _, err := srv.externalModels.Upsert("", "plain-ext", "http://plain.local:8000/v1", "", []string{"completion"}, false, "vLLM"); err != nil {
		t.Fatal(err)
	}

	rr := gatewayDo(t, srv, http.MethodGet, "/v1/models", "", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, m := range out.Data {
		byID[m["id"].(string)] = m
	}

	// External rich oMLX model.
	ext := byID["qwen4-35b-a3b"]
	if ext == nil {
		t.Fatalf("missing qwen4-35b-a3b in %v", byID)
	}
	if ext["owned_by"] != "ollama-manager" {
		t.Fatalf("owned_by = %v, want ollama-manager", ext["owned_by"])
	}
	if ext["provider"] != "oMLX" {
		t.Fatalf("provider = %v, want oMLX", ext["provider"])
	}
	if ext["vision"] != true || ext["thinking"] != true || ext["reasoning"] != true || ext["tools"] != true {
		t.Fatalf("capability booleans mismatch: %v", ext)
	}
	if ext["context_length"] != float64(131072) || ext["max_model_len"] != float64(131072) {
		t.Fatalf("context mismatch: %v", ext)
	}
	arch := ext["architecture"].(map[string]any)
	if arch["modality"] != "text+image->text" {
		t.Fatalf("modality = %v", arch)
	}
	if ext["reasoning_default"] != "medium" {
		t.Fatalf("reasoning_default = %v", ext["reasoning_default"])
	}
	opts := ext["reasoning_options"].([]any)[0].(map[string]any)
	if opts["type"] != "effort" || opts["default"] != "medium" {
		t.Fatalf("reasoning_options = %v", opts)
	}
	if vals := opts["values"].([]any); len(vals) != 4 || vals[0] != "off" || vals[3] != "high" {
		t.Fatalf("reasoning_options.values = %v", vals)
	}

	// External plain model omits reasoning & context fields.
	plainExt := byID["plain-ext"]
	if plainExt == nil {
		t.Fatalf("missing plain-ext")
	}
	if plainExt["vision"] != false || plainExt["thinking"] != false || plainExt["tools"] != false {
		t.Fatalf("plain-ext flags = %v", plainExt)
	}
	for _, omitted := range []string{"context_length", "max_model_len", "reasoning_efforts", "reasoning_options", "reasoning_default"} {
		if _, exists := plainExt[omitted]; exists {
			t.Fatalf("plain-ext should omit %q, got %v", omitted, plainExt[omitted])
		}
	}

	// Local rich Ollama model.
	localRich := byID["local-rich:latest"]
	if localRich == nil {
		t.Fatalf("missing local-rich:latest")
	}
	if localRich["provider"] != "ollama" || localRich["vision"] != true || localRich["thinking"] != true || localRich["tools"] != true {
		t.Fatalf("local-rich = %v", localRich)
	}
	if localRich["context_length"] != float64(65536) {
		t.Fatalf("local-rich context_length = %v", localRich["context_length"])
	}
	lArch := localRich["architecture"].(map[string]any)
	if lArch["family"] != "qwen3vl" || lArch["modality"] != "text+image->text" {
		t.Fatalf("local-rich architecture = %v", lArch)
	}
	if effs := localRich["reasoning_efforts"].([]any); len(effs) != 4 || effs[0] != "none" || effs[3] != "high" {
		t.Fatalf("local-rich default reasoning_efforts = %v", effs)
	}

	// Local plain Ollama model.
	localPlain := byID["local-plain:latest"]
	if localPlain == nil {
		t.Fatalf("missing local-plain:latest")
	}
	if localPlain["thinking"] != false || localPlain["vision"] != false {
		t.Fatalf("local-plain = %v", localPlain)
	}
	if _, exists := localPlain["reasoning_options"]; exists {
		t.Fatalf("local-plain should omit reasoning_options")
	}
	if _, exists := localPlain["context_length"]; exists {
		t.Fatalf("local-plain should omit zero context_length")
	}
}

func TestGatewayModelByID(t *testing.T) {
	ollamaSrv := fakeOllamaChat(t, []string{"local-a:latest"}, nil)
	defer ollamaSrv.Close()
	srv := newTestServer(t, ollamaSrv.URL)
	if _, err := srv.externalModels.Upsert("", "hf.co/org/model", "http://omlx.local:8000/v1", "", []string{"completion", "vision"}, false, "oMLX"); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		path     string
		wantCode int
		wantID   string
	}{
		{name: "exact local", path: "/v1/models/local-a:latest", wantCode: http.StatusOK, wantID: "local-a:latest"},
		{name: "local without latest suffix", path: "/v1/models/local-a", wantCode: http.StatusOK, wantID: "local-a:latest"},
		{name: "external id with slashes", path: "/v1/models/hf.co/org/model", wantCode: http.StatusOK, wantID: "hf.co/org/model"},
		{name: "unknown model", path: "/v1/models/does-not-exist", wantCode: http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := gatewayDo(t, srv, http.MethodGet, tc.path, "", "")
			if rr.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body=%s)", rr.Code, tc.wantCode, rr.Body.String())
			}
			var out map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if tc.wantCode == http.StatusNotFound {
				errObj, _ := out["error"].(map[string]any)
				if errObj["code"] != "model_not_found" {
					t.Fatalf("error = %v, want model_not_found", out)
				}
				return
			}
			if out["id"] != tc.wantID || out["owned_by"] != "ollama-manager" {
				t.Fatalf("model = %v, want id=%q", out, tc.wantID)
			}
		})
	}
}

func TestGatewayInboundThinkingLevels(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	thinkPtr := func(v ollama.ThinkLevel) *ollama.ThinkLevel { return &v }

	cases := []struct {
		name string
		in   gatewayChatRequest
		want string
	}{
		{name: "reasoning_effort none", in: gatewayChatRequest{ReasoningEffort: "none"}, want: "off"},
		{name: "reasoning_effort off", in: gatewayChatRequest{ReasoningEffort: "off"}, want: "off"},
		{name: "reasoning_effort minimal", in: gatewayChatRequest{ReasoningEffort: "minimal"}, want: "low"},
		{name: "reasoning_effort low", in: gatewayChatRequest{ReasoningEffort: "low"}, want: "low"},
		{name: "reasoning_effort medium", in: gatewayChatRequest{ReasoningEffort: "medium"}, want: "medium"},
		{name: "reasoning_effort high", in: gatewayChatRequest{ReasoningEffort: "high"}, want: "high"},
		{name: "reasoning_effort xhigh", in: gatewayChatRequest{ReasoningEffort: "xhigh"}, want: "max"},
		{name: "reasoning_effort max", in: gatewayChatRequest{ReasoningEffort: "max"}, want: "max"},
		{name: "reasoning_effort auto", in: gatewayChatRequest{ReasoningEffort: "auto"}, want: "auto"},
		{name: "reasoning object effort", in: gatewayChatRequest{Reasoning: map[string]any{"effort": "high"}}, want: "high"},
		{name: "reasoning object enabled false", in: gatewayChatRequest{Reasoning: map[string]any{"enabled": false}}, want: "off"},
		{name: "reasoning object exclude true", in: gatewayChatRequest{Reasoning: map[string]any{"exclude": true}}, want: "off"},
		{name: "enable_thinking false", in: gatewayChatRequest{EnableThinking: boolPtr(false)}, want: "off"},
		{name: "enable_thinking true", in: gatewayChatRequest{EnableThinking: boolPtr(true)}, want: "auto"},
		{name: "chat_template_kwargs effort", in: gatewayChatRequest{ChatTemplateKwargs: map[string]any{"reasoning_effort": "medium"}}, want: "medium"},
		{name: "chat_template_kwargs enable_thinking false", in: gatewayChatRequest{ChatTemplateKwargs: map[string]any{"enable_thinking": false}}, want: "off"},
		{name: "thinking disabled", in: gatewayChatRequest{Thinking: map[string]any{"type": "disabled"}}, want: "off"},
		{name: "thinking budget 0 auto", in: gatewayChatRequest{Thinking: map[string]any{"type": "enabled", "budget_tokens": float64(0)}}, want: "auto"},
		{name: "thinking budget low", in: gatewayChatRequest{Thinking: map[string]any{"type": "enabled", "budget_tokens": float64(2048)}}, want: "low"},
		{name: "thinking budget medium", in: gatewayChatRequest{Thinking: map[string]any{"type": "enabled", "budget_tokens": float64(8192)}}, want: "medium"},
		{name: "thinking budget high", in: gatewayChatRequest{Thinking: map[string]any{"type": "enabled", "budget_tokens": float64(24576)}}, want: "high"},
		{name: "thinking budget max", in: gatewayChatRequest{Thinking: map[string]any{"type": "enabled", "budget_tokens": float64(65536)}}, want: "max"},
		{name: "ollama think alias xhigh", in: gatewayChatRequest{Think: thinkPtr("xhigh")}, want: "max"},
		{
			name: "precedence reasoning_effort wins",
			in: gatewayChatRequest{
				ReasoningEffort:    "low",
				Reasoning:          map[string]any{"effort": "high"},
				Think:              thinkPtr("max"),
				Thinking:           map[string]any{"type": "disabled"},
				ChatTemplateKwargs: map[string]any{"enable_thinking": false},
				EnableThinking:     boolPtr(false),
			},
			want: "low",
		},
		{
			name: "precedence reasoning beats think",
			in: gatewayChatRequest{
				Reasoning: map[string]any{"effort": "medium"},
				Think:     thinkPtr("off"),
			},
			want: "medium",
		},
		{name: "absent returns nil", in: gatewayChatRequest{}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Model = "m"
			tc.in.Messages = []gatewayInboundMessage{{Role: "user", Content: "hi"}}
			req, err := gatewayToChatRequest(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if req.Think != nil {
					t.Fatalf("Think = %q, want nil", *req.Think)
				}
				return
			}
			if req.Think == nil || string(*req.Think) != tc.want {
				t.Fatalf("Think = %v, want %q", req.Think, tc.want)
			}
		})
	}
}
