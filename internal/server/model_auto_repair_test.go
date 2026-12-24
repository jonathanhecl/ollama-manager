package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type autoRepairModelState struct {
	caps        []string
	template    string
	renderer    string
	parser      string
	modelfile   string
	stops       []string
	params      map[string]any
	hasDraft    bool
	draftDigest string
	draftNum    int
	hasProj     bool
	// projectorBlob models how Ollama prints projector layers as a second FROM
	// line in the /api/show Modelfile.
	projectorBlob string
	// omitDraftDirective simulates Ollama builds whose /api/show Modelfile
	// does not print the DRAFT directive even though the layer is attached.
	omitDraftDirective bool
}

type autoRepairFake struct {
	mu                    sync.Mutex
	models                map[string]*autoRepairModelState
	creates               []map[string]any
	copies                []map[string]any
	deletes               []string
	chatCalls             int
	tuneTPS               map[int]float64
	target                string
	created               bool
	blankAfterCreate      bool
	computeErrorWithDraft bool
	failPersistedDraftNum int
	existingBlobs         map[string]bool
}

func newAutoRepairFake(t *testing.T, target string, state *autoRepairModelState) *autoRepairFake {
	t.Helper()
	return &autoRepairFake{
		models:  map[string]*autoRepairModelState{target: state},
		tuneTPS: map[int]float64{0: 5, 1: 8, 2: 12, 3: 14, 4: 20, 5: 18, 6: 17, 7: 13, 8: 15},
		target:  target,
	}
}

func (f *autoRepairFake) cloneState(s *autoRepairModelState) *autoRepairModelState {
	c := *s
	c.caps = append([]string(nil), s.caps...)
	c.stops = append([]string(nil), s.stops...)
	c.params = map[string]any{}
	for k, v := range s.params {
		c.params[k] = v
	}
	return &c
}

func (f *autoRepairFake) showPayload(s *autoRepairModelState) map[string]any {
	modelfile := "FROM C:\\\\Ollama\\\\blobs\\\\sha256-modelblob\n"
	if s.renderer != "" {
		modelfile += "RENDERER " + s.renderer + "\n"
	}
	if s.parser != "" {
		modelfile += "PARSER " + s.parser + "\n"
	}
	if s.template != "" {
		modelfile += "TEMPLATE \"\"\"" + s.template + "\"\"\"\n"
	}
	if s.hasDraft && !s.omitDraftDirective {
		modelfile += "DRAFT C:\\\\Ollama\\\\blobs\\\\sha256-" + s.draftDigest + "\n"
	}
	if s.hasProj && s.projectorBlob != "" {
		modelfile += "FROM C:\\\\Ollama\\\\blobs\\\\sha256-" + s.projectorBlob + "\n"
	}
	params := ""
	for k, v := range s.params {
		switch val := v.(type) {
		case string:
			params += fmt.Sprintf("%s %q\n", k, val)
		case int:
			params += fmt.Sprintf("%s %d\n", k, val)
		case float64:
			params += fmt.Sprintf("%s %v\n", k, val)
		}
	}
	for _, stop := range s.stops {
		params += fmt.Sprintf("stop %q\n", stop)
	}
	payload := map[string]any{
		"modelfile":    modelfile,
		"parameters":   params,
		"template":     s.template,
		"renderer":     s.renderer,
		"parser":       s.parser,
		"capabilities": s.caps,
		"details":      map[string]any{"format": "gguf", "quantization_level": "Q4_K_M"},
		"model_info":   map[string]any{"general.architecture": "testarch"},
	}
	if s.hasProj {
		payload["projector_info"] = map[string]any{"clip.has_vision_encoder": true}
	}
	return payload
}

func (f *autoRepairFake) current(name string) *autoRepairModelState {
	if s, ok := f.models[name]; ok {
		return s
	}
	return f.models[f.target]
}

