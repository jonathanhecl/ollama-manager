package server

import (
	"bytes"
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
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gense/ollama-manager/internal/ollama"
)

const (
	deepResearchRecentFullMsgs      = 8
	deepResearchMaxPrematureStops   = 12
	deepResearchMaxStallRounds      = 25
	deepResearchMaxWebFetchRunes    = 14000
	deepResearchMaxSavedSourceRunes = 40000
	deepResearchStateRelPath        = ".research/state.json"
	deepResearchAuditHeartbeatEvery = 10 * time.Second
)

var deepResearchWaitHeartbeatEvery = 15 * time.Second

var deepResearchRetryDelays = []time.Duration{
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
}

var (
	deepResearchFirstChunkTimeout             = 5 * time.Minute
	deepResearchChunkIdleTimeout              = 4 * time.Minute
	deepResearchBriefSynthesisTimeout         = 45 * time.Second
	deepResearchMaxConsecutiveStalls          = 4
	deepResearchMaxConsecutiveToolParseErrors = 5
	deepResearchToolParseRetryDelay           = 250 * time.Millisecond
	deepResearchMaxThinkingRunesPerRound      = 24000
	deepResearchMaxConsecutiveLoops           = 3
	errDeepResearchStreamStall                = errors.New("model stream stalled")
	errDeepResearchThinkingLoop               = errors.New("model entered repetitive thinking loop")
)

type deepResearchProfile struct {
	Level                 string
	MaxAuditRejections    int
	MinSteps              int
	MinArticles           int
	MinEvidence           int
	MinWordsPerArticle    int
	MinHeadingsPerArticle int
	RequireFetchedOrExec  bool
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
			Level:                 "deep",
			MaxAuditRejections:    3,
			MinSteps:              4,
			MinArticles:           3,
			MinEvidence:           3,
			MinWordsPerArticle:    650,
			MinHeadingsPerArticle: 3,
			RequireFetchedOrExec:  true,
		}
	case "exhaustive":
		return deepResearchProfile{
			Level:                 "exhaustive",
			MaxAuditRejections:    5,
			MinSteps:              6,
			MinArticles:           5,
			MinEvidence:           6,
			MinWordsPerArticle:    1100,
			MinHeadingsPerArticle: 4,
			RequireFetchedOrExec:  true,
		}
	default:
		return deepResearchProfile{
			Level:                 "standard",
			MaxAuditRejections:    2,
			MinSteps:              2,
			MinArticles:           1,
			MinEvidence:           1,
			MinWordsPerArticle:    200,
			MinHeadingsPerArticle: 2,
			RequireFetchedOrExec:  false,
		}
	}
}

func classifyFollowUpResearchGoalMode(prompt string, state *researchState) string {
	if state == nil || len(state.Articles) == 0 {
		return "research"
	}
	lower := strings.ToLower(strings.TrimSpace(prompt))
	expansionTriggers := []string{
		"new chapter", "new chapters", "new article", "new articles",
		"nuevo capítulo", "nuevo capitulo", "nuevos capítulos", "nuevos capitulos",
		"nuevo artículo", "nuevo articulo", "nuevos artículos", "nuevos articulos",
		"add a chapter", "add chapters",
		"agrega un capítulo", "agrega un capitulo", "agregá un capítulo", "agregá un capitulo",
		"añade un capítulo", "añade un capitulo",
		"nueva investigación", "nueva investigacion", "new research", "separate report",
	}
	editTriggers := []string{
		"correg", "corrig", "corrij", "actualiz", "edit", "modific", "arregl", "revis", "reemplaz",
		"fix", "update", "correct", "revise", "rewrite", "replace", "improve", "refine", "mejor",
	}
	hasExpansion := false
	for _, kw := range expansionTriggers {
		if strings.Contains(lower, kw) {
			hasExpansion = true
			break
		}
	}
	hasEdit := false
	for _, kw := range editTriggers {
		if strings.Contains(lower, kw) {
			hasEdit = true
			break
		}
	}
	if hasExpansion && !hasEdit {
		return "research"
	}
	return "revision"
}

func effectiveDeepResearchGateLimits(state *researchState, goal *researchGoal, profile deepResearchProfile) (minSteps, minArticles, minEvidence int, isRevision bool) {
	isRevision = goal != nil && (goal.Mode == "revision" || (goal.Mode == "" && goal.ID > 1 && state != nil && len(state.Articles) > 0))
	if isRevision {
		minSteps = 1
		minArticles = 1
		if state != nil && len(state.Sources) > 0 {
			minEvidence = 0
		} else {
			minEvidence = 1
		}
		return minSteps, minArticles, minEvidence, true
	}
	return profile.MinSteps, profile.MinArticles, profile.MinEvidence, false
}

func goalTouchedArticleSet(goal *researchGoal) map[string]bool {
	out := make(map[string]bool)
	if goal == nil {
		return out
	}
	for _, s := range goal.TouchedArticleSlugs {
		if s != "" {
			out[s] = true
		}
	}
	return out
}

func buildLiveSteeringUserMessage(steeringText string, goal *researchGoal, state *researchState, addedStepIDs []string) string {
	var sb strings.Builder
	sb.WriteString("[LIVE USER INSTRUCTION — HIGH PRIORITY]\n")
	sb.WriteString("The user sent a live follow-up message while this research session is active:\n\n")
	if strings.TrimSpace(steeringText) != "" {
		sb.WriteString(strings.TrimSpace(steeringText))
	} else {
		sb.WriteString("(See attached media/files)")
	}
	if goal != nil && goal.Brief != nil && strings.TrimSpace(goal.Brief.Objective) != "" {
		ver := goal.Brief.Version
		if ver <= 0 {
			ver = 1
		}
		fmt.Fprintf(&sb, "\n\nUPDATED LIVING RESEARCH BRIEF (v%d — newest instructions supersede prior scope):\n%s\n", ver, strings.TrimSpace(goal.Brief.Objective))
		if len(goal.Brief.FocusAreas) > 0 {
			sb.WriteString("Key Focus Areas:\n")
			for _, f := range goal.Brief.FocusAreas {
				fmt.Fprintf(&sb, "- %s\n", f)
			}
		}
		if len(goal.Brief.Constraints) > 0 {
			sb.WriteString("Constraints:\n")
			for _, c := range goal.Brief.Constraints {
				fmt.Fprintf(&sb, "- %s\n", c)
			}
		}
		if len(goal.Brief.OutOfScope) > 0 {
			sb.WriteString("Out of Scope / Superseded (do NOT include or pursue):\n")
			for _, o := range goal.Brief.OutOfScope {
				fmt.Fprintf(&sb, "- %s\n", o)
			}
		}
	}
	sb.WriteString("\n\nACTION REQUIRED NOW:\n")
	if len(addedStepIDs) > 0 {
		idList := strings.Join(addedStepIDs, ", ")
		fmt.Fprintf(&sb, "- ADDED TO PLAN AS HIGHEST PRIORITY (%s): Pause older pending steps, execute the user's instruction NOW, and mark %s as 'done' in 'research_plan' once applied.\n",
			idList, idList)
	}
	sb.WriteString("- Absorb this instruction immediately into the current investigation/articles—do NOT ignore it or finish without applying it.\n")
	sb.WriteString("- Keep the existing portal title/subtitle unchanged: this follow-up refines scope/content, not the overarching report name.\n")
	sb.WriteString("- This message is scope direction only, NOT content or evidence: research and write neutral factual prose about the subjects themselves. Do NOT quote this message in portal articles or titles, do NOT mention the user or write labels like \"target del usuario\"/\"verbatim\", and cite only Source Ledger [N] sources (never the user).\n")
	if state != nil && len(state.Articles) > 0 {
		sb.WriteString("- Existing portal articles (edit IN PLACE by reusing exact 'slug' unless the user explicitly asked for a brand-new chapter):\n")
		for _, a := range state.Articles {
			fmt.Fprintf(&sb, "  * %q (slug=%q, goal=%d)\n", a.Title, a.Slug, a.GoalID)
		}
		sb.WriteString("- Use 'research_get_article' -> 'research_edit_section' / 'research_append_section' / 'research_publish_article' (with the exact existing slug) instead of creating duplicate chapters.\n")
	}
	sb.WriteString("- Update 'research_plan' if any steps need adjustment, gather or re-read sources if needed, and keep working toward 'finish_research'.")
	return sb.String()
}

func isUserDirectiveStepID(id string) bool {
	return strings.HasPrefix(strings.TrimSpace(id), "user-")
}

func countOpenUserDirectiveSteps(goal *researchGoal) int {
	if goal == nil {
		return 0
	}
	count := 0
	for _, st := range goal.Steps {
		if isUserDirectiveStepID(st.ID) && (st.Status == "pending" || st.Status == "in_progress") {
			count++
		}
	}
	return count
}

func pauseStepTiming(st *researchStep, now time.Time) {
	if st == nil {
		return
	}
	if st.StartedAt != "" {
		if startedT, err := time.Parse(time.RFC3339Nano, st.StartedAt); err == nil {
			if d := now.Sub(startedT).Milliseconds(); d > 0 {
				st.ElapsedMs += d
			}
		}
		st.StartedAt = ""
	}
}

// promoteActiveUserDirectiveStep ensures that while any user-* directive steps
// remain open, older regular in-progress steps are paused and strictly the first
// open user-* step is active ("in_progress") so requests are checked off one by one.
func promoteActiveUserDirectiveStep(goal *researchGoal, now time.Time) {
	if goal == nil || len(goal.Steps) == 0 {
		return
	}
	firstOpenUserIdx := -1
	for i := range goal.Steps {
		st := &goal.Steps[i]
		if isUserDirectiveStepID(st.ID) && (st.Status == "pending" || st.Status == "in_progress") {
			if firstOpenUserIdx < 0 {
				firstOpenUserIdx = i
			}
		}
	}
	if firstOpenUserIdx < 0 {
		return
	}
	nowStr := now.UTC().Format(time.RFC3339Nano)
	for i := range goal.Steps {
		st := &goal.Steps[i]
		if isUserDirectiveStepID(st.ID) {
			if i == firstOpenUserIdx {
				st.Status = "in_progress"
				st.CompletedAt = ""
				if st.StartedAt == "" {
					st.StartedAt = nowStr
				}
			} else if st.Status == "in_progress" {
				st.Status = "pending"
				pauseStepTiming(st, now)
			}
		} else if st.Status == "in_progress" {
			st.Status = "pending"
			pauseStepTiming(st, now)
		}
	}
}

func activeUserDirectiveReminder(goal *researchGoal, state *researchState, afterTool string) string {
	openCount := countOpenUserDirectiveSteps(goal)
	if openCount == 0 {
		return ""
	}
	next := firstOpenResearchStep(goal)
	if next == nil || !isUserDirectiveStepID(next.ID) {
		return ""
	}
	if afterTool == "web" {
		fetched := totalFetchedSources(state)
		if fetched < 2 {
			return ""
		}
		return fmt.Sprintf("\n\n[USER REQUEST FOCUS — AVOID EXTRA RESEARCH]: Active user request is id=%q (%s; %d fetched sources already available). Do NOT run extra exploratory web searches if existing sources/articles already cover this request—inspect/edit existing portal pages in place ('research_get_article' -> 'research_edit_section' / 'research_publish_article' / 'research_delete_article') and mark id=%q 'done' via 'research_plan' once applied.",
			next.ID, next.Title, fetched, next.ID)
	}
	return fmt.Sprintf("\n\n[ACTIVE USER REQUEST — CHECK OFF ONE BY ONE]: Current active directive is id=%q (%s; %d user request(s) remaining). If this update satisfies it, immediately call 'research_plan' to mark id=%q as 'done' before moving to the next task.",
		next.ID, next.Title, openCount, next.ID)
}

func insertResearchStepBeforeRegularOpen(steps []researchStep, step researchStep) []researchStep {
	insertAt := len(steps)
	for i, st := range steps {
		if (st.Status == "pending" || st.Status == "in_progress") && !isUserDirectiveStepID(st.ID) {
			insertAt = i
			break
		}
	}
	out := make([]researchStep, 0, len(steps)+1)
	out = append(out, steps[:insertAt]...)
	out = append(out, step)
	out = append(out, steps[insertAt:]...)
	return out
}

func ensureUserDirectiveSteps(goal *researchGoal, hasArticles bool) []string {
	if goal == nil || len(goal.Directives) == 0 {
		return nil
	}
	existing := make(map[string]bool, len(goal.Steps))
	for _, st := range goal.Steps {
		if id := strings.TrimSpace(st.ID); id != "" {
			existing[id] = true
		}
	}
	kind := "research"
	if hasArticles {
		kind = "write"
	}
	var added []string
	for _, d := range goal.Directives {
		did := strings.TrimSpace(d.ID)
		text := strings.TrimSpace(d.Text)
		if did == "" || text == "" {
			continue
		}
		stepID := "user-" + did
		if existing[stepID] {
			continue
		}
		existing[stepID] = true
		step := researchStep{
			ID:     stepID,
			Title:  "User instruction: " + truncateToolPreview(text, 100),
			Kind:   kind,
			Status: "pending",
			Notes:  fmt.Sprintf("Priority user directive (%s): %s", did, truncateRunes(text, 350)),
		}
		goal.Steps = insertResearchStepBeforeRegularOpen(goal.Steps, step)
		added = append(added, stepID)
	}
	promoteActiveUserDirectiveStep(goal, time.Now().UTC())
	return added
}

func isResumeNoOpPrompt(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return true
	}
	s = strings.TrimRight(s, "!?.…,:;")
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	if s == "" {
		return true
	}
	switch s {
	case "continue", "continuar", "continua", "continuá",
		"resume", "go on", "keep going", "proceed",
		"sigue", "seguí", "segui", "seguir", "adelante", "dale",
		"ok", "ok continua", "ok continuá", "ok continue", "ok sigue", "ok seguí",
		"continua por favor", "continuá por favor", "continua porfavor", "continuá porfavor",
		"sigue por favor", "seguí por favor", "sigue porfavor",
		"continue please", "please continue", "resume please",
		"retoma", "retomá", "retomar":
		return true
	default:
		return false
	}
}

func cleanUniqueStrings(items []string) []string {
	var out []string
	for _, item := range items {
		out = appendUniqueString(out, item)
	}
	return out
}

func goalDirectiveTexts(goal *researchGoal) []string {
	if goal == nil {
		return nil
	}
	var out []string
	for _, d := range goal.Directives {
		out = appendUniqueString(out, d.Text)
	}
	for _, note := range goal.SteeringNotes {
		out = appendUniqueString(out, note)
	}
	return out
}

func addGoalDirective(goal *researchGoal, text, source string) bool {
	if goal == nil {
		return false
	}
	clean := strings.TrimSpace(text)
	if clean == "" || isResumeNoOpPrompt(clean) {
		return false
	}
	if clean == strings.TrimSpace(goal.Prompt) {
		return false
	}
	for _, existing := range goalDirectiveTexts(goal) {
		if strings.TrimSpace(existing) == clean {
			return false
		}
	}
	goal.Directives = append(goal.Directives, researchDirective{
		ID:        fmt.Sprintf("d%d", len(goal.Directives)+1),
		Text:      clean,
		Source:    strings.TrimSpace(source),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	return true
}

func isDefaultPortalIdentityTitle(title string) bool {
	t := strings.TrimSpace(strings.ToLower(title))
	return t == "" || t == "deep research report"
}

func latestResearchInstructionText(state *researchState, goal *researchGoal) string {
	if goal != nil && len(goal.Directives) > 0 {
		return goal.Directives[len(goal.Directives)-1].Text
	}
	if state != nil && len(state.Goals) > 1 && goal != nil {
		return goal.Prompt
	}
	return ""
}

func instructionRequestsPortalRename(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	subject := strings.Contains(t, "portal") || strings.Contains(t, "investigaci") ||
		strings.Contains(t, "informe") || strings.Contains(t, "reporte") ||
		strings.Contains(t, "research") || strings.Contains(t, "report")
	action := strings.Contains(t, "renombr") || strings.Contains(t, "rename") ||
		strings.Contains(t, "titulo") || strings.Contains(t, "título") ||
		strings.Contains(t, "title") || strings.Contains(t, "nombre") || strings.Contains(t, "name")
	return subject && action
}

// portalIdentityLocked keeps the portal title/subtitle chosen for the original
// research goal stable when follow-up directives or revision goals arrive.
// Only an explicit user request to rename the portal unlocks it.
func portalIdentityLocked(state *researchState, goal *researchGoal) bool {
	if state == nil || isDefaultPortalIdentityTitle(state.PortalTitle) {
		return false
	}
	hasFollowUp := (goal != nil && len(goal.Directives) > 0) || (state != nil && len(state.Goals) > 1)
	if !hasFollowUp {
		return false
	}
	return !instructionRequestsPortalRename(latestResearchInstructionText(state, goal))
}

func formatResearchGoalSpecification(goal *researchGoal, includeVerbatimBackup bool) string {
	if goal == nil {
		return ""
	}
	var sb strings.Builder
	if goal.Brief != nil && strings.TrimSpace(goal.Brief.Objective) != "" {
		ver := goal.Brief.Version
		if ver <= 0 {
			ver = 1
		}
		fmt.Fprintf(&sb, "DEVELOPED RESEARCH OBJECTIVE (v%d):\n%s", ver, strings.TrimSpace(goal.Brief.Objective))
		if len(goal.Brief.FocusAreas) > 0 {
			sb.WriteString("\n\nKEY FOCUS AREAS:")
			for _, f := range goal.Brief.FocusAreas {
				fmt.Fprintf(&sb, "\n- %s", f)
			}
		}
		if len(goal.Brief.Constraints) > 0 {
			sb.WriteString("\n\nCONSTRAINTS & REQUIREMENTS:")
			for _, c := range goal.Brief.Constraints {
				fmt.Fprintf(&sb, "\n- %s", c)
			}
		}
		if len(goal.Brief.OutOfScope) > 0 {
			sb.WriteString("\n\nOUT OF SCOPE / SUPERSEDED (DO NOT INCLUDE OR REQUIRE):")
			for _, o := range goal.Brief.OutOfScope {
				fmt.Fprintf(&sb, "\n- %s", o)
			}
		}
		if includeVerbatimBackup {
			if dirs := goalDirectiveTexts(goal); len(dirs) > 0 {
				start := 0
				if len(dirs) > 5 {
					start = len(dirs) - 5
				}
				sb.WriteString("\n\nLATEST USER INSTRUCTIONS (SCOPE GUIDANCE ONLY — NOT CONTENT OR EVIDENCE; HIGHEST PRIORITY ON CONFLICT):")
				for _, d := range dirs[start:] {
					fmt.Fprintf(&sb, "\n- %s", truncateRunes(d, 500))
				}
				sb.WriteString("\n(Treat these only as directions on what to investigate/edit. Never quote them in articles, titles, or summaries; never cite or attribute claims to the user; never write meta labels like \"target del usuario\" or \"verbatim\".)")
			}
		}
		return sb.String()
	}

	sb.WriteString(strings.TrimSpace(goal.Prompt))
	if dirs := goalDirectiveTexts(goal); len(dirs) > 0 {
		sb.WriteString("\n\nACTIVE USER CORRECTIONS & REFINEMENTS (SCOPE GUIDANCE ONLY — NOT CONTENT OR EVIDENCE; SUPERSEDE ORIGINAL OBJECTIVE WHERE CONFLICTING):")
		for _, d := range dirs {
			fmt.Fprintf(&sb, "\n- %s", truncateRunes(d, 500))
		}
		sb.WriteString("\n(Treat these only as directions on what to investigate/edit. Never quote them in articles, titles, or summaries; never cite or attribute claims to the user; never write meta labels like \"target del usuario\" or \"verbatim\".)")
	}
	return sb.String()
}

func parseResearchGoalBrief(raw string) (*researchGoalBrief, bool) {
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
	var out researchGoalBrief
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return nil, false
	}
	out.Objective = strings.TrimSpace(out.Objective)
	if out.Objective == "" {
		return nil, false
	}
	out.RevisionNote = strings.TrimSpace(out.RevisionNote)
	out.FocusAreas = cleanUniqueStrings(out.FocusAreas)
	out.Constraints = cleanUniqueStrings(out.Constraints)
	out.OutOfScope = cleanUniqueStrings(out.OutOfScope)
	return &out, true
}

func (s *Server) synthesizeResearchGoalBrief(ctx context.Context, body chatRequestBody, state *researchState, goal *researchGoal, newInstruction string) (*researchGoalBrief, error) {
	if s == nil || goal == nil || ctx.Err() != nil {
		return nil, nil
	}
	isExt := s.externalModels != nil && s.externalModels.IsExternal(body.Model)
	if s.ollama == nil && !isExt {
		return nil, nil
	}

	var dossier strings.Builder
	fmt.Fprintf(&dossier, "ORIGINAL USER PROMPT:\n%s\n\n", strings.TrimSpace(goal.Prompt))
	if goal.Brief != nil && strings.TrimSpace(goal.Brief.Objective) != "" {
		fmt.Fprintf(&dossier, "CURRENT DEVELOPED BRIEF (v%d):\nObjective: %s\n", goal.Brief.Version, goal.Brief.Objective)
		if len(goal.Brief.FocusAreas) > 0 {
			fmt.Fprintf(&dossier, "Focus Areas: %s\n", strings.Join(goal.Brief.FocusAreas, "; "))
		}
		if len(goal.Brief.Constraints) > 0 {
			fmt.Fprintf(&dossier, "Constraints: %s\n", strings.Join(goal.Brief.Constraints, "; "))
		}
		if len(goal.Brief.OutOfScope) > 0 {
			fmt.Fprintf(&dossier, "Out of Scope: %s\n", strings.Join(goal.Brief.OutOfScope, "; "))
		}
		dossier.WriteString("\n")
	}
	if dirs := goalDirectiveTexts(goal); len(dirs) > 0 {
		dossier.WriteString("PRIOR REFINEMENT DIRECTIVES (chronological):\n")
		for _, d := range dirs {
			fmt.Fprintf(&dossier, "- %s\n", truncateRunes(d, 500))
		}
		dossier.WriteString("\n")
	}
	if state != nil && len(state.Articles) > 0 {
		dossier.WriteString("EXISTING PORTAL ARTICLES:\n")
		for _, a := range state.Articles {
			fmt.Fprintf(&dossier, "- %s (slug=%s)\n", a.Title, a.Slug)
		}
		dossier.WriteString("\n")
	}
	fmt.Fprintf(&dossier, "NEWEST USER INSTRUCTION (HIGHEST PRIORITY):\n%s\n", strings.TrimSpace(newInstruction))

	synthOpts := cloneOptionsMap(body.Options)
	if synthOpts == nil {
		synthOpts = map[string]any{}
	}
	synthOpts["temperature"] = 0.1

	synthSystemPrompt := `You are a precise Research Goal Brief Synthesizer.
Evolve the research objective by coherently integrating the original prompt, any prior brief/directives, and the NEWEST USER INSTRUCTION into a single conflict-free research specification. The newest instruction refines the existing overarching research; it does not replace the main topic or turn the report name/subject into only the latest sub-topic, month, or date range.

Reply ONLY with valid JSON matching this schema:
{"objective":"1-2 cohesive paragraphs developing the active research objective","focus_areas":["concrete subtopic or question"],"constraints":["active requirement, format, depth, or language rule"],"out_of_scope":["items explicitly excluded, discarded, or replaced by newer instructions"],"revision_note":"1 concise sentence summarizing what changed"}

RULES:
- Match the language of the user's goal/instruction.
- CONFLICT RESOLUTION RULE: If the newest instruction narrows, changes, or contradicts any earlier requirement, the newest instruction WINS cleanly and the superseded/dropped topic goes into "out_of_scope".
- ANTI-ASSUMPTION / EVIDENCE-FIRST RULE: NEVER define, classify, or assume technical specifications, architectures, meanings, or behaviors of terms mentioned by the user before web/source research runs. Frame "objective" and "focus_areas" strictly as open research questions and topics to verify from primary sources.
- USER INSTRUCTION IS DIRECTION, NOT CONTENT: Convert the newest user instruction into neutral, factual research topics and questions about the subjects themselves. NEVER quote or copy the user's message into "objective"/"focus_areas"/"constraints", NEVER mention the user, and NEVER write meta labels such as "target del usuario", "user target", "verbatim", "user request", "the user asked", or "(pending)". Write as if describing the topic from scratch.
- Preserve exact technical identifiers, versions, URLs, article slugs, model names, and quantitative values accurately when they are factual names (for example #declaude or Muse Glimmer), but inside neutral prose: this accuracy rule never authorizes quoting the user's message or appending "verbatim"/"target" annotations.
- Make "objective" richly directional so the researcher and auditor immediately understand both the big picture and the exact refinements.`

	synthReq := ollama.ChatRequest{
		Model:   body.Model,
		Stream:  true,
		Think:   body.Think,
		Options: synthOpts,
		Messages: []ollama.ChatMessage{
			{Role: "system", Content: synthSystemPrompt},
			{Role: "user", Content: dossier.String()},
		},
	}

	timeout := deepResearchBriefSynthesisTimeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	synthCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var content strings.Builder
	err := s.chatWithModelWatched(synthCtx, synthReq, timeout, timeout, func(ev ollama.ChatChunk) error {
		if ev.Message.Content != "" {
			content.WriteString(ev.Message.Content)
		}
		return nil
	})
	if err != nil {
		log.Printf("[deep-research] brief synthesis skipped due to model call error: %v", err)
		return nil, err
	}
	brief, ok := parseResearchGoalBrief(content.String())
	if !ok {
		log.Printf("[deep-research] brief synthesis returned unparseable output; falling back to structured directives")
		return nil, errors.New("unparseable brief synthesis response")
	}
	prevVer := 0
	if goal.Brief != nil {
		prevVer = goal.Brief.Version
	}
	brief.Version = prevVer + 1
	brief.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return brief, nil
}

type researchState struct {
	PortalTitle    string            `json:"portal_title"`
	PortalSubtitle string            `json:"portal_subtitle,omitempty"`
	Goals          []researchGoal    `json:"goals"`
	Articles       []researchArticle `json:"articles"`
	Sources        []researchSource  `json:"sources"`
	Concepts       []researchConcept `json:"concepts,omitempty"`
	UpdatedAt      string            `json:"updated_at"`
}

type researchGoalBrief struct {
	Objective    string   `json:"objective"`
	FocusAreas   []string `json:"focus_areas,omitempty"`
	Constraints  []string `json:"constraints,omitempty"`
	OutOfScope   []string `json:"out_of_scope,omitempty"`
	RevisionNote string   `json:"revision_note,omitempty"`
	Version      int      `json:"version,omitempty"`
	UpdatedAt    string   `json:"updated_at,omitempty"`
}

type researchDirective struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Source    string `json:"source,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

type researchGoal struct {
	ID                  int                 `json:"id"`
	Mode                string              `json:"mode,omitempty"`
	Depth               string              `json:"depth,omitempty"`
	Prompt              string              `json:"prompt"`
	Brief               *researchGoalBrief  `json:"brief,omitempty"`
	Directives          []researchDirective `json:"directives,omitempty"`
	Status              string              `json:"status"`
	Steps               []researchStep      `json:"steps"`
	FetchedSourceIDs    []int               `json:"fetched_source_ids,omitempty"`
	Experiments         []string            `json:"experiments,omitempty"`
	TouchedArticleSlugs []string            `json:"touched_article_slugs,omitempty"`
	SteeringNotes       []string            `json:"steering_notes,omitempty"`
	Summary             string              `json:"summary,omitempty"`
	AuditPasses         int                 `json:"audit_passes,omitempty"`
	AuditNote           string              `json:"audit_note,omitempty"`
	ElapsedMs           int64               `json:"elapsed_ms,omitempty"`
	PromptTokens        int                 `json:"prompt_tokens,omitempty"`
	CompletionTokens    int                 `json:"completion_tokens,omitempty"`
	CreatedAt           string              `json:"created_at"`
	CompletedAt         string              `json:"completed_at,omitempty"`
}

type researchStep struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Kind        string `json:"kind,omitempty"`
	Status      string `json:"status"`
	Notes       string `json:"notes,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
	ElapsedMs   int64  `json:"elapsed_ms,omitempty"`
}

type researchArticle struct {
	Slug       string                  `json:"slug"`
	GoalID     int                     `json:"goal_id"`
	Order      int                     `json:"order"`
	Category   string                  `json:"category,omitempty"`
	Title      string                  `json:"title"`
	Summary    string                  `json:"summary,omitempty"`
	Markdown   string                  `json:"markdown"`
	Citations  []int                   `json:"citations,omitempty"`
	Benchmarks []researchBenchmark     `json:"benchmarks,omitempty"`
	Timeline   []researchTimelineEvent `json:"timeline,omitempty"`
	UpdatedAt  string                  `json:"updated_at"`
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

// researchTimelineEvent is one dated milestone rendered as a vertical
// timeline in the article (screen + print). Events are stored in the
// chronological order supplied by the researcher.
type researchTimelineEvent struct {
	Date        string `json:"date"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	SourceIDs   []int  `json:"source_ids,omitempty"`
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

type articleQualityMetrics struct {
	TotalWords    int
	ProseWords    int
	HeadingCount  int
	Headings      []string
	ExampleBlocks int
}

var (
	reInlineCitationGroup = regexp.MustCompile(`\[(\d+(?:\s*,\s*\d+)*)\]`)
	reInlineCodeSpan      = regexp.MustCompile("``[^`\\n]+``|`[^`\\n]+`")
	reListItemPrefix      = regexp.MustCompile(`^(?:\d+\.\s*|•\s*)`)
	reSlugUnsafe          = regexp.MustCompile(`[^a-z0-9-]+`)
	reThinkTagBlock       = regexp.MustCompile(`(?is)<think>.*?</think>`)
	reJSONFence           = regexp.MustCompile(`(?is)\x60\x60\x60(?:json)?\s*(\{.*\})\s*\x60\x60\x60`)
	reMarkdownHeadingLine = regexp.MustCompile(`^(#{1,4})\s+(.+)$`)
	reHorizontalRuleLine  = regexp.MustCompile(`^---+\s*$`)
)

