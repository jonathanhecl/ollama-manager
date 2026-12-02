package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gense/ollama-manager/internal/ollama"
)

const (
	deepResearchRecentFullMsgs = 8
	deepResearchStateRelPath   = ".research/state.json"
)

type deepResearchProfile struct {
	Level                string
	MaxRounds            int
	MaxPrematureStops    int
	MaxAuditRejections   int
	MinSteps             int
	MinArticles          int
	MinEvidence          int
	RequireFetchedOrExec bool
}

func normalizeDeepResearchDepth(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deep":
		return "deep"
	case "exhaustive":
		return "exhaustive"
	default:
		return "standard"
	}
}

func deepResearchProfileFor(raw string) deepResearchProfile {
	switch normalizeDeepResearchDepth(raw) {
	case "deep":
		return deepResearchProfile{
			Level:                "deep",
			MaxRounds:            180,
			MaxPrematureStops:    6,
			MaxAuditRejections:   3,
			MinSteps:             4,
			MinArticles:          3,
			MinEvidence:          3,
			RequireFetchedOrExec: true,
		}
	case "exhaustive":
		return deepResearchProfile{
			Level:                "exhaustive",
			MaxRounds:            320,
			MaxPrematureStops:    8,
			MaxAuditRejections:   5,
			MinSteps:             6,
			MinArticles:          5,
			MinEvidence:          6,
			RequireFetchedOrExec: true,
		}
	default:
		return deepResearchProfile{
			Level:                "standard",
			MaxRounds:            100,
			MaxPrematureStops:    4,
			MaxAuditRejections:   2,
			MinSteps:             1,
			MinArticles:          1,
			MinEvidence:          1,
			RequireFetchedOrExec: false,
		}
	}
}

type researchState struct {
	PortalTitle    string            `json:"portal_title"`
	PortalSubtitle string            `json:"portal_subtitle,omitempty"`
	Goals          []researchGoal    `json:"goals"`
	Articles       []researchArticle `json:"articles"`
	Sources        []researchSource  `json:"sources"`
	UpdatedAt      string            `json:"updated_at"`
}

type researchGoal struct {
	ID               int            `json:"id"`
	Depth            string         `json:"depth,omitempty"`
	Prompt           string         `json:"prompt"`
	Status           string         `json:"status"`
	Steps            []researchStep `json:"steps"`
	FetchedSourceIDs []int          `json:"fetched_source_ids,omitempty"`
	Experiments      []string       `json:"experiments,omitempty"`
	Summary          string         `json:"summary,omitempty"`
	AuditPasses      int            `json:"audit_passes,omitempty"`
	AuditNote        string         `json:"audit_note,omitempty"`
	CreatedAt        string         `json:"created_at"`
	CompletedAt      string         `json:"completed_at,omitempty"`
}

type researchStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Kind   string `json:"kind,omitempty"`
	Status string `json:"status"`
	Notes  string `json:"notes,omitempty"`
}

type researchArticle struct {
	Slug       string              `json:"slug"`
	GoalID     int                 `json:"goal_id"`
	Order      int                 `json:"order"`
	Category   string              `json:"category,omitempty"`
	Title      string              `json:"title"`
	Summary    string              `json:"summary,omitempty"`
	Markdown   string              `json:"markdown"`
	Citations  []int               `json:"citations,omitempty"`
	Benchmarks []researchBenchmark `json:"benchmarks,omitempty"`
	UpdatedAt  string              `json:"updated_at"`
}

type researchBenchmark struct {
	Title  string                   `json:"title"`
	Metric string                   `json:"metric"`
	Unit   string                   `json:"unit,omitempty"`
	Better string                   `json:"better,omitempty"`
	Series []researchBenchmarkPoint `json:"series"`
}

type researchBenchmarkPoint struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
	Notes string  `json:"notes,omitempty"`
}