func stopListFromOption(v any) ([]string, bool) {
	if v == nil {
		return nil, false
	}
	switch list := v.(type) {
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out, true
	case []string:
		return list, true
	case string:
		return []string{list}, true
	}
	return nil, false
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func (f *autoRepairFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/api/blobs/") {
		if r.Method == http.MethodHead {
			digest := strings.TrimPrefix(r.URL.Path, "/api/blobs/")
			if f.existingBlobs[digest] {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		return
	}
	switch r.URL.Path {
	case "/api/tags":
		writeJSON(w, http.StatusOK, map[string]any{"models": []map[string]any{{"name": f.target, "digest": "d1"}}})
	case "/api/show":
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		s, ok := f.models[req["model"]]
		if !ok {
			s, ok = f.models[req["name"]]
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, f.showPayload(s))
	case "/api/copy":
		var req struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		source, ok := f.models[req.Source]
		if !ok {
			source = f.models[f.target]
		}
		f.models[req.Destination] = f.cloneState(source)
		f.copies = append(f.copies, map[string]any{"source": req.Source, "destination": req.Destination})
		writeJSON(w, http.StatusOK, map[string]any{})
	case "/api/delete":
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		name := req["model"]
		if name == "" {
			name = req["name"]
		}
		f.deletes = append(f.deletes, name)
		if strings.Contains(name, "src") {
			delete(f.models, name)
		}
		writeJSON(w, http.StatusOK, map[string]any{})
	case "/api/generate":
		writeJSON(w, http.StatusOK, map[string]any{})
	case "/api/create":
		var raw map[string]any
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.creates = append(f.creates, raw)
		name, _ := raw["model"].(string)
		if name == "" {
			name, _ = raw["name"].(string)
		}
		from, _ := raw["from"].(string)
		var base *autoRepairModelState
		if from != "" {
			if s, ok := f.models[from]; ok {
				base = f.cloneState(s)
			}
		}
		if base == nil {
			base = &autoRepairModelState{caps: []string{"completion"}, template: "{{ .Prompt }}", params: map[string]any{}}
		}
		if tpl, ok := raw["template"].(string); ok && tpl != "" {
			base.template = tpl
		}
		if renderer, ok := raw["renderer"].(string); ok && renderer != "" {
			base.renderer = renderer
		}
		if parser, ok := raw["parser"].(string); ok && parser != "" {
			base.parser = parser
		}
		files, _ := raw["files"].(map[string]any)
		if _, ok := files["mmproj.gguf"]; ok {
			base.hasProj = true
		}
		draftFiles, _ := raw["draft_files"].(map[string]any)
		if len(draftFiles) > 0 {
			base.hasDraft = true
			base.draftDigest = "draft999"
			if f.existingBlobs == nil {
				f.existingBlobs = map[string]bool{}
			}
			f.existingBlobs["sha256:"+base.draftDigest] = true
		}
		if params, ok := raw["parameters"].(map[string]any); ok {
			if rawStop, exists := params["stop"]; exists {
				base.stops, _ = stopListFromOption(rawStop)
			}
			if dp, exists := params["draft_num_predict"]; exists {
				if num, ok := dp.(float64); ok {
					base.draftNum = int(num)
					base.params["draft_num_predict"] = int(num)
				}
			}
		}
		base.caps = []string{"completion"}
		if templateHasToolsMarker(base.template) {
			base.caps = append(base.caps, "tools")
		}
		if templateHasThinkingMarker(base.template) {
			base.caps = append(base.caps, "thinking")
		}
		if base.hasProj {
			base.caps = append(base.caps, "vision")
		}
		f.models[name] = base
		f.created = true
		writeJSON(w, http.StatusOK, map[string]any{"status": "success"})
	case "/api/chat":
		var req struct {
			Model    string         `json:"model"`
			Messages []any          `json:"messages"`
			Options  map[string]any `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.chatCalls++
		s := f.current(req.Model)
		if f.computeErrorWithDraft && s.hasDraft {
			http.Error(w, `{"error":"llama-server completion error: Compute error."}`, http.StatusInternalServerError)
			return
		}
		if f.failPersistedDraftNum > 0 && s.hasDraft {
			if n, ok := s.params["draft_num_predict"].(int); ok && n == f.failPersistedDraftNum {
				http.Error(w, `{"error":"llama-server completion error: decode() failed: failed to process speculative batch"}`, http.StatusInternalServerError)
				return
			}
		}
		stops := s.stops
		if override, ok := stopListFromOption(req.Options["stop"]); ok {
			stops = override
		}
		content := "hola"
		if containsString(stops, "<bad>") || (f.blankAfterCreate && f.created) {
			content = ""
		}
		evalCount := int64(64)
		tps := 10.0
		if rawDraft, ok := req.Options["draft_num_predict"]; ok {
			if n, ok := rawDraft.(float64); ok {
				if candidateTPS, exists := f.tuneTPS[int(n)]; exists {
					tps = candidateTPS
				}
			}
			// If the model has no draft attached, speculative tuning would not
			// be used; keep the fake timing but the flow only tunes with draft.
			_ = s
		}
		evalDuration := int64(float64(evalCount) / tps * 1e9)
		writeJSON(w, http.StatusOK, map[string]any{
			"model":         req.Model,
			"done":          true,
			"done_reason":   "stop",
			"message":       map[string]any{"role": "assistant", "content": content},
			"eval_count":    evalCount,
			"eval_duration": evalDuration,
		})
	default:
		http.NotFound(w, r)
	}
}

func newAutoRepairTestClient(t *testing.T, fake *autoRepairFake) *Server {
	t.Helper()
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	oldHF := hfRecoveryHTTPClient
	hfRecoveryHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
	})}
	t.Cleanup(func() { hfRecoveryHTTPClient = oldHF })
	srv := newTestServer(t, ts.URL)
	srv.stopFixBackupRoot = t.TempDir()
	return srv
}

func autoRepairTestState() *autoRepairModelState {
	return &autoRepairModelState{
		caps:     []string{"completion"},
		template: "{{ .Prompt }}",
		params:   map[string]any{"temperature": 0.7},
		stops:    []string{"<bad>"},
	}
}

func TestAutoRepairDetectsDraftWithoutDraftDirective(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	state.omitDraftDirective = true
	state.params["draft_num_predict"] = 4
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	fake.existingBlobs = map[string]bool{"sha256:draft999": true}
	srv := newAutoRepairTestClient(t, fake)
	if err := srv.customModels.SetDraft("qwen3:latest", "draft999", time.Time{}); err != nil {
		t.Fatal(err)
	}

	preview, _, _, err := srv.buildAutoRepairPreview(t.Context(), "qwen3:latest", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if !preview.HasDraft {
		t.Fatal("preview did not detect the stored draft without a DRAFT directive")
	}
	statuses := map[string]string{}
	for _, step := range preview.Steps {
		statuses[step.ID] = step.Status
	}
	if statuses["draft"] != autoRepairStatusOK || statuses["tuning"] != autoRepairStatusOK {
		t.Fatalf("steps = %+v", statuses)
	}

	// Even without stored metadata, a persisted draft_num_predict parameter
	// proves a draft was attached and avoids re-attaching/re-downloading it.
	state2 := autoRepairTestState()
	state2.stops = nil
	state2.hasDraft = true
	state2.draftDigest = "draft999"
	state2.omitDraftDirective = true
	state2.params["draft_num_predict"] = 4
	fake2 := newAutoRepairFake(t, "qwen3:latest", state2)
	srv2 := newAutoRepairTestClient(t, fake2)
	preview2, _, _, err := srv2.buildAutoRepairPreview(t.Context(), "qwen3:latest", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if !preview2.HasDraft {
		t.Fatal("parameter fallback did not mark the draft attached")
	}
}

func TestAutoRepairSecondRunTunesExistingDraftWithoutDownloading(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	state.omitDraftDirective = true
	state.params["draft_num_predict"] = 4
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	fake.existingBlobs = map[string]bool{"sha256:draft999": true}
	srv := newAutoRepairTestClient(t, fake)
	if err := srv.customModels.SetDraft("qwen3:latest", "draft999", time.Time{}); err != nil {
		t.Fatal(err)
	}

	oldClient := projectorHTTPClient
	projectorHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected download %s", r.URL)
	})}
	t.Cleanup(func() { projectorHTTPClient = oldClient })

	var draftStages []string
	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:   "qwen3:latest",
		Prompt:  "hi",
		Confirm: true,
	}, func(event string, payload any) {
		if event != "progress" {
			return
		}
		body, _ := payload.(map[string]any)
		stage, _ := body["stage"].(string)
		if strings.Contains(stage, "draft") {
			draftStages = append(draftStages, stage)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(draftStages) != 0 {
		t.Fatalf("unexpected draft download/reuse stages: %v", draftStages)
	}
	if len(fake.creates) != 1 {
		t.Fatalf("creates = %d, want 1 persistence rebuild", len(fake.creates))
	}
	if result.DraftNumPredict != 4 {
		t.Fatalf("draft_num_predict = %d, want 4", result.DraftNumPredict)
	}
	params, _ := fake.creates[0]["parameters"].(map[string]any)
	if got, _ := params["draft_num_predict"].(float64); int(got) != 4 {
		t.Fatalf("persisted parameters = %+v", params)
	}
}

func TestAutoRepairNewlyAttachedDraftPersistsWithDraftFiles(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	srv := newAutoRepairTestClient(t, fake)

	oldClient := projectorHTTPClient
	projectorHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: 4,
			Body:          io.NopCloser(strings.NewReader("GGUF")),
			Header:        make(http.Header),
			Request:       r,
		}, nil
	})}
	t.Cleanup(func() { projectorHTTPClient = oldClient })

	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:       "qwen3:latest",
		Prompt:      "hi",
		Draft:       "acme/demo/draft.gguf",
		AttachDraft: true,
		Confirm:     true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.DraftAttached || result.DraftNumPredict != 4 {
		t.Fatalf("result = %+v", result)
	}
	if len(fake.creates) != 2 {
		t.Fatalf("creates = %d, want attach + persistence rebuild", len(fake.creates))
	}
	last := fake.creates[1]
	if from, _ := last["from"].(string); !strings.Contains(from, "autorepair-draft-src") {
		t.Fatalf("persist from = %q, want draft base snapshot", from)
	}
	drafts, _ := last["draft_files"].(map[string]any)
	if _, ok := drafts["draft.gguf"]; !ok {
		t.Fatalf("persist create must carry DraftFiles: %+v", last)
	}
	params, _ := last["parameters"].(map[string]any)
	if got, _ := params["draft_num_predict"].(float64); int(got) != 4 {
		t.Fatalf("persisted parameters = %+v", params)
	}
	rec, ok := srv.customModels.GetDraft("qwen3:latest")
	if !ok || len(rec.Digest) != 64 {
		t.Fatalf("draft metadata not stored: %+v ok=%v", rec, ok)
	}
}

func TestAutoRepairResultSerializesZeroDraftNumPredict(t *testing.T) {
	raw, err := json.Marshal(autoRepairResult{Model: "m", DraftNumPredict: 0})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"draft_num_predict":0`) {
		t.Fatalf("zero draft_num_predict was omitted: %s", raw)
	}
}

func TestShowModelDetailReportsDraftAttachedAndNumPredict(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	state.params["draft_num_predict"] = 4
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	srv := newAutoRepairTestClient(t, fake)

	req := httptest.NewRequest(http.MethodGet, "/api/models/qwen3:latest", nil)
	req.SetPathValue("name", "qwen3:latest")
	rec := httptest.NewRecorder()
	srv.handleShowModel(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var detail modelDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if !detail.DraftAttached || detail.DraftNumPredict != 4 {
		t.Fatalf("draft fields = attached:%v predict:%d, want true/4", detail.DraftAttached, detail.DraftNumPredict)
	}

	// An attached draft without an explicit parameter uses Ollama's default of 4.
	delete(state.params, "draft_num_predict")
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/models/qwen3:latest", nil)
	req2.SetPathValue("name", "qwen3:latest")
	srv.handleShowModel(rec2, req2)
	var detail2 modelDetail
	if err := json.Unmarshal(rec2.Body.Bytes(), &detail2); err != nil {
		t.Fatal(err)
	}
	if !detail2.DraftAttached || detail2.DraftNumPredict != 4 {
		t.Fatalf("default draft fields = attached:%v predict:%d, want true/4", detail2.DraftAttached, detail2.DraftNumPredict)
	}
}

func TestAutoRepairPreviewDetectsStopAndTemplateCapabilities(t *testing.T) {
	state := autoRepairTestState()
	state.template = `<|im_start|>{{ .Prompt }}<|im_end|>{{ if .Tools }}{{ end }}{{ if .Thinking }}{{ end }}`
	fake := newAutoRepairFake(t, "hf.co/acme/demo:Q4_K_M", state)
	srv := newAutoRepairTestClient(t, fake)

	preview, _, _, err := srv.buildAutoRepairPreview(t.Context(), "hf.co/acme/demo:Q4_K_M", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if !preview.Supported || !preview.NeedsFix {
		t.Fatalf("supported=%v needs_fix=%v", preview.Supported, preview.NeedsFix)
	}
	if preview.StopFix == nil || !preview.StopFix.NeedsFix {
		t.Fatalf("stop fix should detect the blank reply: %+v", preview.StopFix)
	}
	if !preview.TemplateChanged || !preview.NeedsThinking || !preview.NeedsTools {
		t.Fatalf("template_changed=%v thinking=%v tools=%v", preview.TemplateChanged, preview.NeedsThinking, preview.NeedsTools)
	}
	if preview.TemplatePreset != "qwen35" {
		t.Fatalf("template preset = %q, want qwen35", preview.TemplatePreset)
	}
	statuses := map[string]string{}
	for _, step := range preview.Steps {
		statuses[step.ID] = step.Status
	}
	if statuses["stops"] != autoRepairStatusFix || statuses["thinking"] != autoRepairStatusFix || statuses["tools"] != autoRepairStatusFix {
		t.Fatalf("steps = %+v", statuses)
	}
}

func TestAutoRepairPreviewStreamsProgressEvents(t *testing.T) {
	state := autoRepairTestState()
	state.template = `<|im_start|>{{ .Prompt }}<|im_end|>{{ if .Tools }}{{ end }}{{ if .Thinking }}{{ end }}`
	fake := newAutoRepairFake(t, "hf.co/acme/demo:Q4_K_M", state)
	srv := newAutoRepairTestClient(t, fake)

	req := httptest.NewRequest(http.MethodPost, "/api/model-auto-repair/preview", strings.NewReader(`{"model":"hf.co/acme/demo:Q4_K_M","prompt":"hi"}`))
	req.Header.Set("Accept", "text/event-stream")
	rec := httptest.NewRecorder()
	srv.handleAutoRepairPreview(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"event: preview_progress",
		`"id":"read_model"`,
		`"id":"probe_current"`,
		`"id":"probe_no_stops"`,
		`"id":"evaluate_stops"`,
		`"id":"check_capabilities"`,
		`"id":"check_companions"`,
		`"id":"build_plan"`,
		"event: done",
		`"template_changed":true`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE body missing %q:\n%s", want, body)
		}
	}
	if strings.Count(body, `"id":"read_model"`) != 2 {
		t.Fatalf("expected running+done for read_model:\n%s", body)
	}
}

func TestAutoRepairApplyRebuildsSameModelInPlace(t *testing.T) {
	state := autoRepairTestState()
	state.template = `<|im_start|>{{ .Prompt }}<|im_end|>{{ if .Tools }}{{ end }}{{ if .Thinking }}{{ end }}`
	fake := newAutoRepairFake(t, "hf.co/acme/demo:Q4_K_M", state)
	srv := newAutoRepairTestClient(t, fake)

	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:   "hf.co/acme/demo:Q4_K_M",
		Prompt:  "hi",
		Confirm: true,
		TuneDraft: func() *bool {
			f := false
			return &f
		}(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Replaced || !result.StopFixed || !result.TemplateChanged {
		t.Fatalf("result = %+v", result)
	}
	if len(result.AddedCapabilities) == 0 {
		t.Fatalf("expected added capabilities, got %+v (caps %v)", result, result.Capabilities)
	}
	if !hasCapability(result.Capabilities, "tools") || !hasCapability(result.Capabilities, "thinking") {
		t.Fatalf("capabilities = %v", result.Capabilities)
	}
	if len(fake.creates) == 0 {
		t.Fatal("no create call")
	}
	created := fake.creates[0]
	if got, _ := created["model"].(string); got != "hf.co/acme/demo:Q4_K_M" {
		t.Fatalf("create model = %q, want same name", got)
	}
	if from, _ := created["from"].(string); !strings.Contains(from, "autorepair-src") {
		t.Fatalf("create from = %q, want snapshot", from)
	}
	tpl, _ := created["template"].(string)
	if !templateHasToolsMarker(tpl) || !templateHasThinkingMarker(tpl) {
		t.Fatalf("template not rebuilt with tags: %q", tpl)
	}
	createdParams, _ := created["parameters"].(map[string]any)
	if _, ok := createdParams["temperature"]; !ok {
		t.Fatalf("existing parameters were dropped: %+v", createdParams)
	}
	if stopRaw, exists := createdParams["stop"]; !exists {
		t.Fatalf("stop parameter missing: %+v", createdParams)
	} else if list, _ := stopListFromOption(stopRaw); len(list) != 0 {
		t.Fatalf("stop tokens = %v, want cleared", list)
	}
	// Snapshot must be cleaned up.
	for _, deleted := range fake.deletes {
		if strings.Contains(deleted, "autorepair-src") {
			return
		}
	}
	t.Fatalf("snapshot tag was not deleted: %v", fake.deletes)
}

func TestAutoRepairApplyBenchmarksAndPersistsDraftNumPredict(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	srv := newAutoRepairTestClient(t, fake)

	var tuningEvents []map[string]any
	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:   "qwen3:latest",
		Prompt:  "hi",
		Confirm: true,
	}, func(event string, payload any) {
		if event != "draft_tuning" {
			return
		}
		if m, ok := payload.(map[string]any); ok {
			tuningEvents = append(tuningEvents, m)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.DraftTuning) != len(autoRepairTuneCandidates) {
		t.Fatalf("tuning results = %+v", result.DraftTuning)
	}
	doneEvents := 0
	for _, ev := range tuningEvents {
		if ev["status"] == "done" {
			doneEvents++
			if got, _ := ev["tokens_per_second"].(float64); got <= 0 {
				t.Fatalf("done event missing timing: %+v", ev)
			}
		}
	}
	if doneEvents < len(autoRepairTuneCandidates) || doneEvents > len(autoRepairTuneCandidates)+1 {
		t.Fatalf("live done events = %d, want %d benchmark events (+ at most 1 persistence confirmation) (%+v)", doneEvents, len(autoRepairTuneCandidates), tuningEvents)
	}
	if len(tuningEvents) < len(autoRepairTuneCandidates)*2 {
		t.Fatalf("expected running + done events per candidate, got %d", len(tuningEvents))
	}
	if result.DraftNumPredict != 4 {
		t.Fatalf("draft_num_predict = %d, want 4 (best tps)", result.DraftNumPredict)
	}
	if len(fake.creates) != 1 {
		t.Fatalf("creates = %d, want 1 persistence rebuild", len(fake.creates))
	}
	params, _ := fake.creates[0]["parameters"].(map[string]any)
	if got, _ := params["draft_num_predict"].(float64); int(got) != 4 {
		t.Fatalf("persisted parameters = %+v", params)
	}
	if from, _ := fake.creates[0]["from"].(string); !strings.Contains(from, "autorepair-tune-src") {
		t.Fatalf("persist from = %q, want tune snapshot", from)
	}
}

func TestAutoRepairChooseDraftStopsBeforePersistingAndSavesSelectedValue(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	srv := newAutoRepairTestClient(t, fake)

	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:       "qwen3:latest",
		Prompt:      "hi",
		ChooseDraft: true,
		Confirm:     true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.AwaitingDraftChoice {
		t.Fatalf("awaiting_draft_choice = false, result = %+v", result)
	}
	if len(result.DraftTuning) != len(autoRepairTuneCandidates) {
		t.Fatalf("tuning results = %+v", result.DraftTuning)
	}
	if result.DraftNumPredict != 4 {
		t.Fatalf("recommended draft_num_predict = %d, want 4", result.DraftNumPredict)
	}
	if len(fake.creates) != 0 {
		t.Fatalf("creates after benchmark = %d, want 0 before user choice", len(fake.creates))
	}

	chosen := 6
	saved, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:           "qwen3:latest",
		Prompt:          "hi",
		DraftNumPredict: &chosen,
		Confirm:         true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if saved.AwaitingDraftChoice || saved.DraftNumPredict != chosen {
		t.Fatalf("saved result = %+v, want draft_num_predict=%d", saved, chosen)
	}
	if len(fake.creates) != 1 {
		t.Fatalf("persist creates = %d, want 1", len(fake.creates))
	}
	params, _ := fake.creates[0]["parameters"].(map[string]any)
	if got, _ := params["draft_num_predict"].(float64); int(got) != chosen {
		t.Fatalf("persisted parameters = %+v, want draft_num_predict=%d", params, chosen)
	}
}

func TestAutoRepairDirectDraftNumPredictSaveReusesAttachedDraft(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	state.params["draft_num_predict"] = 4
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	srv := newAutoRepairTestClient(t, fake)

	value := 7
	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:           "qwen3:latest",
		Prompt:          "hi",
		DraftNumPredict: &value,
		Confirm:         true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.DraftNumPredict != value || !result.DraftAttached {
		t.Fatalf("result = %+v, want draft_num_predict=%d attached", result, value)
	}
	if len(fake.creates) != 1 {
		t.Fatalf("creates = %d, want 1 local rebuild", len(fake.creates))
	}
	if drafts, ok := fake.creates[0]["draft_files"]; ok {
		t.Fatalf("direct save must not re-attach/download draft files: %+v", drafts)
	}
	if from, _ := fake.creates[0]["from"].(string); !strings.Contains(from, "autorepair-tune-src") {
		t.Fatalf("direct save from = %q, want local tune snapshot", from)
	}
	params, _ := fake.creates[0]["parameters"].(map[string]any)
	if got, _ := params["draft_num_predict"].(float64); int(got) != value {
		t.Fatalf("persisted parameters = %+v, want draft_num_predict=%d", params, value)
	}
	final := fake.models["qwen3:latest"]
	if final == nil || !final.hasDraft || final.draftDigest != "draft999" {
		t.Fatalf("attached draft was lost after direct save: %+v", final)
	}
}

func TestAutoRepairApplyAttachesDraftAndProjector(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	fake := newAutoRepairFake(t, "solo:latest", state)
	srv := newAutoRepairTestClient(t, fake)

	oldClient := projectorHTTPClient
	projectorHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: 4,
			Body:          io.NopCloser(strings.NewReader("GGUF")),
			Header:        make(http.Header),
			Request:       r,
		}, nil
	})}
	t.Cleanup(func() { projectorHTTPClient = oldClient })

	draftRef := "acme/demo/draft.gguf"
	projRef := "acme/demo/mmproj.gguf"
	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:           "solo:latest",
		Prompt:          "hi",
		Draft:           draftRef,
		Projector:       projRef,
		AttachDraft:     true,
		AttachProjector: true,
		TuneDraft:       func() *bool { f := false; return &f }(),
		Confirm:         true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.DraftAttached || !result.ProjectorAttached {
		t.Fatalf("result = %+v", result)
	}
	if len(fake.creates) != 2 {
		t.Fatalf("creates = %d, want projector core rebuild plus draft attach", len(fake.creates))
	}
	files, _ := fake.creates[0]["files"].(map[string]any)
	if _, ok := files["model.gguf"]; !ok {
		t.Fatalf("projector rebuild files = %+v", files)
	}
	if _, ok := files["mmproj.gguf"]; !ok {
		t.Fatalf("projector rebuild missing mmproj: %+v", files)
	}
	drafts, _ := fake.creates[1]["draft_files"].(map[string]any)
	if _, ok := drafts["draft.gguf"]; !ok {
		t.Fatalf("draft attach missing draft_files: %+v", fake.creates[1])
	}
	if from, _ := fake.creates[1]["from"].(string); !strings.Contains(from, "autorepair-draft-src") {
		t.Fatalf("draft attach from = %q, want repaired core snapshot", from)
	}
}

func TestAutoRepairReusesExistingBlobForCompanionDigest(t *testing.T) {
	state := autoRepairTestState()
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fake.existingBlobs = map[string]bool{"sha256:" + digest: true}
	srv := newAutoRepairTestClient(t, fake)
	companions := []autoRepairCompanion{
		{Ref: "acme/demo/draft.gguf", Filename: "draft.gguf", Digest: digest},
	}

	got, ok := srv.autoRepairExistingBlob(t.Context(), companions, "acme/demo/draft.gguf")
	if !ok || got != digest {
		t.Fatalf("existing blob = %q,%v want %q,true", got, ok, digest)
	}
	if _, ok := srv.autoRepairExistingBlob(t.Context(), companions, "acme/demo/other.gguf"); ok {
		t.Fatal("unknown companion ref should not reuse a blob")
	}
	// No download should have been attempted for the reused companion.
	if len(fake.models) == 0 || fake.models["qwen3:latest"] == nil {
		t.Fatal("fake state unexpectedly mutated")
	}
}

func TestAutoRepairKeepsCoreRepairWhenDraftVerificationFails(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.template = `<|im_start|>{{ .Prompt }}<|im_end|>{{ if .Tools }}{{ end }}{{ if .Thinking }}{{ end }}`
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	fake.computeErrorWithDraft = true
	srv := newAutoRepairTestClient(t, fake)
	oldClient := projectorHTTPClient
	projectorHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: 4,
			Body:          io.NopCloser(strings.NewReader("GGUF")),
			Header:        make(http.Header),
			Request:       r,
		}, nil
	})}
	t.Cleanup(func() { projectorHTTPClient = oldClient })

	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:       "qwen3:latest",
		Prompt:      "hi",
		Draft:       "acme/demo/draft.gguf",
		AttachDraft: true,
		Confirm:     true,
	}, nil)
	if err != nil {
		t.Fatalf("core repair should be kept despite draft failure: %v", err)
	}
	if !result.TemplateChanged {
		t.Fatalf("template_changed = false, want true: %+v", result)
	}
	if result.DraftAttached {
		t.Fatalf("draft_attached = true, want false: %+v", result)
	}
	if len(result.DraftTuning) != 0 {
		t.Fatalf("tuning ran despite draft failure: %+v", result.DraftTuning)
	}
	if len(result.Warnings) == 0 || !strings.Contains(strings.Join(result.Warnings, "\n"), "without the draft") {
		t.Fatalf("warnings = %+v, want draft failure explanation", result.Warnings)
	}
	if !hasCapability(result.Capabilities, "thinking") {
		t.Fatalf("core thinking repair was lost: %+v", result.Capabilities)
	}
	restored := fake.models["qwen3:latest"]
	if restored == nil {
		t.Fatal("model missing after core restore")
	}
	if restored.hasDraft {
		t.Fatalf("draft should have been removed on restore: %+v", restored)
	}
	if !templateHasThinkingMarker(restored.template) {
		t.Fatalf("repaired template was lost: %q", restored.template)
	}
}

