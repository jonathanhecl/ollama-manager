package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gense/ollama-manager/internal/ollama"
)

func parseSSEEvents(raw string) []struct {
	event string
	data  map[string]any
} {
	var out []struct {
		event string
		data  map[string]any
	}
	blocks := strings.Split(raw, "\n\n")
	for _, block := range blocks {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		var ev, dataStr string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "event: ") {
				ev = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			} else if strings.HasPrefix(line, "data: ") {
				dataStr = strings.TrimSpace(strings.TrimPrefix(line, "data: "))
			}
		}
		if ev == "" {
			continue
		}
		var data map[string]any
		_ = json.Unmarshal([]byte(dataStr), &data)
		out = append(out, struct {
			event string
			data  map[string]any
		}{event: ev, data: data})
	}
	return out
}

func TestModeBaseRoundsProgression(t *testing.T) {
	yes := true
	if got := artifactLoopBaseRounds(chatRequestBody{}); got != maxArtifactRounds {
		t.Errorf("default artifact base rounds = %d, want %d", got, maxArtifactRounds)
	}
	if got := artifactLoopBaseRounds(chatRequestBody{DeepResearch: &yes, DeepResearchDepth: "standard"}); got != maxArtifactRounds {
		t.Errorf("deep research standard base rounds = %d, want %d", got, maxArtifactRounds)
	}
	if got := artifactLoopBaseRounds(chatRequestBody{DeepResearch: &yes, DeepResearchDepth: "deep"}); got != 45 {
		t.Errorf("deep research deep base rounds = %d, want 45", got)
	}
	if got := artifactLoopBaseRounds(chatRequestBody{DeepResearch: &yes, DeepResearchDepth: "exhaustive"}); got != 60 {
		t.Errorf("deep research exhaustive base rounds = %d, want 60", got)
	}
	if got := webLoopBaseRounds(chatRequestBody{}); got != maxWebAgentRounds {
		t.Errorf("web base rounds = %d, want %d", got, maxWebAgentRounds)
	}
}