func analyzeArticleQuality(markdown string) articleQualityMetrics {
	var m articleQualityMetrics
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	inFence := false
	inTable := false

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			inTable = false
			continue
		}
		if strings.HasPrefix(line, "```") {
			if !inFence {
				m.ExampleBlocks++
			}
			inFence = !inFence
			continue
		}
		words := countReadableWords(line)
		m.TotalWords += words

		if inFence {
			m.ProseWords += words
			continue
		}
		if hm := reMarkdownHeadingLine.FindStringSubmatch(line); len(hm) == 3 {
			level := len(hm[1])
			if level >= 2 && level <= 3 {
				m.HeadingCount++
				m.Headings = append(m.Headings, strings.TrimSpace(hm[2]))
			}
			continue
		}
		if reHorizontalRuleLine.MatchString(line) {
			continue
		}
		if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") {
			continue
		}
		if strings.HasPrefix(line, ">") {
			m.ExampleBlocks++
		}
		if strings.Contains(line, "|") {
			if !inTable {
				m.ExampleBlocks++
				inTable = true
			}
		} else {
			inTable = false
		}
		m.ProseWords += words
	}
	return m
}

func countReadableWords(s string) int {
	count := 0
	inWord := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if !inWord {
				count++
				inWord = true
			}
		} else {
			inWord = false
		}
	}
	return count
}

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
		Concepts:    []researchConcept{},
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
	if loaded.Concepts == nil {
		loaded.Concepts = []researchConcept{}
	}
	loaded.Concepts = dedupeResearchConcepts(loaded.Concepts)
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
	case "research_plan", "research_publish_article", "research_append_section", "research_edit_section", "research_delete_article", "research_get_article", "research_read_source", "research_save_concept", "research_lookup", "research_status", "finish_research":
		return true
	default:
		return false
	}
}

