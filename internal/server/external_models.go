package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gense/ollama-manager/internal/ollama"
)

// ExternalModelRecord stores metadata and configuration for a remote/external
// model served via an OpenAI-compatible API (e.g., oMLX, vLLM, LM Studio).
type ExternalModelRecord struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	URL              string    `json:"url"`
	APIKey           string    `json:"api_key,omitempty"`
	Capabilities     []string  `json:"capabilities,omitempty"`
	Provider         string    `json:"provider,omitempty"`
	ContextLength    int64     `json:"context_length,omitempty"`
	ReasoningEfforts []string  `json:"reasoning_efforts,omitempty"`
	ReasoningDefault string    `json:"reasoning_default,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	Disabled         bool      `json:"disabled,omitempty"`
}

type externalModelsFile struct {
	Models map[string]ExternalModelRecord `json:"models"`
}

type externalModelsStore struct {
	path            string
	mu              sync.RWMutex
	models          map[string]ExternalModelRecord
	providerChecked map[string]time.Time
}

func newExternalModelsStore(path string) *externalModelsStore {
	return &externalModelsStore{
		path:            path,
		models:          make(map[string]ExternalModelRecord),
		providerChecked: make(map[string]time.Time),
	}
}

func (s *externalModelsStore) Load() error {
	if s.path == "" {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var file externalModelsFile
	if err := json.Unmarshal(data, &file); err != nil {
		if q := quarantineCorrupt(s.path); q != "" {
			return fmt.Errorf("external_models: corrupt %s quarantined to %s: %w", s.path, q, err)
		}
		return fmt.Errorf("external_models: corrupt %s (quarantine failed): %w", s.path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if file.Models != nil {
		s.models = file.Models
	} else {
		s.models = make(map[string]ExternalModelRecord)
	}
	for k, v := range s.models {
		if v.ID == "" {
			v.ID = k
			s.models[k] = v
		}
	}
	return nil
}

func (s *externalModelsStore) IsExternal(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.models[name]; ok {
		return true
	}
	if strings.HasSuffix(name, ":latest") {
		if _, ok := s.models[strings.TrimSuffix(name, ":latest")]; ok {
			return true
		}
	} else {
		if _, ok := s.models[name+":latest"]; ok {
			return true
		}
	}
	return false
}

func (s *externalModelsStore) Get(name string) (ExternalModelRecord, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ExternalModelRecord{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rec, ok := s.models[name]; ok {
		if rec.ID == "" {
			rec.ID = name
		}
		return rec, true
	}
	if strings.HasSuffix(name, ":latest") {
		trimmed := strings.TrimSuffix(name, ":latest")
		if rec, ok := s.models[trimmed]; ok {
			if rec.ID == "" {
				rec.ID = trimmed
			}
			return rec, true
		}
	} else {
		withLatest := name + ":latest"
		if rec, ok := s.models[withLatest]; ok {
			if rec.ID == "" {
				rec.ID = withLatest
			}
			return rec, true
		}
	}
	return ExternalModelRecord{}, false
}

var (
	errExternalNotFound     = errors.New("external model not found")
	errExternalPairConflict = errors.New("another external model already uses this name and endpoint")
)

const maskedAPIKey = "••••••••"

func sameExternalPair(nameA, urlA, nameB, urlB string) bool {
	return strings.TrimSpace(nameA) == strings.TrimSpace(nameB) &&
		normalizeOpenAIEndpoint(urlA) == normalizeOpenAIEndpoint(urlB)
}

func (s *externalModelsStore) allocateID(name, targetURL string) string {
	if _, ok := s.models[name]; !ok {
		return name
	}
	sum := sha256.Sum256([]byte(normalizeOpenAIEndpoint(targetURL)))
	base := name + "@ext-" + hex.EncodeToString(sum[:])[:12]
	if _, ok := s.models[base]; !ok {
		return base
	}
	for i := 1; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, ok := s.models[cand]; !ok {
			return cand
		}
	}
}

func (s *externalModelsStore) findPair(name, targetURL string) (ExternalModelRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	k, ok := s.findPairLocked(name, targetURL)
	if !ok {
		return ExternalModelRecord{}, false
	}
	return s.models[k], true
}

func (s *externalModelsStore) validateUpsert(id, name, targetURL string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	key, exists := s.resolveKeyLocked(id)
	if !exists {
		return errExternalNotFound
	}
	if owner, clash := s.findPairLocked(name, targetURL); clash && owner != key {
		return errExternalPairConflict
	}
	return nil
}

func (s *externalModelsStore) resolveKeyLocked(id string) (string, bool) {
	if _, ok := s.models[id]; ok {
		return id, true
	}
	if strings.HasSuffix(id, ":latest") {
		trimmed := strings.TrimSuffix(id, ":latest")
		if _, ok := s.models[trimmed]; ok {
			return trimmed, true
		}
		return "", false
	}
	if _, ok := s.models[id+":latest"]; ok {
		return id + ":latest", true
	}
	return "", false
}

func (s *externalModelsStore) findPairLocked(name, targetURL string) (string, bool) {
	for k, v := range s.models {
		if sameExternalPair(v.Name, v.URL, name, targetURL) {
			return k, true
		}
	}
	return "", false
}

func (s *externalModelsStore) Register(name, targetURL, apiKey string, capabilities []string, disabled bool) error {
	_, err := s.Upsert("", name, targetURL, apiKey, capabilities, disabled, "")
	return err
}

func (s *externalModelsStore) Upsert(id, name, targetURL, apiKey string, capabilities []string, disabled bool, provider string) (ExternalModelRecord, error) {
	name = strings.TrimSpace(name)
	targetURL = strings.TrimSpace(targetURL)
	apiKey = strings.TrimSpace(apiKey)
	id = strings.TrimSpace(id)
	if name == "" {
		return ExternalModelRecord{}, errors.New("missing model name")
	}
	if targetURL == "" {
		return ExternalModelRecord{}, errors.New("missing model endpoint URL")
	}
	if len(capabilities) == 0 {
		capabilities = []string{"completion", "tools", "thinking"}
	}
	if apiKey == maskedAPIKey {
		apiKey = ""
	}

	s.mu.Lock()
	var key string
	var rec ExternalModelRecord
	var exists bool
	if id != "" {
		key, exists = s.resolveKeyLocked(id)
		if !exists {
			s.mu.Unlock()
			return ExternalModelRecord{}, errExternalNotFound
		}
		rec = s.models[key]
		if owner, clash := s.findPairLocked(name, targetURL); clash && owner != key {
			s.mu.Unlock()
			return ExternalModelRecord{}, errExternalPairConflict
		}
	} else {
		if owner, ok := s.findPairLocked(name, targetURL); ok {
			key = owner
			rec = s.models[key]
			exists = true
		} else {
			key = s.allocateID(name, targetURL)
		}
	}

	fieldsChanged := !exists || rec.Name != name || rec.URL != targetURL || (apiKey != "" && rec.APIKey != apiKey)
	if apiKey == "" && exists {
		// A blank key on an existing record means "keep what is stored",
		// including when the endpoint moves: wiping it would lose the secret
		// the user cannot recover.
		apiKey = rec.APIKey
	}
	rec.ID = key
	rec.Name = name
	rec.URL = targetURL
	rec.APIKey = apiKey
	rec.Capabilities = capabilities
	rec.Disabled = disabled
	if fieldsChanged {
		rec.Provider = provider
		// A new name/URL/api key targets a possibly different model: drop the
		// cached context window and reasoning config so RefreshProviders re-probes it.
		rec.ContextLength = 0
		rec.ReasoningEfforts = nil
		rec.ReasoningDefault = ""
		delete(s.providerChecked, key)
	} else if provider != "" {
		rec.Provider = provider
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	s.models[key] = rec
	s.mu.Unlock()

	if err := s.save(); err != nil {
		return ExternalModelRecord{}, err
	}
	return rec, nil
}

// SetContextLength records the advertised context window for an existing model.
// Non-positive values are ignored so a failed probe never clears a good value.
func (s *externalModelsStore) SetContextLength(id string, n int64) {
	if s == nil || n <= 0 {
		return
	}
	s.mu.Lock()
	key, ok := s.resolveKeyLocked(id)
	if !ok {
		s.mu.Unlock()
		return
	}
	rec := s.models[key]
	if rec.ContextLength == n {
		s.mu.Unlock()
		return
	}
	rec.ContextLength = n
	s.models[key] = rec
	s.mu.Unlock()
	_ = s.save()
}

// SetReasoningConfig records the advertised reasoning efforts and default for
// an existing model. Empty inputs are ignored so a failed probe never clears
// previously discovered values.
func (s *externalModelsStore) SetReasoningConfig(id string, efforts []string, def string) {
	def = strings.TrimSpace(def)
	if s == nil || (len(efforts) == 0 && def == "") {
		return
	}
	s.mu.Lock()
	key, ok := s.resolveKeyLocked(id)
	if !ok {
		s.mu.Unlock()
		return
	}
	rec := s.models[key]
	changed := false
	if len(efforts) > 0 && !equalStringSlices(rec.ReasoningEfforts, efforts) {
		rec.ReasoningEfforts = append([]string(nil), efforts...)
		changed = true
	}
	if def != "" && rec.ReasoningDefault != def {
		rec.ReasoningDefault = def
		changed = true
	}
	if !changed {
		s.mu.Unlock()
		return
	}
	s.models[key] = rec
	s.mu.Unlock()
	_ = s.save()
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *externalModelsStore) ToggleDisabled(name string) (bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return false, errors.New("missing model name")
	}
	s.mu.Lock()
	rec, exists := s.models[name]
	targetKey := name
	if !exists && strings.HasSuffix(name, ":latest") {
		targetKey = strings.TrimSuffix(name, ":latest")
		rec, exists = s.models[targetKey]
	}
	if !exists {
		s.mu.Unlock()
		return false, errors.New("external model not found")
	}
	rec.Disabled = !rec.Disabled
	s.models[targetKey] = rec
	newDisabled := rec.Disabled
	s.mu.Unlock()

	if err := s.save(); err != nil {
		return false, err
	}
	return newDisabled, nil
}

func (s *externalModelsStore) Unregister(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	s.mu.Lock()
	existed := false
	if _, ok := s.models[name]; ok {
		delete(s.models, name)
		delete(s.providerChecked, name)
		existed = true
	} else if strings.HasSuffix(name, ":latest") {
		trimmed := strings.TrimSuffix(name, ":latest")
		if _, ok := s.models[trimmed]; ok {
			delete(s.models, trimmed)
			delete(s.providerChecked, trimmed)
			existed = true
		}
	} else {
		withLatest := name + ":latest"
		if _, ok := s.models[withLatest]; ok {
			delete(s.models, withLatest)
			delete(s.providerChecked, withLatest)
			existed = true
		}
	}
	s.mu.Unlock()

	if !existed {
		return nil
	}
	return s.save()
}

func (s *externalModelsStore) All() map[string]ExternalModelRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	res := make(map[string]ExternalModelRecord, len(s.models))
	for k, v := range s.models {
		res[k] = v
	}
	return res
}

func (s *externalModelsStore) save() error {
	if s.path == "" {
		return nil
	}
	// Full write lock for the whole snapshot+write: concurrent saves share
	// the same ".tmp" file, so they must serialize (last writer wins, but
	// the file on disk is always complete and valid).
	s.mu.Lock()
	defer s.mu.Unlock()
	file := externalModelsFile{
		Models: make(map[string]ExternalModelRecord, len(s.models)),
	}
	for k, v := range s.models {
		file.Models[k] = v
	}

	return writeJSONFileAtomic(s.path, file, 0o600)
}

// ---------- OpenAI API Protocol Types ----------

type openAIChatRequest struct {
	Model              string               `json:"model"`
	Messages           []openAIMessage      `json:"messages"`
	Stream             bool                 `json:"stream"`
	Temperature        *float64             `json:"temperature,omitempty"`
	TopP               *float64             `json:"top_p,omitempty"`
	TopK               *int                 `json:"top_k,omitempty"`
	MaxTokens          *int                 `json:"max_tokens,omitempty"`
	Stop               any                  `json:"stop,omitempty"`
	FrequencyPenalty   *float64             `json:"frequency_penalty,omitempty"`
	PresencePenalty    *float64             `json:"presence_penalty,omitempty"`
	ReasoningEffort    string               `json:"reasoning_effort,omitempty"`
	EnableThinking     *bool                `json:"enable_thinking,omitempty"`
	ChatTemplateKwargs map[string]any       `json:"chat_template_kwargs,omitempty"`
	Thinking           any                  `json:"thinking,omitempty"`
	Tools              any                  `json:"tools,omitempty"`
	StreamOptions      *openAIStreamOptions `json:"stream_options,omitempty"`
}

type openAIStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIMessage struct {
	Role             string           `json:"role"`
	Name             string           `json:"name,omitempty"`
	Content          any              `json:"content"` // string or []openAIContentPart
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	ToolCalls        []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"`
}

