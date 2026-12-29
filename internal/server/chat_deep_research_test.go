package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gense/ollama-manager/internal/ollama"
)

func testSubstantiveMarkdown(minWords int, cite string) string {
	para := "Detailed technical analysis explains the underlying mechanism, trade-offs across workloads, memory overhead, and practical edge cases observed during evaluation " + cite + ". " +
		"When applying this approach in production pipelines, careful parameter calibration prevents instability while preserving fidelity and predictable latency under load " + cite + ". "
	var sb strings.Builder
	sb.WriteString("## Core Architecture & Mechanism\n\n")
	sb.WriteString(para + "\n\n")
	sb.WriteString("## Practical Examples & Calibration\n\n")
	sb.WriteString(para + "\n\n")
	sb.WriteString("```text\nExample configuration: subject + action + lighting + camera + detail\n```\n\n")
	sb.WriteString("## Edge Cases & Failure Modes\n\n")
	for countReadableWords(sb.String()) < minWords {
		sb.WriteString(para + "\n\n")
	}
	return sb.String()
}

func isAuditorRequest(req ollama.ChatRequest) bool {
	return len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "Research Auditor")
}

func isBriefSynthesisRequest(req ollama.ChatRequest) bool {
	return len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "Research Goal Brief Synthesizer")
}

