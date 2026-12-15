package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDeleteAllArtifactsEndpoint(t *testing.T) {
	// Run from a scratch directory so the relative "artifacts" root never
	// touches anything outside the test.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, "http://127.0.0.1:1")
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)

	digest := "9b60184f8688036b4813f05ed0debae7ba9f3a94f44bd26fddafc6116967bef6"
	files := []string{
		filepath.Join("artifacts", digest, "2026-08-15_20-15-00", "index.html"),
		filepath.Join("artifacts", digest, "2026-08-16_10-00-00", "app.js"),
		filepath.Join("artifacts", "2026-08-14_09-00-00", "index.html"),
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Unrelated files next to artifacts must survive the wipe.
	keep := filepath.Join(tmp, "model_usage.json")
	if err := os.WriteFile(keep, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	del := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/artifacts", nil)
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, req)
		return rr
	}

	parseResp := func(rr *httptest.ResponseRecorder) int {
		var out struct {
			OK      bool `json:"ok"`
			Deleted int  `json:"deleted"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid response %q: %v", rr.Body.String(), err)
		}
		if !out.OK {
			t.Fatalf("response not ok: %s", rr.Body.String())
		}
		return out.Deleted
	}

	rr := del()
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if got := parseResp(rr); got != 3 {
		t.Fatalf("deleted = %d, want 3", got)
	}
	if _, err := os.Stat("artifacts"); !os.IsNotExist(err) {
		t.Fatalf("artifacts dir still exists, err = %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated file removed: %v", err)
	}

	rr = del()
	if rr.Code != http.StatusOK {
		t.Fatalf("second delete status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if got := parseResp(rr); got != 0 {
		t.Fatalf("second deleted = %d, want 0", got)
	}
}