type pendingExtToolCall struct {
	id   string
	name string
}

func snapshotSortedToolCalls(acc map[int]*ollama.ToolCall) []ollama.ToolCall {
	if len(acc) == 0 {
		return nil
	}
	keys := make([]int, 0, len(acc))
	for idx := range acc {
		keys = append(keys, idx)
	}
	sort.Ints(keys)
	out := make([]ollama.ToolCall, 0, len(keys))
	for _, idx := range keys {
		tc := acc[idx]
		if tc == nil {
			continue
		}
		cp := *tc
		cp.Function.Arguments = append(json.RawMessage(nil), tc.Function.Arguments...)
		out = append(out, cp)
	}
	return out
}

type openAIContentPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *openAIImageURL `json:"image_url,omitempty"`
}

type openAIImageURL struct {
	URL string `json:"url"`
}

type openAITool struct {
	Type     string         `json:"type"`
	Function openAIFunction `json:"function"`
}

type openAIFunction struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
}

type openAIToolCall struct {
	Index    int                `json:"index,omitempty"`
	ID       string             `json:"id,omitempty"`
	Type     string             `json:"type,omitempty"`
	Function openAIFunctionCall `json:"function"`
}

type openAIFunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type openAIChatCompletionChunk struct {
	ID      string `json:"id"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role             string           `json:"role"`
			Content          string           `json:"content"`
			ReasoningContent string           `json:"reasoning_content"`
			Reasoning        string           `json:"reasoning"`
			ToolCalls        []openAIToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

type openAIChatCompletionResponse struct {
	ID      string `json:"id"`
	Choices []struct {
		Message struct {
			Role             string           `json:"role"`
			Content          string           `json:"content"`
			ReasoningContent string           `json:"reasoning_content"`
			ToolCalls        []openAIToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error,omitempty"`
}

