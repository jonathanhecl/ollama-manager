package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The plan is self-reported by the model. A step ticked "done" while its
// notes still describe pending work ("Pendiente: capítulo maestro.") must
// not pass: the server downgrades it back to pending and the finish gate
// rejects it.
func TestResearchStepNotesSayPending(t *testing.T) {
	pending := []string{
		"Pendiente: capítulo maestro.",
		"Pendiente.",
		"pending: fetch the introduction",
		"Not yet verified against sources",
		"Por hacer: consolidar duplicados",
		"Todavía falta escribir la conclusión",
		"Aún falta completar la tabla",
		"Still missing the lab-primary date",
		"not completed — drafting in progress",
	}
	for _, notes := range pending {
		if !researchStepNotesSayPending(notes) {
			t.Errorf("expected pending markers in %q", notes)
		}
	}
	done := []string{
		"Published chapter with citations [1][4].",
		"Auditado: sin duplicados; citas consistentes.",
		"Consolidated duplicate tables; language sweep done.",
		"Fixed the to-document references",
		"",
	}
	for _, notes := range done {
		if researchStepNotesSayPending(notes) {
			t.Errorf("did not expect pending markers in %q", notes)
		}
	}
}

func TestResearchPlanDowngradesDoneWithPendingNotes(t *testing.T) {
	srv := &Server{}
	dir := t.TempDir()
	loaded := false
	state := &researchState{
		PortalTitle: "Honest Steps Title",
		Goals: []researchGoal{{
			ID:     1,
			Depth:  "standard",
			Prompt: "Question?",
			Status: "active",
			Steps: []researchStep{
				{ID: "s1", Title: "Draft: master timeline", Kind: "write", Status: "in_progress", Notes: "working"},
			},
		}},
	}
	goal := &state.Goals[0]

	args, _ := json.Marshal(map[string]any{
		"steps": []map[string]any{
			{"id": "s1", "title": "Draft: master timeline", "kind": "write", "status": "done", "notes": "Pendiente: capítulo maestro."},
			{"id": "s2", "title": "Draft: closing chapter", "kind": "write", "status": "done", "notes": "Published with citations [1]."},
			{"id": "s3", "title": "Draft: intro", "kind": "write", "status": "done", "notes": "pending: write the opening"},
		},
	})
	out, _, _, _, err := srv.runDeepResearchTool(
		context.Background(), nopSink{}, chatRequestBody{}, dir, "m/t", state, goal,
		deepResearchProfileFor("standard"), &loaded, "research_plan", args, nil)
	if err != nil {
		t.Fatalf("research_plan err: %v", err)
	}
	if !strings.Contains(out, "kept pending") {
		t.Fatalf("expected downgrade NOTE in research_plan output, got %q", out)
	}
	byID := map[string]researchStep{}
	for _, st := range goal.Steps {
		byID[st.ID] = st
	}
	if got := byID["s1"].Status; got != "pending" {
		t.Fatalf("existing step marked done with Pendiente notes: status=%q, want pending (steps=%+v)", got, goal.Steps)
	}
	if got := byID["s1"].CompletedAt; got != "" {
		t.Fatalf("downgraded step should clear CompletedAt, got %q", got)
	}
	if got := byID["s2"].Status; got != "done" {
		t.Fatalf("honestly done step s2: status=%q, want done", got)
	}
	if got := byID["s3"].Status; got != "pending" {
		t.Fatalf("new step marked done with pending notes: status=%q, want pending", got)
	}
}

// The finish gate also rejects a done step whose notes say pending, even
// for already-saved states (e.g. a run resumed with such a plan).
func TestFinishGateRejectsDoneStepWithPendingNotes(t *testing.T) {
	state := &researchState{PortalTitle: "Gate Title"}
	goal := &researchGoal{
		ID:     1,
		Depth:  "standard",
		Status: "active",
		Steps: []researchStep{
			{ID: "d1", Title: "Draft: master timeline", Kind: "write", Status: "done", Notes: "Pendiente: capítulo maestro."},
		},
	}
	problems := validateDeepResearchGate(state, goal, deepResearchProfileFor("standard"))
	if !strings.Contains(problems, "still pending") {
		t.Fatalf("gate should reject done+pending-notes step, got:\n%s", problems)
	}
}

// After an auditor rejection with every step closed, the model is fixing
// auditor defects (not publishing): the dock phase must say "auditing".
func TestInferResearchPhaseAuditingAfterRejection(t *testing.T) {
	mk := func(auditPasses int, steps []researchStep) (*researchGoal, *researchState) {
		goal := &researchGoal{ID: 1, Status: "active", AuditPasses: auditPasses, Steps: steps}
		state := &researchState{Articles: []researchArticle{{Slug: "a", GoalID: 1, Title: "A"}}}
		return goal, state
	}
	doneSteps := []researchStep{{ID: "s1", Title: "w", Status: "done"}}

	goal, state := mk(1, doneSteps)
	if got := inferResearchPhase(goal, state, false); got != "auditing" {
		t.Fatalf("all done + AuditPasses=1: phase=%q, want auditing", got)
	}

	goal, state = mk(0, doneSteps)
	if got := inferResearchPhase(goal, state, false); got != "publishing" {
		t.Fatalf("all done + AuditPasses=0: phase=%q, want publishing", got)
	}

	openSteps := []researchStep{{ID: "s1", Title: "w", Status: "pending"}}
	goal, state = mk(1, openSteps)
	if got := inferResearchPhase(goal, state, false); got == "auditing" {
		t.Fatalf("open step + AuditPasses=1: phase=%q, must not be auditing yet", got)
	}
}
