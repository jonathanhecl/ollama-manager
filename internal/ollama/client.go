// Package ollama is a thin client for the local Ollama HTTP API.
//
// Only the endpoints needed by ollama-manager are implemented:
//   - GET  /api/version
//   - GET  /api/tags
//   - GET  /api/ps
//   - POST /api/show
//   - POST /api/create
//   - POST /api/pull   (NDJSON stream)
//   - POST /api/chat   (NDJSON stream)
//   - DELETE /api/delete
package ollama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client is a minimal Ollama HTTP client.
type Client struct {
	baseURL string
	http    *http.Client
}

// New returns a Client targeting baseURL (e.g. "http://localhost:11434").
func New(baseURL string) *Client {
	baseURL = strings.TrimRight(baseURL, "/")
	return &Client{
		baseURL: baseURL,
		http: &http.Client{
			Timeout: 0, // streaming endpoints need no global timeout
		},
	}
}

// ModelDetails is the nested detail block returned by /api/tags and /api/show.
type ModelDetails struct {
	ParentModel       string   `json:"parent_model"`
	Format            string   `json:"format"`
	Family            string   `json:"family"`
	Families          []string `json:"families"`
	ParameterSize     string   `json:"parameter_size"`
	QuantizationLevel string   `json:"quantization_level"`
}

// Model is one entry from /api/tags.
type Model struct {
	Name       string       `json:"name"`
	Model      string       `json:"model"`
	ModifiedAt time.Time    `json:"modified_at"`
	Size       int64        `json:"size"`
	Digest     string       `json:"digest"`
	Details    ModelDetails `json:"details"`
}

// RunningModel is one entry from /api/ps.
type RunningModel struct {
	Name      string       `json:"name"`
	Model     string       `json:"model"`
	Size      int64        `json:"size"`
	SizeVRAM  int64        `json:"size_vram"`
	Digest    string       `json:"digest"`
	Details   ModelDetails `json:"details"`
	ExpiresAt time.Time    `json:"expires_at"`
}

// ShowResponse is the trimmed result of POST /api/show. The model_info map is
// kept as raw JSON values because keys are namespaced by family
// (e.g. qwen3.context_length, gemma3.context_length).
// ThinkingSpec describes the thinking-level controls a local model exposes
// via /api/show (for example ["low","medium","high","xhigh"] for a renderer
// that cannot disable reasoning, or [false,"low",...] when Off is supported).
type ThinkingSpec struct {
	Values  []any `json:"values,omitempty"`
	Default any   `json:"default,omitempty"`
}

type ShowResponse struct {
	License    string                     `json:"license"`
	Modelfile  string                     `json:"modelfile"`
	Parameters string                     `json:"parameters"`
	Template   string                     `json:"template"`
	System     string                     `json:"system,omitempty"`
	Details    ModelDetails               `json:"details"`
	ModelInfo  map[string]json.RawMessage `json:"model_info"`
	// Renderer and Parser are the values Ollama resolved for the model.
	Renderer string `json:"renderer,omitempty"`
	Parser   string `json:"parser,omitempty"`
	// Thinking lists the supported thinking levels when the model advertises
	// the thinking capability.
	Thinking *ThinkingSpec `json:"thinking,omitempty"`
	// ProjectorInfo is present only when a vision/audio projector (mmproj)
	// blob is attached. Ollama may still list "vision"/"audio" in
	// Capabilities for multimodal GGUFs imported without a projector, so
	// callers use this to tell a real vision model from a text-only import.
	ProjectorInfo map[string]json.RawMessage `json:"projector_info"`
	Capabilities  []string                   `json:"capabilities"`
	// Voices are the voice profiles a speech checkpoint ships with. Ollama
	// omits the field when the model only has the checkpoint's own voice,
	// which the API calls "default".
	Voices     []string  `json:"voices,omitempty"`
	ModifiedAt time.Time `json:"modified_at"`
}

// PullProgress is one streamed event from POST /api/pull.
type PullProgress struct {
	Status    string `json:"status"`
	Digest    string `json:"digest,omitempty"`
	Total     int64  `json:"total,omitempty"`
	Completed int64  `json:"completed,omitempty"`
	Error     string `json:"error,omitempty"`
}