func normalizeOpenAIEndpoint(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	rawURL = strings.TrimRight(rawURL, "/")
	if strings.HasSuffix(rawURL, "/chat/completions") {
		return rawURL
	}
	if strings.HasSuffix(rawURL, "/v1") {
		return rawURL + "/chat/completions"
	}
	if strings.Contains(rawURL, "/v1/") {
		return rawURL + "/chat/completions"
	}
	return rawURL + "/v1/chat/completions"
}

// ---------- Capability Probing ----------

// ExternalModelProbeResult details the test and detected capabilities.
type ExternalModelProbeResult struct {
	Connected    bool     `json:"connected"`
	Vision       bool     `json:"vision"`
	Tools        bool     `json:"tools"`
	Thinking     bool     `json:"thinking"`
	Capabilities []string `json:"capabilities"`
	Model        string   `json:"model"`
	Provider     string   `json:"provider,omitempty"`
	MaxContext   int64    `json:"max_context,omitempty"`
	LatencyMs    int64    `json:"latency_ms"`
	Message      string   `json:"message,omitempty"`
	ModelFound   bool     `json:"model_found"`
}

// ProbeExternalModel checks connectivity and reads model capabilities from the
// /models listing metadata without sending chat completions or spending tokens.
func ProbeExternalModel(ctx context.Context, targetURL, apiKey, modelName string) (*ExternalModelProbeResult, error) {
	targetURL = strings.TrimSpace(targetURL)
	apiKey = strings.TrimSpace(apiKey)
	modelName = strings.TrimSpace(modelName)
	if targetURL == "" {
		return nil, errors.New("URL de endpoint requerida")
	}
	if modelName == "" {
		return nil, errors.New("Nombre del modelo requerido")
	}

	endpoint := normalizeOpenAIEndpoint(targetURL)
	start := time.Now()
	info, err := fetchExternalListing(ctx, endpoint, apiKey, modelName, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("no se pudo conectar con %s: %w", targetURL, err)
	}
	latency := time.Since(start).Milliseconds()

	vision, thinking, tools := deriveExternalCapabilities(info)
	caps := externalCapabilitiesList(vision, thinking, tools)

	return &ExternalModelProbeResult{
		Connected:    true,
		Vision:       vision,
		Tools:        tools,
		Thinking:     thinking,
		Capabilities: caps,
		Model:        modelName,
		Provider:     info.Provider,
		MaxContext:   info.MaxContext,
		LatencyMs:    latency,
		ModelFound:   info.Found,
	}, nil
}

func canonicalProviderLabel(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || strings.EqualFold(v, "system") {
		return ""
	}
	if strings.EqualFold(v, "omlx") {
		return "oMLX"
	}
	return v
}

func externalModelsEndpoint(normalizedEndpoint string) string {
	return strings.TrimSuffix(normalizedEndpoint, "/chat/completions") + "/models"
}

// externalListingInfo captures provider, context and capability metadata
// discovered from a GET /v1/models listing. Nil capability pointers mean the
// server did not advertise that capability.
type externalListingInfo struct {
	Provider         string
	MaxContext       int64
	Vision           *bool
	Thinking         *bool
	Tools            *bool
	ReasoningEfforts []string
	ReasoningDefault string
	// Found reports whether the requested model id appeared in the provider's
	// /models listing. It stays false for legacy callers that only need metadata.
	Found bool
}

// ExternalModelDiscovery is one model advertised by an OpenAI-compatible
// endpoint's /models listing, with the capabilities derived from its metadata.
type ExternalModelDiscovery struct {
	ID               string   `json:"id"`
	Provider         string   `json:"provider,omitempty"`
	MaxContext       int64    `json:"max_context,omitempty"`
	Capabilities     []string `json:"capabilities"`
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	ReasoningDefault string   `json:"reasoning_default,omitempty"`
}

// Capabilities a provider does not advertise keep their stored/manual value.
func externalCapabilitiesForSave(info externalListingInfo, existing []string) []string {
	vision, thinking, tools := deriveExternalCapabilities(info)
	if len(existing) > 0 {
		if info.Vision == nil {
			vision = capabilityListContains(existing, "vision")
		}
		if info.Thinking == nil {
			thinking = capabilityListContains(existing, "thinking")
		}
		if info.Tools == nil {
			tools = capabilityListContains(existing, "tools")
		}
	}
	return externalCapabilitiesList(vision, thinking, tools)
}

func capabilityListContains(caps []string, want string) bool {
	for _, c := range caps {
		if strings.EqualFold(strings.TrimSpace(c), want) {
			return true
		}
	}
	return false
}

type externalListingModel struct {
	ID                     string         `json:"id"`
	OwnedBy                string         `json:"owned_by"`
	ModelType              string         `json:"model_type"`
	EngineType             string         `json:"engine_type"`
	MaxContextWindow       int64          `json:"max_context_window"`
	ModelContextLength     int64          `json:"model_context_length"`
	ThinkingDefault        any            `json:"thinking_default"`
	ReasoningLevels        any            `json:"reasoning_levels"`
	ThinkingModes          any            `json:"thinking_modes"`
	ReasoningEffortOptions []any          `json:"reasoning_effort_options"`
	ReasoningEffortDefault any            `json:"reasoning_effort_default"`
	IsHelper               any            `json:"is_helper"`
	MaxModelLen            int64          `json:"max_model_len"`
	MaxContextLength       int64          `json:"max_context_length"`
	ContextLength          int64          `json:"context_length"`
	Nctx                   int64          `json:"n_ctx"`
	Meta                   map[string]any `json:"meta"`

	// Capability metadata shapes used by OpenAI-compatible providers.
	Vision                  any            `json:"vision"`
	Reasoning               any            `json:"reasoning"`
	Thinking                any            `json:"thinking"`
	SupportsReasoning       any            `json:"supports_reasoning"`
	SupportsThinking        any            `json:"supports_thinking"`
	ReasoningEfforts        []any          `json:"reasoning_efforts"`
	ReasoningDefault        any            `json:"reasoning_default"`
	Capabilities            any            `json:"capabilities"`
	Modalities              any            `json:"modalities"`
	InputModalities         any            `json:"input_modalities"`
	Architecture            map[string]any `json:"architecture"`
	Tools                   any            `json:"tools"`
	ToolCalls               any            `json:"tool_calls"`
	FunctionCalling         any            `json:"function_calling"`
	SupportsTools           any            `json:"supports_tools"`
	SupportsFunctionCalling any            `json:"supports_function_calling"`
}

func looseBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes", "on", "enabled", "supported":
			return true, true
		case "false", "0", "no", "off", "disabled", "none":
			return false, true
		}
	case float64:
		if x == 0 {
			return false, true
		}
		if x == 1 {
			return true, true
		}
	}
	return false, false
}