func TestAutoRepairRestoresPreviousModelWhenRebuildDoesNotAnswer(t *testing.T) {
	state := autoRepairTestState()
	state.template = `<|im_start|>{{ .Prompt }}<|im_end|>{{ if .Tools }}{{ end }}`
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	// Make every rebuilt model still blank: the fake treats any stop containing
	// <bad> as blank, but the proposed fix clears it, so override Chat to blank
	// after the first create instead.
	fake.blankAfterCreate = true
	srv := newAutoRepairTestClient(t, fake)

	_, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:     "qwen3:latest",
		Prompt:    "hi",
		Confirm:   true,
		TuneDraft: func() *bool { f := false; return &f }(),
	}, nil)
	if err == nil {
		t.Fatal("expected verification failure")
	}
	if !strings.Contains(err.Error(), "restored") {
		t.Fatalf("error = %v, want restore mention", err)
	}
	if !strings.Contains(err.Error(), "empty reply") {
		t.Fatalf("error = %v, want empty reply diagnostics", err)
	}
	if !strings.Contains(err.Error(), "changes applied:") {
		t.Fatalf("error = %v, want applied changes details", err)
	}
	restored := fake.models["qwen3:latest"]
	if restored == nil || !containsString(restored.stops, "<bad>") {
		t.Fatalf("previous model was not restored: %+v", restored)
	}
}

