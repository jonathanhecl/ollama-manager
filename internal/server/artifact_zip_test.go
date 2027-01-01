package server

import (
	"archive/zip"
	"bytes"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleArtifactZipDownload(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)

	digest := "9b60184f8688036b4813f05ed0debae7ba9f3a94f44bd26fddafc6116967bef6"
	date := "2026-08-15_20-15-00"
	artifactDir := filepath.Join("artifacts", digest, date)
	files := map[string]string{
		"index.html":       "<html><body>Research</body></html>",
		"app.js":           "console.log('hi');",
		"assets/style.css": "body { color: red; }",
		".artifact.json":   `{"name":"Krea 2 Research"}`,
		"artifact.json":    `{"name":"Krea 2 Research"}`,
		"prompt.txt":       "private agent context",
	}
	for rel, content := range files {
		p := filepath.Join(artifactDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s := &Server{}
	path := digest + "/" + date
	req := httptest.NewRequest("GET", "/api/artifacts/"+path+"/?download=zip", nil)
	req.SetPathValue("rest", path+"/")
	rr := httptest.NewRecorder()
	s.handleArtifactFiles(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("Content-Type = %q, want application/zip", ct)
	}
	disp := rr.Header().Get("Content-Disposition")
	mediaType, params, err := mime.ParseMediaType(disp)
	if err != nil {
		t.Fatalf("invalid Content-Disposition %q: %v", disp, err)
	}
	if mediaType != "attachment" {
		t.Errorf("Content-Disposition type = %q, want attachment", mediaType)
	}
	if params["filename"] != "Krea-2-Research.zip" {
		t.Errorf("filename = %q, want Krea-2-Research.zip", params["filename"])
	}

	zr, err := zip.NewReader(bytes.NewReader(rr.Body.Bytes()), int64(rr.Body.Len()))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		got[f.Name] = string(body)
	}
	for _, want := range []string{"index.html", "app.js", "assets/style.css"} {
		if _, ok := got[want]; !ok {
			t.Errorf("zip missing %q; entries = %v", want, got)
		}
	}
	if got["assets/style.css"] != files["assets/style.css"] {
		t.Errorf("nested file content = %q", got["assets/style.css"])
	}
	for _, private := range []string{"prompt.txt", ".artifact.json", "artifact.json"} {
		if _, ok := got[private]; ok {
			t.Errorf("zip must exclude private file %q", private)
		}
	}
}

func TestHandleArtifactZipMissingAndSubpath(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)

	digest := "abc123"
	date := "2026-08-15_20-15-00"
	artifactDir := filepath.Join("artifacts", digest, date)
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &Server{}
	cases := []string{
		"missing/model/",
		digest + "/" + date + "/index.html",
		"../../",
	}
	for _, rest := range cases {
		req := httptest.NewRequest("GET", "/api/artifacts/"+rest+"?download=zip", nil)
		req.SetPathValue("rest", rest)
		rr := httptest.NewRecorder()
		s.handleArtifactFiles(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Errorf("rest %q: status = %d, want 404 (body starts: %.40s)", rest, rr.Code, strings.TrimSpace(rr.Body.String()))
		}
	}
}