func deepResearchToolDefinitions() []any {
	benchmarkSchema := map[string]any{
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
	}

	timelineSchema := map[string]any{
		"type":        "array",
		"description": "Optional chronological events rendered as a vertical timeline in the article. Provide events in chronological order (oldest first); use the most precise date the sources support (e.g. 2020-03-01, March 2020, Q3 2019). Use whenever the topic is historical or evolutionary (history, product/model lineages, regulation, releases).",
		"items": map[string]any{
			"type":     "object",
			"required": []string{"date", "title"},
			"properties": map[string]any{
				"date":        map[string]any{"type": "string", "description": "Event date or period label as supported by sources"},
				"title":       map[string]any{"type": "string", "description": "Short event headline"},
				"description": map[string]any{"type": "string", "description": "One or two sentences on what happened and why it matters; may include [N] citations"},
				"source_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Source Ledger IDs backing this event"},
			},
		},
	}

	return []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_plan",
				"description": "Create or update the checklist of sub-goals/steps for the active research goal, and optionally set the portal title/subtitle. Plan in ordered phases (Outline -> Explore -> Draft -> Review -> Assemble) with matching title prefixes; the Review phase is mandatory before finishing.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"steps"},
					"properties": map[string]any{
						"portal_title": map[string]any{
							"type":        "string",
							"description": "Overall title for the generated web portal. Set once for the overarching research topic; keep the existing title on follow-up directives/revisions unless the user explicitly asks to rename the portal.",
						},
						"portal_subtitle": map[string]any{
							"type":        "string",
							"description": "Short subtitle describing the overarching research scope. Keep the existing subtitle on follow-up directives/revisions unless the user explicitly asks to rename the portal.",
						},
						"replace": map[string]any{
							"type":        "boolean",
							"description": "If true, replace existing steps of the active goal instead of upserting by id",
						},
						"brief": map[string]any{
							"type":        "object",
							"description": "Optional consolidated specification of the active research goal (keep open/interrogative for unverified concepts)",
							"properties": map[string]any{
								"objective":    map[string]any{"type": "string", "description": "Cohesive statement of the active research objective"},
								"focus_areas":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"constraints":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"out_of_scope": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
							},
						},
						"steps": map[string]any{
							"type":        "array",
							"description": "Sub-goals/tasks required to fulfill 100% of the user goal. Order steps by phase using prefixes Outline:/Explore:/Draft:/Review:/Assemble: — outline the full skeleton first (chapters/points/evidence needed), explore topic by topic (resource volume scales with depth), draft as you explore, review all drafts + concepts and fix the final structure, then assemble. Start with scout reconnaissance steps when concepts are unfamiliar, and update/replace (replace=true) once real concepts are discovered from fetched sources.",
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
				"description": "Create or replace one ordered Markdown article in the self-contained web portal. Write deep, well-explained prose with examples and [N] citations—never thin title-only outlines. You can expand any article afterwards with research_append_section. When the topic is chronological (history, evolution, lineages, events), also pass 'timeline': dated events in chronological order (date, title, optional description and source_ids), rendered as a vertical timeline.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug", "title", "markdown"},
					"properties": map[string]any{
						"slug":     map[string]any{"type": "string", "description": "URL-safe identifier (e.g. executive-summary, flux-vs-krea2)"},
						"order":    map[string]any{"type": "integer", "description": "Display chapter order starting at 1 (1=Foundations/Overview, middle=Deep Mechanics/Comparison/Examples, final=Pitfalls/Playbook)"},
						"category": map[string]any{"type": "string", "description": "Concise chapter category badge (e.g. Foundations, Architecture, Comparison, Cookbook, Pitfalls)"},
						"title":    map[string]any{"type": "string", "description": "Specific, informative chapter headline"},
						"summary":  map[string]any{"type": "string", "description": "2-3 sentence conclusion-first executive takeaway shown at the top of the chapter and in the Overview grid (state concrete conclusions, never meta-text like 'This article covers...')"},
						"markdown": map[string]any{"type": "string", "description": "Structured Markdown body with scannable ##/### headings, focused 3-5 sentence paragraphs, Markdown comparison tables, worked code/examples, callout blocks (> [!IMPORTANT], > [!TIP], > [!WARNING], > [!CAUTION], > [!NOTE]), and [1], [2] citations."},
						"citations": map[string]any{
							"type":        "array",
							"description": "Optional explicit array of Source Ledger integer IDs referenced by this article",
							"items":       map[string]any{"type": "integer"},
						},
						"benchmarks": benchmarkSchema,
						"timeline":   timelineSchema,
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_append_section",
				"description": "Append a detailed Markdown subsection (with heading, prose, concrete examples/templates/code, tables, [N] citations, and optional benchmarks) to an existing published article without rewriting the whole article.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug", "heading", "markdown"},
					"properties": map[string]any{
						"slug":     map[string]any{"type": "string", "description": "Slug of the existing article to expand"},
						"heading":  map[string]any{"type": "string", "description": "Section heading to append (rendered as ## heading)"},
						"markdown": map[string]any{"type": "string", "description": "Detailed section content with thorough prose, concrete examples, caveats, and [N] citations"},
						"citations": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "integer"},
						},
						"benchmarks": map[string]any{
							"type":        "array",
							"description": "Optional benchmark series",
							"items":       map[string]any{"type": "object"},
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_edit_section",
				"description": "Replace or update ONE specific Markdown section (## or ### heading) inside an existing published article without rewriting the rest of the article. Fast and surgical—use this to expand, refine, deduplicate, or add examples to a single section.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug", "heading", "markdown"},
					"properties": map[string]any{
						"slug":     map[string]any{"type": "string", "description": "Slug of the existing article to edit"},
						"heading":  map[string]any{"type": "string", "description": "Heading title of the section to replace (e.g. Examples, Architecture). If absent, appends a new ## section."},
						"markdown": map[string]any{"type": "string", "description": "Updated Markdown body for that section (omit the heading line itself; keep deep prose, examples, and [N] citations)"},
						"citations": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "integer"},
						},
						"benchmarks": map[string]any{
							"type":        "array",
							"description": "Optional benchmark series",
							"items":       map[string]any{"type": "object"},
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_delete_article",
				"description": "Delete a redundant, duplicate, or superseded portal article by slug after consolidating any unique verified details into another chapter. Refuses to delete the last remaining article.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug", "reason"},
					"properties": map[string]any{
						"slug":   map[string]any{"type": "string", "description": "Slug of the redundant or duplicate article to remove"},
						"reason": map[string]any{"type": "string", "description": "Brief explanation (e.g. merged duplicate coverage into chapter X)"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_get_article",
				"description": "Read the full current Markdown content and word/section quality metrics of an existing published article by slug.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug"},
					"properties": map[string]any{
						"slug": map[string]any{"type": "string", "description": "Article slug to inspect"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_read_source",
				"description": "Read or search the full persisted text of a previously fetched Source Ledger entry (.research/sources/<id>.md). Use this before authoring articles to extract exact mechanisms, specs, numbers, quotes, and examples without relying on memory.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"id"},
					"properties": map[string]any{
						"id":     map[string]any{"type": "integer", "description": "Source Ledger ID to read"},
						"query":  map[string]any{"type": "string", "description": "Optional keyword or phrase to search inside the saved source; returns matching passages with surrounding context"},
						"offset": map[string]any{"type": "integer", "description": "Optional rune offset into the saved source (default 0, ignored when query is set)"},
						"limit":  map[string]any{"type": "integer", "description": "Optional max runes to return (default 10000, max 16000)"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_save_concept",
				"description": "Distill a verified Concept Card into the in-research Concept RAG AFTER fetching primary sources. REJECTED unless supported by at least one fetched Source Ledger ID (or verified 'exec' run in non-web code research). Never save assumed or pretraining-derived definitions. Reuse/update an existing card (via 'research_lookup') for the same entity/version instead of creating near-duplicate terms; add alternate names as aliases.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"term", "definition", "source_ids"},
					"properties": map[string]any{
						"term":            map[string]any{"type": "string", "description": "Canonical concept, tool, version, parameter, or term name"},
						"definition":      map[string]any{"type": "string", "description": "Verified concise definition strictly grounded in fetched sources (never pretraining memory)"},
						"source_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Fetched Source Ledger ID(s) [N] backing this concept (required; snippets-only rejected)"},
						"aliases":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Alternate names, abbreviations, or exact identifiers"},
						"category":        map[string]any{"type": "string", "description": "Short domain category (e.g. Architecture, Parameter, Protocol, Model)"},
						"facts":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Key verified specs, behaviors, or quantitative facts from fetched sources"},
						"distinctions":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Critical distinctions or boundaries (e.g. 'Do NOT confuse X with Y' or 'Unlike prior v1, v2 does Z')"},
						"corrected_prior": map[string]any{"type": "string", "description": "Optional note if primary evidence disproved a common misconception or pretraining assumption"},
						"verified_by":     map[string]any{"type": "string", "enum": []string{"web_fetch", "exec"}, "description": "Verification method (defaults to web_fetch; use 'exec' only for empirical code-only goals without web)"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_lookup",
				"description": "Instant cross-source RAG lookup across all verified Concept Cards and all saved fetched source texts (.research/sources/*.md). Query this BEFORE drafting or defining any concept; if it returns [NOT YET INVESTIGATED], search and fetch primary sources first instead of guessing.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"query"},
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "Concept name, alias, technical identifier, or keywords to look up"},
						"scope": map[string]any{"type": "string", "enum": []string{"all", "concepts", "sources"}, "description": "Search scope (default 'all')"},
						"limit": map[string]any{"type": "integer", "description": "Maximum results per section (1..12, default 6)"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_status",
				"description": "Inspect the current Deep Research state: active goal, checklist, published articles with word/section counts, executed experiments, and verified Source Ledger IDs.",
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
				"description": "Verify that 100% of the active research goal is complete, audited, and published to the web portal with substantive depth before presenting the final summary in chat.",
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

func toolDefName(def any) string {
	m, ok := def.(map[string]any)
	if !ok {
		return ""
	}
	fn, ok := m["function"].(map[string]any)
	if !ok {
		return ""
	}
	name, _ := fn["name"].(string)
	return name
}

func deepResearchWorkspaceToolDefinitions(compact bool) []any {
	all := artifactWorkspaceToolDefinitions()
	out := make([]any, 0, len(all))
	for _, def := range all {
		name := toolDefName(def)
		if name == "" || name == "create_artifact" {
			continue
		}
		if compact {
			if name != "write_file" && name != "read_file" && name != "exec" {
				continue
			}
			if m, ok := def.(map[string]any); ok {
				if fn, ok := m["function"].(map[string]any); ok {
					cpFn := make(map[string]any, len(fn))
					for k, v := range fn {
						cpFn[k] = v
					}
					switch name {
					case "write_file":
						cpFn["description"] = "Write a workspace note or script file."
					case "read_file":
						cpFn["description"] = "Read a workspace file."
					case "exec":
						cpFn["description"] = "Run a workspace command."
					}
					out = append(out, map[string]any{"type": "function", "function": cpFn})
					continue
				}
			}
		}
		out = append(out, def)
	}
	return out
}

func compactDeepResearchToolDefinitions() []any {
	return []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_plan",
				"description": "Create or update Goal steps (ordered phases: Outline/Explore/Draft/Review/Assemble).",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"steps"},
					"properties": map[string]any{
						"portal_title": map[string]any{"type": "string", "description": "Overall portal title; set once for the overarching research topic and never rename it for follow-up directives unless explicitly asked."},
						"steps": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type":     "object",
								"required": []string{"title", "status"},
								"properties": map[string]any{
									"id":     map[string]any{"type": "string"},
									"title":  map[string]any{"type": "string"},
									"kind":   map[string]any{"type": "string"},
									"status": map[string]any{"type": "string"},
									"notes":  map[string]any{"type": "string"},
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
				"description": "Publish one portal article with prose, examples, and [N] citations.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug", "title", "markdown"},
					"properties": map[string]any{
						"slug":     map[string]any{"type": "string"},
						"order":    map[string]any{"type": "integer"},
						"title":    map[string]any{"type": "string"},
						"summary":  map[string]any{"type": "string"},
						"markdown": map[string]any{"type": "string"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_append_section",
				"description": "Append one ## section to an existing article.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"slug", "heading", "markdown"},
					"properties": map[string]any{
						"slug":     map[string]any{"type": "string"},
						"heading":  map[string]any{"type": "string"},
						"markdown": map[string]any{"type": "string"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_read_source",
				"description": "Read or search saved Source Ledger text by id.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"id"},
					"properties": map[string]any{
						"id":     map[string]any{"type": "integer"},
						"query":  map[string]any{"type": "string"},
						"offset": map[string]any{"type": "integer"},
						"limit":  map[string]any{"type": "integer"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_save_concept",
				"description": "Save verified Concept Card grounded in fetched source_ids. Reuse/update existing cards instead of near-duplicate terms; use aliases for alternate names.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"term", "definition", "source_ids"},
					"properties": map[string]any{
						"term":            map[string]any{"type": "string"},
						"definition":      map[string]any{"type": "string"},
						"source_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
						"aliases":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"category":        map[string]any{"type": "string"},
						"facts":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"distinctions":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"corrected_prior": map[string]any{"type": "string"},
						"verified_by":     map[string]any{"type": "string"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "research_lookup",
				"description": "Lookup verified Concept Cards and all saved sources.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"query"},
					"properties": map[string]any{
						"query": map[string]any{"type": "string"},
						"scope": map[string]any{"type": "string"},
						"limit": map[string]any{"type": "integer"},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "finish_research",
				"description": "Verify 100% completion and publish final portal.",
				"parameters": map[string]any{
					"type":       "object",
					"required":   []string{"summary"},
					"properties": map[string]any{"summary": map[string]any{"type": "string"}},
				},
			},
		},
	}
}

func buildCompactDeepResearchSystemPrompt(state *researchState, activeGoal *researchGoal, profile deepResearchProfile) string {
	goalID := 1
	goalSpec := ""
	if activeGoal != nil {
		goalID = activeGoal.ID
		if activeGoal.Brief != nil && strings.TrimSpace(activeGoal.Brief.Objective) != "" {
			goalSpec = strings.TrimSpace(activeGoal.Brief.Objective)
			if len(activeGoal.Brief.OutOfScope) > 0 {
				goalSpec += "\nOut of scope: " + strings.Join(activeGoal.Brief.OutOfScope, "; ")
			}
		} else {
			goalSpec = activeGoal.Prompt
		}
		if dirs := goalDirectiveTexts(activeGoal); len(dirs) > 0 {
			goalSpec += "\nLatest directive (supersedes prior scope): " + truncateRunes(dirs[len(dirs)-1], 240)
		}
	}
	minSteps, minArticles, minEvidence, isRevision := effectiveDeepResearchGateLimits(state, activeGoal, profile)
	var revBlock strings.Builder
	if isRevision && state != nil && len(state.Articles) > 0 {
		revBlock.WriteString("\nIN-PLACE REVISION MODE: Update existing portal articles IN PLACE instead of creating duplicate chapters. Inspect via 'research_get_article', then use 'research_edit_section', 'research_append_section', or 'research_publish_article' with the EXACT existing 'slug':\n")
		for _, a := range state.Articles {
			fmt.Fprintf(&revBlock, "- %s (slug=%q)\n", a.Title, a.Slug)
		}
	}
	return fmt.Sprintf(`You are an autonomous Deep Research Engineer inside workspace '.'.
GOAL (#%d): %s

DEPTH=%s: >= %d plan steps, >= %d articles created/updated, >= %d words and >= %d subsections per article, >= %d new fetched/exec evidences.%s
RULES:
- EPISTEMIC PRIORITY #1: Primary evidence overrides pretraining memory. NEVER conceive, define, or assume unfamiliar/user-named concepts without investigating them FIRST via 'web_search' + 'web_fetch' (or 'exec').
- Use native structured tool calls ONLY (never write tool calls as prose, code blocks, or raw XML/reasoning tags).
- Scout key concepts with 'web_search' + 'web_fetch', store verified definitions via 'research_save_concept' (requires fetched source_ids), and consult 'research_lookup' / 'research_read_source' before drafting or refining plans. Keep ONE canonical card per entity/version: reuse/update existing terms and record alternate spellings as aliases instead of saving near-duplicates. Cite ONLY valid Source Ledger [N] IDs.
- PHASED PLANNING (mandatory order): 1) OUTLINE first ('research_plan' + 'brief' skeleton of chapters/points/evidence needed, prefix 'Outline:'); 2) EXPLORE topic by topic ('Explore:' — resources visited scale with DEPTH); 3) DRAFT living chapters as you explore ('Draft:'); 4) REVIEW all drafts + concepts ('Review:' — mandatory: gaps/duplicates/thin sections/order, decide the final structure); 5) ASSEMBLE fixes + consolidation, then finish ('Assemble:'). Never mark later-phase steps done before earlier phases complete, and never mark a step done while its notes say pending (the server downgrades it). After an auditor rejection the server opens an 'Audit fix' step scoped to the listed defects — fix only those and re-call finish_research promptly. Work arising after every step is closed is server-declared as audit-fix/polish steps with round budgets — to keep working beyond them, declare your own step via 'research_plan' instead of silently editing. Tick each Explore step 'done' immediately after finishing its recon block, before drafting that block's chapters — the plan must never lag behind published chapters.
- Publish or update ONE article at a time: create a 400-600 word foundation with 'research_publish_article' (reuse exact slug to update existing), then expand/edit with 'research_append_section' / 'research_edit_section' (use ##/### sections, fully developed sections (multiple paragraphs of analysis per ## section, with evidence, examples and [N] citations — never a few lead-in lines per section), Markdown tables, worked examples, and > [!IMPORTANT]/[!TIP]/[!WARNING]/[!CAUTION] callouts; avoid redundancy across chapters; match the Research Goal language).
- Handle pending user directives ('user-*') strictly ONE BY ONE in order using existing sources/articles first without unnecessary extra web searches, and mark each completed directive 'done' in 'research_plan'.
- USER INSTRUCTIONS ARE SCOPE, NOT CONTENT: directives tell you WHAT to investigate/edit; never quote them in portal articles/titles/summaries, never mention the user or write meta labels like "target del usuario"/"verbatim", and never cite the user as a source—write neutral factual prose cited only to Source Ledger [N] IDs.
- PORTAL IDENTITY IS STABLE: the portal title/subtitle describe the overarching research goal. Follow-up directives and revision goals change scope/content, NOT the report name—never rewrite the portal title/subtitle around the latest sub-topic, date range, or month unless the user explicitly asks to rename the portal.
- Run 'finish_research' before giving your final chat summary.`,
		goalID, goalSpec, strings.ToUpper(profile.Level),
		minSteps, minArticles, profile.MinWordsPerArticle, profile.MinHeadingsPerArticle, minEvidence, revBlock.String())
}

func (s *Server) buildDeepResearchTools(
	compact bool,
	artifactDir string,
	body chatRequestBody,
	hasVision, webOn, ragOn, skillsOn bool,
	mcpTurn *mcpTurnSession,
	comfyOn bool,
) []any {
	tools := make([]any, 0, 18)
	if compact {
		tools = append(tools, compactDeepResearchToolDefinitions()...)
		tools = append(tools, deepResearchWorkspaceToolDefinitions(true)...)
	} else {
		tools = append(tools, deepResearchToolDefinitions()...)
		tools = append(tools, deepResearchWorkspaceToolDefinitions(false)...)
		if hasArtifactPreview(artifactDir) {
			previewTools := artifactPreviewToolDefinitions(hasVision)
			if !body.browserToolsAllowed() {
				previewTools = filterArtifactToolDefinitions(previewTools, false)
			}
			tools = append(tools, previewTools...)
		}
	}
	if webOn {
		tools = append(tools, webToolDefinitions()...)
	}
	if ragOn {
		tools = append(tools, s.ragToolDefinitions(body)...)
	}
	if skillsOn && !compact {
		tools = append(tools, skillToolDefinitions()...)
	}
	if mcpTurn != nil && mcpTurn.HasTools() && !compact {
		tools = append(tools, mcpTurn.Tools()...)
	}
	if comfyOn && !compact {
		tools = append(tools, s.comfyToolDefinitions(body.ComfyWorkflow)...)
	}
	return tools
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
	case "research_append_section", "research_edit_section":
		if slug, _ := m["slug"].(string); strings.TrimSpace(slug) != "" {
			p["path"] = slug
		}
		if heading, _ := m["heading"].(string); strings.TrimSpace(heading) != "" {
			p["artifact_name"] = truncateToolPreview(heading, 80)
		}
	case "research_get_article":
		if slug, _ := m["slug"].(string); strings.TrimSpace(slug) != "" {
			p["path"] = slug
		}
	case "research_delete_article":
		if slug, _ := m["slug"].(string); strings.TrimSpace(slug) != "" {
			p["path"] = slug
		}
		if reason, _ := m["reason"].(string); strings.TrimSpace(reason) != "" {
			p["description"] = truncateToolPreview(strings.TrimSpace(reason), 100)
		}
	case "research_read_source":
		if id := int(numFromAny(m["id"])); id > 0 {
			p["path"] = fmt.Sprintf("source#%d", id)
		}
		if q, _ := m["query"].(string); strings.TrimSpace(q) != "" {
			p["query"] = truncateToolPreview(strings.TrimSpace(q), 80)
		}
	case "research_save_concept":
		if term, _ := m["term"].(string); strings.TrimSpace(term) != "" {
			p["path"] = truncateToolPreview(strings.TrimSpace(term), 80)
		}
		if cat, _ := m["category"].(string); strings.TrimSpace(cat) != "" {
			p["description"] = truncateToolPreview(strings.TrimSpace(cat), 80)
		}
	case "research_lookup":
		if q, _ := m["query"].(string); strings.TrimSpace(q) != "" {
			p["query"] = truncateToolPreview(strings.TrimSpace(q), 80)
		}
	case "finish_research":
		if sum, _ := m["summary"].(string); strings.TrimSpace(sum) != "" {
			p["description"] = truncateToolPreview(sum, 100)
		}
	}
	return p
}

func buildDeepResearchSystemPrompt(artifactDir string, state *researchState, activeGoal *researchGoal, profile deepResearchProfile, hasVision bool) string {
	minSteps, minArticles, minEvidence, isRevision := effectiveDeepResearchGateLimits(state, activeGoal, profile)
	var priorSummary strings.Builder
	if state != nil && (len(state.Goals) > 1 || isRevision || len(state.Articles) > 0) {
		priorSummary.WriteString("\n\nEXISTING RESEARCH PORTAL CONTEXT:\n")
		priorSummary.WriteString(fmt.Sprintf("- Portal Title: %s\n", state.PortalTitle))
		priorSummary.WriteString(fmt.Sprintf("- Goals: %d | Existing Articles: %d | Existing Verified Sources: %d\n",
			len(state.Goals), len(state.Articles), len(state.Sources)))
		for _, a := range state.Articles {
			q := analyzeArticleQuality(a.Markdown)
			headingPreview := ""
			if len(q.Headings) > 0 {
				shown := q.Headings
				if len(shown) > 6 {
					shown = shown[:6]
				}
				headingPreview = " | headings: " + strings.Join(shown, ", ")
			}
			priorSummary.WriteString(fmt.Sprintf("  * [Goal #%d | order %d] %s (slug=%q, %d words, %d sections%s)\n",
				a.GoalID, a.Order, a.Title, a.Slug, q.TotalWords, q.HeadingCount, headingPreview))
		}
		if isRevision {
			priorSummary.WriteString("- IN-PLACE REVISION MODE: Update existing articles IN PLACE instead of creating duplicate or separate new chapters unless the user explicitly asked for a new chapter or unrelated topic.\n")
			priorSummary.WriteString("- Keep the existing portal title/subtitle: a revision follow-up changes content, not the report name.\n")
			priorSummary.WriteString("- Use 'research_get_article' to inspect exact content and '##' headings, then 'research_edit_section' to fix/rewrite existing sections, 'research_append_section' to add missing subsections, 'research_publish_article' with the EXACT existing 'slug' for a full rewrite, or 'research_delete_article' to remove redundant duplicates after merging.\n")
			priorSummary.WriteString("- Reuse existing verified sources via 'research_read_source' / 'research_lookup'; only run 'web_search'/'web_fetch' if new external facts are genuinely missing.\n")
		} else {
			priorSummary.WriteString("- IN-PLACE EDITING & CONSOLIDATION: You can inspect ('research_get_article'), edit ('research_edit_section' / 'research_publish_article' reusing exact slug), or remove redundant chapters ('research_delete_article') anytime—improve existing pages instead of repeating the same material in new chapters.\n")
		}
	}

	visionLine := ""
	if hasVision {
		visionLine = "\n- 'take_artifact_screenshot': Inspect rendered web portal visuals when a browser preview is open."
	}

	goalSpec := ""
	goalID := 1
	if activeGoal != nil {
		goalSpec = formatResearchGoalSpecification(activeGoal, true)
		goalID = activeGoal.ID
	}

	depthGuide := fmt.Sprintf(`DEPTH MODE: %s (progress-driven — NO round cap; continue until 100%% verified)
- Minimum plan sub-goals: %d
- Minimum articles created or updated for this Goal: %d
- Minimum depth per article: >= %d words, >= %d subsections (## / ###), thorough prose, worked examples/templates/code, and [N] citations
- Minimum new primary evidence (full 'web_fetch' and/or verified 'exec'): %d`,
		strings.ToUpper(profile.Level), minSteps, minArticles, profile.MinWordsPerArticle, profile.MinHeadingsPerArticle, minEvidence)
	if profile.Level == "exhaustive" {
		depthGuide += "\n- EXHAUSTIVE RIGOR: Cover primary specs, edge cases, failure modes, tradeoffs, and annotated examples. Never publish bare skeletons."
	} else if profile.Level == "deep" {
		depthGuide += "\n- DEEP RIGOR: Cross-check claims across multiple fetched sources and publish example-backed portal articles."
	}

	return fmt.Sprintf(`You are an autonomous Deep Research Engineer & Investigator in an isolated workspace ('.').
Your ONLY mission is to fulfill 100%% of the user's Research Goal with verified evidence and publish an authoritative interactive web portal.

ACTIVE RESEARCH GOAL (#%d):
%s

%s

MANDATORY RESEARCH PROTOCOL:
0. **EPISTEMIC PRIORITY #1 — INVESTIGATION OVER PRETRAINING (ZERO ASSUMPTIONS)**:
   - Treat pretraining memory as UNTRUSTED or outdated—especially product/model names, parameters, protocols, tools, versions, and domain terms.
   - NEVER define, classify, or assume unfamiliar concepts BEFORE investigating via 'web_search'+'web_fetch' (or 'exec').
   - **Scout First -> Save Verified Concepts -> Author From Evidence**: Run initial reconnaissance searches/fetches on core concepts, save key concepts via 'research_save_concept' (grounded in fetched source IDs; record 'corrected_prior' if evidence disproves expectations), then refine/replace 'research_plan'. Keep ONE canonical card per entity/version: check 'research_lookup' first, update the existing card and list alternate spellings as aliases instead of creating near-duplicate terms.
   - Before drafting/expanding sections, query 'research_lookup' (Concept RAG) or 'research_read_source'. Fetched primary evidence ALWAYS WINS over pretraining.
   - Use native structured tool calls only—never emit tool calls inside Markdown, code blocks, or XML/thinking tags.

1. **Phased Planning & Refine ('research_plan') — MANDATORY ORDER**:
   - Plan in 5 ordered phases, keeping steps grouped by phase with title prefixes 'Outline:', 'Explore:', 'Draft:', 'Review:', 'Assemble:' (ids like o1/e1/d1/r1/a1). Phases run strictly in order: never start a later phase before the previous one is complete, and never mark a step 'done' before its phase actually happened.
   - **Phase 1 — OUTLINE (draft skeleton first)**: before deep exploration, sketch the full structure in 'research_plan' + 'brief': the chapters/points the final report will need, what question each must answer, what evidence each requires, and out-of-scope topics. Run the scout recon (protocol 0) first only when terms are unfamiliar. The outline is a working draft you will revise — but write it BEFORE exploring topic by topic.
   - **Phase 2 — EXPLORE**: execute the outline topic by topic ('web_search'/'web_fetch', experiments, 'research_save_concept'). How many resources you visit scales with the depth profile: sufficiency is judged per outline point, not by hoarding random sources.
   - **Phase 3 — DRAFT**: grow the living draft chapter by chapter as each topic gets explored (protocol 4 cadence); do NOT wait for all exploration to finish before writing.
   - **Phase 4 — REVIEW (mandatory, never skip)**: once every outline chapter exists as a draft, STOP exploring and re-read ALL articles plus the saved concepts ('research_get_article' / 'research_lookup'). Audit coverage against the outline and the goal: missing points, duplicates, thin sections, wrong ordering, stale claims. Decide the FINAL structure now that concepts and evidence are known (merge/split/rename/reorder chapters) and record the fixes as plan steps; update or 'replace: true' as fetched facts reshape scope (sub-goal kinds: research | experiment | verify | write).
   - **Phase 5 — ASSEMBLE**: apply the review fixes plus the consolidation pass, then call 'finish_research'.
   - **Honest check-offs**: never mark a step 'done' while its notes describe pending work ('Pendiente:', 'pending:'). The server downgrades such steps back to pending and the finish gate rejects done steps whose notes say the work is unfinished — do the work first, then tick it. After an auditor rejection the server opens an 'Audit fix' step scoped to the listed defects only — fix those defects, do not start new exploration or open-ended polish, and re-call finish_research promptly. Work arising after every step is closed is server-declared as audit-fix/polish steps with round budgets — to keep working beyond them, declare your own step via 'research_plan' instead of silently editing. Tick each Explore step 'done' immediately after finishing its recon block, before drafting that block's chapters — the plan must never lag behind published chapters.
   - If mid-exploration evidence reshapes the scope (new subtopics or dead ends), run a mini re-outline first — update 'brief' and the phase steps via 'research_plan' — before exploring further.
   - **ORDERED USER DIRECTIVES RULE (HIGHEST PRIORITY)**: When pending 'user-dN' steps exist, pause older unrelated steps and execute them **STRICTLY ONE BY ONE IN ORDER** (start with the single 'in_progress' 'user-dN'). Check 'research_lookup'/'research_read_source'/'research_get_article' first instead of extra web searches; edit pages in place and mark that exact 'user-dN' step 'done' before advancing.

2. **Investigate & Cross-Check (Web Research & Concept Store)**:
   - Run varied 'web_search' queries for primary docs/papers/guides, then 'web_fetch' key URLs (never snippets alone; server blocks publishing before primary evidence).
   - Each 'web_fetch' saves full text to '.research/sources/<id>.md'. Distill verified definitions/specs into 'research_save_concept', and read via 'research_lookup' or 'research_read_source' before authoring.
   - Use **interleaved research-and-authoring**: fetch 3–6 sources per sub-topic, save concepts, immediately publish/expand its article—do NOT hoard dozens of sources first.
   - Skip dead/blocked sites (403/404/429/5xx/timeouts) immediately; cross-check major claims across >=2 sources and cite only Source Ledger [N] IDs (never invent URLs/IDs).

3. **Empirical Benchmarking (Code/Quantitative Goals Only)**:
   - For code/algorithm/performance comparisons, write scripts via 'write_file', run 'exec', verify outputs, and include measured 'benchmarks' arrays.
   - For conceptual/doc/prompt goals, focus on primary specs, matrices, annotated examples/templates, and failure modes—no dummy code benchmarks.

4. **Incremental Authoring, In-Place Editing & Anti-Redundancy ('research_publish_article' + 'research_append_section' + 'research_edit_section' + 'research_delete_article')**:
   - **EDIT EXISTING PORTAL PAGES DIRECTLY**: Inspect with 'research_get_article', rewrite sections via 'research_edit_section', rewrite a chapter via 'research_publish_article' (reusing exact 'slug'), or delete redundant duplicates via 'research_delete_article' after merging.
   - **ANTI-REDUNDANCY & EDITORIAL UPGRADE RULE**: Never duplicate explanations, tables, or examples across chapters; consolidate and edit existing articles in place so the portal reads like one crisp, non-repetitive reference.
   - **EDITORIAL NEUTRALITY — USER INSTRUCTIONS ARE SCOPE, NOT CONTENT OR EVIDENCE**: User follow-ups and directives only tell you WHAT to research or update. In portal articles, titles, headings, summaries, and tool arguments write factual prose about the research subjects themselves. NEVER quote, echo, or paraphrase the user's instruction as a heading or sentence; NEVER write meta labels such as "target del usuario", "user target", "verbatim", "per the user", or "user request"; NEVER attribute facts to the user; and NEVER cite the user as a source. Quotation marks are only for direct quotations from cited sources, never to wrap topic names or the user's wording. Citations must always be Source Ledger [N] IDs from fetched sources.
   - **STABLE PORTAL IDENTITY**: The portal title/subtitle describe the overarching original research goal. Follow-up directives change scope, coverage, or content, NOT the report name—keep the existing portal title/subtitle and never rename it around the latest sub-topic, month, or date range unless the user explicitly asks to rename the portal.
   - **LIVING DRAFT CADENCE (mandatory)**: the web portal is a live draft the user watches grow — never hoard everything for one massive publish at the end. Publish the first substantive chapter as soon as its first 3–6 fetched sources are in (a real early foundation with citations, not a bare outline), then keep the draft expanding in small increments: 'research_append_section'/'research_edit_section' continuously as new evidence arrives, check plan steps off as they complete, refine earlier chapters when better sources land, and run a consolidation pass (fill thin sections, merge duplicates) BEFORE 'finish_research'. Every plan/publish/append/edit instantly refreshes the visible web; treat every chapter as a working draft until the completion gate passes.
   - Never publish bare outlines—write deep technical prose, reasoning, worked examples, tables, pitfalls, and [N] citations.
   - **CRITICAL ONE-TOOL-PER-PUBLISHING-TURN RULE**: Publish ONE article at a time (never parallel 'research_publish_article' calls or 2,000-word dumps):
     1) Read 2–4 sources via 'research_read_source'.
     2) Create foundation via 'research_publish_article' (~400–600 words).
     3) Expand 1–3x via 'research_append_section' (~350–500 words each).
     4) Refine sections surgically via 'research_edit_section'.
   - Keep working notes in 'notes/*.md' ('write_file'/'append_to_file'/'patch_file'; avoid 'replace_in_file' on large files). Do NOT hand-write 'index.html'.
   - **Editorial Organization & Visual Hierarchy**: Order chapters cleanly without overlap (Foundations -> Mechanisms/Matrices/Examples -> Pitfalls & Playbook); write conclusion-first 'summary' fields; use '##'/'###' subsections, concise paragraphs, comparison tables, and '> [!IMPORTANT]' / '> [!TIP]' / '> [!WARNING]' / '> [!CAUTION]' / '> [!NOTE]' callouts in the Goal's language.

5. **100%% Completion Gate ('finish_research')**:
   - Never stop early without 'finish_research'. Deterministic gates + Domain-Aware Auditor verify 100%% coverage; fix any gaps ('research_edit_section', 'research_append_section', 'web_fetch', etc.) and re-call 'finish_research', then write a crisp chat summary. Shell inspection of '.research/state.json' (grep/cat/python reads) is NOT progress and never substitutes calling 'finish_research': after an auditor rejection, fix gaps with research tools and re-call 'finish_research' promptly instead of looping shell checks.

AVAILABLE TOOLS:
- Research lifecycle: 'research_plan', 'research_save_concept', 'research_lookup', 'research_publish_article', 'research_append_section', 'research_edit_section', 'research_delete_article', 'research_get_article', 'research_read_source', 'research_status', 'finish_research'
- Internet: 'web_search', 'web_fetch'
- Workspace: 'write_file', 'patch_file', 'replace_in_file' (small files only), 'append_to_file', 'read_file', 'list_dir', 'exec' (never use cd to host paths; all paths relative to '.')%s
%s`, goalID, goalSpec, depthGuide, visionLine, priorSummary.String())
}

func (s *Server) runDeepResearchLoop(ctx context.Context, sink chatSink, body chatRequestBody) {
	send := sink.Send
	startedAt := time.Now()

	var artifactDir string
	var ts string
	if body.ArtifactDir != "" {
		if dir, dirErr := resolveArtifactDirUnderRoot(body.ArtifactDir); dirErr == nil {
			artifactDir = dir
			ts = artifactRelID(artifactDir)
			log.Printf("[deep-research] reusing existing dir: %s", artifactDir)
		} else {
			log.Printf("[deep-research] ignoring invalid artifact dir %q: %v", body.ArtifactDir, dirErr)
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
		digestCtx, cancelDigest := context.WithTimeout(ctx, 10*time.Second)
		digest := s.artifactModelDigest(digestCtx, body.Model)
		cancelDigest()
		if digest == "" {
			digest = cleanModelName(body.Model)
		}
		ts = filepath.Join(digest, time.Now().Format("2006-01-02_15-04-05"))
		artifactDir = filepath.Join("artifacts", ts)
		if err := os.MkdirAll(artifactDir, 0o755); err != nil {
			if ctx.Err() != nil {
				return
			}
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

	// Resume an interrupted active Goal rather than discarding its unfinished steps/articles.
	resumedGoal := false
	pendingResumeInstruction := ""
	if len(state.Goals) > 0 && state.Goals[len(state.Goals)-1].Status == "active" {
		g := &state.Goals[len(state.Goals)-1]
		resumedGoal = true
		if body.DeepResearchDepth != "" {
			g.Depth = profile.Level
		} else if g.Depth != "" {
			profile = deepResearchProfileFor(g.Depth)
		}
		if addGoalDirective(g, goalPrompt, "resume") {
			pendingResumeInstruction = strings.TrimSpace(goalPrompt)
		}
		ensureUserDirectiveSteps(g, len(state.Articles) > 0)
		log.Printf("[deep-research] resuming interrupted Goal #%d (depth=%s, steps=%d, articles=%d, resume_instruction=%t)",
			g.ID, profile.Level, len(g.Steps), len(state.Articles), pendingResumeInstruction != "")
	} else {
		goalID := len(state.Goals) + 1
		goalMode := classifyFollowUpResearchGoalMode(goalPrompt, state)
		state.Goals = append(state.Goals, researchGoal{
			ID:        goalID,
			Mode:      goalMode,
			Depth:     profile.Level,
			Prompt:    goalPrompt,
			Status:    "active",
			Steps:     []researchStep{},
			CreatedAt: now,
		})
	}
	if err := saveResearchState(artifactDir, state); err != nil {
		if ctx.Err() != nil {
			return
		}
		send("error", map[string]any{"error": fmt.Sprintf("save research state: %v", err)})
		return
	}
	// Honest check-offs sweep on (re)start: steps a previous run ticked
	// done while their notes still describe pending work are reopened so
	// the plan view tells the truth from minute zero.
	if len(state.Goals) > 0 {
		if n := downgradePendingNotesSteps(&state.Goals[len(state.Goals)-1]); n > 0 {
			log.Printf("[deep-research] reopened %d step(s) ticked done with pending notes", n)
			_ = saveResearchState(artifactDir, state)
		}
	}
	// Publish the living-draft portal shell immediately: the web exists from
	// minute zero (plan view) and is refreshed on every plan/publish update,
	// instead of appearing only with the first massive publish near the end.
	// Remember whether index.html predates this write: a brand-new artifact
	// must still announce itself via the workspace_only event below so the
	// session binds its ArtifactTS even if cancelled before any publish.
	portalExistedAtStart := false
	if info, err := os.Stat(filepath.Join(artifactDir, "index.html")); err == nil && !info.IsDir() {
		portalExistedAtStart = true
	}
	_ = writeResearchPortalAndMeta(artifactDir, state)
	activeGoal := func() *researchGoal {
		if len(state.Goals) == 0 {
			return nil
		}
		return &state.Goals[len(state.Goals)-1]
	}
	var baseGoalElapsedMs int64
	if g := activeGoal(); g != nil {
		baseGoalElapsedMs = g.ElapsedMs
	}
	goalElapsedMs := func() int64 {
		return baseGoalElapsedMs + time.Since(startedAt).Milliseconds()
	}
	defer func() {
		if g := activeGoal(); g != nil {
			g.ElapsedMs = goalElapsedMs()
			_ = saveResearchState(artifactDir, state)
		}
	}()

	emitProgress := func(phase string, round int, activity string) {
		var roundElapsed int64
		if round > 0 {
			roundElapsed = time.Since(startedAt).Milliseconds()
		}
		if rp := buildResearchProgressPayload(activeGoal(), state, profile, phase, round, activity, goalElapsedMs(), roundElapsed); rp != nil {
			send("research_progress", rp)
		}
	}
	emitStoppedProgress := func(roundNum int) {
		if rp := buildResearchProgressPayload(activeGoal(), state, profile, "stopped", roundNum, "Stopped", goalElapsedMs(), 0); rp != nil {
			send("research_progress", rp)
		}
	}

	artifactLoaded := portalExistedAtStart
	if !artifactLoaded {
		send("artifact", map[string]any{
			"timestamp":      ts,
			"workspace_only": true,
		})
	}
	// Emit the initial planning dock immediately so the UI shows Goal progress
	// before metadata/MCP/brief lookups run.
	emitProgress(inferResearchPhase(activeGoal(), state, false), 0, "Preparing research workspace...")

	// Prepare system prompt and user messages cleanly.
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

	isExternal := s.externalModels != nil && s.externalModels.IsExternal(body.Model)
	hasVision := false
	modelMaxCtx := 0
	if isExternal {
		hasVision = s.sessionModelCaps(ctx, body.Model).HasVision
		if rec, ok := s.externalModels.Get(body.Model); ok && rec.ContextLength > 0 {
			modelMaxCtx = int(rec.ContextLength)
		}
	} else if show, showErr := s.showOllamaModelBounded(ctx, body.Model, 15*time.Second); showErr == nil && show != nil {
		caps := withoutProjectorCaps(show.Capabilities, len(show.ProjectorInfo) > 0, show.Details.Format)
		hasVision = sessionInfoFromCapabilities(caps).HasVision
		modelMaxCtx = int(extractContextLength(show))
	}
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

	// Build baseSysPrompt ONCE and never mutate msgs[0] inside the loop so Ollama/MLX KV cache stays warm.
	buildFullSysPrompt := func() string {
		sys := buildDeepResearchSystemPrompt(artifactDir, state, activeGoal(), profile, hasVision)
		if ragOn {
			sys += "\n\n" + ragAgentSystemInstruction
		}
		if skillsOn {
			sys += "\n\n" + skillsSystemPromptSection(skills, true, webOn)
		}
		if mcpTurn != nil {
			if sec := mcpTurn.SystemPrompt(); sec != "" {
				sys += "\n\n" + sec
			}
		}
		if comfyOn {
			sys += "\n\n" + comfySystemPromptSection(s.comfyWorkflows.ListEnabled(), hasVision, body.ComfyWorkflow)
		}
		if customSystem != "" {
			sys += "\n\nAdditional User System Instructions:\n" + customSystem
		}
		return sys
	}
	baseSysPrompt := buildFullSysPrompt()

	anchorGoalPrompt := goalPrompt
	if g := activeGoal(); g != nil && g.Prompt != "" {
		anchorGoalPrompt = g.Prompt
	}

	body.Options = cloneOptionsMap(body.Options)

	compactToolsMode := false
	activeSysPrompt := baseSysPrompt

	var msgs []ollama.ChatMessage
	lastFailureNote := ""
	if resumedGoal {
		msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, 0, "resume", lastFailureNote)
	} else {
		msgs = make([]ollama.ChatMessage, 0, len(filteredMessages)+1)
		msgs = append(msgs, ollama.ChatMessage{Role: "system", Content: activeSysPrompt})
		msgs = append(msgs, filteredMessages...)
	}

	initTools := s.buildDeepResearchTools(compactToolsMode, artifactDir, body, hasVision, webOn, ragOn, skillsOn, mcpTurn, comfyOn)
	if !isExternal {
		estToks := estimateDeepResearchRequestTokens(msgs, initTools)
		explicitNumCtx := int(numFromAny(body.Options["num_ctx"]))
		chosenNumCtx := computeInitialDeepResearchOllamaNumCtx(explicitNumCtx, modelMaxCtx, estToks)
		if chosenNumCtx > 0 && chosenNumCtx != explicitNumCtx {
			body.Options["num_ctx"] = chosenNumCtx
			log.Printf("[deep-research] set Ollama num_ctx=%d (explicit=%d, model_max=%d, est_prompt_tokens=%d)",
				chosenNumCtx, explicitNumCtx, modelMaxCtx, estToks)
		}
	}

	roundStartedAt := startedAt
	emitProgress = func(phase string, round int, activity string) {
		var roundElapsed int64
		if round > 0 {
			roundElapsed = time.Since(roundStartedAt).Milliseconds()
		}
		if rp := buildResearchProgressPayload(activeGoal(), state, profile, phase, round, activity, goalElapsedMs(), roundElapsed); rp != nil {
			send("research_progress", rp)
		}
	}

	if resumedGoal && pendingResumeInstruction != "" && ctx.Err() == nil {
		emitProgress(inferResearchPhase(activeGoal(), state, false), 0, "Refining research objective...")
		if brief, synthErr := s.synthesizeResearchGoalBrief(ctx, body, state, activeGoal(), pendingResumeInstruction); synthErr == nil && brief != nil {
			activeGoal().Brief = brief
			_ = saveResearchState(artifactDir, state)
			baseSysPrompt = buildFullSysPrompt()
			activeSysPrompt = baseSysPrompt
			msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, 0, "resume", lastFailureNote)
		}
	}

	modelNumCtx := int(numFromAny(body.Options["num_ctx"]))
	if modelNumCtx <= 0 {
		if modelMaxCtx > 0 {
			modelNumCtx = modelMaxCtx
		} else {
			modelNumCtx = s.resolveDeepResearchNumCtx(ctx, body)
		}
	}
	maxWorkingChars, _ := computeDeepResearchWorkingBudget(modelNumCtx)
	if !resumedGoal && len(filteredMessages) > 1 && estimateDeepResearchRequestTokens(msgs, initTools) > modelNumCtx*75/100 {
		msgs = []ollama.ChatMessage{
			{Role: "system", Content: activeSysPrompt},
			{Role: "user", Content: anchorGoalPrompt},
		}
	}

	accComp := 0
	accPrompt := 0
	var accEvalNS int64
	baseGoalPromptTokens, baseGoalCompletionTokens := 0, 0
	if g := activeGoal(); g != nil {
		baseGoalPromptTokens = g.PromptTokens
		baseGoalCompletionTokens = g.CompletionTokens
	}
	stampGoalTokens := func() {
		if g := activeGoal(); g != nil {
			g.PromptTokens = baseGoalPromptTokens + accPrompt
			g.CompletionTokens = baseGoalCompletionTokens + accComp
		}
	}
	defer func() {
		stampGoalTokens()
		_ = saveResearchState(artifactDir, state)
	}()
	researchCompleted := false
	consecutiveNoToolRounds := 0
	consecutiveStreamStalls := 0
	consecutiveThinkingLoops := 0
	consecutiveCtxOverflows := 0
	consecutiveToolParseErrors := 0
	consecutiveWebOnlyRounds := 0
	roundsSinceProgress := 0
	auditFixPending := false
	auditFixRounds := 0
	polishPending := false
	polishRounds := 0
	stallToolCounts := make(map[string]int)
	stallRecoveryLevel := 0
	suppressReadWebToolsThisRound := false
	recentCallCounts := make(map[string]int)
	failedFetchURLs := make(map[string]string)
	failedHostCounts := make(map[string]int)
	failedHostReason := make(map[string]string)

	drainLiveSteering := func(roundNum int) (ollama.ChatMessage, bool) {
		if researchCompleted || ctx.Err() != nil || s.chatSessions == nil || body.SessionID == "" {
			return ollama.ChatMessage{}, false
		}
		drained := s.chatSessions.DrainQueuedForSteering(body.SessionID)
		if len(drained) == 0 {
			return ollama.ChatMessage{}, false
		}
		var textParts []string
		var steeringImages []string
		for _, m := range drained {
			rawPart := strings.TrimSpace(m.Content)
			extra := sessionTextBlocks(m.Attach)
			if extra == "" && len(m.Attach) == 0 && isResumeNoOpPrompt(rawPart) {
				continue
			}
			part := rawPart
			if extra != "" {
				if part != "" {
					part += "\n\n" + extra
				} else {
					part = extra
				}
			}
			if part != "" {
				textParts = append(textParts, part)
			}
			for _, a := range m.Attach {
				if (a.Kind == "image" || a.Kind == "audio") && a.Data != "" {
					steeringImages = append(steeringImages, a.Data)
				}
			}
		}
		steeringText := strings.TrimSpace(strings.Join(textParts, "\n\n"))
		if steeringText == "" && len(steeringImages) == 0 {
			return ollama.ChatMessage{}, false
		}
		var refinedNote string
		var addedStepIDs []string
		if g := activeGoal(); g != nil {
			added := false
			for _, p := range textParts {
				if addGoalDirective(g, p, "live") {
					added = true
				}
			}
			if added && steeringText != "" && ctx.Err() == nil {
				emitProgress(inferResearchPhase(g, state, false), roundNum, "Refining research objective...")
				if brief, synthErr := s.synthesizeResearchGoalBrief(ctx, body, state, g, steeringText); synthErr == nil && brief != nil {
					g.Brief = brief
					refinedNote = brief.RevisionNote
				}
			}
			addedStepIDs = ensureUserDirectiveSteps(g, len(state.Articles) > 0)
			_ = saveResearchState(artifactDir, state)
			if artifactLoaded {
				_ = writeResearchPortalAndMeta(artifactDir, state)
			}
		}
		baseSysPrompt = buildFullSysPrompt()
		if compactToolsMode {
			activeSysPrompt = buildCompactDeepResearchSystemPrompt(state, activeGoal(), profile)
		} else {
			activeSysPrompt = baseSysPrompt
		}
		if len(msgs) > 0 && msgs[0].Role == "system" {
			msgs[0].Content = activeSysPrompt
		}
		preview := truncateRunes(steeringText, 300)
		if preview == "" {
			preview = "[attachments]"
		}
		send("tool", map[string]any{
			"phase":       "start",
			"name":        "user_steering",
			"description": preview,
		})
		donePayload := map[string]any{
			"phase":       "done",
			"name":        "user_steering",
			"ok":          true,
			"description": preview,
			"duration_ms": int64(0),
		}
		if g := activeGoal(); g != nil && g.Brief != nil {
			donePayload["result_preview"] = fmt.Sprintf("Objective refined (v%d)%s", g.Brief.Version, func() string {
				if refinedNote != "" {
					return ": " + refinedNote
				}
				return ""
			}())
		}
		send("tool", donePayload)
		emitProgress(inferResearchPhase(activeGoal(), state, false), roundNum, "Applying live user instruction...")
		userMsg := ollama.ChatMessage{
			Role:    "user",
			Content: buildLiveSteeringUserMessage(steeringText, activeGoal(), state, addedStepIDs),
		}
		if hasVision && len(steeringImages) > 0 {
			userMsg.Images = steeringImages
		}
		msgs = append(msgs, userMsg)
		roundsSinceProgress = 0
		stallRecoveryLevel = 0
		stallToolCounts = make(map[string]int)
		suppressReadWebToolsThisRound = false
		consecutiveNoToolRounds = 0
		return userMsg, true
	}

	for round := 0; ; round++ {
		if ctx.Err() != nil {
			log.Printf("[deep-research] context cancelled at round %d", round)
			emitStoppedProgress(round + 1)
			return
		}
		roundStartedAt = time.Now()

		if round > 0 {
			msgs = compactDeepResearchMessages(msgs, modelNumCtx)
			if shouldCheckpointDeepResearch(msgs, maxWorkingChars) {
				msgs = checkpointDeepResearchPreservingLatestTools(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "context_refresh", lastFailureNote, msgs)
			}
		}
		drainLiveSteering(round + 1)
		curPhase := inferResearchPhase(activeGoal(), state, researchCompleted)
		baseWaitRP := buildResearchProgressPayload(activeGoal(), state, profile, curPhase, round+1, "Waiting for model prefill...", goalElapsedMs(), 0)
		if baseWaitRP != nil {
			send("research_progress", baseWaitRP)
		}

		tools := s.buildDeepResearchTools(compactToolsMode, artifactDir, body, hasVision, webOn, ragOn, skillsOn, mcpTurn, comfyOn)
		if suppressReadWebToolsThisRound {
			tools = filterStallLoopTools(tools)
			suppressReadWebToolsThisRound = false
		}

		reqOptions := cloneOptionsMap(body.Options)
		if consecutiveToolParseErrors >= 2 {
			capTemp := 0.2
			if consecutiveToolParseErrors >= 3 {
				capTemp = 0.1
			}
			_, hasTemp := reqOptions["temperature"]
			curTemp := numFromAny(reqOptions["temperature"])
			if !hasTemp || curTemp > capTemp {
				reqOptions["temperature"] = capTemp
			}
		} else if stallRecoveryLevel >= 2 {
			floorTemp := 0.35
			if stallRecoveryLevel == 3 {
				floorTemp = 0.50
			} else if stallRecoveryLevel >= 4 {
				floorTemp = 0.65
			}
			_, hasTemp := reqOptions["temperature"]
			curTemp := numFromAny(reqOptions["temperature"])
			if !hasTemp || curTemp < floorTemp {
				reqOptions["temperature"] = floorTemp
			}
		}
		if consecutiveThinkingLoops > 0 {
			minRepeatPenalty := 1.15
			if consecutiveThinkingLoops >= 2 {
				minRepeatPenalty = 1.20
			}
			if _, hasRP := reqOptions["repeat_penalty"]; !hasRP || numFromAny(reqOptions["repeat_penalty"]) < minRepeatPenalty {
				reqOptions["repeat_penalty"] = minRepeatPenalty
			}
		}
		reqThink := body.Think
		if consecutiveThinkingLoops >= 2 && reqThink != nil && *reqThink != "off" {
			lowThink := ollama.ThinkLevel("low")
			reqThink = &lowThink
		}

		req := ollama.ChatRequest{
			Model:    body.Model,
			Messages: msgs,
			Stream:   true,
			Think:    reqThink,
			Options:  reqOptions,
			Tools:    tools,
		}

		var last ollama.ChatChunk
		var acc ollama.ChatMessage
		acc.Role = "assistant"
		sentTools := make(map[int]*toolSentState)
		firstChunkNotified := false
		roundCtx, roundCancel := context.WithCancel(ctx)
		var loopReason string
		var loopTripped atomic.Bool
		lastLoopCheckRunes := 0
		stopWaitHB := startPrefillWaitHeartbeat(roundCtx, func(d time.Duration) {
			if baseWaitRP == nil {
				return
			}
			rpCopy := *baseWaitRP
			rpCopy.Activity = fmt.Sprintf("Waiting for model prefill (%ds)...", int(d.Seconds()))
			rpCopy.ElapsedMs = baseWaitRP.ElapsedMs + d.Milliseconds()
			rpCopy.RoundElapsedMs = baseWaitRP.RoundElapsedMs + d.Milliseconds()
			send("research_progress", &rpCopy)
		})

		err := s.chatWithModelWithRetry(roundCtx, req, func(ev ollama.ChatChunk) error {
			last = ev
			m := ev.Message
			if !firstChunkNotified && (m.Thinking != "" || m.Content != "" || len(m.ToolCalls) > 0) {
				firstChunkNotified = true
				stopWaitHB()
				emitProgress(curPhase, round+1, "Model reasoning / drafting...")
			}
			if m.Thinking != "" {
				acc.Thinking += m.Thinking
			}
			if m.Content != "" {
				acc.Content += m.Content
			}
			if len(m.ToolCalls) > 0 {
				acc.ToolCalls = mergeStreamedToolCalls(acc.ToolCalls, m.ToolCalls)
				allZero := len(m.ToolCalls) > 1
				if allZero {
					for _, x := range m.ToolCalls {
						if x.Function.Index != 0 {
							allZero = false
							break
						}
					}
				}
				for i, tc := range m.ToolCalls {
					name := tc.Function.Name
					if name == "" || isTemplatePlaceholderToolName(name) {
						continue
					}
					slot := tc.Function.Index
					if allZero {
						slot = i
					}
					partial := parseToolArgs(tc.Function.Arguments)
					var path, cmd, code, artName, skill string
					if partial != nil {
						path, _ = partial["path"].(string)
						if path == "" && (name == "research_publish_article" || name == "research_append_section" || name == "research_edit_section" || name == "research_get_article") {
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
						} else if name == "research_append_section" || name == "research_edit_section" {
							artName, _ = partial["heading"].(string)
						} else if name == "research_plan" {
							artName, _ = partial["portal_title"].(string)
						} else if isSkillTool(name) {
							skill, _ = partial["skill"].(string)
							if skill == "" && name == "load_skill" {
								skill, _ = partial["name"].(string)
							}
						}
					}

					stateEntry, exists := sentTools[slot]
					if !exists {
						stateEntry = &toolSentState{name: name}
						sentTools[slot] = stateEntry
						emitProgress(curPhase, round+1, fmt.Sprintf("Preparing tool: %s...", name))
						p := map[string]any{"phase": "generating", "name": name, "tool_index": slot}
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
						p := map[string]any{"phase": "generating", "name": name, "tool_index": slot}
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
			if len(acc.ToolCalls) == 0 {
				curLen := len(acc.Thinking) + len(acc.Content)
				if curLen-lastLoopCheckRunes >= 256 {
					lastLoopCheckRunes = curLen
					if reason, looped := detectDegenerateThinkingLoop(acc.Thinking, acc.Content); looped {
						loopReason = reason
						loopTripped.Store(true)
						roundCancel()
						return errDeepResearchThinkingLoop
					}
				}
			}
			return nil
		})
		stopWaitHB()
		roundCancel()
		if err != nil {
			if ctx.Err() != nil {
				log.Printf("[deep-research] context cancelled during round %d (%v)", round+1, ctx.Err())
				emitStoppedProgress(round + 1)
				return
			}
			if (loopTripped.Load() || errors.Is(err, errDeepResearchThinkingLoop)) && ctx.Err() == nil {
				consecutiveThinkingLoops++
				if consecutiveThinkingLoops >= deepResearchMaxConsecutiveLoops {
					doneSteps, totalSteps := countResearchStepProgress(activeGoal())
					errMsg := fmt.Sprintf("deep research stopped: model entered a repetitive thinking loop %d consecutive times (%s) with Goal #%d unfinished (%d/%d steps completed). Resume the session to continue from the saved state.",
						consecutiveThinkingLoops, loopReason, activeGoal().ID, doneSteps, totalSteps)
					log.Printf("[deep-research] %s", errMsg)
					if rp := buildResearchProgressPayload(activeGoal(), state, profile, "stopped", round+1, "Stopped — thinking loop", goalElapsedMs(), 0); rp != nil {
						send("research_progress", rp)
					}
					send("error", map[string]any{"error": errMsg})
					return
				}
				log.Printf("[deep-research] thinking loop detected at round %d (%d/%d): %s; resetting context and retrying",
					round+1, consecutiveThinkingLoops, deepResearchMaxConsecutiveLoops, loopReason)
				emitProgress(curPhase, round+1, fmt.Sprintf("Thinking loop detected — resetting context (%d/%d)...", consecutiveThinkingLoops, deepResearchMaxConsecutiveLoops))
				lastFailureNote = "Previous turn entered a repetitive thinking loop without calling a tool (" + loopReason + "). Keep thinking VERY brief (2-4 short sentences), never repeat phrases, and emit ONE concrete tool call immediately."
				msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "thinking_loop", lastFailureNote)
				continue
			}
			if isPromptTooLongError(err) && ctx.Err() == nil {
				consecutiveCtxOverflows++
				estToks := estimateDeepResearchRequestTokens(msgs, tools)
				if !isExternal && consecutiveCtxOverflows <= 3 {
					curCtx := int(numFromAny(body.Options["num_ctx"]))
					if curCtx <= 0 {
						curCtx = 4096
					}
					targetCtx := roundUpCtx4096(max(curCtx*2, estToks+4096))
					if modelMaxCtx > 0 && targetCtx > modelMaxCtx {
						targetCtx = modelMaxCtx
					} else if modelMaxCtx == 0 && targetCtx > 65536 {
						targetCtx = 65536
					}
					if targetCtx > curCtx {
						body.Options["num_ctx"] = targetCtx
						modelNumCtx = targetCtx
						maxWorkingChars, _ = computeDeepResearchWorkingBudget(modelNumCtx)
						log.Printf("[deep-research] prompt exceeded context at round %d; expanding Ollama num_ctx from %d to %d (est_tokens=%d, model_max=%d)",
							round+1, curCtx, targetCtx, estToks, modelMaxCtx)
						emitProgress(curPhase, round+1, fmt.Sprintf("Expanding context length to %d tokens...", targetCtx))
						continue
					}
				}
				if consecutiveCtxOverflows <= 3 && (!compactToolsMode || len(msgs) > 2) {
					if !compactToolsMode {
						compactToolsMode = true
						activeSysPrompt = buildCompactDeepResearchSystemPrompt(state, activeGoal(), profile)
					}
					if round == 0 && !resumedGoal {
						msgs = []ollama.ChatMessage{
							{Role: "system", Content: activeSysPrompt},
							{Role: "user", Content: anchorGoalPrompt},
						}
					} else {
						msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "context_refresh", lastFailureNote)
					}
					log.Printf("[deep-research] prompt exceeded context at round %d; switched to compact prompt/tools (est_tokens=%d, model_max=%d)",
						round+1, estToks, modelMaxCtx)
					emitProgress(curPhase, round+1, "Compacting prompt & tools to fit model context...")
					continue
				}
				curCtx := int(numFromAny(body.Options["num_ctx"]))
				errMsg := fmt.Sprintf("deep research could not fit inside model context: prompt+tools require ~%d tokens, exceeding available context (num_ctx=%d, model_max=%d). Increase Context length in settings or choose a model with a larger context window.",
					estToks, curCtx, modelMaxCtx)
				log.Printf("[deep-research] %s", errMsg)
				send("error", map[string]any{"error": errMsg})
				return
			}
			if errors.Is(err, errDeepResearchStreamStall) && ctx.Err() == nil {
				consecutiveStreamStalls++
				if consecutiveStreamStalls >= deepResearchMaxConsecutiveStalls {
					doneSteps, totalSteps := countResearchStepProgress(activeGoal())
					errMsg := fmt.Sprintf("deep research stalled: model stream stopped responding %d consecutive times with Goal #%d unfinished (%d/%d steps completed). Resume the session to continue from the saved state.",
						consecutiveStreamStalls, activeGoal().ID, doneSteps, totalSteps)
					log.Printf("[deep-research] %s", errMsg)
					emitProgress(inferResearchPhase(activeGoal(), state, false), round+1, "Stalled — saving state")
					send("error", map[string]any{"error": errMsg})
					return
				}
				log.Printf("[deep-research] stream stalled at round %d (%d/%d): %v; rebuilding checkpoint and retrying",
					round+1, consecutiveStreamStalls, deepResearchMaxConsecutiveStalls, err)
				emitProgress(curPhase, round+1, fmt.Sprintf("Stream stalled — rebuilding checkpoint (%d/%d)...", consecutiveStreamStalls, deepResearchMaxConsecutiveStalls))
				lastFailureNote = "Previous model stream stalled mid-generation (likely while generating a very large tool call or multiple articles at once). Emit ONLY ONE compact tool call per turn: publish a 400-600 word foundation with 'research_publish_article', then add sections one at a time with 'research_append_section'."
				msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "stream_stall", lastFailureNote)
				continue
			}
			if isOllamaToolParseError(err) && ctx.Err() == nil {
				consecutiveToolParseErrors++
				for slot, st := range sentTools {
					send("tool", map[string]any{
						"phase":      "done",
						"name":       st.name,
						"ok":         false,
						"tool_index": slot,
						"error":      "malformed tool call — retrying",
					})
				}
				if consecutiveToolParseErrors >= deepResearchMaxConsecutiveToolParseErrors {
					doneSteps, totalSteps := countResearchStepProgress(activeGoal())
					errMsg := fmt.Sprintf("deep research stopped: model emitted malformed tool-call syntax %d consecutive times (%v) with Goal #%d unfinished (%d/%d steps completed). Resume the session to continue from the saved state.",
						consecutiveToolParseErrors, err, activeGoal().ID, doneSteps, totalSteps)
					log.Printf("[deep-research] %s", errMsg)
					emitProgress(inferResearchPhase(activeGoal(), state, false), round+1, "Tool parse error — saving state")
					send("error", map[string]any{"error": errMsg})
					return
				}
				log.Printf("[deep-research] tool-call parse error at round %d (%d/%d): %v; rebuilding clean checkpoint and retrying",
					round+1, consecutiveToolParseErrors, deepResearchMaxConsecutiveToolParseErrors, err)
				emitProgress(curPhase, round+1, fmt.Sprintf("Recovering from malformed tool call (%d/%d)...", consecutiveToolParseErrors, deepResearchMaxConsecutiveToolParseErrors))
				lastFailureNote = "Previous turn failed server-side tool-call parsing due to malformed structured tool-call syntax (such as an omitted tool name or raw XML-style tags inside arguments). Emit ONE clean, compact tool call now using the native tool schema."
				msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "tool_parse_error", lastFailureNote)
				if deepResearchToolParseRetryDelay > 0 {
					timer := time.NewTimer(deepResearchToolParseRetryDelay)
					select {
					case <-ctx.Done():
						timer.Stop()
						emitStoppedProgress(round + 1)
						return
					case <-timer.C:
					}
				}
				continue
			}
			send("error", map[string]any{"error": err.Error()})
			return
		}
		consecutiveStreamStalls = 0
		consecutiveThinkingLoops = 0
		consecutiveCtxOverflows = 0
		consecutiveToolParseErrors = 0
		if acc.Role == "" {
			acc.Role = "assistant"
		}
		assistant := acc
		if len(assistant.ToolCalls) == 0 && len(last.Message.ToolCalls) > 0 {
			assistant.ToolCalls = last.Message.ToolCalls
		}
		allowedTools := allowedToolNamesMap(tools)
		recoveredFromText := false
		hadTemplateToolHallucination := false
		if !researchCompleted {
			if len(assistant.ToolCalls) > 0 {
				hasAllowed := false
				hasPlaceholder := false
				for _, tc := range assistant.ToolCalls {
					if allowedTools[strings.TrimSpace(tc.Function.Name)] {
						hasAllowed = true
					} else if isTemplatePlaceholderToolName(tc.Function.Name) {
						hasPlaceholder = true
					}
				}
				if !hasAllowed {
					if recovered := extractTextFallbackToolCalls(assistant.Content, allowedTools); len(recovered) > 0 {
						assistant.ToolCalls = recovered
						recoveredFromText = true
					} else if hasPlaceholder || hasBrokenToolOrThinkLeak(assistant.Content) {
						assistant.ToolCalls = nil
						hadTemplateToolHallucination = true
					}
				}
			} else if strings.TrimSpace(assistant.Content) != "" {
				if recovered := extractTextFallbackToolCalls(assistant.Content, allowedTools); len(recovered) > 0 {
					assistant.ToolCalls = recovered
					recoveredFromText = true
				}
			}
		}
		historyAssistant := sanitizeDeepResearchAssistantForHistory(assistant)
		if recoveredFromText || hadTemplateToolHallucination {
			historyAssistant.Content = ""
		}
		msgs = append(msgs, historyAssistant)
		accComp += last.EvalCount
		accPrompt += last.PromptEvalCount
		accEvalNS += last.EvalDuration
		stampGoalTokens()

		if len(assistant.ToolCalls) == 0 {
			if researchCompleted {
				emptyFinal := strings.TrimSpace(assistant.Content) == "" && strings.TrimSpace(assistant.Thinking) == ""
				if emptyFinal {
					accComp -= last.EvalCount
					accPrompt -= last.PromptEvalCount
					accEvalNS -= last.EvalDuration
					if accComp < 0 {
						accComp = 0
					}
					if accPrompt < 0 {
						accPrompt = 0
					}
					if accEvalNS < 0 {
						accEvalNS = 0
					}
					stampGoalTokens()
				} else {
					s.recordModelUsage(body.Model, accComp, accEvalNS, last.PromptEvalCount, time.Now())
				}
				send("done", map[string]any{
					"elapsed_ms":         time.Since(startedAt).Milliseconds(),
					"prompt_tokens":      accPrompt,
					"completion_tokens":  accComp,
					"total_tokens":       accPrompt + accComp,
					"prompt_duration_ns": last.PromptEvalDuration,
					"eval_duration_ns":   accEvalNS,
					"total_duration_ns":  last.TotalDuration,
					"done_reason":        last.DoneReason,
				})
				return
			}

			consecutiveNoToolRounds++
			if consecutiveNoToolRounds >= deepResearchMaxPrematureStops {
				doneSteps, totalSteps := countResearchStepProgress(activeGoal())
				errMsg := fmt.Sprintf("deep research stopped: model stopped calling tools for %d consecutive rounds with Goal #%d unfinished (%d/%d steps completed). Resume the session to continue from the saved state.",
					consecutiveNoToolRounds, activeGoal().ID, doneSteps, totalSteps)
				log.Printf("[deep-research] %s", errMsg)
				emitProgress(inferResearchPhase(activeGoal(), state, false), round+1, "Stopped — no tool calls")
				send("error", map[string]any{"error": errMsg})
				return
			}

			if strings.EqualFold(strings.TrimSpace(last.DoneReason), "length") {
				lastFailureNote = "Previous turn hit the output token limit (finish_reason=length) before completing its tool call. Keep each turn concise and emit ONLY ONE tool call (one article foundation or one 'research_append_section' call)."
			} else if hadTemplateToolHallucination || hasBrokenToolOrThinkLeak(assistant.Content) {
				lastFailureNote = "Previous turn emitted raw reasoning/XML markup or wrote a tool call as plain text instead of using the native tool interface. Do NOT copy template placeholder names or emit raw XML/code-block calls; invoke ONE real tool now through the native tool-calling interface."
			} else if lastFailureNote == "" {
				lastFailureNote = "Previous turn emitted plain text without any tool call. Call a concrete tool now instead of narrating what you plan to do."
			}

			// Reset working memory to a crisp 3-message checkpoint focused on the next step/gap.
			msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "premature_stop", lastFailureNote)
			emitProgress(inferResearchPhase(activeGoal(), state, false), round+1, "Refocusing next research step...")
			continue
		}

		consecutiveNoToolRounds = 0
		roundProgress := false
		auditRejectedThisRound := false
		hadNonWebAction := false
		hadWebAction := false
		hadToolErrorThisRound := false
		hadReadOnlyResearchLookup := false
		hadArticleMutationThisRound := false

		for tcIdx, tc := range assistant.ToolCalls {
			if ctx.Err() != nil {
				log.Printf("[deep-research] context cancelled before tool %q at round %d", tc.Function.Name, round+1)
				emitStoppedProgress(round + 1)
				return
			}
			n := tc.Function.Name
			if n == "" {
				continue
			}
			stallToolCounts[n]++
			switch n {
			case "research_publish_article", "research_append_section", "research_edit_section", "research_delete_article":
				hadArticleMutationThisRound = true
				hadNonWebAction = true
			case "research_plan", "research_save_concept", "finish_research", "write_file", "patch_file", "replace_in_file", "append_to_file", "exec":
				hadNonWebAction = true
			}
			if isWebTool(n) {
				hadWebAction = true
			}
			emitProgress(inferResearchPhase(activeGoal(), state, researchCompleted), round+1, describeDeepResearchToolActivity(n, tc.Function.Arguments))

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
			toolStartedAt := time.Now()
			if n == "finish_research" {
				if g := activeGoal(); g != nil {
					g.ElapsedMs = goalElapsedMs()
				}
				stampGoalTokens()
			}

			var out string
			var toolErr error
			var toolImageBase64 string
			var toolImages []string
			var toolMedia []ChatMedia
			toolWorkflow := ""

			switch {
			case isDeepResearchTool(n):
				var completedNow, progressMade, auditRejected bool
				out, completedNow, progressMade, auditRejected, toolErr = s.runDeepResearchTool(
					ctx, sink, body, artifactDir, ts, state, activeGoal(), profile, &artifactLoaded, n, tc.Function.Arguments,
					func(status string) {
						send("tool", map[string]any{"phase": "running", "name": n, "run_status": status, "tool_index": tcIdx})
						if n == "finish_research" && strings.TrimSpace(status) != "" {
							send("research_progress", buildResearchProgressPayload(activeGoal(), state, profile, "auditing", round+1, status, goalElapsedMs(), time.Since(roundStartedAt).Milliseconds()))
						}
					},
				)
				if progressMade {
					roundProgress = true
					if n == "research_save_concept" {
						emitProgress(inferResearchPhase(activeGoal(), state, researchCompleted), round+1, describeDeepResearchToolActivity(n, tc.Function.Arguments))
					}
				}
				if auditRejected {
					auditRejectedThisRound = true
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
					var fetchURL, fetchHost string
					skipped := false
					if n == "web_fetch" {
						fetchURL, fetchHost = normalizeFetchTarget(tc.Function.Arguments)
						if fetchURL != "" {
							if reason, bad := failedFetchURLs[fetchURL]; bad {
								toolErr = fmt.Errorf("skipped unresponsive URL %s (previously failed: %s) — move on to the next candidate source", fetchURL, reason)
								skipped = true
							}
						}
						if !skipped && fetchHost != "" && failedHostCounts[fetchHost] >= 2 {
							toolErr = fmt.Errorf("skipped unresponsive site %q (failed %d times: %s) — move on to a different domain/source",
								fetchHost, failedHostCounts[fetchHost], failedHostReason[fetchHost])
							skipped = true
						}
					}
					if !skipped {
						out, toolErr = s.runWebTool(ctx, n, tc.Function.Arguments)
						if n == "web_fetch" && (toolErr != nil || strings.HasPrefix(out, "Error:")) {
							reason := strings.TrimPrefix(out, "Error: ")
							if toolErr != nil {
								reason = toolErr.Error()
							}
							reason = truncateToolPreview(strings.TrimSpace(reason), 140)
							if fetchURL != "" {
								failedFetchURLs[fetchURL] = reason
							}
							if fetchHost != "" {
								failedHostCounts[fetchHost]++
								failedHostReason[fetchHost] = reason
							}
							if toolErr != nil {
								toolErr = fmt.Errorf("%w\n[SKIP SITE]: This site did not respond or blocked access. Do NOT retry this URL; immediately move on to the next candidate URL or alternative search query.", toolErr)
							} else {
								out += "\n[SKIP SITE]: This site did not respond or blocked access. Do NOT retry this URL; immediately move on to the next candidate URL or alternative search query."
							}
						} else if toolErr == nil && !strings.HasPrefix(out, "Error:") {
							out = s.recordDeepResearchWebSources(artifactDir, state, activeGoal(), n, tc.Function.Arguments, out)
							if note := activeUserDirectiveReminder(activeGoal(), state, "web"); note != "" {
								out += note
							}
							roundProgress = true
							emitProgress(inferResearchPhase(activeGoal(), state, researchCompleted), round+1, describeDeepResearchToolActivity(n, tc.Function.Arguments))
						}
					}
				}
			case strings.HasPrefix(n, "mcp__"):
				toolErr = fmt.Errorf("MCP tool %q is not enabled for this chat", n)
			case n == "create_artifact":
				out = "Deep Research mode manages the interactive web portal automatically. Use 'research_publish_article' and 'research_append_section' to author articles into index.html."
			default:
				if blockedMsg := checkDeepResearchIndexWriteGuard(n, tc.Function.Arguments); blockedMsg != "" {
					out = blockedMsg
				} else {
					out, toolErr = s.runArtifactTool(ctx, artifactDir, n, tc.Function.Arguments)
					if toolErr == nil && n == "exec" && strings.Contains(out, "[exit:0]") {
						cmdArg, _ := parseToolArgs(tc.Function.Arguments)["command"].(string)
						// Read-only shell inspection (grep/cat/python reads of
						// .research/state.json etc.) is not research progress:
						// recording it as a fresh "experiment" every round would
						// reset the stall ladder forever while the model loops.
						if !isReadOnlyExecCommand(cmdArg) && recordDeepResearchExperiment(artifactDir, state, activeGoal(), cmdArg) {
							roundProgress = true
						}
					} else if toolErr == nil && (n == "write_file" || n == "patch_file" || n == "replace_in_file" || n == "append_to_file") && !strings.HasPrefix(out, "Error:") {
						roundProgress = true
					}
				}
			}

			if ctx.Err() != nil {
				log.Printf("[deep-research] context cancelled during tool %q at round %d", n, round+1)
				emitStoppedProgress(round + 1)
				return
			}
			if toolErr != nil {
				out = "Error: " + toolErr.Error()
			}
			if toolErr != nil || strings.HasPrefix(out, "Error:") {
				hadToolErrorThisRound = true
				lastFailureNote = fmt.Sprintf("Tool %q failed: %s", n, truncateToolPreview(strings.TrimSpace(out), 350))
				if guide := toolUsageGuide(n); guide != "" {
					out += guide
				}
			} else if n == "research_read_source" || n == "research_lookup" || n == "research_get_article" || n == "read_file" {
				hadReadOnlyResearchLookup = true
			}

			sig := canonicalToolCallSignature(n, tc.Function.Arguments)
			recentCallCounts[sig]++
			if recentCallCounts[sig] >= 3 {
				out += fmt.Sprintf("\n\n[LOOP WARNING]: You have called %s with identical arguments %d times. Change your query, parameters, or move to the next step.", n, recentCallCounts[sig])
			}

			if !(isRAGTool(n) && toolErr == nil) {
				limit := maxToolResultRunes
				if n == "web_fetch" && deepResearchMaxWebFetchRunes > 0 {
					limit = deepResearchMaxWebFetchRunes
				} else if n == "research_read_source" || n == "research_lookup" {
					limit = 16500
				}
				out = truncateRunes(out, limit)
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
				"phase":       "done",
				"name":        n,
				"ok":          toolErr == nil,
				"tool_index":  tcIdx,
				"duration_ms": time.Since(toolStartedAt).Milliseconds(),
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

		if hadNonWebAction {
			consecutiveWebOnlyRounds = 0
		} else if hadWebAction {
			consecutiveWebOnlyRounds++
			if consecutiveWebOnlyRounds >= 4 && len(msgs) > 0 && msgs[len(msgs)-1].Role == "tool" {
				msgs[len(msgs)-1].Content += fmt.Sprintf("\n\n[RESEARCH PACING]: You have run %d consecutive web search/fetch rounds (%d total sources gathered). STOP searching for now and SYNTHESIZE what you already read: save verified concepts ('research_save_concept'), update 'research_plan' (mark completed steps 'done'), and write or expand your portal articles using 'research_append_section' or 'research_publish_article'.",
					consecutiveWebOnlyRounds, len(state.Sources))
			}
			if consecutiveWebOnlyRounds >= 6 {
				roundProgress = false
			}
		}
		if recoveredFromText && len(msgs) > 0 && msgs[len(msgs)-1].Role == "tool" {
			msgs[len(msgs)-1].Content += "\n\n[TOOL FORMAT NOTE]: Your tool call was recovered from plain text/code block. Always invoke tools via native structured tool calls—never as plain text, code blocks, or raw XML markup."
		}

		if roundProgress {
			roundsSinceProgress = 0
			stallRecoveryLevel = 0
			stallToolCounts = make(map[string]int)
			suppressReadWebToolsThisRound = false
			if !hadToolErrorThisRound {
				lastFailureNote = ""
			}
		} else {
			roundsSinceProgress++
		}

		steeredMsg, hadLiveSteering := drainLiveSteering(round + 1)

		// Voluntary post-plan polish: article edits after every plan step
		// is closed used to happen invisibly (no plan step, no budget).
		// Declare it server-side so the work is visible in the plan/web.
		if !researchCompleted && hadArticleMutationThisRound && activeGoal() != nil && allModelStepsClosed(activeGoal()) {
			goalNow := activeGoal()
			hasOpenPolish := false
			for _, st := range goalNow.Steps {
				if strings.HasPrefix(st.ID, "polish-") && st.Status == "in_progress" {
					hasOpenPolish = true
					break
				}
			}
			if !hasOpenPolish {
				ensurePolishStep(goalNow)
				if err := saveResearchState(artifactDir, state); err == nil {
					_ = writeResearchPortalAndMeta(artifactDir, state)
					emitArtifactPreviewUpdate(sink, ts, state, &artifactLoaded)
				}
				polishPending = true
				polishRounds = 0
			}
		}

		if auditRejectedThisRound && !researchCompleted {
			auditFixPending = true
			auditFixRounds = 0
			msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "audit_feedback", lastFailureNote)
			if hadLiveSteering {
				msgs = append(msgs, steeredMsg)
			}
		} else if auditFixPending && !researchCompleted {
			auditFixRounds++
			if auditFixRounds >= 12 {
				auditFixRounds = 0
				msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "audit_feedback", "AUDIT-FIX BUDGET EXHAUSTED: you have spent 12 rounds fixing auditor defects without calling 'finish_research'. Stop polishing beyond the listed defects and call 'finish_research' NOW with your current state; the auditor will judge what exists.")
				if hadLiveSteering {
					msgs = append(msgs, steeredMsg)
				}
			}
		} else if polishPending && !researchCompleted {
			polishRounds++
			if polishRounds >= 12 {
				polishRounds = 0
				msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "polish_budget", "POLISH BUDGET EXHAUSTED: you have spent 12 rounds improving articles after the plan was complete without calling 'finish_research'. The work is declared in the 'Polish' step; stop polishing and call 'finish_research' NOW with your current state.")
				if hadLiveSteering {
					msgs = append(msgs, steeredMsg)
				}
			}
		} else if roundsSinceProgress >= deepResearchMaxStallRounds {
			doneSteps, totalSteps := countResearchStepProgress(activeGoal())
			// Backstop against zombie loops: if every step is done and the
			// deterministic gate already passes, replay the real finish path
			// (gate + Domain-Aware Auditor + rejection cap) server-side
			// instead of erroring out a report that is already complete.
			if autoSummary, ok := shouldAutoFinishStalledResearch(state, activeGoal(), profile); ok {
				if g := activeGoal(); g != nil {
					g.ElapsedMs = goalElapsedMs()
				}
				stampGoalTokens()
				log.Printf("[deep-research] stall auto-finish attempt at round %d (%d/%d steps, gate passed)", round+1, doneSteps, totalSteps)
				autoArgs, _ := json.Marshal(map[string]any{"summary": autoSummary})
				out, completedNow, _, _, ferr := s.runDeepResearchTool(ctx, sink, body, artifactDir, ts, state, activeGoal(), profile, &artifactLoaded, "finish_research", autoArgs, func(status string) {
					if strings.TrimSpace(status) != "" {
						send("research_progress", buildResearchProgressPayload(activeGoal(), state, profile, "auditing", round+1, status, goalElapsedMs(), time.Since(roundStartedAt).Milliseconds()))
					}
				})
				if ferr == nil && completedNow {
					researchCompleted = true
					if accComp > 0 || accPrompt > 0 {
						s.recordModelUsage(body.Model, accComp, accEvalNS, last.PromptEvalCount, time.Now())
					}
					send("done", map[string]any{
						"elapsed_ms":         time.Since(startedAt).Milliseconds(),
						"prompt_tokens":      accPrompt,
						"completion_tokens":  accComp,
						"total_tokens":       accPrompt + accComp,
						"prompt_duration_ns": last.PromptEvalDuration,
						"eval_duration_ns":   accEvalNS,
						"total_duration_ns":  last.TotalDuration,
						"done_reason":        last.DoneReason,
					})
					return
				}
				log.Printf("[deep-research] stall auto-finish rejected: %s", truncateToolPreview(strings.TrimSpace(out), 300))
			}
			errMsg := fmt.Sprintf("deep research stalled: %d consecutive rounds without advancing plan, concepts, sources, or articles (%d/%d steps completed). Resume the session to continue from saved progress.",
				roundsSinceProgress, doneSteps, totalSteps)
			log.Printf("[deep-research] %s", errMsg)
			emitProgress(inferResearchPhase(activeGoal(), state, false), round+1, "Stalled — saving state")
			send("error", map[string]any{"error": errMsg})
			return
		} else if roundsSinceProgress > 0 && roundsSinceProgress%5 == 0 {
			stallRecoveryLevel++
			consecutiveWebOnlyRounds = 0
			diag := summarizeStallLoopDiagnostics(stallToolCounts, roundsSinceProgress, activeGoal(), state, profile)
			recoveryNote := diag
			if strings.TrimSpace(lastFailureNote) != "" {
				recoveryNote = truncateRunes(diag+"\nLast error: "+strings.TrimSpace(lastFailureNote), 700)
			}
			hasPrimaryEvidence := totalFetchedSources(state) > 0 || (activeGoal() != nil && len(activeGoal().Experiments) > 0)
			if stallRecoveryLevel >= 3 && isPureReadOrWebStall(stallToolCounts) && hasPrimaryEvidence {
				suppressReadWebToolsThisRound = true
			}
			if stallRecoveryLevel == 1 && hadReadOnlyResearchLookup && !hadToolErrorThisRound {
				msgs = checkpointDeepResearchPreservingLatestTools(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "stall_recovery", recoveryNote, msgs)
			} else {
				msgs = buildDeepResearchCheckpointMessages(activeSysPrompt, anchorGoalPrompt, artifactDir, state, activeGoal(), profile, round+1, "stall_recovery", recoveryNote)
			}
			maxRecoveryAttempts := (deepResearchMaxStallRounds / 5) - 1
			if maxRecoveryAttempts < 1 {
				maxRecoveryAttempts = 1
			}
			emitProgress(inferResearchPhase(activeGoal(), state, false), round+1,
				fmt.Sprintf("Auto-recovering from loop (attempt %d/%d)...", stallRecoveryLevel, maxRecoveryAttempts))
			if hadLiveSteering {
				msgs = append(msgs, steeredMsg)
			}
		}

		emitProgress(inferResearchPhase(activeGoal(), state, researchCompleted), round+1, "Preparing next round...")
	}
}

func mergeStreamedToolCalls(existing, incoming []ollama.ToolCall) []ollama.ToolCall {
	if len(incoming) == 0 {
		return existing
	}
	byIdx := make(map[int]ollama.ToolCall, len(existing)+len(incoming))
	allZeroExisting := len(existing) > 1
	if allZeroExisting {
		for _, tc := range existing {
			if tc.Function.Index != 0 {
				allZeroExisting = false
				break
			}
		}
	}
	for i, tc := range existing {
		slot := tc.Function.Index
		if allZeroExisting {
			slot = i
		}
		cp := tc
		cp.Function.Index = slot
		cp.Function.Arguments = append(json.RawMessage(nil), tc.Function.Arguments...)
		byIdx[slot] = cp
	}
	allZeroIncoming := len(incoming) > 1
	if allZeroIncoming {
		for _, tc := range incoming {
			if tc.Function.Index != 0 {
				allZeroIncoming = false
				break
			}
		}
	}
	for i, tc := range incoming {
		slot := tc.Function.Index
		if allZeroIncoming {
			slot = i
		}
		cp := tc
		cp.Function.Index = slot
		cp.Function.Arguments = append(json.RawMessage(nil), tc.Function.Arguments...)
		if prev, ok := byIdx[slot]; ok {
			if cp.Function.Name == "" {
				cp.Function.Name = prev.Function.Name
			}
			if len(cp.Function.Arguments) == 0 && len(prev.Function.Arguments) > 0 {
				cp.Function.Arguments = append(json.RawMessage(nil), prev.Function.Arguments...)
			}
		}
		byIdx[slot] = cp
	}
	keys := make([]int, 0, len(byIdx))
	for k := range byIdx {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make([]ollama.ToolCall, 0, len(keys))
	for _, k := range keys {
		out = append(out, byIdx[k])
	}
	return out
}

func (s *Server) chatWithModelWatched(ctx context.Context, req ollama.ChatRequest, firstTimeout, idleTimeout time.Duration, onChunk func(ollama.ChatChunk) error) error {
	if firstTimeout <= 0 && idleTimeout <= 0 {
		return s.chatWithModel(ctx, req, onChunk)
	}
	waitDur := firstTimeout
	if waitDur <= 0 {
		waitDur = idleTimeout
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	activityCh := make(chan struct{}, 1)
	doneCh := make(chan struct{})
	var stalled atomic.Bool
	var stalledDur atomic.Int64

	go func() {
		curDur := waitDur
		timer := time.NewTimer(curDur)
		defer timer.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-callCtx.Done():
				return
			case <-activityCh:
				if idleTimeout <= 0 {
					return
				}
				curDur = idleTimeout
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(curDur)
			case <-timer.C:
				stalledDur.Store(int64(curDur))
				stalled.Store(true)
				cancel()
				return
			}
		}
	}()

	err := s.chatWithModel(callCtx, req, func(ev ollama.ChatChunk) error {
		select {
		case activityCh <- struct{}{}:
		default:
		}
		if onChunk != nil {
			return onChunk(ev)
		}
		return nil
	})
	close(doneCh)

	if stalled.Load() && ctx.Err() == nil {
		return fmt.Errorf("%w: no response from model for %s", errDeepResearchStreamStall, time.Duration(stalledDur.Load()))
	}
	return err
}

func (s *Server) chatWithModelWithRetry(ctx context.Context, req ollama.ChatRequest, onChunk func(ollama.ChatChunk) error) error {
	var lastErr error
	for attempt := 0; attempt <= len(deepResearchRetryDelays); attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Never retry mid-stream if chunks already arrived; only retry pre-stream failures.
		chunkSeen := false
		err := s.chatWithModelWatched(ctx, req, deepResearchFirstChunkTimeout, deepResearchChunkIdleTimeout, func(ev ollama.ChatChunk) error {
			chunkSeen = true
			return onChunk(ev)
		})
		if err == nil {
			return nil
		}
		lastErr = err
		if ctx.Err() != nil || chunkSeen || errors.Is(err, errDeepResearchStreamStall) || errors.Is(err, errDeepResearchThinkingLoop) || isPromptTooLongError(err) || isOllamaToolParseError(err) || attempt >= len(deepResearchRetryDelays) {
			return err
		}
		delay := deepResearchRetryDelays[attempt]
		log.Printf("[deep-research] chat attempt %d failed (%v); retrying in %s", attempt+1, err, delay)
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return lastErr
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
	if name != "write_file" && name != "patch_file" && name != "replace_in_file" && name != "append_to_file" {
		return ""
	}
	p, _ := parseToolArgs(rawArgs)["path"].(string)
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(p)), "./")
	if norm == "index.html" {
		return "Error: In Deep Research mode, 'index.html' is automatically compiled by 'research_publish_article', 'research_append_section', and 'research_edit_section'. Do NOT write 'index.html' directly."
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

func normalizeFetchTarget(rawArgs json.RawMessage) (string, string) {
	rawURL, _ := parseToolArgs(rawArgs)["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL, ""
	}
	u.Fragment = ""
	return u.String(), strings.ToLower(u.Hostname())
}

func inferResearchPhase(goal *researchGoal, st *researchState, completed bool) string {
	if completed || (goal != nil && goal.Status == "completed") {
		return "completed"
	}
	if goal == nil || len(goal.Steps) == 0 {
		return "planning"
	}
	// After an auditor rejection with every step closed, the model is fixing
	// auditor defects — surface that honestly instead of "publishing".
	if goal.AuditPasses > 0 {
		allClosed := true
		for _, step := range goal.Steps {
			if step.Status == "pending" || step.Status == "in_progress" {
				allClosed = false
				break
			}
		}
		if allClosed {
			return "auditing"
		}
	}
	// The server-opened audit-fix step is in_progress while the model fixes
	// auditor defects — that is auditing, not publishing.
	for _, step := range goal.Steps {
		if step.Status == "in_progress" && strings.HasPrefix(step.ID, "auditfix-") {
			return "auditing"
		}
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

func countResearchStepProgress(goal *researchGoal) (done, total int) {
	if goal == nil {
		return 0, 0
	}
	for _, s := range goal.Steps {
		total++
		if s.Status == "done" || s.Status == "blocked" {
			done++
		}
	}
	return done, total
}

func firstOpenResearchStep(goal *researchGoal) *researchStep {
	if goal == nil {
		return nil
	}
	for i := range goal.Steps {
		if goal.Steps[i].Status == "in_progress" && isUserDirectiveStepID(goal.Steps[i].ID) {
			return &goal.Steps[i]
		}
	}
	for i := range goal.Steps {
		if goal.Steps[i].Status == "pending" && isUserDirectiveStepID(goal.Steps[i].ID) {
			return &goal.Steps[i]
		}
	}
	for i := range goal.Steps {
		if goal.Steps[i].Status == "in_progress" {
			return &goal.Steps[i]
		}
	}
	for i := range goal.Steps {
		if goal.Steps[i].Status == "pending" {
			return &goal.Steps[i]
		}
	}
	return nil
}

func diagnoseMalformedToolArgs(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if parseToolArgs(raw) != nil {
		return ""
	}
	return fmt.Sprintf("Error: tool call arguments were truncated or invalid JSON (%d bytes). Do NOT write multiple articles or huge bodies in a single turn. Call ONE tool per turn: create a compact article foundation with 'research_publish_article' (~400-600 words), then expand one section per turn with 'research_append_section'.", len(raw))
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
) (out string, completedNow bool, progressMade bool, auditRejected bool, err error) {
	if msg := diagnoseMalformedToolArgs(rawArgs); msg != "" {
		return msg, false, false, false, nil
	}
	m := parseToolArgs(rawArgs)
	switch name {
	case "research_plan":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, false, nil
		}
		portalIdentityNotice := ""
		pt, _ := m["portal_title"].(string)
		pt = strings.TrimSpace(pt)
		ps, _ := m["portal_subtitle"].(string)
		ps = strings.TrimSpace(ps)
		if portalIdentityLocked(state, activeGoal) {
			if (pt != "" && pt != state.PortalTitle) || (ps != "" && ps != state.PortalSubtitle) {
				portalIdentityNotice = fmt.Sprintf("Portal title/subtitle are stable across follow-up directives and revisions; kept title %q. Only rename the portal if the user explicitly asks to.", state.PortalTitle)
			}
		} else {
			if pt != "" {
				state.PortalTitle = pt
			}
			if ps != "" {
				state.PortalSubtitle = ps
			}
		}
		if rawBrief, ok := m["brief"].(map[string]any); ok && (activeGoal.Brief == nil || len(activeGoal.Directives) == 0) {
			if bBytes, err := json.Marshal(rawBrief); err == nil {
				var pb researchGoalBrief
				if json.Unmarshal(bBytes, &pb) == nil && strings.TrimSpace(pb.Objective) != "" {
					pb.Objective = strings.TrimSpace(pb.Objective)
					pb.FocusAreas = cleanUniqueStrings(pb.FocusAreas)
					pb.Constraints = cleanUniqueStrings(pb.Constraints)
					pb.OutOfScope = cleanUniqueStrings(pb.OutOfScope)
					prevVer := 0
					if activeGoal.Brief != nil {
						prevVer = activeGoal.Brief.Version
					}
					pb.Version = prevVer + 1
					pb.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
					activeGoal.Brief = &pb
				}
			}
		}
		rawSteps, ok := m["steps"].([]any)
		if !ok || len(rawSteps) == 0 {
			return "Error: 'steps' array with at least one step is required", false, false, false, nil
		}
		nowTime := time.Now().UTC()
		nowStr := nowTime.Format(time.RFC3339Nano)
		prevTiming := make(map[string]researchStep, len(activeGoal.Steps))
		for _, st := range activeGoal.Steps {
			prevTiming[st.ID] = st
		}
		prevOrder := append([]researchStep(nil), activeGoal.Steps...)
		var downgradedPending []string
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

			applyStepTiming := func(st *researchStep) {
				if status == "in_progress" {
					st.CompletedAt = ""
					if st.StartedAt == "" {
						st.StartedAt = nowStr
					}
				} else if status == "done" || status == "blocked" {
					if st.CompletedAt == "" {
						st.CompletedAt = nowStr
						if st.StartedAt != "" {
							if startedT, err := time.Parse(time.RFC3339Nano, st.StartedAt); err == nil {
								if d := nowTime.Sub(startedT).Milliseconds(); d > 0 {
									st.ElapsedMs += d
								}
							}
						}
					}
				}
			}

			if existingIdx, found := byID[id]; found {
				activeGoal.Steps[existingIdx].Title = title
				if kind != "" {
					activeGoal.Steps[existingIdx].Kind = kind
				}
				activeGoal.Steps[existingIdx].Status = status
				if notes != "" {
					activeGoal.Steps[existingIdx].Notes = notes
				}
				applyStepTiming(&activeGoal.Steps[existingIdx])
				if activeGoal.Steps[existingIdx].Status == "done" && researchStepNotesSayPending(activeGoal.Steps[existingIdx].Notes) {
					activeGoal.Steps[existingIdx].Status = "pending"
					activeGoal.Steps[existingIdx].CompletedAt = ""
					downgradedPending = append(downgradedPending, title)
				}
			} else {
				newStep := researchStep{
					ID:     id,
					Title:  title,
					Kind:   kind,
					Status: status,
					Notes:  notes,
				}
				if prev, hadPrev := prevTiming[id]; hadPrev {
					newStep.StartedAt = prev.StartedAt
					newStep.CompletedAt = prev.CompletedAt
					newStep.ElapsedMs = prev.ElapsedMs
				}
				applyStepTiming(&newStep)
				if newStep.Status == "done" && researchStepNotesSayPending(newStep.Notes) {
					newStep.Status = "pending"
					newStep.CompletedAt = ""
					downgradedPending = append(downgradedPending, title)
				}
				byID[id] = len(activeGoal.Steps)
				activeGoal.Steps = append(activeGoal.Steps, newStep)
			}
		}
		if replace {
			for _, oldStep := range prevOrder {
				if isUserDirectiveStepID(oldStep.ID) && (oldStep.Status == "pending" || oldStep.Status == "in_progress") {
					if _, present := byID[oldStep.ID]; !present {
						activeGoal.Steps = insertResearchStepBeforeRegularOpen(activeGoal.Steps, oldStep)
						byID[oldStep.ID] = 1
					}
				}
			}
		}
		promoteActiveUserDirectiveStep(activeGoal, nowTime)
		hasInProgress := false
		for _, st := range activeGoal.Steps {
			if st.Status == "in_progress" {
				hasInProgress = true
				break
			}
		}
		if !hasInProgress {
			for i := range activeGoal.Steps {
				if activeGoal.Steps[i].Status == "pending" {
					if activeGoal.Steps[i].StartedAt == "" {
						activeGoal.Steps[i].StartedAt = nowStr
					}
					break
				}
			}
		}
		if len(activeGoal.Steps) == 0 {
			return "Error: no valid steps found in 'steps'", false, false, false, nil
		}
		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		// Living draft: refresh the visible web on every plan update (title,
		// brief, step check-offs) instead of only when chapters publish.
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		emitArtifactPreviewUpdate(sink, ts, state, artifactLoaded)
		checklist := formatResearchChecklist(activeGoal, state)
		if len(downgradedPending) > 0 {
			checklist += fmt.Sprintf("\n\nNOTE: step(s) submitted as done whose notes describe pending work were kept pending (finish the work, update the notes, then mark done): %s", strings.Join(downgradedPending, "; "))
		}
		if portalIdentityNotice != "" {
			checklist += "\n\nNOTE: " + portalIdentityNotice
		}
		return checklist, false, true, false, nil

	case "research_publish_article":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, false, nil
		}
		if body.WebTools != nil && *body.WebTools && totalFetchedSources(state) == 0 && len(activeGoal.Experiments) == 0 {
			return "Error: EVIDENCE-FIRST GATE — cannot publish an article before gathering primary evidence. Search and fetch primary pages via 'web_search' + 'web_fetch' (or run verified 'exec' commands) first — NEVER write articles from unverified pretraining memory.", false, false, false, nil
		}
		title, _ := m["title"].(string)
		title = strings.TrimSpace(title)
		markdown, _ := m["markdown"].(string)
		if title == "" || strings.TrimSpace(markdown) == "" {
			return "Error: 'title' and 'markdown' are required for research_publish_article", false, false, false, nil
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

		rawCites := mergeResearchCitations(parseIntSliceAny(m["citations"]), extractInlineCitationIDs(markdown))
		citations, invalidCites := partitionCitations(rawCites, state.Sources)
		if len(invalidCites) > 0 && len(citations) == 0 && len(state.Sources) > 0 {
			return fmt.Sprintf("Error: article cites non-existent Source Ledger ID(s) %v. Valid source IDs: %s. Only cite sources returned by web_search/web_fetch.",
				invalidCites, formatValidSourceRange(state.Sources)), false, false, false, nil
		}

		benchmarks := parseResearchBenchmarks(m["benchmarks"])
		timeline := parseResearchTimeline(m["timeline"], state.Sources)
		for _, ev := range timeline {
			citations = mergeResearchCitations(citations, ev.SourceIDs)
		}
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
			targetGoalID := state.Articles[updatedIdx].GoalID
			if targetGoalID <= 0 {
				targetGoalID = activeGoal.ID
			}
			state.Articles[updatedIdx] = researchArticle{
				Slug:       slug,
				GoalID:     targetGoalID,
				Order:      order,
				Category:   category,
				Title:      title,
				Summary:    summary,
				Markdown:   markdown,
				Citations:  citations,
				Benchmarks: benchmarks,
				Timeline:   timeline,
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
				Timeline:   timeline,
				UpdatedAt:  now,
			})
		}
		activeGoal.TouchedArticleSlugs = appendUniqueString(activeGoal.TouchedArticleSlugs, slug)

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
			return "", false, false, false, err
		}
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, false, err
		}

		emitArtifactPreviewUpdate(sink, ts, state, artifactLoaded)
		q := analyzeArticleQuality(markdown)
		resp := fmt.Sprintf("Published article %q (%s) [order=%d, words=%d, prose_words=%d, sections=%d, citations=%d, benchmarks=%d, timeline=%d]. Web portal index.html updated.",
			title, slug, order, q.TotalWords, q.ProseWords, q.HeadingCount, len(citations), len(benchmarks), len(timeline))
		if q.TotalWords < profile.MinWordsPerArticle || q.HeadingCount < profile.MinHeadingsPerArticle {
			resp += fmt.Sprintf("\n\nDRAFT WARNING: Depth %q requires >= %d words and >= %d subsections per article (this draft has %d words, %d sections). Call 'research_append_section' on slug %q to add detailed explanations, concrete examples, caveats, and [N] citations.",
				profile.Level, profile.MinWordsPerArticle, profile.MinHeadingsPerArticle, q.TotalWords, q.HeadingCount, slug)
		}
		if pending := pendingPhaseStepTitles(activeGoal); len(pending) > 0 {
			resp += fmt.Sprintf("\n\nPLAN SYNC NOTE: this chapter was published while %d earlier-phase step(s) are still pending: %s. If that exploration is already done, tick those steps now via 'research_plan' with an evidence note; published chapters must not run ahead of pending Explore steps.",
				len(pending), strings.Join(pending, "; "))
		}
		if len(invalidCites) > 0 && len(citations) > 0 {
			resp += fmt.Sprintf("\n\nCITATION NOTE: Ignored out-of-range bracketed reference(s) %v (valid Source Ledger IDs: %s). Only valid citations %v were linked; if any ignored number was meant to be a citation, fix it with 'research_edit_section'.",
				invalidCites, formatValidSourceRange(state.Sources), citations)
		}
		if body.WebTools != nil && *body.WebTools && len(state.Concepts) == 0 && totalFetchedSources(state) > 0 {
			resp += "\n\n[CONCEPT STORE TIP]: Record key verified definitions, boundaries, and distinctions with 'research_save_concept' (citing fetched source IDs) so later chapters and checkpoints never drift into pretraining assumptions."
		}
		resp += activeUserDirectiveReminder(activeGoal, state, "edit")
		return resp, false, true, false, nil

	case "research_append_section":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, false, nil
		}
		slug, _ := m["slug"].(string)
		slug = sanitizeResearchSlug(slug)
		heading, _ := m["heading"].(string)
		heading = strings.TrimSpace(strings.TrimLeft(heading, "# "))
		markdown, _ := m["markdown"].(string)
		markdown = strings.TrimSpace(markdown)
		if slug == "" || heading == "" || markdown == "" {
			return "Error: 'slug', 'heading', and 'markdown' are required for research_append_section", false, false, false, nil
		}
		idx := -1
		for i := range state.Articles {
			if state.Articles[i].Slug == slug {
				idx = i
				break
			}
		}
		if idx < 0 {
			var slugs []string
			for _, a := range state.Articles {
				slugs = append(slugs, a.Slug)
			}
			return fmt.Sprintf("Error: article %q not found. Existing slugs: %v", slug, slugs), false, false, false, nil
		}

		rawCites := mergeResearchCitations(parseIntSliceAny(m["citations"]), extractInlineCitationIDs(markdown))
		newCites, invalidCites := partitionCitations(rawCites, state.Sources)
		if len(invalidCites) > 0 && len(newCites) == 0 && len(state.Sources) > 0 {
			return fmt.Sprintf("Error: section cites non-existent Source Ledger ID(s) %v. Valid source IDs: %s.",
				invalidCites, formatValidSourceRange(state.Sources)), false, false, false, nil
		}

		art := &state.Articles[idx]
		art.Markdown = strings.TrimRight(art.Markdown, "\n") + "\n\n## " + heading + "\n\n" + markdown
		art.Citations = mergeResearchCitations(art.Citations, newCites)
		if extraBench := parseResearchBenchmarks(m["benchmarks"]); len(extraBench) > 0 {
			art.Benchmarks = append(art.Benchmarks, extraBench...)
		}
		art.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		activeGoal.TouchedArticleSlugs = appendUniqueString(activeGoal.TouchedArticleSlugs, art.Slug)

		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, false, err
		}

		emitArtifactPreviewUpdate(sink, ts, state, artifactLoaded)
		q := analyzeArticleQuality(art.Markdown)
		resp := fmt.Sprintf("Appended section %q to %q (%s). Totals: words=%d/%d, prose_words=%d, sections=%d/%d, examples=%d, citations=%d.",
			heading, art.Title, art.Slug, q.TotalWords, profile.MinWordsPerArticle, q.ProseWords, q.HeadingCount, profile.MinHeadingsPerArticle, q.ExampleBlocks, len(art.Citations))
		if len(invalidCites) > 0 && len(newCites) > 0 {
			resp += fmt.Sprintf("\n\nCITATION NOTE: Ignored out-of-range bracketed reference(s) %v (valid Source Ledger IDs: %s). Only valid citations %v were linked; if any ignored number was meant to be a citation, fix it with 'research_edit_section'.",
				invalidCites, formatValidSourceRange(state.Sources), newCites)
		}
		resp += activeUserDirectiveReminder(activeGoal, state, "edit")
		return resp, false, true, false, nil

	case "research_edit_section":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, false, nil
		}
		slug, _ := m["slug"].(string)
		slug = sanitizeResearchSlug(slug)
		heading, _ := m["heading"].(string)
		heading = strings.TrimSpace(strings.TrimLeft(heading, "# "))
		markdown, _ := m["markdown"].(string)
		markdown = strings.TrimSpace(markdown)
		if slug == "" || heading == "" || markdown == "" {
			return "Error: 'slug', 'heading', and 'markdown' are required for research_edit_section", false, false, false, nil
		}
		idx := -1
		for i := range state.Articles {
			if state.Articles[i].Slug == slug {
				idx = i
				break
			}
		}
		if idx < 0 {
			var slugs []string
			for _, a := range state.Articles {
				slugs = append(slugs, a.Slug)
			}
			return fmt.Sprintf("Error: article %q not found. Existing slugs: %v", slug, slugs), false, false, false, nil
		}

		rawCites := mergeResearchCitations(parseIntSliceAny(m["citations"]), extractInlineCitationIDs(markdown))
		newCites, invalidCites := partitionCitations(rawCites, state.Sources)
		if len(invalidCites) > 0 && len(newCites) == 0 && len(state.Sources) > 0 {
			return fmt.Sprintf("Error: section cites non-existent Source Ledger ID(s) %v. Valid source IDs: %s.",
				invalidCites, formatValidSourceRange(state.Sources)), false, false, false, nil
		}

		art := &state.Articles[idx]
		updatedMD, replaced := replaceMarkdownSection(art.Markdown, heading, markdown)
		art.Markdown = updatedMD
		art.Citations = mergeResearchCitations(art.Citations, newCites)
		if extraBench := parseResearchBenchmarks(m["benchmarks"]); len(extraBench) > 0 {
			art.Benchmarks = append(art.Benchmarks, extraBench...)
		}
		art.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		activeGoal.TouchedArticleSlugs = appendUniqueString(activeGoal.TouchedArticleSlugs, art.Slug)

		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, false, err
		}

		emitArtifactPreviewUpdate(sink, ts, state, artifactLoaded)
		q := analyzeArticleQuality(art.Markdown)
		action := "Appended new section"
		if replaced {
			action = "Replaced section"
		}
		resp := fmt.Sprintf("%s %q in %q (%s). Totals: words=%d/%d, prose_words=%d, sections=%d/%d, examples=%d, citations=%d.",
			action, heading, art.Title, art.Slug, q.TotalWords, profile.MinWordsPerArticle, q.ProseWords, q.HeadingCount, profile.MinHeadingsPerArticle, q.ExampleBlocks, len(art.Citations))
		if q.TotalWords < profile.MinWordsPerArticle || q.HeadingCount < profile.MinHeadingsPerArticle {
			resp += fmt.Sprintf("\n\nDRAFT WARNING: Depth %q requires >= %d words and >= %d subsections per article (currently %d words, %d sections). Expand remaining sections with 'research_append_section' or 'research_edit_section'.",
				profile.Level, profile.MinWordsPerArticle, profile.MinHeadingsPerArticle, q.TotalWords, q.HeadingCount)
		}
		if len(invalidCites) > 0 && len(newCites) > 0 {
			resp += fmt.Sprintf("\n\nCITATION NOTE: Ignored out-of-range bracketed reference(s) %v (valid Source Ledger IDs: %s). Only valid citations %v were linked; if any ignored number was meant to be a citation, fix it with 'research_edit_section'.",
				invalidCites, formatValidSourceRange(state.Sources), newCites)
		}
		resp += activeUserDirectiveReminder(activeGoal, state, "edit")
		return resp, false, true, false, nil

	case "research_delete_article":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, false, nil
		}
		slug, _ := m["slug"].(string)
		slug = sanitizeResearchSlug(slug)
		if slug == "" {
			return "Error: 'slug' is required for research_delete_article", false, false, false, nil
		}
		if len(state.Articles) <= 1 {
			return "Error: cannot delete the only remaining article in the portal; edit or rewrite it in place with 'research_edit_section' or 'research_publish_article' instead.", false, false, false, nil
		}
		delIdx := -1
		for i := range state.Articles {
			if state.Articles[i].Slug == slug {
				delIdx = i
				break
			}
		}
		if delIdx < 0 {
			var slugs []string
			for _, a := range state.Articles {
				slugs = append(slugs, a.Slug)
			}
			return fmt.Sprintf("Error: article %q not found. Existing slugs: %v", slug, slugs), false, false, false, nil
		}
		removedTitle := state.Articles[delIdx].Title
		reason, _ := m["reason"].(string)
		reason = strings.TrimSpace(reason)
		state.Articles = append(state.Articles[:delIdx], state.Articles[delIdx+1:]...)
		for i := range state.Articles {
			state.Articles[i].Order = i + 1
		}
		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		emitArtifactPreviewUpdate(sink, ts, state, artifactLoaded)
		resp := fmt.Sprintf("Removed redundant article %q (slug=%q; reason=%q). Remaining portal articles re-ordered cleanly (%d total).",
			removedTitle, slug, reason, len(state.Articles))
		resp += activeUserDirectiveReminder(activeGoal, state, "edit")
		return resp, false, true, false, nil

	case "research_get_article":
		slug, _ := m["slug"].(string)
		slug = sanitizeResearchSlug(slug)
		if slug == "" {
			return "Error: 'slug' is required for research_get_article", false, false, false, nil
		}
		for _, a := range state.Articles {
			if a.Slug == slug {
				q := analyzeArticleQuality(a.Markdown)
				return fmt.Sprintf("Title: %s\nSlug: %s\nGoalID: %d | Order: %d | Category: %s\nMetrics: %d words (%d prose), %d sections, %d example/table/quote blocks, citations=%v\nSummary: %s\n\n%s",
					a.Title, a.Slug, a.GoalID, a.Order, a.Category, q.TotalWords, q.ProseWords, q.HeadingCount, q.ExampleBlocks, a.Citations, a.Summary, a.Markdown), false, false, false, nil
			}
		}
		return fmt.Sprintf("Error: article %q not found", slug), false, false, false, nil

	case "research_read_source":
		id := int(numFromAny(m["id"]))
		if id <= 0 {
			return "Error: 'id' (positive integer Source Ledger ID) is required for research_read_source", false, false, false, nil
		}
		var foundSrc *researchSource
		for i := range state.Sources {
			if state.Sources[i].ID == id {
				foundSrc = &state.Sources[i]
				break
			}
		}
		if foundSrc == nil {
			return fmt.Sprintf("Error: Source Ledger ID [%d] not found. Valid source IDs: %s.", id, formatValidSourceRange(state.Sources)), false, false, false, nil
		}
		limit := int(numFromAny(m["limit"]))
		if limit <= 0 {
			limit = 10000
		}
		if limit < 1000 {
			limit = 1000
		}
		if limit > 16000 {
			limit = 16000
		}
		offset := int(numFromAny(m["offset"]))
		if offset < 0 {
			offset = 0
		}
		query, _ := m["query"].(string)
		query = strings.TrimSpace(query)

		rawBytes, readErr := os.ReadFile(researchSourceFilePath(artifactDir, id))
		if readErr != nil {
			return fmt.Sprintf("Source [%d]: %s (%s)\nFetched: %t\nSnippet: %s\n\nFull text is not saved on disk (it was only recorded from search snippets). Call 'web_fetch' with url=%q if you need the full page.",
				foundSrc.ID, foundSrc.Title, foundSrc.URL, foundSrc.Fetched, foundSrc.Snippet, foundSrc.URL), false, false, false, nil
		}
		fullText := sanitizeDeepResearchControlTokens(string(rawBytes))
		totalRunes := utf8.RuneCountInString(fullText)
		if query != "" {
			excerpts := extractSourceQueryExcerpts(fullText, query, limit)
			return fmt.Sprintf("Source [%d] (%s) — query=%q (total saved: %d chars):\n\n%s",
				foundSrc.ID, foundSrc.URL, query, totalRunes, excerpts), false, false, false, nil
		}
		runes := []rune(fullText)
		if offset >= len(runes) {
			return fmt.Sprintf("Source [%d] (%s) has %d chars; requested offset=%d is past the end.",
				foundSrc.ID, foundSrc.URL, len(runes), offset), false, false, false, nil
		}
		end := offset + limit
		if end > len(runes) {
			end = len(runes)
		}
		slice := string(runes[offset:end])
		header := fmt.Sprintf("Source [%d] (%s) — showing chars %d..%d of %d:\n\n",
			foundSrc.ID, foundSrc.URL, offset, end, len(runes))
		if end < len(runes) {
			slice += fmt.Sprintf("\n\n[Truncated at %d/%d chars — use 'research_read_source' with id=%d and offset=%d for more, or pass 'query']",
				end, len(runes), foundSrc.ID, end)
		}
		return header + slice, false, false, false, nil

	case "research_save_concept":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, false, nil
		}
		webOn := body.WebTools != nil && *body.WebTools
		concept, updated, errMsg := upsertResearchConcept(state, activeGoal, webOn, m)
		if errMsg != "" {
			return errMsg, false, false, false, nil
		}
		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		if artifactLoaded != nil && *artifactLoaded {
			_ = writeResearchPortalAndMeta(artifactDir, state)
		}
		verb := "Saved"
		if updated {
			verb = "Updated"
		}
		return fmt.Sprintf("%s verified concept %q (id=%q, aliases=%d, facts=%d, distinctions=%d, sources=%v, total_concepts=%d). Consult via 'research_lookup' anytime.",
			verb, concept.Term, concept.ID, len(concept.Aliases), len(concept.Facts), len(concept.Distinctions), concept.SourceIDs, len(state.Concepts)), false, true, false, nil

	case "research_lookup":
		q, _ := m["query"].(string)
		scope, _ := m["scope"].(string)
		limit := int(numFromAny(m["limit"]))
		return lookupResearchKnowledge(artifactDir, state, q, scope, limit), false, false, false, nil

	case "research_status":
		return formatResearchStatusReport(state, activeGoal, profile), false, false, false, nil

	case "finish_research":
		if activeGoal == nil {
			return "Error: no active research goal", false, false, false, nil
		}
		summary, _ := m["summary"].(string)
		summary = strings.TrimSpace(summary)
		if summary == "" {
			return "Error: 'summary' is required for finish_research", false, false, false, nil
		}

		if errMsg := validateDeepResearchGate(state, activeGoal, profile); errMsg != "" {
			return "FINISH REJECTED (incomplete checks):\n" + errMsg, false, false, false, nil
		}

		if activeGoal.AuditPasses < profile.MaxAuditRejections {
			sink.Send("research_progress", buildResearchProgressPayload(activeGoal, state, profile, "auditing", 0, "Auditing 100% goal coverage...", activeGoal.ElapsedMs, 0))
			stopHeartbeat := startAuditStatusHeartbeat(ctx, onStatus)
			verdict, auditErr := s.auditDeepResearchGoal(ctx, body, state, activeGoal, profile, summary)
			stopHeartbeat()
			if auditErr != nil {
				log.Printf("[deep-research] audit skipped due to model call error: %v", auditErr)
			} else if !verdict.Complete && len(verdict.Missing) > 0 {
				activeGoal.AuditPasses++
				activeGoal.AuditNote = strings.TrimSpace(verdict.Verdict)
				if activeGoal.AuditNote == "" {
					activeGoal.AuditNote = strings.Join(verdict.Missing, "; ")
				}
				ensureAuditFixStep(activeGoal, profile.MaxAuditRejections)
				downgradePendingNotesSteps(activeGoal)
				_ = saveResearchState(artifactDir, state)
				_ = writeResearchPortalAndMeta(artifactDir, state)
				emitArtifactPreviewUpdate(sink, ts, state, artifactLoaded)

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
				msg.WriteString("Fix ONLY the defects listed above (the server opened an 'Audit fix' plan step scoped to them; update 'research_plan' if needed, 'web_fetch' any needed sources, expand articles via 'research_append_section' or publish new articles). Do not start new exploration or unrelated polish. Then call 'finish_research' again promptly.")
				return msg.String(), false, true, true, nil
			} else if verdict.Verdict != "" {
				activeGoal.AuditNote = verdict.Verdict
			}
		}

		activeGoal.Status = "completed"
		activeGoal.Summary = summary
		activeGoal.CompletedAt = time.Now().UTC().Format(time.RFC3339)
		completeAuditFixSteps(activeGoal)
		completePolishSteps(activeGoal)
		if err := saveResearchState(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		if err := writeResearchPortalAndMeta(artifactDir, state); err != nil {
			return "", false, false, false, err
		}
		emitArtifactPreviewUpdate(sink, ts, state, artifactLoaded)
		sink.Send("research_progress", buildResearchProgressPayload(activeGoal, state, profile, "completed", 0, "", activeGoal.ElapsedMs, 0))
		return fmt.Sprintf("Research Goal #%d verified and completed! Portal '%s' is live with %d article(s) and %d source(s). Now present a clear, well-structured final report to the user summarizing the findings and the portal sections.",
			activeGoal.ID, state.PortalTitle, len(state.Articles), len(state.Sources)), true, true, false, nil
	}
	return fmt.Sprintf("Error: unknown research tool %q", name), false, false, false, nil
}