func TestAutoRepairCanRemoveDraftCausingComputeError(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.template = `<|im_start|>{{ .Prompt }}<|im_end|>{{ if .Tools }}{{ end }}`
	state.hasDraft = true
	state.draftDigest = "draft999"
	state.omitDraftDirective = true
	state.params["draft_num_predict"] = 4
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	fake.existingBlobs = map[string]bool{"sha256:draft999": true}
	fake.computeErrorWithDraft = true
	srv := newAutoRepairTestClient(t, fake)
	if err := srv.customModels.SetDraft("qwen3:latest", "draft999", time.Time{}); err != nil {
		t.Fatal(err)
	}

	preview, _, _, err := srv.buildAutoRepairPreview(t.Context(), "qwen3:latest", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if preview.ProbeError == "" || !preview.CanRemoveDraft || !preview.RemoveDraftRecommended {
		t.Fatalf("preview = %+v, want recoverable probe error with remove-draft option", preview)
	}
	if preview.TemplateChanged || preview.NeedsThinking || preview.NeedsTools || !preview.HasActions {
		t.Fatalf("preview = %+v, want only remove-draft action", preview)
	}
	statuses := map[string]string{}
	for _, step := range preview.Steps {
		statuses[step.ID] = step.Status
	}
	if statuses["probe"] != autoRepairStatusMissing {
		t.Fatalf("steps = %+v, want probe step flagged", statuses)
	}

	_, err = srv.applyAutoRepair(t.Context(), autoRepairRequest{Model: "qwen3:latest", Prompt: "hi"}, nil)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "remove draft") {
		t.Fatalf("apply without remove_draft error = %v, want guidance", err)
	}

	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:       "qwen3:latest",
		Prompt:      "hi",
		RemoveDraft: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.DraftRemoved || result.DraftAttached || !result.Replaced {
		t.Fatalf("result = %+v", result)
	}
	rebuilt := fake.models["qwen3:latest"]
	if rebuilt == nil || rebuilt.hasDraft {
		t.Fatalf("draft still attached after removal: %+v", rebuilt)
	}
	if _, ok := rebuilt.params["draft_num_predict"]; ok {
		t.Fatalf("draft_num_predict was not removed: %+v", rebuilt.params)
	}
	if _, ok := srv.customModels.GetDraft("qwen3:latest"); ok {
		t.Fatal("stored draft metadata was not cleared")
	}
}