func anyStringList(v any) []string {
	switch x := v.(type) {
	case string:
		if s := strings.TrimSpace(x); s != "" {
			return []string{s}
		}
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func containsAnyFold(values []string, needles ...string) bool {
	for _, v := range values {
		lv := strings.ToLower(strings.TrimSpace(v))
		for _, n := range needles {
			if lv == strings.ToLower(n) {
				return true
			}
		}
	}
	return false
}

func hasVisionModality(values []string) bool {
	for _, v := range values {
		lv := strings.ToLower(v)
		if strings.Contains(lv, "image") || strings.Contains(lv, "vision") || strings.Contains(lv, "multimodal") {
			return true
		}
	}
	return false
}

// hasVisionModelType recognizes provider model_type labels that advertise a
// vision-language model (VLM, image, vision, multimodal) without matching any
// concrete model name.
func hasVisionModelType(values []string) bool {
	for _, v := range values {
		lv := strings.ToLower(strings.TrimSpace(v))
		if lv == "" {
			continue
		}
		if strings.Contains(lv, "vlm") || strings.Contains(lv, "vision") ||
			strings.Contains(lv, "image") || strings.Contains(lv, "multimodal") {
			return true
		}
	}
	return false
}

func int64FromAny(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case json.Number:
		n, err := x.Int64()
		if err == nil {
			return n
		}
	case string:
		var n int64
		if _, err := fmt.Sscan(strings.TrimSpace(x), &n); err == nil {
			return n
		}
	}
	return 0
}

func listingContextLength(m externalListingModel) int64 {
	for _, n := range []int64{m.MaxModelLen, m.MaxContextLength, m.ContextLength, m.Nctx, m.MaxContextWindow, m.ModelContextLength} {
		if n > 0 {
			return n
		}
	}
	if m.Meta != nil {
		for _, key := range []string{"n_ctx", "context_length", "max_model_len", "max_context_length", "n_ctx_train", "max_context_window", "model_context_length"} {
			if n := int64FromAny(m.Meta[key]); n > 0 {
				return n
			}
		}
	}
	return 0
}

func listingModelModalities(m externalListingModel) ([]string, bool) {
	if vals := anyStringList(m.InputModalities); len(vals) > 0 {
		return vals, true
	}
	if vals := anyStringList(m.Modalities); len(vals) > 0 {
		return vals, true
	}
	if m.Architecture != nil {
		if vals := anyStringList(m.Architecture["input_modalities"]); len(vals) > 0 {
			return vals, true
		}
		if vals := anyStringList(m.Architecture["modality"]); len(vals) > 0 {
			return vals, true
		}
	}
	return nil, false
}

func listingReasoningConfig(m externalListingModel) (efforts []string, def string) {
	var rawEfforts []any
	if len(m.ReasoningEfforts) > 0 {
		rawEfforts = m.ReasoningEfforts
	} else if m.Meta != nil {
		if list, ok := m.Meta["reasoning_efforts"].([]any); ok {
			rawEfforts = list
		}
	}
	for _, raw := range rawEfforts {
		s, ok := raw.(string)
		if !ok {
			continue
		}
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			efforts = append(efforts, trimmed)
		}
	}

	if s, ok := m.ReasoningDefault.(string); ok {
		def = strings.TrimSpace(s)
	} else if m.Meta != nil {
		if s, ok := m.Meta["reasoning_default"].(string); ok {
			def = strings.TrimSpace(s)
		}
	}
	if len(efforts) == 0 {
		efforts = anyStringList(m.ReasoningEffortOptions)
		if len(efforts) == 0 && m.Meta != nil {
			efforts = anyStringList(m.Meta["reasoning_effort_options"])
		}
	}
	if strings.TrimSpace(def) == "" {
		if s, ok := m.ReasoningEffortDefault.(string); ok {
			def = strings.TrimSpace(s)
		}
		if strings.TrimSpace(def) == "" && m.Meta != nil {
			if s, ok := m.Meta["reasoning_effort_default"].(string); ok {
				def = strings.TrimSpace(s)
			}
		}
	}
	return efforts, def
}

func listingModelCapabilityFlags(m externalListingModel) (vision, thinking, tools *bool) {
	if v, ok := looseBool(m.Vision); ok {
		vision = &v
	}
	if vision == nil {
		if mods, ok := listingModelModalities(m); ok {
			v := hasVisionModality(mods)
			vision = &v
		}
	}
	if vision == nil {
		if containsAnyFold(anyStringList(m.Capabilities), "vision", "image", "multimodal") {
			v := true
			vision = &v
		}
	}
	if vision == nil && m.Meta != nil {
		if v, ok := looseBool(m.Meta["vision"]); ok {
			vision = &v
		}
	}
	if vision == nil {
		modelTypes := anyStringList(m.ModelType)
		if len(modelTypes) == 0 && m.Meta != nil {
			modelTypes = anyStringList(m.Meta["model_type"])
		}
		if hasVisionModelType(modelTypes) {
			v := true
			vision = &v
		}
	}

	if m.ReasoningEfforts != nil {
		enabled := false
		for _, raw := range m.ReasoningEfforts {
			s, ok := raw.(string)
			if !ok {
				continue
			}
			s = strings.ToLower(strings.TrimSpace(s))
			if s == "" || s == "off" || s == "none" || s == "disabled" || s == "0" || s == "false" {
				continue
			}
			enabled = true
			break
		}
		thinking = &enabled
	}
	if thinking == nil {
		if raw, ok := m.ReasoningDefault.(string); ok {
			s := strings.ToLower(strings.TrimSpace(raw))
			if s != "" {
				v := s != "off" && s != "none" && s != "disabled" && s != "0" && s != "false"
				thinking = &v
			}
		}
	}
	if thinking == nil {
		for _, candidate := range []any{m.Reasoning, m.Thinking, m.SupportsReasoning, m.SupportsThinking} {
			if v, ok := looseBool(candidate); ok {
				thinking = &v
				break
			}
		}
	}
	if thinking == nil && m.Meta != nil {
		for _, key := range []string{"reasoning", "thinking", "supports_reasoning", "supports_thinking"} {
			if v, ok := looseBool(m.Meta[key]); ok {
				thinking = &v
				break
			}
		}
	}
	if thinking == nil && containsAnyFold(anyStringList(m.Capabilities), "thinking", "reasoning") {
		v := true
		thinking = &v
	}
	if thinking == nil && m.Meta != nil && containsAnyFold(anyStringList(m.Meta["capabilities"]), "thinking", "reasoning") {
		v := true
		thinking = &v
	}

	for _, candidate := range []any{m.Tools, m.ToolCalls, m.FunctionCalling, m.SupportsTools, m.SupportsFunctionCalling} {
		if v, ok := looseBool(candidate); ok {
			tools = &v
			break
		}
	}
	if tools == nil && m.Meta != nil {
		for _, key := range []string{"tools", "tool_calls", "function_calling", "supports_tools", "supports_function_calling"} {
			if v, ok := looseBool(m.Meta[key]); ok {
				tools = &v
				break
			}
		}
	}
	if tools == nil && containsAnyFold(anyStringList(m.Capabilities), "tools", "tool_calls", "function_calling", "tool_use") {
		v := true
		tools = &v
	}
	if tools == nil && m.Meta != nil && containsAnyFold(anyStringList(m.Meta["capabilities"]), "tools", "tool_calls", "function_calling", "tool_use") {
		v := true
		tools = &v
	}
	if vision == nil {
		engineTypes := anyStringList(m.EngineType)
		if m.Meta != nil {
			engineTypes = append(engineTypes, anyStringList(m.Meta["engine_type"])...)
		}
		if hasVisionModelType(engineTypes) {
			v := true
			vision = &v
		}
	}
	if thinking == nil {
		levels := anyStringList(m.ReasoningLevels)
		if len(levels) == 0 && m.Meta != nil {
			levels = anyStringList(m.Meta["reasoning_levels"])
		}
		if len(levels) > 0 {
			v := true
			thinking = &v
		}
	}
	if thinking == nil {
		if v, ok := looseBool(m.ThinkingDefault); ok && v {
			thinking = &v
		} else if m.Meta != nil {
			if v, ok := looseBool(m.Meta["thinking_default"]); ok && v {
				thinking = &v
			}
		}
	}
	return vision, thinking, tools
}