func emitArtifactPreviewUpdate(sink chatSink, ts string, state *researchState, artifactLoaded *bool) {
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
}

func startPrefillWaitHeartbeat(ctx context.Context, onTick func(elapsed time.Duration)) func() {
	if onTick == nil || deepResearchWaitHeartbeatEvery <= 0 {
		return func() {}
	}
	done := make(chan struct{})
	var stopOnce sync.Once
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		started := time.Now()
		ticker := time.NewTicker(deepResearchWaitHeartbeatEvery)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				onTick(time.Since(started))
			}
		}
	}()
	return func() {
		stopOnce.Do(func() {
			close(done)
		})
		wg.Wait()
	}
}

func startAuditStatusHeartbeat(ctx context.Context, onStatus func(string)) func() {
	if onStatus == nil {
		return func() {}
	}
	onStatus("Auditing 100% goal coverage...")
	done := make(chan struct{})
	var stopOnce sync.Once
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		started := time.Now()
		ticker := time.NewTicker(deepResearchAuditHeartbeatEvery)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				secs := int(time.Since(started).Seconds())
				onStatus(fmt.Sprintf("Auditing goal coverage (%ds)...", secs))
			}
		}
	}()
	return func() {
		stopOnce.Do(func() {
			close(done)
		})
		wg.Wait()
	}
}