func TestAutoRepairRejectsBestDraftValueThatFailsVerification(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	state.omitDraftDirective = true
	state.params["draft_num_predict"] = 4
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	fake.existingBlobs = map[string]bool{"sha256:draft999": true}
	fake.tuneTPS[7] = 30
	fake.failPersistedDraftNum = 7
	srv := newAutoRepairTestClient(t, fake)
	if err := srv.customModels.SetDraft("qwen3:latest", "draft999", time.Time{}); err != nil {
		t.Fatal(err)
	}

	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:  "qwen3:latest",
		Prompt: "hi",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.DraftNumPredict != 4 {
		t.Fatalf("result.DraftNumPredict = %d, want fallback 4 (got tuning %+v, warnings %+v)", result.DraftNumPredict, result.DraftTuning, result.Warnings)
	}
	var seven *autoRepairDraftTune
	for i := range result.DraftTuning {
		if result.DraftTuning[i].DraftNumPredict == 7 {
			seven = &result.DraftTuning[i]
		}
	}
	if seven == nil || !strings.Contains(seven.Error, "verification failed") {
		t.Fatalf("draft_num_predict=7 tuning entry = %+v, want verification failure", seven)
	}
	rebuilt := fake.models["qwen3:latest"]
	if rebuilt == nil || rebuilt.draftNum != 4 {
		t.Fatalf("rebuilt model = %+v, want draft_num_predict=4 persisted", rebuilt)
	}
	foundWarning := false
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "draft_num_predict=7 was rejected") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("warnings = %+v, want rejection warning", result.Warnings)
	}
}

