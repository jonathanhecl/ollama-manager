package server

import (
	"strings"
	"testing"
)

// The planning protocol must be phased in both the full and compact system
// prompts: outline the skeleton first, explore topic by topic, draft as a
// living draft, review everything and fix the final structure, then assemble.
func TestSystemPromptsPhasedPlanning(t *testing.T) {
	goal := &researchGoal{ID: 1}
	profile := deepResearchProfileFor("standard")

	fullSys := buildDeepResearchSystemPrompt(t.TempDir(), &researchState{}, goal, profile, false)
	for _, want := range []string{
		"Phased Planning & Refine",
		"Phase 1 — OUTLINE",
		"Phase 2 — EXPLORE",
		"Phase 3 — DRAFT",
		"Phase 4 — REVIEW (mandatory, never skip)",
		"Phase 5 — ASSEMBLE",
		"'Outline:'",
		"'Review:'",
		"ORDERED USER DIRECTIVES RULE",
	} {
		if !strings.Contains(fullSys, want) {
			t.Fatalf("full system prompt missing phased-planning marker %q", want)
		}
	}

	compactSys := buildCompactDeepResearchSystemPrompt(&researchState{}, goal, profile)
	for _, want := range []string{
		"PHASED PLANNING (mandatory order)",
		"OUTLINE first",
		"REVIEW all drafts",
		"ASSEMBLE fixes",
	} {
		if !strings.Contains(compactSys, want) {
			t.Fatalf("compact system prompt missing phased-planning marker %q", want)
		}
	}
}