func TestDeepResearchPreconditions(t *testing.T) {
	// 1. SessionSettings merge clears DeepResearch unless both Artifacts and WebTools are true.
	s := sessionSettingsInput{
		WebTools:     true,
		Artifacts:    false,
		DeepResearch: true,
	}.toSessionSettings()
	if s.DeepResearch {
		t.Fatalf("expected DeepResearch=false when Artifacts=false, got true")
	}

	s2 := sessionSettingsInput{
		WebTools:     false,
		Artifacts:    true,
		DeepResearch: true,
	}.toSessionSettings()
	if s2.DeepResearch {
		t.Fatalf("expected DeepResearch=false when WebTools=false, got true")
	}

	s3 := sessionSettingsInput{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
	}.toSessionSettings()
	if !s3.DeepResearch {
		t.Fatalf("expected DeepResearch=true when both Artifacts and WebTools are true")
	}

	// Turning off WebTools later automatically clears DeepResearch.
	s4 := sessionSettingsInput{WebTools: false}.mergeInto(s3)
	if s4.DeepResearch {
		t.Fatalf("expected DeepResearch cleared when WebTools turned off")
	}

	// 2. buildSessionBody requires CanTools && !IsImage && sess.ID != "" && all 3 settings.
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	sess := srv.chatSessions.Create("chat-model:latest", s3)
	bodyOK := srv.buildSessionBody(context.Background(), sess, sessionModelInfo{CanTools: true}, nil)
	if bodyOK.DeepResearch == nil || !*bodyOK.DeepResearch {
		t.Fatalf("expected DeepResearch enabled on eligible session body")
	}
	bodyNoTools := srv.buildSessionBody(context.Background(), sess, sessionModelInfo{CanTools: false}, nil)
	if bodyNoTools.DeepResearch != nil {
		t.Fatalf("expected DeepResearch nil when model lacks tools capability")
	}
	bodyImg := srv.buildSessionBody(context.Background(), sess, sessionModelInfo{CanTools: true, IsImage: true}, nil)
	if bodyImg.DeepResearch != nil {
		t.Fatalf("expected DeepResearch nil on image-only model")
	}

	// 3. Quick Chat (/api/chat) has no persistent session so it runs plain chat even if deep_research=true.
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		return ragAgentChatStep{content: "quick reply"}
	}
	fake.mu.Unlock()
	payload, _ := json.Marshal(map[string]any{
		"model":         "chat-model:latest",
		"deep_research": true,
		"messages":      []map[string]string{{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(payload))
	rr := httptest.NewRecorder()
	srv.handleChat(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("quick chat status=%d, want 200", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "quick reply") {
		t.Fatalf("expected quick chat reply, got %q", rr.Body.String())
	}
	if _, err := os.Stat("artifacts"); !os.IsNotExist(err) {
		t.Fatalf("quick chat should not create deep research workspace")
	}
}

func TestDeepResearchFullLifecycleAndAudit(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/algo-notes"
	pageText := "Algorithm X benchmark note: baseline O(n^2) vs optimized O(n log n) in Python."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	auditCount := 0
	stepIdx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			auditCount++
			if auditCount == 1 {
				return ragAgentChatStep{
					content: `{"complete":false,"coverage_pct":70,"missing":["Run Python benchmark verifying optimized version"],"verdict":"Need empirical benchmark run"}`,
				}
			}
			return ragAgentChatStep{
				content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"All requirements verified"}`,
			}
		}

		steps := []ragAgentChatStep{
			{toolName: "research_plan", toolArgs: map[string]any{
				"portal_title":    "Algorithm X Investigation",
				"portal_subtitle": "Web verification + Python benchmark",
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch primary reference", "kind": "research", "status": "in_progress"},
					{"id": "s2", "title": "Run benchmark script", "kind": "experiment", "status": "pending"},
					{"id": "s3", "title": "Publish portal article", "kind": "write", "status": "pending"},
				},
			}},
			// Premature text-only stop MUST trigger checkpoint recovery and continue!
			{content: "I am thinking of stopping early."},
			{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
			{toolName: "research_plan", toolArgs: map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch primary reference", "kind": "research", "status": "done", "notes": "Fetched primary page"},
					{"id": "s2", "title": "Run benchmark script", "kind": "experiment", "status": "done", "notes": "Planned"},
					{"id": "s3", "title": "Publish portal article", "kind": "write", "status": "done", "notes": "Published overview"},
				},
			}},
			{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug":     "overview",
				"order":    1,
				"category": "Overview",
				"title":    "Algorithm X Analysis",
				"summary":  "Detailed overview with citation.",
				"markdown": testSubstantiveMarkdown(230, "[1]"),
			}},
			// First finish_research -> Auditor rejects!
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Initial summary"}},
			// Address audit gap: write a script, exec it, publish substantive benchmark article
			{toolName: "write_file", toolArgs: map[string]any{
				"path":    "scripts/bench.py",
				"content": "print('baseline=12.4ms optimized=1.8ms')\n",
			}},
			{toolName: "exec", toolArgs: map[string]any{"command": "python3 scripts/bench.py"}},
			{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug":     "benchmarks",
				"order":    2,
				"category": "Benchmarks",
				"title":    "Python Benchmark Results",
				"summary":  "Measured execution speedups.",
				"markdown": testSubstantiveMarkdown(230, "[1]"),
				"benchmarks": []map[string]any{
					{
						"title":  "Execution Time",
						"metric": "Latency",
						"unit":   "ms",
						"better": "lower",
						"series": []map[string]any{
							{"label": "Baseline", "value": 12.4},
							{"label": "Optimized", "value": 1.8},
						},
					},
				},
			}},
			// Second finish_research -> Auditor approves!
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Verified sources and Python benchmark complete."}},
			{content: "Research complete. Published 2 articles in the web portal."},
		}
		if stepIdx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		st := steps[stepIdx]
		stepIdx++
		return st
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	if !srv.chatSessions.AppendUser(sess.ID, "Investigate Algorithm X and benchmark it in Python", nil) {
		t.Fatal("AppendUser failed")
	}

	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got == nil {
		t.Fatal("session missing")
	}
	if got.Status != chatSessionIdle {
		t.Fatalf("session status = %q (err=%q), want idle", got.Status, got.Error)
	}
	if auditCount != 2 {
		t.Fatalf("auditCount = %d, want 2 (1 rejection + 1 approval)", auditCount)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.ArtifactTS == "" {
		t.Fatalf("expected ArtifactTS set on session assistant message")
	}
	if asst.ResearchProgress == nil || asst.ResearchProgress.Phase != "completed" {
		t.Fatalf("expected ResearchProgress phase=completed, got %+v", asst.ResearchProgress)
	}
	if asst.ResearchProgress.ArticlesCount != 2 || asst.ResearchProgress.SourcesCount != 1 || asst.ResearchProgress.ExperimentsCount != 1 {
		t.Fatalf("unexpected progress counts: %+v", asst.ResearchProgress)
	}

	artifactDir := filepath.Join("artifacts", asst.ArtifactTS)
	indexBytes, err := os.ReadFile(filepath.Join(artifactDir, "index.html"))
	if err != nil {
		t.Fatalf("index.html missing: %v", err)
	}
	indexHTML := string(indexBytes)
	for _, want := range []string{"Algorithm X Investigation", "Python Benchmark Results", fetchURL, "research-state"} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("index.html missing %q", want)
		}
	}

	st := loadResearchState(artifactDir)
	if len(st.Goals) != 1 || st.Goals[0].Status != "completed" {
		t.Fatalf("unexpected goals state: %+v", st.Goals)
	}
}

func TestDeepResearchMultiGoalContinuation(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/part2"
	pageText := "Follow-up memory profiling reference."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	runScript := func(steps []ragAgentChatStep) {
		idx := 0
		fake.mu.Lock()
		fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
			if isAuditorRequest(req) {
				return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
			}
			if idx >= len(steps) {
				return ragAgentChatStep{content: "done"}
			}
			s := steps[idx]
			idx++
			return s
		}
		fake.mu.Unlock()
	}

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})

	// Goal 1
	runScript([]ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"portal_title": "Multi-Goal Portal",
			"steps": []map[string]any{
				{"id": "g1a", "title": "Fetch source", "kind": "research", "status": "done"},
				{"id": "g1b", "title": "Publish goal 1", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "goal-one", "order": 1, "title": "Goal One Findings", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Goal 1 done"}},
		{content: "Goal 1 complete."},
	})
	srv.chatSessions.AppendUser(sess.ID, "Research part 1", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	// Goal 2 in the SAME persistent session (after Goal 1 was completed)
	runScript([]ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "g2a", "title": "Run local test", "kind": "experiment", "status": "done"},
				{"id": "g2b", "title": "Publish goal 2", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "exec", toolArgs: map[string]any{"command": "echo mem_ok"}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "goal-two", "order": 2, "title": "Goal Two Memory", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Goal 2 done"}},
		{content: "Goal 2 complete."},
	})
	srv.chatSessions.AppendUser(sess.ID, "Continue with memory profiling", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	asst := got.Messages[len(got.Messages)-1]
	artifactDir := filepath.Join("artifacts", asst.ArtifactTS)
	st := loadResearchState(artifactDir)
	if len(st.Goals) != 2 {
		t.Fatalf("expected 2 goals in state, got %d", len(st.Goals))
	}
	if len(st.Articles) != 2 {
		t.Fatalf("expected 2 preserved articles across goals, got %d", len(st.Articles))
	}
	if st.Articles[0].Slug != "goal-one" || st.Articles[1].Slug != "goal-two" {
		t.Fatalf("unexpected article slugs: %+v", st.Articles)
	}
}

func TestDeepResearchGateAndCompactionAndXSS(t *testing.T) {
	// 1. Gate checks
	st := &researchState{
		Sources:  []researchSource{{ID: 1, URL: "https://example.com", Title: "Ex", Domain: "example.com"}},
		Articles: []researchArticle{},
	}
	goal := &researchGoal{
		ID:    1,
		Steps: []researchStep{{ID: "s1", Title: "Search", Status: "pending"}},
	}
	if errMsg := validateDeepResearchGate(st, goal, deepResearchProfileFor("standard")); !strings.Contains(errMsg, "pending") || !strings.Contains(errMsg, "published article") {
		t.Fatalf("unexpected gate message: %s", errMsg)
	}
	if bad := findInvalidCitations([]int{1, 99}, st.Sources); len(bad) != 1 || bad[0] != 99 {
		t.Fatalf("expected invalid citation [99], got %v", bad)
	}

	// 2. Context compaction truncates old huge tool output AND huge ToolCalls arguments while preserving system, goal, and recent tail
	longBody := strings.Repeat("x", 15000)
	bigArgs, _ := json.Marshal(map[string]string{"markdown": strings.Repeat("w", 3000)})
	msgs := []ollama.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "goal prompt"},
	}
	for i := 0; i < 12; i++ {
		msgs = append(msgs,
			ollama.ChatMessage{
				Role:     "assistant",
				Thinking: "long thought",
				Content:  "step",
				ToolCalls: []ollama.ToolCall{
					{Type: "function", Function: struct {
						Index     int             `json:"index,omitempty"`
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					}{Name: "research_publish_article", Arguments: bigArgs}},
				},
			},
			ollama.ChatMessage{Role: "tool", ToolName: "web_fetch", Content: longBody},
		)
	}
	compacted := compactDeepResearchMessages(msgs, 8192)
	if !strings.Contains(compacted[3].Content, "Compacted older tool output") {
		t.Fatalf("expected older tool message compacted, got len=%d", len(compacted[3].Content))
	}
	if compacted[2].Thinking != "" {
		t.Fatalf("expected older assistant thinking cleared")
	}
	if !strings.Contains(string(compacted[2].ToolCalls[0].Function.Arguments), "_compacted") {
		t.Fatalf("expected older huge ToolCalls arguments compacted, got %s", string(compacted[2].ToolCalls[0].Function.Arguments))
	}
	if compacted[len(compacted)-1].Content != longBody {
		t.Fatalf("expected recent tail tool output preserved in full")
	}

	// 3. Portal HTML safely escapes </script> payloads inside JSON state
	xssState := &researchState{
		PortalTitle: "Test </script><script>alert(1)</script>",
		Articles: []researchArticle{
			{Slug: "a1", GoalID: 1, Order: 1, Title: "A1", Markdown: "</script><img src=x onerror=alert(1)>"},
		},
	}
	rendered := renderResearchPortalHTML(xssState)
	if strings.Contains(rendered, "</script><script>alert(1)") {
		t.Fatalf("unescaped </script> leaked into HTML")
	}
}

func TestDeepResearchDepthProfiles(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	if got := normalizeDeepResearchDepth(""); got != "standard" {
		t.Fatalf("empty depth = %q, want standard", got)
	}
	if got := normalizeDeepResearchDepth("EXHAUSTIVE"); got != "exhaustive" {
		t.Fatalf("EXHAUSTIVE = %q, want exhaustive", got)
	}
	if got := normalizeDeepResearchDepth("invalid"); got != "standard" {
		t.Fatalf("invalid = %q, want standard", got)
	}

	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	settings := sessionSettingsInput{
		WebTools:          true,
		Artifacts:         true,
		DeepResearch:      true,
		DeepResearchDepth: "deep",
	}.toSessionSettings()
	if settings.DeepResearchDepth != "deep" {
		t.Fatalf("DeepResearchDepth = %q, want deep", settings.DeepResearchDepth)
	}
	sess := srv.chatSessions.Create("chat-model:latest", settings)
	body := srv.buildSessionBody(context.Background(), sess, sessionModelInfo{CanTools: true}, nil)
	if body.DeepResearchDepth != "deep" {
		t.Fatalf("body.DeepResearchDepth = %q, want deep", body.DeepResearchDepth)
	}

	st := &researchState{
		Sources: []researchSource{{ID: 1, URL: "https://example.com", Title: "Ex", Domain: "example.com"}},
		Articles: []researchArticle{
			{Slug: "a1", GoalID: 1, Order: 1, Title: "A1", Markdown: testSubstantiveMarkdown(230, "[1]"), Citations: []int{1}},
		},
	}
	goal := &researchGoal{
		ID: 1,
		Steps: []researchStep{
			{ID: "s1", Title: "One", Status: "done"},
			{ID: "s2", Title: "Two", Status: "done"},
		},
	}
	if msg := validateDeepResearchGate(st, goal, deepResearchProfileFor("standard")); msg != "" {
		t.Fatalf("standard profile unexpectedly rejected valid minimal goal: %s", msg)
	}
	deepMsg := validateDeepResearchGate(st, goal, deepResearchProfileFor("deep"))
	if !strings.Contains(deepMsg, "at least 4 plan step") ||
		!strings.Contains(deepMsg, "at least 3 published article") ||
		!strings.Contains(deepMsg, "at least 3 primary evidence") ||
		!strings.Contains(deepMsg, "too shallow") {
		t.Fatalf("deep profile gate missing expected checks: %s", deepMsg)
	}
	exhMsg := validateDeepResearchGate(st, goal, deepResearchProfileFor("exhaustive"))
	if !strings.Contains(exhMsg, "at least 6 plan step") ||
		!strings.Contains(exhMsg, "at least 5 published article") ||
		!strings.Contains(exhMsg, "at least 6 primary evidence") ||
		!strings.Contains(exhMsg, "too shallow") {
		t.Fatalf("exhaustive profile gate missing expected checks: %s", exhMsg)
	}

	const u1 = "http://93.184.216.34/deep-1"
	const u2 = "http://93.184.216.34/deep-2"
	p1 := "Source one content."
	stubbedWebTransport(t, fake.srv.URL, u1, &p1)

	deepBody := testSubstantiveMarkdown(700, "[1]")
	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"portal_title": "Deep Mode Portal",
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch source 1", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Fetch source 2", "kind": "research", "status": "done"},
				{"id": "s3", "title": "Run check", "kind": "experiment", "status": "done"},
				{"id": "s4", "title": "Publish articles", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": u1}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": u2}},
		{toolName: "exec", toolArgs: map[string]any{"command": "echo deep_ok"}},
		{toolName: "research_publish_article", toolArgs: map[string]any{"slug": "art-1", "order": 1, "title": "Art 1", "markdown": deepBody}},
		{toolName: "research_publish_article", toolArgs: map[string]any{"slug": "art-2", "order": 2, "title": "Art 2", "markdown": deepBody}},
		{toolName: "research_publish_article", toolArgs: map[string]any{"slug": "art-3", "order": 3, "title": "Art 3", "markdown": deepBody}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Deep research complete."}},
		{content: "Done with deep mode."},
	}
	idx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			if !strings.Contains(req.Messages[0].Content, "DEPTH=DEEP") {
				t.Errorf("auditor prompt missing DEPTH=DEEP instruction")
			}
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"deep verified"}`}
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	srv.chatSessions.AppendUser(sess.ID, "Deep analysis goal", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("status = %q (err=%q), want idle", got.Status, got.Error)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.ResearchProgress == nil || asst.ResearchProgress.Depth != "deep" || asst.ResearchProgress.MaxRounds != 0 {
		t.Fatalf("unexpected ResearchProgress: %+v", asst.ResearchProgress)
	}
	rState := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(rState.Goals) != 1 || rState.Goals[0].Depth != "deep" {
		t.Fatalf("unexpected persisted goal depth: %+v", rState.Goals)
	}
}

func TestDeepResearchArticleQualityAndAppendSection(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	// Title-only skeleton must have low ProseWords and fail gate even if TotalWords were padded by headings.
	skeleton := "## Title One\n\n## Title Two\n\n### Title Three\n\n### Title Four\n\nhttps://example.com\n"
	q := analyzeArticleQuality(skeleton)
	if q.HeadingCount != 4 {
		t.Fatalf("HeadingCount = %d, want 4", q.HeadingCount)
	}
	if q.ProseWords != 0 {
		t.Fatalf("ProseWords = %d, want 0 for title-only skeleton", q.ProseWords)
	}

	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/flux-guide"
	pageText := "Flux prompt structure relies on natural prose descriptions."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	var appendRespPreview string
	var getRespPreview string
	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"portal_title": "Flux Prompt Guide",
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch Flux docs", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Author guide", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		// Publish an initial thin draft -> expect DRAFT WARNING, gate rejects finish_research
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "flux-guide", "order": 1, "title": "Flux Guide", "markdown": "## Intro\n\nShort intro [1].",
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Trying too early"}},
		// Expand incrementally with research_append_section and read back with research_get_article
		{toolName: "research_append_section", toolArgs: map[string]any{
			"slug":     "flux-guide",
			"heading":  "Annotated Examples & Anti-Patterns",
			"markdown": testSubstantiveMarkdown(240, "[1]"),
		}},
		{toolName: "research_get_article", toolArgs: map[string]any{"slug": "flux-guide"}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Expanded guide complete."}},
		{content: "Complete guide published."},
	}
	idx := 0
	var firstFinishResult string
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"substantive guide"}`}
		}
		if s := lastToolContent(req, "finish_research"); s != "" && firstFinishResult == "" {
			firstFinishResult = s
		}
		if s := lastToolContent(req, "research_append_section"); s != "" && appendRespPreview == "" {
			appendRespPreview = s
		}
		if s := lastToolContent(req, "research_get_article"); s != "" && getRespPreview == "" {
			getRespPreview = s
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Write a Flux prompting guide", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("status = %q (err=%q), want idle", got.Status, got.Error)
	}
	if !strings.Contains(firstFinishResult, "too shallow") {
		t.Fatalf("expected thin draft to fail finish gate, got: %q", firstFinishResult)
	}
	if !strings.Contains(appendRespPreview, "Appended section") {
		t.Fatalf("expected append_section confirmation, got: %q", appendRespPreview)
	}
	if !strings.Contains(getRespPreview, "Annotated Examples & Anti-Patterns") {
		t.Fatalf("expected research_get_article to include appended section, got: %q", getRespPreview)
	}
}

func TestDeepResearchKVCacheAndCheckpointRecovery(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/kv"
	pageText := "Reference note."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	// Part A: Premature stops trigger 3-message checkpoint recovery and msgs[0] stays byte-for-byte identical.
	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch KV reference", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Write KV article", "kind": "write", "status": "pending"},
			},
		}},
		{content: "Premature stop 1"},
		{content: "Premature stop 2"},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch KV reference", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Write KV article", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "kv-art", "order": 1, "title": "KV Article", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Recovered and finished."}},
		{content: "Final summary."},
	}
	idx := 0
	var sysPrompts []string
	var postStopCheckpoint string
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if len(req.Messages) > 0 && req.Messages[0].Role == "system" {
			sysPrompts = append(sysPrompts, req.Messages[0].Content)
		}
		if len(req.Messages) == 3 && strings.Contains(req.Messages[2].Content, "WORKING MEMORY CHECKPOINT") {
			postStopCheckpoint = req.Messages[2].Content
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Investigate KV cache stability", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("Part A status = %q (err=%q), want idle", got.Status, got.Error)
	}
	if len(sysPrompts) < 4 {
		t.Fatalf("expected >=4 rounds, got %d", len(sysPrompts))
	}
	for i := 1; i < len(sysPrompts); i++ {
		if sysPrompts[i] != sysPrompts[0] {
			t.Fatalf("msgs[0] mutated on round %d (breaks KV cache!)", i)
		}
	}
	if !strings.Contains(postStopCheckpoint, "NEXT STEP TO EXECUTE NOW: [pending] Write KV article") {
		t.Fatalf("checkpoint did not highlight next pending step: %s", postStopCheckpoint)
	}

	// Part B: 12 consecutive no-tool rounds MUST emit explicit error rather than silently settling as idle!
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		return ragAgentChatStep{content: "Refusing to call tools."}
	}
	fake.mu.Unlock()

	sessDead := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
	})
	srv.chatSessions.AppendUser(sessDead.ID, "Dead model test", nil)
	srv.runSessionTurn(context.Background(), sessDead.ID)

	gotDead := srv.chatSessions.Get(sessDead.ID)
	if gotDead.Status != chatSessionIdle {
		t.Fatalf("Part B status = %q, want idle with message error when model refuses tools 12 times", gotDead.Status)
	}
	deadMsg := gotDead.Messages[len(gotDead.Messages)-1]
	if !strings.Contains(deadMsg.Error, "unfinished") {
		t.Fatalf("expected explicit unfinished message error, got %q", deadMsg.Error)
	}
}

func TestDeepResearchResumeInterruptedGoal(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/resume"
	pageText := "Resumed research source."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	// Turn 1: fails after planning and fetching (simulates an interrupted active Goal #1)
	turn1Steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"portal_title": "Resumable Portal",
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch ref", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Publish report", "kind": "write", "status": "pending"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		// Repeated no-tool stops to abort turn 1 while Goal #1 remains active.
	}
	t1Idx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if t1Idx < len(turn1Steps) {
			s := turn1Steps[t1Idx]
			t1Idx++
			return s
		}
		return ragAgentChatStep{content: "interrupted"}
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Original Goal", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got1 := srv.chatSessions.Get(sess.ID)
	if got1.Status != chatSessionIdle {
		t.Fatalf("turn 1 status = %q, want idle with message error so session remains resumable", got1.Status)
	}
	msg1 := got1.Messages[len(got1.Messages)-1]
	if msg1.Error == "" {
		t.Fatalf("expected turn 1 assistant message to record error, got empty")
	}

	// Turn 2: user sends "continue" -> MUST resume Goal #1 instead of creating Goal #2!
	var sawResumeCheckpoint bool
	turn2Steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch ref", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "resumed-article", "order": 1, "title": "Resumed Report", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Resumed Goal 1 complete."}},
		{content: "Finished Goal 1 after resume."},
	}
	t2Idx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if len(req.Messages) >= 3 && strings.Contains(req.Messages[2].Content, "reason=resume") {
			sawResumeCheckpoint = true
		}
		if t2Idx >= len(turn2Steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := turn2Steps[t2Idx]
		t2Idx++
		return s
	}
	fake.mu.Unlock()

	srv.chatSessions.AppendUser(sess.ID, "continue", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got2 := srv.chatSessions.Get(sess.ID)
	if got2.Status != chatSessionIdle {
		t.Fatalf("turn 2 status = %q (err=%q), want idle", got2.Status, got2.Error)
	}
	if !sawResumeCheckpoint {
		t.Fatalf("expected resume checkpoint on turn 2")
	}
	asst := got2.Messages[len(got2.Messages)-1]
	rState := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(rState.Goals) != 1 || rState.Goals[0].Status != "completed" {
		t.Fatalf("expected Goal #1 resumed and completed (count=%d), got %+v", len(rState.Goals), rState.Goals)
	}
}

func TestDeepResearchDomainAwareAuditorPrompt(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/prompting"
	pageText := "Flux vs Krea2 prompt engineering guide."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	var auditSysPrompt, auditDossier string
	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch docs", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Write guide", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "flux-krea2", "order": 1, "title": "Flux vs Krea2", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Prompting guide done."}},
		{content: "Done."},
	}
	idx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			auditSysPrompt = req.Messages[0].Content
			auditDossier = req.Messages[1].Content
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Research prompt engineering differences between Flux and Krea2", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	if !strings.Contains(auditSysPrompt, "DO NOT require 'exec' runs, software benchmarks") {
		t.Fatalf("auditor prompt missing domain-aware non-coding rule: %s", auditSysPrompt)
	}
	if !strings.Contains(auditDossier, "prose_words=") || !strings.Contains(auditDossier, "example_blocks=") {
		t.Fatalf("auditor dossier missing article quality metrics: %s", auditDossier)
	}
}

func TestDeepResearchStreamStallWatchdogRecovery(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	origFirst := deepResearchFirstChunkTimeout
	origIdle := deepResearchChunkIdleTimeout
	origStalls := deepResearchMaxConsecutiveStalls
	origDelays := deepResearchRetryDelays
	t.Cleanup(func() {
		deepResearchFirstChunkTimeout = origFirst
		deepResearchChunkIdleTimeout = origIdle
		deepResearchMaxConsecutiveStalls = origStalls
		deepResearchRetryDelays = origDelays
	})
	deepResearchFirstChunkTimeout = 50 * time.Millisecond
	deepResearchChunkIdleTimeout = 50 * time.Millisecond
	deepResearchMaxConsecutiveStalls = 3
	deepResearchRetryDelays = []time.Duration{5 * time.Millisecond}

	const fetchURL = "http://93.184.216.34/watchdog"
	pageText := "Watchdog recovery primary source text."

	var mu sync.Mutex
	mode := "recover"
	reqNum := 0
	var sawStreamStallCheckpoint bool

	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)

		mu.Lock()
		curMode := mode
		reqNum++
		curReq := reqNum
		for _, m := range req.Messages {
			if s, ok := m.Content.(string); ok && strings.Contains(s, "reason=stream_stall") {
				sawStreamStallCheckpoint = true
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		if curMode == "always_hang" {
			// Hang before any chunk so watchdog cancels cleanly after max stalls.
			<-r.Context().Done()
			return
		}

		// Auditor call returns JSON verdict.
		if len(req.Messages) > 0 {
			if sysStr, ok := req.Messages[0].Content.(string); ok && strings.Contains(sysStr, "Research Auditor") {
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"complete\\\":true,\\\"coverage_pct\\\":100,\\\"missing\\\":[],\\\"verdict\\\":\\\"ok\\\"}\"}}]}\n\n")
				fmt.Fprintf(w, "data: [DONE]\n\n")
				flusher.Flush()
				return
			}
		}

		if curReq == 1 {
			// Emit 1 thinking chunk, then hang mid-stream to trigger chunk idle watchdog!
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"starting analysis...\"}}]}\n\n")
			flusher.Flush()
			<-r.Context().Done()
			return
		}

		if curReq == 2 {
			// Emit TWO parallel tool calls streamed in pieces after stream_stall checkpoint recovery.
			planArgs, _ := json.Marshal(map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch watchdog source", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
				},
			})
			fetchArgs, _ := json.Marshal(map[string]any{"url": fetchURL})
			p0, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0, "id": "call_0", "type": "function",
							"function": map[string]any{"name": "research_plan", "arguments": string(planArgs)},
						}},
					},
				}},
			})
			p1, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 1, "id": "call_1", "type": "function",
							"function": map[string]any{"name": "web_fetch", "arguments": string(fetchArgs)},
						}},
					},
				}},
			})
			fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", p0, p1)
			flusher.Flush()
			return
		}

		if curReq == 3 {
			pubArgs, _ := json.Marshal(map[string]any{
				"slug":     "watchdog-report",
				"order":    1,
				"title":    "Watchdog Recovery Report",
				"markdown": testSubstantiveMarkdown(230, "[1]"),
			})
			p, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0, "id": "call_pub", "type": "function",
							"function": map[string]any{"name": "research_publish_article", "arguments": string(pubArgs)},
						}},
					},
				}},
			})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", p)
			flusher.Flush()
			return
		}

		if curReq == 4 {
			finArgs, _ := json.Marshal(map[string]any{"summary": "Recovered from stalled stream and completed."})
			p, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0, "id": "call_fin", "type": "function",
							"function": map[string]any{"name": "finish_research", "arguments": string(finArgs)},
						}},
					},
				}},
			})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", p)
			flusher.Flush()
			return
		}

		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Completed cleanly after stream stall recovery.\"}}]}\n\ndata: [DONE]\n\n")
		flusher.Flush()
	}))
	defer extSrv.Close()

	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())
	baseTransport := http.DefaultTransport
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)
	stubTransport := http.DefaultTransport
	extURL, _ := url.Parse(extSrv.URL)
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if extURL != nil && r.URL.Host == extURL.Host {
			return baseTransport.RoundTrip(r)
		}
		return stubTransport.RoundTrip(r)
	})
	if err := srv.externalModels.Register("ext-watchdog:latest", extSrv.URL, "k", []string{"completion", "tools"}, false); err != nil {
		t.Fatalf("Register external model: %v", err)
	}

	// Part A: Mid-stream hang in round 1 triggers stream_stall checkpoint + parallel tool recovery.
	sess := srv.chatSessions.Create("ext-watchdog:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
	})
	srv.chatSessions.AppendUser(sess.ID, "Verify stream stall recovery and parallel tools", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("Part A status = %q, want idle", got.Status)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("Part A unexpected error: %q", asst.Error)
	}
	if !sawStreamStallCheckpoint {
		t.Fatal("expected runDeepResearchLoop to emit reason=stream_stall checkpoint after mid-stream hang")
	}
	st := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(st.Goals) != 1 || st.Goals[0].Status != "completed" {
		t.Fatalf("expected Goal #1 completed after stall recovery, got %+v", st.Goals)
	}
	if len(st.Sources) == 0 {
		t.Fatal("expected parallel web_fetch call in recovered round to record verified source")
	}

	// Part B: Persistent hangs exceed deepResearchMaxConsecutiveStalls and fail explicitly without hanging forever.
	mu.Lock()
	mode = "always_hang"
	mu.Unlock()

	sessHang := srv.chatSessions.Create("ext-watchdog:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
	})
	srv.chatSessions.AppendUser(sessHang.ID, "Persistent hang test", nil)
	srv.runSessionTurn(context.Background(), sessHang.ID)

	gotHang := srv.chatSessions.Get(sessHang.ID)
	if gotHang.Status != chatSessionIdle {
		t.Fatalf("Part B status = %q, want idle with recorded message error", gotHang.Status)
	}
	hangMsg := gotHang.Messages[len(gotHang.Messages)-1]
	if !strings.Contains(hangMsg.Error, "stopped responding") {
		t.Fatalf("expected explicit stream stall error message, got %q", hangMsg.Error)
	}
}

func TestDeepResearchSkipsUnresponsiveWebsitesFast(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	origTimeout := webFetchTimeout
	webFetchTimeout = 60 * time.Millisecond
	t.Cleanup(func() {
		webFetchTimeout = origTimeout
	})

	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	origTransport := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = origTransport
	})
	fakeURL, _ := url.Parse(fake.srv.URL)

	var transportMu sync.Mutex
	pathHits := make(map[string]int)

	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if fakeURL != nil && r.URL.Host == fakeURL.Host {
			return origTransport.RoundTrip(r)
		}
		if r.URL.Hostname() == "93.184.216.34" {
			transportMu.Lock()
			pathHits[r.URL.Path]++
			transportMu.Unlock()
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		if r.URL.Hostname() == "93.184.216.35" {
			transportMu.Lock()
			pathHits[r.URL.Path]++
			transportMu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": []string{"text/html"}},
				Body:       io.NopCloser(strings.NewReader("<html><head><title>Healthy Source</title></head><body>Verified primary documentation body text.</body></html>")),
				Request:    r,
			}, nil
		}
		return nil, fmt.Errorf("unexpected host %q", r.URL.Host)
	})

	var sawSkipSiteHint, sawURLSkip, sawHostSkip bool
	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Gather primary source", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/hang1"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/hang1"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/hang2"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/hang3"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.35/good"}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "healthy-article", "order": 1, "title": "Healthy Report", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Skipped dead sites and published healthy report."}},
		{content: "Completed after skipping dead hosts."},
	}
	idx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		for _, m := range req.Messages {
			if m.Role == "tool" {
				if strings.Contains(m.Content, "[SKIP SITE]") {
					sawSkipSiteHint = true
				}
				if strings.Contains(m.Content, "skipped unresponsive URL") {
					sawURLSkip = true
				}
				if strings.Contains(m.Content, "skipped unresponsive site") {
					sawHostSkip = true
				}
			}
		}
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Research healthy source after dead sites", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("status = %q, want idle", got.Status)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("unexpected error: %q", asst.Error)
	}
	transportMu.Lock()
	h1 := pathHits["/hang1"]
	h2 := pathHits["/hang2"]
	h3 := pathHits["/hang3"]
	good := pathHits["/good"]
	transportMu.Unlock()

	if h1 != 1 {
		t.Fatalf("/hang1 transport hits = %d, want 1 (duplicate URL retry must skip immediately)", h1)
	}
	if h2 != 1 {
		t.Fatalf("/hang2 transport hits = %d, want 1", h2)
	}
	if h3 != 0 {
		t.Fatalf("/hang3 transport hits = %d, want 0 (unresponsive host must be auto-skipped after 2 failures)", h3)
	}
	if good != 1 {
		t.Fatalf("/good transport hits = %d, want 1", good)
	}
	if !sawSkipSiteHint || !sawURLSkip || !sawHostSkip {
		t.Fatalf("expected skip signals: hint=%t url=%t host=%t", sawSkipSiteHint, sawURLSkip, sawHostSkip)
	}
	st := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(st.Goals) != 1 || st.Goals[0].Status != "completed" {
		t.Fatalf("expected Goal #1 completed, got %+v", st.Goals)
	}
}

func TestDeepResearchCheckpointPreservesUnreadToolResults(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/sentinel-page"
	pageText := "SENTINEL_WEB_CONTENT_XYZ verified details."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	bigChunk := strings.Repeat("A", 11500)
	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Write large note", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Fetch sentinel", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "write_file", toolArgs: map[string]any{"path": "notes/big1.txt", "content": bigChunk}},
		{toolName: "read_file", toolArgs: map[string]any{"path": "notes/big1.txt"}},
		{toolName: "read_file", toolArgs: map[string]any{"path": "notes/big1.txt"}},
		{toolName: "read_file", toolArgs: map[string]any{"path": "notes/big1.txt"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "sentinel-report", "order": 1, "title": "Sentinel Report", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Completed without amnesia."}},
		{content: "All done cleanly."},
	}

	idx := 0
	var sawCheckpointWithPreservedTool bool
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		var hasCP, hasSentinel bool
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "WORKING MEMORY CHECKPOINT — reason=context_refresh") {
				hasCP = true
			}
			if m.Role == "tool" && strings.Contains(m.Content, "SENTINEL_WEB_CONTENT_XYZ") {
				hasSentinel = true
			}
		}
		if hasCP && hasSentinel {
			sawCheckpointWithPreservedTool = true
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Verify context refresh preserves latest web fetch", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("status = %q, want idle", got.Status)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("unexpected error: %q", asst.Error)
	}
	if !sawCheckpointWithPreservedTool {
		t.Fatal("expected context_refresh checkpoint to preserve the immediately preceding web_fetch tool result")
	}
}

func TestDeepResearchWebHoardingPacingNudge(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/hoard"
	pageText := "Primary source paragraph."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Research sources", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p1"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p2"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p3"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p4"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p5"}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "pacing-report", "order": 1, "title": "Pacing Report", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Synthesized after pacing nudge."}},
		{content: "Synthesized and finished."},
	}

	idx := 0
	var sawPacingNudge bool
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "[RESEARCH PACING]") {
				sawPacingNudge = true
			}
		}
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Test web-hoarding pacing nudge", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionIdle {
		t.Fatalf("status = %q, want idle", got.Status)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("unexpected error: %q", asst.Error)
	}
	if !sawPacingNudge {
		t.Fatal("expected [RESEARCH PACING] nudge after 4+ consecutive web-only rounds")
	}
}

func TestDeepResearchTimingPersistenceAndToolDurations(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	origTransport := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = origTransport
	})
	fakeURL, _ := url.Parse(fake.srv.URL)
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if fakeURL != nil && r.URL.Host == fakeURL.Host {
			return origTransport.RoundTrip(r)
		}
		if r.URL.Hostname() == "93.184.216.36" {
			time.Sleep(18 * time.Millisecond)
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": []string{"text/html"}},
				Body:       io.NopCloser(strings.NewReader("<html><head><title>Timed Page</title></head><body>Timed source content.</body></html>")),
				Request:    r,
			}, nil
		}
		return nil, fmt.Errorf("unexpected host %q", r.URL.Host)
	})

	// Turn 1: starts s1 in_progress, executes timed web_fetch (~18ms), then aborts prematurely after 12 no-tool responses.
	turn1Steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Timed fetch step", "kind": "research", "status": "in_progress"},
				{"id": "s2", "title": "Write timed report", "kind": "write", "status": "pending"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.36/timed"}},
	}
	idx1 := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if idx1 < len(turn1Steps) {
			s := turn1Steps[idx1]
			idx1++
			return s
		}
		return ragAgentChatStep{content: "paused mid-turn"}
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Measure timings across turn 1 and resume", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got1 := srv.chatSessions.Get(sess.ID)
	asst1 := got1.Messages[len(got1.Messages)-1]
	var fetchDurMs int64
	for _, entry := range asst1.ToolLog {
		if entry.Name == "web_fetch" {
			fetchDurMs = entry.DurationMs
		}
	}
	if fetchDurMs < 10 {
		t.Fatalf("expected persisted web_fetch ToolLog.DurationMs >= 10ms, got %d", fetchDurMs)
	}
	st1 := loadResearchState(filepath.Join("artifacts", asst1.ArtifactTS))
	if len(st1.Goals) != 1 || st1.Goals[0].ElapsedMs < 10 {
		t.Fatalf("expected Turn 1 Goal.ElapsedMs >= 10ms saved on interrupt, got %+v", st1.Goals)
	}
	turn1Elapsed := st1.Goals[0].ElapsedMs

	// Turn 2: resume, finish steps, sleep slightly before closing s1 -> verifies cumulative Goal & Step ElapsedMs.
	time.Sleep(10 * time.Millisecond)
	turn2Steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Timed fetch step", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Write timed report", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "timed-report", "order": 1, "title": "Timed Report", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Completed timed run."}},
		{content: "Done with timing telemetry."},
	}
	idx2 := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if idx2 >= len(turn2Steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := turn2Steps[idx2]
		idx2++
		return s
	}
	fake.mu.Unlock()

	srv.chatSessions.AppendUser(sess.ID, "continue", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got2 := srv.chatSessions.Get(sess.ID)
	asst2 := got2.Messages[len(got2.Messages)-1]
	if asst2.Error != "" {
		t.Fatalf("turn 2 unexpected error: %q", asst2.Error)
	}
	st2 := loadResearchState(filepath.Join("artifacts", asst2.ArtifactTS))
	if len(st2.Goals) != 1 || st2.Goals[0].Status != "completed" {
		t.Fatalf("expected Goal #1 completed, got %+v", st2.Goals)
	}
	if st2.Goals[0].ElapsedMs <= turn1Elapsed {
		t.Fatalf("expected cumulative Goal.ElapsedMs (%d) > turn 1 (%d)", st2.Goals[0].ElapsedMs, turn1Elapsed)
	}
	if st2.Goals[0].Steps[0].ElapsedMs < 15 {
		t.Fatalf("expected completed step s1 ElapsedMs >= 15ms, got %d", st2.Goals[0].Steps[0].ElapsedMs)
	}
	if asst2.ResearchProgress == nil || asst2.ResearchProgress.ElapsedMs <= turn1Elapsed {
		t.Fatalf("expected ResearchProgress.ElapsedMs > %d, got %+v", turn1Elapsed, asst2.ResearchProgress)
	}
}

func TestArtifactPartialEditTools(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	ctx := context.Background()

	mustArgs := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// 1. write_file + append_to_file
	out, err := srv.runArtifactTool(ctx, dir, "write_file", mustArgs(map[string]any{
		"path":    "app.html",
		"content": "<main>\n  <p>oldToken</p>\n  <p>oldToken</p>\n",
	}))
	if err != nil || !strings.Contains(out, "wrote app.html") {
		t.Fatalf("write_file failed: out=%q err=%v", out, err)
	}
	out, err = srv.runArtifactTool(ctx, dir, "append_to_file", mustArgs(map[string]any{
		"path":    "app.html",
		"content": "  <footer>end</footer>\n</main>\n",
	}))
	if err != nil || !strings.Contains(out, "appended") {
		t.Fatalf("append_to_file failed: out=%q err=%v", out, err)
	}

	// 2. read_file with start_line / end_line
	out, err = srv.runArtifactTool(ctx, dir, "read_file", mustArgs(map[string]any{
		"path":       "app.html",
		"start_line": 2,
		"end_line":   4,
	}))
	if err != nil {
		t.Fatalf("sliced read_file error: %v", err)
	}
	if !strings.Contains(out, "Lines 2-4 of 5") || !strings.Contains(out, "2:   <p>oldToken</p>") || !strings.Contains(out, "4:   <footer>end</footer>") {
		t.Fatalf("unexpected sliced read_file output:\n%s", out)
	}

	// 3. replace_in_file via start_line / end_line
	out, err = srv.runArtifactTool(ctx, dir, "replace_in_file", mustArgs(map[string]any{
		"path":       "app.html",
		"start_line": 4,
		"end_line":   4,
		"new_string": "  <footer>updated</footer>",
	}))
	if err != nil || !strings.Contains(out, "replaced lines 4-4") {
		t.Fatalf("line-range replace_in_file failed: out=%q err=%v", out, err)
	}

	// 4. replace_in_file via replace_all: true
	out, err = srv.runArtifactTool(ctx, dir, "replace_in_file", mustArgs(map[string]any{
		"path":        "app.html",
		"old_string":  "oldToken",
		"new_string":  "newToken",
		"replace_all": true,
	}))
	if err != nil || !strings.Contains(out, "2 occurrence(s)") {
		t.Fatalf("replace_all failed: out=%q err=%v", out, err)
	}

	fullOut, err := srv.runArtifactTool(ctx, dir, "read_file", mustArgs(map[string]any{"path": "app.html"}))
	if err != nil {
		t.Fatalf("full read_file error: %v", err)
	}
	want := "<main>\n  <p>newToken</p>\n  <p>newToken</p>\n  <footer>updated</footer>\n</main>\n"
	if fullOut != want {
		t.Fatalf("final file content mismatch:\ngot:\n%s\nwant:\n%s", fullOut, want)
	}
}

func TestDeepResearchEditSectionTool(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/edit-section"
	pageText := "Primary source verification text."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	initialMD := "## Overview\n\nOverview stays intact [1].\n\n## Examples\n\n```bash\n# Examples inside code block must be ignored\necho hello\n```\n\nOld brief example.\n\n## Conclusion\n\nConclusion stays intact."
	updatedSectionBody := "Updated worked example with Flux + Krea2 prompt templates and verified citations [1].\n\n" + testSubstantiveMarkdown(200, "[1]")

	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch docs", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Publish and refine guide", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "prompt-guide", "order": 1, "title": "Prompt Guide", "markdown": initialMD,
		}},
		{toolName: "research_edit_section", toolArgs: map[string]any{
			"slug": "prompt-guide", "heading": "## Examples", "markdown": updatedSectionBody,
		}},
		{toolName: "research_edit_section", toolArgs: map[string]any{
			"slug": "prompt-guide", "heading": "Edge Cases", "markdown": "Missing-heading fallback appended cleanly [1].",
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Edited sections surgically."}},
		{content: "Done with surgical section editing."},
	}
	idx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		s := steps[idx]
		idx++
		return s
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    25,
	})
	srv.chatSessions.AppendUser(sess.ID, "Edit article section test", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("unexpected error: %q", asst.Error)
	}

	artDir := filepath.Join("artifacts", asst.ArtifactTS)
	st := loadResearchState(artDir)
	if len(st.Articles) != 1 {
		t.Fatalf("expected 1 article, got %d", len(st.Articles))
	}
	md := st.Articles[0].Markdown
	if !strings.Contains(md, "Overview stays intact [1].") {
		t.Fatalf("Overview section was corrupted: %s", md)
	}
	if !strings.Contains(md, "Conclusion stays intact.") {
		t.Fatalf("Conclusion section was corrupted: %s", md)
	}
	if strings.Contains(md, "Old brief example.") {
		t.Fatalf("old Examples body should have been replaced: %s", md)
	}
	if !strings.Contains(md, "Updated worked example with Flux + Krea2 prompt templates") {
		t.Fatalf("updated Examples body missing: %s", md)
	}
	if strings.Count(md, "## Examples") != 1 {
		t.Fatalf("expected exactly 1 '## Examples' heading, got %d in:\n%s", strings.Count(md, "## Examples"), md)
	}
	if !strings.Contains(md, "## Edge Cases") || !strings.Contains(md, "Missing-heading fallback appended cleanly") {
		t.Fatalf("expected missing heading fallback section appended: %s", md)
	}
	indexBytes, err := os.ReadFile(filepath.Join(artDir, "index.html"))
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	if !strings.Contains(string(indexBytes), "Updated worked example") {
		t.Fatal("recompiled index.html missing updated section content")
	}
}