// deriveExternalCapabilities maps only explicit provider metadata to
// capabilities. Fields the provider is silent about stay false (except tools,
// which OpenAI-compatible providers commonly omit while supporting tool
// calls). Model names are never used: they are arbitrary labels.
func deriveExternalCapabilities(info externalListingInfo) (vision, thinking, tools bool) {
	if info.Vision != nil {
		vision = *info.Vision
	}
	if info.Thinking != nil {
		thinking = *info.Thinking
	}
	tools = true
	if info.Tools != nil {
		tools = *info.Tools
	}
	return vision, thinking, tools
}

func externalCapabilitiesList(vision, thinking, tools bool) []string {
	caps := []string{"completion"}
	if vision {
		caps = append(caps, "vision")
	}
	if thinking {
		caps = append(caps, "thinking")
	}
	if tools {
		caps = append(caps, "tools")
	}
	return caps
}

// fetchExternalListingModels queries the OpenAI-compatible /models endpoint and
// returns the advertised models.
func fetchExternalListingModels(ctx context.Context, normalizedEndpoint, apiKey string, timeout time.Duration) ([]externalListingModel, error) {
	models, err := fetchExternalListingURL(ctx, externalModelsEndpoint(normalizedEndpoint), apiKey, timeout)
	if err != nil {
		return nil, err
	}
	detailTimeout := timeout
	if detailTimeout > 3*time.Second {
		detailTimeout = 3 * time.Second
	}
	if extra, derr := fetchExternalModelDetails(ctx, normalizedEndpoint, apiKey, detailTimeout); derr == nil && len(extra) > 0 {
		models = mergeExternalListingModels(models, extra)
	}
	return models, nil
}

func fetchExternalListingURL(ctx context.Context, url, apiKey string, timeout time.Duration) ([]externalListingModel, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("error del servidor (código HTTP %d): %s", resp.StatusCode, msg)
	}
	var arr []externalListingModel
	if err := json.Unmarshal(body, &arr); err == nil && arr != nil {
		return arr, nil
	}
	var listing struct {
		Data []externalListingModel `json:"data"`
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return nil, fmt.Errorf("listado de modelos inválido: %w", err)
	}
	return listing.Data, nil
}

func externalModelsStatusEndpoint(normalizedEndpoint string) string {
	return strings.TrimSuffix(normalizedEndpoint, "/chat/completions") + "/models/status"
}

func externalAdminModelsEndpoint(normalizedEndpoint string) string {
	root := strings.TrimSuffix(normalizedEndpoint, "/chat/completions")
	root = strings.TrimSuffix(root, "/v1")
	return root + "/admin/api/models"
}

func fetchExternalModelDetails(ctx context.Context, normalizedEndpoint, apiKey string, timeout time.Duration) ([]externalListingModel, error) {
	urls := []string{
		externalModelsStatusEndpoint(normalizedEndpoint),
		externalAdminModelsEndpoint(normalizedEndpoint),
	}
	var out []externalListingModel
	var lastErr error
	for _, url := range urls {
		models, err := fetchExternalListingURL(ctx, url, apiKey, timeout)
		if err != nil {
			lastErr = err
			continue
		}
		out = append(out, models...)
	}
	return out, lastErr
}

func mergeExternalListingModels(base, extra []externalListingModel) []externalListingModel {
	index := map[string]int{}
	for i, m := range base {
		id := strings.TrimSpace(m.ID)
		if id != "" {
			index[id] = i
		}
	}
	for _, ex := range extra {
		id := strings.TrimSpace(ex.ID)
		if id == "" {
			continue
		}
		if i, ok := index[id]; ok {
			mergeExternalListingModel(&base[i], ex)
			continue
		}
		index[id] = len(base)
		base = append(base, ex)
	}
	return base
}

func mergeExternalListingModel(dst *externalListingModel, src externalListingModel) {
	if dst.OwnedBy == "" {
		dst.OwnedBy = src.OwnedBy
	}
	if dst.ModelType == "" {
		dst.ModelType = src.ModelType
	}
	if dst.EngineType == "" {
		dst.EngineType = src.EngineType
	}
	if dst.MaxModelLen == 0 {
		dst.MaxModelLen = src.MaxModelLen
	}
	if dst.MaxContextLength == 0 {
		dst.MaxContextLength = src.MaxContextLength
	}
	if dst.ContextLength == 0 {
		dst.ContextLength = src.ContextLength
	}
	if dst.Nctx == 0 {
		dst.Nctx = src.Nctx
	}
	if dst.MaxContextWindow == 0 {
		dst.MaxContextWindow = src.MaxContextWindow
	}
	if dst.ModelContextLength == 0 {
		dst.ModelContextLength = src.ModelContextLength
	}
	if dst.ThinkingDefault == nil {
		dst.ThinkingDefault = src.ThinkingDefault
	}
	if dst.ReasoningLevels == nil {
		dst.ReasoningLevels = src.ReasoningLevels
	}
	if dst.ThinkingModes == nil {
		dst.ThinkingModes = src.ThinkingModes
	}
	if len(dst.ReasoningEffortOptions) == 0 {
		dst.ReasoningEffortOptions = src.ReasoningEffortOptions
	}
	if dst.ReasoningEffortDefault == nil {
		dst.ReasoningEffortDefault = src.ReasoningEffortDefault
	}
	if dst.IsHelper == nil {
		dst.IsHelper = src.IsHelper
	}
	if dst.Vision == nil {
		dst.Vision = src.Vision
	}
	if dst.Reasoning == nil {
		dst.Reasoning = src.Reasoning
	}
	if dst.Thinking == nil {
		dst.Thinking = src.Thinking
	}
	if dst.SupportsReasoning == nil {
		dst.SupportsReasoning = src.SupportsReasoning
	}
	if dst.SupportsThinking == nil {
		dst.SupportsThinking = src.SupportsThinking
	}
	if len(dst.ReasoningEfforts) == 0 {
		dst.ReasoningEfforts = src.ReasoningEfforts
	}
	if dst.ReasoningDefault == nil {
		dst.ReasoningDefault = src.ReasoningDefault
	}
	if dst.Capabilities == nil {
		dst.Capabilities = src.Capabilities
	}
	if dst.Modalities == nil {
		dst.Modalities = src.Modalities
	}
	if dst.InputModalities == nil {
		dst.InputModalities = src.InputModalities
	}
	if dst.Architecture == nil {
		dst.Architecture = src.Architecture
	}
	if dst.Tools == nil {
		dst.Tools = src.Tools
	}
	if dst.ToolCalls == nil {
		dst.ToolCalls = src.ToolCalls
	}
	if dst.FunctionCalling == nil {
		dst.FunctionCalling = src.FunctionCalling
	}
	if dst.SupportsTools == nil {
		dst.SupportsTools = src.SupportsTools
	}
	if dst.SupportsFunctionCalling == nil {
		dst.SupportsFunctionCalling = src.SupportsFunctionCalling
	}
	if dst.Meta == nil {
		dst.Meta = src.Meta
	} else if src.Meta != nil {
		for k, v := range src.Meta {
			if _, ok := dst.Meta[k]; !ok {
				dst.Meta[k] = v
			}
		}
	}
}

func externalListingInfoFromModel(m externalListingModel) externalListingInfo {
	vision, thinking, tools := listingModelCapabilityFlags(m)
	efforts, reasoningDefault := listingReasoningConfig(m)
	return externalListingInfo{
		Provider:         canonicalProviderLabel(m.OwnedBy),
		MaxContext:       listingContextLength(m),
		Vision:           vision,
		Thinking:         thinking,
		Tools:            tools,
		ReasoningEfforts: efforts,
		ReasoningDefault: reasoningDefault,
		Found:            true,
	}
}