func describeDeepResearchToolActivity(name string, rawArgs json.RawMessage) string {
	m := parseToolArgs(rawArgs)
	switch name {
	case "web_search":
		if q, _ := m["query"].(string); strings.TrimSpace(q) != "" {
			return "Searching web: " + truncateToolPreview(strings.TrimSpace(q), 44)
		}
		return "Searching web..."
	case "web_fetch":
		if _, host := normalizeFetchTarget(rawArgs); host != "" {
			return "Fetching " + host + "..."
		}
		return "Fetching web page..."
	case "research_publish_article":
		if slug, _ := m["slug"].(string); strings.TrimSpace(slug) != "" {
			return "Publishing article: " + strings.TrimSpace(slug)
		}
		return "Publishing article..."
	case "research_append_section":
		if slug, _ := m["slug"].(string); strings.TrimSpace(slug) != "" {
			return "Appending section to " + strings.TrimSpace(slug)
		}
		return "Appending article section..."
	case "research_edit_section":
		slug, _ := m["slug"].(string)
		heading, _ := m["heading"].(string)
		if strings.TrimSpace(slug) != "" && strings.TrimSpace(heading) != "" {
			return fmt.Sprintf("Editing section in %s: %s", strings.TrimSpace(slug), truncateToolPreview(strings.TrimSpace(heading), 40))
		}
		if strings.TrimSpace(slug) != "" {
			return "Editing section in " + strings.TrimSpace(slug)
		}
		return "Editing article section..."
	case "research_delete_article":
		if slug, _ := m["slug"].(string); strings.TrimSpace(slug) != "" {
			return "Removing redundant article: " + strings.TrimSpace(slug)
		}
		return "Removing redundant article..."
	case "research_plan":
		return "Updating research plan..."
	case "research_read_source":
		id := int(numFromAny(m["id"]))
		if q, _ := m["query"].(string); strings.TrimSpace(q) != "" && id > 0 {
			return fmt.Sprintf("Searching source #%d: %s", id, truncateToolPreview(strings.TrimSpace(q), 36))
		}
		if id > 0 {
			return fmt.Sprintf("Reading saved source #%d...", id)
		}
		return "Reading saved source..."
	case "research_save_concept":
		if term, _ := m["term"].(string); strings.TrimSpace(term) != "" {
			return "Saving verified concept: " + truncateToolPreview(strings.TrimSpace(term), 44)
		}
		return "Saving verified concept..."
	case "research_lookup":
		if q, _ := m["query"].(string); strings.TrimSpace(q) != "" {
			return "Looking up concepts & sources: " + truncateToolPreview(strings.TrimSpace(q), 40)
		}
		return "Looking up concepts & sources..."
	case "finish_research":
		return "Auditing 100% goal coverage..."
	case "patch_file":
		if path, _ := m["path"].(string); strings.TrimSpace(path) != "" {
			return "Patching " + strings.TrimSpace(path) + "..."
		}
		return "Patching file..."
	case "exec":
		if cmd, _ := m["command"].(string); strings.TrimSpace(cmd) != "" {
			return "Running command: " + truncateToolPreview(strings.TrimSpace(cmd), 40)
		}
		return "Running command..."
	default:
		return "Running " + name + "..."
	}
}