func TestArtifactSurgicalPatchFileAndLargeFileGuards(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	ctx := context.Background()

	mustArgs := func(v map[string]any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// 1. Multi-hunk surgical patch_file: replace + insert_after + insert_before + delete in one call
	initial := strings.Join([]string{
		"line 1: header",
		"line 2: keep",
		"line 3: old alpha",
		"line 4: old beta",
		"line 5: anchor_target",
		"line 6: drop_me_1",
		"line 7: drop_me_2",
		"line 8: footer",
	}, "\n") + "\n"

	out, err := srv.runArtifactTool(ctx, dir, "write_file", mustArgs(map[string]any{
		"path":    "app.html",
		"content": initial,
	}))
	if err != nil || strings.HasPrefix(out, "Error:") {
		t.Fatalf("write_file failed: out=%q err=%v", out, err)
	}

	out, err = srv.runArtifactTool(ctx, dir, "patch_file", mustArgs(map[string]any{
		"path": "app.html",
		"edits": []map[string]any{
			{"action": "replace", "start_line": 3, "end_line": 4, "content": "line 3: new alpha\nline 4: new beta"},
			{"action": "insert_after", "line": 4, "content": "line 4b: inserted after line 4"},
			{"action": "insert_before", "anchor": "line 5: anchor_target", "content": "line 4c: inserted before anchor"},
			{"action": "delete", "start_line": 6, "end_line": 7},
		},
	}))
	if err != nil || !strings.Contains(out, "applied 4 surgical edit(s)") {
		t.Fatalf("patch_file failed: out=%q err=%v", out, err)
	}

	gotBytes, err := os.ReadFile(filepath.Join(dir, "app.html"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"line 1: header",
		"line 2: keep",
		"line 3: new alpha",
		"line 4: new beta",
		"line 4b: inserted after line 4",
		"line 4c: inserted before anchor",
		"line 5: anchor_target",
		"line 8: footer",
	}, "\n") + "\n"
	if string(gotBytes) != want {
		t.Fatalf("patch_file result mismatch:\ngot:\n%s\nwant:\n%s", string(gotBytes), want)
	}

	// 2. Overlapping edits fail atomically without modifying the file
	out, err = srv.runArtifactTool(ctx, dir, "patch_file", mustArgs(map[string]any{
		"path": "app.html",
		"edits": []map[string]any{
			{"action": "replace", "start_line": 2, "end_line": 4, "content": "x"},
			{"action": "delete", "start_line": 3, "end_line": 5},
		},
	}))
	if err != nil || !strings.Contains(out, "overlap") {
		t.Fatalf("expected overlap error, got out=%q err=%v", out, err)
	}
	afterOverlap, _ := os.ReadFile(filepath.Join(dir, "app.html"))
	if string(afterOverlap) != want {
		t.Fatalf("overlapping patch_file modified file unexpectedly")
	}

	// 3. Large file guardrails on replace_in_file and write_file (while patch_file succeeds!)
	var bigBuilder strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&bigBuilder, "<section id=\"sec-%d\">Item content number %d with padding for large file check.</section>\n", i, i)
	}
	bigContent := bigBuilder.String()
	out, err = srv.runArtifactTool(ctx, dir, "write_file", mustArgs(map[string]any{
		"path":    "large.html",
		"content": bigContent,
	}))
	if err != nil || strings.HasPrefix(out, "Error:") {
		t.Fatalf("initial large write_file failed: out=%q err=%v", out, err)
	}

	out, err = srv.runArtifactTool(ctx, dir, "replace_in_file", mustArgs(map[string]any{
		"path":       "large.html",
		"old_string": "<section id=\"sec-100\">Item content number 100 with padding for large file check.</section>",
		"new_string": "<section id=\"sec-100\">Updated 100</section>",
	}))
	if err != nil || !strings.Contains(out, "do NOT use replace_in_file on large files") || !strings.Contains(out, "patch_file") {
		t.Fatalf("expected replace_in_file large-file guard error, got out=%q err=%v", out, err)
	}

	// write_file full overwrite on existing >8KB file refused unless overwrite: true
	out, err = srv.runArtifactTool(ctx, dir, "write_file", mustArgs(map[string]any{
		"path":    "large.html",
		"content": "rewritten",
	}))
	if err != nil || !strings.Contains(out, "refusing full overwrite of large existing file") || !strings.Contains(out, "patch_file") {
		t.Fatalf("expected write_file large-file guard error, got out=%q err=%v", out, err)
	}

	// patch_file succeeds cleanly on that same large file!
	out, err = srv.runArtifactTool(ctx, dir, "patch_file", mustArgs(map[string]any{
		"path": "large.html",
		"edits": []map[string]any{
			{"action": "replace", "line": 100, "content": "<section id=\"sec-100\">Surgically patched 100</section>"},
		},
	}))
	if err != nil || !strings.Contains(out, "applied 1 surgical edit(s)") {
		t.Fatalf("patch_file on large file failed: out=%q err=%v", out, err)
	}
	bigUpdated, _ := os.ReadFile(filepath.Join(dir, "large.html"))
	if !strings.Contains(string(bigUpdated), "Surgically patched 100") || strings.Contains(string(bigUpdated), "Item content number 100 ") {
		t.Fatal("large.html did not contain surgical edit result")
	}

	// write_file with overwrite: true works when explicitly requested
	out, err = srv.runArtifactTool(ctx, dir, "write_file", mustArgs(map[string]any{
		"path":      "large.html",
		"content":   "explicitly overwritten\n",
		"overwrite": true,
	}))
	if err != nil || strings.HasPrefix(out, "Error:") {
		t.Fatalf("write_file with overwrite=true failed: out=%q err=%v", out, err)
	}

	// 4. Deep Research guard also blocks patch_file on index.html
	if guard := checkDeepResearchIndexWriteGuard("patch_file", mustArgs(map[string]any{"path": "./index.html"})); guard == "" {
		t.Fatal("expected checkDeepResearchIndexWriteGuard to block patch_file on index.html")
	}
}

