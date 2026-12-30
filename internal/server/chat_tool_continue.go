package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gense/ollama-manager/internal/ollama"
)

const (
	toolLimitDoneReason             = "tool_limit"
	maxQuickToolContinuations       = 32
	quickToolContinuationTTL        = 2 * time.Hour
	deepResearchRoundsDeep          = 45
	deepResearchRoundsExhaustive    = 60
)

var quickToolContSeq atomic.Uint64

// SessionToolLimit is the UI-facing metadata stored on a paused assistant
// message and emitted in the "done" event when a tool loop pauses at its round cap.
type SessionToolLimit struct {
	RoundsUsed    int    `json:"rounds_used"`
	BaseRounds    int    `json:"base_rounds"`
	NextRounds    int    `json:"next_rounds"`
	ContinueCount int    `json:"continue_count"`
	Token         string `json:"token,omitempty"`
}

// ToolContinuation holds the exact in-flight state needed to resume a paused
// tool loop without injecting a user message.
type ToolContinuation struct {
	Runner                string               `json:"runner"` // "artifact" or "web"
	BaseRounds            int                  `json:"base_rounds"`
	RoundsUsed            int                  `json:"rounds_used"`
	NextRounds            int                  `json:"next_rounds"`
	ContinueCount         int                  `json:"continue_count"`
	Messages              []ollama.ChatMessage `json:"messages"`
	ArtifactDir           string               `json:"artifact_dir,omitempty"`
	ArtifactTS            string               `json:"artifact_ts,omitempty"`
	ArtifactLoaded        bool                 `json:"artifact_loaded,omitempty"`
	ArtifactPreviewActive bool                 `json:"artifact_preview_active,omitempty"`
	WorkspaceEventSent    bool                 `json:"workspace_event_sent,omitempty"`
	AccComp               int                  `json:"acc_comp,omitempty"`
	AccEvalNS             int64                `json:"acc_eval_ns,omitempty"`
	AccElapsedMs          int64                `json:"acc_elapsed_ms,omitempty"`
}

type quickToolContinuation struct {
	ID        string
	Body      chatRequestBody
	State     *ToolContinuation
	UpdatedAt time.Time
}

type quickToolContinuationStore struct {
	mu      sync.Mutex
	entries map[string]*quickToolContinuation
	order   []string
}

func newQuickToolContinuationStore() *quickToolContinuationStore {
	return &quickToolContinuationStore{
		entries: map[string]*quickToolContinuation{},
	}
}

func (st *quickToolContinuationStore) pruneLocked(now time.Time) {
	kept := st.order[:0]
	for _, id := range st.order {
		e, ok := st.entries[id]
		if !ok {
			continue
		}
		if now.Sub(e.UpdatedAt) > quickToolContinuationTTL {
			delete(st.entries, id)
			continue
		}
		kept = append(kept, id)
	}
	st.order = kept
	for len(st.order) > maxQuickToolContinuations {
		oldest := st.order[0]
		st.order = st.order[1:]
		delete(st.entries, oldest)
	}
}

func (st *quickToolContinuationStore) Put(body chatRequestBody, state *ToolContinuation) string {
	now := time.Now()
	token := fmt.Sprintf("tc-%d-%d", now.UnixMilli(), quickToolContSeq.Add(1))
	bodyCopy := body
	bodyCopy.Messages = nil
	bodyCopy.Continuation = nil
	bodyCopy.BrowserToolsAvailable = nil

	st.mu.Lock()
	st.entries[token] = &quickToolContinuation{
		ID:        token,
		Body:      bodyCopy,
		State:     state,
		UpdatedAt: now,
	}
	st.order = append(st.order, token)
	st.pruneLocked(now)
	st.mu.Unlock()
	return token
}

func (st *quickToolContinuationStore) Take(token string) (*quickToolContinuation, bool) {
	if token == "" {
		return nil, false
	}
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	entry, ok := st.entries[token]
	if !ok {
		return nil, false
	}
	delete(st.entries, token)
	for i, id := range st.order {
		if id == token {
			st.order = append(st.order[:i], st.order[i+1:]...)
			break
		}
	}
	return entry, true
}

func (s *Server) quickToolContinuationStore() *quickToolContinuationStore {
	s.toolContMu.Lock()
	defer s.toolContMu.Unlock()
	if s.toolContinuations == nil {
		s.toolContinuations = newQuickToolContinuationStore()
	}
	return s.toolContinuations
}

func (s *Server) saveQuickToolContinuation(body chatRequestBody, state *ToolContinuation) string {
	return s.quickToolContinuationStore().Put(body, state)
}

func (s *Server) takeQuickToolContinuation(token string) (*quickToolContinuation, bool) {
	return s.quickToolContinuationStore().Take(token)
}

func artifactLoopBaseRounds(body chatRequestBody) int {
	if body.maxRoundsOverride > 0 {
		return body.maxRoundsOverride
	}
	if body.DeepResearch != nil && *body.DeepResearch {
		switch normalizeDeepResearchDepth(body.DeepResearchDepth) {
		case "exhaustive":
			return deepResearchRoundsExhaustive
		case "deep":
			return deepResearchRoundsDeep
		}
	}
	return maxArtifactRounds
}

func webLoopBaseRounds(body chatRequestBody) int {
	if body.maxRoundsOverride > 0 {
		return body.maxRoundsOverride
	}
	return maxWebAgentRounds
}

func decodeSessionToolLimit(payload any) *SessionToolLimit {
	if payload == nil {
		return nil
	}
	if tl, ok := payload.(*SessionToolLimit); ok {
		if tl == nil {
			return nil
		}
		cp := *tl
		return &cp
	}
	if tl, ok := payload.(SessionToolLimit); ok {
		cp := tl
		return &cp
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	var out SessionToolLimit
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	if out.RoundsUsed <= 0 && out.BaseRounds <= 0 && out.NextRounds <= 0 {
		return nil
	}
	return &out
}

func (s *Server) handleChatContinue(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, errors.New("streaming not supported"))
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing 'token'"))
		return
	}
	entry, found := s.takeQuickToolContinuation(req.Token)
	if !found || entry == nil || entry.State == nil {
		writeError(w, http.StatusNotFound, errors.New("continuation not found or expired"))
		return
	}

	writeSSEHeaders(w)
	sink := newSSESink(w, flusher)
	body := entry.Body
	body.Continuation = entry.State
	body.BrowserToolsAvailable = nil
	if entry.State.Runner == "artifact" {
		s.runArtifactAgentLoop(r.Context(), sink, body)
		return
	}
	s.runWebToolAgentLoop(r.Context(), sink, body)
}