// fetchExternalListing queries the OpenAI-compatible /models endpoint and
// extracts provider, context and capability metadata for modelName. Only an
// exact id match is honored; unknown models yield zero values and no error.
func fetchExternalListing(ctx context.Context, normalizedEndpoint, apiKey, modelName string, timeout time.Duration) (externalListingInfo, error) {
	models, err := fetchExternalListingModels(ctx, normalizedEndpoint, apiKey, timeout)
	if err != nil {
		return externalListingInfo{}, err
	}
	for _, m := range models {
		if m.ID == modelName {
			return externalListingInfoFromModel(m), nil
		}
	}
	return externalListingInfo{}, nil
}

// ListExternalModels queries an OpenAI-compatible endpoint's /models listing
// and returns every advertised model with its derived capabilities. It never
// infers anything from model names: only explicit provider metadata is used.
func ListExternalModels(ctx context.Context, targetURL, apiKey string) ([]ExternalModelDiscovery, error) {
	targetURL = strings.TrimSpace(targetURL)
	if targetURL == "" {
		return nil, errors.New("URL de endpoint requerida")
	}
	apiKey = strings.TrimSpace(apiKey)
	endpoint := normalizeOpenAIEndpoint(targetURL)
	models, err := fetchExternalListingModels(ctx, endpoint, apiKey, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("no se pudo conectar con %s: %w", targetURL, err)
	}
	seen := map[string]bool{}
	out := make([]ExternalModelDiscovery, 0, len(models))
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if helper, ok := looseBool(m.IsHelper); ok && helper {
			continue
		}
		info := externalListingInfoFromModel(m)
		vision, thinking, tools := deriveExternalCapabilities(info)
		out = append(out, ExternalModelDiscovery{
			ID:               id,
			Provider:         info.Provider,
			MaxContext:       info.MaxContext,
			Capabilities:     externalCapabilitiesList(vision, thinking, tools),
			ReasoningEfforts: info.ReasoningEfforts,
			ReasoningDefault: info.ReasoningDefault,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].ID) < strings.ToLower(out[j].ID)
	})
	return out, nil
}

func fetchExternalListingInfo(ctx context.Context, normalizedEndpoint, apiKey, modelName string) externalListingInfo {
	info, _ := fetchExternalListing(ctx, normalizedEndpoint, apiKey, modelName, 2*time.Second)
	return info
}

// detectExternalProvider returns only the provider label for a model, keeping
// the historical single-value signature used by callers and tests.
func detectExternalProvider(ctx context.Context, normalizedEndpoint, apiKey, modelName string) string {
	return fetchExternalListingInfo(ctx, normalizedEndpoint, apiKey, modelName).Provider
}

func (s *externalModelsStore) RefreshProviders(ctx context.Context) {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	type target struct {
		key string
		rec ExternalModelRecord
	}
	var targets []target
	now := time.Now()
	s.mu.Lock()
	for k, v := range s.models {
		if v.Provider != "" && v.ContextLength > 0 {
			continue
		}
		if last, ok := s.providerChecked[k]; ok && now.Sub(last) < 5*time.Minute {
			continue
		}
		s.providerChecked[k] = now
		targets = append(targets, target{key: k, rec: v})
	}
	s.mu.Unlock()
	if len(targets) == 0 {
		return
	}

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	changed := false
	for _, tgt := range targets {
		tgt := tgt
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			info := fetchExternalListingInfo(ctx, normalizeOpenAIEndpoint(tgt.rec.URL), tgt.rec.APIKey, tgt.rec.Name)
			if info.Provider == "" && info.MaxContext <= 0 && len(info.ReasoningEfforts) == 0 && info.ReasoningDefault == "" {
				return
			}
			s.mu.Lock()
			if cur, ok := s.models[tgt.key]; ok &&
				cur.Name == tgt.rec.Name && cur.URL == tgt.rec.URL && cur.APIKey == tgt.rec.APIKey {
				dirty := false
				if cur.Provider == "" && info.Provider != "" {
					cur.Provider = info.Provider
					dirty = true
				}
				if cur.ContextLength <= 0 && info.MaxContext > 0 {
					cur.ContextLength = info.MaxContext
					dirty = true
				}
				if len(cur.ReasoningEfforts) == 0 && len(info.ReasoningEfforts) > 0 {
					cur.ReasoningEfforts = append([]string(nil), info.ReasoningEfforts...)
					dirty = true
				}
				if cur.ReasoningDefault == "" && info.ReasoningDefault != "" {
					cur.ReasoningDefault = info.ReasoningDefault
					dirty = true
				}
				if dirty {
					s.models[tgt.key] = cur
					changed = true
				}
			}
			s.mu.Unlock()
		}()
	}
	wg.Wait()
	if changed {
		_ = s.save()
	}
}

// ---------- Streaming Chat Client ----------