func TestDeepResearchExtractInlineCitationsAndPartialValidation(t *testing.T) {
	tests := []struct {
		name string
		md   string
		want []int
	}{
		{
			name: "extracts valid prose citations and comma groups",
			md:   "Flux uses dual encoders [1] while Krea2 uses LLM expansion [2, 5].",
			want: []int{1, 2, 5},
		},
		{
			name: "ignores fenced code blocks and inline backticks",
			md:   "Valid claim [1]. Inline code `tokens[77]` and `[512]` ignored.\n\n```python\nimg = generate(size=[1024, 1024], seed=[42])\n```\n\nAnother claim [3].",
			want: []int{1, 3},
		},
		{
			name: "ignores identifier indexing, zero-based coords, markdown links and ref links",
			md:   "Array tokens[77], matrix arr[0][1], box [0, 512], link [1](https://example.com), ref [2][ref], footnote [1]: note. Keep [4].",
			want: []int{4},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractInlineCitationIDs(tt.md)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("extractInlineCitationIDs() = %v, want %v", got, tt.want)
			}
		})
	}

	// Tool validation: valid [1] + stray [512] succeeds with CITATION NOTE and stores only [1];
	// article citing ONLY invalid [99] is rejected.
	srv := &Server{}
	dir := t.TempDir()
	ts := "test/ts"
	state := &researchState{
		PortalTitle: "Test",
		Goals:       []researchGoal{{ID: 1, Status: "active"}},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.com/1", Title: "Source 1", Domain: "example.com"},
		},
	}
	goal := &state.Goals[0]
	profile := deepResearchProfileFor("standard")
	loaded := true

	mustArgs := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}

	outMixed, _, progressMixed, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, ts, state, goal, profile, &loaded,
		"research_publish_article",
		mustArgs(map[string]any{
			"slug":     "mixed-cites",
			"title":    "Mixed Citations",
			"markdown": "## Overview\n\nGrounded claim [1] with stray bracket [512].",
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !progressMixed || strings.HasPrefix(outMixed, "Error:") {
		t.Fatalf("expected mixed valid+stray citations to succeed, got: %s", outMixed)
	}
	if !strings.Contains(outMixed, "CITATION NOTE") {
		t.Fatalf("expected CITATION NOTE warning, got: %s", outMixed)
	}
	if len(state.Articles) != 1 || !reflect.DeepEqual(state.Articles[0].Citations, []int{1}) {
		t.Fatalf("expected only valid citation [1] stored, got %+v", state.Articles)
	}

	outAllBad, _, progressAllBad, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, ts, state, goal, profile, &loaded,
		"research_publish_article",
		mustArgs(map[string]any{
			"slug":     "all-bad",
			"title":    "All Bad Citations",
			"markdown": "## Overview\n\nFabricated claim [99].",
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if progressAllBad || !strings.HasPrefix(outAllBad, "Error:") {
		t.Fatalf("expected all-invalid citations to be rejected, got: %s", outAllBad)
	}

	rendered := renderResearchPortalHTML(state)
	if !strings.Contains(rendered, "sourceById.has(n)") {
		t.Fatal("expected portal template to guard cite-pill rendering with sourceById.has(n)")
	}
}

func TestDeepResearchSourcePersistenceAndReadTool(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	ts := "test/src"
	state := &researchState{
		PortalTitle: "Source Persistence Test",
		Goals:       []researchGoal{{ID: 1, Status: "active"}},
	}
	goal := &state.Goals[0]
	profile := deepResearchProfileFor("standard")
	loaded := true

	filler := strings.Repeat("Spatial composition in diffusion models uses natural subject-action-environment ordering. ", 180)
	lateMarker := "UNIQUE_LATE_ANCHOR_KREA2_PRESETS: Krea2 modular preset layer controls camera focal length and lighting coherence."
	rawHTML := "<html><head><title>Krea2 Architecture</title></head><body>" +
		"<nav>Global Nav Menu Home Pricing Login</nav>" +
		"<main><article><h1>Krea2 Guide</h1><p>" + filler + "</p><p>" + lateMarker + "</p></article></main>" +
		"<footer>Footer Copyright 2026</footer></body></html>"

	_, extracted := extractVisibleText([]byte(rawHTML))
	if strings.Contains(extracted, "Global Nav Menu") || strings.Contains(extracted, "Footer Copyright") {
		t.Fatalf("expected boilerplate stripped before saving source, got: %s", truncateRunes(extracted, 300))
	}
	if !strings.Contains(extracted, lateMarker) {
		t.Fatalf("expected late technical content preserved in extracted body")
	}

	fetchArgs, _ := json.Marshal(map[string]any{"url": "https://docs.example.org/krea2"})
	recordedOut := srv.recordDeepResearchWebSources(dir, state, goal, "web_fetch", fetchArgs, "Title: Krea2 Architecture\n\n"+extracted)
	if !strings.Contains(recordedOut, "research_read_source") {
		t.Fatalf("expected web_fetch note mentioning research_read_source, got: %s", recordedOut)
	}

	savedBytes, err := os.ReadFile(researchSourceFilePath(dir, 1))
	if err != nil {
		t.Fatalf("expected persisted source file: %v", err)
	}
	if !strings.Contains(string(savedBytes), lateMarker) {
		t.Fatalf("saved source file missing late technical marker")
	}

	// Query search finds late-page marker even though raw source is >16K chars.
	queryArgs, _ := json.Marshal(map[string]any{"id": 1, "query": "modular preset focal length"})
	qOut, _, _, _, err := srv.runDeepResearchTool(context.Background(), nopSink{}, chatRequestBody{}, dir, ts, state, goal, profile, &loaded, "research_read_source", queryArgs, nil)
	if err != nil {
		t.Fatalf("research_read_source query error: %v", err)
	}
	if !strings.Contains(qOut, "UNIQUE_LATE_ANCHOR_KREA2_PRESETS") {
		t.Fatalf("expected query search to return late-page passage, got:\n%s", qOut)
	}

	// Offset pagination returns second slice cleanly.
	pageArgs, _ := json.Marshal(map[string]any{"id": 1, "offset": 4000, "limit": 2000})
	pOut, _, _, _, err := srv.runDeepResearchTool(context.Background(), nopSink{}, chatRequestBody{}, dir, ts, state, goal, profile, &loaded, "research_read_source", pageArgs, nil)
	if err != nil {
		t.Fatalf("research_read_source offset error: %v", err)
	}
	if !strings.Contains(pOut, "showing chars 4000..6000") {
		t.Fatalf("expected paginated range header, got:\n%s", pOut)
	}

	// Checkpoint includes fetched source snippet + notes/*.md file listing.
	_ = os.MkdirAll(filepath.Join(dir, "notes"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "notes", "krea2-findings.md"), []byte("notes"), 0o644)
	cp := buildDeepResearchCheckpointMessages("sys", "goal", dir, state, goal, profile, 4, "context_refresh", "")
	if len(cp) != 3 || !strings.Contains(cp[2].Content, "notes/krea2-findings.md") || !strings.Contains(cp[2].Content, "research_read_source") {
		t.Fatalf("checkpoint missing notes listing or source read guidance:\n%s", cp[2].Content)
	}
}

func TestDeepResearchWorkingMemoryScalingAndExternalCtx(t *testing.T) {
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	if err := srv.externalModels.Register("qwen-256k:latest", "http://127.0.0.1:9999/v1", "", []string{"completion", "tools"}, false); err != nil {
		t.Fatalf("Register external model: %v", err)
	}
	srv.externalModels.SetContextLength("qwen-256k:latest", 262144)

	gotCtx := srv.resolveDeepResearchNumCtx(context.Background(), chatRequestBody{Model: "qwen-256k:latest"})
	if gotCtx != 262144 {
		t.Fatalf("resolveDeepResearchNumCtx() = %d, want 262144", gotCtx)
	}

	maxChars, maxMsgs := computeDeepResearchWorkingBudget(gotCtx)
	if maxChars != 240000 || maxMsgs != 80 {
		t.Fatalf("computeDeepResearchWorkingBudget(262144) = (%d, %d), want (240000, 80)", maxChars, maxMsgs)
	}

	msgs := make([]ollama.ChatMessage, 30)
	for i := range msgs {
		msgs[i] = ollama.ChatMessage{Role: "user", Content: strings.Repeat("x", 2000)}
	}
	if shouldCheckpointDeepResearch(msgs, maxChars) {
		t.Fatal("expected 30 msgs / 60K chars NOT to trigger checkpoint wipe on 240K working budget")
	}
}

func TestDeepResearchMalformedJSONAndLengthFinishRecovery(t *testing.T) {
	trunc := json.RawMessage(`{"slug":"article-2","title":"Partial","markdown":"truncated before closing quote`)
	diag := diagnoseMalformedToolArgs(trunc)
	if !strings.Contains(diag, "truncated or invalid JSON") || !strings.Contains(diag, "research_append_section") {
		t.Fatalf("unexpected malformed args diagnostic: %s", diag)
	}

	srv := &Server{}
	dir := t.TempDir()
	state := &researchState{Goals: []researchGoal{{ID: 1, Status: "active"}}}
	loaded := true
	out, _, progress, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, "t", state, &state.Goals[0],
		deepResearchProfileFor("standard"), &loaded, "research_publish_article", trunc, nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if progress || !strings.Contains(out, "truncated or invalid JSON") {
		t.Fatalf("expected runDeepResearchTool to return truncation diagnostic, got: %s", out)
	}

	// Verify chatExternal propagates finish_reason="length" on finalChunk.DoneReason.
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":\"length\"}]}\n\n")
		fmt.Fprintf(w, "data: [DONE]\n\n")
	}))
	defer extSrv.Close()

	origTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv2 := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())
	if err := srv2.externalModels.Register("ext-len:latest", extSrv.URL, "", []string{"completion", "tools"}, false); err != nil {
		t.Fatalf("Register external model: %v", err)
	}

	var doneReason string
	err = srv2.chatWithModel(context.Background(), ollama.ChatRequest{
		Model:    "ext-len:latest",
		Stream:   true,
		Messages: []ollama.ChatMessage{{Role: "user", Content: "hi"}},
	}, func(ev ollama.ChatChunk) error {
		if ev.Done {
			doneReason = ev.DoneReason
		}
		return nil
	})
	if err != nil {
		t.Fatalf("chatWithModel error: %v", err)
	}
	if doneReason != "length" {
		t.Fatalf("finalChunk.DoneReason = %q, want \"length\"", doneReason)
	}

	cp := buildDeepResearchCheckpointMessages("sys", "goal", dir, state, &state.Goals[0], deepResearchProfileFor("standard"), 3, "premature_stop", "Previous turn hit finish_reason=length")
	if !strings.Contains(cp[2].Content, "LAST ISSUE / FAILURE TO AVOID REPEATING:") || !strings.Contains(cp[2].Content, "finish_reason=length") {
		t.Fatalf("expected checkpoint to preserve lastFailureNote:\n%s", cp[2].Content)
	}
}

func TestDeepResearchControlTokenSanitizationAndHistoryCleanup(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	state := &researchState{
		PortalTitle: "Sanitization Test",
		Goals:       []researchGoal{{ID: 1, Status: "active"}},
	}
	goal := &state.Goals[0]

	rawPage := "Title: Token Guide\n\nPrompt tags like </think>, <think>, <tool_call>, and <|im_end|> appear in docs."
	fetchArgs, _ := json.Marshal(map[string]any{"url": "https://example.org/tokens"})
	out := srv.recordDeepResearchWebSources(dir, state, goal, "web_fetch", fetchArgs, rawPage)
	for _, rawTok := range []string{"</think>", "<think>", "<tool_call>", "<|im_end|>"} {
		if strings.Contains(out, rawTok) {
			t.Fatalf("web_fetch output still contains raw control token %q:\n%s", rawTok, out)
		}
	}
	saved, err := os.ReadFile(researchSourceFilePath(dir, 1))
	if err != nil {
		t.Fatalf("read saved source: %v", err)
	}
	for _, rawTok := range []string{"</think>", "<think>", "<tool_call>", "<|im_end|>"} {
		if strings.Contains(string(saved), rawTok) {
			t.Fatalf("saved source still contains raw control token %q:\n%s", rawTok, string(saved))
		}
	}

	dirty := ollama.ChatMessage{
		Role:     "assistant",
		Thinking: "internal chain of thought",
		Content:  "leaked thought\n</think>\nClean summary.\n```bash\n''\n}",
		ToolCalls: []ollama.ToolCall{{
			Type: "function",
			Function: struct {
				Index     int             `json:"index,omitempty"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}{Name: "web_search", Arguments: json.RawMessage(`{"query":"unterminated`)},
		}},
	}
	clean := sanitizeDeepResearchAssistantForHistory(dirty)
	if clean.Thinking != "" {
		t.Fatalf("expected Thinking cleared in history, got %q", clean.Thinking)
	}
	if strings.Contains(clean.Content, "</think>") || strings.Contains(clean.Content, "leaked thought") {
		t.Fatalf("expected leaked thinking stripped from Content, got %q", clean.Content)
	}
	if clean.Content != "Clean summary." {
		t.Fatalf("clean.Content = %q, want %q", clean.Content, "Clean summary.")
	}
	if len(clean.ToolCalls) != 1 || string(clean.ToolCalls[0].Function.Arguments) != "{}" {
		t.Fatalf("expected invalid ToolCall arguments normalized to {}, got %+v", clean.ToolCalls)
	}

	rawXML := "Doc with <function=example_function_name><parameter=example_parameter_1>x</parameter></function></tool_call> and bare <function> / <parameter>"
	escapedXML := sanitizeDeepResearchControlTokens(rawXML)
	for _, tok := range []string{"<function=example_function_name>", "<parameter=example_parameter_1>", "</parameter>", "</function>", "</tool_call>", "<function>", "<parameter>"} {
		if strings.Contains(escapedXML, tok) {
			t.Fatalf("sanitizeDeepResearchControlTokens left raw tag %q:\n%s", tok, escapedXML)
		}
	}

	dirtyOrphan := ollama.ChatMessage{
		Role:    "assistant",
		Content: "<parameter=example_parameter_1>\nval\n</parameter>\n</function>\n</tool_call>Useful fact.",
	}
	cleanOrphan := sanitizeDeepResearchAssistantForHistory(dirtyOrphan)
	if cleanOrphan.Content != "Useful fact." {
		t.Fatalf("cleanOrphan.Content = %q, want %q", cleanOrphan.Content, "Useful fact.")
	}

	profile := deepResearchProfileFor("standard")
	fullSys := buildDeepResearchSystemPrompt(dir, state, goal, profile, false)
	compactSys := buildCompactDeepResearchSystemPrompt(state, goal, profile)
	for _, tok := range []string{"</think>", "<tool_call>"} {
		if strings.Contains(fullSys, tok) || strings.Contains(compactSys, tok) {
			t.Fatalf("deep research system prompt must not contain literal %q", tok)
		}
	}
}

func TestDeepResearchTextFallbackToolCallRecovery(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	allowed := map[string]bool{
		"web_search":               true,
		"web_fetch":                true,
		"research_read_source":     true,
		"research_plan":            true,
		"research_publish_article": true,
		"finish_research":          true,
	}

	tests := []struct {
		name     string
		content  string
		wantName string
		wantArgK string
		wantArgV any
		wantZero bool
	}{
		{
			name:     "recovers unpaired think close followed by bash python-style web_search",
			content:  "Let me search more sources.\n</think>\n\n```bash\nweb_search(query=\"flux krea2\")\n```\n",
			wantName: "web_search",
			wantArgK: "query",
			wantArgV: "flux krea2",
		},
		{
			name:     "recovers tool_call json tag",
			content:  `<tool_call>{"name":"web_fetch","arguments":{"url":"https://example.com"}}</tool_call>`,
			wantName: "web_fetch",
			wantArgK: "url",
			wantArgV: "https://example.com",
		},
		{
			name:     "recovers qwen xml function and parameter tags",
			content:  `<tool_call><function=research_read_source><parameter=id>2</parameter><parameter=query>lighting</parameter></function></tool_call>`,
			wantName: "research_read_source",
			wantArgK: "id",
			wantArgV: float64(2),
		},
		{
			name:     "recovers single-quoted call after orphan template parameter block",
			content:  "<parameter=example_parameter_1>\nvalue_1\n</parameter>\n<parameter=example_parameter_2>\nThis is the value for the second parameter\nthat can span\nmultiple lines\n</parameter>\n</function>\n</tool_call>'research_read_source' (id=2, query=\"Subcategories, production styles, and classification systems\")",
			wantName: "research_read_source",
			wantArgK: "query",
			wantArgV: "Subcategories, production styles, and classification systems",
		},
		{
			name:     "recovers backtick-quoted tool call",
			content:  "`web_search` (query=\"flux architecture\")",
			wantName: "web_search",
			wantArgK: "query",
			wantArgV: "flux architecture",
		},
		{
			name:     "recovers double-quoted tool call",
			content:  "\"web_fetch\" (url=\"https://example.org\")",
			wantName: "web_fetch",
			wantArgK: "url",
			wantArgV: "https://example.org",
		},
		{
			name:     "recovers colon kwargs on quoted call",
			content:  `'research_read_source' (id: 3, query: "architecture")`,
			wantName: "research_read_source",
			wantArgK: "id",
			wantArgV: float64(3),
		},
		{
			name:     "recovers unclosed qwen function block with parameter tags",
			content:  `<function=research_read_source><parameter=id>4</parameter>`,
			wantName: "research_read_source",
			wantArgK: "id",
			wantArgV: float64(4),
		},
		{
			name:     "ignores unknown disallowed tools",
			content:  "```bash\nrm_rf(path=\"/\")\n```",
			wantZero: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractTextFallbackToolCalls(tt.content, allowed)
			if tt.wantZero {
				if len(got) != 0 {
					t.Fatalf("expected 0 recovered calls, got %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 recovered call, got %d: %+v", len(got), got)
			}
			if got[0].Function.Name != tt.wantName {
				t.Fatalf("Name = %q, want %q", got[0].Function.Name, tt.wantName)
			}
			args := parseToolArgs(got[0].Function.Arguments)
			if args[tt.wantArgK] != tt.wantArgV {
				t.Fatalf("arg[%q] = %#v, want %#v (raw=%s)", tt.wantArgK, args[tt.wantArgK], tt.wantArgV, string(got[0].Function.Arguments))
			}
		})
	}

	t.Run("e2e_unpaired_think_bash_recovery", func(t *testing.T) {
		fake := newFakeOllamaRAGAgent()
		defer fake.Close()
		srv := newTestServer(t, fake.srv.URL)
		t.Chdir(t.TempDir())

		const fetchURL = "http://93.184.216.34/recovered"
		pageText := "Recovered source content for Flux and Krea2."
		stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

		steps := []ragAgentChatStep{
			{toolName: "research_plan", toolArgs: map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch recovered source", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
				},
			}},
			// Text-mode tool leak with unpaired </think>
			{content: "Thinking leaked\n</think>\n\n```bash\nweb_fetch(url=\"" + fetchURL + "\")\n```\n"},
			{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug": "recovered-report", "order": 1, "title": "Recovered Report", "markdown": testSubstantiveMarkdown(230, "[1]"),
			}},
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Recovered and finished."}},
			{content: "Done after text tool recovery."},
		}

		idx := 0
		var sawFormatNote bool
		var historyHadStrayThink bool
		fake.mu.Lock()
		fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
			for _, m := range req.Messages {
				if m.Role == "tool" && strings.Contains(m.Content, "[TOOL FORMAT NOTE]") {
					sawFormatNote = true
				}
				if m.Role == "assistant" && (strings.Contains(m.Content, "</think>") || m.Thinking != "") {
					historyHadStrayThink = true
				}
			}
			if isAuditorRequest(req) {
				return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
			}
			if idx >= len(steps) {
				return ragAgentChatStep{content: "done"}
			}
			s := steps[idx]
			idx++
			return s
		}
		fake.mu.Unlock()

		sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    25,
		})
		srv.chatSessions.AppendUser(sess.ID, "Recover from leaked </think> and bash tool call", nil)
		srv.runSessionTurn(context.Background(), sess.ID)

		got := srv.chatSessions.Get(sess.ID)
		if got.Status != chatSessionIdle {
			t.Fatalf("status = %q, want idle", got.Status)
		}
		asst := got.Messages[len(got.Messages)-1]
		if asst.Error != "" {
			t.Fatalf("unexpected error: %q", asst.Error)
		}
		if !sawFormatNote {
			t.Fatal("expected [TOOL FORMAT NOTE] appended after text-mode tool recovery")
		}
		if historyHadStrayThink {
			t.Fatal("expected assistant history messages sanitized of </think> and Thinking")
		}
		st := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
		if len(st.Goals) != 1 || st.Goals[0].Status != "completed" || len(st.Sources) == 0 {
			t.Fatalf("unexpected final research state: %+v", st)
		}
	})

	// End-to-end recovery from hallucinated template placeholder tool_call (example_function_name)
	// plus quoted text-mode 'research_read_source' in content.
	t.Run("e2e_template_placeholder_recovery", func(t *testing.T) {
		fake2 := newFakeOllamaRAGAgent()
		defer fake2.Close()
		srv2 := newTestServer(t, fake2.srv.URL)
		t.Chdir(t.TempDir())

		const srcURL = "http://93.184.216.34/classification"
		srcBody := "Subcategories, production styles, and classification systems: taxonomy details."
		stubbedWebTransport(t, fake2.srv.URL, srcURL, &srcBody)

		steps2 := []ragAgentChatStep{
			{toolName: "research_plan", toolArgs: map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch & read source", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
				},
			}},
			{toolName: "web_fetch", toolArgs: map[string]any{"url": srcURL}},
			{
				toolName: "example_function_name",
				toolArgs: map[string]any{"example_parameter_1": "value_1"},
				content:  "<parameter=example_parameter_1>\nvalue_1\n</parameter>\n</function>\n</tool_call>'research_read_source' (id=1, query=\"classification\")",
			},
			{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug": "taxonomy-report", "order": 1, "title": "Taxonomy Report", "markdown": testSubstantiveMarkdown(230, "[1]"),
			}},
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Recovered from example_function_name hallucination."}},
			{content: "Finished after template placeholder recovery."},
		}
		idx2 := 0
		var historyHadOrphanXML bool
		var historyHadPlaceholderTool bool
		fake2.mu.Lock()
		fake2.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
			for _, m := range req.Messages {
				if m.Role == "assistant" {
					if strings.Contains(m.Content, "<parameter=") || strings.Contains(m.Content, "</function>") || strings.Contains(m.Content, "</tool_call>") {
						historyHadOrphanXML = true
					}
					for _, tc := range m.ToolCalls {
						if tc.Function.Name == "example_function_name" {
							historyHadPlaceholderTool = true
						}
					}
				}
			}
			if isAuditorRequest(req) {
				return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
			}
			if idx2 >= len(steps2) {
				return ragAgentChatStep{content: "done"}
			}
			s := steps2[idx2]
			idx2++
			return s
		}
		fake2.mu.Unlock()

		sess2 := srv2.chatSessions.Create("chat-model:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    25,
		})
		srv2.chatSessions.AppendUser(sess2.ID, "Research taxonomy and recover from template placeholder", nil)
		srv2.runSessionTurn(context.Background(), sess2.ID)

		got2 := srv2.chatSessions.Get(sess2.ID)
		if got2.Status != chatSessionIdle {
			t.Fatalf("status = %q, want idle", got2.Status)
		}
		asst2 := got2.Messages[len(got2.Messages)-1]
		if asst2.Error != "" {
			t.Fatalf("unexpected error: %q", asst2.Error)
		}
		if historyHadOrphanXML {
			t.Fatal("expected orphan XML tags stripped from assistant history")
		}
		if historyHadPlaceholderTool {
			t.Fatal("expected placeholder tool call example_function_name replaced before appending to history")
		}
		var executedReadSource, executedExample bool
		for _, tl := range asst2.ToolLog {
			if tl.Name == "research_read_source" && tl.Status == "ok" {
				executedReadSource = true
			}
			if tl.Name == "example_function_name" {
				executedExample = true
			}
		}
		if !executedReadSource {
			t.Fatalf("expected research_read_source recovered and executed, toolLog=%+v", asst2.ToolLog)
		}
		if executedExample {
			t.Fatalf("expected example_function_name never executed, toolLog=%+v", asst2.ToolLog)
		}
	})
}