// CreateProgress is one streamed event from POST /api/create.
type CreateProgress struct {
	Status    string `json:"status"`
	Digest    string `json:"digest,omitempty"`
	Total     int64  `json:"total,omitempty"`
	Completed int64  `json:"completed,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ToolCall is one function call requested by the model (Ollama /api/chat).
type ToolCall struct {
	Type     string `json:"type"`
	Function struct {
		Index     int             `json:"index,omitempty"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

// ChatMessage is one turn in /api/chat.
type ChatMessage struct {
	Role      string     `json:"role"`
	Content   string     `json:"content,omitempty"`
	Images    []string   `json:"images,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	ToolName  string     `json:"tool_name,omitempty"`
	Thinking  string     `json:"thinking,omitempty"`
}

// ThinkLevel controls how much a reasoning model thinks before answering.
// Accepted values: "off" (skip thinking), "low", "medium", "high", "max",
// and "auto"/"on" (let the model use its default). It accepts booleans too:
// false becomes "off", true becomes "auto".
type ThinkLevel string

func (t *ThinkLevel) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		lvl := ThinkLevel(strings.ToLower(strings.TrimSpace(s)))
		*t = lvl
		return nil
	}
	var boolVal bool
	if err := json.Unmarshal(b, &boolVal); err == nil {
		if boolVal {
			*t = "auto"
		} else {
			*t = "off"
		}
		return nil
	}
	return fmt.Errorf("think must be a boolean or a string level")
}

func (t ThinkLevel) MarshalJSON() ([]byte, error) {
	switch t {
	case "off":
		return []byte("false"), nil
	case "", "auto", "on":
		return []byte("true"), nil
	default:
		return json.Marshal(string(t))
	}
}

// ChatRequest mirrors the subset of /api/chat used by the web UI.
// Options and Tools are passed through to Ollama as-is.
type ChatRequest struct {
	Model    string         `json:"model"`
	Messages []ChatMessage  `json:"messages"`
	Stream   bool           `json:"stream"`
	Think    *ThinkLevel    `json:"think,omitempty"`
	Options  map[string]any `json:"options,omitempty"`
	Tools    any            `json:"tools,omitempty"`
}

// ChatOnceResponse is the JSON body for a single (non-streaming) /api/chat response.
type ChatOnceResponse struct {
	Model              string      `json:"model"`
	Message            ChatMessage `json:"message"`
	Done               bool        `json:"done"`
	DoneReason         string      `json:"done_reason,omitempty"`
	PromptEvalCount    int         `json:"prompt_eval_count"`
	EvalCount          int         `json:"eval_count"`
	PromptEvalDuration int64       `json:"prompt_eval_duration"`
	EvalDuration       int64       `json:"eval_duration"`
	TotalDuration      int64       `json:"total_duration"`
}

// EmbedResponse is the normalized output of Ollama embed endpoints.
type EmbedResponse struct {
	Embedding          []float64 `json:"embedding"`
	EvalCount          int       `json:"eval_count,omitempty"`
	EvalDuration       int64     `json:"eval_duration,omitempty"`
	PromptEvalCount    int       `json:"prompt_eval_count,omitempty"`
	PromptEvalDuration int64     `json:"prompt_eval_duration,omitempty"`
	LoadDuration       int64     `json:"load_duration,omitempty"`
	TotalDuration      int64     `json:"total_duration,omitempty"`
}

// CreateRequest is the subset of /api/create used to create derived models.
type CreateRequest struct {
	Model      string            `json:"model"`
	From       string            `json:"from,omitempty"`
	Files      map[string]string `json:"files,omitempty"`
	DraftFiles map[string]string `json:"draft_files,omitempty"`
	System     string            `json:"system,omitempty"`
	Template   string            `json:"template,omitempty"`
	Parameters map[string]any    `json:"parameters,omitempty"`
	Renderer   string            `json:"renderer,omitempty"`
	Parser     string            `json:"parser,omitempty"`
	License    any               `json:"license,omitempty"`
	// Modelfile is ignored by recent Ollama servers, which only honour the
	// structured fields above; it is kept for older builds.
	Modelfile string `json:"modelfile,omitempty"`
	Stream    bool   `json:"stream"`
}

// ChatChunk is one streamed NDJSON object from /api/chat.
type ChatChunk struct {
	Model              string      `json:"model"`
	CreatedAt          time.Time   `json:"created_at"`
	Message            ChatMessage `json:"message"`
	Error              string      `json:"error,omitempty"`
	Done               bool        `json:"done"`
	DoneReason         string      `json:"done_reason,omitempty"`
	Completed          int         `json:"completed,omitempty"`
	Total              int         `json:"total,omitempty"`
	PromptEvalCount    int         `json:"prompt_eval_count,omitempty"`
	EvalCount          int         `json:"eval_count,omitempty"`
	LoadDuration       int64       `json:"load_duration,omitempty"`
	PromptEvalDuration int64       `json:"prompt_eval_duration,omitempty"`
	EvalDuration       int64       `json:"eval_duration,omitempty"`
	TotalDuration      int64       `json:"total_duration,omitempty"`
}

// Version calls GET /api/version and returns the Ollama server version string.
func (c *Client) Version(ctx context.Context) (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	if err := c.getJSON(ctx, "/api/version", &out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.Version), nil
}

// List calls GET /api/tags.
func (c *Client) List(ctx context.Context) ([]Model, error) {
	var out struct {
		Models []Model `json:"models"`
	}
	if err := c.getJSON(ctx, "/api/tags", &out); err != nil {
		return nil, err
	}
	return out.Models, nil
}

// PS calls GET /api/ps.
func (c *Client) PS(ctx context.Context) ([]RunningModel, error) {
	var out struct {
		Models []RunningModel `json:"models"`
	}
	if err := c.getJSON(ctx, "/api/ps", &out); err != nil {
		return nil, err
	}
	return out.Models, nil
}

// Show calls POST /api/show.
func (c *Client) Show(ctx context.Context, name string) (*ShowResponse, error) {
	body, _ := json.Marshal(map[string]any{"name": name})
	resp, err := c.do(ctx, http.MethodPost, "/api/show", bytes.NewReader(body), "application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return nil, err
	}
	var out ShowResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode show response: %w", err)
	}
	return &out, nil
}

// Delete calls DELETE /api/delete.
func (c *Client) Delete(ctx context.Context, name string) error {
	body, _ := json.Marshal(map[string]any{"name": name})
	resp, err := c.do(ctx, http.MethodDelete, "/api/delete", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp)
}

// Copy duplicates a model manifest. Blobs are content-addressed and shared, so
// the copy costs no extra disk; it is used to snapshot a model before an
// in-place rebuild.
func (c *Client) Copy(ctx context.Context, source, destination string) error {
	body, _ := json.Marshal(map[string]string{
		"source":      source,
		"destination": destination,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/copy", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp)
}

// Unload asks Ollama to evict a model from memory (keep_alive=0).
func (c *Client) Unload(ctx context.Context, name string) error {
	body, _ := json.Marshal(map[string]any{
		"model":      name,
		"prompt":     "",
		"stream":     false,
		"keep_alive": 0,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/generate", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp)
}

// HeadBlob checks whether a blob already exists in the Ollama store.
// It returns (true, nil) for 200 OK and (false, nil) for 404 Not Found.
func (c *Client) HeadBlob(ctx context.Context, digest string) (bool, error) {
	resp, err := c.do(ctx, http.MethodHead, "/api/blobs/"+digest, nil, "")
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, checkStatus(resp)
	}
}

// CreateBlob uploads a blob (e.g. an mmproj/projector GGUF) to the Ollama
// store under the given digest.
func (c *Client) CreateBlob(ctx context.Context, digest string, r io.Reader) error {
	resp, err := c.do(ctx, http.MethodPost, "/api/blobs/"+digest, r, "application/octet-stream")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp)
}

// Create calls POST /api/create with stream:false.
func (c *Client) Create(ctx context.Context, req CreateRequest) error {
	req.Stream = false
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodPost, "/api/create", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp)
}

// CreateStream calls POST /api/create with stream:true and invokes onEvent for every NDJSON progress event.
func (c *Client) CreateStream(ctx context.Context, req CreateRequest, onEvent func(CreateProgress) error) error {
	req.Stream = true
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodPost, "/api/create", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return err
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev CreateProgress
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("decode create event: %w (line=%q)", err, string(line))
		}
		if ev.Error != "" {
			return fmt.Errorf("ollama: %s", ev.Error)
		}
		if err := onEvent(ev); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read create stream: %w", err)
	}
	return nil
}

// Pull starts POST /api/pull and invokes onEvent for every NDJSON progress
// event until the stream completes, the context is cancelled, or onEvent
// returns an error. The final event from Ollama is typically {status:"success"}.
func (c *Client) Pull(ctx context.Context, name string, onEvent func(PullProgress) error) error {
	body, _ := json.Marshal(map[string]any{
		"name":   name,
		"stream": true,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/pull", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return err
	}

	// Use a Scanner with a generous buffer because some events can be wide.
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev PullProgress
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("decode pull event: %w (line=%q)", err, string(line))
		}
		if ev.Error != "" {
			return fmt.Errorf("ollama: %s", ev.Error)
		}
		if err := onEvent(ev); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		// Context cancellation surfaces as a wrapped error from the body reader.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read pull stream: %w", err)
	}
	return nil
}

// Chat starts POST /api/chat and invokes onChunk for every NDJSON object
// until the stream completes, the context is cancelled, or onChunk returns
// an error.
func (c *Client) Chat(ctx context.Context, req ChatRequest, onChunk func(ChatChunk) error) error {
	if !req.Stream {
		req.Stream = true
	}
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal chat request: %w", err)
	}
	resp, err := c.do(ctx, http.MethodPost, "/api/chat", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return err
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev ChatChunk
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("decode chat chunk: %w (line=%q)", err, string(line))
		}
		if ev.Error != "" {
			return fmt.Errorf("ollama: %s", ev.Error)
		}
		if err := onChunk(ev); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read chat stream: %w", err)
	}
	return nil
}

// ChatOnce calls POST /api/chat with stream:false and returns the full response.
func (c *Client) ChatOnce(ctx context.Context, req ChatRequest) (*ChatOnceResponse, error) {
	req.Stream = false
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodPost, "/api/chat", bytes.NewReader(body), "application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return nil, err
	}
	var out ChatOnceResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode chat response: %w", err)
	}
	return &out, nil
}

// Embed calls POST /api/embed and returns the first embedding vector.
// Some Ollama versions expose /api/embeddings; we fallback to that endpoint.
// input is either a plain string (text) or a slice of multimodal objects such
// as []map[string]any{{"text": ..., "image": ..., "audio": ...}}; it is passed
// through to Ollama as-is.
func (c *Client) Embed(ctx context.Context, model string, input any) (*EmbedResponse, error) {
	body, _ := json.Marshal(map[string]any{
		"model": model,
		"input": input,
	})
	try := func(path string) (*EmbedResponse, error) {
		resp, err := c.do(ctx, http.MethodPost, path, bytes.NewReader(body), "application/json")
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if err := checkStatus(resp); err != nil {
			return nil, err
		}
		var raw struct {
			Embedding          []float64   `json:"embedding"`
			Embeddings         [][]float64 `json:"embeddings"`
			EvalCount          int         `json:"eval_count"`
			EvalDuration       int64       `json:"eval_duration"`
			PromptEvalCount    int         `json:"prompt_eval_count"`
			PromptEvalDuration int64       `json:"prompt_eval_duration"`
			LoadDuration       int64       `json:"load_duration"`
			TotalDuration      int64       `json:"total_duration"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			return nil, fmt.Errorf("decode embed response: %w", err)
		}
		vec := raw.Embedding
		if len(vec) == 0 && len(raw.Embeddings) > 0 {
			vec = raw.Embeddings[0]
		}
		return &EmbedResponse{
			Embedding:          vec,
			EvalCount:          raw.EvalCount,
			EvalDuration:       raw.EvalDuration,
			PromptEvalCount:    raw.PromptEvalCount,
			PromptEvalDuration: raw.PromptEvalDuration,
			LoadDuration:       raw.LoadDuration,
			TotalDuration:      raw.TotalDuration,
		}, nil
	}

	out, err := try("/api/embed")
	if err == nil {
		return out, nil
	}
	out2, err2 := try("/api/embeddings")
	if err2 == nil {
		return out2, nil
	}
	return nil, err
}

