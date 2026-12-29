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
	"sync"
	"testing"

	"github.com/gense/ollama-manager/internal/ollama"
	"github.com/gense/ollama-manager/internal/rag"
)

func conceptBoolPtr(b bool) *bool { return &b }

func TestResearchSaveConceptRequiresFetchedSource(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	ts := "model/ts"
	state := &researchState{
		PortalTitle: "Concept Grounding Study",
		Goals:       []researchGoal{{ID: 1, Status: "active"}},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.com/snippet-only", Title: "Snippet Only", Domain: "example.com", Fetched: false},
			{ID: 2, URL: "https://example.com/fetched-spec", Title: "Primary Spec", Domain: "example.com", Fetched: true},
		},
	}
	goal := &state.Goals[0]
	profile := deepResearchProfileFor("standard")
	loaded := false
	bodyWeb := chatRequestBody{WebTools: conceptBoolPtr(true)}

	mustArgs := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}

	// 1. Rejects empty source_ids when web tools are enabled and no exec experiments exist.
	outEmpty, _, progEmpty, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, bodyWeb, dir, ts, state, goal, profile, &loaded,
		"research_save_concept",
		mustArgs(map[string]any{
			"term":       "Flux.2",
			"definition": "Assumed model architecture.",
			"source_ids": []int{},
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if progEmpty || !strings.Contains(outEmpty, "EVIDENCE-FIRST GATE") {
		t.Fatalf("expected EVIDENCE-FIRST GATE rejection for empty source_ids, got: %s", outEmpty)
	}

	// 2. Rejects non-existent source ID.
	outMissing, _, progMissing, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, bodyWeb, dir, ts, state, goal, profile, &loaded,
		"research_save_concept",
		mustArgs(map[string]any{
			"term":       "Flux.2",
			"definition": "Assumed model architecture.",
			"source_ids": []int{99},
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if progMissing || !strings.Contains(outMissing, "does not exist") {
		t.Fatalf("expected non-existent source error, got: %s", outMissing)
	}

	// 3. Rejects snippet-only source (Fetched: false).
	outSnippet, _, progSnippet, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, bodyWeb, dir, ts, state, goal, profile, &loaded,
		"research_save_concept",
		mustArgs(map[string]any{
			"term":       "Flux.2",
			"definition": "Guessed from snippet.",
			"source_ids": []int{1},
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if progSnippet || !strings.Contains(outSnippet, "only a search snippet (not fetched)") {
		t.Fatalf("expected snippet-only rejection, got: %s", outSnippet)
	}

	// 4. Accepts fetched source [2] and persists concept.
	outOK, _, progOK, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, bodyWeb, dir, ts, state, goal, profile, &loaded,
		"research_save_concept",
		mustArgs(map[string]any{
			"term":            "Flux.2",
			"aliases":         []string{"FLUX.2 [dev]", "Flux 2"},
			"category":        "Model Architecture",
			"definition":      "Flow-matching image generation model documented in the primary spec.",
			"facts":           []string{"Uses natural language captions instead of token weighting."},
			"distinctions":    []string{"Do NOT confuse with Stable Diffusion weight syntax (word:1.3)."},
			"corrected_prior": "Contrary to older SD priors, parentheses weights are ignored.",
			"source_ids":      []int{2},
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !progOK || !strings.Contains(outOK, "Saved verified concept") {
		t.Fatalf("expected Saved verified concept, got: %s", outOK)
	}
	if len(state.Concepts) != 1 || state.Concepts[0].VerifiedBy != "web_fetch" {
		t.Fatalf("unexpected state.Concepts after save: %+v", state.Concepts)
	}

	// 5. Upserts/merges when matching by alias (case-insensitive) without duplicating entries.
	outMerge, _, progMerge, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, bodyWeb, dir, ts, state, goal, profile, &loaded,
		"research_save_concept",
		mustArgs(map[string]any{
			"term":       "flux 2",
			"aliases":    []string{"Flux2 Dev"},
			"definition": "Updated primary-spec definition covering Flux 2 variants.",
			"facts":      []string{"Supports structured JSON expansion."},
			"source_ids": []int{2},
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !progMerge || !strings.Contains(outMerge, "Updated verified concept") {
		t.Fatalf("expected Updated verified concept, got: %s", outMerge)
	}
	if len(state.Concepts) != 1 || len(state.Concepts[0].Facts) != 2 {
		t.Fatalf("expected 1 merged concept with 2 facts, got %+v", state.Concepts)
	}

	// 6. Allows verified_by="exec" when !webOn and empirical exec experiments exist.
	goal.Experiments = []string{"python3 bench.py"}
	outExec, _, progExec, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{WebTools: conceptBoolPtr(false)}, dir, ts, state, goal, profile, &loaded,
		"research_save_concept",
		mustArgs(map[string]any{
			"term":        "Local Throughput Baseline",
			"definition":  "Measured 124 req/s in benchmark run.",
			"source_ids":  []int{},
			"verified_by": "exec",
		}),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !progExec || !strings.Contains(outExec, "Saved verified concept") {
		t.Fatalf("expected exec concept save to succeed, got: %s", outExec)
	}
	if len(state.Concepts) != 2 || state.Concepts[1].VerifiedBy != "exec" {
		t.Fatalf("expected VerifiedBy=exec on second concept, got %+v", state.Concepts)
	}
}

func TestResearchSaveConceptMergesNearDuplicates(t *testing.T) {
	state := &researchState{
		Sources: []researchSource{{ID: 1, URL: "https://example.com/a", Title: "Source A", Domain: "example.com", Fetched: true}},
	}
	goal := &researchGoal{ID: 1}
	save := func(term string, aliases []string) (*researchConcept, bool, string) {
		args := map[string]any{
			"term":       term,
			"definition": "Verified definition for " + term + ".",
			"source_ids": []int{1},
		}
		if len(aliases) > 0 {
			args["aliases"] = aliases
		}
		return upsertResearchConcept(state, goal, true, args)
	}

	if _, updated, errMsg := save("Flux.2", nil); errMsg != "" || updated {
		t.Fatalf("expected first save to create, updated=%v err=%q", updated, errMsg)
	}
	if _, updated, errMsg := save("Flux 2", nil); errMsg != "" || !updated {
		t.Fatalf("expected punctuation variant to update existing card, updated=%v err=%q", updated, errMsg)
	}
	if len(state.Concepts) != 1 {
		t.Fatalf("expected 1 Flux concept after punctuation merge, got %+v", state.Concepts)
	}

	if _, _, errMsg := save("Claude", nil); errMsg != "" {
		t.Fatalf("unexpected error saving Claude: %s", errMsg)
	}
	if _, updated, errMsg := save("Claude / claude.ai", nil); errMsg != "" || !updated {
		t.Fatalf("expected qualified variant to merge into plain Claude, updated=%v err=%q", updated, errMsg)
	}
	if _, updated, errMsg := save("Claude (escándalo de Anthropic)", nil); errMsg != "" || !updated {
		t.Fatalf("expected accent/parenthetical variant to merge into Claude, updated=%v err=%q", updated, errMsg)
	}
	if len(state.Concepts) != 2 {
		t.Fatalf("expected Claude variants to share one card, got %+v", state.Concepts)
	}
	foundAlias := false
	for _, al := range state.Concepts[1].Aliases {
		if strings.Contains(al, "escándalo") {
			foundAlias = true
		}
	}
	if !foundAlias {
		t.Fatalf("expected merged variant to be kept as alias, got %+v", state.Concepts[1].Aliases)
	}

	if _, _, errMsg := save("Muse Glimmer", nil); errMsg != "" {
		t.Fatalf("unexpected error saving Muse Glimmer: %s", errMsg)
	}
	if _, updated, errMsg := save("Muse Glimmer 1.5", nil); errMsg != "" || updated {
		t.Fatalf("expected versioned model not to merge with base model, updated=%v err=%q", updated, errMsg)
	}
	if len(state.Concepts) != 4 {
		t.Fatalf("expected 4 concepts after version check, got %d: %+v", len(state.Concepts), state.Concepts)
	}

	legacy := []researchConcept{
		{ID: "a", Term: "Muse Glimmer", Definition: "first", SourceIDs: []int{1}},
		{ID: "b", Term: "muse-glimmer", Definition: "second", Facts: []string{"kept fact"}, SourceIDs: []int{1}},
	}
	deduped := dedupeResearchConcepts(legacy)
	if len(deduped) != 1 || len(deduped[0].Facts) != 1 {
		t.Fatalf("expected legacy punctuation duplicate to merge, got %+v", deduped)
	}
}

func TestResearchLookupSearchesConceptsAndAllSourcesAndWarnsOnMiss(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	ts := "model/ts"
	state := &researchState{
		PortalTitle: "Concept Lookup Study",
		Goals:       []researchGoal{{ID: 1, Status: "active"}},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.com/a", Title: "Prompt Spec A", Domain: "example.com", Fetched: true},
			{ID: 2, URL: "https://example.com/b", Title: "Preset Spec B", Domain: "example.com", Fetched: true},
		},
		Concepts: []researchConcept{
			{
				ID:             "flux-2",
				Term:           "Flux.2",
				Aliases:        []string{"Técnica de Prompting", "qwen3.5:27b"},
				Category:       "Architecture",
				Definition:     "Dual-encoder architecture using natural prose without weighting tokens.",
				Facts:          []string{"Supports 2048px native resolution."},
				Distinctions:   []string{"Do NOT confuse with Krea2 LLM preset expansion."},
				CorrectedPrior: "Weight tags like (cat:1.4) do not apply.",
				SourceIDs:      []int{1},
				VerifiedBy:     "web_fetch",
			},
		},
	}

	saveDeepResearchFetchedSource(dir, 1, state.Sources[0].URL, state.Sources[0].Title, "2026-12-11T00:00:00Z",
		"Flux.2 uses T5-XXL prose descriptions.\n\nNegative weights are silently ignored by the parser.")
	saveDeepResearchFetchedSource(dir, 2, state.Sources[1].URL, state.Sources[1].Title, "2026-12-11T00:00:00Z",
		"Krea2 exposes modular_preset_alpha for lighting.\n\nNo concept card exists yet for modular_preset_alpha.")

	// 1. Matches accent-folded alias and technical token across both concept card and source 1.
	resTech := lookupResearchKnowledge(dir, state, "tecnica de prompting qwen3.5:27b", "all", 6)
	if !strings.Contains(resTech, "=== VERIFIED CONCEPT CARDS ===") || !strings.Contains(resTech, "Flux.2") || !strings.Contains(resTech, "Do NOT confuse") {
		t.Fatalf("expected concept card match in lookup, got:\n%s", resTech)
	}

	// 2. Searches across all fetched sources simultaneously and warns [CONCEPT GAP] when no concept matches.
	resGap := lookupResearchKnowledge(dir, state, "modular_preset_alpha", "all", 6)
	if !strings.Contains(resGap, "[2] Preset Spec B") || !strings.Contains(resGap, "modular_preset_alpha") {
		t.Fatalf("expected cross-source hit in source [2], got:\n%s", resGap)
	}
	if !strings.Contains(resGap, "[CONCEPT GAP]") {
		t.Fatalf("expected [CONCEPT GAP] guidance when only source matched, got:\n%s", resGap)
	}

	// 3. Total miss triggers [NOT YET INVESTIGATED] anti-assumption directive.
	resMiss := lookupResearchKnowledge(dir, state, "uninvestigated_xyz_protocol", "all", 6)
	if !strings.Contains(resMiss, "[NOT YET INVESTIGATED]") || !strings.Contains(resMiss, "DO NOT assume") {
		t.Fatalf("expected [NOT YET INVESTIGATED] anti-assumption warning, got:\n%s", resMiss)
	}

	// 4. Also verifies tool wiring via runDeepResearchTool.
	args, _ := json.Marshal(map[string]any{"query": "Flux.2", "scope": "concepts", "limit": 3})
	toolOut, _, progressMade, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{WebTools: conceptBoolPtr(true)}, dir, ts, state, &state.Goals[0],
		deepResearchProfileFor("standard"), nil, "research_lookup", args, nil,
	)
	if err != nil {
		t.Fatalf("research_lookup tool err: %v", err)
	}
	if progressMade || !strings.Contains(toolOut, "Flux.2") {
		t.Fatalf("unexpected research_lookup tool output: progress=%t out=%s", progressMade, toolOut)
	}
}

func TestDeepResearchEvidenceFirstGatesPromptsCheckpointAndAudit(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	// 1. Brief synthesizer system prompt enforces anti-assumption / evidence-first rules.
	var sawBriefPrompt bool
	var sawAuditConceptStore bool
	const fetchURL = "http://93.184.216.34/evidence-first"
	pageText := "Krea2 HyperPreset uses layered natural-language anchors and explicit lighting descriptors."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	// Verify direct gate unit behavior:
	// (a) research_publish_article blocks when WebTools=true and 0 fetched sources / 0 experiments.
	unitState := &researchState{
		PortalTitle: "Unit Gate",
		Goals:       []researchGoal{{ID: 1, Status: "active"}},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.com/snip", Title: "Snippet", Domain: "example.com", Fetched: false},
		},
	}
	unitArgs, _ := json.Marshal(map[string]any{
		"slug":     "premature",
		"title":    "Premature",
		"markdown": testSubstantiveMarkdown(230, "[1]"),
	})
	pubBlocked, _, pubProg, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{WebTools: conceptBoolPtr(true)}, t.TempDir(), "m/t",
		unitState, &unitState.Goals[0], deepResearchProfileFor("standard"), nil, "research_publish_article", unitArgs, nil,
	)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if pubProg || !strings.Contains(pubBlocked, "EVIDENCE-FIRST GATE") {
		t.Fatalf("expected research_publish_article gate rejection with 0 fetched sources, got: %s", pubBlocked)
	}

	// (b) validateDeepResearchGate rejects snippet-only citations in deep mode.
	deepState := &researchState{
		Sources: []researchSource{{ID: 1, URL: "https://example.com/snip", Title: "Snip", Domain: "example.com", Fetched: false}},
		Articles: []researchArticle{
			{Slug: "a1", GoalID: 1, Order: 1, Title: "A1", Markdown: testSubstantiveMarkdown(700, "[1]"), Citations: []int{1}},
		},
	}
	deepGoal := &researchGoal{
		ID:    1,
		Steps: []researchStep{{ID: "s1", Status: "done"}, {ID: "s2", Status: "done"}, {ID: "s3", Status: "done"}, {ID: "s4", Status: "done"}},
	}
	gateMsg := validateDeepResearchGate(deepState, deepGoal, deepResearchProfileFor("deep"))
	if !strings.Contains(gateMsg, "cites only search snippets") {
		t.Fatalf("expected deep gate to reject snippet-only citations, got: %s", gateMsg)
	}

	// (c) System prompts and checkpoint glossary embed evidence-first directives & concepts.
	fullSys := buildDeepResearchSystemPrompt(t.TempDir(), &researchState{}, deepGoal, deepResearchProfileFor("deep"), false)
	if !strings.Contains(fullSys, "EPISTEMIC PRIORITY #1 — INVESTIGATION OVER PRETRAINING") || !strings.Contains(fullSys, "research_save_concept") {
		t.Fatalf("expected full system prompt to include EPISTEMIC PRIORITY #1 and concept tools")
	}
	compactSys := buildCompactDeepResearchSystemPrompt(&researchState{}, deepGoal, deepResearchProfileFor("deep"))
	if !strings.Contains(compactSys, "EPISTEMIC PRIORITY #1") || !strings.Contains(compactSys, "research_save_concept") {
		t.Fatalf("expected compact system prompt to include EPISTEMIC PRIORITY #1 and concept tools")
	}
	cpState := &researchState{
		PortalTitle: "CP",
		Sources:     []researchSource{{ID: 1, Title: "Primary", Domain: "example.com", Fetched: true}},
		Concepts: []researchConcept{{
			ID:           "hyperpreset",
			Term:         "HyperPreset",
			Aliases:      []string{"HP"},
			Definition:   "Layered natural-language anchor system.",
			Distinctions: []string{"Not compatible with SD tag weights."},
			SourceIDs:    []int{1},
		}},
	}
	cpMsgs := buildDeepResearchCheckpointMessages(fullSys, "Research HyperPreset", t.TempDir(), cpState, deepGoal, deepResearchProfileFor("standard"), 3, "checkpoint", "")
	if len(cpMsgs) < 3 || !strings.Contains(cpMsgs[2].Content, "VERIFIED CONCEPT GLOSSARY (IN-RESEARCH RAG — GROUND TRUTH)") || !strings.Contains(cpMsgs[2].Content, "HyperPreset") {
		t.Fatalf("expected checkpoint message to inject VERIFIED CONCEPT GLOSSARY, got: %+v", cpMsgs)
	}

	// (d) synthesizeResearchGoalBrief checks anti-assumption rule.
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isBriefSynthesisRequest(req) {
			if strings.Contains(req.Messages[0].Content, "ANTI-ASSUMPTION / EVIDENCE-FIRST RULE") &&
				strings.Contains(req.Messages[0].Content, "USER INSTRUCTION IS DIRECTION, NOT CONTENT") {
				sawBriefPrompt = true
			}
			return ragAgentChatStep{content: `{"objective":"Investigate Krea2 HyperPreset strictly from primary docs.","focus_areas":["What is HyperPreset?"],"constraints":[],"out_of_scope":[],"revision_note":"Framed interrogatively"}`}
		}
		return ragAgentChatStep{content: `{}`}
	}
	fake.mu.Unlock()
	if brief, bErr := srv.synthesizeResearchGoalBrief(context.Background(), chatRequestBody{Model: "chat-model:latest"}, &researchState{}, &researchGoal{ID: 1, Prompt: "Explain Krea2 HyperPreset"}, "Focus on HyperPreset"); bErr != nil || brief == nil {
		t.Fatalf("synthesizeResearchGoalBrief failed: err=%v brief=%+v", bErr, brief)
	}
	if !sawBriefPrompt {
		t.Fatalf("expected brief synthesizer system prompt to contain ANTI-ASSUMPTION / EVIDENCE-FIRST RULE and USER INSTRUCTION IS DIRECTION, NOT CONTENT")
	}

	// (e) End-to-end Deep Research turn with web_fetch -> research_save_concept -> research_lookup -> publish -> finish_research.
	stepIdx := 0
	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"portal_title": "HyperPreset Evidence Study",
			"steps": []map[string]any{
				{"id": "s1", "title": "Fetch Krea2 HyperPreset primary docs", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Save concept and publish verified chapter", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}},
		{toolName: "research_save_concept", toolArgs: map[string]any{
			"term":       "HyperPreset",
			"definition": "Layered natural-language anchor system with explicit lighting descriptors.",
			"source_ids": []int{1},
		}},
		{toolName: "research_lookup", toolArgs: map[string]any{"query": "HyperPreset"}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "hyperpreset", "order": 1, "title": "Krea2 HyperPreset Architecture", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Verified HyperPreset concept and published portal."}},
		{content: "Done with verified concepts."},
	}
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			if strings.Contains(req.Messages[0].Content, "ANTI-PRECONCEPTION RULE") &&
				strings.Contains(req.Messages[1].Content, "VERIFIED CONCEPT STORE (1):") &&
				strings.Contains(req.Messages[1].Content, "HyperPreset") {
				sawAuditConceptStore = true
			}
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"grounded in concepts and fetched sources"}`}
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
	srv.chatSessions.AppendUser(sess.ID, "Investigate Krea2 HyperPreset", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got == nil || got.Status != chatSessionIdle {
		t.Fatalf("unexpected session status: %+v", got)
	}
	if !sawAuditConceptStore {
		t.Fatalf("expected Auditor request to include ANTI-PRECONCEPTION RULE and VERIFIED CONCEPT STORE")
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.ResearchProgress == nil || asst.ResearchProgress.ConceptsCount != 1 {
		t.Fatalf("expected ResearchProgress.ConceptsCount=1, got %+v", asst.ResearchProgress)
	}
	rState := loadResearchState(filepath.Join("artifacts", asst.ArtifactTS))
	if len(rState.Concepts) != 1 || rState.Concepts[0].Term != "HyperPreset" {
		t.Fatalf("expected persisted HyperPreset concept, got %+v", rState.Concepts)
	}
}

func TestExportResearchConceptsToRAG(t *testing.T) {
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	// Seed an artifact workspace with 2 verified concepts.
	ts := "chat-model/2026-12-11_00-00-00"
	artDir := filepath.Join("artifacts", ts)
	state := &researchState{
		PortalTitle: "Flux Research",
		Goals:       []researchGoal{{ID: 1, Status: "completed"}},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.com/flux", Title: "Flux Primary Docs", Domain: "example.com", Fetched: true},
		},
		Concepts: []researchConcept{
			{
				ID:           "flux-2",
				Term:         "Flux.2",
				Aliases:      []string{"Flux 2"},
				Category:     "Architecture",
				Definition:   "Flow-matching generator using T5-XXL prose prompts.",
				Facts:        []string{"Ignores (weight:1.2) parentheses."},
				Distinctions: []string{"Not SDXL CLIP weighting."},
				SourceIDs:    []int{1},
			},
			{
				ID:         "guidance-scale",
				Term:       "Distilled Guidance",
				Definition: "Embedded guidance scalar replacing negative prompts.",
				SourceIDs:  []int{1},
			},
		},
	}
	if err := saveResearchState(artDir, state); err != nil {
		t.Fatalf("saveResearchState failed: %v", err)
	}

	// Empty concepts workspace.
	emptyTS := "chat-model/2026-12-11_00-00-01"
	if err := saveResearchState(filepath.Join("artifacts", emptyTS), &researchState{PortalTitle: "Empty"}); err != nil {
		t.Fatalf("save empty state failed: %v", err)
	}

	doExport := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/artifacts/export-rag", bytes.NewReader(raw))
		rr := httptest.NewRecorder()
		srv.handleExportResearchRAG(rr, req)
		return rr
	}

	// 1. Path traversal rejected with 400.
	if rr := doExport(map[string]any{"artifact_ts": "../etc"}); rr.Code != http.StatusBadRequest {
		t.Fatalf("traversal status = %d, want 400 (%s)", rr.Code, rr.Body.String())
	}

	// 2. Empty concepts rejected with 400.
	if rr := doExport(map[string]any{"artifact_ts": emptyTS}); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "no verified concepts") {
		t.Fatalf("empty concepts status=%d body=%s", rr.Code, rr.Body.String())
	}

	// 3. Missing default embedding model rejected with 400.
	if rr := doExport(map[string]any{"artifact_ts": ts}); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "no embedding model configured") {
		t.Fatalf("missing embedding model status=%d body=%s", rr.Code, rr.Body.String())
	}

	// 4. Configure default embedding model and export end-to-end.
	srv.cfgMu.Lock()
	srv.cfg.RAG.DefaultEmbedding = "embed-model:latest"
	srv.cfgMu.Unlock()

	rr := doExport(map[string]any{"artifact_ts": ts})
	if rr.Code != http.StatusCreated {
		t.Fatalf("export status = %d, want 201 (%s)", rr.Code, rr.Body.String())
	}
	var resp struct {
		Filename       string `json:"filename"`
		Name           string `json:"name"`
		Entries        int    `json:"entries"`
		EmbeddingModel string `json:"embedding_model"`
		Dimensions     int    `json:"dimensions"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if resp.Entries != 2 || resp.EmbeddingModel != "embed-model:latest" || resp.Dimensions != 2 || resp.Filename == "" {
		t.Fatalf("unexpected export response: %+v", resp)
	}

	// 5. Verify exported .db file is valid and searchable via internal/rag.
	ragDir, _ := srv.ragConfigSnapshot()
	if _, statErr := os.Stat(filepath.Join(ragDir, resp.Filename)); statErr != nil {
		t.Fatalf("exported .db missing: %v", statErr)
	}
	detail, err := rag.Get(ragDir, resp.Filename)
	if err != nil {
		t.Fatalf("rag.Get failed: %v", err)
	}
	if len(detail.Entries) != 2 || detail.Entries[0].Term != "Flux.2" {
		t.Fatalf("unexpected exported entries: %+v", detail.Entries)
	}
	matches, err := rag.Search(context.Background(), ragDir, resp.Filename, detail.Meta, []float64{1, 0}, 2, 0.5)
	if err != nil || len(matches) != 2 {
		t.Fatalf("rag.Search failed: err=%v matches=%+v", err, matches)
	}
}

func TestDeepResearchAutoRecoveryEscalatesAndBreaksReadLoop(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	const fetchURL = "http://93.184.216.34/stall-loop-spec"
	pageText := "Primary spec: AlphaMode uses deterministic routing without weights."
	stubbedWebTransport(t, fake.srv.URL, fetchURL, &pageText)

	var mu sync.Mutex
	roundIdx := 0
	var stage1HadNoReadEncouragement bool
	var stage2CleanCheckpoint bool
	var stage2HadDiag bool
	var stage2Temp float64
	var stage3FilteredTools bool
	var postBreakRestoredTools bool

	toolNamesInReq := func(req ollama.ChatRequest) map[string]bool {
		out := make(map[string]bool)
		if tools, ok := req.Tools.([]any); ok {
			for _, td := range tools {
				if n := toolDefName(td); n != "" {
					out[n] = true
				}
			}
		}
		return out
	}

	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"recovered and complete"}`}
		}
		mu.Lock()
		r := roundIdx
		roundIdx++
		mu.Unlock()

		names := toolNamesInReq(req)
		cpMsg := ""
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "WORKING MEMORY CHECKPOINT — reason=stall_recovery") {
				cpMsg = m.Content
			}
		}

		// Round 0: plan
		if r == 0 {
			return ragAgentChatStep{toolName: "research_plan", toolArgs: map[string]any{
				"portal_title": "Auto-Recovery Study",
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch spec", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish findings", "kind": "write", "status": "in_progress"},
				},
			}}
		}
		// Round 1: fetch primary page (progress -> roundsSinceProgress=0)
		if r == 1 {
			return ragAgentChatStep{toolName: "web_fetch", toolArgs: map[string]any{"url": fetchURL}}
		}
		// Rounds 2..6 (5 read-only rounds): trigger Stage 1 stall_recovery after round 6
		if r >= 2 && r <= 6 {
			return ragAgentChatStep{toolName: "research_read_source", toolArgs: map[string]any{"id": 1, "query": "AlphaMode"}}
		}
		// Round 7: Stage 1 recovery active. Keep looping 5 more read rounds to trigger Stage 2.
		if r == 7 {
			if cpMsg != "" && !strings.Contains(cpMsg, "call 'research_read_source'") && strings.Contains(cpMsg, "DO NOT repeat read-only lookups") {
				stage1HadNoReadEncouragement = true
			}
			return ragAgentChatStep{toolName: "research_read_source", toolArgs: map[string]any{"id": 1, "query": "routing"}}
		}
		if r >= 8 && r <= 11 {
			return ragAgentChatStep{toolName: "research_read_source", toolArgs: map[string]any{"id": 1, "query": "routing"}}
		}
		// Round 12: Stage 2 recovery active -> full 3-msg clean reset + diagnostics + temp >= 0.35.
		if r == 12 {
			if len(req.Messages) == 3 && cpMsg != "" {
				stage2CleanCheckpoint = true
			}
			if strings.Contains(cpMsg, "Loop detected across 10 rounds without progress") && strings.Contains(cpMsg, "research_read_source") {
				stage2HadDiag = true
			}
			stage2Temp = numFromAny(req.Options["temperature"])
			// Keep looping 5 more rounds to trigger Stage 3 (tool filtering).
			return ragAgentChatStep{toolName: "research_lookup", toolArgs: map[string]any{"query": "AlphaMode"}}
		}
		if r >= 13 && r <= 16 {
			return ragAgentChatStep{toolName: "research_lookup", toolArgs: map[string]any{"query": "AlphaMode"}}
		}
		// Round 17: Stage 3 recovery active -> read/web tools temporarily suppressed!
		if r == 17 {
			if !names["research_read_source"] && !names["web_search"] && !names["web_fetch"] && !names["research_lookup"] &&
				names["research_publish_article"] && names["research_save_concept"] && names["research_plan"] {
				stage3FilteredTools = true
			}
			// Now break out by saving a verified concept (progress -> resets stall state & restores tools).
			return ragAgentChatStep{toolName: "research_save_concept", toolArgs: map[string]any{
				"term":       "AlphaMode",
				"definition": "Deterministic routing mode verified in primary spec.",
				"source_ids": []int{1},
			}}
		}
		// Round 18: verify full tools restored after progress, then publish article & mark step done.
		if r == 18 {
			if names["research_read_source"] && names["web_search"] && names["research_publish_article"] {
				postBreakRestoredTools = true
			}
			return ragAgentChatStep{toolName: "research_plan", toolArgs: map[string]any{
				"steps": []map[string]any{
					{"id": "s1", "title": "Fetch spec", "kind": "research", "status": "done"},
					{"id": "s2", "title": "Publish findings", "kind": "write", "status": "done"},
				},
			}}
		}
		if r == 19 {
			return ragAgentChatStep{toolName: "research_publish_article", toolArgs: map[string]any{
				"slug": "alphamode", "order": 1, "title": "AlphaMode Guide", "markdown": testSubstantiveMarkdown(230, "[1]"),
			}}
		}
		if r == 20 {
			return ragAgentChatStep{toolName: "finish_research", toolArgs: map[string]any{"summary": "Auto-recovered from stall loop cleanly."}}
		}
		return ragAgentChatStep{content: "Completed after auto-recovery."}
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
		Temperature:  0.1,
	})
	srv.chatSessions.AppendUser(sess.ID, "Investigate AlphaMode thoroughly", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	if got == nil || got.Status != chatSessionIdle {
		t.Fatalf("expected idle session, got %+v", got)
	}
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("unexpected assistant error after auto-recovery: %q", asst.Error)
	}
	if !stage1HadNoReadEncouragement {
		t.Fatal("Stage 1 stall_recovery directive did not forbid read-only loops cleanly")
	}
	if !stage2CleanCheckpoint || !stage2HadDiag || stage2Temp < 0.35 {
		t.Fatalf("Stage 2 checks failed: clean=%t diag=%t temp=%.2f", stage2CleanCheckpoint, stage2HadDiag, stage2Temp)
	}
	if !stage3FilteredTools {
		t.Fatal("Stage 3 did not temporarily filter out read/web tools while keeping state-advancing tools")
	}
	if !postBreakRestoredTools {
		t.Fatal("tools were not restored on the round after breaking out of stall")
	}
}

func TestDeepResearchSaveConceptResetsWebOnlyPacingCounter(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())

	pageText := "Verified primary content."
	stubbedWebTransport(t, fake.srv.URL, "http://93.184.216.34/", &pageText)

	steps := []ragAgentChatStep{
		{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "s1", "title": "Scout & save concepts", "kind": "research", "status": "done"},
				{"id": "s2", "title": "Write portal", "kind": "write", "status": "done"},
			},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p1"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p2"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p3"}},
		// Saving a concept MUST reset consecutiveWebOnlyRounds so subsequent fetches do not trigger [RESEARCH PACING].
		{toolName: "research_save_concept", toolArgs: map[string]any{
			"term": "Concept A", "definition": "Verified from sources 1-3.", "source_ids": []int{1, 2, 3},
		}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p4"}},
		{toolName: "web_fetch", toolArgs: map[string]any{"url": "http://93.184.216.34/p5"}},
		{toolName: "research_publish_article", toolArgs: map[string]any{
			"slug": "pacing-ok", "order": 1, "title": "Pacing OK", "markdown": testSubstantiveMarkdown(230, "[1]"),
		}},
		{toolName: "finish_research", toolArgs: map[string]any{"summary": "Completed without false pacing warning."}},
		{content: "Done."},
	}

	idx := 0
	var sawPacing bool
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "[RESEARCH PACING]") {
				sawPacing = true
			}
		}
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		if idx >= len(steps) {
			return ragAgentChatStep{content: "done"}
		}
		st := steps[idx]
		idx++
		return st
	}
	fake.mu.Unlock()

	sess := srv.chatSessions.Create("chat-model:latest", SessionSettings{
		WebTools:     true,
		Artifacts:    true,
		DeepResearch: true,
	})
	srv.chatSessions.AppendUser(sess.ID, "Interleaved web_fetch and research_save_concept", nil)
	srv.runSessionTurn(context.Background(), sess.ID)

	got := srv.chatSessions.Get(sess.ID)
	asst := got.Messages[len(got.Messages)-1]
	if asst.Error != "" {
		t.Fatalf("unexpected error: %q", asst.Error)
	}
	if sawPacing {
		t.Fatal("did not expect [RESEARCH PACING] after research_save_concept reset web-only counter")
	}
}

func TestDeepResearchStallDoesNotSuppressWebWhenNoPrimaryEvidence(t *testing.T) {
	if !isPureReadOrWebStall(map[string]int{"research_read_source": 4, "web_search": 2}) {
		t.Fatal("expected pure read/web counts to be classified as pure read/web stall")
	}
	if isPureReadOrWebStall(map[string]int{"research_publish_article": 2, "research_read_source": 2}) {
		t.Fatal("did not expect mixed publish+read counts to be classified as pure read/web stall")
	}
	if isPureReadOrWebStall(map[string]int{}) {
		t.Fatal("expected empty counts to return false")
	}

	tools := append(deepResearchToolDefinitions(), webToolDefinitions()...)
	filtered := filterStallLoopTools(tools)
	filteredNames := make(map[string]bool)
	for _, d := range filtered {
		if n := toolDefName(d); n != "" {
			filteredNames[n] = true
		}
	}
	for _, banned := range []string{"web_search", "web_fetch", "research_read_source", "research_lookup", "research_get_article", "research_status"} {
		if filteredNames[banned] {
			t.Fatalf("expected filterStallLoopTools to remove %q", banned)
		}
	}
	for _, kept := range []string{"research_plan", "research_save_concept", "research_publish_article", "research_append_section", "research_edit_section", "finish_research"} {
		if !filteredNames[kept] {
			t.Fatalf("expected filterStallLoopTools to keep %q", kept)
		}
	}

	// Verify state with 0 fetched sources and 0 experiments does NOT qualify for read/web suppression.
	state := &researchState{Sources: []researchSource{{ID: 1, Fetched: false}}}
	goal := &researchGoal{ID: 1, Steps: []researchStep{{ID: "s1", Title: "Scout spec", Status: "pending"}}}
	hasPrimary := totalFetchedSources(state) > 0 || len(goal.Experiments) > 0
	if hasPrimary {
		t.Fatal("expected hasPrimary=false with only snippet sources and no experiments")
	}
	diag := summarizeStallLoopDiagnostics(map[string]int{"research_read_source": 5}, 10, goal, state, deepResearchProfileFor("standard"))
	if !strings.Contains(diag, "research_read_source (5x)") || !strings.Contains(diag, "Scout spec") {
		t.Fatalf("unexpected diagnostic text: %q", diag)
	}
}

func TestLiveDirectiveStepsPrioritizedProtectedAndRescuedOnResume(t *testing.T) {
	t.Skip("legacy Deep Research engine is no longer the session runner; Deep Research now runs as a preset of the artifact agent loop")
	goal := &researchGoal{
		ID:     1,
		Status: "active",
		Prompt: "Initial research topic",
		Steps: []researchStep{
			{ID: "s1", Title: "Done earlier", Kind: "research", Status: "done"},
			{ID: "s2", Title: "Older in-progress task", Kind: "research", Status: "in_progress"},
			{ID: "s3", Title: "Older pending task", Kind: "write", Status: "pending"},
		},
		Directives: []researchDirective{
			{ID: "d1", Text: "Add section about memory bandwidth bottlenecks", Source: "live"},
			{ID: "d2", Text: "Include quantization latency comparison table", Source: "live"},
		},
	}

	// 1. ensureUserDirectiveSteps inserts before regular open steps and is idempotent.
	added1 := ensureUserDirectiveSteps(goal, true)
	if len(added1) != 2 || added1[0] != "user-d1" || added1[1] != "user-d2" {
		t.Fatalf("expected [user-d1, user-d2], got %v", added1)
	}
	if added2 := ensureUserDirectiveSteps(goal, true); len(added2) != 0 {
		t.Fatalf("expected second call to be idempotent, got %v", added2)
	}
	// s1 (done) -> user-d1 (in_progress) -> user-d2 (pending) -> s2 (paused to pending) -> s3 (pending)
	if len(goal.Steps) != 5 || goal.Steps[0].ID != "s1" || goal.Steps[1].ID != "user-d1" || goal.Steps[2].ID != "user-d2" || goal.Steps[3].ID != "s2" {
		t.Fatalf("unexpected step insertion order: %+v", goal.Steps)
	}
	if goal.Steps[1].Status != "in_progress" || goal.Steps[2].Status != "pending" || goal.Steps[3].Status != "pending" {
		t.Fatalf("expected user-d1=in_progress, user-d2=pending, s2=pending; got %+v", goal.Steps)
	}

	// 2. firstOpenResearchStep prioritizes active user-d1 even when regular steps remain.
	next := firstOpenResearchStep(goal)
	if next == nil || next.ID != "user-d1" {
		t.Fatalf("expected user-d1 prioritized, got %+v", next)
	}

	// 3. validateDeepResearchGate rejects finish_research while user-* steps remain pending.
	gateState := &researchState{
		PortalTitle: "Live Directive Gate",
		Goals:       []researchGoal{*goal},
		Sources:     []researchSource{{ID: 1, URL: "https://example.com", Title: "Src", Domain: "example.com", Fetched: true}},
		Articles: []researchArticle{
			{Slug: "overview", GoalID: 1, Order: 1, Title: "Overview", Markdown: testSubstantiveMarkdown(230, "[1]"), Citations: []int{1}},
		},
	}
	if gateErr := validateDeepResearchGate(gateState, goal, deepResearchProfileFor("standard")); !strings.Contains(gateErr, "user-d1") {
		t.Fatalf("expected gate to block unfinished user-d1, got: %s", gateErr)
	}

	// 4. Checkpoint splits ACTIVE USER REQUEST TO COMPLETE NOW (user-d1) vs QUEUED (user-d2).
	cp := buildDeepResearchCheckpointMessages("sys", "goal", t.TempDir(), gateState, goal, deepResearchProfileFor("standard"), 4, "context_refresh", "")
	if len(cp) < 3 || !strings.Contains(cp[2].Content, "ACTIVE USER REQUEST TO COMPLETE NOW (1 OF 2") ||
		!strings.Contains(cp[2].Content, "QUEUED USER REQUESTS AFTER THIS ONE") ||
		!strings.Contains(cp[2].Content, "NEXT STEP TO EXECUTE NOW: [in_progress] User instruction: Add section about memory bandwidth bottlenecks (id=user-d1") {
		t.Fatalf("unexpected checkpoint content:\n%s", cp[2].Content)
	}

	// 5. research_plan(replace: true) preserves unfinished user-d1/user-d2 if omitted, and closing user-d1 promotes user-d2.
	srv := &Server{}
	dir := t.TempDir()
	loaded := false
	replaceArgs, _ := json.Marshal(map[string]any{
		"replace": true,
		"steps": []map[string]any{
			{"id": "s_new", "title": "Replacement regular step", "kind": "write", "status": "in_progress"},
		},
	})
	if _, _, _, _, err := srv.runDeepResearchTool(context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", gateState, goal, deepResearchProfileFor("standard"), &loaded, "research_plan", replaceArgs, nil); err != nil {
		t.Fatalf("research_plan replace err: %v", err)
	}
	var keptD1, keptD2 bool
	for _, st := range goal.Steps {
		if st.ID == "user-d1" {
			keptD1 = true
		}
		if st.ID == "user-d2" {
			keptD2 = true
		}
	}
	if !keptD1 || !keptD2 {
		t.Fatalf("expected research_plan(replace=true) to protect unfinished user-d1/user-d2, got %+v", goal.Steps)
	}

	closeOneArgs, _ := json.Marshal(map[string]any{
		"steps": []map[string]any{
			{"id": "user-d1", "title": "Applied bandwidth section", "status": "done"},
		},
	})
	if _, _, _, _, err := srv.runDeepResearchTool(context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", gateState, goal, deepResearchProfileFor("standard"), &loaded, "research_plan", closeOneArgs, nil); err != nil {
		t.Fatalf("research_plan close user-d1 err: %v", err)
	}
	nextAfterOne := firstOpenResearchStep(goal)
	if nextAfterOne == nil || nextAfterOne.ID != "user-d2" || nextAfterOne.Status != "in_progress" {
		t.Fatalf("expected user-d2 promoted to in_progress after closing user-d1, got %+v", nextAfterOne)
	}

	closeTwoArgs, _ := json.Marshal(map[string]any{
		"steps": []map[string]any{
			{"id": "user-d2", "title": "Applied latency table", "status": "done"},
		},
	})
	if _, _, _, _, err := srv.runDeepResearchTool(context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", gateState, goal, deepResearchProfileFor("standard"), &loaded, "research_plan", closeTwoArgs, nil); err != nil {
		t.Fatalf("research_plan close user-d2 err: %v", err)
	}
	nextAfterClose := firstOpenResearchStep(goal)
	if nextAfterClose == nil || nextAfterClose.ID != "s_new" {
		t.Fatalf("expected regular step s_new after closing all user directives, got %+v", nextAfterClose)
	}

	// 6. Resuming a goal that already had saved directives rescues them as user-* steps automatically.
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv2 := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())
	artDir := filepath.Join("artifacts", "rescue-existing-directives")
	seed := &researchState{
		PortalTitle: "Rescued Directives",
		Goals: []researchGoal{{
			ID:     1,
			Depth:  "standard",
			Prompt: "Base goal",
			Status: "active",
			Directives: []researchDirective{
				{ID: "d1", Text: "Fix accuracy bug in section 2", Source: "live"},
			},
			Steps: []researchStep{
				{ID: "s1", Title: "Old pending task", Kind: "research", Status: "pending"},
			},
		}},
		Articles: []researchArticle{{
			Slug: "ch1", GoalID: 1, Order: 1, Title: "Ch1", Markdown: testSubstantiveMarkdown(230, "[1]"), Citations: []int{1},
		}},
		Sources: []researchSource{{ID: 1, URL: "https://example.org", Title: "Src", Domain: "example.org", Fetched: true}},
	}
	if err := saveResearchState(artDir, seed); err != nil {
		t.Fatal(err)
	}
	var sawRescuedInResumeCheckpoint bool
	fake.mu.Lock()
	fake.stepFn = func(req ollama.ChatRequest) ragAgentChatStep {
		if isAuditorRequest(req) {
			return ragAgentChatStep{content: `{"complete":true,"coverage_pct":100,"missing":[],"verdict":"ok"}`}
		}
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "ACTIVE USER REQUEST TO COMPLETE NOW") && strings.Contains(m.Content, "user-d1") {
				sawRescuedInResumeCheckpoint = true
			}
		}
		if req.Messages[len(req.Messages)-1].Role == "tool" && req.Messages[len(req.Messages)-1].ToolName == "research_plan" {
			return ragAgentChatStep{toolName: "finish_research", toolArgs: map[string]any{"summary": "Rescued and applied."}}
		}
		if req.Messages[len(req.Messages)-1].Role == "tool" && req.Messages[len(req.Messages)-1].ToolName == "finish_research" {
			return ragAgentChatStep{content: "Done."}
		}
		return ragAgentChatStep{toolName: "research_plan", toolArgs: map[string]any{
			"steps": []map[string]any{
				{"id": "user-d1", "title": "Fix accuracy bug in section 2", "status": "done"},
				{"id": "s1", "title": "Old pending task", "status": "done"},
			},
		}}
	}
	fake.mu.Unlock()

	sess := srv2.chatSessions.Create("chat-model:latest", SessionSettings{WebTools: true, Artifacts: true, DeepResearch: true})
	srv2.chatSessions.mu.Lock()
	srv2.chatSessions.sessions[sess.ID].Messages = []SessionMessage{
		{Role: "user", Content: "Base goal"},
		{Role: "assistant", Content: "Paused", ArtifactTS: "rescue-existing-directives", ArtifactURL: "/api/artifacts/rescue-existing-directives/"},
		{Role: "user", Content: "continua"},
	}
	srv2.chatSessions.mu.Unlock()
	srv2.runSessionTurn(context.Background(), sess.ID)

	if !sawRescuedInResumeCheckpoint {
		t.Fatal("expected resume checkpoint to automatically promote saved directive d1 into priority step user-d1")
	}
}

func TestDeepResearchAntiRedundancyDeleteAndSequentialDirectiveReminders(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	loaded := true
	profile := deepResearchProfileFor("standard")
	state := &researchState{
		PortalTitle: "Dedup Portal",
		Goals: []researchGoal{{
			ID:     1,
			Status: "active",
			Prompt: "Initial topic",
			Steps: []researchStep{
				{ID: "user-d1", Title: "User instruction: Merge duplicate chapter", Kind: "write", Status: "in_progress"},
				{ID: "user-d2", Title: "User instruction: Add caveat to architecture", Kind: "write", Status: "pending"},
			},
		}},
		Sources: []researchSource{
			{ID: 1, URL: "https://example.org/1", Title: "Src 1", Domain: "example.org", Fetched: true},
			{ID: 2, URL: "https://example.org/2", Title: "Src 2", Domain: "example.org", Fetched: true},
		},
		Articles: []researchArticle{
			{Slug: "architecture", GoalID: 1, Order: 1, Title: "Architecture", Markdown: "## Overview\n\nCore content [1].", Citations: []int{1}},
			{Slug: "duplicate-arch", GoalID: 1, Order: 2, Title: "Duplicate Architecture", Markdown: "## Repeat\n\nRepeated content [2].", Citations: []int{2}},
		},
	}
	goal := &state.Goals[0]
	mustArgs := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}

	// 1. research_edit_section returns sequential directive check-off reminder.
	editOut, _, editProg, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", state, goal, profile, &loaded,
		"research_edit_section",
		mustArgs(map[string]any{"slug": "architecture", "heading": "Overview", "markdown": "Consolidated non-redundant overview [1, 2]."}),
		nil,
	)
	if err != nil || !editProg {
		t.Fatalf("research_edit_section failed: prog=%t err=%v", editProg, err)
	}
	if !strings.Contains(editOut, "[ACTIVE USER REQUEST — CHECK OFF ONE BY ONE]") || !strings.Contains(editOut, `id="user-d1"`) {
		t.Fatalf("expected active user request check-off reminder, got:\n%s", editOut)
	}

	// 2. activeUserDirectiveReminder("web") warns to reuse existing fetched sources instead of redundant searches.
	if webNote := activeUserDirectiveReminder(goal, state, "web"); !strings.Contains(webNote, "[USER REQUEST FOCUS — AVOID EXTRA RESEARCH]") {
		t.Fatalf("expected avoid-extra-research note when >=2 fetched sources exist, got: %q", webNote)
	}

	// 3. research_delete_article deletes redundant duplicate, reorders remaining, and updates index.html.
	delOut, _, delProg, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", state, goal, profile, &loaded,
		"research_delete_article",
		mustArgs(map[string]any{"slug": "duplicate-arch", "reason": "Merged duplicate into architecture"}),
		nil,
	)
	if err != nil || !delProg || len(state.Articles) != 1 || state.Articles[0].Slug != "architecture" || state.Articles[0].Order != 1 {
		t.Fatalf("research_delete_article failed: out=%q prog=%t err=%v articles=%+v", delOut, delProg, err, state.Articles)
	}
	if !strings.Contains(delOut, "[ACTIVE USER REQUEST — CHECK OFF ONE BY ONE]") {
		t.Fatalf("expected check-off reminder on research_delete_article, got: %q", delOut)
	}

	// 4. Refuses deleting the last remaining article.
	lastOut, _, lastProg, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", state, goal, profile, &loaded,
		"research_delete_article",
		mustArgs(map[string]any{"slug": "architecture", "reason": "Delete last"}),
		nil,
	)
	if err != nil || lastProg || !strings.Contains(lastOut, "cannot delete the only remaining article") {
		t.Fatalf("expected refusal when deleting last article: out=%q prog=%t err=%v", lastOut, lastProg, err)
	}

	// 5. Even during Goal #1, system prompt shows EXISTING RESEARCH PORTAL CONTEXT + anti-redundancy + delete tool.
	sys := buildDeepResearchSystemPrompt(dir, state, goal, profile, false)
	for _, want := range []string{
		"EXISTING RESEARCH PORTAL CONTEXT:",
		"ANTI-REDUNDANCY & EDITORIAL UPGRADE RULE",
		"ORDERED USER DIRECTIVES RULE",
		"research_delete_article",
		`slug="architecture"`,
	} {
		if !strings.Contains(sys, want) {
			t.Fatalf("system prompt missing %q", want)
		}
	}
}

func TestDeepResearchUserInstructionsAreScopeGuidanceNotContent(t *testing.T) {
	state := &researchState{PortalTitle: "News", Articles: []researchArticle{{Slug: "news", Title: "News", Order: 1}}}
	goal := &researchGoal{
		ID:     1,
		Prompt: "Monthly AI news review",
		Brief: &researchGoalBrief{
			Version:      2,
			Objective:    "Verify December AI news from primary sources.",
			FocusAreas:   []string{"Anthropic impersonation domains"},
			Constraints:  []string{"Spanish"},
			OutOfScope:   []string{"November rumors"},
			RevisionNote: "Added December coverage",
		},
		Directives: []researchDirective{
			{ID: "d1", Text: "Continua, revisa bien diciembre, el escandalo de anthropic (#declaude), el muse glimmer", Source: "resume"},
		},
		Steps: []researchStep{
			{ID: "user-d1", Title: "User instruction: check December", Kind: "write", Status: "in_progress"},
		},
		Status: "active",
	}
	profile := deepResearchProfileFor("standard")

	fullSys := buildDeepResearchSystemPrompt(t.TempDir(), state, goal, profile, false)
	if !strings.Contains(fullSys, "EDITORIAL NEUTRALITY — USER INSTRUCTIONS ARE SCOPE, NOT CONTENT OR EVIDENCE") ||
		!strings.Contains(fullSys, `never to wrap topic names or the user's wording`) {
		t.Fatalf("full system prompt missing editorial neutrality rule")
	}
	compactSys := buildCompactDeepResearchSystemPrompt(state, goal, profile)
	if !strings.Contains(compactSys, "USER INSTRUCTIONS ARE SCOPE, NOT CONTENT") {
		t.Fatalf("compact system prompt missing editorial neutrality rule")
	}
	spec := formatResearchGoalSpecification(goal, true)
	for _, want := range []string{
		"LATEST USER INSTRUCTIONS (SCOPE GUIDANCE ONLY — NOT CONTENT OR EVIDENCE",
		"Never quote them in articles, titles, or summaries",
		"target del usuario",
	} {
		if !strings.Contains(spec, want) {
			t.Fatalf("goal spec missing %q:\n%s", want, spec)
		}
	}
	if strings.Contains(spec, "LATEST USER DIRECTIVES (VERBATIM") {
		t.Fatalf("goal spec must not label directives VERBATIM:\n%s", spec)
	}
	fallbackGoal := *goal
	fallbackGoal.Brief = nil
	fallbackSpec := formatResearchGoalSpecification(&fallbackGoal, false)
	if !strings.Contains(fallbackSpec, "SCOPE GUIDANCE ONLY — NOT CONTENT OR EVIDENCE") ||
		!strings.Contains(fallbackSpec, "Never quote them in articles, titles, or summaries") {
		t.Fatalf("fallback goal spec missing scope-guidance hygiene note:\n%s", fallbackSpec)
	}
	steer := buildLiveSteeringUserMessage(goal.Directives[0].Text, goal, state, []string{"user-d1"})
	if !strings.Contains(steer, "scope direction only, NOT content or evidence") {
		t.Fatalf("live steering message missing scope-guidance rule")
	}
	msgs := buildDeepResearchCheckpointMessages(fullSys, "goal", t.TempDir(), state, goal, profile, 1, "resume", "")
	if len(msgs) < 3 || !strings.Contains(msgs[2].Content, "EDITORIAL RULE: The user instruction above is scope guidance only") {
		t.Fatalf("checkpoint message missing editorial user-instruction rule")
	}
}