func TestDeepResearchOllamaNumCtxFloorAndPromptTooLongRecovery(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	newScriptedOllama := func(modelCtx int64, handler func(w http.ResponseWriter, req ollama.ChatRequest)) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/tags":
				writeJSON(w, http.StatusOK, map[string]any{
					"models": []map[string]any{{"name": "ctx-model:latest", "digest": "sha256:ctx1"}},
				})
			case "/api/ps":
				writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
			case "/api/show":
				modelInfo := map[string]any{}
				if modelCtx > 0 {
					modelInfo["general.architecture"] = "qwen3"
					modelInfo["qwen3.context_length"] = modelCtx
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"capabilities": []string{"completion", "tools"},
					"details":      map[string]any{"format": "safetensors"},
					"model_info":   modelInfo,
				})
			case "/api/chat":
				var req ollama.ChatRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				handler(w, req)
			default:
				http.NotFound(w, r)
			}
		}))
	}

	writeStep := func(w http.ResponseWriter, model string, step ragAgentChatStep) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		var calls string
		if step.toolName != "" {
			args, _ := json.Marshal(step.toolArgs)
			calls = `,"tool_calls":[{"function":{"name":` + mustJSON(step.toolName) + `,"arguments":` + string(args) + `}}]`
		}
		_, _ = w.Write([]byte(`{"model":"` + model + `","message":{"role":"assistant","content":` +
			mustJSON(step.content) + calls + `},"done":true,"done_reason":"stop","eval_count":1,"prompt_eval_count":1}` + "\n"))
	}

	writePromptTooLong := func(w http.ResponseWriter) {
		http.Error(w, `{"error":"the prompt is longer than the context length currently available to the model; shorten the prompt, adjust the context length in settings, or use a model with a longer context length"}`, http.StatusBadRequest)
	}

	const fetchURL = "http://93.184.216.34/ctx-test"
	pageText := "Verified context-length recovery documentation."

	t.Run("default NumCtxPct 100 injects num_ctx floor and excludes create_artifact", func(t *testing.T) {
		var mu sync.Mutex
		var round0NumCtx int
		var sawCreateArtifact bool
		idx := 0
		steps := []ragAgentChatStep{
			{toolName: "research_plan", toolArgs: map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch doc", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish doc", "kind": "write", "status": "done"},
				},
			}},
			{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
			{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug": "ctx-ok", "order": 1, "title": "Ctx OK", "markdown": testSubstantiveMarkdown(230, "[1]"),
			}},
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Completed with num_ctx floor."}},
			{content: "Done."},
		}

		var olSrv *httptest.Server
		olSrv = newScriptedOllama(131072, func(w http.ResponseWriter, req ollama.ChatRequest) {
			if isAuditorRequest(req) {
				writeStep(w, req.Model, ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`})
				return
			}
			nc := int(numFromAny(req.Options["num_ctx"]))
			if nc < 8192 {
				writePromptTooLong(w)
				return
			}
			mu.Lock()
			if round0NumCtx == 0 {
				round0NumCtx = nc
			}
			toolsSlice, _ := req.Tools.([]any)
			for _, rawTool := range toolsSlice {
				if rawBytes, err := json.Marshal(rawTool); err == nil && strings.Contains(string(rawBytes), `"name":"create_artifact"`) {
					sawCreateArtifact = true
				}
			}
			var st ragAgentChatStep
			if idx < len(steps) {
				st = steps[idx]
				idx++
			} else {
				st = ragAgentChatStep{content: "done"}
			}
			mu.Unlock()
			writeStep(w, req.Model, st)
		})
		defer olSrv.Close()

		srv := newTestServer(t, olSrv.URL)
		t.Chdir(t.TempDir())
		stubbedWebTransport(t, olSrv.URL, fetchURL, &pageText)

		sess := srv.chatSessions.Create("ctx-model:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    100,
		})
		srv.chatSessions.AppendUser(sess.ID, "Verify default 100% num_ctx floor", nil)
		srv.runSessionTurn(context.Background(), sess.ID)

		got := srv.chatSessions.Get(sess.ID)
		asst := got.Messages[len(got.Messages)-1]
		if asst.Error != "" {
			t.Fatalf("unexpected error: %q", asst.Error)
		}
		if round0NumCtx != 131072 {
			t.Fatalf("round0 num_ctx = %d, want 131072 (100%% of model max)", round0NumCtx)
		}
		if sawCreateArtifact {
			t.Fatal("create_artifact must not be included in Deep Research tools")
		}
	})

	t.Run("stage 1 expands num_ctx on HTTP 400 prompt too long without retry delay", func(t *testing.T) {
		var mu sync.Mutex
		var seenCtxs []int
		idx := 0
		steps := []ragAgentChatStep{
			{toolName: "research_plan", toolArgs: map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch doc", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish doc", "kind": "write", "status": "done"},
				},
			}},
			{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
			{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug": "stage1-ok", "order": 1, "title": "Stage 1 OK", "markdown": testSubstantiveMarkdown(230, "[1]"),
			}},
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Stage 1 recovered."}},
			{content: "Done."},
		}

		rejected := false
		olSrv := newScriptedOllama(32768, func(w http.ResponseWriter, req ollama.ChatRequest) {
			if isAuditorRequest(req) {
				writeStep(w, req.Model, ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`})
				return
			}
			nc := int(numFromAny(req.Options["num_ctx"]))
			mu.Lock()
			seenCtxs = append(seenCtxs, nc)
			mu.Unlock()
			// Reject the first request unconditionally so Stage-1 expansion is
			// exercised regardless of how prompt sizing lands on num_ctx.
			mu.Lock()
			alreadyRejected := rejected
			rejected = true
			mu.Unlock()
			if !alreadyRejected {
				writePromptTooLong(w)
				return
			}
			mu.Lock()
			var st ragAgentChatStep
			if idx < len(steps) {
				st = steps[idx]
				idx++
			} else {
				st = ragAgentChatStep{content: "done"}
			}
			mu.Unlock()
			writeStep(w, req.Model, st)
		})
		defer olSrv.Close()

		srv := newTestServer(t, olSrv.URL)
		t.Chdir(t.TempDir())
		stubbedWebTransport(t, olSrv.URL, fetchURL, &pageText)

		sess := srv.chatSessions.Create("ctx-model:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    25, // 8192 initially -> HTTP 400 -> Stage 1 expands to >=16384
		})
		srv.chatSessions.AppendUser(sess.ID, "Stage 1 recovery", nil)
		started := time.Now()
		srv.runSessionTurn(context.Background(), sess.ID)
		elapsed := time.Since(started)

		got := srv.chatSessions.Get(sess.ID)
		asst := got.Messages[len(got.Messages)-1]
		if asst.Error != "" {
			t.Fatalf("unexpected error: %q", asst.Error)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected fast-fail recovery without retry backoff, took %s", elapsed)
		}
		if len(seenCtxs) < 2 || seenCtxs[1] <= seenCtxs[0] || seenCtxs[1] < 16384 {
			t.Fatalf("expected num_ctx expansion to >=16384 after prompt-too-long rejection, got %v", seenCtxs)
		}
	})

	t.Run("stage 2 switches to compact prompt and compact tools when already at max context", func(t *testing.T) {
		var mu sync.Mutex
		var toolCounts []int
		var sysLens []int
		idx := 0
		steps := []ragAgentChatStep{
			{toolName: "research_plan", toolArgs: map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch doc", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish doc", "kind": "write", "status": "done"},
				},
			}},
			{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
			{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug": "stage2-ok", "order": 1, "title": "Stage 2 OK", "markdown": testSubstantiveMarkdown(230, "[1]"),
			}},
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Stage 2 recovered."}},
			{content: "Done."},
		}

		olSrv := newScriptedOllama(8192, func(w http.ResponseWriter, req ollama.ChatRequest) {
			if isAuditorRequest(req) {
				writeStep(w, req.Model, ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`})
				return
			}
			toolsSlice, _ := req.Tools.([]any)
			mu.Lock()
			toolCounts = append(toolCounts, len(toolsSlice))
			if len(req.Messages) > 0 {
				sysLens = append(sysLens, len(req.Messages[0].Content))
			}
			mu.Unlock()
			if len(toolsSlice) > 12 {
				writePromptTooLong(w)
				return
			}
			mu.Lock()
			var st ragAgentChatStep
			if idx < len(steps) {
				st = steps[idx]
				idx++
			} else {
				st = ragAgentChatStep{content: "done"}
			}
			mu.Unlock()
			writeStep(w, req.Model, st)
		})
		defer olSrv.Close()

		srv := newTestServer(t, olSrv.URL)
		t.Chdir(t.TempDir())
		stubbedWebTransport(t, olSrv.URL, fetchURL, &pageText)

		sess := srv.chatSessions.Create("ctx-model:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    100,
		})
		srv.chatSessions.AppendUser(sess.ID, "Stage 2 compact fallback", nil)
		srv.runSessionTurn(context.Background(), sess.ID)

		got := srv.chatSessions.Get(sess.ID)
		asst := got.Messages[len(got.Messages)-1]
		if asst.Error != "" {
			t.Fatalf("unexpected error: %q", asst.Error)
		}
		if len(toolCounts) < 2 || toolCounts[0] <= 12 || toolCounts[1] > 12 {
			t.Fatalf("expected compact tool reduction after Stage 2, got toolCounts=%v", toolCounts)
		}
		if len(sysLens) < 2 || sysLens[1] >= sysLens[0] {
			t.Fatalf("expected compact system prompt after Stage 2, got sysLens=%v", sysLens)
		}
	})

	t.Run("stage 3 fails fast with clear message when context is genuinely too small", func(t *testing.T) {
		olSrv := newScriptedOllama(4096, func(w http.ResponseWriter, req ollama.ChatRequest) {
			writePromptTooLong(w)
		})
		defer olSrv.Close()

		srv := newTestServer(t, olSrv.URL)
		t.Chdir(t.TempDir())

		sess := srv.chatSessions.Create("ctx-model:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    100,
		})
		srv.chatSessions.AppendUser(sess.ID, "Tiny 4096 context failure", nil)
		started := time.Now()
		srv.runSessionTurn(context.Background(), sess.ID)
		elapsed := time.Since(started)

		got := srv.chatSessions.Get(sess.ID)
		asst := got.Messages[len(got.Messages)-1]
		if !strings.Contains(asst.Error, "num_ctx=") || !strings.Contains(asst.Error, "could not fit inside model context") {
			t.Fatalf("expected clear context error with num_ctx, got %q", asst.Error)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected fast failure without retry sleep, took %s", elapsed)
		}
	})
}

func TestDeepResearchOllamaToolParseErrorRecovery(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	t.Run("classifier", func(t *testing.T) {
		positives := []error{
			errors.New("ollama: expected element type <function> but have <parameter>"),
			errors.New("ollama 500 Internal Server Error: xml syntax error on line 1"),
			errors.New("ollama: unexpected end element </tool_call>"),
			errors.New("ollama: error parsing tool call: invalid JSON"),
			errors.New("ollama: invalid character '}' looking for beginning of value"),
		}
		for _, err := range positives {
			if !isOllamaToolParseError(err) {
				t.Fatalf("expected isOllamaToolParseError(%v) = true", err)
			}
		}

		negatives := []error{
			nil,
			errors.New("ollama 400 Bad Request: the prompt is longer than the context length"),
			errors.New("dial tcp 127.0.0.1:11434: connection refused"),
			errors.New("decode chat chunk: invalid character 'x' looking for beginning of value"),
		}
		for _, err := range negatives {
			if isOllamaToolParseError(err) {
				t.Fatalf("expected isOllamaToolParseError(%v) = false", err)
			}
		}
	})

	newScriptedOllama := func(handler func(w http.ResponseWriter, req ollama.ChatRequest)) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/tags":
				writeJSON(w, http.StatusOK, map[string]any{
					"models": []map[string]any{{"name": "qwen35:latest", "digest": "sha256:q35"}},
				})
			case "/api/ps":
				writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
			case "/api/show":
				writeJSON(w, http.StatusOK, map[string]any{
					"capabilities": []string{"completion", "tools", "thinking"},
					"details":      map[string]any{"format": "safetensors"},
					"model_info": map[string]any{
						"general.architecture": "qwen3",
						"qwen3.context_length": 65536,
					},
				})
			case "/api/chat":
				var req ollama.ChatRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				handler(w, req)
			default:
				http.NotFound(w, r)
			}
		}))
	}

	writeStep := func(w http.ResponseWriter, model string, step ragAgentChatStep) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		var calls string
		if step.toolName != "" {
			args, _ := json.Marshal(step.toolArgs)
			calls = `,"tool_calls":[{"function":{"name":` + mustJSON(step.toolName) + `,"arguments":` + string(args) + `}}]`
		}
		_, _ = w.Write([]byte(`{"model":"` + model + `","message":{"role":"assistant","content":` +
			mustJSON(step.content) + calls + `},"done":true,"done_reason":"stop","eval_count":1,"prompt_eval_count":1}` + "\n"))
	}

	t.Run("recovers_mid_stream_xml_error_and_finishes", func(t *testing.T) {
		oldDelay := deepResearchToolParseRetryDelay
		deepResearchToolParseRetryDelay = 0
		t.Cleanup(func() { deepResearchToolParseRetryDelay = oldDelay })

		const fetchURL = "http://93.184.216.34/xml-recover"
		pageText := "Recovered source content after XML parse failure."

		var mu sync.Mutex
		reqNum := 0
		var round4HadCheckpoint bool
		var round4Temp float64
		var round5Temp float64

		olSrv := newScriptedOllama(func(w http.ResponseWriter, req ollama.ChatRequest) {
			if isAuditorRequest(req) {
				writeStep(w, req.Model, ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`})
				return
			}
			mu.Lock()
			cur := reqNum
			reqNum++
			mu.Unlock()

			switch cur {
			case 0:
				writeStep(w, req.Model, ragAgentChatStep{
					toolName: "research_plan",
					toolArgs: map[string]any{
						"steps": []map[string]any{
							{"id": "s1", "title": "Gather evidence", "kind": "research", "status": "done"},
							{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
						},
					},
				})
			case 1:
				writeStep(w, req.Model, ragAgentChatStep{
					toolName: "web_fetch",
					toolArgs: map[string]any{"url": fetchURL},
				})
			case 2:
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write([]byte(`{"model":"` + req.Model + `","message":{"role":"assistant","thinking":"Drafting article..."},"done":false}` + "\n"))
				_, _ = w.Write([]byte(`{"model":"` + req.Model + `","error":"expected element type <function> but have <parameter>"}` + "\n"))
			case 3:
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write([]byte(`{"model":"` + req.Model + `","error":"expected element type <function> but have <parameter>"}` + "\n"))
			case 4:
				mu.Lock()
				round4Temp = numFromAny(req.Options["temperature"])
				if len(req.Messages) == 3 && strings.Contains(req.Messages[2].Content, "malformed tool call") {
					round4HadCheckpoint = true
				}
				mu.Unlock()
				writeStep(w, req.Model, ragAgentChatStep{
					toolName: "research_publish_article",
					toolArgs: map[string]any{
						"slug": "xml-recovered", "order": 1, "title": "XML Recovered", "markdown": testSubstantiveMarkdown(230, "[1]"),
					},
				})
			case 5:
				mu.Lock()
				round5Temp = numFromAny(req.Options["temperature"])
				mu.Unlock()
				writeStep(w, req.Model, ragAgentChatStep{
					toolName: "finish_research",
					toolArgs: map[string]any{"summary": "Recovered from Ollama XML parse errors."},
				})
			default:
				writeStep(w, req.Model, ragAgentChatStep{content: "Done after recovery."})
			}
		})
		defer olSrv.Close()

		srv := newTestServer(t, olSrv.URL)
		t.Chdir(t.TempDir())
		stubbedWebTransport(t, olSrv.URL, fetchURL, &pageText)

		sess := srv.chatSessions.Create("qwen35:latest", SessionSettings{
			Temperature:  0.7,
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    100,
		})
		srv.chatSessions.AppendUser(sess.ID, "Research and recover from XML tool parse error", nil)
		srv.runSessionTurn(context.Background(), sess.ID)

		got := srv.chatSessions.Get(sess.ID)
		if got.Status != chatSessionIdle {
			t.Fatalf("status = %q, want idle", got.Status)
		}
		asst := got.Messages[len(got.Messages)-1]
		if asst.Error != "" {
			t.Fatalf("unexpected error: %q", asst.Error)
		}
		if !round4HadCheckpoint {
			t.Fatal("expected round 4 after consecutive XML parse errors to rebuild clean 3-message checkpoint")
		}
		if round4Temp <= 0 || round4Temp > 0.2 {
			t.Fatalf("expected round 4 retry temperature capped <= 0.2, got %v", round4Temp)
		}
		if math.Abs(round5Temp-0.7) > 1e-6 {
			t.Fatalf("expected round 5 temperature restored to 0.7 after recovery, got %v", round5Temp)
		}
		st := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
		if len(st.Goals) != 1 || st.Goals[0].Status != "completed" {
			t.Fatalf("expected completed goal, got %+v", st.Goals)
		}
	})

	t.Run("stops_cleanly_after_max_consecutive_tool_parse_errors", func(t *testing.T) {
		oldMax := deepResearchMaxConsecutiveToolParseErrors
		oldDelay := deepResearchToolParseRetryDelay
		deepResearchMaxConsecutiveToolParseErrors = 3
		deepResearchToolParseRetryDelay = 0
		t.Cleanup(func() {
			deepResearchMaxConsecutiveToolParseErrors = oldMax
			deepResearchToolParseRetryDelay = oldDelay
		})

		var mu sync.Mutex
		reqCount := 0
		olSrv := newScriptedOllama(func(w http.ResponseWriter, req ollama.ChatRequest) {
			mu.Lock()
			reqCount++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"model":"` + req.Model + `","error":"expected element type <function> but have <parameter>"}` + "\n"))
		})
		defer olSrv.Close()

		srv := newTestServer(t, olSrv.URL)
		t.Chdir(t.TempDir())

		sess := srv.chatSessions.Create("qwen35:latest", SessionSettings{
			Temperature:  0.7,
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
			NumCtxPct:    100,
		})
		srv.chatSessions.AppendUser(sess.ID, "Fail after max XML parse retries", nil)
		srv.runSessionTurn(context.Background(), sess.ID)

		got := srv.chatSessions.Get(sess.ID)
		asst := got.Messages[len(got.Messages)-1]
		if !strings.Contains(asst.Error, "malformed tool-call syntax 3 consecutive times") || !strings.Contains(asst.Error, "Resume the session") {
			t.Fatalf("unexpected terminal error message: %q", asst.Error)
		}
		if reqCount != 3 {
			t.Fatalf("reqCount = %d, want exact 3 without pre-stream retry amplification", reqCount)
		}
	})
}

func TestDeepResearchPortalRedesignRendering(t *testing.T) {
	state := &researchState{
		PortalTitle:    "Architecture & Performance Report",
		PortalSubtitle: "Comprehensive analysis across engines",
		UpdatedAt:      "2026-12-10T15:45:00Z",
		Goals: []researchGoal{
			{
				ID:        1,
				Depth:     "deep",
				Prompt:    "Evaluate inference engines and quantization.",
				Status:    "completed",
				Summary:   "Engine A leads latency by 28% on batched prompts while Engine B preserves tail accuracy [1].",
				ElapsedMs: 125000,
				AuditNote: "Verified quantitative claims against primary docs.",
				Steps: []researchStep{
					{ID: "s1", Title: "Gather specs", Kind: "research", Status: "done", ElapsedMs: 30000},
					{ID: "s2", Title: "Compare matrices", Kind: "write", Status: "done", ElapsedMs: 45000},
				},
				Experiments: []string{"python3 bench.py"},
			},
			{
				ID:     2,
				Depth:  "standard",
				Prompt: "Verify deployment tradeoffs.",
				Status: "active",
				Steps: []researchStep{
					{ID: "s3", Title: "Document caveats", Kind: "verify", Status: "in_progress"},
				},
			},
		},
		Articles: []researchArticle{
			{
				Slug:      "foundations",
				GoalID:    1,
				Order:     1,
				Category:  "Foundations",
				Title:     "Core Inference Architecture",
				Summary:   "Batch scheduling reduces tail latency under concurrent load [1].",
				Markdown:  "## Pipeline Overview\n\nDetailed architecture prose [1, 2].\n\n> [!IMPORTANT]\n> Always pin KV cache sizes before benchmarking.\n\n> [!TIP]\n> Prefer quantized cache only above 32K context.\n\n| Engine | TPS | Latency |\n| --- | --- | --- |\n| A | 120 | 18ms |\n| B | 92 | 24ms |\n\n- Parent bullet\n  - Child nested detail\n- [x] Verified baseline\n- [ ] Pending stress test\n\n```go\nfmt.Println(\"ok\")\n```\n",
				Citations: []int{1, 2},
				Benchmarks: []researchBenchmark{{
					Title:  "Throughput",
					Metric: "tok/s",
					Better: "higher",
					Series: []researchBenchmarkPoint{
						{Label: "Engine A", Value: 120, Notes: "Q4_K_M"},
						{Label: "Engine B", Value: 92},
					},
				}},
			},
			{
				Slug:      "pitfalls",
				GoalID:    1,
				Order:     2,
				Category:  "Pitfalls",
				Title:     "Operational Caveats & Edge Cases",
				Summary:   "Context overflow triggers sudden OOM failures unless bounded [2].",
				Markdown:  "## Failure Modes\n\n> [!WARNING]\n> Exceeding VRAM causes fallback to host RAM.\n\n> [!NOTE]\n> Monitor memory fragmentation across long runs.\n\nDetailed mitigation steps [2].\n",
				Citations: []int{2},
			},
		},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.org/engine-a", Title: "Engine A Spec", Domain: "example.org", Fetched: true, Snippet: "Batching docs."},
			{ID: 2, URL: "https://example.org/oom", Title: "Memory Limits Guide", Domain: "example.org", Fetched: false, Snippet: "Snippet preview."},
		},
	}

	rendered := renderResearchPortalHTML(state)
	for _, want := range []string{
		`id="research-state" type="application/json"`,
		`sourceById.has(n)`,
		`data-nav-view="overview"`,
		`id="read-progress"`,
		`id="sidebar-backdrop"`,
		`id="cite-popover"`,
		`id="print-all-container"`,
		`table-wrap`,
		`callout--warning`,
		`callout--tip`,
		`callout--important`,
		`callout--note`,
		`Architecture &amp; Performance Report`,
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("renderResearchPortalHTML missing expected token %q", want)
		}
	}

	startMarker := `<script id="research-state" type="application/json">`
	startIdx := strings.Index(rendered, startMarker)
	if startIdx < 0 {
		t.Fatal("missing research-state script tag")
	}
	jsonStart := startIdx + len(startMarker)
	jsonEnd := strings.Index(rendered[jsonStart:], `</script>`)
	if jsonEnd < 0 {
		t.Fatal("missing closing </script> for research-state")
	}
	var decoded researchState
	if err := json.Unmarshal([]byte(rendered[jsonStart:jsonStart+jsonEnd]), &decoded); err != nil {
		t.Fatalf("embedded research-state JSON invalid: %v", err)
	}
	if len(decoded.Articles) != 2 || len(decoded.Sources) != 2 || len(decoded.Goals) != 2 {
		t.Fatalf("unexpected decoded state counts: %+v", decoded)
	}

	profile := deepResearchProfileFor("standard")
	fullSys := buildDeepResearchSystemPrompt(t.TempDir(), state, &state.Goals[0], profile, false)
	compactSys := buildCompactDeepResearchSystemPrompt(state, &state.Goals[0], profile)
	for _, bad := range []string{"</think>", "<tool_call>", "<function>", "<parameter>"} {
		if strings.Contains(fullSys, bad) || strings.Contains(compactSys, bad) {
			t.Fatalf("prompt must not contain raw control token %q", bad)
		}
	}
}

