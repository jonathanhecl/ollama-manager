package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The portal is a living draft: a research_plan update (title, brief, step
// check-off) must regenerate index.html immediately, not wait for the first
// article publish.
func TestResearchPlanRefreshesPortal(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	loaded := false
	state := &researchState{
		PortalTitle: "Living Draft Title",
		Goals: []researchGoal{{
			ID:     1,
			Depth:  "standard",
			Prompt: "Question?",
			Status: "active",
		}},
	}
	goal := &state.Goals[0]

	args, _ := json.Marshal(map[string]any{
		"portal_title": "Living Draft Title",
		"steps": []map[string]any{
			{"id": "s1", "title": "First investigation step", "kind": "research", "status": "in_progress"},
		},
	})
	out, _, progressMade, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", state, goal,
		deepResearchProfileFor("standard"), &loaded, "research_plan", args, nil)
	if err != nil {
		t.Fatalf("research_plan err: %v", err)
	}
	if !progressMade {
		t.Fatalf("expected research_plan to report progress, out=%q", out)
	}
	if !loaded {
		t.Fatalf("expected artifact preview update to mark the artifact loaded")
	}

	html, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatalf("expected portal index.html refreshed by research_plan: %v", err)
	}
	content := string(html)
	if !strings.Contains(content, "Living Draft Title") {
		t.Fatalf("portal should embed the portal title after plan refresh")
	}
	if !strings.Contains(content, "First investigation step") {
		t.Fatalf("portal should embed the plan step after plan refresh")
	}

	// A follow-up plan update (step completed) refreshes the web again.
	args2, _ := json.Marshal(map[string]any{
		"steps": []map[string]any{
			{"id": "s1", "title": "First investigation step", "kind": "research", "status": "done"},
		},
	})
	if _, _, _, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", state, goal,
		deepResearchProfileFor("standard"), &loaded, "research_plan", args2, nil); err != nil {
		t.Fatalf("research_plan close err: %v", err)
	}
	html2, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatalf("expected portal index.html after second plan update: %v", err)
	}
	if !strings.Contains(string(html2), `"status":"done"`) {
		t.Fatalf("portal should reflect the completed step after second plan refresh")
	}
}