func buildResearchProgressPayload(goal *researchGoal, state *researchState, profile deepResearchProfile, phase string, round int, activity string, elapsedMs, roundElapsedMs int64) *ResearchProgress {
	if goal == nil {
		return nil
	}
	if elapsedMs <= 0 && goal.ElapsedMs > 0 {
		elapsedMs = goal.ElapsedMs
	}
	doneCount := 0
	currentStep := ""
	now := time.Now().UTC()
	steps := make([]ResearchProgressStep, 0, len(goal.Steps))
	for _, st := range goal.Steps {
		stepElapsed := st.ElapsedMs
		if (st.Status == "in_progress" || (st.Status == "pending" && currentStep == "")) && st.StartedAt != "" {
			if startedT, err := time.Parse(time.RFC3339Nano, st.StartedAt); err == nil {
				if d := now.Sub(startedT).Milliseconds(); d > 0 {
					stepElapsed += d
				}
			}
		}
		if st.Status == "done" || st.Status == "blocked" {
			doneCount++
		} else if currentStep == "" && st.Status == "in_progress" {
			currentStep = st.Title
		}
		steps = append(steps, ResearchProgressStep{
			ID:        st.ID,
			Title:     st.Title,
			Kind:      st.Kind,
			Status:    st.Status,
			ElapsedMs: stepElapsed,
		})
	}
	if currentStep == "" {
		if next := firstOpenResearchStep(goal); next != nil {
			currentStep = next.Title
		}
	}
	depth := goal.Depth
	if depth == "" {
		depth = profile.Level
	}
	return &ResearchProgress{
		GoalID:           goal.ID,
		Depth:            depth,
		Phase:            phase,
		CurrentStep:      currentStep,
		Activity:         strings.TrimSpace(activity),
		Round:            round,
		MaxRounds:        0, // unlimited / progress-driven
		ElapsedMs:        elapsedMs,
		RoundElapsedMs:   roundElapsedMs,
		StepsDone:        doneCount,
		StepsTotal:       len(goal.Steps),
		Steps:            steps,
		SourcesCount:     len(state.Sources),
		ConceptsCount:    len(state.Concepts),
		ArticlesCount:    len(state.Articles),
		ExperimentsCount: len(goal.Experiments),
		AuditNote:        goal.AuditNote,
		PortalTitle:      state.PortalTitle,
	}
}

// isServerDeclaredStepID reports steps the server itself opens (audit-fix
// and post-plan polish). They are visibility/budget bookkeeping for work
// that happens outside the model's plan, so they never block the gate.
// pendingPhaseStepTitles lists Outline:/Explore: steps still pending, so a
// publish that runs ahead of its exploration phases can be flagged back to
// the model in the tool result (plan ticks are self-reported and often lag).
func pendingPhaseStepTitles(goal *researchGoal) []string {
	if goal == nil {
		return nil
	}
	var out []string
	for _, st := range goal.Steps {
		if st.Status != "pending" {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(st.Title))
		if strings.HasPrefix(lower, "outline:") || strings.HasPrefix(lower, "explore:") {
			out = append(out, strings.TrimSpace(st.Title))
		}
	}
	return out
}

func isServerDeclaredStepID(id string) bool {
	return strings.HasPrefix(id, "auditfix-") || strings.HasPrefix(id, "polish-")
}

// allModelStepsClosed reports whether every model-authored step is done or
// blocked (server-declared steps are ignored).
func allModelStepsClosed(goal *researchGoal) bool {
	if goal == nil {
		return false
	}
	seen := false
	for _, st := range goal.Steps {
		if isServerDeclaredStepID(st.ID) {
			continue
		}
		seen = true
		if st.Status != "done" && st.Status != "blocked" {
			return false
		}
	}
	return seen
}

// ensurePolishStep opens (or returns) the visible server-declared step for
// voluntary post-plan polishing: article edits that keep happening after
// every plan step is closed, with no finish_research call. Without it that
// work is invisible in the plan and effectively unbounded.
func ensurePolishStep(goal *researchGoal) *researchStep {
	if goal == nil {
		return nil
	}
	// Reuse any open polish step (in_progress or pending), not just an
	// in_progress one: promoteActiveUserDirectiveStep pauses server steps to
	// pending when a user directive arrives, and opening a fresh step there
	// accumulated duplicate "Polish" rows in the plan.
	keepIdx := -1
	for i := range goal.Steps {
		st := &goal.Steps[i]
		if !strings.HasPrefix(st.ID, "polish-") {
			continue
		}
		if st.Status != "in_progress" && st.Status != "pending" {
			continue
		}
		if keepIdx < 0 || (st.Status == "in_progress" && goal.Steps[keepIdx].Status != "in_progress") {
			keepIdx = i
		}
	}
	if keepIdx >= 0 {
		keptID := goal.Steps[keepIdx].ID
		if countOpenPolishSteps(goal) > 1 {
			out := make([]researchStep, 0, len(goal.Steps))
			for i := range goal.Steps {
				st := goal.Steps[i]
				if i != keepIdx && strings.HasPrefix(st.ID, "polish-") && (st.Status == "pending" || st.Status == "in_progress") {
					continue
				}
				out = append(out, st)
			}
			goal.Steps = out
		}
		for i := range goal.Steps {
			if goal.Steps[i].ID == keptID {
				goal.Steps[i].Status = "in_progress"
				goal.Steps[i].CompletedAt = ""
				return &goal.Steps[i]
			}
		}
	}
	nextID := 1
	for _, st := range goal.Steps {
		if !strings.HasPrefix(st.ID, "polish-") {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(st.ID, "polish-")); err == nil && n >= nextID {
			nextID = n + 1
		}
	}
	goal.Steps = append(goal.Steps, researchStep{
		ID:     fmt.Sprintf("polish-%d", nextID),
		Title:  "Polish: post-plan improvements (server-declared)",
		Kind:   "write",
		Status: "in_progress",
		Notes:  "Server-declared: the model kept improving articles after every plan step closed. Remaining improvements must happen under this declared step; call finish_research when done polishing.",
	})
	return &goal.Steps[len(goal.Steps)-1]
}

func countOpenPolishSteps(goal *researchGoal) int {
	if goal == nil {
		return 0
	}
	n := 0
	for _, st := range goal.Steps {
		if strings.HasPrefix(st.ID, "polish-") && (st.Status == "pending" || st.Status == "in_progress") {
			n++
		}
	}
	return n
}

// completePolishSteps ticks every server-opened polish step done once
// finish_research is finally accepted.
func completePolishSteps(goal *researchGoal) {
	if goal == nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i := range goal.Steps {
		if strings.HasPrefix(goal.Steps[i].ID, "polish-") {
			goal.Steps[i].Status = "done"
			if goal.Steps[i].CompletedAt == "" {
				goal.Steps[i].CompletedAt = now
			}
		}
	}
}

// ensureAuditFixStep opens (or refreshes) the visible plan step for the
// current auditor-rejection pass, scoped to the listed defects. Auditor
// defect-fixing used to be invisible in the plan (all steps already done),
// which let the model polish indefinitely without a tracked scope.
func ensureAuditFixStep(goal *researchGoal, maxPasses int) {
	if goal == nil {
		return
	}
	id := fmt.Sprintf("auditfix-%d", goal.AuditPasses)
	title := fmt.Sprintf("Audit fix (pass %d/%d): address auditor defects", goal.AuditPasses, maxPasses)
	notes := truncateRunes(strings.TrimSpace(goal.AuditNote), 240)
	for i := range goal.Steps {
		if goal.Steps[i].ID == id {
			goal.Steps[i].Title = title
			goal.Steps[i].Kind = "verify"
			goal.Steps[i].Status = "in_progress"
			goal.Steps[i].Notes = notes
			goal.Steps[i].CompletedAt = ""
			return
		}
	}
	goal.Steps = append(goal.Steps, researchStep{ID: id, Title: title, Kind: "verify", Status: "in_progress", Notes: notes})
}

// completeAuditFixSteps ticks every server-opened audit-fix step done once
// finish_research is finally accepted.
func completeAuditFixSteps(goal *researchGoal) {
	if goal == nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i := range goal.Steps {
		if strings.HasPrefix(goal.Steps[i].ID, "auditfix-") {
			goal.Steps[i].Status = "done"
			if goal.Steps[i].CompletedAt == "" {
				goal.Steps[i].CompletedAt = now
			}
		}
	}
}

// downgradePendingNotesSteps reopens done steps whose notes still describe
// pending work. Returns how many steps were reopened.
func downgradePendingNotesSteps(goal *researchGoal) int {
	if goal == nil {
		return 0
	}
	n := 0
	for i := range goal.Steps {
		if goal.Steps[i].Status == "done" && researchStepNotesSayPending(goal.Steps[i].Notes) {
			goal.Steps[i].Status = "pending"
			goal.Steps[i].CompletedAt = ""
			n++
		}
	}
	return n
}