func TestClassifyFollowUpResearchGoalMode(t *testing.T) {
	emptyState := &researchState{}
	if got := classifyFollowUpResearchGoalMode("Corrige el capítulo 1", emptyState); got != "research" {
		t.Fatalf("empty portal mode = %q, want research", got)
	}

	populated := &researchState{
		Articles: []researchArticle{
			{Slug: "arch", GoalID: 1, Order: 1, Title: "Architecture"},
		},
	}

	revisionCases := []string{
		"Corrige el capítulo de arquitectura y actualiza la tabla de comparación",
		"Actualiza los ejemplos de código y mejora la claridad",
		"Fix the latency table and refine section 2",
		"Por favor revisa los errores en el artículo 1",
		"El punto 3 tiene datos viejos",
	}
	for _, prompt := range revisionCases {
		if got := classifyFollowUpResearchGoalMode(prompt, populated); got != "revision" {
			t.Errorf("prompt %q => mode %q, want revision", prompt, got)
		}
	}

	expansionCases := []string{
		"Agrega un capítulo sobre deployment en producción",
		"Write a new chapter covering security hardening",
		"Crea un nuevo artículo sobre benchmarks en GPU",
		"Start a separate report on observability",
	}
	for _, prompt := range expansionCases {
		if got := classifyFollowUpResearchGoalMode(prompt, populated); got != "research" {
			t.Errorf("prompt %q => mode %q, want research", prompt, got)
		}
	}

	mixed := "Corrige el capítulo 1 y agrega un nuevo capítulo sobre caches"
	if got := classifyFollowUpResearchGoalMode(mixed, populated); got != "revision" {
		t.Errorf("mixed edit+expansion prompt => mode %q, want revision", got)
	}
}

func TestDeepResearchCancelDoesNotEmitError(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	startedChat := make(chan struct{}, 1)
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			writeJSON(w, http.StatusOK, map[string]any{
				"models": []map[string]any{{"name": "qwen35:latest", "digest": "sha256:q35"}},
			})
		case "/api/ps":
			writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
		case "/api/show":
			writeJSON(w, http.StatusOK, map[string]any{
				"capabilities": []string{"completion", "tools", "thinking"},
				"details":      map[string]any{"format": "safetensors"},
				"model_info": map[string]any{
					"general.architecture": "qwen3",
					"qwen3.context_length": 65536,
				},
			})
		case "/api/chat":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"model":"qwen35:latest","message":{"role":"assistant","content":"Partial streaming thought"},"done":false}` + "\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case startedChat <- struct{}{}:
			default:
			}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer olSrv.Close()

	srv := newTestServer(t, olSrv.URL)
	t.Chdir(t.TempDir())

	sess := srv.chatSessions.Create("qwen35:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    100,
	})
	srv.chatSessions.AppendUser(sess.ID, "Investigate cancellation safety", nil)

	ch, unsub := srv.chatSessions.Subscribe()
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	srv.chatSessions.bindRunning(sess.ID, cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.runSessionTurn(ctx, sess.ID)
	}()

	select {
	case <-startedChat:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Ollama stream to start")
	}

	if !srv.chatSessions.Cancel(sess.ID) {
		t.Fatal("expected Cancel to return true")
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancelled turn to exit")
	}

	var sawErrorEvent, sawCancelledEvent bool
	drainEvents := true
	for drainEvents {
		select {
		case ev := <-ch:
			if ev.ID == sess.ID && ev.Kind == chatSessionEventStream {
				if ev.Event == "error" {
					sawErrorEvent = true
				}
				if ev.Event == "cancelled" {
					sawCancelledEvent = true
				}
			}
		default:
			drainEvents = false
		}
	}
	if sawErrorEvent {
		t.Fatal("cancelled Deep Research turn must not emit an error stream event")
	}
	if !sawCancelledEvent {
		t.Fatal("expected cancelled stream event on clean session cancellation")
	}

	got := srv.chatSessions.Get(sess.ID)
	if got.Status != chatSessionCancelled {
		t.Fatalf("status = %q, want cancelled", got.Status)
	}
	if got.Error != "" {
		t.Fatalf("sess.Error = %q, want empty", got.Error)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("assistant.Error = %q, want empty", asst.Error)
	}
	if asst.ArtifactTS == "" {
		t.Fatal("expected ArtifactTS preserved on interrupted session")
	}
	st := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(st.Goals) != 1 || st.Goals[0].Status != "active" {
		t.Fatalf("expected Goal #1 saved as active on cancel, got %+v", st.Goals)
	}
}

func TestDeepResearchLiveSteeringDrainsQueueBetweenRounds(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	const fetchURL = "http://93.184.216.34/live-steer-source"
	pageText := "Primary source verification facts for live steering test."

	var mu sync.Mutex
	reqNum := 0
	var allReqs [][]ollama.ChatMessage

	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			writeJSON(w, http.StatusOK, map[string]any{
				"models": []map[string]any{{"name": "qwen35:latest", "digest": "sha256:q35"}},
			})
		case "/api/ps":
			writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
		case "/api/show":
			writeJSON(w, http.StatusOK, map[string]any{
				"capabilities": []string{"completion", "tools", "thinking"},
				"details":      map[string]any{"format": "safetensors"},
				"model_info": map[string]any{
					"general.architecture": "qwen3",
					"qwen3.context_length": 65536,
				},
			})
		case "/api/chat":
			var req ollama.ChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			writeStep := func(step ragAgentChatStep) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				var calls string
				if step.toolName != "" {
					args, _ := json.Marshal(step.toolArgs)
					calls = `,"tool_calls":[{"function":{"name":` + mustJSON(step.toolName) + `,"arguments":` + string(args) + `}}]`
				}
				_, _ = w.Write([]byte(`{"model":"` + req.Model + `","message":{"role":"assistant","content":` +
					mustJSON(step.content) + calls + `},"done":true,"done_reason":"stop","eval_count":1,"prompt_eval_count":1}` + "\n"))
			}
			if isAuditorRequest(req) {
				writeStep(ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`})
				return
			}
			if isBriefSynthesisRequest(req) {
				writeStep(ragAgentChatStep{content: `{"objective":"Investigate the initial topic with primary focus on quantized memory limits and VRAM trade-offs.","focus_areas":["Quantized memory limits"],"constraints":["Cite primary sources"],"out_of_scope":[],"revision_note":"Added focus on quantized memory limits."}`})
				return
			}
			mu.Lock()
			cur := reqNum
			reqNum++
			allReqs = append(allReqs, append([]ollama.ChatMessage(nil), req.Messages...))
			mu.Unlock()

			switch cur {
			case 0:
				writeStep(ragAgentChatStep{
					toolName: "research_plan",
					toolArgs: map[string]any{
						"steps": []map[string]any{
							{"id": "s1", "title": "Fetch source", "kind": "research", "status": "done"},
							{"id": "s2", "title": "Publish report", "kind": "write", "status": "done"},
						},
					},
				})
			case 1:
				writeStep(ragAgentChatStep{
					toolName: "web_fetch",
					toolArgs: map[string]any{"url": fetchURL},
				})
			case 2:
				writeStep(ragAgentChatStep{
					toolName: "research_publish_article",
					toolArgs: map[string]any{
						"slug":     "live-steered-chapter",
						"order":    1,
						"title":    "Live Steered Chapter",
						"markdown": testSubstantiveMarkdown(230, "[1]"),
					},
				})
			case 3:
				writeStep(ragAgentChatStep{
					toolName: "research_plan",
					toolArgs: map[string]any{
						"steps": []map[string]any{
							{"id": "user-d1", "title": "User instruction: Focus on quantized memory limits too", "kind": "write", "status": "done"},
						},
					},
				})
			case 4:
				writeStep(ragAgentChatStep{
					toolName: "finish_research",
					toolArgs: map[string]any{"summary": "Completed including live steering feedback."},
				})
			default:
				writeStep(ragAgentChatStep{content: "Finished with live instruction applied."})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer olSrv.Close()

	srv := newTestServer(t, olSrv.URL)
	t.Chdir(t.TempDir())

	origTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = origTransport })
	fakeURL, _ := url.Parse(olSrv.URL)

	var sessID string
	var qid string
	var parkedRan bool
	injected := false
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if fakeURL != nil && r.URL.Host == fakeURL.Host {
			return origTransport.RoundTrip(r)
		}
		if r.URL.String() == fetchURL {
			if !injected {
				injected = true
				qid, _ = srv.chatSessions.enqueueUser(sessID, "Focus on quantized memory limits too", nil, true)
				srv.chatSessions.Start(sessID, func() { parkedRan = true })
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": []string{"text/html"}},
				Body:       io.NopCloser(strings.NewReader("<html><head><title>Steered Source</title></head><body>" + pageText + "</body></html>")),
				Request:    r,
			}, nil
		}
		return nil, fmt.Errorf("unexpected external request to %s", r.URL.String())
	})

	sess := srv.chatSessions.Create("qwen35:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		NumCtxPct:    100,
	})
	sessID = sess.ID
	srv.chatSessions.AppendUser(sessID, "Initial topic before live steer", nil)
	srv.chatSessions.bindRunning(sessID, func() {})

	ch, unsub := srv.chatSessions.Subscribe()
	defer unsub()

	srv.runSessionTurn(context.Background(), sessID)

	if parkedRan {
		t.Fatal("parked queue callback should have been consumed cleanly by live steering, not re-executed as a separate turn")
	}
	got := srv.chatSessions.Get(sessID)
	if got.Status != chatSessionIdle {
		t.Fatalf("status = %q (err=%q), want idle", got.Status, got.Error)
	}
	if len(got.Queue) != 0 {
		t.Fatalf("expected sess.Queue drained after live steering, got %d item(s)", len(got.Queue))
	}

	var sawQueueConsumed bool
	var consumedQID string
	for {
		select {
		case ev := <-ch:
			if ev.ID == sessID && ev.Kind == chatSessionEventStream && ev.Event == "queue_consumed" {
				sawQueueConsumed = true
				if m, ok := ev.Data.(map[string]any); ok {
					if ids, ok := m["queue_ids"].([]string); ok && len(ids) > 0 {
						consumedQID = ids[0]
					}
				}
			}
		default:
			goto doneDrain
		}
	}