func (s *Server) chatExternal(ctx context.Context, ext ExternalModelRecord, req ollama.ChatRequest, onChunk func(ollama.ChatChunk) error) error {
	endpoint := normalizeOpenAIEndpoint(ext.URL)

	// Translate messages
	var openAIMsgs []openAIMessage
	var pendingToolCalls []pendingExtToolCall
	for msgIdx, m := range req.Messages {
		if m.Role == "user" {
			pendingToolCalls = nil
		}
		var content any = m.Content
		if len(m.Images) > 0 {
			var parts []openAIContentPart
			if m.Content != "" {
				parts = append(parts, openAIContentPart{Type: "text", Text: m.Content})
			}
			for _, img := range m.Images {
				dataURI := img
				if !strings.HasPrefix(dataURI, "data:") {
					dataURI = "data:image/png;base64," + img
				}
				parts = append(parts, openAIContentPart{
					Type:     "image_url",
					ImageURL: &openAIImageURL{URL: dataURI},
				})
			}
			content = parts
		}

		if m.Role == "assistant" && m.Thinking != "" {
			if s, ok := content.(string); ok && s != "" {
				content = strings.TrimSpace(stripThinkTags(s))
			}
		}

		var toolCalls []openAIToolCall
		for idx, tc := range m.ToolCalls {
			callID := fmt.Sprintf("call_%d_%d", msgIdx, idx)
			if m.Role == "assistant" {
				pendingToolCalls = append(pendingToolCalls, pendingExtToolCall{
					id:   callID,
					name: tc.Function.Name,
				})
			}
			rawArgs := bytes.TrimSpace(tc.Function.Arguments)
			argStr := "{}"
			if len(rawArgs) > 0 && json.Valid(rawArgs) {
				argStr = string(rawArgs)
			}
			toolCalls = append(toolCalls, openAIToolCall{
				Index: idx,
				ID:    callID,
				Type:  "function",
				Function: openAIFunctionCall{
					Name:      tc.Function.Name,
					Arguments: argStr,
				},
			})
		}

		var toolCallID string
		var msgName string
		if m.Role == "tool" {
			msgName = m.ToolName
			matchIdx := -1
			if m.ToolName != "" {
				for idx, p := range pendingToolCalls {
					if p.name == m.ToolName {
						matchIdx = idx
						break
					}
				}
			}
			if matchIdx == -1 && len(pendingToolCalls) > 0 {
				matchIdx = 0
			}
			if matchIdx >= 0 {
				toolCallID = pendingToolCalls[matchIdx].id
				pendingToolCalls = append(pendingToolCalls[:matchIdx], pendingToolCalls[matchIdx+1:]...)
			}
		}

		openAIMsgs = append(openAIMsgs, openAIMessage{
			Role:             m.Role,
			Name:             msgName,
			Content:          content,
			ReasoningContent: m.Thinking,
			ToolCalls:        toolCalls,
			ToolCallID:       toolCallID,
		})
	}

	payload := openAIChatRequest{
		Model:         ext.Name,
		Messages:      openAIMsgs,
		Stream:        true,
		Tools:         req.Tools,
		StreamOptions: &openAIStreamOptions{IncludeUsage: true},
	}

	if req.Think != nil {
		lvl := strings.ToLower(strings.TrimSpace(string(*req.Think)))
		if lvl == "none" || lvl == "disabled" || lvl == "false" || lvl == "0" {
			lvl = "off"
		}
		// Prefer an effort the provider itself advertised in /models
		// (e.g. "off", "xhigh" or "max") so the selected level is sent
		// verbatim instead of a generic approximation.
		effortFor := func(candidates ...string) string {
			for _, cand := range candidates {
				for _, raw := range ext.ReasoningEfforts {
					if e := strings.TrimSpace(raw); e != "" && strings.EqualFold(e, cand) {
						return e
					}
				}
			}
			return ""
		}
		setThink := func(enabled bool, kwargsEffort, effort string, budget int) {
			on := enabled
			payload.EnableThinking = &on
			payload.ReasoningEffort = effort
			payload.ChatTemplateKwargs = map[string]any{
				"enable_thinking":  enabled,
				"reasoning_effort": kwargsEffort,
			}
			if enabled {
				payload.Thinking = map[string]any{
					"type":          "enabled",
					"budget_tokens": budget,
				}
			} else {
				payload.Thinking = map[string]any{
					"type":          "disabled",
					"budget_tokens": 0,
				}
			}
		}
		switch lvl {
		case "off":
			effort := effortFor("off", "none")
			if effort == "" {
				effort = "none"
			}
			setThink(false, effort, effort, 0)
		case "minimal", "low":
			effort := effortFor(lvl, "low")
			if effort == "" {
				effort = "low"
			}
			setThink(true, effort, effort, 2048)
		case "medium":
			effort := effortFor("medium")
			if effort == "" {
				effort = "medium"
			}
			setThink(true, effort, effort, 8192)
		case "high":
			effort := effortFor("high")
			if effort == "" {
				effort = "high"
			}
			setThink(true, effort, effort, 24576)
		case "xhigh", "max":
			effort := effortFor(lvl, "xhigh")
			kwargsEffort := effort
			if effort == "" {
				effort = "high"
				kwargsEffort = "xhigh"
			}
			setThink(true, kwargsEffort, effort, 65536)
		}
	}

	if req.Options != nil {
		if v, ok := req.Options["temperature"].(float64); ok {
			payload.Temperature = &v
		}
		if v, ok := req.Options["top_p"].(float64); ok {
			payload.TopP = &v
		}
		if v, ok := req.Options["top_k"].(float64); ok && v > 0 {
			vi := int(v)
			payload.TopK = &vi
		} else if v, ok := req.Options["top_k"].(int); ok && v > 0 {
			payload.TopK = &v
		}
		if v, ok := req.Options["num_predict"].(float64); ok && v > 0 {
			vi := int(v)
			payload.MaxTokens = &vi
		} else if v, ok := req.Options["max_tokens"].(float64); ok && v > 0 {
			vi := int(v)
			payload.MaxTokens = &vi
		}
		if v, ok := req.Options["stop"]; ok && v != nil {
			payload.Stop = v
		}
		if v, ok := req.Options["presence_penalty"].(float64); ok {
			payload.PresencePenalty = &v
		}
		if v, ok := req.Options["frequency_penalty"].(float64); ok {
			payload.FrequencyPenalty = &v
		} else if v, ok := req.Options["repeat_penalty"].(float64); ok && v > 1.0 {
			// Convert repeat_penalty (~1.1) to frequency_penalty (~0.1-0.2)
			fp := (v - 1.0) * 2.0
			payload.FrequencyPenalty = &fp
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if ext.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+ext.APIKey)
	}

	httpClient := &http.Client{}
	doPost := func(url string, body []byte) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("create request: %w", err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "text/event-stream")
		if ext.APIKey != "" {
			r.Header.Set("Authorization", "Bearer "+ext.APIKey)
		}
		return httpClient.Do(r)
	}
	resp, err := doPost(endpoint, bodyBytes)
	if err != nil {
		// Try without /v1/ fallback
		if strings.HasSuffix(endpoint, "/v1/chat/completions") {
			altEndpoint := strings.TrimSuffix(endpoint, "/v1/chat/completions") + "/chat/completions"
			if resp2, err3 := doPost(altEndpoint, bodyBytes); err3 == nil {
				resp = resp2
				endpoint = altEndpoint
				err = nil
			}
		}
		if err != nil {
			return fmt.Errorf("error al conectar con modelo externo (%s): %w", ext.URL, err)
		}
	}
	// Some OpenAI-compatible servers (oMLX, LM Studio, older vLLM) reject
	// extended thinking/reasoning params with 400. Retry in stages so thinking
	// levels survive when only specific vendor fields are unsupported.
	hasExtended := payload.EnableThinking != nil || payload.ReasoningEffort != "" || payload.Thinking != nil || payload.ChatTemplateKwargs != nil || payload.TopK != nil || payload.StreamOptions != nil
	if resp.StatusCode >= 400 && hasExtended {
		retryWith := func(candidate openAIChatRequest) {
			if resp.StatusCode < 400 {
				return
			}
			candBytes, mErr := json.Marshal(candidate)
			if mErr != nil {
				return
			}
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp2, err2 := doPost(endpoint, candBytes); err2 == nil {
				resp = resp2
			}
		}
		core := openAIChatRequest{
			Model:       payload.Model,
			Messages:    payload.Messages,
			Stream:      true,
			Temperature: payload.Temperature,
			TopP:        payload.TopP,
			MaxTokens:   payload.MaxTokens,
			Stop:        payload.Stop,
			Tools:       payload.Tools,
		}
		// Stage 2: keep reasoning_effort and chat_template_kwargs (drop thinking, enable_thinking, top_k, stream_options).
		if payload.ReasoningEffort != "" || payload.ChatTemplateKwargs != nil {
			stage2 := core
			stage2.ReasoningEffort = payload.ReasoningEffort
			stage2.ChatTemplateKwargs = payload.ChatTemplateKwargs
			retryWith(stage2)
		}
		// Stage 3: keep reasoning_effort only.
		if payload.ReasoningEffort != "" && payload.ChatTemplateKwargs != nil {
			stage3 := core
			stage3.ReasoningEffort = payload.ReasoningEffort
			retryWith(stage3)
		}
		// Stage 4: minimal core fields only.
		retryWith(core)
	}
	if resp.StatusCode >= 400 {
		errBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var errObj openAIChatCompletionResponse
		_ = json.Unmarshal(errBytes, &errObj)
		if errObj.Error != nil && errObj.Error.Message != "" {
			return fmt.Errorf("error del modelo externo (%d): %s", resp.StatusCode, errObj.Error.Message)
		}
		return fmt.Errorf("error del modelo externo (HTTP %d): %s", resp.StatusCode, string(errBytes))
	}
	defer resp.Body.Close()

	// Tool calls aggregation accumulator
	toolCallsAcc := make(map[int]*ollama.ToolCall)
	slotByID := make(map[string]int)
	idBySlot := make(map[int]string)
	lastSlotForIdx := make(map[int]int)
	nextSlot := 0

	scanner := bufio.NewScanner(resp.Body)
	// Larger buffer for large completions or image responses
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	var lastUsagePromptTokens, lastUsageCompletionTokens int
	var totalContentLen int
	var lastFinishReason string
	var rawFallback strings.Builder

	for scanner.Scan() {
		rawLine := scanner.Text()
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}

		if !strings.HasPrefix(line, "data:") {
			// Keep non-SSE lines: some servers ignore stream:true and
			// return a single JSON chat-completion object instead.
			rawFallback.WriteString(rawLine)
			rawFallback.WriteByte('\n')
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}

		var chunk openAIChatCompletionChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}

		if chunk.Usage != nil {
			lastUsagePromptTokens = chunk.Usage.PromptTokens
			lastUsageCompletionTokens = chunk.Usage.CompletionTokens
		}

		if len(chunk.Choices) == 0 {
			continue
		}

		choice := chunk.Choices[0]
		delta := choice.Delta

		// Parse reasoning delta
		thinkingDelta := delta.ReasoningContent
		if thinkingDelta == "" {
			thinkingDelta = delta.Reasoning
		}
		totalContentLen += len(delta.Content) + len(thinkingDelta)

		// Parse tool calls delta
		var emittedToolCalls []ollama.ToolCall
		if len(delta.ToolCalls) > 0 {
			for _, tc := range delta.ToolCalls {
				slot := tc.Index
				if tc.ID != "" {
					if existingSlot, ok := slotByID[tc.ID]; ok {
						slot = existingSlot
					} else if prevID := idBySlot[tc.Index]; prevID != "" && prevID != tc.ID {
						for toolCallsAcc[nextSlot] != nil {
							nextSlot++
						}
						slot = nextSlot
						nextSlot++
						slotByID[tc.ID] = slot
						idBySlot[slot] = tc.ID
						lastSlotForIdx[tc.Index] = slot
					} else {
						slot = tc.Index
						slotByID[tc.ID] = slot
						idBySlot[slot] = tc.ID
						lastSlotForIdx[tc.Index] = slot
						if slot >= nextSlot {
							nextSlot = slot + 1
						}
					}
				} else if mappedSlot, ok := lastSlotForIdx[tc.Index]; ok {
					slot = mappedSlot
				}

				acc, exists := toolCallsAcc[slot]
				if !exists {
					acc = &ollama.ToolCall{
						Type: "function",
					}
					acc.Function.Name = tc.Function.Name
					acc.Function.Index = slot
					toolCallsAcc[slot] = acc
				}
				if tc.Function.Name != "" {
					acc.Function.Name = tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					acc.Function.Arguments = append(acc.Function.Arguments, []byte(tc.Function.Arguments)...)
				}
			}
			emittedToolCalls = snapshotSortedToolCalls(toolCallsAcc)
		}

		outChunk := ollama.ChatChunk{
			Model:     req.Model,
			CreatedAt: time.Now().UTC(),
			Done:      false,
			Message: ollama.ChatMessage{
				Role:      "assistant",
				Content:   delta.Content,
				Thinking:  thinkingDelta,
				ToolCalls: emittedToolCalls,
			},
		}

		if choice.FinishReason != nil && *choice.FinishReason != "" {
			outChunk.DoneReason = *choice.FinishReason
			lastFinishReason = *choice.FinishReason
		}

		if err := onChunk(outChunk); err != nil {
			return err
		}
	}

	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("error leyendo stream: %w", err)
	}

	if lastFinishReason == "error" && totalContentLen == 0 {
		return fmt.Errorf("el servidor del modelo externo (%s) reportó un error al procesar la solicitud (finish_reason: error)", ext.Name)
	}

	// Fallback: server returned plain JSON instead of SSE (stream ignored).
	if totalContentLen == 0 && len(toolCallsAcc) == 0 {
		if raw := strings.TrimSpace(rawFallback.String()); raw != "" {
			var directResp openAIChatCompletionResponse
			if err := json.Unmarshal([]byte(raw), &directResp); err == nil && len(directResp.Choices) > 0 {
				msg := directResp.Choices[0].Message
				if msg.Content != "" || len(msg.ToolCalls) > 0 || msg.ReasoningContent != "" {
					var emitted []ollama.ToolCall
					for idx, tc := range msg.ToolCalls {
						tc2 := ollama.ToolCall{Type: "function"}
						tc2.Function.Name = tc.Function.Name
						tc2.Function.Index = idx
						tc2.Function.Arguments = json.RawMessage(tc.Function.Arguments)
						emitted = append(emitted, tc2)
					}
					_ = onChunk(ollama.ChatChunk{
						Model:     req.Model,
						CreatedAt: time.Now().UTC(),
						Done:      false,
						Message: ollama.ChatMessage{
							Role:      "assistant",
							Content:   msg.Content,
							Thinking:  msg.ReasoningContent,
							ToolCalls: emitted,
						},
					})
					totalContentLen += len(msg.Content) + len(msg.ReasoningContent)
				}
			}
		}
	}

	var finalToolCalls []ollama.ToolCall
	if len(toolCallsAcc) > 0 {
		finalToolCalls = snapshotSortedToolCalls(toolCallsAcc)
	}
	// Emit final done chunk
	finalChunk := ollama.ChatChunk{
		Model:           req.Model,
		CreatedAt:       time.Now().UTC(),
		Done:            true,
		DoneReason:      lastFinishReason,
		PromptEvalCount: lastUsagePromptTokens,
		EvalCount:       lastUsageCompletionTokens,
		Message: ollama.ChatMessage{
			ToolCalls: finalToolCalls,
		},
	}

	return onChunk(finalChunk)
}