type researchSource struct {
	ID         int    `json:"id"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	Domain     string `json:"domain"`
	Kind       string `json:"kind"`
	Fetched    bool   `json:"fetched,omitempty"`
	Snippet    string `json:"snippet,omitempty"`
	AccessedAt string `json:"accessed_at"`
}

type researchAuditVerdict struct {
	Complete    bool     `json:"complete"`
	CoveragePct int      `json:"coverage_pct"`
	Missing     []string `json:"missing"`
	Verdict     string   `json:"verdict"`
}

var (
	reInlineCitationGroup = regexp.MustCompile(`\[(\d+(?:\s*,\s*\d+)*)\]`)
	reListItemPrefix      = regexp.MustCompile(`^(?:\d+\.\s*|•\s*)`)
	reSlugUnsafe          = regexp.MustCompile(`[^a-z0-9-]+`)
	reThinkTagBlock       = regexp.MustCompile(`(?is)<think>.*?</think>`)
	reJSONFence           = regexp.MustCompile(`(?is)\x60\x60\x60(?:json)?\s*(\{.*\})\s*\x60\x60\x60`)
)

func decodeResearchProgress(payload any) *ResearchProgress {
	if payload == nil {
		return nil
	}
	if rp, ok := payload.(*ResearchProgress); ok {
		return rp
	}
	if rp, ok := payload.(ResearchProgress); ok {
		cp := rp
		return &cp
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	var out ResearchProgress
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return &out
}

func loadResearchState(artifactDir string) *researchState {
	st := &researchState{
		PortalTitle: "Deep Research Report",
		Goals:       []researchGoal{},
		Articles:    []researchArticle{},
		Sources:     []researchSource{},
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if strings.TrimSpace(artifactDir) == "" {
		return st
	}
	raw, err := os.ReadFile(filepath.Join(artifactDir, deepResearchStateRelPath))
	if err != nil {
		return st
	}
	var loaded researchState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return st
	}
	if loaded.PortalTitle == "" {
		loaded.PortalTitle = "Deep Research Report"
	}
	if loaded.Goals == nil {
		loaded.Goals = []researchGoal{}
	}
	if loaded.Articles == nil {
		loaded.Articles = []researchArticle{}
	}
	if loaded.Sources == nil {
		loaded.Sources = []researchSource{}
	}
	return &loaded
}

func saveResearchState(artifactDir string, st *researchState) error {
	if strings.TrimSpace(artifactDir) == "" || st == nil {
		return errors.New("research workspace not initialized")
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	target := filepath.Join(artifactDir, deepResearchStateRelPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func isDeepResearchTool(name string) bool {
	switch name {
	case "research_plan", "research_publish_article", "research_status", "finish_research":
		return true
	default:
		return false
	}
}

func deepResearchToolDefinitions() []any {
	return []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_plan",
				"description": "Create or update the checklist of sub-goals/steps for the active research goal, and optionally set the portal title/subtitle.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"steps"},
					"properties": map[string]any{
						"portal_title": map[string]any{
							"type":        "string",
							"description": "Overall title for the generated web portal",
						},
						"portal_subtitle": map[string]any{
							"type":        "string",
							"description": "Short subtitle describing the research scope",
						},
						"replace": map[string]any{
							"type":        "boolean",
							"description": "If true, replace existing steps of the active goal instead of upserting by id",
						},
						"steps": map[string]any{
							"type":        "array",
							"description": "Sub-goals/tasks required to fulfill 100% of the user goal",
							"items": map[string]any{
								"type":     "object",
								"required": []string{"title", "status"},
								"properties": map[string]any{
									"id":     map[string]any{"type": "string", "description": "Short stable step identifier (e.g. s1, bench-1)"},
									"title":  map[string]any{"type": "string", "description": "Actionable step title"},
									"kind":   map[string]any{"type": "string", "enum": []string{"research", "experiment", "verify", "write"}},
									"status": map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "done", "blocked"}},
									"notes":  map[string]any{"type": "string", "description": "Concise verified finding, measurement, or blocker reason"},
								},
							},
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_publish_article",
				"description": "Publish or update one ordered Markdown article (plus optional structured benchmark charts) in the self-contained web report. Automatically compiles index.html and updates live preview.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug", "title", "markdown"},
					"properties": map[string]any{
						"slug":     map[string]any{"type": "string", "description": "URL-safe identifier (e.g. executive-summary, sorting-benchmarks)"},
						"order":    map[string]any{"type": "integer", "description": "Display order starting at 1"},
						"category": map[string]any{"type": "string", "description": "Section/topic badge (e.g. Overview, Benchmarks, Architecture, Sources)"},
						"title":    map[string]any{"type": "string", "description": "Article headline"},
						"summary":  map[string]any{"type": "string", "description": "1-3 sentence executive summary shown at the top of the article"},
						"markdown": map[string]any{"type": "string", "description": "Full Markdown article body. Use [1], [2] to cite Source Ledger IDs, plus headings, tables, and fenced code blocks."},
						"citations": map[string]any{
							"type":        "array",
							"description": "Optional explicit array of Source Ledger integer IDs referenced by this article",
							"items":       map[string]any{"type": "integer"},
						},
						"benchmarks": map[string]any{
							"type":        "array",
							"description": "Optional measured benchmark series rendered as interactive comparison charts and tables",
							"items": map[string]any{
								"type":     "object",
								"required": []string{"title", "metric", "series"},
								"properties": map[string]any{
									"title":  map[string]any{"type": "string"},
									"metric": map[string]any{"type": "string"},
									"unit":   map[string]any{"type": "string"},
									"better": map[string]any{"type": "string", "enum": []string{"lower", "higher"}},
									"series": map[string]any{
										"type": "array",
										"items": map[string]any{
											"type":     "object",
											"required": []string{"label", "value"},
											"properties": map[string]any{
												"label": map[string]any{"type": "string"},
												"value": map[string]any{"type": "number"},
												"notes": map[string]any{"type": "string"},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_status",
				"description": "Inspect the current Deep Research state: active goal, step checklist, published articles across goals, executed experiments, and verified Source Ledger IDs.",
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "finish_research",
				"description": "Verify that 100% of the active research goal is complete, audited, and published to the web portal before presenting the final summary in chat.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"summary"},
					"properties": map[string]any{
						"summary": map[string]any{
							"type":        "string",
							"description": "Comprehensive summary of all verified findings, experiments, and published articles",
						},
					},
				},
			},
		},
	}
}

func deepResearchToolStartPayload(name string, args json.RawMessage) map[string]any {
	p := map[string]any{"phase": "start", "name": name}
	m := parseToolArgs(args)
	switch name {
	case "research_plan":
		if pt, _ := m["portal_title"].(string); strings.TrimSpace(pt) != "" {
			p["artifact_name"] = truncateToolPreview(pt, 80)
		}
		if steps, ok := m["steps"].([]any); ok {
			p["description"] = fmt.Sprintf("%d step(s)", len(steps))
		}
	case "research_publish_article":
		if slug, _ := m["slug"].(string); strings.TrimSpace(slug) != "" {
			p["path"] = slug
		}
		if title, _ := m["title"].(string); strings.TrimSpace(title) != "" {
			p["artifact_name"] = truncateToolPreview(title, 80)
		}
	case "finish_research":
		if sum, _ := m["summary"].(string); strings.TrimSpace(sum) != "" {
			p["description"] = truncateToolPreview(sum, 100)
		}
	}
	return p
}

func buildDeepResearchSystemPrompt(artifactDir string, state *researchState, activeGoal *researchGoal, profile deepResearchProfile, hasVision bool) string {
	var priorSummary strings.Builder
	if state != nil && len(state.Goals) > 1 {
		priorSummary.WriteString("\n\nEXISTING RESEARCH PORTAL CONTEXT (MULTI-GOAL CONTINUATION):\n")
		priorSummary.WriteString(fmt.Sprintf("- Portal Title: %s\n", state.PortalTitle))
		priorSummary.WriteString(fmt.Sprintf("- Prior Goals Completed: %d | Existing Articles: %d | Existing Verified Sources: %d\n",
			len(state.Goals)-1, len(state.Articles), len(state.Sources)))
		for _, a := range state.Articles {
			priorSummary.WriteString(fmt.Sprintf("  * [Goal #%d | order %d] %s (slug=%q)\n", a.GoalID, a.Order, a.Title, a.Slug))
		}
		priorSummary.WriteString("- Preserve existing articles and sources unless updating one intentionally; expand the portal with new ordered articles for the new goal.\n")
	}

	visionLine := ""
	if hasVision {
		visionLine = "\n- 'take_artifact_screenshot': Inspect rendered web portal visuals when a browser preview is open."
	}

	goalPrompt := ""
	goalID := 1
	if activeGoal != nil {
		goalPrompt = activeGoal.Prompt
		goalID = activeGoal.ID
	}

	depthGuide := fmt.Sprintf(`DEPTH MODE: %s (round budget: %d)
- Minimum plan sub-goals required: %d
- Minimum ordered articles to publish for this Goal: %d
- Minimum primary evidence required (full 'web_fetch' pages and/or verified 'exec' runs): %d`,
		strings.ToUpper(profile.Level), profile.MaxRounds, profile.MinSteps, profile.MinArticles, profile.MinEvidence)
	if profile.Level == "exhaustive" {
		depthGuide += "\n- EXHAUSTIVE RIGOR: Investigate counterarguments, edge cases, primary specifications, and multi-trial scalability/memory benchmarks. Do not settle for surface summaries."
	} else if profile.Level == "deep" {
		depthGuide += "\n- DEEP RIGOR: Cross-check claims across multiple independent fetched pages and split findings into dedicated, well-referenced portal articles."
	}

	return fmt.Sprintf(`You are an autonomous Deep Research Engineer & Investigator working inside an isolated workspace ('.').
Your ONLY mission is to fulfill 100%% of the user's Research Goal with verified, cross-checked evidence and publish an organized, multi-article interactive web portal.

ACTIVE RESEARCH GOAL (#%d):
%s

%s

MANDATORY RESEARCH PROTOCOL:
1. **Plan First ('research_plan')**:
   - Break the Goal into concrete, verifiable sub-goals (steps with kind: research | experiment | verify | write).
   - Update step statuses ('in_progress' -> 'done' or 'blocked') and record concise findings in 'notes' as you progress. Add new steps whenever investigation uncovers important sub-questions or edge cases.

2. **Investigate & Cross-Check (Web Research)**:
   - Use 'web_search' with varied queries to find primary documentation, papers, benchmarks, or authoritative sources.
   - Use 'web_fetch' on key URLs—do NOT rely solely on search snippets.
   - Cross-check important claims across at least 2 independent sources and explicitly highlight consensus, caveats, or contradictions.
   - Every search/fetch automatically records verified IDs in the Source Ledger ([1], [2], ...). Cite ONLY real Source Ledger IDs using [N] notation; NEVER invent URLs or citation numbers.

3. **Empirical Programming & Benchmarking (When the Goal involves code, algorithms, or performance)**:
   - Write real, reproducible test/benchmark scripts in 'scripts/' or 'benchmarks/' using 'write_file' and run them via 'exec' (CWD is already '.').
   - Verify functional correctness (matching outputs across candidate implementations) BEFORE comparing timings.
   - Run warmups and multiple iterations; measure mean/median/min/max, memory/allocations, or edge-case behavior; save raw data/scripts in the workspace.
   - Include measured results in structured 'benchmarks' arrays when calling 'research_publish_article' so the portal renders interactive comparison charts automatically.

4. **Scratchpad & Modular Web Publishing ('research_publish_article')**:
   - Keep detailed intermediate notes in 'notes/*.md' so your working memory stays clean.
   - DO NOT hand-write 'index.html' with 'write_file'—the server compiles 'index.html' automatically into a responsive, offline-ready SPA portal whenever you call 'research_publish_article'.
   - Publish multiple focused, well-ordered articles (e.g. Executive Summary, Methodology / Architecture, Deep Dive Topics, Empirical Benchmarks, Conclusions) rather than one giant wall of text.

5. **100%% Completion Gate ('finish_research')**:
   - Do NOT stop early or reply in chat without calling 'finish_research'. Any text-only turn before 'finish_research' passes will be rejected and sent back to you.
   - When you call 'finish_research', an internal strict Auditor checks your Goal coverage, evidence, citations, and published articles. If gaps remain, fix them and call 'finish_research' again.
   - Only AFTER 'finish_research' succeeds, write a crisp executive summary in chat pointing to the published portal articles and key findings.

AVAILABLE TOOLS:
- Research lifecycle: 'research_plan', 'research_publish_article', 'research_status', 'finish_research'
- Internet: 'web_search', 'web_fetch'
- Workspace: 'write_file', 'replace_in_file', 'read_file', 'list_dir', 'exec' (never use cd to host paths; all paths relative to '.')%s
%s`, goalID, goalPrompt, depthGuide, visionLine, priorSummary.String())
}

func (s *Server) runDeepResearchLoop(ctx context.Context, sink chatSink, body chatRequestBody) {
	send := sink.Send
	startedAt := time.Now()

	var artifactDir string
	var ts string
	if body.ArtifactDir != "" {
		candidate := filepath.Join("artifacts", filepath.Clean(body.ArtifactDir))
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			artifactDir = candidate
			ts = artifactRelID(artifactDir)
			log.Printf("[deep-research] reusing existing dir: %s", artifactDir)
		}
	}

	var goalPrompt string
	for i := len(body.Messages) - 1; i >= 0; i-- {
		if body.Messages[i].Role == "user" && strings.TrimSpace(body.Messages[i].Content) != "" {
			goalPrompt = strings.TrimSpace(body.Messages[i].Content)
			break
		}
	}

	if artifactDir == "" {
		digest := s.artifactModelDigest(ctx, body.Model)
		if digest == "" {
			digest = cleanModelName(body.Model)
		}
		ts = filepath.Join(digest, time.Now().Format("2006-01-02_15-04-05"))
		artifactDir = filepath.Join("artifacts", ts)
		if err := os.MkdirAll(artifactDir, 0o755); err != nil {
			send("error", map[string]any{"error": fmt.Sprintf("create research workspace: %v", err)})
			return
		}
		if goalPrompt != "" {
			_ = os.WriteFile(filepath.Join(artifactDir, "prompt.txt"), []byte(goalPrompt), 0o644)
		}
		log.Printf("[deep-research] created dir: %s", artifactDir)
	}

	profile := deepResearchProfileFor(body.DeepResearchDepth)
	state := loadResearchState(artifactDir)
	now := time.Now().UTC().Format(time.RFC3339)
	goalID := len(state.Goals) + 1
	state.Goals = append(state.Goals, researchGoal{
		ID:        goalID,
		Depth:     profile.Level,
		Prompt:    goalPrompt,
		Status:    "active",
		Steps:     []researchStep{},
		CreatedAt: now,
	})
	if err := saveResearchState(artifactDir, state); err != nil {
		send("error", map[string]any{"error": fmt.Sprintf("save research state: %v", err)})
		return
	}
	activeGoal := func() *researchGoal {
		if len(state.Goals) == 0 {
			return nil
		}
		return &state.Goals[len(state.Goals)-1]
	}

	artifactLoaded := false
	if info, err := os.Stat(filepath.Join(artifactDir, "index.html")); err == nil && !info.IsDir() {
		artifactLoaded = true
	}
	if !artifactLoaded {
		send("artifact", map[string]any{
			"timestamp":      ts,
			"workspace_only": true,
		})
	}

	// Prepare messages cleanly.
	var customSystem string
	filteredMessages := make([]ollama.ChatMessage, 0, len(body.Messages))
	for _, m := range body.Messages {
		if m.Role == "system" {
			if strings.TrimSpace(m.Content) != "" {
				if customSystem != "" {
					customSystem += "\n\n"
				}
				customSystem += m.Content
			}
		} else {
			filteredMessages = append(filteredMessages, m)
		}
	}

	hasVision := s.sessionModelCaps(ctx, body.Model).HasVision
	comfyOn := s.comfyToolEnabled(body)
	ragOn := s.ragAgentEnabled(ctx, body)
	skills := s.selectedSkillsForChat(body)
	skillsOn := len(skills) > 0
	webOn := body.WebTools != nil && *body.WebTools

	var mcpTurn *mcpTurnSession
	if s.mcpEnabled(body) {
		var mcpErr error
		mcpTurn, mcpErr = s.prepareMCPForChat(ctx, body)
		if mcpTurn != nil {
			defer mcpTurn.Close()
		}
		if mcpErr != nil && !mcpTurn.HasTools() {
			log.Printf("[deep-research] MCP connect warning: %v", mcpErr)
		}
	}

	baseSysPrompt := buildDeepResearchSystemPrompt(artifactDir, state, activeGoal(), profile, hasVision)
	if ragOn {
		baseSysPrompt += "\n\n" + ragAgentSystemInstruction
	}
	if skillsOn {
		baseSysPrompt += "\n\n" + skillsSystemPromptSection(skills, true, webOn)
	}
	if mcpTurn != nil {
		if sec := mcpTurn.SystemPrompt(); sec != "" {
			baseSysPrompt += "\n\n" + sec
		}
	}
	if comfyOn {
		baseSysPrompt += "\n\n" + comfySystemPromptSection(s.comfyWorkflows.ListEnabled(), hasVision, body.ComfyWorkflow)
	}
	if customSystem != "" {
		baseSysPrompt += "\n\nAdditional User System Instructions:\n" + customSystem
	}

	msgs := make([]ollama.ChatMessage, 0, len(filteredMessages)+1)
	msgs = append(msgs, ollama.ChatMessage{Role: "system", Content: baseSysPrompt})
	msgs = append(msgs, filteredMessages...)

	modelNumCtx := s.resolveDeepResearchNumCtx(ctx, body)

	emitProgress := func(phase string, round int) {
		if rp := buildResearchProgressPayload(activeGoal(), state, profile, phase, round); rp != nil {
			send("research_progress", rp)
		}
	}

	emitProgress("planning", 0)

	accComp := 0
	var accEvalNS int64
	researchCompleted := false
	prematureStops := 0
	stallRounds := 0
	recentCallCounts := make(map[string]int)

	for round := 0; round < profile.MaxRounds; round++ {
		if ctx.Err() != nil {
			log.Printf("[deep-research] context cancelled at round %d", round)
			return
		}

		if round >= 4 {
			msgs = compactDeepResearchMessages(msgs, modelNumCtx)
		}
		msgs[0].Content = baseSysPrompt + "\n\n" + formatDeepResearchLiveState(state, activeGoal(), profile, round+1)

		tools := make([]any, 0, 16)
		tools = append(tools, deepResearchToolDefinitions()...)
		tools = append(tools, artifactWorkspaceToolDefinitions()...)
		if hasArtifactPreview(artifactDir) {
			previewTools := artifactPreviewToolDefinitions(hasVision)
			if !body.browserToolsAllowed() {
				previewTools = filterArtifactToolDefinitions(previewTools, false)
			}
			tools = append(tools, previewTools...)
		}
		if webOn {
			tools = append(tools, webToolDefinitions()...)
		}
		if ragOn {
			tools = append(tools, s.ragToolDefinitions(body)...)
		}
		if skillsOn {
			tools = append(tools, skillToolDefinitions()...)
		}
		if mcpTurn != nil && mcpTurn.HasTools() {
			tools = append(tools, mcpTurn.Tools()...)
		}
		if comfyOn {
			tools = append(tools, s.comfyToolDefinitions(body.ComfyWorkflow)...)
		}

		req := ollama.ChatRequest{
			Model:    body.Model,
			Messages: msgs,
			Stream:   true,
			Think:    body.Think,
			Options:  body.Options,
			Tools:    tools,
		}

		var last ollama.ChatChunk
		var acc ollama.ChatMessage
		acc.Role = "assistant"
		sentTools := make(map[int]*toolSentState)

		err := s.chatWithModel(ctx, req, func(ev ollama.ChatChunk) error {
			last = ev
			m := ev.Message
			if m.Thinking != "" {
				acc.Thinking += m.Thinking
			}
			if m.Content != "" {
				acc.Content += m.Content
			}
			if len(m.ToolCalls) > 0 {
				acc.ToolCalls = m.ToolCalls
				for i, tc := range m.ToolCalls {
					name := tc.Function.Name
					if name == "" {
						continue
					}
					partial := parseToolArgs(tc.Function.Arguments)
					var path, cmd, code, artName, skill string
					if partial != nil {
						path, _ = partial["path"].(string)
						if path == "" && name == "research_publish_article" {
							path, _ = partial["slug"].(string)
						}
						if rawCmd, _ := partial["command"].(string); rawCmd != "" {
							cmd = truncateToolPreview(rawCmd, 120)
						}
						if rawCode, _ := partial["code"].(string); rawCode != "" {
							code = truncateToolPreview(rawCode, 120)
						}
						if name == "create_artifact" {
							artName, _ = partial["name"].(string)
						} else if name == "research_publish_article" {
							artName, _ = partial["title"].(string)
						} else if name == "research_plan" {
							artName, _ = partial["portal_title"].(string)
						} else if isSkillTool(name) {
							skill, _ = partial["skill"].(string)
							if skill == "" && name == "load_skill" {
								skill, _ = partial["name"].(string)
							}
						}
					}

					stateEntry, exists := sentTools[i]
					if !exists {
						stateEntry = &toolSentState{name: name}
						sentTools[i] = stateEntry
						p := map[string]any{"phase": "generating", "name": name, "tool_index": i}
						if mcpSrv, mcpTool, ok := mcpTurn.LookupTool(name); ok {
							p["mcp_server"] = mcpSrv
							p["mcp_tool"] = mcpTool
						}
						if path != "" {
							p["path"] = path
							stateEntry.path = path
						}
						if cmd != "" {
							p["command"] = cmd
							stateEntry.command = cmd
						}
						if code != "" {
							p["code"] = code
							stateEntry.code = code
						}
						if artName != "" {
							p["artifact_name"] = artName
							stateEntry.artifactName = artName
						}
						if skill != "" {
							p["skill"] = skill
						}
						send("tool", p)
					} else {
						updated := false
						p := map[string]any{"phase": "generating", "name": name, "tool_index": i}
						if path != "" && path != stateEntry.path {
							p["path"] = path
							stateEntry.path = path
							updated = true
						}
						if cmd != "" && cmd != stateEntry.command {
							p["command"] = cmd
							stateEntry.command = cmd
							updated = true
						}
						if code != "" && code != stateEntry.code {
							p["code"] = code
							stateEntry.code = code
							updated = true
						}
						if artName != "" && artName != stateEntry.artifactName {
							p["artifact_name"] = artName
							stateEntry.artifactName = artName
							updated = true
						}
						if updated {
							send("tool", p)
						}
					}
				}
			}
			send("chunk", ev)
			return nil
		})
		if err != nil {
			send("error", map[string]any{"error": err.Error()})
			return
		}
		if acc.Role == "" {
			acc.Role = "assistant"
		}
		assistant := acc
		if len(assistant.ToolCalls) == 0 && len(last.Message.ToolCalls) > 0 {
			assistant.ToolCalls = last.Message.ToolCalls
		}
		msgs = append(msgs, assistant)
		accComp += last.EvalCount
		accEvalNS += last.EvalDuration

		if len(assistant.ToolCalls) == 0 {
			if researchCompleted {
				emptyFinal := strings.TrimSpace(assistant.Content) == "" && strings.TrimSpace(assistant.Thinking) == ""
				if emptyFinal {
					accComp -= last.EvalCount
					accEvalNS -= last.EvalDuration
					if accComp < 0 {
						accComp = 0
					}
					if accEvalNS < 0 {
						accEvalNS = 0
					}
				} else {
					s.recordModelUsage(body.Model, accComp, accEvalNS, last.PromptEvalCount, time.Now())
				}
				send("done", map[string]any{
					"elapsed_ms":         time.Since(startedAt).Milliseconds(),
					"prompt_tokens":      last.PromptEvalCount,
					"completion_tokens":  accComp,
					"total_tokens":       last.PromptEvalCount + accComp,
					"prompt_duration_ns": last.PromptEvalDuration,
					"eval_duration_ns":   accEvalNS,
					"total_duration_ns":  last.TotalDuration,
					"done_reason":        last.DoneReason,
				})
				return
			}

			prematureStops++
			if prematureStops >= profile.MaxPrematureStops {
				log.Printf("[deep-research] max premature stops (%d) reached without finish_research; finalizing", prematureStops)
				emitProgress(inferResearchPhase(activeGoal(), state, false), round+1)
				if strings.TrimSpace(assistant.Content) != "" || strings.TrimSpace(assistant.Thinking) != "" {
					s.recordModelUsage(body.Model, accComp, accEvalNS, last.PromptEvalCount, time.Now())
				}
				send("done", map[string]any{
					"elapsed_ms":         time.Since(startedAt).Milliseconds(),
					"prompt_tokens":      last.PromptEvalCount,
					"completion_tokens":  accComp,
					"total_tokens":       last.PromptEvalCount + accComp,
					"prompt_duration_ns": last.PromptEvalDuration,
					"eval_duration_ns":   accEvalNS,
					"total_duration_ns":  last.TotalDuration,
					"done_reason":        last.DoneReason,
				})
				return
			}

			nudge := buildPrematureStopNudge(activeGoal(), state, profile, prematureStops)
			msgs = append(msgs, ollama.ChatMessage{Role: "user", Content: nudge})
			emitProgress(inferResearchPhase(activeGoal(), state, false), round+1)
			continue
		}

		prematureStops = 0
		roundProgress := false

		for tcIdx, tc := range assistant.ToolCalls {
			n := tc.Function.Name
			if n == "" {
				continue
			}

			mcpSrv, mcpTool, isMCP := mcpTurn.LookupTool(n)
			startPayload := artifactToolStartPayload(n, tc.Function.Arguments)
			if isDeepResearchTool(n) {
				startPayload = deepResearchToolStartPayload(n, tc.Function.Arguments)
			} else if isMCP {
				startPayload = mcpToolStartPayload(mcpSrv, mcpTool, n, tc.Function.Arguments)
			} else if isWebTool(n) || isRAGTool(n) || isSkillTool(n) {
				startPayload = toolStartPayload(n, tc.Function.Arguments)
			}
			if n == comfyToolName {
				startPayload = comfyToolStartPayload(startPayload, tc.Function.Arguments,
					s.comfyWorkflowLabelFor(s.comfyConfiguredWorkflowID(body.ComfyWorkflow), tc.Function.Arguments))
			}
			startPayload["tool_index"] = tcIdx
			send("tool", startPayload)

			var out string
			var toolErr error
			var toolImageBase64 string
			var toolImages []string
			var toolMedia []ChatMedia
			toolWorkflow := ""

			switch {
			case isDeepResearchTool(n):
				var completedNow, progressMade bool
				out, completedNow, progressMade, toolErr = s.runDeepResearchTool(
					ctx, sink, body, artifactDir, ts, state, activeGoal(), profile, &artifactLoaded, n, tc.Function.Arguments,
					func(status string) {
						send("tool", map[string]any{"phase": "running", "name": n, "run_status": status, "tool_index": tcIdx})
					},
				)
				if progressMade {
					roundProgress = true
				}
				if completedNow {
					researchCompleted = true
				}
			case isMCP:
				out, mcpSrv, mcpTool, _, toolErr = mcpTurn.Call(ctx, n, tc.Function.Arguments)
				if toolErr == nil {
					roundProgress = true
				}
			case n == comfyToolName:
				res, runErr := s.executeComfyTool(ctx, body, tc.Function.Arguments, func(status string) {
					send("tool", map[string]any{"phase": "running", "name": n, "run_status": status, "tool_index": tcIdx})
				})
				out, toolErr, toolImages, toolMedia = res.Text, runErr, res.Images, res.Media
				toolWorkflow = res.WorkflowName
				if toolErr == nil {
					roundProgress = true
				}
			case n == "take_artifact_screenshot":
				out, toolImageBase64, toolErr = s.waitArtifactScreenshot(ctx, send, ts, round)
			case n == "eval_artifact_js":
				out, toolErr = s.waitArtifactEval(ctx, send, ts, round, tc.Function.Arguments)
			case isRAGTool(n):
				var ragFile string
				out, ragFile, toolErr = s.runRAGTool(ctx, sink, body, n, tc.Function.Arguments)
				if toolErr == nil && ragFile != "" {
					send("rag_updated", map[string]any{"filename": ragFile})
				}
				if toolErr == nil {
					roundProgress = true
				}
			case isSkillTool(n):
				if !skillsOn {
					toolErr = errors.New("skills are not enabled for this chat")
				} else {
					out, toolErr = s.runSkillToolWithAllowed(ctx, n, tc.Function.Arguments, skills)
				}
			case isWebTool(n):
				if !webOn {
					toolErr = errors.New("web tools are not enabled for this chat")
				} else {
					out, toolErr = s.runWebTool(ctx, n, tc.Function.Arguments)
					if toolErr == nil && !strings.HasPrefix(out, "Error:") {
						out = s.recordDeepResearchWebSources(artifactDir, state, activeGoal(), n, tc.Function.Arguments, out)
						roundProgress = true
					}
				}
			case strings.HasPrefix(n, "mcp__"):
				toolErr = fmt.Errorf("MCP tool %q is not enabled for this chat", n)
			case n == "create_artifact":
				out = "Deep Research mode manages the interactive web portal automatically. Use 'research_publish_article' to publish ordered Markdown articles and benchmark charts into index.html."
			default:
				if blockedMsg := checkDeepResearchIndexWriteGuard(n, tc.Function.Arguments); blockedMsg != "" {
					out = blockedMsg
				} else {
					out, toolErr = s.runArtifactTool(ctx, artifactDir, n, tc.Function.Arguments)
					if toolErr == nil && n == "exec" && strings.Contains(out, "[exit:0]") {
						cmdArg, _ := parseToolArgs(tc.Function.Arguments)["command"].(string)
						if recordDeepResearchExperiment(artifactDir, state, activeGoal(), cmdArg) {
							roundProgress = true
						}
					} else if toolErr == nil && (n == "write_file" || n == "replace_in_file") && !strings.HasPrefix(out, "Error:") {
						roundProgress = true
					}
				}
			}

			if toolErr != nil {
				out = "Error: " + toolErr.Error()
			}
			if toolErr != nil || strings.HasPrefix(out, "Error:") {
				if guide := toolUsageGuide(n); guide != "" {
					out += guide
				}
			}

			// Loop / duplicate-call guard so local models do not spin forever on identical failing calls.
			sig := canonicalToolCallSignature(n, tc.Function.Arguments)
			recentCallCounts[sig]++
			if recentCallCounts[sig] >= 3 {
				out += fmt.Sprintf("\n\n[LOOP WARNING]: You have called %s with identical arguments %d times. Change your query, parameters, or move to the next step.", n, recentCallCounts[sig])
			}

			if !(isRAGTool(n) && toolErr == nil) {
				out = truncateRunes(out, maxToolResultRunes)
			}

			toolMsg := ollama.ChatMessage{
				Role:     "tool",
				ToolName: n,
				Content:  out,
			}
			if toolImageBase64 != "" {
				toolMsg.Images = []string{toolImageBase64}
			}
			if len(toolImages) > 0 {
				toolMsg.Images = toolImages
			}
			msgs = append(msgs, toolMsg)

			done := map[string]any{
				"phase":      "done",
				"name":       n,
				"ok":         toolErr == nil,
				"tool_index": tcIdx,
			}
			for _, field := range []string{"path", "command", "code", "artifact_name", "description"} {
				if v, ok := startPayload[field]; ok && v != "" {
					done[field] = v
				}
			}
			if mcpSrv != "" {
				done["mcp_server"] = mcpSrv
			}
			if mcpTool != "" {
				done["mcp_tool"] = mcpTool
			}
			if toolImageBase64 != "" {
				done["image"] = "data:image/jpeg;base64," + toolImageBase64
			}
			if toolWorkflow != "" {
				done["workflow"] = toolWorkflow
			}
			applyComfyMediaToToolEvent(done, toolImages, toolMedia)
			if toolErr != nil {
				done["error"] = toolErr.Error()
			} else if out != "" {
				done["result_preview"] = truncateRunes(out, 320)
				done["result_runes"] = utf8.RuneCountInString(out)
			}
			send("tool", done)
		}

		if roundProgress {
			stallRounds = 0
		} else {
			stallRounds++
			if stallRounds >= 6 {
				stallRounds = 0
				msgs = append(msgs, ollama.ChatMessage{
					Role:    "user",
					Content: "You have made several consecutive tool calls without advancing the plan, recording new sources/experiments, or publishing articles. Call 'research_status', update your steps, run a new action, or publish what you have verified.",
				})
			}
		}

		emitProgress(inferResearchPhase(activeGoal(), state, researchCompleted), round+1)
	}

	log.Printf("[deep-research] reached max rounds (%d, depth=%s), stopping", profile.MaxRounds, profile.Level)
	emitProgress(inferResearchPhase(activeGoal(), state, researchCompleted), profile.MaxRounds)
	send("done", map[string]any{
		"elapsed_ms":        time.Since(startedAt).Milliseconds(),
		"completion_tokens": accComp,
		"total_tokens":      accComp,
	})
	send("error", map[string]any{"error": "deep research: reached maximum tool rounds"})
}

func (s *Server) waitArtifactScreenshot(ctx context.Context, send func(string, any), ts string, round int) (string, string, error) {
	reqID := fmt.Sprintf("ss-%d-%d", time.Now().UnixNano(), round)
	ch := make(chan artifactScreenshotResponse, 1)
	s.artifactScreenshotMu.Lock()
	s.artifactScreenshotCh[reqID] = ch
	s.artifactScreenshotMu.Unlock()

	defer func(id string) {
		s.artifactScreenshotMu.Lock()
		delete(s.artifactScreenshotCh, id)
		s.artifactScreenshotMu.Unlock()
	}(reqID)

	send("artifact_screenshot_request", map[string]any{
		"request_id": reqID,
		"timestamp":  ts,
	})

	select {
	case res := <-ch:
		if res.Error != "" {
			return "Error capturing screenshot: " + res.Error, "", nil
		}
		if res.Image != "" {
			imgStr := strings.TrimPrefix(res.Image, "data:image/jpeg;base64,")
			imgStr = strings.TrimPrefix(imgStr, "data:image/png;base64,")
			return "Artifact screenshot captured successfully. The visual screenshot image of the rendered artifact is attached to this message.", imgStr, nil
		}
		return "Error: empty screenshot data received from preview.", "", nil
	case <-time.After(8 * time.Second):
		return "Error: screenshot request timed out. Make sure the artifact preview panel is currently open in your browser.", "", nil
	case <-ctx.Done():
		return "Error: context cancelled", "", ctx.Err()
	}
}

func (s *Server) waitArtifactEval(ctx context.Context, send func(string, any), ts string, round int, rawArgs json.RawMessage) (string, error) {
	m := parseToolArgs(rawArgs)
	code, _ := m["code"].(string)
	if strings.TrimSpace(code) == "" {
		return "Error: missing 'code' argument for eval_artifact_js", nil
	}
	reqID := fmt.Sprintf("eval-%d-%d", time.Now().UnixNano(), round)
	ch := make(chan artifactEvalResponse, 1)
	s.artifactEvalMu.Lock()
	s.artifactEvalCh[reqID] = ch
	s.artifactEvalMu.Unlock()

	defer func(id string) {
		s.artifactEvalMu.Lock()
		delete(s.artifactEvalCh, id)
		s.artifactEvalMu.Unlock()
	}(reqID)

	send("artifact_eval_request", map[string]any{
		"request_id": reqID,
		"code":       code,
		"timestamp":  ts,
	})

	select {
	case res := <-ch:
		if res.Error != "" {
			return "Error evaluating JavaScript: " + res.Error, nil
		}
		if res.Result != "" {
			return res.Result, nil
		}
		return "undefined (executed successfully with no return value)", nil
	case <-time.After(10 * time.Second):
		return "Error: eval request timed out. Make sure the artifact preview panel is currently open in your browser.", nil
	case <-ctx.Done():
		return "Error: context cancelled", ctx.Err()
	}
}

func checkDeepResearchIndexWriteGuard(name string, rawArgs json.RawMessage) string {
	if name != "write_file" && name != "replace_in_file" {
		return ""
	}
	p, _ := parseToolArgs(rawArgs)["path"].(string)
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(p)), "./")
	if norm == "index.html" {
		return "Error: In Deep Research mode, 'index.html' is automatically compiled by 'research_publish_article'. Do NOT write 'index.html' directly; call 'research_publish_article' instead (you may still write helper files under 'scripts/', 'benchmarks/', or 'notes/')."
	}
	return ""
}

func canonicalToolCallSignature(name string, rawArgs json.RawMessage) string {
	m := parseToolArgs(rawArgs)
	if len(m) == 0 {
		return name
	}
	b, err := json.Marshal(m)
	if err != nil {
		return name + ":" + strings.TrimSpace(string(rawArgs))
	}
	return name + ":" + string(b)
}

func inferResearchPhase(goal *researchGoal, st *researchState, completed bool) string {
	if completed || (goal != nil && goal.Status == "completed") {
		return "completed"
	}
	if goal == nil || len(goal.Steps) == 0 {
		return "planning"
	}
	hasGoalArticles := false
	for _, a := range st.Articles {
		if a.GoalID == goal.ID {
			hasGoalArticles = true
			break
		}
	}
	if hasGoalArticles {
		return "publishing"
	}
	for _, step := range goal.Steps {
		if step.Status == "in_progress" {
			switch step.Kind {
			case "experiment":
				return "experimenting"
			case "write":
				return "publishing"
			case "verify":
				return "auditing"
			}
		}
	}
	if len(goal.Experiments) > 0 && len(st.Sources) == 0 {
		return "experimenting"
	}
	return "researching"
}

func buildPrematureStopNudge(goal *researchGoal, st *researchState, profile deepResearchProfile, attempt int) string {
	var pending []string
	goalArticles := 0
	evidenceCount := len(st.Sources)
	if goal != nil {
		for _, s := range goal.Steps {
			if s.Status != "done" && s.Status != "blocked" {
				pending = append(pending, fmt.Sprintf("- [%s] %s (%s)", s.Status, s.Title, s.ID))
			}
		}
		for _, a := range st.Articles {
			if a.GoalID == goal.ID {
				goalArticles++
			}
		}
		if profile.RequireFetchedOrExec {
			evidenceCount = len(goal.FetchedSourceIDs) + len(goal.Experiments)
		} else {
			evidenceCount = len(st.Sources) + len(goal.Experiments)
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[SYSTEM DIRECTIVE - DO NOT STOP YET (depth=%s, reminder %d/%d)]\n",
		profile.Level, attempt, profile.MaxPrematureStops)
	sb.WriteString("You stopped without calling 'finish_research'. In Deep Research mode you MUST complete 100% of the Goal and pass verification before answering the user.\n")
	if goal == nil || len(goal.Steps) < profile.MinSteps {
		fmt.Fprintf(&sb, "- Plan requires at least %d step(s) via 'research_plan' (currently %d).\n", profile.MinSteps, func() int {
			if goal == nil {
				return 0
			}
			return len(goal.Steps)
		}())
	}
	if len(pending) > 0 {
		sb.WriteString("- Pending steps still open:\n")
		sb.WriteString(strings.Join(pending, "\n"))
		sb.WriteString("\n")
	}
	if goalArticles < profile.MinArticles {
		fmt.Fprintf(&sb, "- Need at least %d published article(s) for this Goal via 'research_publish_article' (currently %d).\n", profile.MinArticles, goalArticles)
	}
	if evidenceCount < profile.MinEvidence {
		fmt.Fprintf(&sb, "- Need at least %d primary evidence item(s) ('web_fetch' pages or successful 'exec' runs; currently %d).\n", profile.MinEvidence, evidenceCount)
	}
	sb.WriteString("Continue working using tools now, and call 'finish_research' once every requirement is satisfied.")
	return sb.String()
}

func (s *Server) runDeepResearchTool(
	ctx context.Context,
	sink chatSink,
	body chatRequestBody,
	artifactDir string,
	ts string,
	state *researchState,
	activeGoal *researchGoal,
	profile deepResearchProfile,
	artifactLoaded *bool,
	name string,
	rawArgs json.RawMessage,
	onStatus func(string),
) (out string, completedNow bool, progressMade bool, err error) {
	m := parseToolArgs(rawArgs)
	switch name {
	case "research_plan":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, nil
		}
		if pt, _ := m["portal_title"].(string); strings.TrimSpace(pt) != "" {
			state.PortalTitle = strings.TrimSpace(pt)
		}
		if ps, _ := m["portal_subtitle"].(string); strings.TrimSpace(ps) != "" {
			state.PortalSubtitle = strings.TrimSpace(ps)
		}
		rawSteps, ok := m["steps"].([]any)
		if !ok || len(rawSteps) == 0 {
			return "Error: 'steps' array with at least one step is required", false, false, nil
		}
		replace, _ := m["replace"].(bool)
		if replace {
			activeGoal.Steps = nil
		}
		byID := make(map[string]int, len(activeGoal.Steps))
		for i, st := range activeGoal.Steps {
			byID[st.ID] = i
		}
		for idx, item := range rawSteps {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			title, _ := obj["title"].(string)
			title = strings.TrimSpace(title)
			if title == "" {
				continue
			}
			id, _ := obj["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				id = fmt.Sprintf("step-%d", len(activeGoal.Steps)+idx+1)
			}
			kind, _ := obj["kind"].(string)
			kind = normalizeResearchStepKind(kind)
			status, _ := obj["status"].(string)
			status = normalizeResearchStepStatus(status)
			notes, _ := obj["notes"].(string)
			notes = strings.TrimSpace(notes)

			if existingIdx, found := byID[id]; found {
				activeGoal.Steps[existingIdx].Title = title
				if kind != "" {
					activeGoal.Steps[existingIdx].Kind = kind
				}
				activeGoal.Steps[existingIdx].Status = status
				if notes != "" {
					activeGoal.Steps[existingIdx].Notes = notes
				}
			} else {
				byID[id] = len(activeGoal.Steps)
				activeGoal.Steps = append(activeGoal.Steps, researchStep{
					ID:     id,
					Title:  title,
					Kind:   kind,
					Status: status,
					Notes:  notes,
				})
			}
		}
		if len(activeGoal.Steps) == 0 {
			return "Error: no valid steps found in 'steps'", false, false, nil
		}
		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, err
		}
		return formatResearchChecklist(activeGoal, state), false, true, nil

	case "research_publish_article":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, nil
		}
		title, _ := m["title"].(string)
		title = strings.TrimSpace(title)
		markdown, _ := m["markdown"].(string)
		if title == "" || strings.TrimSpace(markdown) == "" {
			return "Error: 'title' and 'markdown' are required for research_publish_article", false, false, nil
		}
		slug, _ := m["slug"].(string)
		slug = sanitizeResearchSlug(slug)
		if slug == "" {
			slug = sanitizeResearchSlug(title)
		}
		if slug == "" {
			slug = fmt.Sprintf("article-%d", len(state.Articles)+1)
		}
		category, _ := m["category"].(string)
		category = strings.TrimSpace(category)
		if category == "" {
			category = "Research"
		}
		summary, _ := m["summary"].(string)
		summary = strings.TrimSpace(summary)
		order := int(numFromAny(m["order"]))

		citations := mergeResearchCitations(parseIntSliceAny(m["citations"]), extractInlineCitationIDs(markdown))
		if invalid := findInvalidCitations(citations, state.Sources); len(invalid) > 0 {
			return fmt.Sprintf("Error: article cites non-existent Source Ledger ID(s) %v. Valid source IDs: %s. Only cite sources returned by web_search/web_fetch.",
				invalid, formatValidSourceRange(state.Sources)), false, false, nil
		}

		benchmarks := parseResearchBenchmarks(m["benchmarks"])
		now := time.Now().UTC().Format(time.RFC3339)

		updatedIdx := -1
		for i := range state.Articles {
			if state.Articles[i].Slug == slug {
				updatedIdx = i
				break
			}
		}
		if updatedIdx >= 0 {
			if order <= 0 {
				order = state.Articles[updatedIdx].Order
			}
			state.Articles[updatedIdx] = researchArticle{
				Slug:       slug,
				GoalID:     activeGoal.ID,
				Order:      order,
				Category:   category,
				Title:      title,
				Summary:    summary,
				Markdown:   markdown,
				Citations:  citations,
				Benchmarks: benchmarks,
				UpdatedAt:  now,
			}
		} else {
			if order <= 0 {
				order = len(state.Articles) + 1
			}
			state.Articles = append(state.Articles, researchArticle{
				Slug:       slug,
				GoalID:     activeGoal.ID,
				Order:      order,
				Category:   category,
				Title:      title,
				Summary:    summary,
				Markdown:   markdown,
				Citations:  citations,
				Benchmarks: benchmarks,
				UpdatedAt:  now,
			})
		}

		sort.SliceStable(state.Articles, func(i, j int) bool {
			if state.Articles[i].GoalID != state.Articles[j].GoalID {
				return state.Articles[i].GoalID < state.Articles[j].GoalID
			}
			if state.Articles[i].Order != state.Articles[j].Order {
				return state.Articles[i].Order < state.Articles[j].Order
			}
			return state.Articles[i].Title < state.Articles[j].Title
		})

		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, err
		}
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, err
		}

		previewURL := fmt.Sprintf("/api/artifacts/%s/", ts)
		if !*artifactLoaded {
			*artifactLoaded = true
			sink.Send("artifact", map[string]any{
				"url":         previewURL,
				"name":        state.PortalTitle,
				"description": state.PortalSubtitle,
				"loaded":      true,
				"timestamp":   ts,
			})
		} else {
			sink.Send("artifact", map[string]any{
				"url":       previewURL,
				"name":      state.PortalTitle,
				"reload":    true,
				"timestamp": ts,
			})
		}
		return fmt.Sprintf("Published article %q (%s) [order=%d, citations=%d, benchmarks=%d]. Web portal index.html updated.",
			title, slug, order, len(citations), len(benchmarks)), false, true, nil

	case "research_status":
		return formatResearchStatusReport(state, activeGoal), false, false, nil

	case "finish_research":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, nil
		}
		summary, _ := m["summary"].(string)
		summary = strings.TrimSpace(summary)
		if summary == "" {
			return "Error: 'summary' is required for finish_research", false, false, nil
		}

		if errMsg := validateDeepResearchGate(state, activeGoal, profile); errMsg != "" {
			return "FINISH REJECTED (incomplete checks):\n" + errMsg, false, false, nil
		}

		if activeGoal.AuditPasses < profile.MaxAuditRejections {
			if onStatus != nil {
				onStatus("Auditing 100% goal coverage...")
			}
			sink.Send("research_progress", buildResearchProgressPayload(activeGoal, state, profile, "auditing", 0))
			verdict, auditErr := s.auditDeepResearchGoal(ctx, body, state, activeGoal, profile, summary)
			if auditErr != nil {
				log.Printf("[deep-research] audit skipped due to model call error: %v", auditErr)
			} else if !verdict.Complete && len(verdict.Missing) > 0 {
				activeGoal.AuditPasses++
				activeGoal.AuditNote = strings.TrimSpace(verdict.Verdict)
				if activeGoal.AuditNote == "" {
					activeGoal.AuditNote = strings.Join(verdict.Missing, "; ")
				}
				_ = saveResearchState(artifactDir, state)

				var msg strings.Builder
				fmt.Fprintf(&msg, "AUDIT REJECTED (pass %d/%d, depth=%s, estimated coverage: %d%%).\n",
					activeGoal.AuditPasses, profile.MaxAuditRejections, profile.Level, verdict.CoveragePct)
				if verdict.Verdict != "" {
					fmt.Fprintf(&msg, "Auditor verdict: %s\n", verdict.Verdict)
				}
				msg.WriteString("Missing requirements before completion:\n")
				for _, gap := range verdict.Missing {
					fmt.Fprintf(&msg, "- %s\n", gap)
				}
				msg.WriteString("Address these gaps (update plan/run tests/search/republish articles) and call 'finish_research' again.")
				return msg.String(), false, true, nil
			} else if verdict.Verdict != "" {
				activeGoal.AuditNote = verdict.Verdict
			}
		}

		activeGoal.Status = "completed"
		activeGoal.Summary = summary
		activeGoal.CompletedAt = time.Now().UTC().Format(time.RFC3339)
		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, err
		}
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, err
		}
		previewURL := fmt.Sprintf("/api/artifacts/%s/", ts)
		if !*artifactLoaded {
			*artifactLoaded = true
			sink.Send("artifact", map[string]any{
				"url":         previewURL,
				"name":        state.PortalTitle,
				"description": state.PortalSubtitle,
				"loaded":      true,
				"timestamp":   ts,
			})
		} else {
			sink.Send("artifact", map[string]any{
				"url":       previewURL,
				"name":      state.PortalTitle,
				"reload":    true,
				"timestamp": ts,
			})
		}
		sink.Send("research_progress", buildResearchProgressPayload(activeGoal, state, profile, "completed", 0))
		return fmt.Sprintf("Research Goal #%d verified and completed! Portal '%s' is live with %d article(s) and %d source(s). Now present a clear, well-structured final report to the user summarizing the findings and the portal sections.",
			activeGoal.ID, state.PortalTitle, len(state.Articles), len(state.Sources)), true, true, nil
	}
	return fmt.Sprintf("Error: unknown research tool %q", name), false, false, nil
}

func buildResearchProgressPayload(goal *researchGoal, state *researchState, profile deepResearchProfile, phase string, round int) *ResearchProgress {
	if goal == nil {
		return nil
	}
	doneCount := 0
	steps := make([]ResearchProgressStep, 0, len(goal.Steps))
	for _, st := range goal.Steps {
		if st.Status == "done" || st.Status == "blocked" {
			doneCount++
		}
		steps = append(steps, ResearchProgressStep{
			ID:     st.ID,
			Title:  st.Title,
			Kind:   st.Kind,
			Status: st.Status,
		})
	}
	depth := goal.Depth
	if depth == "" {
		depth = profile.Level
	}
	return &ResearchProgress{
		GoalID:           goal.ID,
		Depth:            depth,
		Phase:            phase,
		Round:            round,
		MaxRounds:        profile.MaxRounds,
		StepsDone:        doneCount,
		StepsTotal:       len(goal.Steps),
		Steps:            steps,
		SourcesCount:     len(state.Sources),
		ArticlesCount:    len(state.Articles),
		ExperimentsCount: len(goal.Experiments),
		AuditNote:        goal.AuditNote,
		PortalTitle:      state.PortalTitle,
	}
}

func validateDeepResearchGate(state *researchState, goal *researchGoal, profile deepResearchProfile) string {
	var problems []string
	if len(goal.Steps) < profile.MinSteps {
		problems = append(problems, fmt.Sprintf("- Depth %q requires at least %d plan step(s) (currently %d). Expand the checklist via 'research_plan'.",
			profile.Level, profile.MinSteps, len(goal.Steps)))
	}
	for _, st := range goal.Steps {
		if st.Status == "pending" || st.Status == "in_progress" {
			problems = append(problems, fmt.Sprintf("- Step %q (%s) is still %q; mark it 'done' (or 'blocked' with notes).", st.Title, st.ID, st.Status))
		} else if st.Status == "blocked" && strings.TrimSpace(st.Notes) == "" {
			problems = append(problems, fmt.Sprintf("- Blocked step %q (%s) must explain why in 'notes'.", st.Title, st.ID))
		}
	}

	goalArticles := 0
	for _, a := range state.Articles {
		if a.GoalID == goal.ID {
			goalArticles++
			if invalid := findInvalidCitations(a.Citations, state.Sources); len(invalid) > 0 {
				problems = append(problems, fmt.Sprintf("- Article %q cites invalid source IDs %v.", a.Title, invalid))
			}
		}
	}
	if goalArticles < profile.MinArticles {
		problems = append(problems, fmt.Sprintf("- Depth %q requires at least %d published article(s) for this Goal (currently %d). Publish focused articles via 'research_publish_article'.",
			profile.Level, profile.MinArticles, goalArticles))
	}
	if profile.RequireFetchedOrExec {
		evidence := len(goal.FetchedSourceIDs) + len(goal.Experiments)
		if evidence < profile.MinEvidence {
			problems = append(problems, fmt.Sprintf("- Depth %q requires at least %d primary evidence item(s) ('web_fetch' pages read or successful 'exec' runs; currently %d: %d fetched + %d exec).",
				profile.Level, profile.MinEvidence, evidence, len(goal.FetchedSourceIDs), len(goal.Experiments)))
		}
	} else if len(state.Sources) == 0 && len(goal.Experiments) == 0 {
		problems = append(problems, "- No external sources fetched/searched and no code experiments executed with exit 0. Gather verified evidence first.")
	}
	return strings.Join(problems, "\n")
}

func (s *Server) auditDeepResearchGoal(ctx context.Context, body chatRequestBody, state *researchState, goal *researchGoal, profile deepResearchProfile, summary string) (researchAuditVerdict, error) {
	var dossier strings.Builder
	fmt.Fprintf(&dossier, "RESEARCH DEPTH PROFILE: %s\n", strings.ToUpper(profile.Level))
	fmt.Fprintf(&dossier, "USER GOAL:\n%s\n\n", goal.Prompt)
	dossier.WriteString("COMPLETED PLAN STEPS:\n")
	for _, st := range goal.Steps {
		fmt.Fprintf(&dossier, "- [%s | %s] %s", st.Status, st.Kind, st.Title)
		if st.Notes != "" {
			fmt.Fprintf(&dossier, " — Notes: %s", truncateRunes(st.Notes, 260))
		}
		dossier.WriteString("\n")
	}
	if len(goal.Experiments) > 0 {
		dossier.WriteString("\nEXECUTED EXPERIMENTS/COMMANDS:\n")
		for _, exp := range goal.Experiments {
			fmt.Fprintf(&dossier, "- %s\n", exp)
		}
	}
	fmt.Fprintf(&dossier, "\nVERIFIED SOURCE COUNT: %d\n", len(state.Sources))
	for i, src := range state.Sources {
		if i >= 20 {
			fmt.Fprintf(&dossier, "... (%d more sources)\n", len(state.Sources)-20)
			break
		}
		fmt.Fprintf(&dossier, "[%d] %s (%s, fetched=%t)\n", src.ID, src.Title, src.Domain, src.Fetched)
	}
	dossier.WriteString("\nPUBLISHED ARTICLES FOR THIS GOAL:\n")
	for _, a := range state.Articles {
		if a.GoalID != goal.ID {
			continue
		}
		fmt.Fprintf(&dossier, "- Title: %s (slug=%s, order=%d, citations=%v, benchmarks=%d)\n  Summary: %s\n  Excerpt: %s\n",
			a.Title, a.Slug, a.Order, a.Citations, len(a.Benchmarks), a.Summary, truncateRunes(a.Markdown, 900))
		for _, b := range a.Benchmarks {
			fmt.Fprintf(&dossier, "  Benchmark %q (%s %s): %d points\n", b.Title, b.Metric, b.Unit, len(b.Series))
		}
	}
	fmt.Fprintf(&dossier, "\nRESEARCHER FINISH SUMMARY:\n%s\n", truncateRunes(summary, 1000))

	// Copy body.Options so num_ctx stays identical and Ollama does not unload/reload VRAM.
	auditOpts := make(map[string]any, len(body.Options)+1)
	for k, v := range body.Options {
		auditOpts[k] = v
	}
	auditOpts["temperature"] = 0.1

	auditSystemPrompt := `You are a strict Research Auditor. Evaluate whether the researcher's evidence, experiments, and published articles satisfy 100% of the USER GOAL.
Reply ONLY with valid JSON matching this schema:
{"complete": true|false, "coverage_pct": 0-100, "missing": ["concrete missing item..."], "verdict": "brief verdict"}
Reject ("complete": false) ONLY if major parts of the user's goal were ignored, unverified claims/benchmarks are missing real execution, or articles lack substance/citations when web facts were needed. If the goal is substantially fulfilled with real evidence, approve ("complete": true).`
	switch profile.Level {
	case "deep":
		auditSystemPrompt += "\nDEPTH=DEEP: Verify that claims are cross-checked across multiple independent sources and that distinct sub-topics are thoroughly covered."
	case "exhaustive":
		auditSystemPrompt += "\nDEPTH=EXHAUSTIVE: Apply peer-review rigor. Reject if edge cases, counterarguments, scalability/memory behavior, or primary source verification are thin or superficial."
	}

	auditReq := ollama.ChatRequest{
		Model:   body.Model,
		Stream:  true,
		Think:   body.Think,
		Options: auditOpts,
		Messages: []ollama.ChatMessage{
			{
				Role:    "system",
				Content: auditSystemPrompt,
			},
			{
				Role:    "user",
				Content: dossier.String(),
			},
		},
	}

	var content strings.Builder
	err := s.chatWithModel(ctx, auditReq, func(ev ollama.ChatChunk) error {
		if ev.Message.Content != "" {
			content.WriteString(ev.Message.Content)
		}
		return nil
	})
	if err != nil {
		return researchAuditVerdict{Complete: true}, err
	}
	verdict, ok := parseResearchAuditVerdict(content.String())
	if !ok {
		return researchAuditVerdict{Complete: true, CoveragePct: 100}, nil
	}
	return verdict, nil
}

func parseResearchAuditVerdict(raw string) (researchAuditVerdict, bool) {
	cleaned := reThinkTagBlock.ReplaceAllString(raw, "")
	cleaned = strings.TrimSpace(cleaned)
	if m := reJSONFence.FindStringSubmatch(cleaned); len(m) > 1 {
		cleaned = m[1]
	}
	start := strings.IndexByte(cleaned, '{')
	end := strings.LastIndexByte(cleaned, '}')
	if start >= 0 && end > start {
		cleaned = cleaned[start : end+1]
	}
	var out researchAuditVerdict
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return researchAuditVerdict{}, false
	}
	return out, true
}