doneDrain:
	if !sawQueueConsumed || (qid != "" && consumedQID != qid) {
		t.Fatalf("expected queue_consumed event for %q, saw=%t got=%q", qid, sawQueueConsumed, consumedQID)
	}

	mu.Lock()
	var sawSteeredInModelPrompt bool
	var sawRefreshedSysPrompt bool
	for _, reqMsgs := range allReqs {
		if len(reqMsgs) > 0 && reqMsgs[0].Role == "system" &&
			strings.Contains(reqMsgs[0].Content, "DEVELOPED RESEARCH OBJECTIVE (v1)") &&
			strings.Contains(reqMsgs[0].Content, "quantized memory limits") {
			sawRefreshedSysPrompt = true
		}
		for _, m := range reqMsgs {
			if m.Role == "user" && strings.Contains(m.Content, "[LIVE USER INSTRUCTION") &&
				strings.Contains(m.Content, "Focus on quantized memory limits too") &&
				strings.Contains(m.Content, "UPDATED LIVING RESEARCH BRIEF") &&
				strings.Contains(m.Content, "user-d1") {
				sawSteeredInModelPrompt = true
			}
		}
	}
	mu.Unlock()
	if !sawSteeredInModelPrompt {
		t.Fatal("expected live user steering instruction, priority step user-d1, and updated brief injected directly into subsequent model round")
	}
	if !sawRefreshedSysPrompt {
		t.Fatal("expected msgs[0] system prompt to refresh immediately after live steering")
	}

	asst := got.Messages[len(got.Messages)-1]
	var sawSteeringTool bool
	for _, entry := range asst.ToolLog {
		if entry.Name == "user_steering" && entry.Status == "ok" && strings.Contains(entry.Description, "Focus on quantized memory limits too") {
			sawSteeringTool = true
		}
	}
	if !sawSteeringTool {
		t.Fatalf("expected user_steering entry in ToolLog, got %+v", asst.ToolLog)
	}

	st := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(st.Goals) != 1 {
		t.Fatalf("expected 1 Goal, got %d", len(st.Goals))
	}
	g := st.Goals[0]
	if g.Prompt != "Initial topic before live steer" {
		t.Fatalf("expected original Goal.Prompt kept immutable, got %q", g.Prompt)
	}
	if len(g.Directives) != 1 || g.Directives[0].Source != "live" || !strings.Contains(g.Directives[0].Text, "Focus on quantized memory limits too") {
		t.Fatalf("expected structured live directive stored cleanly, got %+v", g.Directives)
	}
	var foundUserStep bool
	for _, step := range g.Steps {
		if step.ID == "user-d1" && step.Status == "done" {
			foundUserStep = true
		}
	}
	if !foundUserStep {
		t.Fatalf("expected auto-injected priority step user-d1 in Goal.Steps, got %+v", g.Steps)
	}
	if g.Brief == nil || g.Brief.Version != 1 || !strings.Contains(g.Brief.Objective, "quantized memory limits") {
		t.Fatalf("expected evolved Brief v1 stored on Goal, got %+v", g.Brief)
	}
}

func TestDeepResearchRevisionGoalEditsInPlaceWithoutForcingNewChapters(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artifacts", "m", "2026-12-10_01-00-00")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}

	state := &researchState{
		PortalTitle:    "Flux Caption Engineering",
		PortalSubtitle: "Technical guide",
		Goals: []researchGoal{
			{
				ID:          1,
				Depth:       "exhaustive",
				Prompt:      "Write a complete guide on Flux prompts",
				Status:      "completed",
				CreatedAt:   "2026-12-10T01:00:00Z",
				CompletedAt: "2026-12-10T01:30:00Z",
			},
			{
				ID:        2,
				Mode:      "revision",
				Depth:     "exhaustive",
				Prompt:    "Corrige el capítulo de arquitectura y actualiza la tabla comparativa",
				Status:    "active",
				CreatedAt: "2026-12-10T01:35:00Z",
				Steps: []researchStep{
					{ID: "r1", Title: "Correct architecture chapter comparison", Kind: "write", Status: "done"},
				},
			},
		},
		Articles: []researchArticle{
			{
				Slug:      "core-architecture",
				GoalID:    1,
				Order:     1,
				Category:  "Foundations",
				Title:     "Core Architecture",
				Summary:   "Original summary [1].",
				Markdown:  testSubstantiveMarkdown(1150, "[1]") + "\n## Verification Checklist\n\nConfirmed architectural parameters [1].\n",
				Citations: []int{1},
			},
			{
				Slug:      "lighting-and-style",
				GoalID:    1,
				Order:     2,
				Category:  "Practice",
				Title:     "Lighting and Style",
				Summary:   "Lighting guide [1].",
				Markdown:  testSubstantiveMarkdown(1150, "[1]") + "\n## Production Lighting Checklist\n\nVerified exposure and key-to-fill ratios [1].\n",
				Citations: []int{1},
			},
		},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.org/flux", Title: "Flux Docs", Domain: "example.org", Kind: "web_fetch", Fetched: true},
		},
	}

	profile := deepResearchProfileFor("exhaustive")
	goal2 := &state.Goals[1]

	// 1. Prompt guidance reflects revision mode and relaxed article minimum (1 instead of 5).
	sysPrompt := buildDeepResearchSystemPrompt(artDir, state, goal2, profile, false)
	if !strings.Contains(sysPrompt, "IN-PLACE REVISION MODE") {
		t.Fatalf("expected IN-PLACE REVISION MODE in system prompt")
	}
	if !strings.Contains(sysPrompt, `slug="core-architecture"`) {
		t.Fatalf("expected existing slug listed in system prompt")
	}
	if !strings.Contains(sysPrompt, "Minimum articles created or updated for this Goal: 1") {
		t.Fatalf("expected relaxed revision article count (1) in system prompt")
	}

	// 2. Before touching any article, validateDeepResearchGate blocks with revision-specific guidance.
	if gateBefore := validateDeepResearchGate(state, goal2, profile); !strings.Contains(gateBefore, "Revision Goal #2") {
		t.Fatalf("expected revision gate error before edits, got: %q", gateBefore)
	}

	// 3. Edit an existing Goal #1 section via research_edit_section.
	sink := nopSink{}
	artifactLoaded := true
	argsJSON, _ := json.Marshal(map[string]any{
		"slug":     "core-architecture",
		"heading":  "Practical Examples & Calibration",
		"markdown": "Updated practical architecture calibration table and verified guidance replacing the outdated paragraph [1].\n\n| Engine | Latency | Throughput |\n| --- | --- | --- |\n| Flux | 12ms | 95 |\n",
	})
	out, _, progressMade, _, err := srv.runDeepResearchTool(
		context.Background(), sink, chatRequestBody{}, artDir, "m/2026-12-10_01-00-00",
		state, goal2, profile, &artifactLoaded, "research_edit_section", argsJSON, nil,
	)
	if err != nil {
		t.Fatalf("research_edit_section err = %v", err)
	}
	if !progressMade || !strings.Contains(out, "Replaced section") {
		t.Fatalf("unexpected edit output (progress=%t): %s", progressMade, out)
	}

	// Original GoalID stays 1 (not moved to Goal #2) and Goal #2 tracks TouchedArticleSlugs.
	if state.Articles[0].GoalID != 1 {
		t.Fatalf("expected updated article GoalID to remain 1, got %d", state.Articles[0].GoalID)
	}
	if len(goal2.TouchedArticleSlugs) != 1 || goal2.TouchedArticleSlugs[0] != "core-architecture" {
		t.Fatalf("expected TouchedArticleSlugs=[core-architecture], got %v", goal2.TouchedArticleSlugs)
	}
	if len(state.Articles) != 2 {
		t.Fatalf("expected existing 2 articles updated in place without adding new chapters, got %d", len(state.Articles))
	}

	// 4. Re-publishing existing slug via research_publish_article also preserves GoalID == 1.
	repubJSON, _ := json.Marshal(map[string]any{
		"slug":     "core-architecture",
		"title":    "Core Architecture",
		"category": "Foundations",
		"summary":  "Corrected summary [1].",
		"markdown": state.Articles[0].Markdown,
	})
	_, _, _, _, err = srv.runDeepResearchTool(
		context.Background(), sink, chatRequestBody{}, artDir, "m/2026-12-10_01-00-00",
		state, goal2, profile, &artifactLoaded, "research_publish_article", repubJSON, nil,
	)
	if err != nil {
		t.Fatalf("research_publish_article err = %v", err)
	}
	if state.Articles[0].GoalID != 1 {
		t.Fatalf("expected research_publish_article on existing slug to preserve GoalID=1, got %d", state.Articles[0].GoalID)
	}

	// 5. Gate now passes cleanly in exhaustive depth with 0 new chapters and 0 new web_fetch calls!
	if gateAfter := validateDeepResearchGate(state, goal2, profile); gateAfter != "" {
		t.Fatalf("expected revision gate to pass after in-place edit, got: %s", gateAfter)
	}

	// 6. Auditor dossier receives the edited Goal #1 article and REVISION MODE RULE.
	var capturedAuditorReq ollama.ChatRequest
	auditSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/chat" {
			_ = json.NewDecoder(r.Body).Decode(&capturedAuditorReq)
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"model":"qwen35:latest","message":{"role":"assistant","content":"{\"complete\":true,\"coverage_pct\":100,\"missing\":[],\"verdict\":\"In-place correction applied.\"}"},"done":true}` + "\n"))
		}
	}))
	defer auditSrv.Close()
	srv.ollama = ollama.New(auditSrv.URL)

	verdict, auditErr := srv.auditDeepResearchGoal(context.Background(), chatRequestBody{Model: "qwen35:latest"}, state, goal2, profile, "Updated architecture table in place.")
	if auditErr != nil || !verdict.Complete {
		t.Fatalf("audit failed: verdict=%+v err=%v", verdict, auditErr)
	}
	if len(capturedAuditorReq.Messages) < 2 {
		t.Fatalf("expected 2 messages sent to auditor")
	}
	if !strings.Contains(capturedAuditorReq.Messages[0].Content, "REVISION MODE RULE") {
		t.Fatalf("expected REVISION MODE RULE in auditor system prompt")
	}
	if !strings.Contains(capturedAuditorReq.Messages[1].Content, "Updated practical architecture calibration table") {
		t.Fatalf("expected edited Goal #1 article content in auditor dossier")
	}
}

func TestIsResumeNoOpPrompt(t *testing.T) {
	noOps := []string{
		"",
		"   ",
		"continua",
		"Continuá!",
		"continua por favor",
		"continue",
		"Continue.",
		"sigue",
		"Seguí...",
		"resume",
		"dale",
		"ok continua",
		"please continue",
	}
	for _, p := range noOps {
		if !isResumeNoOpPrompt(p) {
			t.Errorf("isResumeNoOpPrompt(%q) = false, want true", p)
		}
	}

	substantive := []string{
		"continua pero enfocate en Krea2",
		"actualiza la sección 2 con ejemplos",
		"Research Flux Dev vs Krea2",
		"fix the benchmark table",
	}
	for _, p := range substantive {
		if isResumeNoOpPrompt(p) {
			t.Errorf("isResumeNoOpPrompt(%q) = true, want false", p)
		}
	}
}

func TestResumeWithContinueDoesNotPolluteGoalOrSynthesizeBrief(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	var synthCalls int
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			writeJSON(w, http.StatusOK, map[string]any{
				"models": []map[string]any{{"name": "qwen35:latest", "digest": "sha256:q35"}},
			})
		case "/api/ps":
			writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
		case "/api/show":
			writeJSON(w, http.StatusOK, map[string]any{
				"capabilities": []string{"completion", "tools", "thinking"},
				"details":      map[string]any{"format": "safetensors"},
				"model_info":   map[string]any{"general.architecture": "qwen3", "qwen3.context_length": 65536},
			})
		case "/api/chat":
			var req ollama.ChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			writeStep := func(step ragAgentChatStep) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				var calls string
				if step.toolName != "" {
					args, _ := json.Marshal(step.toolArgs)
					calls = `,"tool_calls":[{"function":{"name":` + mustJSON(step.toolName) + `,"arguments":` + string(args) + `}}]`
				}
				_, _ = w.Write([]byte(`{"model":"` + req.Model + `","message":{"role":"assistant","content":` +
					mustJSON(step.content) + calls + `},"done":true,"done_reason":"stop","eval_count":1,"prompt_eval_count":1}` + "\n"))
			}
			if isBriefSynthesisRequest(req) {
				synthCalls++
				writeStep(ragAgentChatStep{content: `{"objective":"should not run"}`})
				return
			}
			if isAuditorRequest(req) {
				writeStep(ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`})
				return
			}
			if strings.Contains(strings.Join([]string{req.Messages[len(req.Messages)-1].Content}, ""), "continue") || req.Messages[0].Content != "" {
				// Step 1: finish_research since article & steps are already in place, else final text
				if req.Messages[len(req.Messages)-1].Role == "tool" {
					writeStep(ragAgentChatStep{content: "Resumed and completed cleanly."})
					return
				}
				writeStep(ragAgentChatStep{
					toolName: "finish_research",
					toolArgs: map[string]any{"summary": "Resumed and finished cleanly."},
				})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer olSrv.Close()

	srv := newTestServer(t, olSrv.URL)
	t.Chdir(t.TempDir())

	const existingDir = "existing-resume-noop"
	artDir := filepath.Join("artifacts", existingDir)
	seedState := &researchState{
		PortalTitle: "Flux Research",
		Goals: []researchGoal{{
			ID:     1,
			Depth:  "standard",
			Prompt: "Original clean objective",
			Status: "active",
			Steps: []researchStep{
				{ID: "s1", Title: "Research Flux", Kind: "research", Status: "done"},
				{ID: "s2", Title: "Publish report", Kind: "write", Status: "done"},
			},
			CreatedAt: "2026-12-10T01:00:00Z",
		}},
		Articles: []researchArticle{{
			Slug:      "flux-overview",
			GoalID:    1,
			Order:     1,
			Title:     "Flux Overview",
			Markdown:  testSubstantiveMarkdown(230, "[1]"),
			Citations: []int{1},
		}},
		Sources: []researchSource{{ID: 1, URL: "https://example.org/flux", Title: "Flux", Domain: "example.org", Fetched: true}},
	}
	if err := saveResearchState(artDir, seedState); err != nil {
		t.Fatal(err)
	}
	if err := writeResearchPortalAndMeta(artDir, seedState); err != nil {
		t.Fatal(err)
	}

	sess := srv.chatSessions.Create("qwen35:latest", SessionSettings{
		WebTools:          true,
		Artifacts:         true,
		DeepResearch:      true,
		DeepResearchDepth: "standard",
		NumCtxPct:         100,
	})
	srv.chatSessions.mu.Lock()
	srv.chatSessions.sessions[sess.ID].Messages = []SessionMessage{
		{Role: "user", Content: "Original clean objective"},
		{Role: "assistant", Content: "Paused", ArtifactTS: existingDir, ArtifactURL: "/api/artifacts/" + existingDir + "/"},
		{Role: "user", Content: "continua"},
	}
	srv.chatSessions.mu.Unlock()

	srv.runSessionTurn(context.Background(), sess.ID)

	if synthCalls != 0 {
		t.Fatalf("expected 0 brief synthesis calls for no-op 'continua', got %d", synthCalls)
	}
	loaded := loadResearchState(artDir)
	if len(loaded.Goals) != 1 {
		t.Fatalf("expected 1 Goal, got %d", len(loaded.Goals))
	}
	g := loaded.Goals[0]
	if g.Prompt != "Original clean objective" {
		t.Fatalf("Goal.Prompt polluted by resume no-op: %q", g.Prompt)
	}
	if len(g.Directives) != 0 {
		t.Fatalf("expected 0 directives on no-op resume, got %+v", g.Directives)
	}
	if g.Brief != nil {
		t.Fatalf("expected Brief nil on no-op resume, got %+v", g.Brief)
	}
}

