package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gense/ollama-manager/internal/ollama"
	"github.com/gense/ollama-manager/internal/tests"
)

func TestBatterySkipsModelAfterFatalSpeculativeFailureWithoutSavingResults(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var req ollama.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		lastUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				lastUser = req.Messages[i].Content
				break
			}
		}
		mu.Lock()
		hits[req.Model+"/"+lastUser]++
		mu.Unlock()
		if req.Model == "bad" && lastUser == "p-t2" {
			http.Error(w, `{"error":"llama-server completion error: decode() failed: failed to process speculative batch"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "R:" + lastUser},
			"done":          true,
			"eval_count":    5,
			"eval_duration": 1000000000,
		})
	}))
	defer srv.Close()

	c := NewClient(ollama.New(srv.URL))
	testsList := []tests.Test{
		singlePromptTest("t1", "p-t1"),
		singlePromptTest("t2", "p-t2"),
		singlePromptTest("t3", "p-t3"),
	}
	completed := make(chan *BatteryRun, 1)
	c.ExecuteBatteryAsync(
		context.Background(),
		tests.Group{ID: "g1", Name: "g1"},
		testsList,
		[]string{"bad", "good"},
		map[string][]string{"bad": nil, "good": nil},
		SysInfo{},
		func(run *BatteryRun) { completed <- run },
	)
	run := waitRun(t, completed)
	byModel := resultsByModel(run)
	if len(byModel["bad"]) != 0 {
		t.Fatalf("bad model results = %+v, want none saved", byModel["bad"])
	}
	if len(byModel["good"]) != 3 {
		t.Fatalf("good model results = %d, want 3", len(byModel["good"]))
	}
	mu.Lock()
	defer mu.Unlock()
	if hits["bad/p-t3"] != 0 {
		t.Fatalf("bad model kept running after fatal failure: %+v", hits)
	}
	for _, prompt := range []string{"p-t1", "p-t2", "p-t3"} {
		if hits["good/"+prompt] != 1 {
			t.Fatalf("good model hits = %+v, want %s once", hits, prompt)
		}
	}
}

func TestIsFatalModelFailureMatchesServerLevelErrors(t *testing.T) {
	yes := []string{
		`ollama 500 Internal Server Error: {"error":"llama-server completion error: decode() failed: failed to process speculative batch"}`,
		`llama-server completion error: Compute error`,
		`decode() failed`,
	}
	for _, msg := range yes {
		if !isFatalModelFailure(TestResult{Error: msg}) {
			t.Fatalf("want fatal for %q", msg)
		}
		if !isFatalModelFailure(TestResult{SubResults: []SubResult{{Error: msg}}}) {
			t.Fatalf("want fatal sub-result for %q", msg)
		}
	}
	if isFatalModelFailure(TestResult{Error: "context deadline exceeded"}) {
		t.Fatal("timeout should not be classified as fatal model failure")
	}
}