func writeResearchPortalAndMeta(artifactDir string, state *researchState) error {
	htmlStr := renderResearchPortalHTML(state)
	if err := os.WriteFile(filepath.Join(artifactDir, "index.html"), []byte(htmlStr), 0o644); err != nil {
		return err
	}
	meta := map[string]any{
		"name":        state.PortalTitle,
		"description": state.PortalSubtitle,
		"kind":        "deep_research",
		"created_at":  time.Now().UTC().Format(time.RFC3339),
	}
	if b, err := json.MarshalIndent(meta, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(artifactDir, ".artifact.json"), append(b, '\n'), 0o644)
	}
	return nil
}

func (s *Server) recordDeepResearchWebSources(artifactDir string, state *researchState, activeGoal *researchGoal, toolName string, rawArgs json.RawMessage, output string) string {
	if state == nil {
		return output
	}
	m := parseToolArgs(rawArgs)
	now := time.Now().UTC().Format(time.RFC3339)

	upsert := func(rawURL, title, kind string, fetched bool, snippet string) int {
		u, err := url.Parse(strings.TrimSpace(rawURL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return 0
		}
		norm := u.String()
		domain := strings.ToLower(u.Hostname())
		cleanTitle := strings.TrimSpace(title)
		if cleanTitle == "" {
			cleanTitle = domain
		}
		for i := range state.Sources {
			if state.Sources[i].URL == norm {
				if fetched {
					state.Sources[i].Fetched = true
					state.Sources[i].Kind = kind
				}
				if cleanTitle != "" && (state.Sources[i].Title == "" || state.Sources[i].Title == state.Sources[i].Domain || fetched) {
					state.Sources[i].Title = cleanTitle
				}
				if snippet != "" && (state.Sources[i].Snippet == "" || fetched) {
					state.Sources[i].Snippet = snippet
				}
				state.Sources[i].AccessedAt = now
				return state.Sources[i].ID
			}
		}
		id := len(state.Sources) + 1
		state.Sources = append(state.Sources, researchSource{
			ID:         id,
			URL:        norm,
			Title:      cleanTitle,
			Domain:     domain,
			Kind:       kind,
			Fetched:    fetched,
			Snippet:    snippet,
			AccessedAt: now,
		})
		return id
	}

	var recorded []int
	switch toolName {
	case "web_search":
		lines := strings.Split(output, "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "Source: http://") || strings.HasPrefix(trimmed, "Source: https://") {
				u := strings.TrimSpace(strings.TrimPrefix(trimmed, "Source:"))
				title := ""
				if i > 0 {
					title = strings.TrimPrefix(strings.TrimSpace(lines[i-1]), "Summary:")
				}
				if id := upsert(u, truncateToolPreview(title, 120), "web_search", false, ""); id > 0 {
					recorded = appendUniqueInt(recorded, id)
				}
				continue
			}
			if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
				title := ""
				if i > 0 {
					prev := strings.TrimSpace(lines[i-1])
					if !strings.HasPrefix(prev, "---") && !strings.HasPrefix(prev, "http") {
						title = strings.TrimSpace(reListItemPrefix.ReplaceAllString(prev, ""))
					}
				}
				if id := upsert(trimmed, truncateToolPreview(title, 140), "web_search", false, ""); id > 0 {
					recorded = appendUniqueInt(recorded, id)
				}
			}
		}
		if len(recorded) > 0 {
			_ = saveResearchState(artifactDir, state)
			var refs []string
			for _, id := range recorded {
				src := state.Sources[id-1]
				refs = append(refs, fmt.Sprintf("[%d] %s (%s)", id, truncateToolPreview(src.Title, 60), src.Domain))
			}
			return output + "\n\n[Source Ledger IDs recorded: " + strings.Join(refs, "; ") + " — cite using [N]]"
		}

	case "web_fetch":
		u, _ := m["url"].(string)
		title := ""
		snippet := ""
		if strings.HasPrefix(output, "Title:") {
			if idx := strings.IndexByte(output, '\n'); idx > 0 {
				title = strings.TrimSpace(strings.TrimPrefix(output[:idx], "Title:"))
				snippet = truncateToolPreview(strings.TrimSpace(output[idx+1:]), 220)
			}
		}
		if snippet == "" {
			snippet = truncateToolPreview(output, 220)
		}
		if id := upsert(u, title, "web_fetch", true, snippet); id > 0 {
			if activeGoal != nil {
				activeGoal.FetchedSourceIDs = appendUniqueInt(activeGoal.FetchedSourceIDs, id)
			}
			_ = saveResearchState(artifactDir, state)
			return output + fmt.Sprintf("\n\n[Source Ledger ID: [%d] (verified fetched) — cite as [%d]]", id, id)
		}
	}
	return output
}