// SystemOneQuestion is one named question in a /v1/systemone request.
// The Criteria layout depends on Type:
//   - choice: object of {key: description}
//   - noul:   optional object {"false": desc, "true": desc}
//   - score:  array of level descriptions ordered lowest -> highest
type SystemOneQuestion struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

// SystemOneRequest mirrors POST /v1/systemone. State is passed through as raw
// JSON (a string, object or array); Questions maps a name to its definition.
type SystemOneRequest struct {
	Model     string                       `json:"model"`
	State     json.RawMessage              `json:"state"`
	Images    []string                     `json:"images,omitempty"`
	Questions map[string]SystemOneQuestion `json:"questions"`
	KeepAlive any                          `json:"keep_alive,omitempty"`
}

// SystemOneUsage reports token accounting for a systemone call.
type SystemOneUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// SystemOneAnswer is the model's answer to one question. The populated fields
// depend on Type: choice -> Choice/Probabilities/Confidence; noul -> Noul;
// score -> Score/Legend/Probabilities/Confidence.
type SystemOneAnswer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice,omitempty"`
	Noul          *float64           `json:"noul,omitempty"`
	Score         *float64           `json:"score,omitempty"`
	Legend        map[string]string  `json:"legend,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Confidence    *float64           `json:"confidence,omitempty"`
}

// SystemOneResponse is the body of a successful POST /v1/systemone.
type SystemOneResponse struct {
	Model   string                     `json:"model"`
	Answers map[string]SystemOneAnswer `json:"answers"`
	Usage   SystemOneUsage             `json:"usage"`
}

// SystemOne calls POST /v1/systemone, the endpoint used by Ollama "decision"
// (System One) models. The request body is passed through as-is so callers
// keep full control of state and question criteria. This endpoint is
// non-streaming and reports no load/eval timing.
func (c *Client) SystemOne(ctx context.Context, req SystemOneRequest) (*SystemOneResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodPost, "/v1/systemone", bytes.NewReader(body), "application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return nil, err
	}
	var out SystemOneResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode systemone response: %w", err)
	}
	return &out, nil
}

// Ping checks whether the Ollama server responds. Useful at startup.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodGet, "/api/tags", nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp)
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	resp, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return c.http.Do(req)
}

func checkStatus(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := strings.TrimSpace(string(data))
	if msg == "" {
		msg = resp.Status
	}
	return fmt.Errorf("ollama %s: %s", resp.Status, msg)
}

// GenerateRequest is the request payload for /api/generate.
type GenerateRequest struct {
	Model   string         `json:"model"`
	Prompt  string         `json:"prompt"`
	Images  []string       `json:"images,omitempty"`
	Stream  bool           `json:"stream"`
	Options map[string]any `json:"options,omitempty"`
	Width   int            `json:"width,omitempty"`
	Height  int            `json:"height,omitempty"`
	Steps   int            `json:"steps,omitempty"`
}

// GenerateChunk is one streamed event from /api/generate.
type GenerateChunk struct {
	Model              string    `json:"model"`
	CreatedAt          time.Time `json:"created_at"`
	Response           string    `json:"response"`
	Image              string    `json:"image,omitempty"`
	Error              string    `json:"error,omitempty"`
	Done               bool      `json:"done"`
	DoneReason         string    `json:"done_reason,omitempty"`
	Completed          int       `json:"completed,omitempty"`
	Total              int       `json:"total,omitempty"`
	PromptEvalCount    int       `json:"prompt_eval_count,omitempty"`
	EvalCount          int       `json:"eval_count,omitempty"`
	LoadDuration       int64     `json:"load_duration,omitempty"`
	PromptEvalDuration int64     `json:"prompt_eval_duration,omitempty"`
	EvalDuration       int64     `json:"eval_duration,omitempty"`
	TotalDuration      int64     `json:"total_duration,omitempty"`
}

// Generate starts POST /api/generate and invokes onChunk for every NDJSON object
// until the stream completes, the context is cancelled, or onChunk returns an error.
func (c *Client) Generate(ctx context.Context, req GenerateRequest, onChunk func(GenerateChunk) error) error {
	if !req.Stream {
		req.Stream = true
	}
	body, _ := json.Marshal(req)
	resp, err := c.do(ctx, http.MethodPost, "/api/generate", bytes.NewReader(body), "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return err
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev GenerateChunk
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("decode generate chunk: %w (line=%q)", err, string(line))
		}
		if ev.Error != "" {
			return fmt.Errorf("ollama: %s", ev.Error)
		}
		if err := onChunk(ev); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read generate stream: %w", err)
	}
	return nil
}
