package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gense/ollama-manager/internal/jobs"
)

func writeTestGGUFString(b *bytes.Buffer, s string) {
	_ = binary.Write(b, binary.LittleEndian, uint64(len(s)))
	b.WriteString(s)
}

func writeTestGGUFKVString(b *bytes.Buffer, key, value string) {
	writeTestGGUFString(b, key)
	_ = binary.Write(b, binary.LittleEndian, uint32(ggufTypeString))
	writeTestGGUFString(b, value)
}

func writeTestGGUFKVScalar(b *bytes.Buffer, key string, valueType uint32, value any) {
	writeTestGGUFString(b, key)
	_ = binary.Write(b, binary.LittleEndian, valueType)
	_ = binary.Write(b, binary.LittleEndian, value)
}

func testGGUFBytes(arch, chatTemplate string) []byte {
	var b bytes.Buffer
	b.WriteString("GGUF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(3))
	_ = binary.Write(&b, binary.LittleEndian, uint64(0))
	_ = binary.Write(&b, binary.LittleEndian, uint64(4))
	writeTestGGUFKVString(&b, "general.architecture", arch)
	// An array of strings exercises value skipping before the chat template.
	writeTestGGUFString(&b, "tokenizer.ggml.tokens")
	_ = binary.Write(&b, binary.LittleEndian, uint32(ggufTypeArray))
	_ = binary.Write(&b, binary.LittleEndian, uint32(ggufTypeString))
	_ = binary.Write(&b, binary.LittleEndian, uint64(2))
	writeTestGGUFString(&b, "a")
	writeTestGGUFString(&b, "b")
	writeTestGGUFKVScalar(&b, "general.file_type", ggufTypeUint32, uint32(15))
	writeTestGGUFKVString(&b, "tokenizer.chat_template", chatTemplate)
	return b.Bytes()
}

func TestReadGGUFImportMeta(t *testing.T) {
	data := testGGUFBytes("muse-glimmer", "x reasoning_effort_map y")
	p := filepath.Join(t.TempDir(), "model.gguf")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	meta, err := readGGUFImportMeta(p)
	if err != nil {
		t.Fatalf("readGGUFImportMeta: %v", err)
	}
	if meta.Architecture != "muse-glimmer" {
		t.Errorf("Architecture = %q, want muse-glimmer", meta.Architecture)
	}
	if meta.ChatTemplate != "x reasoning_effort_map y" {
		t.Errorf("ChatTemplate = %q", meta.ChatTemplate)
	}
}

func TestReadGGUFImportMetaRejectsInvalid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "model.gguf")
	if err := os.WriteFile(p, []byte("GGUF"+`not a real header`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readGGUFImportMeta(p); err == nil {
		t.Fatal("expected error for truncated GGUF metadata")
	}
}

func TestHFImportRendererParser(t *testing.T) {
	tests := []struct {
		name         string
		meta         ggufImportMeta
		files        []string
		wantRenderer string
		wantParser   string
	}{
		{
			name:         "glimmer-1.5 by architecture and template",
			meta:         ggufImportMeta{Architecture: "muse-glimmer", ChatTemplate: "{{ reasoning_effort_map }}"},
			wantRenderer: "glimmer-1.5",
			wantParser:   "glimmer",
		},
		{
			name:         "glimmer without reasoning effort map",
			meta:         ggufImportMeta{Architecture: "muse-glimmer"},
			wantRenderer: "glimmer",
			wantParser:   "glimmer",
		},
		{
			name:         "fallback to glimmer-1.5 filename when metadata was reused",
			meta:         ggufImportMeta{},
			files:        []string{"Muse-Glimmer-1.5-30B-abliterated-Q4_K_M.gguf"},
			wantRenderer: "glimmer-1.5",
			wantParser:   "glimmer",
		},
		{
			name:         "fallback to generic glimmer filename",
			meta:         ggufImportMeta{},
			files:        []string{"Muse-Glimmer-30B-abliterated-Q4_K_M.gguf"},
			wantRenderer: "glimmer",
			wantParser:   "glimmer",
		},
		{
			name:  "unrelated architecture",
			meta:  ggufImportMeta{Architecture: "qwen35"},
			files: []string{"model-Q4_K_M.gguf"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			renderer, parser := hfImportRendererParser(tt.meta, tt.files)
			if renderer != tt.wantRenderer || parser != tt.wantParser {
				t.Errorf("got (%q, %q), want (%q, %q)", renderer, parser, tt.wantRenderer, tt.wantParser)
			}
		})
	}
}

func TestHFInstallSetsGlimmerRendererAndParser(t *testing.T) {
	mainData := testGGUFBytes("muse-glimmer", "{%- set reasoning_effort_map = {'low': 8} -%}")
	sum := sha256.Sum256(mainData)
	mainOID := hex.EncodeToString(sum[:])
	mainName := "Muse-Glimmer-1.5-30B-abliterated-Q4_K_M.gguf"
	cfg := fakeHFConfig{
		repo:     "owner/glimmer",
		revision: hfRecRev,
		treePages: [][]any{{
			hfTE(mainName, int64(len(mainData)), mainOID),
		}},
		files: map[string][]byte{mainName: mainData},
	}
	hf := fakeHF(t, cfg)
	useHFStub(t, hf)
	oll := newFakeOllama()
	srv := newTestServer(t, oll.server(t).URL)

	body := `{"name":"huggingface.co/owner/glimmer:Q4_K_M","filename":"` + mainName + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/hf/install", strings.NewReader(body))
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("install status = %d body = %s", rr.Code, rr.Body.String())
	}
	var out struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil || out.JobID == "" {
		t.Fatalf("install response = %s", rr.Body.String())
	}
	waitJobDone(t, srv, out.JobID, jobs.StatusDone)

	oll.mu.Lock()
	defer oll.mu.Unlock()
	if len(oll.creates) != 1 {
		t.Fatalf("creates = %d", len(oll.creates))
	}
	if got := oll.creates[0]["renderer"]; got != "glimmer-1.5" {
		t.Errorf("create renderer = %v, want glimmer-1.5", got)
	}
	if got := oll.creates[0]["parser"]; got != "glimmer" {
		t.Errorf("create parser = %v, want glimmer", got)
	}
}