func recordDeepResearchExperiment(artifactDir string, state *researchState, goal *researchGoal, command string) bool {
	cmd := strings.TrimSpace(command)
	if goal == nil || cmd == "" {
		return false
	}
	cmd = truncateToolPreview(cmd, 140)
	for _, existing := range goal.Experiments {
		if existing == cmd {
			return false
		}
	}
	goal.Experiments = append(goal.Experiments, cmd)
	_ = saveResearchState(artifactDir, state)
	return true
}

func (s *Server) resolveDeepResearchNumCtx(ctx context.Context, body chatRequestBody) int {
	if body.Options != nil {
		if n := int(numFromAny(body.Options["num_ctx"])); n > 0 {
			return n
		}
	}
	if s.ollama != nil && (s.externalModels == nil || !s.externalModels.IsExternal(body.Model)) {
		if show, err := s.ollama.Show(ctx, body.Model); err == nil && show != nil {
			if n := int(extractContextLength(show)); n > 0 {
				return n
			}
		}
	}
	return 32768
}

func compactDeepResearchMessages(msgs []ollama.ChatMessage, numCtx int) []ollama.ChatMessage {
	if len(msgs) <= deepResearchRecentFullMsgs+2 {
		return msgs
	}
	if numCtx <= 0 {
		numCtx = 32768
	}
	maxChars := int(float64(numCtx) * 2.4)
	if maxChars < 24000 {
		maxChars = 24000
	}
	totalRunes := 0
	for _, m := range msgs {
		totalRunes += utf8.RuneCountInString(m.Content) + utf8.RuneCountInString(m.Thinking)
	}
	if totalRunes <= maxChars && len(msgs) <= 28 {
		return msgs
	}

	cutoff := len(msgs) - deepResearchRecentFullMsgs
	anchorEnd := 2 // keep system (0) and initial user message (1)
	if anchorEnd > cutoff {
		anchorEnd = cutoff
	}

	out := make([]ollama.ChatMessage, len(msgs))
	copy(out, msgs)
	for i := anchorEnd; i < cutoff; i++ {
		if out[i].Thinking != "" {
			out[i].Thinking = ""
		}
		if out[i].Role == "tool" && utf8.RuneCountInString(out[i].Content) > 500 {
			preview := truncateRunes(out[i].Content, 240)
			out[i].Content = preview + "\n[Compacted older tool output; inspect workspace files or call research_status if needed.]"
		}
	}
	return out
}