func TestAutoRepairRemoveDraftKeepsProjectorWithMultipleFromBlobs(t *testing.T) {
	state := autoRepairTestState()
	state.stops = nil
	state.hasDraft = true
	state.draftDigest = "draft999"
	state.omitDraftDirective = true
	projBlob := strings.Repeat("b", 64)
	state.hasProj = true
	state.projectorBlob = projBlob
	state.params["draft_num_predict"] = 5
	fake := newAutoRepairFake(t, "qwen3:latest", state)
	fake.existingBlobs = map[string]bool{"sha256:draft999": true}
	fake.computeErrorWithDraft = true
	srv := newAutoRepairTestClient(t, fake)
	if err := srv.customModels.SetDraft("qwen3:latest", "draft999", time.Time{}); err != nil {
		t.Fatal(err)
	}

	preview, _, _, err := srv.buildAutoRepairPreview(t.Context(), "qwen3:latest", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if !preview.CanRemoveDraft || !preview.RemoveDraftRecommended {
		t.Fatalf("preview = %+v, want remove-draft recovery option", preview)
	}

	result, err := srv.applyAutoRepair(t.Context(), autoRepairRequest{
		Model:       "qwen3:latest",
		Prompt:      "hi",
		RemoveDraft: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.DraftRemoved || result.DraftAttached || !result.Replaced {
		t.Fatalf("result = %+v", result)
	}
	rebuilt := fake.models["qwen3:latest"]
	if rebuilt == nil || rebuilt.hasDraft || !rebuilt.hasProj {
		t.Fatalf("rebuilt model = %+v, want draft removed and projector kept", rebuilt)
	}
	if _, ok := rebuilt.params["draft_num_predict"]; ok {
		t.Fatalf("draft_num_predict was not removed: %+v", rebuilt.params)
	}
	if len(fake.creates) == 0 {
		t.Fatal("no create request recorded")
	}
	last := fake.creates[len(fake.creates)-1]
	files, _ := last["files"].(map[string]any)
	if files["model.gguf"] != "sha256:modelblob" {
		t.Fatalf("files = %+v, want main model.gguf", files)
	}
	if files["mmproj.gguf"] != "sha256:"+projBlob {
		t.Fatalf("files = %+v, want preserved mmproj.gguf", files)
	}
	if _, ok := srv.customModels.GetDraft("qwen3:latest"); ok {
		t.Fatal("stored draft metadata was not cleared")
	}
}
