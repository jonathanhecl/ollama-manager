package server

import (
	"strings"
	"testing"
)

func countStepsWithIDPrefix(goal *researchGoal, prefix string) int {
	n := 0
	for _, st := range goal.Steps {
		if strings.HasPrefix(st.ID, prefix) {
			n++
		}
	}
	return n
}

func TestEnsureAuditFixStep(t *testing.T) {
	goal := &researchGoal{ID: 1, AuditPasses: 1, AuditNote: "DEFECT: five near-duplicate open-weight tables."}

	ensureAuditFixStep(goal, 2)
	if got := countStepsWithIDPrefix(goal, "auditfix-"); got != 1 {
		t.Fatalf("expected exactly 1 auditfix step after first ensure, got %d (steps=%+v)", got, goal.Steps)
	}
	st := goal.Steps[len(goal.Steps)-1]
	if st.ID != "auditfix-1" {
		t.Fatalf("auditfix step ID = %q, want %q", st.ID, "auditfix-1")
	}
	if st.Status != "in_progress" {
		t.Fatalf("auditfix step status = %q, want in_progress", st.Status)
	}
	if st.Kind != "verify" {
		t.Fatalf("auditfix step kind = %q, want verify", st.Kind)
	}
	if !strings.Contains(st.Notes, "DEFECT") {
		t.Fatalf("auditfix step notes should carry the auditor defect, got %q", st.Notes)
	}
	if !strings.Contains(st.Title, "pass 1/2") {
		t.Fatalf("auditfix step title should show the pass budget, got %q", st.Title)
	}

	// A second rejection within the same pass must update in place, not duplicate.
	goal.AuditNote = "DEFECT: updated defect list"
	ensureAuditFixStep(goal, 2)
	if got := countStepsWithIDPrefix(goal, "auditfix-"); got != 1 {
		t.Fatalf("expected still exactly 1 auditfix step after re-ensure, got %d", got)
	}
	if !strings.Contains(goal.Steps[len(goal.Steps)-1].Notes, "updated defect list") {
		t.Fatalf("auditfix step notes should be refreshed, got %q", goal.Steps[len(goal.Steps)-1].Notes)
	}

	// A later pass gets its own step.
	goal.AuditPasses = 2
	ensureAuditFixStep(goal, 3)
	if got := countStepsWithIDPrefix(goal, "auditfix-"); got != 2 {
		t.Fatalf("expected 2 auditfix steps after a new pass, got %d", got)
	}
}

func TestCompleteAuditFixSteps(t *testing.T) {
	goal := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "auditfix-1", Title: "Audit fix (pass 1/2): address auditor defects", Kind: "verify", Status: "in_progress"},
		{ID: "d1", Title: "Draft: chapter", Kind: "write", Status: "done", CompletedAt: "2026-01-01T00:00:00Z"},
	}}

	completeAuditFixSteps(goal)

	st := goal.Steps[0]
	if st.Status != "done" {
		t.Fatalf("auditfix step status = %q, want done", st.Status)
	}
	if strings.TrimSpace(st.CompletedAt) == "" {
		t.Fatalf("auditfix step should get a CompletedAt timestamp")
	}
	other := goal.Steps[1]
	if other.Status != "done" || other.CompletedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("non-auditfix step must stay untouched, got %+v", other)
	}
}

func TestDowngradePendingNotesStepsSweep(t *testing.T) {
	goal := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "d1", Title: "Draft: master timeline", Kind: "write", Status: "done", Notes: "Pendiente: capítulo maestro.", CompletedAt: "2026-01-01T00:00:00Z"},
		{ID: "d2", Title: "Draft: Ene-Mar", Kind: "write", Status: "done", Notes: "Published with citations [1].", CompletedAt: "2026-01-01T00:00:00Z"},
		{ID: "r1", Title: "Review: audit coverage", Kind: "verify", Status: "in_progress", Notes: "Pendiente: nada todavía"},
	}}

	n := downgradePendingNotesSteps(goal)
	if n != 1 {
		t.Fatalf("sweep downgraded %d steps, want 1", n)
	}
	if goal.Steps[0].Status != "pending" || goal.Steps[0].CompletedAt != "" {
		t.Fatalf("done+Pendiente step should be reopened pending without CompletedAt, got %+v", goal.Steps[0])
	}
	if goal.Steps[1].Status != "done" {
		t.Fatalf("honestly-done step must stay done, got %+v", goal.Steps[1])
	}
	if goal.Steps[2].Status != "in_progress" {
		t.Fatalf("in_progress step must be untouched by the sweep, got %+v", goal.Steps[2])
	}

	if n := downgradePendingNotesSteps(&researchGoal{ID: 2, Steps: []researchStep{
		{ID: "d1", Title: "Draft", Kind: "write", Status: "done", Notes: "Published."},
	}}); n != 0 {
		t.Fatalf("sweep on an honest goal downgraded %d steps, want 0", n)
	}
}

func TestInferResearchPhaseAuditingWithAuditFixStep(t *testing.T) {
	state := &researchState{Articles: []researchArticle{{Slug: "a", GoalID: 1}}}
	goal := &researchGoal{
		ID:          1,
		AuditPasses: 1,
		Steps: []researchStep{
			{ID: "d1", Title: "Draft: chapter", Kind: "write", Status: "done"},
			{ID: "auditfix-1", Title: "Audit fix (pass 1/2): address auditor defects", Kind: "verify", Status: "in_progress"},
		},
	}
	// The in_progress audit-fix step breaks the "all closed" shortcut, so the
	// dedicated auditfix branch must win over the generic publishing phase.
	if got := inferResearchPhase(goal, state, false); got != "auditing" {
		t.Fatalf("inferResearchPhase with open auditfix step = %q, want auditing", got)
	}

	// Without the open auditfix step (and without rejected passes), articles win.
	goal.AuditPasses = 0
	goal.Steps = goal.Steps[:1]
	if got := inferResearchPhase(goal, state, false); got != "publishing" {
		t.Fatalf("inferResearchPhase without audit context = %q, want publishing", got)
	}
}
