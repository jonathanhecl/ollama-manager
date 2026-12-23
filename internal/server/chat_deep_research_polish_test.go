package server

import (
	"strings"
	"testing"
)

func TestAllModelStepsClosed(t *testing.T) {
	done := researchStep{ID: "d1", Title: "Draft: chapter", Kind: "write", Status: "done"}
	cases := []struct {
		name string
		goal *researchGoal
		want bool
	}{
		{"all done", &researchGoal{ID: 1, Steps: []researchStep{done}}, true},
		{"one pending", &researchGoal{ID: 1, Steps: []researchStep{done, {ID: "e1", Title: "Explore: x", Kind: "research", Status: "pending"}}}, false},
		{"one in progress", &researchGoal{ID: 1, Steps: []researchStep{done, {ID: "e1", Title: "Explore: x", Kind: "research", Status: "in_progress"}}}, false},
		{"blocked counts closed", &researchGoal{ID: 1, Steps: []researchStep{done, {ID: "e1", Title: "Explore: x", Kind: "research", Status: "blocked", Notes: "source unreachable"}}}, true},
		{"only server steps", &researchGoal{ID: 1, Steps: []researchStep{{ID: "auditfix-1", Title: "Audit fix", Kind: "verify", Status: "in_progress"}}}, false},
		{"empty", &researchGoal{ID: 1}, false},
		{"nil goal", nil, false},
		{"server step ignored", &researchGoal{ID: 1, Steps: []researchStep{done, {ID: "auditfix-1", Title: "Audit fix", Kind: "verify", Status: "in_progress"}, {ID: "polish-1", Title: "Polish", Kind: "write", Status: "in_progress"}}}, true},
	}
	for _, tc := range cases {
		if got := allModelStepsClosed(tc.goal); got != tc.want {
			t.Fatalf("%s: allModelStepsClosed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestEnsurePolishStep(t *testing.T) {
	goal := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "d1", Title: "Draft: chapter", Kind: "write", Status: "done"},
	}}

	st := ensurePolishStep(goal)
	if st == nil || st.ID != "polish-1" {
		t.Fatalf("ensurePolishStep = %+v, want polish-1", st)
	}
	if st.Status != "in_progress" || st.Kind != "write" {
		t.Fatalf("polish step = %+v, want in_progress/write", st)
	}
	if !strings.Contains(st.Title, "Polish") {
		t.Fatalf("polish step title should name the work, got %q", st.Title)
	}

	// While a polish step is in progress, ensure returns the same step.
	again := ensurePolishStep(goal)
	if again == nil || again.ID != "polish-1" {
		t.Fatalf("second ensure = %+v, want the same polish-1", again)
	}
	if got := countStepsWithIDPrefix(goal, "polish-"); got != 1 {
		t.Fatalf("expected exactly 1 polish step, got %d (steps=%+v)", got, goal.Steps)
	}

	// After completion, a later post-plan edit opens a fresh polish step.
	completePolishSteps(goal)
	next := ensurePolishStep(goal)
	if next == nil || next.ID != "polish-2" {
		t.Fatalf("ensure after completion = %+v, want polish-2", next)
	}
}

