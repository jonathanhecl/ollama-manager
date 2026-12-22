package server

import (
	"strings"
	"testing"
)

// Regression: read-only shell inspection of .research/state.json (grep/cat/
// python heredoc reads with slightly tweaked patterns each round) was
// recorded as a fresh "experiment" per round, resetting roundsSinceProgress
// forever so the stall ladder never broke a zombie loop (Round 142+, 51min,
// steps 11/11, auditor already rejected).
func TestIsReadOnlyExecCommand(t *testing.T) {
	readOnly := []string{
		`grep -oE '(Prose|Prosa|全年|显示式)' .research/state.json | sort -u | head -30`,
		`grep -oE '"slug":"[^"]*"' .research/state.json`,
		"cd .research && python3 - <<'PY'\nimport json\ndata=json.load(open('state.json',encoding='utf-8'))\nprint(data)\nPY",
		`cd .research && python3 -c "import json; print(json.load(open('state.json')))"`,
		`cat notes/plan.md | head -50`,
		`ls -la .research`,
		`wc -w notes/draft.md`,
		`python3 -c "import json; d=json.load(open('state.json')); print(len(d['articles']))"`,
	}
	for _, cmd := range readOnly {
		if !isReadOnlyExecCommand(cmd) {
			t.Errorf("expected read-only exec %q", cmd)
		}
	}

	mutating := []string{
		"",
		`python3 scripts/bench.py`,
		`python3 scripts/bench.py --out results.json`,
		`echo mem_ok`,
		`echo deep_ok`,
		`grep -oE 'x' .research/state.json > /tmp/out.txt`,
		`sed -i 's/Prose/Prosa/g' notes/a.md`,
		`cd .research && python3 -c "import json; d=json.load(open('state.json')); json.dump(d, open('state.json','w'))"`,
		`cd .research && python3 - <<'PY'\nopen('notes/x.md','w').write('hi')\nPY`,
		`find . -name '*.tmp' -delete`,
		`cp notes/a.md notes/b.md`,
		`python3 bench.py > results.txt`,
	}
	for _, cmd := range mutating {
		if isReadOnlyExecCommand(cmd) {
			t.Errorf("expected mutating/non-inspection exec %q to not be read-only", cmd)
		}
	}
}

func TestShouldAutoFinishStalledResearch(t *testing.T) {
	profile := deepResearchProfileFor("standard")

	st := &researchState{
		PortalTitle: "La IA en 2026",
		Sources:     []researchSource{{ID: 1, URL: "https://example.com", Title: "Ex", Domain: "example.com"}},
		Articles: []researchArticle{
			{Slug: "a1", GoalID: 1, Order: 1, Title: "A1", Markdown: testSubstantiveMarkdown(230, "[1]"), Citations: []int{1}},
		},
	}
	doneGoal := &researchGoal{
		ID: 1,
		Steps: []researchStep{
			{ID: "s1", Title: "One", Status: "done"},
			{ID: "s2", Title: "Two", Status: "done"},
		},
	}
	summary, ok := shouldAutoFinishStalledResearch(st, doneGoal, profile)
	if !ok {
		t.Fatalf("expected auto-finish allowed when steps done and gate passes")
	}
	if !strings.Contains(summary, "La IA en 2026") {
		t.Fatalf("expected synthesized summary to name the portal, got %q", summary)
	}

	pendingGoal := &researchGoal{
		ID: 1,
		Steps: []researchStep{
			{ID: "s1", Title: "One", Status: "done"},
			{ID: "s2", Title: "Two", Status: "pending"},
		},
	}
	if _, ok := shouldAutoFinishStalledResearch(st, pendingGoal, profile); ok {
		t.Fatalf("expected auto-finish denied while a step is pending")
	}

	noArticles := &researchState{
		Sources:  st.Sources,
		Articles: []researchArticle{},
	}
	if _, ok := shouldAutoFinishStalledResearch(noArticles, doneGoal, profile); ok {
		t.Fatalf("expected auto-finish denied when the deterministic gate fails")
	}

	if _, ok := shouldAutoFinishStalledResearch(st, nil, profile); ok {
		t.Fatalf("expected auto-finish denied for nil goal")
	}
	if _, ok := shouldAutoFinishStalledResearch(nil, doneGoal, profile); ok {
		t.Fatalf("expected auto-finish denied for nil state")
	}
}