func TestDeepResearchBriefSynthesisEvolvesObjectiveAndResolvesConflicts(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	var synthReqs []ollama.ChatRequest
	var researcherSysPrompts []string
	var auditorReqs []ollama.ChatRequest
	var returnBadJSON bool

	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			writeJSON(w, http.StatusOK, map[string]any{
				"models": []map[string]any{{"name": "qwen35:latest", "digest": "sha256:q35"}},
			})
		case "/api/ps":
			writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
		case "/api/show":
			writeJSON(w, http.StatusOK, map[string]any{
				"capabilities": []string{"completion", "tools", "thinking"},
				"details":      map[string]any{"format": "safetensors"},
				"model_info":   map[string]any{"general.architecture": "qwen3", "qwen3.context_length": 65536},
			})
		case "/api/chat":
			var req ollama.ChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			writeStep := func(step ragAgentChatStep) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				var calls string
				if step.toolName != "" {
					args, _ := json.Marshal(step.toolArgs)
					calls = `,"tool_calls":[{"function":{"name":` + mustJSON(step.toolName) + `,"arguments":` + string(args) + `}}]`
				}
				_, _ = w.Write([]byte(`{"model":"` + req.Model + `","message":{"role":"assistant","content":` +
					mustJSON(step.content) + calls + `},"done":true,"done_reason":"stop","eval_count":1,"prompt_eval_count":1}` + "\n"))
			}
			if isBriefSynthesisRequest(req) {
				synthReqs = append(synthReqs, req)
				if returnBadJSON {
					writeStep(ragAgentChatStep{content: "not valid json"})
					return
				}
				writeStep(ragAgentChatStep{content: `<think>merging instructions cleanly</think>{"objective":"Investigar exclusivamente la arquitectura y prompts de Krea2 en español con ejemplos prácticos.","focus_areas":["Arquitectura de Krea2","Presets modulares y sintaxis en español"],"constraints":["Redactar íntegramente en español","Incluir ejemplos anotados"],"out_of_scope":["Comparación con Flux Dev"],"revision_note":"Se descartó Flux Dev para enfocar el informe en Krea2 en español."}`})
				return
			}
			if isAuditorRequest(req) {
				auditorReqs = append(auditorReqs, req)
				writeStep(ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"Objetivo evolucionado cumplido."}`})
				return
			}
			if len(req.Messages) > 0 {
				researcherSysPrompts = append(researcherSysPrompts, req.Messages[0].Content)
			}
			lastMsg := req.Messages[len(req.Messages)-1]
			if lastMsg.Role == "tool" {
				if lastMsg.ToolName == "research_plan" {
					writeStep(ragAgentChatStep{
						toolName: "finish_research",
						toolArgs: map[string]any{"summary": "Informe enfocado en Krea2 en español."},
					})
					return
				}
				writeStep(ragAgentChatStep{content: "Objetivo actualizado y completado."})
				return
			}
			writeStep(ragAgentChatStep{
				toolName: "research_plan",
				toolArgs: map[string]any{
					"steps": []map[string]any{
						{"id": "user-d1", "title": "User instruction: Descarta Flux Dev y enfocate solo en Krea2 en español", "kind": "write", "status": "done"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer olSrv.Close()

	srv := newTestServer(t, olSrv.URL)
	t.Chdir(t.TempDir())

	const existingDir = "existing-brief-evolve"
	artDir := filepath.Join("artifacts", existingDir)
	seedState := &researchState{
		PortalTitle: "Krea2 Guide",
		Goals: []researchGoal{{
			ID:     1,
			Depth:  "standard",
			Prompt: "Compare Flux Dev and Krea2 in English",
			Status: "active",
			Steps: []researchStep{
				{ID: "s1", Title: "Research Flux Dev and Krea2", Kind: "research", Status: "done"},
				{ID: "s2", Title: "Publish comparison", Kind: "write", Status: "done"},
			},
			CreatedAt: "2026-12-10T01:00:00Z",
		}},
		Articles: []researchArticle{{
			Slug:      "krea2-guide",
			GoalID:    1,
			Order:     1,
			Title:     "Krea2 Guide",
			Markdown:  testSubstantiveMarkdown(230, "[1]"),
			Citations: []int{1},
		}},
		Sources: []researchSource{{ID: 1, URL: "https://example.org/krea2", Title: "Krea2", Domain: "example.org", Fetched: true}},
	}
	if err := saveResearchState(artDir, seedState); err != nil {
		t.Fatal(err)
	}
	if err := writeResearchPortalAndMeta(artDir, seedState); err != nil {
		t.Fatal(err)
	}

	sess := srv.chatSessions.Create("qwen35:latest", SessionSettings{
		WebTools:          true,
		Artifacts:         true,
		DeepResearch:      true,
		DeepResearchDepth: "standard",
		NumCtxPct:         50,
	})
	srv.chatSessions.mu.Lock()
	srv.chatSessions.sessions[sess.ID].Messages = []SessionMessage{
		{Role: "user", Content: "Compare Flux Dev and Krea2 in English"},
		{Role: "assistant", Content: "Paused", ArtifactTS: existingDir, ArtifactURL: "/api/artifacts/" + existingDir + "/"},
		{Role: "user", Content: "Descarta Flux Dev y enfocate solo en Krea2 en español"},
	}
	srv.chatSessions.mu.Unlock()

	srv.runSessionTurn(context.Background(), sess.ID)

	if len(synthReqs) != 1 {
		t.Fatalf("expected 1 synthesis call, got %d", len(synthReqs))
	}
	if gotTemp := numFromAny(synthReqs[0].Options["temperature"]); math.Abs(gotTemp-0.1) > 0.001 {
		t.Fatalf("synthesis temperature = %v, want 0.1", gotTemp)
	}
	if len(researcherSysPrompts) == 0 || !strings.Contains(researcherSysPrompts[0], "DEVELOPED RESEARCH OBJECTIVE (v1)") || !strings.Contains(researcherSysPrompts[0], "Comparación con Flux Dev") {
		t.Fatalf("expected evolved Brief and OUT OF SCOPE in Researcher system prompt, got:\n%v", researcherSysPrompts)
	}
	if len(auditorReqs) == 0 || !strings.Contains(auditorReqs[0].Messages[0].Content, "EVOLVED OBJECTIVE & PRECEDENCE RULE") ||
		!strings.Contains(auditorReqs[0].Messages[0].Content, "USER INSTRUCTION HYGIENE RULE") ||
		!strings.Contains(auditorReqs[0].Messages[1].Content, "OUT OF SCOPE / SUPERSEDED") {
		t.Fatalf("expected EVOLVED OBJECTIVE precedence rule, user instruction hygiene rule, and OutOfScope in Auditor dossier")
	}

	loaded := loadResearchState(artDir)
	g := loaded.Goals[0]
	if g.Prompt != "Compare Flux Dev and Krea2 in English" {
		t.Fatalf("expected original Prompt preserved cleanly without Follow-up concatenation, got %q", g.Prompt)
	}
	if len(g.Directives) != 1 || g.Directives[0].Source != "resume" || g.Directives[0].Text != "Descarta Flux Dev y enfocate solo en Krea2 en español" {
		t.Fatalf("unexpected Directives: %+v", g.Directives)
	}
	if g.Brief == nil || g.Brief.Version != 1 || len(g.Brief.OutOfScope) != 1 {
		t.Fatalf("unexpected Brief: %+v", g.Brief)
	}
	var foundResumeUserStep bool
	for _, step := range g.Steps {
		if step.ID == "user-d1" && step.Status == "done" {
			foundResumeUserStep = true
		}
	}
	if !foundResumeUserStep {
		t.Fatalf("expected auto-injected priority step user-d1 on resume, got %+v", g.Steps)
	}
	portalHTML := renderResearchPortalHTML(loaded)
	if !strings.Contains(portalHTML, `"brief"`) || !strings.Contains(portalHTML, `"directives"`) {
		t.Fatal("expected rendered portal JSON to embed brief and directives")
	}

	// Graceful fallback on unparseable synthesis JSON must preserve directive formatting without failing.
	returnBadJSON = true
	_, synthErr := srv.synthesizeResearchGoalBrief(context.Background(), chatRequestBody{Model: "qwen35:latest"}, loaded, &g, "Otra mejora")
	if synthErr == nil {
		t.Fatal("expected error on unparseable synthesis JSON")
	}
	_ = addGoalDirective(&g, "Otra mejora", "live")
	spec := formatResearchGoalSpecification(&g, true)
	if !strings.Contains(spec, "DEVELOPED RESEARCH OBJECTIVE (v1)") || !strings.Contains(spec, "Otra mejora") {
		t.Fatalf("expected verbatim backup directive included alongside prior brief, got:\n%s", spec)
	}
}

func TestResearchPlanAcceptsOptionalBrief(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artifacts", "m", "2026-12-10_02-00-00")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := &researchState{
		Goals: []researchGoal{{
			ID:     1,
			Depth:  "standard",
			Prompt: "Explain KV cache quantization",
			Status: "active",
		}},
	}
	goal := &state.Goals[0]
	artifactLoaded := false
	argsJSON, _ := json.Marshal(map[string]any{
		"portal_title": "KV Cache Quantization",
		"brief": map[string]any{
			"objective":    "Analyze KV cache quantization precision, VRAM savings, and perplexity impact.",
			"focus_areas":  []string{"Q8_0 vs Q4_0", "Perplexity trade-offs"},
			"constraints":  []string{"Cite official llama.cpp and Ollama docs"},
			"out_of_scope": []string{"Training-time quantization"},
		},
		"steps": []map[string]any{
			{"id": "s1", "title": "Inspect KV cache quant formats", "kind": "research", "status": "in_progress"},
		},
	})
	_, _, progressMade, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, artDir, "m/2026-12-10_02-00-00",
		state, goal, deepResearchProfileFor("standard"), &artifactLoaded, "research_plan", argsJSON, nil,
	)
	if err != nil || !progressMade {
		t.Fatalf("research_plan failed: progress=%t err=%v", progressMade, err)
	}
	if goal.Brief == nil || goal.Brief.Version != 1 || len(goal.Brief.FocusAreas) != 2 || len(goal.Brief.OutOfScope) != 1 {
		t.Fatalf("expected research_plan to populate Goal.Brief, got %+v", goal.Brief)
	}
}

func TestResearchPlanKeepsPortalTitleStableOnFollowUps(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artifacts", "m", "2026-12-23_02-00-00")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := &researchState{
		PortalTitle:    "IA 2026: Recorrido mensual de noticias",
		PortalSubtitle: "Cobertura de los doce meses del año",
		Goals: []researchGoal{{
			ID:     1,
			Depth:  "standard",
			Prompt: "Investigá la IA durante 2026 mes a mes",
			Status: "active",
		}},
	}
	goal := &state.Goals[0]
	artifactLoaded := false
	plan := func(title, subtitle string) string {
		argsJSON, _ := json.Marshal(map[string]any{
			"portal_title":    title,
			"portal_subtitle": subtitle,
			"steps": []map[string]any{
				{"id": "s1", "title": "Outline: months", "kind": "research", "status": "in_progress"},
			},
		})
		out, _, _, _, err := srv.runDeepResearchTool(
			context.Background(), nopSink{}, chatRequestBody{}, artDir, "m/2026-12-23_02-00-00",
			state, goal, deepResearchProfileFor("standard"), &artifactLoaded, "research_plan", argsJSON, nil,
		)
		if err != nil {
			t.Fatalf("research_plan failed: %v", err)
		}
		return out
	}

	// Before any directive the initial title can still be refined.
	plan("IA 2026: Recorrido mensual de noticias", "Cobertura de los doce meses del año")

	// A live follow-up directive about December must not rename the report.
	goal.Directives = append(goal.Directives, researchDirective{
		ID: "d1", Text: "Para diciembre agregá deslinde octubre-diciembre y los tres elementos del mes", Source: "live",
	})
	out := plan(
		"IA 2026: Recorrido mensual de noticias — deslinde octubre–diciembre y cobertura de los doce meses",
		"Continuar el portal mensual con deslinde por mes y verificación primaria de diciembre",
	)
	if state.PortalTitle != "IA 2026: Recorrido mensual de noticias" {
		t.Fatalf("follow-up directive renamed portal title to %q", state.PortalTitle)
	}
	if state.PortalSubtitle != "Cobertura de los doce meses del año" {
		t.Fatalf("follow-up directive rewrote portal subtitle to %q", state.PortalSubtitle)
	}
	if !strings.Contains(out, "Portal title/subtitle are stable across follow-up directives") {
		t.Fatalf("expected preservation note in research_plan output, got:\n%s", out)
	}

	// A revision goal on the same artifact also keeps the stable title.
	state.Goals = append(state.Goals, researchGoal{ID: 2, Prompt: "Cambiá el enfoque para diciembre", Status: "active"})
	revGoal := &state.Goals[1]
	argsJSON, _ := json.Marshal(map[string]any{
		"portal_title": "IA 2026: Edición diciembre",
		"steps": []map[string]any{
			{"id": "r1", "title": "Explore: December", "kind": "research", "status": "in_progress"},
		},
	})
	if _, _, _, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, artDir, "m/2026-12-23_02-00-00",
		state, revGoal, deepResearchProfileFor("standard"), &artifactLoaded, "research_plan", argsJSON, nil,
	); err != nil {
		t.Fatalf("revision research_plan failed: %v", err)
	}
	if state.PortalTitle != "IA 2026: Recorrido mensual de noticias" {
		t.Fatalf("revision goal renamed portal title to %q", state.PortalTitle)
	}

	// An explicit user request to rename the portal is still honored.
	goal.Directives = append(goal.Directives, researchDirective{
		ID: "d2", Text: "Renombrá el portal a IA 2026: Informe anual", Source: "live",
	})
	plan("IA 2026: Informe anual", "Cobertura anual")
	if state.PortalTitle != "IA 2026: Informe anual" {
		t.Fatalf("explicit rename directive was ignored, title=%q", state.PortalTitle)
	}
}

func TestDetectDegenerateThinkingLoop(t *testing.T) {
	normal := strings.Repeat("Inspecting architecture documentation for model quantization and memory layout details. ", 5)
	if reason, looped := detectDegenerateThinkingLoop(normal, ""); looped {
		t.Fatalf("did not expect normal thinking to trip loop detector: %q", reason)
	}

	repeatedPhrase := strings.Repeat("Wait let me re-verify the exact architecture parameter before calling tools.\n", 18)
	if reason, looped := detectDegenerateThinkingLoop(repeatedPhrase, ""); !looped || reason == "" {
		t.Fatalf("expected repeated reasoning phrase to trip loop detector, got looped=%t reason=%q", looped, reason)
	}

	// No punctuation or newlines: repeated 26-rune pattern without separators.
	contiguous := strings.Repeat("recheck previous hypothesis ", 50)
	if reason, looped := detectDegenerateThinkingLoop(contiguous, ""); !looped {
		t.Fatalf("expected contiguous repetition without newlines/punctuation to trip detector, got looped=%t reason=%q", looped, reason)
	}

	origBudget := deepResearchMaxThinkingRunesPerRound
	deepResearchMaxThinkingRunesPerRound = 200
	t.Cleanup(func() {
		deepResearchMaxThinkingRunesPerRound = origBudget
	})
	var unique strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&unique, "step-%d ", i)
	}
	if reason, looped := detectDegenerateThinkingLoop(unique.String(), ""); !looped {
		t.Fatalf("expected runaway thinking above rune budget to trip detector, got looped=%t reason=%q", looped, reason)
	}
}

func TestDeepResearchThinkingLoopRecoveryAndStopProgress(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	t.Run("thinking_loop_interrupt_and_recovery", func(t *testing.T) {
		var mu sync.Mutex
		var reqCount int
		var sawLoopCheckpoint bool
		var retryRepeatPenalty float64

		ollSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/tags":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"models": []map[string]any{{"name": "think-loop:latest", "model": "think-loop:latest", "digest": "sha256:loopdig"}},
				})
			case "/api/show":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"capabilities": []string{"completion", "tools", "thinking"},
					"model_info":   map[string]any{"qwen3.context_length": 32768},
				})
			case "/api/chat":
				var body ollama.ChatRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				reqCount++
				cur := reqCount
				mu.Unlock()

				w.Header().Set("Content-Type", "application/x-ndjson")
				flusher, _ := w.(http.Flusher)

				if cur == 1 {
					// Stream enough repeated thinking to trip the live detector, then block until interrupted.
					for i := 0; i < 20; i++ {
						chunk, _ := json.Marshal(ollama.ChatChunk{
							Model: body.Model,
							Message: ollama.ChatMessage{
								Role:     "assistant",
								Thinking: "Wait let me double check the exact user requirement again carefully.\n",
							},
						})
						fmt.Fprintf(w, "%s\n", chunk)
						if flusher != nil {
							flusher.Flush()
						}
					}
					select {
					case <-r.Context().Done():
						return
					case <-time.After(10 * time.Second):
						return
					}
				}

				if cur == 2 {
					mu.Lock()
					for _, m := range body.Messages {
						if strings.Contains(m.Content, "reason=thinking_loop") {
							sawLoopCheckpoint = true
						}
					}
					if body.Options != nil {
						if rp, ok := body.Options["repeat_penalty"].(float64); ok {
							retryRepeatPenalty = rp
						}
					}
					mu.Unlock()
				}

				// Return a clean tool call followed by done, then cancel once recovery is verified.
				planArgs, _ := json.Marshal(map[string]any{
					"portal_title": "Loop Recovery Check",
					"steps": []map[string]any{
						{"id": "s1", "title": "Inspect core architecture", "kind": "research", "status": "in_progress"},
					},
				})
				tc := ollama.ToolCall{Type: "function"}
				tc.Function.Name = "research_plan"
				tc.Function.Arguments = planArgs
				doneChunk, _ := json.Marshal(ollama.ChatChunk{
					Model:      body.Model,
					Message:    ollama.ChatMessage{Role: "assistant", ToolCalls: []ollama.ToolCall{tc}},
					Done:       true,
					DoneReason: "stop",
				})
				fmt.Fprintf(w, "%s\n", doneChunk)
				if flusher != nil {
					flusher.Flush()
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer ollSrv.Close()

		srv := newTestServer(t, ollSrv.URL)
		t.Chdir(t.TempDir())
		sess := srv.chatSessions.Create("think-loop:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
		})
		srv.chatSessions.AppendUser(sess.ID, "Investigate KV cache architecture", nil)

		ch, unsub := srv.chatSessions.Subscribe()
		defer unsub()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			srv.runSessionTurn(ctx, sess.ID)
		}()

		// Wait until round 2's research_plan succeeds, then cancel cleanly so we don't spin more rounds.
		deadline := time.After(6 * time.Second)
		for {
			select {
			case ev := <-ch:
				if ev.Kind == chatSessionEventStream && ev.ID == sess.ID && ev.Event == "tool" {
					if m, ok := ev.Data.(map[string]any); ok && m["phase"] == "done" && m["name"] == "research_plan" {
						cancel()
						goto waited
					}
				}
			case <-deadline:
				cancel()
				t.Fatal("timed out waiting for loop recovery round to run research_plan")
			}
		}
	waited:
		<-doneCh

		mu.Lock()
		defer mu.Unlock()
		if reqCount < 2 {
			t.Fatalf("expected at least 2 requests (loop interrupted + recovery retry), got %d", reqCount)
		}
		if !sawLoopCheckpoint {
			t.Fatal("expected recovery retry to rebuild checkpoint with reason=thinking_loop")
		}
		if retryRepeatPenalty < 1.15 {
			t.Fatalf("expected recovery retry to set repeat_penalty >= 1.15, got %v", retryRepeatPenalty)
		}
	})

	t.Run("stop_emits_stopped_progress_and_aborted_reason", func(t *testing.T) {
		ollSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/tags":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"models": []map[string]any{{"name": "stop-m:latest", "model": "stop-m:latest", "digest": "sha256:stopdig"}},
				})
			case "/api/show":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"capabilities": []string{"completion", "tools", "thinking"},
					"model_info":   map[string]any{"qwen3.context_length": 32768},
				})
			case "/api/chat":
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		}))
		defer ollSrv.Close()

		srv := newTestServer(t, ollSrv.URL)
		t.Chdir(t.TempDir())
		sess := srv.chatSessions.Create("stop-m:latest", SessionSettings{
			WebTools:     true,
			Artifacts:    true,
			DeepResearch: true,
		})
		srv.chatSessions.AppendUser(sess.ID, "Research something long", nil)

		ch, unsub := srv.chatSessions.Subscribe()
		defer unsub()

		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			srv.sessionTurn(sess.ID)
		}()

		// Wait until the initial planning research_progress event fires, then cancel.
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-ch:
				if ev.Kind == chatSessionEventStream && ev.ID == sess.ID && ev.Event == "research_progress" {
					srv.chatSessions.Cancel(sess.ID)
					goto waitStop
				}
			case <-deadline:
				srv.chatSessions.Cancel(sess.ID)
				t.Fatal("timed out waiting for initial research_progress event")
			}
		}
	waitStop:
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
			t.Fatal("sessionTurn did not stop within 5s after Cancel")
		}

		got := srv.chatSessions.Get(sess.ID)
		if got.Status != chatSessionCancelled {
			t.Fatalf("expected status=%q, got %q", chatSessionCancelled, got.Status)
		}
		last := got.Messages[len(got.Messages)-1]
		if last.DoneReason != "aborted" {
			t.Fatalf("expected DoneReason=aborted, got %q", last.DoneReason)
		}
		if last.ResearchProgress == nil || last.ResearchProgress.Phase != "stopped" {
			t.Fatalf("expected persisted ResearchProgress.Phase=stopped, got %+v", last.ResearchProgress)
		}
	})
}
