package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gense/ollama-manager/internal/ollama"
)

const screenshotLoopLineA = "* **Okay, I will write a caption that acknowledges the greeting.**\n"
const screenshotLoopLineB = "* **Wait, I will write a caption that acknowledges the greeting.**\n"

func TestChatLoopDetectorRejectsLegitimateOutput(t *testing.T) {
	t.Run("varied answer never trips", func(t *testing.T) {
		d := newChatLoopDetector()
		var b strings.Builder
		for i := 0; i < 160; i++ {
			b.WriteString("Step ")
			b.WriteString(strings.Repeat("x", i%7))
			b.WriteString(": the scheduler moves request ")
			b.WriteString(string(rune('a' + i%26)))
			b.WriteString(" to a worker after validating its parameters and writing the result.\n")
			if _, ok := d.Observe(b.String()); ok {
				t.Fatalf("varied answer tripped at line %d", i)
			}
			b.Reset()
		}
	})

	t.Run("table separators and markup do not trip", func(t *testing.T) {
		d := newChatLoopDetector()
		for i := 0; i < 200; i++ {
			if _, ok := d.Observe("|---|---|---|---|\n"); ok {
				t.Fatalf("table separator tripped at %d", i)
			}
			if _, ok := d.Observe("<div></div>\n"); ok {
				t.Fatalf("empty markup tripped at %d", i)
			}
		}
	})

	t.Run("short character runs do not trip", func(t *testing.T) {
		d := newChatLoopDetector()
		for i := 0; i < 500; i++ {
			if _, ok := d.Observe("ab "); ok {
				t.Fatalf("short token run tripped at %d", i)
			}
		}
	})

	t.Run("fewer than six repeats do not trip", func(t *testing.T) {
		d := newChatLoopDetector()
		cycle := "the model keeps repeating the same sentence over and over "
		for i := 0; i < 5; i++ {
			if _, ok := d.Observe(cycle); ok {
				t.Fatalf("five repeats tripped at %d", i)
			}
		}
	})
}

func TestChatLoopDetectorCatchesPeriodicSuffix(t *testing.T) {
	t.Run("alternating screenshot lines", func(t *testing.T) {
		d := newChatLoopDetector()
		var match chatLoopMatch
		found := false
		for i := 0; i < 20 && !found; i++ {
			_, found = d.Observe(screenshotLoopLineA)
			if found {
				match = d.match
				break
			}
			_, found = d.Observe(screenshotLoopLineB)
			match = d.match
		}
		if !found {
			t.Fatal("alternating repeated lines did not trip")
		}
		if match.periodRunes < chatLoopMinPeriodRunes || match.periodRunes > chatLoopMaxPeriodRunes {
			t.Fatalf("period = %d, out of range", match.periodRunes)
		}
		if match.cycles < chatLoopMinCycles || match.spanRunes < chatLoopMinSpanRunes {
			t.Fatalf("match = %+v, want >= %d cycles and >= %d span", match, chatLoopMinCycles, chatLoopMinSpanRunes)
		}
	})

	t.Run("chunk boundaries and casing/whitespace do not matter", func(t *testing.T) {
		d := newChatLoopDetector()
		cycle := "  THE model   keeps repeating the same sentence over and over. \n\n"
		text := strings.Repeat(cycle, 20)
		found := false
		for off := 0; off < len(text); off += 7 {
			end := off + 7
			if end > len(text) {
				end = len(text)
			}
			if _, ok := d.Observe(text[off:end]); ok {
				found = true
				break
			}
		}
		if !found {
			t.Fatal("split/churned periodic text did not trip")
		}
	})
}

type loopGuardTestSink struct {
	mu     sync.Mutex
	events []loopGuardTestEvent
}

type loopGuardTestEvent struct {
	event   string
	payload any
}

func (s *loopGuardTestSink) Send(event string, payload any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, loopGuardTestEvent{event: event, payload: payload})
}

func writeLoopGuardChunk(w http.ResponseWriter, enc *json.Encoder, flusher http.Flusher, chunk ollama.ChatChunk) bool {
	if err := enc.Encode(chunk); err != nil {
		return false
	}
	if flusher != nil {
		flusher.Flush()
	}
	return true
}