func formatDeepResearchLiveState(state *researchState, goal *researchGoal, profile deepResearchProfile, round int) string {
	if goal == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "LIVE RESEARCH STATE (Goal #%d, Depth=%s, Round %d/%d):\n", goal.ID, profile.Level, round, profile.MaxRounds)
	fmt.Fprintf(&sb, "- Verified Sources: %d (fetched in goal: %d) | Published Articles: %d (min %d) | Exec Runs: %d\n",
		len(state.Sources), len(goal.FetchedSourceIDs), len(state.Articles), profile.MinArticles, len(goal.Experiments))
	if len(goal.Steps) > 0 {
		sb.WriteString("- Checklist:\n")
		for _, st := range goal.Steps {
			fmt.Fprintf(&sb, "  * [%s] %s (%s)\n", st.Status, st.Title, st.ID)
		}
	} else {
		sb.WriteString("- Checklist: (empty — call research_plan first)\n")
	}
	return sb.String()
}

func formatResearchChecklist(goal *researchGoal, state *researchState) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Research plan updated for Goal #%d (Portal: %q):\n", goal.ID, state.PortalTitle)
	for _, st := range goal.Steps {
		fmt.Fprintf(&sb, "- [%s] (%s/%s) %s", st.Status, st.ID, st.Kind, st.Title)
		if st.Notes != "" {
			fmt.Fprintf(&sb, " — %s", st.Notes)
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func formatResearchStatusReport(state *researchState, goal *researchGoal) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Portal: %s\n", state.PortalTitle)
	if goal != nil {
		fmt.Fprintf(&sb, "Active Goal #%d (%s): %s\n", goal.ID, goal.Status, goal.Prompt)
		fmt.Fprintf(&sb, "Steps (%d):\n", len(goal.Steps))
		for _, st := range goal.Steps {
			fmt.Fprintf(&sb, "  - [%s] %s (%s)\n", st.Status, st.Title, st.ID)
		}
		fmt.Fprintf(&sb, "Experiments run (%d): %s\n", len(goal.Experiments), strings.Join(goal.Experiments, "; "))
	}
	fmt.Fprintf(&sb, "Published Articles (%d):\n", len(state.Articles))
	for _, a := range state.Articles {
		fmt.Fprintf(&sb, "  - [Goal #%d | order %d] %s (slug=%s, citations=%v, benchmarks=%d)\n",
			a.GoalID, a.Order, a.Title, a.Slug, a.Citations, len(a.Benchmarks))
	}
	fmt.Fprintf(&sb, "Source Ledger (%d):\n", len(state.Sources))
	for _, src := range state.Sources {
		fmt.Fprintf(&sb, "  [%d] %s — %s (fetched=%t)\n", src.ID, src.Title, src.URL, src.Fetched)
	}
	return sb.String()
}

func normalizeResearchStepKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "research", "experiment", "verify", "write":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "research"
	}
}

func normalizeResearchStepStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pending", "in_progress", "done", "blocked":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "pending"
	}
}

func sanitizeResearchSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = reSlugUnsafe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	return s
}

func parseIntSliceAny(v any) []int {
	if v == nil {
		return nil
	}
	var out []int
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			switch x := item.(type) {
			case float64:
				out = append(out, int(x))
			case int:
				out = append(out, x)
			case string:
				if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
					out = append(out, n)
				}
			}
		}
	case []int:
		out = append(out, t...)
	}
	return out
}

func extractInlineCitationIDs(markdown string) []int {
	matches := reInlineCitationGroup.FindAllStringSubmatchIndex(markdown, -1)
	var ids []int
	for _, loc := range matches {
		if len(loc) < 4 {
			continue
		}
		// Skip markdown link syntax like [1](https://...) or reference definition [1]:
		if loc[1] < len(markdown) && (markdown[loc[1]] == '(' || markdown[loc[1]] == ':') {
			continue
		}
		inner := markdown[loc[2]:loc[3]]
		for _, part := range strings.Split(inner, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
				ids = append(ids, n)
			}
		}
	}
	return ids
}

func mergeResearchCitations(a, b []int) []int {
	seen := make(map[int]bool)
	var out []int
	for _, list := range [][]int{a, b} {
		for _, n := range list {
			if n > 0 && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	sort.Ints(out)
	return out
}

func findInvalidCitations(citations []int, sources []researchSource) []int {
	valid := make(map[int]bool, len(sources))
	for _, s := range sources {
		valid[s.ID] = true
	}
	var bad []int
	for _, id := range citations {
		if !valid[id] {
			bad = append(bad, id)
		}
	}
	return bad
}

func formatValidSourceRange(sources []researchSource) string {
	if len(sources) == 0 {
		return "none (run web_search or web_fetch first)"
	}
	return fmt.Sprintf("1..%d", len(sources))
}

func parseResearchBenchmarks(v any) []researchBenchmark {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	var out []researchBenchmark
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		title, _ := m["title"].(string)
		metric, _ := m["metric"].(string)
		unit, _ := m["unit"].(string)
		better, _ := m["better"].(string)
		better = strings.ToLower(strings.TrimSpace(better))
		if better != "lower" && better != "higher" {
			better = "lower"
		}
		rawSeries, _ := m["series"].([]any)
		var series []researchBenchmarkPoint
		for _, sItem := range rawSeries {
			sm, ok := sItem.(map[string]any)
			if !ok {
				continue
			}
			label, _ := sm["label"].(string)
			label = strings.TrimSpace(label)
			if label == "" {
				continue
			}
			val := numFromAny(sm["value"])
			notes, _ := sm["notes"].(string)
			series = append(series, researchBenchmarkPoint{
				Label: label,
				Value: val,
				Notes: strings.TrimSpace(notes),
			})
		}
		if strings.TrimSpace(title) != "" && len(series) > 0 {
			out = append(out, researchBenchmark{
				Title:  strings.TrimSpace(title),
				Metric: strings.TrimSpace(metric),
				Unit:   strings.TrimSpace(unit),
				Better: better,
				Series: series,
			})
		}
	}
	return out
}

func appendUniqueInt(slice []int, v int) []int {
	for _, x := range slice {
		if x == v {
			return slice
		}
	}
	return append(slice, v)
}
