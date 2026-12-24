package server

import (
	"context"
	"testing"
)

func TestNormalizeRendererParserArch(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want string
	}{
		{"muse-glimmer", "museglimmer"},
		{"Muse_Glimmer", "museglimmer"},
		{"  MUSEGLIMMER  ", "museglimmer"},
		{"qwen3.5", "qwen35"},
	} {
		if got := normalizeRendererParserArch(tt.in); got != tt.want {
			t.Errorf("normalizeRendererParserArch(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSelectRendererParser(t *testing.T) {
	refs := []rendererParserRef{
		{Name: "a", Architecture: "Muse_Glimmer", Template: "tpl one", Renderer: "r-one", Parser: "p-one"},
		{Name: "b", Architecture: "muse-glimmer", Template: "tpl  two\n", Renderer: "r-two", Parser: "p-two"},
	}

	tests := []struct {
		name         string
		refs         []rendererParserRef
		arch         string
		template     string
		exclude      string
		wantRenderer string
		wantParser   string
	}{
		{
			name:         "template match selects matching pair",
			refs:         refs,
			arch:         "muse-glimmer",
			template:     "tpl two",
			wantRenderer: "r-two",
			wantParser:   "p-two",
		},
		{
			name:         "unique pair without template match",
			refs:         refs[:1],
			arch:         "museglimmer",
			template:     "different",
			wantRenderer: "r-one",
			wantParser:   "p-one",
		},
		{
			name:     "conflicting pairs without template match",
			refs:     refs,
			arch:     "muse-glimmer",
			template: "unknown",
		},
		{
			name:     "conflicting template matches",
			refs:     []rendererParserRef{refs[0], {Name: "c", Architecture: "muse-glimmer", Template: "tpl one", Renderer: "r-other", Parser: "p-other"}},
			arch:     "muse-glimmer",
			template: "tpl one",
		},
		{
			name:         "excluded reference is ignored",
			refs:         refs[:1],
			arch:         "muse-glimmer",
			exclude:      "a",
			wantRenderer: "",
			wantParser:   "",
		},
		{
			name:     "empty architecture",
			refs:     refs,
			arch:     " ",
			template: "tpl one",
		},
		{
			name:     "unrelated architecture",
			refs:     refs,
			arch:     "other-arch",
			template: "tpl one",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			renderer, parser := selectRendererParser(tt.refs, tt.arch, tt.template, tt.exclude)
			if renderer != tt.wantRenderer || parser != tt.wantParser {
				t.Errorf("got (%q, %q), want (%q, %q)", renderer, parser, tt.wantRenderer, tt.wantParser)
			}
		})
	}
}

func TestResolveRendererParserFromInstalledShow(t *testing.T) {
	oll := newFakeOllama()
	oll.installed = []string{"reference-model:latest", "target:latest"}
	oll.shows = map[string]map[string]any{
		"reference-model:latest": {
			"renderer": "r-ref",
			"parser":   "p-ref",
			"template": "same template",
			"model_info": map[string]any{
				"general.architecture": "Muse_Glimmer",
			},
		},
		"target:latest": {
			"renderer": "r-wrong",
			"parser":   "p-wrong",
			"template": "same template",
			"model_info": map[string]any{
				"general.architecture": "muse-glimmer",
			},
		},
	}
	srv := newTestServer(t, oll.server(t).URL)

	renderer, parser := srv.resolveRendererParser(context.Background(), "muse-glimmer", "same  template", "target:latest")
	if renderer != "r-ref" || parser != "p-ref" {
		t.Fatalf("resolveRendererParser = (%q, %q), want (r-ref, p-ref)", renderer, parser)
	}
}