func newLoopGuardOllama(t *testing.T, onChat func(w http.ResponseWriter, req ollama.ChatRequest)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			writeJSON(w, http.StatusOK, map[string]any{
				"models": []map[string]any{{"name": "loop-model:latest", "digest": "sha256:loop"}},
			})
		case "/api/ps":
			writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
		case "/api/show":
			writeJSON(w, http.StatusOK, map[string]any{
				"capabilities": []string{"completion"},
				"details":      map[string]any{"format": "gguf"},
				"model_info":   map[string]any{"general.architecture": "llama", "llama.context_length": 8192},
			})
		case "/api/chat":
			var req ollama.ChatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			onChat(w, req)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestChatWithModelGuardedStopsContentLoop(t *testing.T) {
	const total = 60
	cycle := "the model keeps repeating the same sentence over and over "
	olSrv := newLoopGuardOllama(t, func(w http.ResponseWriter, req ollama.ChatRequest) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher, _ := w.(http.Flusher)
		enc := json.NewEncoder(w)
		for i := 0; i < total; i++ {
			if !writeLoopGuardChunk(w, enc, flusher, ollama.ChatChunk{
				Model:   req.Model,
				Message: ollama.ChatMessage{Role: "assistant", Content: cycle},
			}) {
				return
			}
		}
		_ = writeLoopGuardChunk(w, enc, flusher, ollama.ChatChunk{
			Model: req.Model, Done: true, DoneReason: "stop",
		})
	})
	defer olSrv.Close()

	srv := newTestServer(t, olSrv.URL)
	var last ollama.ChatChunk
	calls := 0
	looped, err := srv.chatWithModelGuarded(context.Background(), ollama.ChatRequest{
		Model:  "loop-model:latest",
		Stream: true,
	}, func(chunk ollama.ChatChunk) error {
		calls++
		last = chunk
		return nil
	})
	if err != nil {
		t.Fatalf("chatWithModelGuarded error: %v", err)
	}
	if !looped {
		t.Fatal("looped = false, want true")
	}
	if !last.Done || last.DoneReason != chatLoopDoneReason {
		t.Fatalf("last = %+v, want synthetic done reason %q", last, chatLoopDoneReason)
	}
	if calls >= total {
		t.Fatalf("received %d chunks, stream was not aborted before all %d chunks", calls, total)
	}
	if last.EvalCount <= 0 {
		t.Fatalf("synthetic final eval_count = %d, want > 0", last.EvalCount)
	}
}

func TestRunPlainChatStopsLoopAndReportsDoneReason(t *testing.T) {
	olSrv := newLoopGuardOllama(t, func(w http.ResponseWriter, req ollama.ChatRequest) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher, _ := w.(http.Flusher)
		enc := json.NewEncoder(w)
		for i := 0; i < 40; i++ {
			line := screenshotLoopLineA
			if i%2 == 1 {
				line = screenshotLoopLineB
			}
			if !writeLoopGuardChunk(w, enc, flusher, ollama.ChatChunk{
				Model:   req.Model,
				Message: ollama.ChatMessage{Role: "assistant", Thinking: line},
			}) {
				return
			}
		}
		_ = writeLoopGuardChunk(w, enc, flusher, ollama.ChatChunk{
			Model: req.Model, Done: true, DoneReason: "stop",
		})
	})
	defer olSrv.Close()

	srv := newTestServer(t, olSrv.URL)
	sink := &loopGuardTestSink{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.runPlainChatLoop(ctx, sink, chatRequestBody{
		Model:    "loop-model:latest",
		Messages: []ollama.ChatMessage{{Role: "user", Content: "describe this"}},
	})

	sink.mu.Lock()
	events := append([]loopGuardTestEvent(nil), sink.events...)
	sink.mu.Unlock()

	var done map[string]any
	chunkEvents := 0
	for _, ev := range events {
		switch ev.event {
		case "error":
			t.Fatalf("unexpected error event: %v", ev.payload)
		case "chunk":
			chunkEvents++
		case "done":
			if done != nil {
				t.Fatal("multiple done events")
			}
			done, _ = ev.payload.(map[string]any)
		}
	}
	if done == nil {
		t.Fatal("missing done event")
	}
	if got, _ := done["done_reason"].(string); got != chatLoopDoneReason {
		t.Fatalf("done_reason = %q, want %q", got, chatLoopDoneReason)
	}
	if chunkEvents >= 80 {
		t.Fatalf("stream forwarded all %d chunks, loop was not stopped early", chunkEvents)
	}
	if tokens, _ := done["completion_tokens"].(int); tokens <= 0 {
		t.Fatalf("completion_tokens = %v, want > 0", done["completion_tokens"])
	}
}