// chatWithModel dispatches a chat request to either an external model or Ollama.
func (s *Server) chatWithModel(ctx context.Context, req ollama.ChatRequest, onChunk func(ollama.ChatChunk) error) error {
	if s.externalModels != nil && s.externalModels.IsExternal(req.Model) {
		rec, _ := s.externalModels.Get(req.Model)
		return s.chatExternal(ctx, rec, req, onChunk)
	}
	return s.ollama.Chat(ctx, req, onChunk)
}

// externalBaseURL strips API path suffixes to obtain the server root URL.
func externalBaseURL(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	u = strings.TrimRight(u, "/")
	for _, suffix := range []string{"/v1/chat/completions", "/chat/completions", "/v1"} {
		if strings.HasSuffix(u, suffix) {
			u = strings.TrimRight(strings.TrimSuffix(u, suffix), "/")
			break
		}
	}
	return u
}

// probeExternalVersion probes common version/health endpoints on an external
// upstream server and returns the first non-empty version string discovered.
func probeExternalVersion(ctx context.Context, rawURL, apiKey string) string {
	base := externalBaseURL(rawURL)
	if base == "" {
		return ""
	}
	client := &http.Client{
		Timeout: 1500 * time.Millisecond,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	paths := []string{"/version", "/health", "/api/version"}
	for _, p := range paths {
		probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, base+p, nil)
		if err != nil {
			cancel()
			continue
		}
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		cancel()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 && readErr == nil {
			var obj map[string]any
			if json.Unmarshal(body, &obj) == nil {
				for _, key := range []string{"version", "omlx_version", "server_version"} {
					if s, ok := obj[key].(string); ok {
						if v := strings.TrimSpace(s); v != "" {
							return v
						}
					}
				}
			}
		}
		for _, hdr := range []string{"X-OMLX-Version", "X-Server-Version"} {
			if v := strings.TrimSpace(resp.Header.Get(hdr)); v != "" {
				return v
			}
		}
	}
	return ""
}

// cleanURLDisplay removes credentials/secrets for safe UI display.
func cleanURLDisplay(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.User = nil
	return u.String()
}