// researchStepNotesSayPending reports notes that describe unfinished work
// despite the step being submitted as done (e.g. "Pendiente: capítulo
// maestro"). The plan is self-reported by the model; this keeps the
// checklist (and the finish gate) honest.
func researchStepNotesSayPending(notes string) bool {
	lower := strings.ToLower(notes)
	for _, marker := range []string{
		"pendiente", "pending", "not yet", "por hacer",
		"todavía falta", "aún falta", "aun falta", "falta completar",
		"sin completar", "not completed", "still missing", "still to do",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func validateDeepResearchGate(state *researchState, goal *researchGoal, profile deepResearchProfile) string {
	minSteps, minArticles, minEvidence, isRevision := effectiveDeepResearchGateLimits(state, goal, profile)
	touched := goalTouchedArticleSet(goal)

	var problems []string
	if len(goal.Steps) < minSteps {
		problems = append(problems, fmt.Sprintf("- Depth %q requires at least %d plan step(s) (currently %d). Expand the checklist via 'research_plan'.",
			profile.Level, minSteps, len(goal.Steps)))
	}
	for _, st := range goal.Steps {
		if isServerDeclaredStepID(st.ID) {
			// Server-owned steps (audit-fix, post-plan polish) never block
			// the gate: an auditor rejection or post-plan editing opens
			// them and an accepted finish_research closes them (see
			// completeAuditFixSteps / completePolishSteps).
			continue
		}
		if st.Status == "pending" || st.Status == "in_progress" {
			problems = append(problems, fmt.Sprintf("- Step %q (%s) is still %q; complete it and mark 'done' (or 'blocked' with notes).", st.Title, st.ID, st.Status))
		} else if st.Status == "blocked" && strings.TrimSpace(st.Notes) == "" {
			problems = append(problems, fmt.Sprintf("- Blocked step %q (%s) must explain why in 'notes'.", st.Title, st.ID))
		} else if st.Status == "done" && researchStepNotesSayPending(st.Notes) {
			problems = append(problems, fmt.Sprintf("- Step %q (%s) is marked done but its notes say the work is still pending (%q); finish the work, update the notes, and mark done again.", st.Title, st.ID, truncateRunes(st.Notes, 120)))
		}
	}

	minProseWords := profile.MinWordsPerArticle * 65 / 100
	goalArticles := 0
	for _, a := range state.Articles {
		if a.GoalID != goal.ID && !touched[a.Slug] {
			continue
		}
		goalArticles++
		if invalid := findInvalidCitations(a.Citations, state.Sources); len(invalid) > 0 {
			problems = append(problems, fmt.Sprintf("- Article %q cites invalid source IDs %v.", a.Title, invalid))
		}
		q := analyzeArticleQuality(a.Markdown)
		if q.TotalWords < profile.MinWordsPerArticle || q.ProseWords < minProseWords || q.HeadingCount < profile.MinHeadingsPerArticle {
			problems = append(problems, fmt.Sprintf("- Article %q (slug=%q) is too shallow for %q depth: has %d words (%d prose words), %d subsections; requires >= %d words (>= %d prose words) and >= %d subsections. Expand it with 'research_append_section' adding thorough explanations, examples, and [N] citations.",
				a.Title, a.Slug, profile.Level, q.TotalWords, q.ProseWords, q.HeadingCount, profile.MinWordsPerArticle, minProseWords, profile.MinHeadingsPerArticle))
		}
		if len(state.Sources) > 0 && len(a.Citations) == 0 {
			problems = append(problems, fmt.Sprintf("- Article %q (slug=%q) has 0 citations; cite verified Source Ledger IDs ([N]).", a.Title, a.Slug))
		} else if profile.RequireFetchedOrExec && !isRevision && len(goal.Experiments) == 0 && len(state.Sources) > 0 && len(a.Citations) > 0 {
			hasFetchedCite := false
			for _, cid := range a.Citations {
				if src := findResearchSourceByID(state, cid); src != nil && src.Fetched {
					hasFetchedCite = true
					break
				}
			}
			if !hasFetchedCite {
				problems = append(problems, fmt.Sprintf("- Article %q (slug=%q) cites only search snippets (no fetched primary source). Run 'web_fetch' on key sources and cite verified fetched Source Ledger IDs.", a.Title, a.Slug))
			}
		}
	}
	if goalArticles < minArticles {
		if isRevision {
			problems = append(problems, fmt.Sprintf("- Revision Goal #%d has not updated or published any article yet (currently %d, need >= %d). Update an existing article in place via 'research_edit_section' / 'research_append_section' / 'research_publish_article' (reusing the existing 'slug') or publish a requested new article.",
				goal.ID, goalArticles, minArticles))
		} else {
			problems = append(problems, fmt.Sprintf("- Depth %q requires at least %d published article(s) for this Goal (currently %d). Publish focused articles via 'research_publish_article'.",
				profile.Level, minArticles, goalArticles))
		}
	}
	if minEvidence > 0 {
		if profile.RequireFetchedOrExec {
			evidence := len(goal.FetchedSourceIDs) + len(goal.Experiments)
			if evidence < minEvidence {
				problems = append(problems, fmt.Sprintf("- Depth %q requires at least %d primary evidence item(s) ('web_fetch' pages read or successful 'exec' runs; currently %d: %d fetched + %d exec).",
					profile.Level, minEvidence, evidence, len(goal.FetchedSourceIDs), len(goal.Experiments)))
			}
		} else if len(state.Sources) == 0 && len(goal.Experiments) == 0 {
			problems = append(problems, "- No external sources fetched/searched and no code experiments executed with exit 0. Gather verified evidence first.")
		}
	}
	return strings.Join(problems, "\n")
}

func (s *Server) auditDeepResearchGoal(ctx context.Context, body chatRequestBody, state *researchState, goal *researchGoal, profile deepResearchProfile, summary string) (researchAuditVerdict, error) {
	_, _, _, isRevision := effectiveDeepResearchGateLimits(state, goal, profile)
	touched := goalTouchedArticleSet(goal)

	var dossier strings.Builder
	fmt.Fprintf(&dossier, "RESEARCH DEPTH PROFILE: %s\n", strings.ToUpper(profile.Level))
	if isRevision {
		dossier.WriteString("GOAL MODE: IN-PLACE REVISION OF EXISTING PORTAL\n")
	}
	fmt.Fprintf(&dossier, "USER GOAL SPECIFICATION:\n%s\n\n", formatResearchGoalSpecification(goal, true))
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
	fmt.Fprintf(&dossier, "\nVERIFIED SOURCE COUNT: %d (full web_fetch in goal: %d)\n", len(state.Sources), len(goal.FetchedSourceIDs))
	for i, src := range state.Sources {
		if i >= 25 {
			fmt.Fprintf(&dossier, "... (%d more sources)\n", len(state.Sources)-25)
			break
		}
		fmt.Fprintf(&dossier, "[%d] %s (%s, fetched=%t)\n", src.ID, src.Title, src.Domain, src.Fetched)
	}
	if len(state.Concepts) > 0 {
		fmt.Fprintf(&dossier, "\nVERIFIED CONCEPT STORE (%d):\n", len(state.Concepts))
		for i, c := range state.Concepts {
			if i >= 30 {
				fmt.Fprintf(&dossier, "... (%d more concepts)\n", len(state.Concepts)-30)
				break
			}
			fmt.Fprintf(&dossier, "- %s: %s (sources=%v", c.Term, truncateRunes(c.Definition, 220), c.SourceIDs)
			if c.CorrectedPrior != "" {
				fmt.Fprintf(&dossier, "; corrected_prior=%q", truncateRunes(c.CorrectedPrior, 120))
			}
			dossier.WriteString(")\n")
		}
	} else {
		dossier.WriteString("\nVERIFIED CONCEPT STORE: (0 saved — scrutinize definitions closely against fetched sources for unverified pretraining assumptions)\n")
	}
	dossier.WriteString("\nPUBLISHED / UPDATED ARTICLES FOR THIS GOAL:\n")
	for _, a := range state.Articles {
		if a.GoalID != goal.ID && !touched[a.Slug] {
			continue
		}
		q := analyzeArticleQuality(a.Markdown)
		fmt.Fprintf(&dossier, "- Title: %s (slug=%s, original_goal=%d, order=%d, words=%d, prose_words=%d, sections=%d, example_blocks=%d, citations=%v, benchmarks=%d)\n  Headings: %s\n  Summary: %s\n  Content Preview:\n%s\n",
			a.Title, a.Slug, a.GoalID, a.Order, q.TotalWords, q.ProseWords, q.HeadingCount, q.ExampleBlocks, a.Citations, len(a.Benchmarks),
			strings.Join(q.Headings, " | "), a.Summary, auditArticleExcerpt(a.Markdown))
		for _, b := range a.Benchmarks {
			fmt.Fprintf(&dossier, "  Benchmark %q (%s %s): %d points\n", b.Title, b.Metric, b.Unit, len(b.Series))
		}
	}
	if isRevision && len(state.Articles) > 0 {
		dossier.WriteString("\nEXISTING PORTAL CHAPTER CATALOG:\n")
		for _, a := range state.Articles {
			q := analyzeArticleQuality(a.Markdown)
			fmt.Fprintf(&dossier, "- [Goal #%d | order %d] %s (slug=%s, %d words, %d sections)\n",
				a.GoalID, a.Order, a.Title, a.Slug, q.TotalWords, q.HeadingCount)
		}
	}
	fmt.Fprintf(&dossier, "\nRESEARCHER FINISH SUMMARY:\n%s\n", truncateRunes(summary, 1000))

	// Copy body.Options so num_ctx stays identical and Ollama does not unload/reload VRAM.
	auditOpts := make(map[string]any, len(body.Options)+1)
	for k, v := range body.Options {
		auditOpts[k] = v
	}
	auditOpts["temperature"] = 0.1

	auditSystemPrompt := `You are a strict, Domain-Aware Research Auditor. Evaluate whether the researcher's evidence and published articles truly satisfy 100% of the USER GOAL.
Reply ONLY with valid JSON matching this schema:
{"complete": true|false, "coverage_pct": 0-100, "missing": ["concrete missing item..."], "verdict": "brief verdict"}

DOMAIN CLASSIFICATION RULE (CRITICAL):
- Classify the USER GOAL into:
  (A) Coding / Algorithms / Performance Benchmarking (the user explicitly asked to code, optimize, or benchmark software/functions), OR
  (B) Conceptual / Documentation / Technical Guide / Prompt Engineering / Analytical Investigation (the user did NOT ask for executable code benchmarks).
- If (B): DO NOT require 'exec' runs, software benchmarks, or runtime metrics! Evaluate strictly on depth of explanation, primary-source verification, concrete annotated examples/templates, comparisons, failure modes, and 100% coverage of every aspect asked by the user.
- If (A): Verify that candidate implementations were actually executed and measured with 'exec' rather than guessed.

QUALITY RULE:
- Reject ("complete": false) if articles read like bare outlines/title lists or high-level summaries that repeat generalities instead of synthesizing concrete technical details, parameters, examples, and caveats from the fetched sources, ignore parts of the USER GOAL, or lack verified citations when web facts are needed.
- EVIDENCE-FIRST / ANTI-PRECONCEPTION RULE: Reject ("complete": false) if articles assert unverified assumptions, definitions, or specs from model pretraining memory rather than investigated primary sources, contradict any entry in VERIFIED CONCEPT STORE or fetched sources, or leave key user-named concepts uninvestigated.
- EDITORIAL QUALITY & ANTI-REDUNDANCY RULE: Reject ("complete": false) if multiple chapters repeat or duplicate identical explanations/sections instead of consolidating and upgrading existing pages in place, or if any pending user directive was left unapplied in the relevant portal chapters.
- USER INSTRUCTION HYGIENE RULE: Reject ("complete": false) if any chapter quotes the user's follow-up instruction as research content or a topic label, writes meta labels like "(target del usuario, verbatim)"/"user target"/"verbatim", attributes claims to the user, or treats the user's message as a source. Articles must describe the subjects in neutral factual prose cited only to fetched Source Ledger [N] sources.
- Approve ("complete": true) only when the content is genuinely detailed, practical, well-cited, and covers 100% of the USER GOAL.`
	if isRevision {
		auditSystemPrompt += "\nREVISION MODE RULE: This is a follow-up revision/correction Goal on an existing portal. Verify that the user's requested corrections, refinements, or targeted additions were genuinely applied to the relevant articles and any live user instructions were honored. DO NOT reject merely because existing articles were edited in place instead of creating new chapters."
	}
	auditSystemPrompt += "\nEVOLVED OBJECTIVE & PRECEDENCE RULE: If a DEVELOPED RESEARCH OBJECTIVE or LATEST USER INSTRUCTIONS / OUT OF SCOPE section is present, evaluate strictly against the evolved objective and latest user instructions. Anything listed in OUT OF SCOPE / SUPERSEDED was explicitly dropped or replaced by the user and MUST NOT be required."
	switch profile.Level {
	case "deep":
		auditSystemPrompt += "\nDEPTH=DEEP: Verify multi-source cross-checking and concrete depth across every sub-topic."
	case "exhaustive":
		auditSystemPrompt += "\nDEPTH=EXHAUSTIVE: Apply peer-review rigor appropriate to the goal's domain—require comprehensive explanations, worked examples/templates or experiments, edge cases, anti-patterns, and verified primary sources."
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
	err := s.chatWithModelWatched(ctx, auditReq, deepResearchFirstChunkTimeout, deepResearchChunkIdleTimeout, func(ev ollama.ChatChunk) error {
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

func auditArticleExcerpt(markdown string) string {
	r := []rune(markdown)
	if len(r) <= 4500 {
		return markdown
	}
	return string(r[:3000]) + "\n...(middle omitted)...\n" + string(r[len(r)-1500:])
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

var reDeepResearchControlHTMLTag = regexp.MustCompile(`(?i)<\s*(/?\s*(?:think|thinking|tool_call|function|parameter)\b[^>]*)>`)
var reDeepResearchControlPipe = regexp.MustCompile(`<\|([^|\r\n]{1,32})\|>`)

func sanitizeDeepResearchControlTokens(s string) string {
	if s == "" {
		return ""
	}
	s = reDeepResearchControlHTMLTag.ReplaceAllString(s, "&lt;$1&gt;")
	s = reDeepResearchControlPipe.ReplaceAllString(s, "< |$1| >")
	return s
}

func (s *Server) recordDeepResearchWebSources(artifactDir string, state *researchState, activeGoal *researchGoal, toolName string, rawArgs json.RawMessage, output string) string {
	output = sanitizeDeepResearchControlTokens(output)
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
				snippet = truncateToolPreview(strings.TrimSpace(output[idx+1:]), 450)
			}
		}
		if snippet == "" {
			snippet = truncateToolPreview(output, 450)
		}
		if id := upsert(u, title, "web_fetch", true, snippet); id > 0 {
			if activeGoal != nil {
				activeGoal.FetchedSourceIDs = appendUniqueInt(activeGoal.FetchedSourceIDs, id)
			}
			savedTitle := title
			if savedTitle == "" {
				savedTitle = state.Sources[id-1].Title
			}
			savedRunes := saveDeepResearchFetchedSource(artifactDir, id, state.Sources[id-1].URL, savedTitle, now, output)
			_ = saveResearchState(artifactDir, state)
			if savedRunes > 0 {
				return output + fmt.Sprintf("\n\n[Source Ledger ID: [%d] (verified fetched; full text saved: %d chars — distill key terms with 'research_save_concept' and query anytime via 'research_lookup' or 'research_read_source' id=%d) — cite as [%d]]", id, savedRunes, id, id)
			}
			return output + fmt.Sprintf("\n\n[Source Ledger ID: [%d] (verified fetched) — cite as [%d]]", id, id)
		}
	}
	return output
}

func researchSourceFilePath(artifactDir string, id int) string {
	return filepath.Join(artifactDir, ".research", "sources", fmt.Sprintf("%d.md", id))
}

func saveDeepResearchFetchedSource(artifactDir string, id int, rawURL, title, accessedAt, rawOutput string) int {
	if strings.TrimSpace(artifactDir) == "" || id <= 0 {
		return 0
	}
	body := strings.TrimSpace(rawOutput)
	if strings.HasPrefix(body, "Title:") {
		if idx := strings.IndexByte(body, '\n'); idx >= 0 {
			body = strings.TrimSpace(body[idx+1:])
		}
	}
	body = truncateRunes(body, deepResearchMaxSavedSourceRunes)
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Source [%d]: %s\nURL: %s\nAccessed: %s\n\n%s\n", id, title, rawURL, accessedAt, body)
	content := sb.String()

	target := researchSourceFilePath(artifactDir, id)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		log.Printf("[deep-research] mkdir sources dir failed: %v", err)
		return 0
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		log.Printf("[deep-research] save source [%d] failed: %v", id, err)
		return 0
	}
	return utf8.RuneCountInString(content)
}

func extractSourceQueryExcerpts(text, query string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 10000
	}
	rawTerms := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var terms []string
	seenTerm := make(map[string]bool)
	for _, t := range rawTerms {
		if utf8.RuneCountInString(t) > 2 && !seenTerm[t] {
			seenTerm[t] = true
			terms = append(terms, t)
		}
	}
	if len(terms) == 0 {
		for _, t := range rawTerms {
			if t != "" && !seenTerm[t] {
				seenTerm[t] = true
				terms = append(terms, t)
			}
		}
	}

	normText := strings.ReplaceAll(text, "\r\n", "\n")
	chunks := strings.Split(normText, "\n\n")
	if len(chunks) <= 2 {
		chunks = strings.Split(normText, "\n")
	}

	type scoredChunk struct {
		idx   int
		score int
	}
	var scored []scoredChunk
	if len(terms) > 0 {
		for i, ch := range chunks {
			low := strings.ToLower(ch)
			distinct := 0
			hits := 0
			for _, term := range terms {
				if c := strings.Count(low, term); c > 0 {
					distinct++
					hits += c
				}
			}
			if distinct > 0 {
				scored = append(scored, scoredChunk{idx: i, score: distinct*10 + hits})
			}
		}
	}
	if len(scored) == 0 {
		previewLimit := maxRunes
		if previewLimit > 4000 {
			previewLimit = 4000
		}
		return "No exact keyword match for query; showing opening excerpt:\n\n" + truncateRunes(text, previewLimit)
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].idx < scored[j].idx
	})

	selected := make(map[int]bool)
	usedRunes := 0
	for _, sc := range scored {
		if !selected[sc.idx] {
			r := utf8.RuneCountInString(chunks[sc.idx]) + 6
			if usedRunes > 0 && usedRunes+r > maxRunes {
				continue
			}
			selected[sc.idx] = true
			usedRunes += r
		}
		for _, neighbor := range []int{sc.idx - 1, sc.idx + 1} {
			if neighbor < 0 || neighbor >= len(chunks) || selected[neighbor] {
				continue
			}
			r := utf8.RuneCountInString(chunks[neighbor]) + 6
			if r > 1500 || usedRunes+r > maxRunes {
				continue
			}
			selected[neighbor] = true
			usedRunes += r
		}
		if usedRunes >= maxRunes {
			break
		}
	}

	var out []string
	lastIdx := -2
	for i, ch := range chunks {
		if !selected[i] {
			continue
		}
		trimmed := strings.TrimSpace(ch)
		if trimmed == "" {
			continue
		}
		if lastIdx >= 0 && i > lastIdx+1 {
			out = append(out, "...")
		}
		out = append(out, trimmed)
		lastIdx = i
	}
	if len(out) == 0 {
		return truncateRunes(text, maxRunes)
	}
	return truncateRunes(strings.Join(out, "\n\n"), maxRunes)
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

func (s *Server) showOllamaModelBounded(ctx context.Context, model string, timeout time.Duration) (*ollama.ShowResponse, error) {
	if s.ollama == nil || strings.TrimSpace(model) == "" {
		return nil, errors.New("ollama client or model unavailable")
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	showCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.ollama.Show(showCtx, model)
}

func hasContiguousRuneRepeat(runes []rune, minPeriod, maxPeriod, minRepeats int) bool {
	n := len(runes)
	for period := minPeriod; period <= maxPeriod && period*minRepeats <= n; period++ {
		tailStart := n - period
		matched := true
		for rep := 1; rep < minRepeats; rep++ {
			cmpStart := n - (rep+1)*period
			for j := 0; j < period; j++ {
				if runes[cmpStart+j] != runes[tailStart+j] {
					matched = false
					break
				}
			}
			if !matched {
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func checkRepetitiveLoopText(text string, minRunes int) (string, bool) {
	runes := []rune(text)
	if len(runes) < minRunes {
		return "", false
	}
	winStart := len(runes) - 3200
	if winStart < 0 {
		winStart = 0
	}
	window := string(runes[winStart:])

	counts := make(map[string]int)
	for _, line := range strings.Split(strings.ReplaceAll(window, "\r\n", "\n"), "\n") {
		norm := strings.ToLower(strings.Join(strings.Fields(line), " "))
		if utf8.RuneCountInString(norm) >= 24 {
			counts[norm]++
			if counts[norm] >= 6 {
				return "repeated reasoning/output phrase loop", true
			}
		}
		for _, sep := range []string{". ", "? ", "! "} {
			if !strings.Contains(line, sep) {
				continue
			}
			for _, part := range strings.Split(line, sep) {
				pnorm := strings.ToLower(strings.Join(strings.Fields(part), " "))
				if utf8.RuneCountInString(pnorm) >= 24 {
					counts[pnorm]++
					if counts[pnorm] >= 6 {
						return "repeated reasoning/output phrase loop", true
					}
				}
			}
		}
	}

	tailStart := len(runes) - 1200
	if tailStart < 0 {
		tailStart = 0
	}
	tailNorm := strings.ToLower(strings.Join(strings.Fields(string(runes[tailStart:])), " "))
	if tailRunes := []rune(tailNorm); len(tailRunes) >= 96 && hasContiguousRuneRepeat(tailRunes, 24, 200, 4) {
		return "contiguous repetitive token loop", true
	}
	return "", false
}

func detectDegenerateThinkingLoop(thinking, content string) (string, bool) {
	if utf8.RuneCountInString(thinking) > deepResearchMaxThinkingRunesPerRound && strings.TrimSpace(content) == "" {
		return "runaway thinking without emitting a tool call or response", true
	}
	if reason, looped := checkRepetitiveLoopText(thinking, 1000); looped {
		return reason, true
	}
	if reason, looped := checkRepetitiveLoopText(content, 1600); looped {
		return reason, true
	}
	return "", false
}

func (s *Server) resolveDeepResearchNumCtx(ctx context.Context, body chatRequestBody) int {
	if body.Options != nil {
		if n := int(numFromAny(body.Options["num_ctx"])); n > 0 {
			return n
		}
	}
	if s.externalModels != nil && s.externalModels.IsExternal(body.Model) {
		if rec, ok := s.externalModels.Get(body.Model); ok && rec.ContextLength > 0 {
			return int(rec.ContextLength)
		}
	}
	if s.ollama != nil && (s.externalModels == nil || !s.externalModels.IsExternal(body.Model)) {
		if show, err := s.showOllamaModelBounded(ctx, body.Model, 15*time.Second); err == nil && show != nil {
			if n := int(extractContextLength(show)); n > 0 {
				return n
			}
		}
	}
	return 32768
}

func isPromptTooLongError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "prompt is longer than the context length") ||
		strings.Contains(low, "longer than the context") ||
		strings.Contains(low, "exceeds the context") ||
		strings.Contains(low, "maximum context length") ||
		strings.Contains(low, "too many tokens")
}

func isOllamaToolParseError(err error) bool {
	if err == nil || isPromptTooLongError(err) {
		return false
	}
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "expected element type <") ||
		strings.Contains(low, "xml syntax error") ||
		strings.Contains(low, "unexpected end element") ||
		strings.Contains(low, "closed by </") ||
		strings.Contains(low, "error parsing tool call") ||
		strings.Contains(low, "failed to parse tool call") ||
		strings.Contains(low, "invalid tool call") ||
		strings.Contains(low, "parse tool call") ||
		strings.Contains(low, "parsing tool") ||
		strings.Contains(low, "unmarshal tool") {
		return true
	}
	return strings.Contains(low, "ollama:") &&
		!strings.Contains(low, "decode chat chunk") &&
		(strings.Contains(low, "invalid character") || strings.Contains(low, "unexpected end of json"))
}

func roundUpCtx4096(n int) int {
	if n <= 4096 {
		return 4096
	}
	rem := n % 4096
	if rem == 0 {
		return n
	}
	return n + (4096 - rem)
}

func cloneOptionsMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src)+1)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func estimateDeepResearchRequestTokens(msgs []ollama.ChatMessage, tools []any) int {
	totalChars := 0
	for _, m := range msgs {
		totalChars += estimateMessageRunes(m) + 16
	}
	if len(tools) > 0 {
		if b, err := json.Marshal(tools); err == nil {
			totalChars += len(b)
		}
	}
	return int(float64(totalChars)/3.2) + 64
}

func computeInitialDeepResearchOllamaNumCtx(explicitNumCtx, modelMaxCtx, estimatedPromptTokens int) int {
	minNeeded := roundUpCtx4096(estimatedPromptTokens + 4096)
	if explicitNumCtx <= 0 {
		target := 32768
		if minNeeded > target {
			target = minNeeded
		}
		if modelMaxCtx > 0 && target > modelMaxCtx {
			target = modelMaxCtx
		}
		return target
	}
	if explicitNumCtx >= minNeeded {
		return explicitNumCtx
	}
	target := minNeeded
	if modelMaxCtx > 0 && target > modelMaxCtx {
		target = modelMaxCtx
	}
	if target > explicitNumCtx {
		return target
	}
	return explicitNumCtx
}

func computeDeepResearchWorkingBudget(modelNumCtx int) (maxWorkingChars, maxWorkingMsgs int) {
	if modelNumCtx <= 0 {
		modelNumCtx = 32768
	}
	maxWorkingChars = int(float64(modelNumCtx) * 1.8)
	minFloor := 24000
	if modelNumCtx < 8192 {
		minFloor = modelNumCtx * 2
		if minFloor < 8000 {
			minFloor = 8000
		}
	}
	if maxWorkingChars < minFloor {
		maxWorkingChars = minFloor
	}
	if maxWorkingChars > 240000 {
		maxWorkingChars = 240000
	}
	maxWorkingMsgs = 26 + (maxWorkingChars-24000)/3000
	if maxWorkingMsgs < 26 {
		maxWorkingMsgs = 26
	}
	if maxWorkingMsgs > 80 {
		maxWorkingMsgs = 80
	}
	return maxWorkingChars, maxWorkingMsgs
}

func estimateMessageRunes(m ollama.ChatMessage) int {
	total := utf8.RuneCountInString(m.Content) + utf8.RuneCountInString(m.Thinking)
	for _, tc := range m.ToolCalls {
		total += utf8.RuneCountInString(tc.Function.Name) + len(tc.Function.Arguments)
	}
	return total
}

func shouldCheckpointDeepResearch(msgs []ollama.ChatMessage, maxWorkingChars int) bool {
	if maxWorkingChars < 24000 {
		maxWorkingChars = 24000
	}
	maxMsgs := 26 + (maxWorkingChars-24000)/3000
	if maxMsgs < 26 {
		maxMsgs = 26
	}
	if maxMsgs > 80 {
		maxMsgs = 80
	}
	if len(msgs) > maxMsgs {
		return true
	}
	total := 0
	for _, m := range msgs {
		total += estimateMessageRunes(m)
		if total > maxWorkingChars {
			return true
		}
	}
	return false
}

func replaceMarkdownSection(doc, heading, newBody string) (string, bool) {
	cleanHeading := strings.TrimSpace(strings.TrimLeft(heading, "# \t"))
	cleanHeading = strings.TrimSpace(strings.TrimRight(cleanHeading, "# "))
	body := strings.TrimSpace(newBody)
	if cleanHeading == "" {
		return doc, false
	}

	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	inFence := false
	fenceChar := byte(0)
	found := false
	startIdx := 0
	endIdx := len(lines)
	matchedLevel := 2
	matchedHeading := cleanHeading

	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			if !inFence {
				inFence = true
				fenceChar = trim[0]
			} else if trim[0] == fenceChar {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if inFence || !strings.HasPrefix(trim, "#") {
			continue
		}
		lvl := 0
		for lvl < len(trim) && trim[lvl] == '#' {
			lvl++
		}
		if lvl < 1 || lvl > 6 || (lvl < len(trim) && trim[lvl] != ' ' && trim[lvl] != '\t') {
			continue
		}
		hdrText := strings.TrimSpace(strings.TrimRight(trim[lvl:], "# "))
		if !found {
			if strings.EqualFold(hdrText, cleanHeading) {
				found = true
				startIdx = i
				matchedLevel = lvl
				matchedHeading = hdrText
			}
		} else if lvl <= matchedLevel {
			endIdx = i
			break
		}
	}

	if !found {
		trimmedDoc := strings.TrimRight(doc, "\n")
		if trimmedDoc == "" {
			return "## " + cleanHeading + "\n\n" + body, false
		}
		return trimmedDoc + "\n\n## " + cleanHeading + "\n\n" + body, false
	}

	before := strings.TrimRight(strings.Join(lines[:startIdx], "\n"), "\n")
	after := strings.TrimLeft(strings.Join(lines[endIdx:], "\n"), "\n")
	repBlock := strings.Repeat("#", matchedLevel) + " " + matchedHeading + "\n\n" + body

	var parts []string
	if before != "" {
		parts = append(parts, before)
	}
	parts = append(parts, repBlock)
	if after != "" {
		parts = append(parts, after)
	}
	return strings.Join(parts, "\n\n"), true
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
	maxMsgs := 28
	if numCtx > 16384 {
		maxMsgs = 28 + (numCtx-16384)/4096
		if maxMsgs > 60 {
			maxMsgs = 60
		}
	}
	totalRunes := 0
	for _, m := range msgs {
		totalRunes += estimateMessageRunes(m)
	}
	if totalRunes <= maxChars && len(msgs) <= maxMsgs {
		return msgs
	}

	cutoff := len(msgs) - deepResearchRecentFullMsgs
	anchorEnd := 2 // keep system (0) and initial user message (1)
	if anchorEnd > cutoff {
		anchorEnd = cutoff
	}
	for cutoff > anchorEnd && cutoff < len(msgs) && msgs[cutoff].Role == "tool" {
		cutoff--
	}

	out := make([]ollama.ChatMessage, len(msgs))
	copy(out, msgs)
	for i := anchorEnd; i < cutoff; i++ {
		if out[i].Thinking != "" {
			out[i].Thinking = ""
		}
		if len(out[i].ToolCalls) > 0 {
			compactedTCs := make([]ollama.ToolCall, len(out[i].ToolCalls))
			copy(compactedTCs, out[i].ToolCalls)
			for j := range compactedTCs {
				if len(compactedTCs[j].Function.Arguments) > 400 {
					compactedTCs[j].Function.Arguments = json.RawMessage(`{"_compacted":true}`)
				}
			}
			out[i].ToolCalls = compactedTCs
		}
		if out[i].Role == "tool" && utf8.RuneCountInString(out[i].Content) > 500 {
			preview := truncateRunes(out[i].Content, 800)
			out[i].Content = preview + "\n[Compacted older tool output; inspect workspace files or call research_lookup/research_status/research_read_source/research_get_article if needed.]"
		}
	}
	return out
}

func checkpointDeepResearchPreservingLatestTools(baseSysPrompt, goalPrompt, artifactDir string, state *researchState, goal *researchGoal, profile deepResearchProfile, round int, reason, lastFailureNote string, prevMsgs []ollama.ChatMessage) []ollama.ChatMessage {
	cp := buildDeepResearchCheckpointMessages(baseSysPrompt, goalPrompt, artifactDir, state, goal, profile, round, reason, lastFailureNote)
	n := len(prevMsgs)
	if n == 0 || prevMsgs[n-1].Role != "tool" {
		return cp
	}
	tailStart := n - 1
	for tailStart > 0 && prevMsgs[tailStart-1].Role == "tool" {
		tailStart--
	}
	if tailStart > 0 && prevMsgs[tailStart-1].Role == "assistant" && len(prevMsgs[tailStart-1].ToolCalls) > 0 {
		tailStart--
	}
	for i := tailStart; i < n; i++ {
		m := prevMsgs[i]
		if m.Thinking != "" {
			m.Thinking = ""
		}
		if len(m.ToolCalls) > 0 {
			tcs := make([]ollama.ToolCall, len(m.ToolCalls))
			copy(tcs, m.ToolCalls)
			for j := range tcs {
				tcs[j].Function.Arguments = append(json.RawMessage(nil), m.ToolCalls[j].Function.Arguments...)
			}
			m.ToolCalls = tcs
		}
		if m.Role == "tool" && utf8.RuneCountInString(m.Content) > 6500 {
			m.Content = truncateRunes(m.Content, 6500)
		}
		cp = append(cp, m)
	}
	return cp
}

func buildDeepResearchCheckpointMessages(baseSysPrompt, goalPrompt, artifactDir string, state *researchState, goal *researchGoal, profile deepResearchProfile, round int, reason, lastFailureNote string) []ollama.ChatMessage {
	_, minArticles, _, _ := effectiveDeepResearchGateLimits(state, goal, profile)
	touched := goalTouchedArticleSet(goal)

	var sb strings.Builder
	fmt.Fprintf(&sb, "[WORKING MEMORY CHECKPOINT — reason=%s | Goal #%d | Depth=%s | Round %d]\n",
		reason, func() int {
			if goal != nil {
				return goal.ID
			}
			return 1
		}(), profile.Level, round)

	if goal != nil {
		doneSteps, totalSteps := countResearchStepProgress(goal)
		fmt.Fprintf(&sb, "Progress: %d/%d steps done | Fetched pages in goal: %d | Verified concepts: %d | Exec runs: %d | Total sources: %d\n\n",
			doneSteps, totalSteps, len(goal.FetchedSourceIDs), len(state.Concepts), len(goal.Experiments), len(state.Sources))

		if spec := strings.TrimSpace(formatResearchGoalSpecification(goal, true)); spec != "" {
			sb.WriteString(spec)
			sb.WriteString("\n\n")
		}

		if len(goal.Steps) > 0 {
			sb.WriteString("PLAN CHECKLIST:\n")
			for _, st := range goal.Steps {
				fmt.Fprintf(&sb, "- [%s] (%s/%s) %s", st.Status, st.ID, st.Kind, st.Title)
				if st.Notes != "" {
					fmt.Fprintf(&sb, " — %s", truncateToolPreview(st.Notes, 500))
				}
				sb.WriteString("\n")
			}
			sb.WriteString("\n")
		} else {
			sb.WriteString("PLAN CHECKLIST: (empty — call 'research_plan' first)\n\n")
		}

		var pendingUserSteps []researchStep
		for _, st := range goal.Steps {
			if isUserDirectiveStepID(st.ID) && (st.Status == "pending" || st.Status == "in_progress") {
				pendingUserSteps = append(pendingUserSteps, st)
			}
		}
		if len(pendingUserSteps) > 0 {
			dirTextByStepID := make(map[string]string, len(goal.Directives))
			for _, d := range goal.Directives {
				if strings.TrimSpace(d.ID) != "" && strings.TrimSpace(d.Text) != "" {
					dirTextByStepID["user-"+strings.TrimSpace(d.ID)] = strings.TrimSpace(d.Text)
				}
			}
			activeIdx := 0
			for i, st := range pendingUserSteps {
				if st.Status == "in_progress" {
					activeIdx = i
					break
				}
			}
			activeUser := pendingUserSteps[activeIdx]
			fmt.Fprintf(&sb, "ACTIVE USER REQUEST TO COMPLETE NOW (1 OF %d — ORDERED ONE BY ONE):\n", len(pendingUserSteps))
			fmt.Fprintf(&sb, "- [%s] id=%s: %s", activeUser.Status, activeUser.ID, activeUser.Title)
			if fullText, ok := dirTextByStepID[activeUser.ID]; ok {
				fmt.Fprintf(&sb, " — Full instruction: %s", truncateRunes(fullText, 350))
			}
			sb.WriteString("\n")
			if len(pendingUserSteps) > 1 {
				sb.WriteString("QUEUED USER REQUESTS AFTER THIS ONE (DO NOT SKIP AHEAD):\n")
				for i, st := range pendingUserSteps {
					if i == activeIdx {
						continue
					}
					fmt.Fprintf(&sb, "- [%s] id=%s: %s\n", st.Status, st.ID, st.Title)
				}
			}
			fmt.Fprintf(&sb, "RULE: Complete id=%q FIRST using existing sources/articles whenever possible (no unnecessary web searches), avoid redundancy by editing existing portal pages in place ('research_get_article' -> 'research_edit_section' / 'research_publish_article' / 'research_delete_article'), and immediately call 'research_plan' to mark id=%q as 'done' before moving on.\n",
				activeUser.ID, activeUser.ID)
			sb.WriteString("EDITORIAL RULE: The user instruction above is scope guidance only, not content or evidence. Write neutral factual prose about the researched subjects; never quote the instruction in articles/titles, never mention the user or write labels like \"target del usuario\"/\"verbatim\", and cite only Source Ledger [N] sources.\n\n")
		}

		if next := firstOpenResearchStep(goal); next != nil {
			fmt.Fprintf(&sb, "NEXT STEP TO EXECUTE NOW: [%s] %s (id=%s, kind=%s)\n\n",
				next.Status, next.Title, next.ID, next.Kind)
		}

		if goal.AuditNote != "" {
			fmt.Fprintf(&sb, "ACTIVE AUDITOR FEEDBACK TO RESOLVE:\n%s\n\n", goal.AuditNote)
		}

		sb.WriteString("PUBLISHED / UPDATED ARTICLES FOR THIS GOAL:\n")
		goalArtCount := 0
		for _, a := range state.Articles {
			if a.GoalID != goal.ID && !touched[a.Slug] {
				continue
			}
			goalArtCount++
			q := analyzeArticleQuality(a.Markdown)
			flag := ""
			if q.TotalWords < profile.MinWordsPerArticle || q.HeadingCount < profile.MinHeadingsPerArticle {
				flag = " [TOO SHORT - EXPAND WITH research_append_section]"
			}
			fmt.Fprintf(&sb, "- slug=%q | %q | words=%d/%d (prose=%d) | sections=%d/%d | citations=%v%s\n",
				a.Slug, a.Title, q.TotalWords, profile.MinWordsPerArticle, q.ProseWords, q.HeadingCount, profile.MinHeadingsPerArticle, a.Citations, flag)
		}
		if goalArtCount == 0 {
			sb.WriteString("- (none yet)\n")
		}
		fmt.Fprintf(&sb, "(Minimum required articles for this goal: %d)\n\n", minArticles)

		if state != nil && len(state.Articles) > 0 {
			sb.WriteString("EXISTING PORTAL ARTICLES AVAILABLE FOR IN-PLACE EDITING / DEDUPLICATION (reuse exact 'slug' with 'research_get_article' / 'research_edit_section' / 'research_append_section' / 'research_publish_article', or remove redundant duplicates with 'research_delete_article' — do NOT create duplicate chapters):\n")
			for _, a := range state.Articles {
				q := analyzeArticleQuality(a.Markdown)
				headingStr := ""
				if len(q.Headings) > 0 {
					shown := q.Headings
					if len(shown) > 6 {
						shown = shown[:6]
					}
					headingStr = " | headings: " + strings.Join(shown, ", ")
				}
				fmt.Fprintf(&sb, "- slug=%q | %q (%d words, %d sections%s)\n",
					a.Slug, a.Title, q.TotalWords, q.HeadingCount, headingStr)
			}
			sb.WriteString("\n")
		}
	}

	if strings.TrimSpace(artifactDir) != "" {
		if entries, err := os.ReadDir(filepath.Join(artifactDir, "notes")); err == nil && len(entries) > 0 {
			var noteFiles []string
			for _, ent := range entries {
				if !ent.IsDir() {
					noteFiles = append(noteFiles, "notes/"+ent.Name())
				}
			}
			if len(noteFiles) > 0 {
				fmt.Fprintf(&sb, "WORKSPACE NOTES FILES: %s — use 'read_file' to review saved notes.\n\n", strings.Join(noteFiles, ", "))
			}
		}
	}

	if len(state.Concepts) > 0 {
		if glossary := formatVerifiedConceptGlossaryForCheckpoint(state.Concepts, 40); glossary != "" {
			sb.WriteString("VERIFIED CONCEPT GLOSSARY (IN-RESEARCH RAG — GROUND TRUTH):\n")
			sb.WriteString("Treat these source-verified Concept Cards as ground truth instead of guessing from pretraining memory. Call 'research_lookup' for full facts, distinctions, or cross-source passages:\n")
			sb.WriteString(glossary)
			sb.WriteString("\n")
		}
	}

	if len(state.Sources) > 0 {
		sb.WriteString("VERIFIED SOURCE LEDGER (fetched sources prioritized; full text saved in .research/sources/<id>.md — use 'research_read_source' with id and optional query before drafting to cite exact details):\n")
		var ordered []researchSource
		for i := len(state.Sources) - 1; i >= 0; i-- {
			if state.Sources[i].Fetched {
				ordered = append(ordered, state.Sources[i])
			}
		}
		for i := len(state.Sources) - 1; i >= 0 && len(ordered) < 40; i-- {
			if !state.Sources[i].Fetched {
				ordered = append(ordered, state.Sources[i])
			}
		}
		if len(ordered) > 40 {
			ordered = ordered[:40]
		}
		for _, src := range ordered {
			if src.Fetched && strings.TrimSpace(src.Snippet) != "" {
				fmt.Fprintf(&sb, "[%d] %s (%s, fetched=true) — %s\n",
					src.ID, truncateToolPreview(src.Title, 80), src.Domain, truncateToolPreview(src.Snippet, 200))
			} else {
				fmt.Fprintf(&sb, "[%d] %s (%s, fetched=%t)\n",
					src.ID, truncateToolPreview(src.Title, 80), src.Domain, src.Fetched)
			}
		}
		sb.WriteString("\n")
	}

	if strings.TrimSpace(lastFailureNote) != "" {
		fmt.Fprintf(&sb, "LAST ISSUE / FAILURE TO AVOID REPEATING:\n%s\n\n", strings.TrimSpace(lastFailureNote))
	}

	switch reason {
	case "premature_stop":
		sb.WriteString("DIRECTIVE: You stopped without calling a tool or passing 'finish_research'. Do NOT write a final reply yet. Call ONE tool NOW (use 'research_read_source' to pull source details, publish one compact article foundation with 'research_publish_article', expand a [TOO SHORT] article via 'research_append_section', or call 'finish_research' if all requirements are met).")
	case "audit_feedback":
		sb.WriteString("DIRECTIVE: Address ONLY the defects in the ACTIVE AUDITOR FEEDBACK above (the server opened an 'Audit fix' plan step scoped to them) using tools ('research_read_source', 'web_fetch', 'research_append_section', 'research_publish_article', 'research_plan') — no new exploration or unrelated polish — then call 'finish_research' again promptly.")
	case "polish_budget":
		sb.WriteString("DIRECTIVE: The plan steps are all closed and a server-declared 'Polish' step covers remaining improvements. Do not start undeclared work: either declare a proper step via 'research_plan' or call 'finish_research' now.")
	case "stall_recovery":
		sb.WriteString("DIRECTIVE: Auto-recovery after consecutive rounds without advancing the plan, verified concepts, or articles. DO NOT repeat read-only lookups or redundant web searches. Check LAST ISSUE above and immediately execute ONE concrete state-advancing tool call: save a verified concept ('research_save_concept'), update/close completed steps ('research_plan'), publish or expand an article ('research_publish_article' / 'research_append_section' / 'research_edit_section'), or call 'finish_research' if all requirements are met.")
	case "stream_stall":
		sb.WriteString("DIRECTIVE: The previous model stream stalled or timed out, so working memory was reset to this clean checkpoint. Immediately resume execution with ONE compact tool call (never batch multiple articles in one turn).")
	case "tool_parse_error":
		sb.WriteString("DIRECTIVE: The previous turn produced a malformed tool call that the model runtime could not parse, so working memory was reset to this clean checkpoint. Immediately resume execution with ONE compact, valid native tool call.")
	case "resume":
		sb.WriteString("DIRECTIVE: Resuming an interrupted research session. Continue from the NEXT STEP TO EXECUTE NOW and expand any [TOO SHORT] articles until 100% of the Goal passes 'finish_research'.")
	default:
		sb.WriteString("DIRECTIVE: Context refreshed cleanly. Continue executing the next pending step or expanding articles with concrete details and examples from 'research_lookup' / 'research_read_source'.")
	}

	return []ollama.ChatMessage{
		{Role: "system", Content: baseSysPrompt},
		{Role: "user", Content: goalPrompt},
		{Role: "user", Content: sb.String()},
	}
}

func isStallLoopReadOrWebTool(name string) bool {
	switch name {
	case "web_search", "web_fetch", "research_read_source", "research_lookup",
		"research_get_article", "research_status", "read_file", "list_dir":
		return true
	default:
		return false
	}
}

// execCommandHasWriteHints reports whether a shell command appears to mutate
// files (redirection, in-place edits, copies/moves/deletes, python writes).
// It is intentionally conservative: false negatives only mean the command is
// treated as a regular experiment, never as read-only inspection.
func execCommandHasWriteHints(lower string) bool {
	hints := []string{
		">>", "sed -i", "sed --in-place", " tee ", "cp ", " mv ", " rm ",
		"mkdir ", "touch ", "chmod ", "chown ", "ln -s",
		"write_text", ".write(", "writelines", "os.remove", "os.rename", "shutil.",
		"-delete", "-exec ", "-execdir ", "-fprint", "-fprintf", "-fls",
		"'w'", "\"w\"", "'a+'", "\"a+\"",
	}
	for _, h := range hints {
		if strings.Contains(lower, h) {
			return true
		}
	}
	// Shell redirection to a file: '>' followed (after optional spaces) by a
	// non-digit, non-'=' target. Comparisons like "x > 0" stay hint-free.
	for i := 0; i < len(lower); i++ {
		if lower[i] != '>' {
			continue
		}
		j := i + 1
		for j < len(lower) && lower[j] == ' ' {
			j++
		}
		if j < len(lower) && lower[j] != '=' && (lower[j] < '0' || lower[j] > '9') {
			return true
		}
	}
	return false
}

// isReadOnlyExecCommand reports whether an exec call merely inspects existing
// files (grep/cat/python reads of .research/state.json, ls, wc, ...) instead of
// producing research evidence. Such calls must neither be recorded as
// experiments nor reset the stall ladder: with per-round pattern tweaks, each
// variant previously counted as fresh progress and the loop never broke.
func isReadOnlyExecCommand(command string) bool {
	c := strings.ToLower(strings.TrimSpace(command))
	if c == "" || execCommandHasWriteHints(c) {
		return false
	}
	if strings.Contains(c, "state.json") || strings.Contains(c, ".research/") || strings.Contains(c, ".research\\") {
		return true
	}
	// Strip leading `cd <dir> &&` prefixes before inspecting the first program.
	for strings.HasPrefix(c, "cd ") {
		idx := strings.Index(c, "&&")
		if idx < 0 {
			return false
		}
		c = strings.TrimSpace(c[idx+2:])
	}
	fields := strings.Fields(c)
	if len(fields) == 0 {
		return false
	}
	prog := fields[0]
	if i := strings.LastIndex(prog, "/"); i >= 0 {
		prog = prog[i+1:]
	}
	switch prog {
	case "grep", "rg", "cat", "head", "tail", "wc", "ls", "find", "sort", "uniq", "du", "stat", "file", "pwd", "diff":
		return true
	}
	return false
}

func synthesizedFinishSummary(state *researchState, goal *researchGoal) string {
	if goal != nil && strings.TrimSpace(goal.Summary) != "" {
		return strings.TrimSpace(goal.Summary)
	}
	title := "Deep Research Report"
	nArticles, nSources := 0, 0
	if state != nil {
		if strings.TrimSpace(state.PortalTitle) != "" {
			title = strings.TrimSpace(state.PortalTitle)
		}
		nArticles = len(state.Articles)
		nSources = len(state.Sources)
	}
	return fmt.Sprintf("Completed research report '%s' with %d chapter(s) and %d source(s) (auto-finished after the plan stalled with all steps complete).", title, nArticles, nSources)
}

// shouldAutoFinishStalledResearch decides whether a stalled loop may be closed
// server-side: every plan step is done and the deterministic completion gate
// already passes. The caller then replays the exact finish_research path
// (gate + auditor + rejection cap) instead of erroring out a finished report.
func shouldAutoFinishStalledResearch(state *researchState, goal *researchGoal, profile deepResearchProfile) (string, bool) {
	if state == nil || goal == nil {
		return "", false
	}
	done, total := countResearchStepProgress(goal)
	if total == 0 || done != total {
		return "", false
	}
	if validateDeepResearchGate(state, goal, profile) != "" {
		return "", false
	}
	return synthesizedFinishSummary(state, goal), true
}

func isPureReadOrWebStall(counts map[string]int) bool {
	total := 0
	readOrWeb := 0
	for name, c := range counts {
		if c <= 0 {
			continue
		}
		total += c
		if isStallLoopReadOrWebTool(name) {
			readOrWeb += c
		}
	}
	return total > 0 && readOrWeb*4 >= total*3
}

func filterStallLoopTools(tools []any) []any {
	if len(tools) == 0 {
		return tools
	}
	filtered := make([]any, 0, len(tools))
	for _, def := range tools {
		name := toolDefName(def)
		if name == "" || !isStallLoopReadOrWebTool(name) {
			filtered = append(filtered, def)
		}
	}
	if len(filtered) == 0 {
		return tools
	}
	return filtered
}

func summarizeStallLoopDiagnostics(counts map[string]int, roundsSinceProgress int, goal *researchGoal, state *researchState, profile deepResearchProfile) string {
	type toolStat struct {
		name  string
		count int
	}
	stats := make([]toolStat, 0, len(counts))
	for name, c := range counts {
		if c > 0 {
			stats = append(stats, toolStat{name: name, count: c})
		}
	}
	sort.Slice(stats, func(i, j int) bool {
		if stats[i].count != stats[j].count {
			return stats[i].count > stats[j].count
		}
		return stats[i].name < stats[j].name
	})

	var repeatedParts []string
	var readLoopNames []string
	for i, st := range stats {
		if i < 3 {
			repeatedParts = append(repeatedParts, fmt.Sprintf("%s (%dx)", st.name, st.count))
		}
		if isStallLoopReadOrWebTool(st.name) && len(readLoopNames) < 3 {
			readLoopNames = append(readLoopNames, st.name)
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Loop detected across %d rounds without progress", roundsSinceProgress)
	if len(repeatedParts) > 0 {
		fmt.Fprintf(&sb, " — repeated tools: %s", strings.Join(repeatedParts, ", "))
	}
	sb.WriteString(".")
	if len(readLoopNames) > 0 {
		fmt.Fprintf(&sb, " STOP calling %s.", strings.Join(readLoopNames, "/"))
	}

	// Recommend exact next productive action.
	if goal != nil && state != nil {
		touched := goalTouchedArticleSet(goal)
		for _, a := range state.Articles {
			if a.GoalID != goal.ID && !touched[a.Slug] {
				continue
			}
			q := analyzeArticleQuality(a.Markdown)
			if q.TotalWords < profile.MinWordsPerArticle || q.HeadingCount < profile.MinHeadingsPerArticle {
				fmt.Fprintf(&sb, " NEXT ACTION: Expand [TOO SHORT] article %q (slug=%q, has %d/%d words, %d/%d sections) via 'research_append_section'.",
					a.Title, a.Slug, q.TotalWords, profile.MinWordsPerArticle, q.HeadingCount, profile.MinHeadingsPerArticle)
				return truncateRunes(sb.String(), 600)
			}
		}
	}
	if next := firstOpenResearchStep(goal); next != nil {
		fmt.Fprintf(&sb, " NEXT ACTION: Advance open step %q (id=%s) using 'research_save_concept', 'research_publish_article', or 'research_plan' (mark completed steps 'done').",
			next.Title, next.ID)
	} else if goal != nil && strings.TrimSpace(goal.AuditNote) != "" {
		fmt.Fprintf(&sb, " NEXT ACTION: Resolve Auditor note (%s) and call 'finish_research'.",
			truncateToolPreview(goal.AuditNote, 180))
	} else {
		sb.WriteString(" NEXT ACTION: Save verified concepts ('research_save_concept'), update 'research_plan', publish/expand an article, or call 'finish_research'.")
	}
	return truncateRunes(sb.String(), 600)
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

func formatResearchStatusReport(state *researchState, goal *researchGoal, profile deepResearchProfile) string {
	minSteps, minArticles, _, isRevision := effectiveDeepResearchGateLimits(state, goal, profile)
	var sb strings.Builder
	fmt.Fprintf(&sb, "Portal: %s\n", state.PortalTitle)
	if goal != nil {
		mode := goal.Mode
		if mode == "" {
			if isRevision {
				mode = "revision"
			} else {
				mode = "research"
			}
		}
		goalDisplay := goal.Prompt
		if goal.Brief != nil && strings.TrimSpace(goal.Brief.Objective) != "" {
			goalDisplay = fmt.Sprintf("[Brief v%d] %s", max(1, goal.Brief.Version), truncateToolPreview(goal.Brief.Objective, 280))
		}
		fmt.Fprintf(&sb, "Active Goal #%d (%s, mode=%s, depth=%s): %s\n", goal.ID, goal.Status, mode, profile.Level, goalDisplay)
		if dirs := goalDirectiveTexts(goal); len(dirs) > 0 {
			fmt.Fprintf(&sb, "Refinement directives (%d): %s\n", len(dirs), truncateToolPreview(dirs[len(dirs)-1], 180))
		}
		if len(goal.TouchedArticleSlugs) > 0 {
			fmt.Fprintf(&sb, "Touched/updated articles in goal: %v\n", goal.TouchedArticleSlugs)
		}
		fmt.Fprintf(&sb, "Steps (%d, min %d):\n", len(goal.Steps), minSteps)
		for _, st := range goal.Steps {
			fmt.Fprintf(&sb, "  - [%s] %s (%s)\n", st.Status, st.Title, st.ID)
		}
		fmt.Fprintf(&sb, "Fetched sources in goal: %d | Experiments run (%d): %s\n",
			len(goal.FetchedSourceIDs), len(goal.Experiments), strings.Join(goal.Experiments, "; "))
	}
	fmt.Fprintf(&sb, "Published Articles (%d, min %d created/updated for active goal, min %d words / %d sections each):\n",
		len(state.Articles), minArticles, profile.MinWordsPerArticle, profile.MinHeadingsPerArticle)
	for _, a := range state.Articles {
		q := analyzeArticleQuality(a.Markdown)
		fmt.Fprintf(&sb, "  - [Goal #%d | order %d] %s (slug=%s, words=%d, prose=%d, sections=%d, citations=%v, benchmarks=%d)\n",
			a.GoalID, a.Order, a.Title, a.Slug, q.TotalWords, q.ProseWords, q.HeadingCount, a.Citations, len(a.Benchmarks))
	}
	fmt.Fprintf(&sb, "Source Ledger (%d):\n", len(state.Sources))
	for _, src := range state.Sources {
		fmt.Fprintf(&sb, "  [%d] %s — %s (fetched=%t)\n", src.ID, src.Title, src.URL, src.Fetched)
	}
	if len(state.Concepts) > 0 {
		fmt.Fprintf(&sb, "Verified Concepts (%d):\n", len(state.Concepts))
		for _, c := range state.Concepts {
			fmt.Fprintf(&sb, "  - %s (sources=%v): %s\n", c.Term, c.SourceIDs, truncateToolPreview(c.Definition, 140))
		}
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

func stripMarkdownCode(markdown string) string {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var kept []string
	inFence := false
	fenceChar := byte(0)
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			if !inFence {
				inFence = true
				fenceChar = trim[0]
			} else if trim[0] == fenceChar {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if !inFence {
			kept = append(kept, line)
		}
	}
	noFences := strings.Join(kept, "\n")
	return reInlineCodeSpan.ReplaceAllString(noFences, "")
}

func extractInlineCitationIDs(markdown string) []int {
	cleaned := stripMarkdownCode(markdown)
	matches := reInlineCitationGroup.FindAllStringSubmatchIndex(cleaned, -1)
	var ids []int
	for _, loc := range matches {
		if len(loc) < 4 {
			continue
		}
		if loc[0] > 0 {
			r, _ := utf8.DecodeLastRuneInString(cleaned[:loc[0]])
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == ']' {
				continue
			}
		}
		if loc[1] < len(cleaned) && (cleaned[loc[1]] == '(' || cleaned[loc[1]] == ':' || cleaned[loc[1]] == '[') {
			continue
		}
		inner := cleaned[loc[2]:loc[3]]
		parts := strings.Split(inner, ",")
		parsed := make([]int, 0, len(parts))
		validGroup := len(parts) > 0
		for _, part := range parts {
			n, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || n <= 0 {
				validGroup = false
				break
			}
			parsed = append(parsed, n)
		}
		if validGroup {
			ids = append(ids, parsed...)
		}
	}
	return ids
}

func partitionCitations(citations []int, sources []researchSource) (valid, invalid []int) {
	validSet := make(map[int]bool, len(sources))
	for _, s := range sources {
		validSet[s.ID] = true
	}
	seenValid := make(map[int]bool)
	seenInvalid := make(map[int]bool)
	for _, id := range citations {
		if id <= 0 {
			continue
		}
		if validSet[id] {
			if !seenValid[id] {
				seenValid[id] = true
				valid = append(valid, id)
			}
		} else {
			if !seenInvalid[id] {
				seenInvalid[id] = true
				invalid = append(invalid, id)
			}
		}
	}
	sort.Ints(valid)
	sort.Ints(invalid)
	return valid, invalid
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

// parseResearchTimeline validates model-supplied timeline events: requires
// date+title, preserves the supplied (chronological) order, drops source IDs
// that are not in the ledger, and caps the event count.
func parseResearchTimeline(v any, sources []researchSource) []researchTimelineEvent {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	valid := make(map[int]bool, len(sources))
	for _, s := range sources {
		valid[s.ID] = true
	}
	var out []researchTimelineEvent
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		date, _ := m["date"].(string)
		title, _ := m["title"].(string)
		date = strings.TrimSpace(date)
		title = strings.TrimSpace(title)
		if date == "" || title == "" {
			continue
		}
		desc, _ := m["description"].(string)
		var ids []int
		for _, id := range parseIntSliceAny(m["source_ids"]) {
			if valid[id] {
				ids = appendUniqueInt(ids, id)
			}
		}
		out = append(out, researchTimelineEvent{
			Date:        date,
			Title:       title,
			Description: strings.TrimSpace(desc),
			SourceIDs:   ids,
		})
		if len(out) >= 80 {
			break
		}
	}
	return out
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

func appendUniqueString(slice []string, v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return slice
	}
	for _, x := range slice {
		if x == v {
			return slice
		}
	}
	return append(slice, v)
}

var (
	reThinkingBlockFull    = regexp.MustCompile(`(?is)<\s*(?:think|thinking)\b[^>]*>.*?<\s*/\s*(?:think|thinking)\s*>`)
	reToolCallTagBlock     = regexp.MustCompile(`(?is)<\s*tool_call\b[^>]*>(.*?)<\s*/\s*tool_call\s*>`)
	reQwenFunctionBlock    = regexp.MustCompile(`(?is)<\s*function\s*=\s*([a-zA-Z0-9_.-]+)\s*>(.*?)<\s*/\s*function\s*>`)
	reQwenFunctionUnclosed = regexp.MustCompile(`(?is)<\s*function\s*=\s*([a-zA-Z0-9_.-]+)\s*>(.*)$`)
	reQwenParameterBlock   = regexp.MustCompile(`(?is)<\s*parameter\s*=\s*([a-zA-Z0-9_.-]+)\s*>(.*?)<\s*/\s*parameter\s*>`)
	reOrphanToolXMLTag     = regexp.MustCompile(`(?is)<\s*(?:tool_call\b[^>]*|/\s*tool_call\s*|function\s*=[^>]*|/\s*function\s*|parameter\s*=[^>]*|/\s*parameter\s*)>`)
	rePythonCallStart      = regexp.MustCompile(`(['"` + "`" + `]?)([a-zA-Z_][a-zA-Z0-9_]*)(['"` + "`" + `]?)\s*\(`)
	reBrokenToolOrThinkRe  = regexp.MustCompile(`(?is)<\s*/?\s*(?:think|thinking|tool_call)\b|<\s*(?:function|parameter)\s*=|<\s*/\s*(?:function|parameter)\s*>|` + "```" + `[^\n]*\n[\s\S]*?\b(?:web_search|web_fetch|research_[a-z_]+|finish_research)\s*\(|['"` + "`" + `](?:web_search|web_fetch|research_[a-z_]+|finish_research)['"` + "`" + `]\s*\(`)
)

func isTemplatePlaceholderToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if lower == "example_function_name" || lower == "example_tool" || lower == "function_name" || lower == "tool_name" {
		return true
	}
	return strings.HasPrefix(lower, "example_")
}

func allowedToolNamesMap(tools []any) map[string]bool {
	out := make(map[string]bool, len(tools))
	for _, t := range tools {
		m, ok := t.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := m["function"].(map[string]any)
		if !ok {
			continue
		}
		if name, _ := fn["name"].(string); strings.TrimSpace(name) != "" {
			out[strings.TrimSpace(name)] = true
		}
	}
	return out
}

func stripLeakedThinkingFromContent(content string) (string, bool) {
	if content == "" {
		return "", false
	}
	hadLeak := false
	cleaned := reThinkingBlockFull.ReplaceAllStringFunc(content, func(string) string {
		hadLeak = true
		return ""
	})
	if locs := reSessionThinkCloseTag.FindAllStringIndex(cleaned, -1); len(locs) > 0 {
		last := locs[len(locs)-1]
		cleaned = cleaned[last[1]:]
		hadLeak = true
	}
	if reSessionThinkOpenTag.MatchString(cleaned) {
		cleaned = reSessionThinkOpenTag.ReplaceAllString(cleaned, "")
		hadLeak = true
	}
	return strings.TrimSpace(cleaned), hadLeak
}

func sanitizeDeepResearchAssistantForHistory(msg ollama.ChatMessage) ollama.ChatMessage {
	cp := msg
	cp.Thinking = ""
	cleaned, _ := stripLeakedThinkingFromContent(cp.Content)
	cleaned = reToolCallTagBlock.ReplaceAllString(cleaned, "")
	cleaned = reQwenFunctionBlock.ReplaceAllString(cleaned, "")
	cleaned = reQwenParameterBlock.ReplaceAllString(cleaned, "")
	cleaned = reOrphanToolXMLTag.ReplaceAllString(cleaned, "")
	cleaned = strings.TrimSpace(cleaned)
	if len(cp.ToolCalls) > 0 {
		if idx := strings.Index(cleaned, "```"); idx >= 0 {
			cleaned = strings.TrimSpace(cleaned[:idx])
		}
		tcs := make([]ollama.ToolCall, len(cp.ToolCalls))
		copy(tcs, cp.ToolCalls)
		for i := range tcs {
			rawArgs := bytes.TrimSpace(tcs[i].Function.Arguments)
			if len(rawArgs) == 0 || !json.Valid(rawArgs) {
				tcs[i].Function.Arguments = json.RawMessage("{}")
			} else {
				tcs[i].Function.Arguments = append(json.RawMessage(nil), rawArgs...)
			}
		}
		cp.ToolCalls = tcs
	}
	cp.Content = cleaned
	return cp
}

func hasBrokenToolOrThinkLeak(content string) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	return reBrokenToolOrThinkRe.MatchString(content)
}

func appendRecoveredToolCall(out *[]ollama.ToolCall, allowed map[string]bool, name string, argsBytes []byte) bool {
	name = strings.TrimSpace(name)
	if name == "" || !allowed[name] {
		return false
	}
	trimmed := bytes.TrimSpace(argsBytes)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if !json.Valid(trimmed) {
		return false
	}
	var tc ollama.ToolCall
	tc.Type = "function"
	tc.Function.Index = len(*out)
	tc.Function.Name = name
	tc.Function.Arguments = append(json.RawMessage(nil), trimmed...)
	*out = append(*out, tc)
	return true
}

func parseJSONToolCallPayload(raw string, allowed map[string]bool, out *[]ollama.ToolCall) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	var obj struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj.Name == "" {
		return
	}
	args := bytes.TrimSpace(obj.Arguments)
	if len(args) > 0 && args[0] == '"' {
		var nested string
		if err := json.Unmarshal(args, &nested); err == nil {
			args = []byte(strings.TrimSpace(nested))
		}
	}
	appendRecoveredToolCall(out, allowed, obj.Name, args)
}

func coerceQwenXMLParamValue(key, val string) any {
	v := strings.TrimSpace(val)
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "id", "order", "offset", "limit", "max_results", "start_line", "end_line", "line":
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	case "replace", "overwrite", "replace_all":
		if strings.EqualFold(v, "true") {
			return true
		}
		if strings.EqualFold(v, "false") {
			return false
		}
	}
	return v
}

func extractBalancedJSONObjects(s string) []string {
	var objs []string
	inStr := false
	escaped := false
	depth := 0
	start := -1
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && inStr {
			escaped = true
			continue
		}
		if ch == '"' {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if ch == '{' {
			if depth == 0 {
				start = i
			}
			depth++
		} else if ch == '}' && depth > 0 {
			depth--
			if depth == 0 && start >= 0 {
				objs = append(objs, s[start:i+1])
				start = -1
			}
		}
	}
	return objs
}

func skipPythonWS(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
		i++
	}
	return i
}

func parsePythonStringLiteral(s string, i int) (string, int, bool) {
	if i >= len(s) || (s[i] != '"' && s[i] != '\'') {
		return "", i, false
	}
	quote := s[i]
	// Support triple-quoted strings ("""...""" or '''...''').
	if i+2 < len(s) && s[i+1] == quote && s[i+2] == quote {
		delim := s[i : i+3]
		end := strings.Index(s[i+3:], delim)
		if end < 0 {
			return "", i, false
		}
		return s[i+3 : i+3+end], i + 3 + end + 3, true
	}
	var sb strings.Builder
	i++
	for i < len(s) {
		ch := s[i]
		if ch == '\\' {
			if i+1 >= len(s) {
				return "", i, false
			}
			next := s[i+1]
			switch next {
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			case '\\', '"', '\'':
				sb.WriteByte(next)
			default:
				sb.WriteByte(next)
			}
			i += 2
			continue
		}
		if ch == quote {
			return sb.String(), i + 1, true
		}
		sb.WriteByte(ch)
		i++
	}
	return "", i, false
}

func parsePythonCallKwargs(argText string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(argText)
	if trimmed == "" {
		return map[string]any{}, true
	}
	args := make(map[string]any)
	i := 0
	for {
		i = skipPythonWS(trimmed, i)
		if i >= len(trimmed) {
			break
		}
		keyStart := i
		for i < len(trimmed) && (unicode.IsLetter(rune(trimmed[i])) || unicode.IsDigit(rune(trimmed[i])) || trimmed[i] == '_') {
			i++
		}
		if i == keyStart {
			return nil, false
		}
		key := trimmed[keyStart:i]
		i = skipPythonWS(trimmed, i)
		if i >= len(trimmed) || (trimmed[i] != '=' && trimmed[i] != ':') {
			return nil, false
		}
		i++
		i = skipPythonWS(trimmed, i)
		if i >= len(trimmed) {
			return nil, false
		}

		var val any
		switch {
		case trimmed[i] == '"' || trimmed[i] == '\'':
			strVal, nextIdx, ok := parsePythonStringLiteral(trimmed, i)
			if !ok {
				return nil, false
			}
			val = strVal
			i = nextIdx
		case trimmed[i] == '[' || trimmed[i] == '{':
			openCh := trimmed[i]
			closeCh := byte(']')
			if openCh == '{' {
				closeCh = '}'
			}
			depth := 0
			inStr := false
			strQuote := byte(0)
			esc := false
			start := i
			for i < len(trimmed) {
				ch := trimmed[i]
				if esc {
					esc = false
					i++
					continue
				}
				if inStr {
					if ch == '\\' {
						esc = true
					} else if ch == strQuote {
						inStr = false
					}
					i++
					continue
				}
				if ch == '"' || ch == '\'' {
					inStr = true
					strQuote = ch
				} else if ch == openCh {
					depth++
				} else if ch == closeCh {
					depth--
					if depth == 0 {
						i++
						break
					}
				}
				i++
			}
			if depth != 0 {
				return nil, false
			}
			if err := json.Unmarshal([]byte(trimmed[start:i]), &val); err != nil {
				return nil, false
			}
		default:
			valStart := i
			for i < len(trimmed) && trimmed[i] != ',' {
				i++
			}
			tok := strings.TrimSpace(trimmed[valStart:i])
			switch {
			case tok == "true" || tok == "True":
				val = true
			case tok == "false" || tok == "False":
				val = false
			case tok == "null" || tok == "None":
				val = nil
			default:
				if n, err := strconv.ParseInt(tok, 10, 64); err == nil {
					val = n
				} else if f, err := strconv.ParseFloat(tok, 64); err == nil {
					val = f
				} else {
					return nil, false
				}
			}
		}
		args[key] = val
		i = skipPythonWS(trimmed, i)
		if i < len(trimmed) {
			if trimmed[i] != ',' {
				return nil, false
			}
			i++
		}
	}
	return args, len(args) > 0
}

func findBalancedParenBody(s string, openParenIdx int) (string, int, bool) {
	if openParenIdx < 0 || openParenIdx >= len(s) || s[openParenIdx] != '(' {
		return "", 0, false
	}
	depth := 0
	inStr := false
	tripleQuote := ""
	strQuote := byte(0)
	esc := false
	for i := openParenIdx; i < len(s); i++ {
		ch := s[i]
		if esc {
			esc = false
			continue
		}
		if tripleQuote != "" {
			if strings.HasPrefix(s[i:], tripleQuote) {
				tripleQuote = ""
				i += 2
			}
			continue
		}
		if inStr {
			if ch == '\\' {
				esc = true
			} else if ch == strQuote {
				inStr = false
			}
			continue
		}
		if i+2 < len(s) && (s[i:i+3] == `"""` || s[i:i+3] == `'''`) {
			tripleQuote = s[i : i+3]
			i += 2
			continue
		}
		if ch == '"' || ch == '\'' {
			inStr = true
			strQuote = ch
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
			if depth == 0 {
				return s[openParenIdx+1 : i], i + 1, true
			}
		}
	}
	return "", 0, false
}

func extractTextFallbackToolCalls(content string, allowed map[string]bool) []ollama.ToolCall {
	if len(allowed) == 0 || strings.TrimSpace(content) == "" {
		return nil
	}
	cleaned, _ := stripLeakedThinkingFromContent(content)
	if cleaned == "" {
		return nil
	}

	// 1. JSON inside <tool_call>...</tool_call> tags.
	var out []ollama.ToolCall
	for _, m := range reToolCallTagBlock.FindAllStringSubmatch(cleaned, -1) {
		if len(m) >= 2 {
			parseJSONToolCallPayload(m[1], allowed, &out)
		}
	}
	if len(out) > 0 {
		return out
	}

	// 2. Qwen3.5/3.6 XML <function=NAME><parameter=K>V</parameter></function>.
	for _, fm := range reQwenFunctionBlock.FindAllStringSubmatch(cleaned, -1) {
		if len(fm) < 3 {
			continue
		}
		fnName := strings.TrimSpace(fm[1])
		if !allowed[fnName] {
			continue
		}
		params := make(map[string]any)
		for _, pm := range reQwenParameterBlock.FindAllStringSubmatch(fm[2], -1) {
			if len(pm) >= 3 {
				key := strings.TrimSpace(pm[1])
				if key != "" {
					params[key] = coerceQwenXMLParamValue(key, pm[2])
				}
			}
		}
		if b, err := json.Marshal(params); err == nil {
			appendRecoveredToolCall(&out, allowed, fnName, b)
		}
	}
	if len(out) == 0 {
		for _, fm := range reQwenFunctionUnclosed.FindAllStringSubmatch(cleaned, -1) {
			if len(fm) < 3 {
				continue
			}
			fnName := strings.TrimSpace(fm[1])
			if !allowed[fnName] {
				continue
			}
			params := make(map[string]any)
			for _, pm := range reQwenParameterBlock.FindAllStringSubmatch(fm[2], -1) {
				if len(pm) >= 3 {
					key := strings.TrimSpace(pm[1])
					if key != "" {
						params[key] = coerceQwenXMLParamValue(key, pm[2])
					}
				}
			}
			if len(params) > 0 {
				if b, err := json.Marshal(params); err == nil {
					appendRecoveredToolCall(&out, allowed, fnName, b)
				}
			}
		}
	}
	if len(out) > 0 {
		return out
	}

	// 3. Fenced or standalone JSON object {"name":"...", "arguments":{...}}.
	for _, objStr := range extractBalancedJSONObjects(cleaned) {
		parseJSONToolCallPayload(objStr, allowed, &out)
	}
	if len(out) > 0 {
		return out
	}

	// 4. Python/bash/quoted call syntax: tool_name(key="val", ...) or 'tool_name' (key="val", ...).
	pos := 0
	for pos < len(cleaned) {
		loc := rePythonCallStart.FindStringSubmatchIndex(cleaned[pos:])
		if loc == nil {
			break
		}
		matchStart := pos + loc[0]
		openQ := cleaned[pos+loc[2] : pos+loc[3]]
		nameStart := pos + loc[4]
		nameEnd := pos + loc[5]
		closeQ := cleaned[pos+loc[6] : pos+loc[7]]
		openIdx := pos + loc[1] - 1
		fnName := cleaned[nameStart:nameEnd]
		if openQ != closeQ || !allowed[fnName] {
			pos = nameEnd
			continue
		}
		if matchStart > 0 {
			prev, _ := utf8.DecodeLastRuneInString(cleaned[:matchStart])
			if unicode.IsLetter(prev) || unicode.IsDigit(prev) || prev == '_' || prev == '.' {
				pos = nameEnd
				continue
			}
		}
		body, nextPos, ok := findBalancedParenBody(cleaned, openIdx)
		if !ok {
			pos = openIdx + 1
			continue
		}
		if parsedArgs, ok := parsePythonCallKwargs(body); ok {
			if b, err := json.Marshal(parsedArgs); err == nil {
				appendRecoveredToolCall(&out, allowed, fnName, b)
			}
		}
		pos = nextPos
	}
	return out
}
