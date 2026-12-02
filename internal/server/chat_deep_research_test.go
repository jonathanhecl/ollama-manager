package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gense/ollama-manager/internal/ollama"
)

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
		if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "strict Research Auditor") {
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
			// 1. Plan
			{toolName: "research_plan", toolArgs: map[string]any{
				"portal_title":    "Algorithm X Investigation",
				"portal_subtitle": "Web verification + Python benchmark",
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch primary reference", "kind": "research", "status": "in_progress"},
					{"id": "s2", "title": "Run benchmark script", "kind": "experiment", "status": "pending"},
					{"id": "s3", "title": "Publish portal article", "kind": "write", "status": "pending"},
				},
			}},
			// 2. Premature text-only stop MUST be intercepted and nudged to continue!
			{content: "I am thinking of stopping early."},
			// 3. Fetch web source (records Source [1])
			{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
			// 4. Mark all steps done & publish initial article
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
				"summary":  "Initial overview with citation.",
				"markdown": "## Findings\n\nConfirmed complexity difference in [1].",
			}},
			// 5. First finish_research -> Auditor rejects!
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Initial summary"}},
			// 6. Address audit gap: write a script, exec it, publish benchmark article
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
				"markdown": "## Benchmark\n\nOptimized implementation is 6.8x faster than baseline [1].",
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
			// 7. Second finish_research -> Auditor approves!
			{toolName: "finish_research", toolArgs: map[string]any{"summary": "Verified sources and Python benchmark complete."}},
			// 8. Final user-facing executive report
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

	// Ensure state.json persisted cleanly
	st := loadResearchState(artifactDir)
	if len(st.Goals) != 1 || st.Goals[0].Status != "completed" {
		t.Fatalf("unexpected goals state: %+v", st.Goals)
	}
}

func TestDeepResearchMultiGoalContinuation(t *testing.T) {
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
			if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "strict Research Auditor") {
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
	})

	// Goal 1
	runScript([]ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"portal_title": "Multi-Goal Portal",
			"steps":        []map[string]any{{"id": "g1", "title": "Fetch source", "kind": "research", "status": "done"}},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "goal-one", "order": 1, "title": "Goal One Findings", "markdown": "Details from [1].",
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Goal 1 done"}},
		{content: "Goal 1 complete."},
	})
	srv.chatSessions.AppendUser(sess.ID, "Research part 1", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	// Goal 2 in the SAME persistent session
	runScript([]ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{{"id": "g2", "title": "Run local test", "kind": "experiment", "status": "done"}},
		}},
		{toolName: "exec", toolArgs: map[string]any{"command": "echo mem_ok"}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "goal-two", "order": 2, "title": "Goal Two Memory", "markdown": "Memory details verified [1].",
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

	// 2. Context compaction truncates old huge tool output while preserving system, goal, and recent tail
	longBody := strings.Repeat("x", 15000)
	msgs := []ollama.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "goal prompt"},
	}
	for i := 0; i < 12; i++ {
		msgs = append(msgs,
			ollama.ChatMessage{Role: "assistant", Thinking: "long thought", Content: "step"},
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
	// 1. Normalization
	if got := normalizeDeepResearchDepth(""); got != "standard" {
		t.Fatalf("empty depth = %q, want standard", got)
	}
	if got := normalizeDeepResearchDepth("EXHAUSTIVE"); got != "exhaustive" {
		t.Fatalf("EXHAUSTIVE = %q, want exhaustive", got)
	}
	if got := normalizeDeepResearchDepth("invalid"); got != "standard" {
		t.Fatalf("invalid = %q, want standard", got)
	}

	// 2. Settings merge & buildSessionBody carry depth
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

	// 3. Gate checks enforce depth floors for deep and exhaustive
	st := &researchState{
		Sources: []researchSource{{ID: 1, URL: "https://example.com", Title: "Ex", Domain: "example.com"}},
		Articles: []researchArticle{
			{Slug: "a1", GoalID: 1, Order: 1, Title: "A1", Markdown: "hi", Citations: []int{1}},
		},
	}
	goal := &researchGoal{
		ID:    1,
		Steps: []researchStep{{ID: "s1", Title: "One", Status: "done"}},
	}
	if msg := validateDeepResearchGate(st, goal, deepResearchProfileFor("standard")); msg != "" {
		t.Fatalf("standard profile unexpectedly rejected valid minimal goal: %s", msg)
	}
	deepMsg := validateDeepResearchGate(st, goal, deepResearchProfileFor("deep"))
	if !strings.Contains(deepMsg, "at least 4 plan step") ||
		!strings.Contains(deepMsg, "at least 3 published article") ||
		!strings.Contains(deepMsg, "at least 3 primary evidence") {
		t.Fatalf("deep profile gate missing expected checks: %s", deepMsg)
	}
	exhMsg := validateDeepResearchGate(st, goal, deepResearchProfileFor("exhaustive"))
	if !strings.Contains(exhMsg, "at least 6 plan step") ||
		!strings.Contains(exhMsg, "at least 5 published article") ||
		!strings.Contains(exhMsg, "at least 6 primary evidence") {
		t.Fatalf("exhaustive profile gate missing expected checks: %s", exhMsg)
	}

	// 4. Full session run with depth=deep records Depth & MaxRounds=180
	const u1 = "http://93.184.216.34/deep-1"
	const u2 = "http://93.184.216.34/deep-2"
	p1 := "Source one content."
	stubbedWebTransport(t, fake.srv.URL, u1, &p1)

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
		{toolName: "research_publish_article", toolArgs: map[string]any{"slug": "art-1", "order": 1, "title": "Art 1", "markdown": "Ref [1]."}},
		{toolName: "research_publish_article", toolArgs: map[string]any{"slug": "art-2", "order": 2, "title": "Art 2", "markdown": "Ref [1]."}},
		{toolName: "research_publish_article", toolArgs: map[string]any{"slug": "art-3", "order": 3, "title": "Art 3", "markdown": "Ref [1]."}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Deep research complete."}},
		{content: "Done with deep mode."},
	}
	idx := 0
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "strict Research Auditor") {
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
	if asst.ResearchProgress == nil || asst.ResearchProgress.Depth != "deep" || asst.ResearchProgress.MaxRounds != 180 {
		t.Fatalf("unexpected ResearchProgress: %+v", asst.ResearchProgress)
	}
	rState := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(rState.Goals) != 1 || rState.Goals[0].Depth != "deep" {
		t.Fatalf("unexpected persisted goal depth: %+v", rState.Goals)
	}
}
