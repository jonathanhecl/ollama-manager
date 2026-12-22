package server

import "testing"

// TestParseResearchTimeline verifies timeline event parsing: required
// date+title, preserved chronological order, ledger filtering of source IDs,
// and duplicate ID collapsing.
func TestParseResearchTimeline(t *testing.T) {
	sources := []researchSource{
		{ID: 1, URL: "https://example.org/a", Title: "A"},
		{ID: 2, URL: "https://example.org/b", Title: "B"},
	}
	v := []any{
		map[string]any{
			"date":        " 2020-03-11 ",
			"title":       " Pandemic declared ",
			"description": " WHO characterizes COVID-19 as a pandemic. ",
			"source_ids":  []any{float64(1), float64(99), float64(1)},
		},
		map[string]any{ // missing date -> dropped
			"title": "No date event",
		},
		map[string]any{ // missing title -> dropped
			"date": "2021-01-01",
		},
		"not-an-object",
		map[string]any{
			"date":       "2021-06-15",
			"title":      "Vaccine rollout",
			"source_ids": []any{float64(2), float64(7)},
		},
	}

	out := parseResearchTimeline(v, sources)
	if len(out) != 2 {
		t.Fatalf("expected 2 valid events, got %d: %+v", len(out), out)
	}
	if out[0].Date != "2020-03-11" || out[0].Title != "Pandemic declared" {
		t.Fatalf("first event not trimmed/preserved: %+v", out[0])
	}
	if len(out[0].SourceIDs) != 1 || out[0].SourceIDs[0] != 1 {
		t.Fatalf("expected source_ids filtered+deduped to [1], got %v", out[0].SourceIDs)
	}
	if out[1].Date != "2021-06-15" || len(out[1].SourceIDs) != 1 || out[1].SourceIDs[0] != 2 {
		t.Fatalf("second event wrong: %+v", out[1])
	}

	if got := parseResearchTimeline(nil, sources); got != nil {
		t.Fatalf("nil input: expected nil, got %v", got)
	}
	if got := parseResearchTimeline("nope", sources); got != nil {
		t.Fatalf("non-array input: expected nil, got %v", got)
	}
	if got := parseResearchTimeline(v, nil); len(got) != 2 || len(got[0].SourceIDs) != 0 {
		t.Fatalf("empty ledger: expected events kept with no source ids, got %+v", got)
	}
}
