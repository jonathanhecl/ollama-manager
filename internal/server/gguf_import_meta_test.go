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

func glimmerInstallFixture(t *testing.T) ([]byte, string) {
	t.Helper()
	mainData := testGGUFBytes("muse-glimmer", "{%- set reasoning_effort_map = {'low': 8} -%}")
	return mainData, "Muse-Glimmer-1.5-30B-abliterated-Q4_K_M.gguf"
}

func TestHFInstallSetsRendererParserFromInstalledReference(t *testing.T) {
	mainData, mainName := glimmerInstallFixture(t)
	sum := sha256.Sum256(mainData)
	mainOID := hex.EncodeToString(sum[:])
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
	oll.installed = []string{"muse-glimmer-1.5:latest"}
	oll.shows = map[string]map[string]any{
		"muse-glimmer-1.5:latest": {
			"renderer": "glimmer-1.5",
			"parser":   "glimmer",
			"template": "{%- set reasoning_effort_map = {'low': 8} -%}",
			"model_info": map[string]any{
				"general.architecture": "muse-glimmer",
			},
		},
	}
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

func TestHFInstallDoesNotHardcodeRendererParser(t *testing.T) {
	mainData, mainName := glimmerInstallFixture(t)
	sum := sha256.Sum256(mainData)
	mainOID := hex.EncodeToString(sum[:])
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
	oll := newFakeOllama() // no installed reference model to learn a pair from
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
	if _, ok := oll.creates[0]["renderer"]; ok {
		t.Errorf("renderer = %v, want unset without a reference", oll.creates[0]["renderer"])
	}
	if _, ok := oll.creates[0]["parser"]; ok {
		t.Errorf("parser = %v, want unset without a reference", oll.creates[0]["parser"])
	}
}
