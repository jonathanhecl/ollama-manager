package server

import (
	"context"
	"strings"

	"github.com/gense/ollama-manager/internal/ollama"
)

// rendererParserRef is the renderer/parser configuration learned from an
// installed model. The app never hardcodes pairs for specific model names or
// architectures: it reads them from Ollama's own /api/show metadata and applies
// the pair to any model that shares the same architecture and template shape.
type rendererParserRef struct {
	Name         string
	Architecture string
	Template     string
	Renderer     string
	Parser       string
}

// normalizeRendererParserArch folds architecture spellings that differ only in
// punctuation or case (muse-glimmer vs muse_glimmer vs MuseGlimmer).
func normalizeRendererParserArch(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// normalizeRendererParserTemplate collapses whitespace so semantically equal
// chat templates compare equal regardless of formatting.
func normalizeRendererParserTemplate(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// selectRendererParser chooses a renderer/parser pair from installed reference
// models with a matching normalized architecture. A reference whose chat
// template matches the target template is preferred; without a template match
// the pair must be unambiguous across all references for that architecture.
// Conflicting references return empty so the caller degrades gracefully.
func selectRendererParser(refs []rendererParserRef, targetArch, targetTemplate, excludeName string) (string, string) {
	archKey := normalizeRendererParserArch(targetArch)
	if archKey == "" {
		return "", ""
	}
	templateKey := normalizeRendererParserTemplate(targetTemplate)
	excludeName = strings.TrimSpace(excludeName)

	all := make(map[[2]string]struct{})
	exact := make(map[[2]string]struct{})
	for _, ref := range refs {
		if excludeName != "" && strings.TrimSpace(ref.Name) == excludeName {
			continue
		}
		if normalizeRendererParserArch(ref.Architecture) != archKey {
			continue
		}
		renderer := strings.TrimSpace(ref.Renderer)
		parser := strings.TrimSpace(ref.Parser)
		if renderer == "" || parser == "" {
			continue
		}
		key := [2]string{renderer, parser}
		all[key] = struct{}{}
		if templateKey != "" && normalizeRendererParserTemplate(ref.Template) == templateKey {
			exact[key] = struct{}{}
		}
	}
	if len(exact) == 1 {
		for key := range exact {
			return key[0], key[1]
		}
	}
	if len(exact) > 1 {
		return "", ""
	}
	if len(all) == 1 {
		for key := range all {
			return key[0], key[1]
		}
	}
	return "", ""
}

// resolveRendererParser discovers the renderer/parser pair for targetArch from
// installed Ollama models whose /api/show metadata advertises one.
func (s *Server) resolveRendererParser(ctx context.Context, arch, template, excludeName string) (string, string) {
	if normalizeRendererParserArch(arch) == "" || s == nil || s.ollama == nil {
		return "", ""
	}
	models, err := s.ollama.List(ctx)
	if err != nil {
		return "", ""
	}
	refsModels := make([]ollama.Model, 0, len(models))
	for _, m := range models {
		if excludeName != "" && m.Name == excludeName {
			continue
		}
		refsModels = append(refsModels, m)
	}
	if len(refsModels) == 0 {
		return "", ""
	}
	metas := s.fetchModelMeta(ctx, refsModels)
	refs := make([]rendererParserRef, 0, len(refsModels))
	for _, m := range refsModels {
		meta, ok := metas[m.Digest]
		if !ok {
			continue
		}
		refs = append(refs, rendererParserRef{
			Name:         m.Name,
			Architecture: meta.Architecture,
			Template:     meta.Template,
			Renderer:     meta.Renderer,
			Parser:       meta.Parser,
		})
	}
	return selectRendererParser(refs, arch, template, excludeName)
}