func TestEnsurePolishStepReusesPendingAndDeduplicatesOpenSteps(t *testing.T) {
	// A user directive pauses server-declared steps to pending; the next
	// post-plan edit must reopen that same step instead of adding polish-2.
	paused := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "d1", Title: "Draft: chapter", Kind: "write", Status: "done"},
		{ID: "polish-1", Title: "Polish: post-plan improvements (server-declared)", Kind: "write", Status: "pending"},
	}}
	st := ensurePolishStep(paused)
	if st == nil || st.ID != "polish-1" || st.Status != "in_progress" {
		t.Fatalf("paused polish step = %+v, want reopened polish-1 in_progress", st)
	}
	if got := countStepsWithIDPrefix(paused, "polish-"); got != 1 {
		t.Fatalf("expected 1 polish step after reopen, got %d: %+v", got, paused.Steps)
	}

	// Existing duplicate open polish steps collapse into the in-progress one.
	dupes := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "polish-1", Title: "Polish: post-plan improvements (server-declared)", Kind: "write", Status: "pending"},
		{ID: "polish-2", Title: "Polish: post-plan improvements (server-declared)", Kind: "write", Status: "in_progress"},
		{ID: "polish-3", Title: "Polish: post-plan improvements (server-declared)", Kind: "write", Status: "pending"},
		{ID: "d1", Title: "Draft: chapter", Kind: "write", Status: "done"},
	}}
	kept := ensurePolishStep(dupes)
	if kept == nil || kept.ID != "polish-2" || kept.Status != "in_progress" {
		t.Fatalf("dedupe must keep the in-progress polish-2, got %+v", kept)
	}
	if got := countStepsWithIDPrefix(dupes, "polish-"); got != 1 {
		t.Fatalf("expected duplicate open polish steps collapsed to 1, got %d: %+v", got, dupes.Steps)
	}

	// New IDs advance past the highest existing suffix even after gaps.
	gapped := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "polish-1", Title: "Polish", Kind: "write", Status: "done"},
		{ID: "polish-3", Title: "Polish", Kind: "write", Status: "done"},
	}}
	fresh := ensurePolishStep(gapped)
	if fresh == nil || fresh.ID != "polish-4" {
		t.Fatalf("ensure after non-contiguous history = %+v, want polish-4", fresh)
	}
}

func TestCompletePolishSteps(t *testing.T) {
	goal := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "polish-1", Title: "Polish: post-plan improvements (server-declared)", Kind: "write", Status: "in_progress"},
		{ID: "d1", Title: "Draft: chapter", Kind: "write", Status: "done", CompletedAt: "2026-01-01T00:00:00Z"},
	}}

	completePolishSteps(goal)

	st := goal.Steps[0]
	if st.Status != "done" {
		t.Fatalf("polish step status = %q, want done", st.Status)
	}
	if strings.TrimSpace(st.CompletedAt) == "" {
		t.Fatalf("polish step should get a CompletedAt timestamp")
	}
	other := goal.Steps[1]
	if other.Status != "done" || other.CompletedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("model step must stay untouched, got %+v", other)
	}
}

func TestIsServerDeclaredStepID(t *testing.T) {
	for _, id := range []string{"auditfix-1", "auditfix-12", "polish-1", "polish-2"} {
		if !isServerDeclaredStepID(id) {
			t.Fatalf("isServerDeclaredStepID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"d1", "o1", "e1", "r1", "a1", "", "polish", "audit-fix-1"} {
		if isServerDeclaredStepID(id) {
			t.Fatalf("isServerDeclaredStepID(%q) = true, want false", id)
		}
	}
}

func TestPendingPhaseStepTitles(t *testing.T) {
	goal := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "o1", Title: "Outline: skeleton", Kind: "research", Status: "done"},
		{ID: "e1", Title: "Explore: Ene–Mar 2026", Kind: "research", Status: "in_progress"},
		{ID: "e2", Title: "Explore: Abr–Jun 2026", Kind: "research", Status: "pending"},
		{ID: "e3", Title: "explore: Jul–Sep 2026", Kind: "research", Status: "pending"},
		{ID: "d1", Title: "Draft: chapters", Kind: "write", Status: "pending"},
		{ID: "polish-1", Title: "Polish: server-declared", Kind: "write", Status: "pending"},
	}}
	got := pendingPhaseStepTitles(goal)
	if len(got) != 2 {
		t.Fatalf("pendingPhaseStepTitles = %v, want the 2 pending Explore steps (in_progress and Draft excluded)", got)
	}
	if got[0] != "Explore: Abr–Jun 2026" || got[1] != "explore: Jul–Sep 2026" {
		t.Fatalf("unexpected titles: %v", got)
	}
	if got := pendingPhaseStepTitles(nil); got != nil {
		t.Fatalf("nil goal = %v, want nil", got)
	}
	honest := &researchGoal{ID: 1, Steps: []researchStep{
		{ID: "e1", Title: "Explore: x", Kind: "research", Status: "done"},
	}}
	if got := pendingPhaseStepTitles(honest); len(got) != 0 {
		t.Fatalf("honest goal = %v, want empty", got)
	}
}