func TestArtifactLoopToolLimitPausesAndContinues(t *testing.T) {
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	// 4 consecutive tool-call rounds, then a final text answer on round 5.
	fake.chatSteps = []ragAgentChatStep{
		{content: "step1 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "step2 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "step3 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "step4 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "all finished!"},
	}

	yes := true
	body := webToolChatBody(&yes, "")
	body.Artifacts = &yes
	body.maxRoundsOverride = 2

	sink1 := &recordSink{}
	srv.runArtifactAgentLoop(context.Background(), sink1, body)

	evs1 := parseSSEEvents(sink1.all())
	var token1 string
	sawDone1 := false
	for _, e := range evs1 {
		if e.event == "error" {
			t.Fatalf("unexpected error event on tool limit pause: %+v", e.data)
		}
		if e.event == "done" {
			sawDone1 = true
			if got := e.data["done_reason"]; got != "tool_limit" {
				t.Fatalf("done_reason = %v, want tool_limit", got)
			}
			tl, _ := e.data["tool_limit"].(map[string]any)
			if int(tl["rounds_used"].(float64)) != 2 || int(tl["next_rounds"].(float64)) != 2 || int(tl["continue_count"].(float64)) != 0 {
				t.Fatalf("unexpected tool_limit payload #1: %+v", tl)
			}
			token1, _ = tl["token"].(string)
		}
	}
	if !sawDone1 || token1 == "" {
		t.Fatalf("expected done with continuation token, got events: %s", sink1.all())
	}

	reqsAfter1 := len(fake.chatRequests())
	if reqsAfter1 != 2 {
		t.Fatalf("expected 2 model calls in first segment, got %d", reqsAfter1)
	}

	// Continue #1 via HTTP handler (POST /api/chat/continue) -> doubles to 4 rounds, pauses again.
	req2 := httptest.NewRequest(http.MethodPost, "/api/chat/continue", bytes.NewBufferString(fmt.Sprintf(`{"token":%q}`, token1)))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	srv.handleChatContinue(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("handleChatContinue #1 status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	evs2 := parseSSEEvents(rec2.Body.String())
	var token2 string
	for _, e := range evs2 {
		if e.event == "error" {
			t.Fatalf("unexpected error on continue #1: %+v", e.data)
		}
		if e.event == "done" {
			if e.data["done_reason"] != "tool_limit" {
				t.Fatalf("continue #1 done_reason = %v, want tool_limit", e.data["done_reason"])
			}
			tl, _ := e.data["tool_limit"].(map[string]any)
			if int(tl["rounds_used"].(float64)) != 4 || int(tl["next_rounds"].(float64)) != 2 || int(tl["continue_count"].(float64)) != 1 {
				t.Fatalf("unexpected tool_limit payload #2: %+v", tl)
			}
			token2, _ = tl["token"].(string)
		}
	}
	if token2 == "" {
		t.Fatalf("expected second continuation token, got: %s", rec2.Body.String())
	}

	// Verify NO fake user message was injected on resume.
	allReqs := fake.chatRequests()
	if len(allReqs) != 4 {
		t.Fatalf("expected 4 total model calls after continue #1, got %d", len(allReqs))
	}
	resumedReq := allReqs[2]
	if last := resumedReq.Messages[len(resumedReq.Messages)-1]; last.Role != "tool" {
		t.Fatalf("resumed request last message role = %q, want tool (no fake user message)", last.Role)
	}
	userCount := 0
	for _, m := range resumedReq.Messages {
		if m.Role == "user" {
			userCount++
		}
	}
	if userCount != 1 {
		t.Fatalf("expected exactly 1 user message in resumed request, got %d", userCount)
	}

	// Continue #2 via HTTP handler -> triples budget to 6, completes on round 5.
	req3 := httptest.NewRequest(http.MethodPost, "/api/chat/continue", bytes.NewBufferString(fmt.Sprintf(`{"token":%q}`, token2)))
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	srv.handleChatContinue(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("handleChatContinue #2 status = %d, body = %s", rec3.Code, rec3.Body.String())
	}
	evs3 := parseSSEEvents(rec3.Body.String())
	sawFinalDone := false
	for _, e := range evs3 {
		if e.event == "error" {
			t.Fatalf("unexpected error on continue #2: %+v", e.data)
		}
		if e.event == "done" {
			sawFinalDone = true
			if e.data["done_reason"] == "tool_limit" {
				t.Fatalf("expected final completion, got tool_limit again")
			}
			if _, hasTL := e.data["tool_limit"]; hasTL {
				t.Fatalf("did not expect tool_limit payload on final done: %+v", e.data)
			}
		}
	}
	if !sawFinalDone {
		t.Fatalf("expected done event on continue #2, got: %s", rec3.Body.String())
	}

	// Token must be single-use.
	reqDup := httptest.NewRequest(http.MethodPost, "/api/chat/continue", bytes.NewBufferString(fmt.Sprintf(`{"token":%q}`, token2)))
	recDup := httptest.NewRecorder()
	srv.handleChatContinue(recDup, reqDup)
	if recDup.Code != http.StatusNotFound {
		t.Fatalf("reused continuation token status = %d, want 404", recDup.Code)
	}
}

func TestWebLoopToolLimitPausesAndContinues(t *testing.T) {
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	fake.chatSteps = []ragAgentChatStep{
		{content: "w1 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "w2 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "web done"},
	}

	yes := true
	body := webToolChatBody(&yes, "")
	body.maxRoundsOverride = 2

	sink := &recordSink{}
	srv.runWebToolAgentLoop(context.Background(), sink, body)

	var token string
	for _, e := range parseSSEEvents(sink.all()) {
		if e.event == "error" {
			t.Fatalf("unexpected error in web loop tool limit: %+v", e.data)
		}
		if e.event == "done" {
			if e.data["done_reason"] != "tool_limit" {
				t.Fatalf("done_reason = %v, want tool_limit", e.data["done_reason"])
			}
			tl, _ := e.data["tool_limit"].(map[string]any)
			if int(tl["rounds_used"].(float64)) != 2 || int(tl["next_rounds"].(float64)) != 2 {
				t.Fatalf("unexpected web tool_limit payload: %+v", tl)
			}
			token, _ = tl["token"].(string)
		}
	}
	if token == "" {
		t.Fatalf("missing web continuation token in %s", sink.all())
	}

	req := httptest.NewRequest(http.MethodPost, "/api/chat/continue", bytes.NewBufferString(fmt.Sprintf(`{"token":%q}`, token)))
	rec := httptest.NewRecorder()
	srv.handleChatContinue(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("web handleChatContinue status = %d, body = %s", rec.Code, rec.Body.String())
	}
	resumed := fake.chatRequests()[2]
	if last := resumed.Messages[len(resumed.Messages)-1]; last.Role != "tool" {
		t.Fatalf("web resumed last msg role = %q, want tool", last.Role)
	}
	if !strings.Contains(rec.Body.String(), "web done") {
		t.Fatalf("expected continued web output, got: %s", rec.Body.String())
	}
}

func TestSessionToolLimitPausesIdleUnseenAndContinues(t *testing.T) {
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	srv.chatSessions = newTestSessionStore(t)
	enabled := true
	srv.cfg.ChatSessions.Enabled = &enabled
	t.Chdir(t.TempDir())

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		Artifacts: true,
		WebTools:  true,
		ThinkLevel: "off",
	})
	if !srv.chatSessions.AppendUser(sess.ID, "inspect workspace", nil) {
		t.Fatal("AppendUser failed")
	}
	// Park a queued user message to verify it does NOT auto-start while paused at tool limit.
	if _, ok := srv.chatSessions.enqueueUser(sess.ID, "follow up later", nil, true); !ok {
		t.Fatal("enqueueUser failed")
	}
	// A message sent while the session was running leaves a parked run closure in
	// pending, exactly like dispatchSessionTurn would. Continue must run ahead of
	// it, and the parked user turn must start only once the continuation chain
	// finishes completely.
	queuedRan := make(chan struct{}, 1)
	srv.chatSessions.mu.Lock()
	srv.chatSessions.pending[sess.ID] = []func(){func() {
		queuedRan <- struct{}{}
		srv.chatSessions.releaseRunning(sess.ID)
	}}
	srv.chatSessions.mu.Unlock()

	fake.chatSteps = []ragAgentChatStep{
		{content: "part1 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "part2 ", toolName: "list_dir", toolArgs: map[string]any{"path": "."}},
		{content: "part3 final"},
	}

	startedAt := time.Now()
	if !srv.beginTurn(sess.ID, startedAt) {
		t.Fatal("beginTurn failed")
	}
	sink := &sessionSink{srv: srv, id: sess.ID, started: startedAt}
	yes := true
	body := webToolChatBody(&yes, "")
	body.Model = "chat-model:latest"
	body.SessionID = sess.ID
	body.Artifacts = &yes
	body.maxRoundsOverride = 2

	srv.runArtifactAgentLoop(context.Background(), sink, body)
	srv.finishSession(sess.ID, startedAt)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("status = %q, want idle", got.Status)
	}
	if got.Error != "" {
		t.Fatalf("error = %q, want empty", got.Error)
	}
	if !got.Unseen {
		t.Fatalf("expected Unseen=true (white badge) when paused at tool limit")
	}
	sum := srv.chatSessions.Summary(sess.ID)
	if !sum.AwaitingContinue {
		t.Fatalf("expected Summary.AwaitingContinue=true")
	}
	if got.PendingContinuation == nil {
		t.Fatalf("expected PendingContinuation to be set")
	}
	if len(got.Messages) != 2 {
		t.Fatalf("messages len = %d, want 2 (1 user + 1 assistant)", len(got.Messages))
	}
	asst := got.Messages[1]
	if asst.Pending {
		t.Fatalf("assistant should not be pending while paused")
	}
	if asst.DoneReason != toolLimitDoneReason || asst.ToolLimit == nil {
		t.Fatalf("expected tool_limit on assistant message, got done_reason=%q tool_limit=%+v", asst.DoneReason, asst.ToolLimit)
	}
	if len(got.Queue) != 1 {
		t.Fatalf("queued message should stay parked while awaiting continue, got queue len=%d", len(got.Queue))
	}

	// Simulate marking seen — AwaitingContinue must stay true so the dot stays white.
	srv.chatSessions.MarkSeen(sess.ID)
	if !srv.chatSessions.Summary(sess.ID).AwaitingContinue {
		t.Fatalf("AwaitingContinue must remain true after MarkSeen")
	}

	// Resume via HTTP endpoint POST /api/chat/sessions/{id}/continue.
	req := httptest.NewRequest(http.MethodPost, "/api/chat/sessions/"+sess.ID+"/continue", nil)
	req.SetPathValue("id", sess.ID)
	rec := httptest.NewRecorder()
	srv.handleChatSessionContinue(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("handleChatSessionContinue status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Wait for detached continue goroutine and the queued user turn it unblocks.
	select {
	case <-queuedRan:
	case <-time.After(5 * time.Second):
		t.Fatalf("queued user turn did not start after the continuation finished")
	}

	// Wait for detached continue goroutine to settle.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !srv.chatSessions.IsBusy(sess.ID) && !srv.chatSessions.HasPendingContinuation(sess.ID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	after := srv.chatSessions.Get(sess.ID)
	if after.PendingContinuation != nil {
		t.Fatalf("expected PendingContinuation cleared after continue")
	}
	if srv.chatSessions.Summary(sess.ID).AwaitingContinue {
		t.Fatalf("expected AwaitingContinue=false after continue")
	}
	if len(after.Messages) != 2 {
		t.Fatalf("expected still 2 messages (no fake user message, same assistant message), got %d", len(after.Messages))
	}
	if after.Messages[1].ToolLimit != nil {
		t.Fatalf("expected ToolLimit cleared on resumed assistant message")
	}
	if !strings.Contains(after.Messages[1].Content, "part3 final") || !strings.Contains(after.Messages[1].Content, "part1") {
		t.Fatalf("expected merged content in same assistant message, got %q", after.Messages[1].Content)
	}

	// Test clearing pending continuation when a new user message is sent instead of continuing.
	srv.chatSessions.SetPendingContinuation(sess.ID, &ToolContinuation{
		Runner:     "artifact",
		BaseRounds: 2,
		RoundsUsed: 2,
		NextRounds: 2,
		Messages:   []ollama.ChatMessage{{Role: "user", Content: "hi"}},
	})
	srv.chatSessions.mu.Lock()
	srv.chatSessions.sessions[sess.ID].Messages[1].ToolLimit = &SessionToolLimit{RoundsUsed: 2, BaseRounds: 2, NextRounds: 2}
	srv.chatSessions.mu.Unlock()
	srv.chatSessions.ClearPendingContinuation(sess.ID)
	if srv.chatSessions.HasPendingContinuation(sess.ID) {
		t.Fatalf("ClearPendingContinuation did not clear PendingContinuation")
	}
	if srv.chatSessions.Get(sess.ID).Messages[1].ToolLimit != nil {
		t.Fatalf("ClearPendingContinuation did not clear assistant ToolLimit")
	}
}
