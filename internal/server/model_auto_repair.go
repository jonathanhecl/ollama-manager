package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gense/ollama-manager/internal/ollama"
)

// Auto repair is an in-place model health pass built on top of the stop-fix
// engine. It probes the model once, proposes every repair it can prove from
// runtime metadata (broken stops, missing thinking/tools template support,
// missing draft/projector companions) and rebuilds the same model name so a
// Hugging Face import does not end up with a second `:fixed` copy.
//
// Detection is intentionally organic: capabilities come from /api/show and the
// live template, missing support is corroborated by installed reference models
// with the same architecture, and companion files come from the model's own
// Hugging Face repo. No model name or architecture table is hardcoded.
const (
	autoRepairTuneNumPredict = 64
	autoRepairTuneTimeout    = 120 * time.Second
	autoRepairHFTimeout      = 6 * time.Second
)

var autoRepairTuneCandidates = []int{0, 1, 2, 3, 4, 5, 6, 7, 8}

type autoRepairRequest struct {
	Model           string    `json:"model"`
	Prompt          string    `json:"prompt,omitempty"`
	Stops           *[]string `json:"stops,omitempty"`
	Draft           string    `json:"draft,omitempty"`
	Projector       string    `json:"projector,omitempty"`
	AttachDraft     bool      `json:"attach_draft,omitempty"`
	AttachProjector bool      `json:"attach_projector,omitempty"`
	TuneDraft       *bool     `json:"tune_draft,omitempty"`
	RemoveDraft     bool      `json:"remove_draft,omitempty"`
	ChooseDraft     bool      `json:"choose_draft,omitempty"`
	DraftNumPredict *int      `json:"draft_num_predict,omitempty"`
	Confirm         bool      `json:"confirm,omitempty"`
}

type autoRepairCompanion struct {
	Ref       string `json:"ref"`
	Filename  string `json:"filename"`
	Size      int64  `json:"size,omitempty"`
	Digest    string `json:"digest,omitempty"`
	Suggested bool   `json:"suggested,omitempty"`
}

type autoRepairStep struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

const (
	autoRepairStatusOK          = "ok"
	autoRepairStatusFix         = "fix"
	autoRepairStatusAvailable   = "available"
	autoRepairStatusMissing     = "missing"
	autoRepairStatusUnavailable = "unavailable"
)

type autoRepairPreview struct {
	Model                  string                `json:"model"`
	Prompt                 string                `json:"prompt"`
	Supported              bool                  `json:"supported"`
	NeedsFix               bool                  `json:"needs_fix"`
	HasActions             bool                  `json:"has_actions"`
	StopFix                *stopFixPreview       `json:"stop_fix,omitempty"`
	Steps                  []autoRepairStep      `json:"steps"`
	CurrentCapabilities    []string              `json:"current_capabilities,omitempty"`
	PlannedCapabilities    []string              `json:"planned_capabilities,omitempty"`
	MissingCapabilities    []string              `json:"missing_capabilities,omitempty"`
	NeedsThinking          bool                  `json:"needs_thinking,omitempty"`
	NeedsTools             bool                  `json:"needs_tools,omitempty"`
	TemplateChanged        bool                  `json:"template_changed,omitempty"`
	TemplatePreset         string                `json:"template_preset,omitempty"`
	PlannedRenderer        string                `json:"planned_renderer,omitempty"`
	PlannedParser          string                `json:"planned_parser,omitempty"`
	ProbeError             string                `json:"probe_error,omitempty"`
	CanRemoveDraft         bool                  `json:"can_remove_draft,omitempty"`
	RemoveDraftRecommended bool                  `json:"remove_draft_recommended,omitempty"`
	HasDraft               bool                  `json:"has_draft"`
	DraftDigest            string                `json:"draft_digest,omitempty"`
	CurrentDraftPredict    int                   `json:"current_draft_num_predict,omitempty"`
	TuneDraft              bool                  `json:"tune_draft"`
	TuningCandidates       []int                 `json:"tuning_candidates,omitempty"`
	DraftCompanions        []autoRepairCompanion `json:"draft_companions,omitempty"`
	ProjectorCompanions    []autoRepairCompanion `json:"projector_companions,omitempty"`
	HasProjector           bool                  `json:"has_projector"`
	HasVision              bool                  `json:"has_vision"`
	VisionSupported        bool                  `json:"vision_supported,omitempty"`
	SourceRepo             string                `json:"source_repo,omitempty"`
	Notes                  []string              `json:"notes,omitempty"`
	Warnings               []string              `json:"warnings,omitempty"`
	Modelfile              string                `json:"modelfile,omitempty"`
	// PlannedTemplate is internal (never serialized) and reused by apply.
	PlannedTemplate string `json:"-"`
}

type autoRepairPlan struct {
	Supported           bool
	HasThinking         bool
	HasTools            bool
	NeedsThinking       bool
	NeedsTools          bool
	TemplateChanged     bool
	TemplatePreset      string
	PlannedTemplate     string
	Renderer            string
	Parser              string
	CurrentCapabilities []string
	PlannedCapabilities []string
	MissingCapabilities []string
	ProbeError          string
	HasDraft            bool
	DraftDigest         string
	CurrentDraftPredict int
	DraftCompanions     []autoRepairCompanion
	ProjectorCompanions []autoRepairCompanion
	HasProjector        bool
	HasVision           bool
	VisionSupported     bool
	SourceRepo          string
	Steps               []autoRepairStep
	Notes               []string
	Warnings            []string
}

type autoRepairDraftTune struct {
	DraftNumPredict int     `json:"draft_num_predict"`
	TokensPerSecond float64 `json:"tokens_per_second,omitempty"`
	EvalCount       int     `json:"eval_count,omitempty"`
	Error           string  `json:"error,omitempty"`
}

type autoRepairResult struct {
	Model               string                `json:"model"`
	Replaced            bool                  `json:"replaced"`
	BackupPath          string                `json:"backup_path,omitempty"`
	Stops               []string              `json:"stops,omitempty"`
	StopFixed           bool                  `json:"stop_fixed"`
	TemplateChanged     bool                  `json:"template_changed"`
	AddedCapabilities   []string              `json:"added_capabilities,omitempty"`
	Capabilities        []string              `json:"capabilities,omitempty"`
	DraftAttached       bool                  `json:"draft_attached"`
	DraftRemoved        bool                  `json:"draft_removed,omitempty"`
	ProjectorAttached   bool                  `json:"projector_attached"`
	DraftNumPredict     int                   `json:"draft_num_predict"`
	AwaitingDraftChoice bool                  `json:"awaiting_draft_choice,omitempty"`
	DraftTuning         []autoRepairDraftTune `json:"draft_tuning,omitempty"`
	Verify              stopFixProbeResult    `json:"verify"`
	Warnings            []string              `json:"warnings,omitempty"`
	Steps               []autoRepairStep      `json:"steps,omitempty"`
	CompanionRefs       map[string]string     `json:"-"`
	ExtraAlertMessages  []string              `json:"-"`
}

// ---------------------------------------------------------------------------
// Organic capability and template detection
// ---------------------------------------------------------------------------

func autoRepairTemplateText(show *ollama.ShowResponse) string {
	if show == nil {
		return ""
	}
	parts := []string{show.Template}
	if tpl, err := extractTripleQuotedDirective(show.Modelfile, "TEMPLATE"); err == nil && tpl != "" {
		parts = append(parts, tpl)
	}
	if tpl := extractLineDirective(show.Modelfile, "TEMPLATE"); tpl != "" {
		parts = append(parts, tpl)
	}
	for key, raw := range show.ModelInfo {
		if !strings.Contains(strings.ToLower(key), "chat_template") {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func templateHasToolsMarker(text string) bool {
	l := strings.ToLower(text)
	for _, marker := range []string{".tools", ".toolcalls", ".tool_calls", "<tool_call", "if tools", "tools is defined", "tools is iterable"} {
		if strings.Contains(l, marker) {
			return true
		}
	}
	return false
}

func templateHasThinkingMarker(text string) bool {
	l := strings.ToLower(text)
	for _, marker := range []string{".thinking", "<think", "</think", "<|thinking|>", "enable_thinking", "reasoning_effort"} {
		if strings.Contains(l, marker) {
			return true
		}
	}
	return false
}

// autoRepairTemplatePreset infers the chat format family ONLY from markers
// actually present in the model's template (or a same-architecture reference),
// never from the model name or architecture string.
func autoRepairTemplatePreset(text string) string {
	l := strings.ToLower(text)
	switch {
	case strings.Contains(l, "<|start_header_id|>"):
		return "llama3"
	case strings.Contains(l, "<|start|>") && strings.Contains(l, "<|message|>"):
		return "muse_glimmer"
	case strings.Contains(l, "<start_of_turn>"):
		return "gemma"
	case strings.Contains(l, "<|turn>") || strings.Contains(l, "<turn|>"):
		return "gemma2_unsloth"
	case strings.Contains(l, "<|startoftext|>"):
		return "lfm2"
	case strings.Contains(l, "<|im_start|>"):
		return "qwen35"
	default:
		return ""
	}
}

func autoRepairTemplate(preset string, tools, thinking bool) string {
	switch preset {
	case "qwen35", "qwen", "generic", "chatml", "hf_generic", "":
		return repairTemplate("qwen35", tools, thinking)
	case "llama3":
		var b strings.Builder
		b.WriteString(`{{- if .System }}<|start_header_id|>system<|end_header_id|>

{{ .System }}<|eot_id|>{{ end }}
`)
		if tools {
			b.WriteString(`{{- if .Tools }}<|start_header_id|>system<|end_header_id|>

Available tools:
{{ range .Tools }}{{ . }}
{{ end }}<|eot_id|>{{ end }}
`)
		}
		b.WriteString(`{{- range .Messages }}<|start_header_id|>{{ .Role }}<|end_header_id|>

{{ .Content }}`)
		if tools {
			b.WriteString(`{{ if .ToolCalls }}
{{ range .ToolCalls }}{{ . }}
{{ end }}{{ end }}`)
		}
		if thinking {
			b.WriteString(`{{ if .Thinking }}
{{ .Thinking }}{{ end }}`)
		}
		b.WriteString(`<|eot_id|>{{ end }}<|start_header_id|>assistant<|end_header_id|>

`)
		return b.String()
	case "gemma":
		var b strings.Builder
		b.WriteString(`{{- if .System }}<start_of_turn>system
{{ .System }}<end_of_turn>
{{ end }}`)
		if tools {
			b.WriteString(`{{- if .Tools }}<start_of_turn>system
Available tools:
{{ range .Tools }}{{ . }}
{{ end }}<end_of_turn>
{{ end }}`)
		}
		b.WriteString(`{{- range .Messages }}<start_of_turn>{{ .Role }}
{{ .Content }}`)
		if tools {
			b.WriteString(`{{ if .ToolCalls }}
{{ range .ToolCalls }}{{ . }}
{{ end }}{{ end }}`)
		}
		if thinking {
			b.WriteString(`{{ if .Thinking }}
{{ .Thinking }}{{ end }}`)
		}
		b.WriteString(`<end_of_turn>
{{ end }}<start_of_turn>assistant
`)
		return b.String()
	case "gemma2_unsloth":
		var b strings.Builder
		b.WriteString(`{{- if .System }}<bos><|turn>system
{{ .System }}<turn|>
{{ end }}`)
		if tools {
			b.WriteString(`{{- if .Tools }}<bos><|turn>system
Available tools:
{{ range .Tools }}{{ . }}
{{ end }}<turn|>
{{ end }}`)
		}
		b.WriteString(`{{- range .Messages }}<|turn|>{{ .Role }}
{{ .Content }}`)
		if tools {
			b.WriteString(`{{ if .ToolCalls }}
{{ range .ToolCalls }}{{ . }}
{{ end }}{{ end }}`)
		}
		if thinking {
			b.WriteString(`{{ if .Thinking }}
{{ .Thinking }}{{ end }}`)
		}
		b.WriteString(`<turn|>
{{ end }}<|turn>model
`)
		return b.String()
	case "muse_glimmer", "muse-glimmer", "glimmer", "muse":
		var b strings.Builder
		b.WriteString(`{{- if .System }}<|start|>system<|message|>
{{ .System }}<|eot|>
{{ end -}}`)
		if tools {
			b.WriteString(`{{- if .Tools }}<|start|>system<|message|>
Available tools:
{{ range .Tools }}{{ . }}
{{ end }}<|eot|>
{{ end -}}`)
		}
		b.WriteString(`{{- range .Messages }}<|start|>{{ .Role }}<|message|>
{{ .Content }}`)
		if tools {
			b.WriteString(`{{ if .ToolCalls }}
{{ range .ToolCalls }}{{ . }}
{{ end }}{{ end }}`)
		}
		if thinking {
			b.WriteString(`{{ if .Thinking }}
{{ .Thinking }}{{ end }}`)
		}
		b.WriteString(`<|eot|>
{{ end -}}<|start|>assistant<|message|>
`)
		return b.String()
	case "lfm2":
		var b strings.Builder
		b.WriteString(`{{ if .System }}<|startoftext|><|im_start|>system
{{ .System }}<|im_end|>
{{ end }}`)
		if tools {
			b.WriteString(`{{ if .Tools }}<|startoftext|><|im_start|>system
Available tools:
{{ range .Tools }}{{ . }}
{{ end }}<|im_end|>
{{ end }}`)
		}
		b.WriteString(`{{ if .Prompt }}<|im_start|>user
{{ .Prompt }}<|im_end|>
{{ end }}<|im_start|>assistant
`)
		if thinking {
			b.WriteString(`{{ if .Thinking }}{{ .Thinking }}{{ end }}
`)
		}
		b.WriteString(`{{ .Response }}<|im_end|>
`)
		return b.String()
	default:
		return ""
	}
}

// autoRepairReferences learns capabilities, template shape and renderer/parser
// from installed models that share the target's architecture. Missing data is
// ignored so unknown architectures degrade gracefully.
func (s *Server) autoRepairReferences(ctx context.Context, show *ollama.ShowResponse, exclude string) (tools, thinking bool, templateText, renderer, parser string) {
	archKey := normalizeRendererParserArch(extractArchitecture(show))
	if archKey == "" || s == nil || s.ollama == nil {
		return
	}
	models, err := s.ollama.List(ctx)
	if err != nil || len(models) == 0 {
		return
	}
	filtered := make([]ollama.Model, 0, len(models))
	for _, m := range models {
		if strings.TrimSpace(m.Name) == strings.TrimSpace(exclude) {
			continue
		}
		filtered = append(filtered, m)
	}
	if len(filtered) == 0 {
		return
	}
	metas := s.fetchModelMeta(ctx, filtered)
	refs := make([]rendererParserRef, 0, len(filtered))
	for _, m := range filtered {
		meta, ok := metas[m.Digest]
		if !ok || normalizeRendererParserArch(meta.Architecture) != archKey {
			continue
		}
		refs = append(refs, rendererParserRef{
			Name:         m.Name,
			Architecture: meta.Architecture,
			Template:     meta.Template,
			Renderer:     meta.Renderer,
			Parser:       meta.Parser,
		})
		if hasCapability(meta.Capabilities, "tools") {
			tools = true
		}
		if hasCapability(meta.Capabilities, "thinking") {
			thinking = true
		}
		if templateText == "" && strings.TrimSpace(meta.Template) != "" {
			templateText = meta.Template
		}
	}
	renderer, parser = selectRendererParser(refs, extractArchitecture(show), show.Template, exclude)
	return
}

func (s *Server) autoRepairStoredDraftHex(ctx context.Context, model string, show *ollama.ShowResponse) (string, bool) {
	if s == nil || s.customModels == nil {
		return "", false
	}
	rec, ok := s.customModels.GetDraft(model)
	if !ok {
		return "", false
	}
	digest := strings.ToLower(strings.TrimSpace(rec.Digest))
	digest = strings.TrimPrefix(digest, "sha256:")
	if !hfSHA256Regex.MatchString(digest) {
		return "", false
	}
	if !rec.ModelModifiedAt.IsZero() && show != nil && !show.ModifiedAt.IsZero() && !rec.ModelModifiedAt.Equal(show.ModifiedAt) {
		return "", false
	}
	if s.ollama != nil {
		exists, err := s.ollama.HeadBlob(ctx, "sha256:"+digest)
		if err == nil && !exists {
			return "", false
		}
	}
	return digest, true
}

func autoRepairParseDraftNumPredict(show *ollama.ShowResponse) (int, bool) {
	params, _ := parseShowParameters(show.Parameters)
	v, ok := params["draft_num_predict"]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func autoRepairPinnedURL(repo, revision, filename string) string {
	segs := strings.Split(strings.TrimPrefix(filename, "/"), "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return "https://huggingface.co/" + repo + "/resolve/" + revision + "/" + strings.Join(segs, "/")
}

// autoRepairPlanFromShow builds the non-destructive diagnosis/plan for a model.
func (s *Server) autoRepairPlanFromShow(ctx context.Context, model, prompt string, show *ollama.ShowResponse, stopPreview *stopFixPreview, emit func(event string, payload any)) *autoRepairPlan {
	if show == nil {
		show = &ollama.ShowResponse{}
	}
	emitStopFixPreviewProgress(emit, "check_capabilities", "running", "")
	plan := &autoRepairPlan{
		Supported:           stopPreview != nil && stopPreview.Supported,
		HasProjector:        len(show.ProjectorInfo) > 0,
		CurrentCapabilities: withoutProjectorCaps(append([]string(nil), show.Capabilities...), len(show.ProjectorInfo) > 0, show.Details.Format),
	}
	plan.HasThinking = hasCapability(show.Capabilities, "thinking")
	plan.HasTools = hasCapability(show.Capabilities, "tools")
	plan.HasVision = hasCapability(plan.CurrentCapabilities, "vision")
	plan.VisionSupported = hasCapability(show.Capabilities, "vision") || len(show.ProjectorInfo) > 0
	plan.DraftDigest = repairExistingDraftDigest(show.Modelfile)
	plan.HasDraft = plan.DraftDigest != ""
	if !plan.HasDraft {
		if hex, ok := s.autoRepairStoredDraftHex(ctx, model, show); ok {
			plan.DraftDigest = "sha256:" + hex
			plan.HasDraft = true
		}
	}
	draftPredict, draftPredictSet := autoRepairParseDraftNumPredict(show)
	if draftPredictSet {
		plan.CurrentDraftPredict = draftPredict
	} else if plan.HasDraft {
		plan.CurrentDraftPredict = 4
	}

	templateText := autoRepairTemplateText(show)
	refTools, refThinking, refTemplate, refRenderer, refParser := s.autoRepairReferences(ctx, show, model)
	preset := autoRepairTemplatePreset(templateText)
	if preset == "" {
		preset = autoRepairTemplatePreset(refTemplate)
		templateText = templateText + "\n" + refTemplate
	}
	plan.TemplatePreset = preset
	plan.Renderer = firstNonEmpty(strings.TrimSpace(show.Renderer), strings.TrimSpace(extractLineDirective(show.Modelfile, "RENDERER")), refRenderer)
	plan.Parser = firstNonEmpty(strings.TrimSpace(show.Parser), strings.TrimSpace(extractLineDirective(show.Modelfile, "PARSER")), refParser)

	thinkingSignal := templateHasThinkingMarker(templateText) || show.Thinking != nil || refThinking
	toolsSignal := templateHasToolsMarker(templateText) || refTools
	plan.NeedsTools = !plan.HasTools && toolsSignal && preset != ""
	plan.NeedsThinking = !plan.HasThinking && thinkingSignal && preset != ""

	// Capability steps.
	toolsStep := autoRepairStep{ID: "tools", Status: autoRepairStatusOK, Detail: "tools capability already advertised"}
	switch {
	case plan.HasTools:
	case toolsSignal && preset != "":
		toolsStep = autoRepairStep{ID: "tools", Status: autoRepairStatusFix, Detail: "template/model metadata signals tool support; add the tools template tag"}
	case toolsSignal:
		toolsStep = autoRepairStep{ID: "tools", Status: autoRepairStatusUnavailable, Detail: "tools are referenced but the template format could not be recognized safely"}
	default:
		toolsStep = autoRepairStep{ID: "tools", Status: autoRepairStatusUnavailable, Detail: "no runtime or template signal for tool support was found"}
	}
	thinkingStep := autoRepairStep{ID: "thinking", Status: autoRepairStatusOK, Detail: "thinking capability already advertised"}
	switch {
	case plan.HasThinking:
	case thinkingSignal && preset != "":
		thinkingStep = autoRepairStep{ID: "thinking", Status: autoRepairStatusFix, Detail: "template/model metadata signals thinking support; add the thinking template tag"}
	case thinkingSignal:
		thinkingStep = autoRepairStep{ID: "thinking", Status: autoRepairStatusUnavailable, Detail: "thinking is referenced but the template format could not be recognized safely"}
	default:
		thinkingStep = autoRepairStep{ID: "thinking", Status: autoRepairStatusUnavailable, Detail: "no runtime or template signal for thinking support was found"}
	}

	plan.PlannedCapabilities = append([]string(nil), plan.CurrentCapabilities...)
	if plan.NeedsTools {
		plan.PlannedCapabilities = appendUniqueFold(plan.PlannedCapabilities, "tools")
		plan.MissingCapabilities = append(plan.MissingCapabilities, "tools")
	}
	if plan.NeedsThinking {
		plan.PlannedCapabilities = appendUniqueFold(plan.PlannedCapabilities, "thinking")
		plan.MissingCapabilities = append(plan.MissingCapabilities, "thinking")
	}
	if plan.NeedsTools || plan.NeedsThinking {
		plan.PlannedTemplate = autoRepairTemplate(preset, plan.HasTools || plan.NeedsTools, plan.HasThinking || plan.NeedsThinking)
		plan.TemplateChanged = plan.PlannedTemplate != ""
		if !plan.TemplateChanged {
			plan.NeedsTools = false
			plan.NeedsThinking = false
			plan.MissingCapabilities = nil
			plan.PlannedCapabilities = append([]string(nil), plan.CurrentCapabilities...)
			toolsStep = autoRepairStep{ID: "tools", Status: autoRepairStatusUnavailable, Detail: "could not build a tools template for this format"}
			thinkingStep = autoRepairStep{ID: "thinking", Status: autoRepairStatusUnavailable, Detail: "could not build a thinking template for this format"}
		} else {
			plan.Warnings = append(plan.Warnings, "The chat template will be regenerated to add the missing capability tags; inspect the verification reply after applying.")
		}
	}
	emitStopFixPreviewProgress(emit, "check_capabilities", "done", autoRepairCapabilityProgressDetail(plan))

	// Stop step derived from the existing stop-fix preview.
	stopStep := autoRepairStep{ID: "stops", Status: autoRepairStatusOK, Detail: "the model answered with its current stops"}
	if stopPreview != nil {
		switch {
		case !stopPreview.Supported:
			stopStep = autoRepairStep{ID: "stops", Status: autoRepairStatusUnavailable, Detail: "stop probing is not supported for this model"}
		case stopPreview.NeedsFix:
			stopStep = autoRepairStep{ID: "stops", Status: autoRepairStatusFix, Detail: fmt.Sprintf("blank reply caused by stop tokens; proposed %d safe stop(s)", len(stopPreview.ProposedStops))}
		case stopPreview.Diagnosis == stopFixDiagnosisTemplate:
			stopStep = autoRepairStep{ID: "stops", Status: autoRepairStatusUnavailable, Detail: "the model stays blank even with every stop disabled; stop tokens are not the cause"}
		}
	}

	// Hugging Face companion lookup (best effort, bounded).
	emitStopFixPreviewProgress(emit, "check_companions", "running", "")
	if repoName, tag, ok := parseHFJobName(model); ok {
		plan.SourceRepo = repoName
		lookupCtx, cancel := context.WithTimeout(ctx, autoRepairHFTimeout)
		hfPreview, err := s.buildHFRecoveryPreview(lookupCtx, repoName, tag)
		cancel()
		if err != nil {
			if !plan.HasDraft || !plan.HasProjector {
				plan.Notes = append(plan.Notes, "Could not read the Hugging Face repo for companion files: "+sanitizeHFErr(err).Error())
			}
			emitStopFixPreviewProgress(emit, "check_companions", "done", fmt.Sprintf("Could not read companion files from %s: %v", repoName, sanitizeHFErr(err)))
		} else {
			mainQuant := show.Details.QuantizationLevel
			var suggestedDraft string
			if d := hfSelectDraft(hfPreview.Drafts, mainQuant, ""); d != nil {
				suggestedDraft = d.Filename
			}
			for _, d := range hfPreview.Drafts {
				plan.DraftCompanions = append(plan.DraftCompanions, autoRepairCompanion{
					Ref:       autoRepairPinnedURL(repoName, hfPreview.Revision, d.Filename),
					Filename:  d.Filename,
					Size:      d.Size,
					Digest:    d.Digest,
					Suggested: d.Filename == suggestedDraft,
				})
			}
			for _, p := range hfPreview.Projectors {
				plan.ProjectorCompanions = append(plan.ProjectorCompanions, autoRepairCompanion{
					Ref:       autoRepairPinnedURL(repoName, hfPreview.Revision, p.Filename),
					Filename:  p.Filename,
					Size:      p.Size,
					Digest:    p.Digest,
					Suggested: len(plan.ProjectorCompanions) == 0,
				})
			}
			emitStopFixPreviewProgress(emit, "check_companions", "done", fmt.Sprintf("Found %d draft candidate(s) and %d vision projector(s) in the source repo.", len(plan.DraftCompanions), len(plan.ProjectorCompanions)))
		}
	} else {
		emitStopFixPreviewProgress(emit, "check_companions", "done", "Not a Hugging Face model; companion lookup skipped.")
	}

	if !plan.HasDraft && draftPredictSet {
		// A persisted draft_num_predict parameter is written by auto repair only
		// after a draft has been attached. If the Ollama build omits DRAFT from
		// /api/show, use a matching companion blob or the parameter itself to
		// avoid downloading and re-attaching the same draft on every run.
		for _, companion := range plan.DraftCompanions {
			digest := strings.ToLower(strings.TrimSpace(companion.Digest))
			if !hfSHA256Regex.MatchString(digest) {
				continue
			}
			if exists, err := s.ollama.HeadBlob(ctx, "sha256:"+digest); err == nil && exists {
				plan.DraftDigest = "sha256:" + digest
				plan.HasDraft = true
				break
			}
		}
		if !plan.HasDraft {
			plan.HasDraft = true
		}
	}

	// Draft step.
	draftStep := autoRepairStep{ID: "draft", Status: autoRepairStatusOK, Detail: "speculative draft model is attached"}
	if plan.HasDraft {
		draftStep.Detail = fmt.Sprintf("draft attached (draft_num_predict=%d)", plan.CurrentDraftPredict)
	} else if len(plan.DraftCompanions) > 0 {
		draftStep = autoRepairStep{ID: "draft", Status: autoRepairStatusAvailable, Detail: fmt.Sprintf("%d draft companion(s) available to download", len(plan.DraftCompanions))}
	} else {
		draftStep = autoRepairStep{ID: "draft", Status: autoRepairStatusUnavailable, Detail: "no draft model attached and none found in the source repo"}
	}

	// Vision/projector step.
	visionStep := autoRepairStep{ID: "vision", Status: autoRepairStatusOK, Detail: "vision projector is attached"}
	if plan.HasProjector {
		if !plan.VisionSupported {
			visionStep = autoRepairStep{ID: "vision", Status: autoRepairStatusOK, Detail: "projector is attached; Ollama may not advertise vision for this model"}
		}
	} else if len(plan.ProjectorCompanions) > 0 {
		visionStep = autoRepairStep{ID: "vision", Status: autoRepairStatusAvailable, Detail: fmt.Sprintf("%d vision projector(s) available to download", len(plan.ProjectorCompanions))}
	} else if plan.VisionSupported {
		visionStep = autoRepairStep{ID: "vision", Status: autoRepairStatusMissing, Detail: "the model advertises vision but has no projector and none was found"}
	} else {
		visionStep = autoRepairStep{ID: "vision", Status: autoRepairStatusUnavailable, Detail: "no vision projector attached and none found in the source repo"}
	}

	// Tuning step.
	tuneStep := autoRepairStep{ID: "tuning", Status: autoRepairStatusUnavailable, Detail: "attach a draft model to benchmark draft_num_predict"}
	if plan.HasDraft {
		tuneStep = autoRepairStep{ID: "tuning", Status: autoRepairStatusOK, Detail: fmt.Sprintf("will benchmark draft_num_predict candidates %v (current %d)", autoRepairTuneCandidates, plan.CurrentDraftPredict)}
	} else if len(plan.DraftCompanions) > 0 {
		tuneStep = autoRepairStep{ID: "tuning", Status: autoRepairStatusAvailable, Detail: "benchmark draft_num_predict after attaching the selected draft"}
	}

	plan.Steps = []autoRepairStep{stopStep, thinkingStep, toolsStep, draftStep, visionStep, tuneStep}
	return plan
}

func autoRepairCapabilityProgressDetail(plan *autoRepairPlan) string {
	word := func(has, need bool) string {
		switch {
		case has:
			return "ok"
		case need:
			return "add"
		default:
			return "not detected"
		}
	}
	return fmt.Sprintf("thinking: %s; tools: %s.", word(plan.HasThinking, plan.NeedsThinking), word(plan.HasTools, plan.NeedsTools))
}

func appendUniqueFold(list []string, value string) []string {
	if hasCapability(list, value) {
		return list
	}
	return append(list, value)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Preview
// ---------------------------------------------------------------------------

func (s *Server) buildAutoRepairPreview(ctx context.Context, model, prompt string) (*autoRepairPreview, *ollama.ShowResponse, *autoRepairPlan, error) {
	return s.buildAutoRepairPreviewWithProgress(ctx, model, prompt, nil)
}

func (s *Server) buildAutoRepairPreviewWithProgress(ctx context.Context, model, prompt string, emit func(event string, payload any)) (*autoRepairPreview, *ollama.ShowResponse, *autoRepairPlan, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, nil, nil, errors.New("missing model name")
	}
	stopPreview, show, err := s.buildStopFixPreviewWithProgress(ctx, model, prompt, emit)
	var probeErr error
	if err != nil {
		recovered, showErr := s.ollama.Show(ctx, model)
		if showErr != nil || recovered == nil || stopFixLocalModel(recovered) != nil {
			return nil, nil, nil, err
		}
		probeErr = err
		show = recovered
		_, currentStops := parseShowParameters(show.Parameters)
		stopPreview = &stopFixPreview{
			Model:         model,
			Prompt:        normalizeStopFixPrompt(prompt),
			Supported:     true,
			Diagnosis:     stopFixDiagnosisTemplate,
			CurrentStops:  append([]string{}, currentStops...),
			ProposedStops: append([]string{}, currentStops...),
			Modelfile:     displayModelfile(show.Modelfile, currentStops),
		}
	}
	if show == nil {
		show = &ollama.ShowResponse{}
	}
	plan := s.autoRepairPlanFromShow(ctx, model, prompt, show, stopPreview, emit)
	if probeErr != nil && !plan.HasDraft {
		return nil, nil, nil, probeErr
	}
	if probeErr != nil {
		plan.ProbeError = probeErr.Error()
		plan.TemplateChanged = false
		plan.NeedsThinking = false
		plan.NeedsTools = false
		plan.MissingCapabilities = nil
		plan.PlannedCapabilities = append([]string(nil), plan.CurrentCapabilities...)
		plan.Warnings = append(plan.Warnings, "The verification probe failed ("+probeErr.Error()+"). The attached draft is the most likely cause of the compute error; remove the draft to recover the model.")
		filtered := []autoRepairStep{{ID: "probe", Status: autoRepairStatusMissing, Detail: probeErr.Error()}}
		for _, step := range plan.Steps {
			if step.ID == "stops" || step.ID == "thinking" || step.ID == "tools" {
				continue
			}
			if step.ID == "tuning" {
				step.Status = autoRepairStatusUnavailable
				step.Detail = "draft tuning is disabled until the verification probe succeeds"
			}
			filtered = append(filtered, step)
		}
		plan.Steps = filtered
	}
	emitStopFixPreviewProgress(emit, "build_plan", "running", "")
	tuneDefault := plan.HasDraft || len(plan.DraftCompanions) > 0
	candidates := append([]int(nil), autoRepairTuneCandidates...)
	if plan.CurrentDraftPredict > 0 && !slices.Contains(candidates, plan.CurrentDraftPredict) {
		candidates = append(candidates, plan.CurrentDraftPredict)
	}
	if probeErr != nil {
		tuneDefault = false
		candidates = nil
	}

	preview := &autoRepairPreview{
		Model:                  model,
		Prompt:                 stopPreview.Prompt,
		Supported:              plan.Supported,
		NeedsFix:               probeErr == nil && ((stopPreview != nil && stopPreview.NeedsFix) || plan.TemplateChanged),
		StopFix:                stopPreview,
		Steps:                  plan.Steps,
		CurrentCapabilities:    plan.CurrentCapabilities,
		PlannedCapabilities:    plan.PlannedCapabilities,
		MissingCapabilities:    plan.MissingCapabilities,
		NeedsThinking:          plan.NeedsThinking,
		NeedsTools:             plan.NeedsTools,
		TemplateChanged:        plan.TemplateChanged,
		TemplatePreset:         plan.TemplatePreset,
		PlannedRenderer:        plan.Renderer,
		PlannedParser:          plan.Parser,
		ProbeError:             plan.ProbeError,
		CanRemoveDraft:         plan.HasDraft,
		RemoveDraftRecommended: probeErr != nil && plan.HasDraft,
		HasDraft:               plan.HasDraft,
		DraftDigest:            plan.DraftDigest,
		CurrentDraftPredict:    plan.CurrentDraftPredict,
		TuneDraft:              tuneDefault,
		TuningCandidates:       candidates,
		DraftCompanions:        plan.DraftCompanions,
		ProjectorCompanions:    plan.ProjectorCompanions,
		HasProjector:           plan.HasProjector,
		HasVision:              plan.HasVision,
		VisionSupported:        plan.VisionSupported,
		SourceRepo:             plan.SourceRepo,
		Notes:                  plan.Notes,
		Warnings:               plan.Warnings,
		PlannedTemplate:        plan.PlannedTemplate,
	}
	if stopPreview != nil {
		preview.Modelfile = stopPreview.Modelfile
		preview.Notes = append(preview.Notes, stopPreview.Notes...)
		preview.Warnings = append(preview.Warnings, stopPreview.Warnings...)
	}
	preview.HasActions = preview.NeedsFix || preview.CanRemoveDraft || len(preview.DraftCompanions) > 0 || len(preview.ProjectorCompanions) > 0
	actions := len(preview.MissingCapabilities)
	if preview.StopFix != nil && preview.StopFix.NeedsFix {
		actions++
	}
	actions += len(preview.DraftCompanions) + len(preview.ProjectorCompanions)
	emitStopFixPreviewProgress(emit, "build_plan", "done", fmt.Sprintf("Repair plan ready (%d step(s), %d optional action(s)).", len(preview.Steps), actions))
	return preview, show, plan, nil
}

// ---------------------------------------------------------------------------
// Apply
// ---------------------------------------------------------------------------

func (s *Server) autoRepairParams(show *ollama.ShowResponse, stops []string, setStops bool, draftNumPredict *int) map[string]any {
	params, originalStops := parseShowParameters(show.Parameters)
	delete(params, "stop")
	switch {
	case setStops:
		params["stop"] = append([]string{}, stops...)
	case len(originalStops) > 0:
		params["stop"] = append([]string{}, originalStops...)
	}
	if draftNumPredict != nil {
		params["draft_num_predict"] = *draftNumPredict
	}
	return params
}

func autoRepairSnapshotTag(model string) string {
	slash := strings.LastIndex(model, "/")
	colon := strings.LastIndex(model, ":")
	if colon > slash {
		return model[:colon] + ":autorepair-src"
	}
	return model + ":autorepair-src"
}

func autoRepairTuneSnapshotTag(model string) string {
	slash := strings.LastIndex(model, "/")
	colon := strings.LastIndex(model, ":")
	if colon > slash {
		return model[:colon] + ":autorepair-tune-src"
	}
	return model + ":autorepair-tune-src"
}

// autoRepairCompanionDigest returns the Hugging Face LFS sha256 for a selected
// companion ref when the preview listed one. It lets apply reuse a blob that is
// already in Ollama instead of downloading the same model again.
func autoRepairCompanionDigest(companions []autoRepairCompanion, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	for _, companion := range companions {
		if strings.TrimSpace(companion.Ref) != ref {
			continue
		}
		digest := strings.ToLower(strings.TrimSpace(companion.Digest))
		if hfSHA256Regex.MatchString(digest) {
			return digest
		}
	}
	return ""
}

func (s *Server) autoRepairExistingBlob(ctx context.Context, companions []autoRepairCompanion, ref string) (string, bool) {
	digest := autoRepairCompanionDigest(companions, ref)
	if digest == "" || s == nil || s.ollama == nil {
		return "", false
	}
	ok, err := s.ollama.HeadBlob(ctx, "sha256:"+digest)
	if err != nil || !ok {
		return "", false
	}
	return digest, true
}

func (s *Server) benchDraftNumPredict(ctx context.Context, model string, draftNum int) (float64, int, error) {
	opts := map[string]any{
		"num_predict":       autoRepairTuneNumPredict,
		"temperature":       0,
		"seed":              1,
		"draft_num_predict": draftNum,
	}
	probeCtx, cancel := context.WithTimeout(ctx, autoRepairTuneTimeout)
	defer cancel()
	resp, err := s.ollama.ChatOnce(probeCtx, ollama.ChatRequest{
		Model:    model,
		Messages: []ollama.ChatMessage{{Role: "user", Content: "Write a short paragraph about how rivers shape landscapes."}},
		Options:  opts,
	})
	if err != nil {
		return 0, 0, err
	}
	if resp.EvalCount <= 0 || resp.EvalDuration <= 0 {
		return 0, resp.EvalCount, errors.New("the model returned no timing data")
	}
	tps := float64(resp.EvalCount) / (float64(resp.EvalDuration) / 1e9)
	return tps, resp.EvalCount, nil
}

// applyAutoRepairChosenDraftNumPredict persists the draft_num_predict value the
// user selected after the tuning benchmark, verifying it and restoring the
// previous value if the model stops answering.
func (s *Server) applyAutoRepairChosenDraftNumPredict(ctx context.Context, model string, value int, prompt string, emit func(string, any)) (*autoRepairResult, error) {
	if value < 0 {
		return nil, errors.New("draft_num_predict must be 0 or greater")
	}
	show, err := s.ollama.Show(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("show model before saving draft setting: %w", err)
	}
	if show == nil {
		return nil, errors.New("model disappeared before saving draft setting")
	}
	knownHex := ""
	if digest := repairExistingDraftDigest(show.Modelfile); strings.HasPrefix(digest, "sha256:") {
		knownHex = strings.TrimPrefix(digest, "sha256:")
	}
	if knownHex == "" {
		if hex, ok := s.autoRepairStoredDraftHex(ctx, model, show); ok {
			knownHex = hex
		}
	}
	emitProgress(emit, "saving_draft", 0, 0, 0)
	if err := s.persistDraftNumPredict(ctx, model, value, "", "", prompt); err != nil {
		return nil, fmt.Errorf("draft_num_predict=%d could not be saved: %w", value, err)
	}
	result := &autoRepairResult{Model: model, Replaced: true, DraftNumPredict: value}
	finalShow, err := s.ollama.Show(ctx, model)
	if err == nil && finalShow != nil {
		result.Capabilities = withoutProjectorCaps(append([]string(nil), finalShow.Capabilities...), len(finalShow.ProjectorInfo) > 0, finalShow.Details.Format)
		if n, ok := autoRepairParseDraftNumPredict(finalShow); ok {
			result.DraftNumPredict = n
		}
		if digest := repairExistingDraftDigest(finalShow.Modelfile); strings.HasPrefix(digest, "sha256:") {
			knownHex = strings.TrimPrefix(digest, "sha256:")
		}
		if knownHex != "" {
			result.DraftAttached = true
			if s.customModels != nil {
				_ = s.customModels.SetDraft(model, knownHex, finalShow.ModifiedAt)
			}
		}
	}
	return result, nil
}

func (s *Server) applyAutoRepair(ctx context.Context, req autoRepairRequest, emit func(event string, payload any)) (*autoRepairResult, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return nil, errors.New("missing model name")
	}
	if req.DraftNumPredict != nil {
		return s.applyAutoRepairChosenDraftNumPredict(ctx, model, *req.DraftNumPredict, req.Prompt, emit)
	}
	preview, show, plan, err := s.buildAutoRepairPreview(ctx, model, req.Prompt)
	if err != nil {
		return nil, err
	}
	if !plan.Supported {
		return nil, errors.New("auto repair needs a local GGUF model that can be rebuilt in place")
	}
	if req.RemoveDraft {
		if !plan.HasDraft {
			return nil, errors.New("no draft model is attached to remove")
		}
		return s.removeAutoRepairDraft(ctx, model, req.Prompt, emit)
	}
	// Replacing an attached draft: remove the old draft first (from the base
	// GGUF, preserving projector/template/params), then continue with the
	// normal attach+tune flow for the newly selected draft.
	replaceDraft := false
	if requestedDraft := strings.TrimSpace(req.Draft); requestedDraft != "" && plan.HasDraft {
		digest := autoRepairCompanionDigest(plan.DraftCompanions, requestedDraft)
		sameDraft := digest != "" && strings.EqualFold("sha256:"+digest, plan.DraftDigest)
		if sameDraft {
			req.Draft = ""
		} else {
			replaceDraft = true
			if _, removeErr := s.removeAutoRepairDraft(ctx, model, req.Prompt, emit); removeErr != nil {
				return nil, fmt.Errorf("remove the currently attached draft before attaching the selected draft: %w", removeErr)
			}
			preview, show, plan, err = s.buildAutoRepairPreview(ctx, model, req.Prompt)
			if err != nil {
				return nil, err
			}
			if !plan.Supported {
				return nil, errors.New("auto repair needs a local GGUF model that can be rebuilt in place")
			}
		}
	}
	if preview.ProbeError != "" {
		return nil, errors.New("auto repair could not verify this model: " + preview.ProbeError + "; if a draft is attached, enable Remove draft to rebuild the model without it")
	}
	wantsDraft := strings.TrimSpace(req.Draft) != ""
	wantsProjector := !plan.HasProjector && strings.TrimSpace(req.Projector) != ""
	if !preview.HasActions && !plan.HasDraft && !wantsDraft && !wantsProjector && !replaceDraft {
		return nil, errors.New("auto repair found nothing to change")
	}

	_, originalStops := parseShowParameters(show.Parameters)
	stops := append([]string(nil), originalStops...)
	setStops := false
	if req.Stops != nil {
		stops = make([]string, 0, len(*req.Stops))
		for _, stop := range *req.Stops {
			if stop = strings.TrimSpace(stop); stop != "" {
				stops = append(stops, stop)
			}
		}
		setStops = !sameStops(stops, originalStops)
	} else if preview.StopFix != nil && preview.StopFix.NeedsFix {
		stops = append([]string(nil), preview.StopFix.ProposedStops...)
		setStops = true
	}
	templateChanged := plan.TemplateChanged
	attachDraft := strings.TrimSpace(req.Draft) != ""
	attachProjector := !plan.HasProjector && strings.TrimSpace(req.Projector) != ""
	tuneEnabled := req.TuneDraft == nil || *req.TuneDraft
	willHaveDraft := plan.HasDraft || attachDraft
	doTune := tuneEnabled && willHaveDraft
	// Core repairs (stops/template/projector) are staged before attaching a
	// draft. If the draft later fails to verify, the repaired core model is
	// kept instead of throwing away every fix with the draft.
	coreRebuild := setStops || templateChanged || attachProjector

	if !coreRebuild && !attachDraft && !doTune {
		return nil, errors.New("auto repair found nothing to change")
	}

	var projectorHex string
	if attachProjector {
		projectorRef := strings.TrimSpace(req.Projector)
		var reused bool
		projectorHex, reused = s.autoRepairExistingBlob(ctx, plan.ProjectorCompanions, projectorRef)
		if reused {
			emitProgress(emit, "reusing_projector", 1, 1, 100)
		} else {
			emitProgress(emit, "downloading_projector", 0, 0, 0)
			projectorHex, err = s.downloadProjector(ctx, projectorRef, func(done, total int64) {
				emitProgress(emit, "downloading_projector", done, total, percentOf(done, total))
			})
			if err != nil {
				return nil, fmt.Errorf("download vision projector: %w", err)
			}
		}
	}

	backup, err := s.writeStopFixBackup(model, show.Modelfile)
	if err != nil {
		return nil, err
	}

	snapshot := ""
	if coreRebuild {
		snapshot = autoRepairSnapshotTag(model)
		_ = s.ollama.Delete(ctx, snapshot)
		if err := s.ollama.Copy(ctx, model, snapshot); err != nil {
			return nil, fmt.Errorf("snapshot %s before rebuilding: %w", model, err)
		}
		defer func() {
			_ = s.ollama.Delete(context.WithoutCancel(ctx), snapshot)
		}()
	}

	warnings := append([]string(nil), preview.Warnings...)
	if coreRebuild {
		createReq, err := s.buildAutoRepairCreateRequest(model, snapshot, show, plan, stops, setStops, attachProjector, projectorHex)
		if err != nil {
			return nil, err
		}
		if attachProjector && createReq.Template == "{{ .Prompt }}" && strings.Contains(autoRepairTemplateText(show), "{%") {
			warnings = append(warnings, "The original Jinja template could not be re-parsed for the projector rebuild; a minimal prompt template was used.")
		}
		emitProgress(emit, "creating_model", 0, 0, 0)
		_ = s.ollama.Unload(ctx, model)
		if err := s.ollama.Create(ctx, createReq); err != nil {
			return nil, fmt.Errorf("rebuild %s: %w (previous Modelfile saved to %s)", model, err, backup)
		}
		for i := 0; i < 10; i++ {
			if refreshed, err := s.ollama.Show(ctx, model); err == nil && refreshed != nil {
				_, gotStops := parseShowParameters(refreshed.Parameters)
				if !setStops || sameStops(gotStops, stops) {
					break
				}
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
	}

	// Verification probe after the core rebuild (or a healthy existing model).
	rebuiltShow, _ := s.ollama.Show(ctx, model)
	emitProgress(emit, "verifying_model", 0, 0, 0)
	verify, verifyErr := s.probeStops(ctx, model, normalizeStopFixPrompt(req.Prompt), nil, false)
	if verifyErr != nil || verify.Empty {
		if snapshot != "" {
			restoreErr := s.restoreAutoRepair(ctx, model, snapshot)
			reason := autoRepairVerificationFailureReason(verify, verifyErr, plan, rebuiltShow, setStops, stops, attachProjector, attachDraft)
			if restoreErr != nil {
				return nil, fmt.Errorf("auto repair verification failed: %s; restoring the previous model also failed: %v (previous Modelfile saved to %s)", reason, restoreErr, backup)
			}
			return nil, fmt.Errorf("auto repair verification failed: %s; the previous model was restored (Modelfile copy saved to %s)", reason, backup)
		}
		return nil, fmt.Errorf("auto repair verification failed: %s", autoRepairVerificationFailureReason(verify, verifyErr, plan, rebuiltShow, setStops, stops, attachProjector, attachDraft))
	}

	// Attach the draft as a second, independent step so a bad or incompatible
	// draft cannot revert the repaired core model.
	draftAttached := false
	var draftBaseSnapshot string
	activeDraftHex := ""
	if plan.HasDraft && strings.HasPrefix(plan.DraftDigest, "sha256:") {
		activeDraftHex = strings.TrimPrefix(plan.DraftDigest, "sha256:")
	}
	if attachDraft {
		draftRef := strings.TrimSpace(req.Draft)
		draftHex, reused := s.autoRepairExistingBlob(ctx, plan.DraftCompanions, draftRef)
		var dlErr error
		if reused {
			emitProgress(emit, "reusing_draft", 1, 1, 100)
		} else {
			emitProgress(emit, "downloading_draft", 0, 0, 0)
			draftHex, dlErr = s.downloadDraft(ctx, draftRef, func(done, total int64) {
				emitProgress(emit, "downloading_draft", done, total, percentOf(done, total))
			})
		}
		if dlErr != nil {
			doTune = false
			if !coreRebuild {
				return nil, fmt.Errorf("download draft model: %w", dlErr)
			}
			warnings = append(warnings, "Draft model could not be downloaded, so it was not attached and tuning was skipped; the core repair was kept: "+dlErr.Error())
		} else {
			draftBase := autoRepairDraftSnapshotTag(model)
			_ = s.ollama.Delete(ctx, draftBase)
			if copyErr := s.ollama.Copy(ctx, model, draftBase); copyErr != nil {
				doTune = false
				if coreRebuild {
					warnings = append(warnings, "Could not snapshot the repaired model before attaching the draft; tuning was skipped: "+copyErr.Error())
				} else {
					return nil, fmt.Errorf("snapshot repaired model before attaching draft: %w", copyErr)
				}
			} else {
				defer func() {
					_ = s.ollama.Delete(context.WithoutCancel(ctx), draftBase)
				}()
				emitProgress(emit, "creating_model", 0, 0, 0)
				_ = s.ollama.Unload(ctx, model)
				attachErr := s.ollama.Create(ctx, ollama.CreateRequest{
					Model:      model,
					From:       draftBase,
					DraftFiles: map[string]string{"draft.gguf": "sha256:" + draftHex},
					Stream:     false,
				})
				var draftVerify stopFixProbeResult
				var draftVerifyErr error
				emitProgress(emit, "verifying_draft", 0, 0, 0)
				if attachErr == nil {
					draftVerify, draftVerifyErr = s.probeStops(ctx, model, normalizeStopFixPrompt(req.Prompt), nil, false)
				}
				if attachErr != nil || draftVerifyErr != nil || draftVerify.Empty {
					failure := "draft attach failed"
					if attachErr != nil {
						failure = fmt.Sprintf("draft attach failed: %v", attachErr)
					} else if draftVerifyErr != nil {
						failure = fmt.Sprintf("verification probe with draft failed: %v", draftVerifyErr)
					} else {
						failure = "verification probe with draft failed: " + autoRepairProbeDiagnostic(draftVerify)
					}
					restoreErr := s.restoreAutoRepair(ctx, model, draftBase)
					if restoreErr != nil {
						return nil, fmt.Errorf("%s; restoring the repaired model without the draft also failed: %v", failure, restoreErr)
					}
					doTune = false
					if !coreRebuild {
						return nil, fmt.Errorf("%s; the previous model was restored (Modelfile copy saved to %s)", failure, backup)
					}
					warnings = append(warnings, failure+"; the repaired model was restored without the draft and draft tuning was skipped.")
				} else {
					draftAttached = true
					draftBaseSnapshot = draftBase
					activeDraftHex = draftHex
					verify = draftVerify
				}
			}
		}
	}

	result := &autoRepairResult{
		Model:             model,
		Replaced:          coreRebuild || draftAttached,
		BackupPath:        backup,
		Stops:             append([]string(nil), stops...),
		StopFixed:         setStops,
		TemplateChanged:   templateChanged,
		DraftAttached:     draftAttached,
		ProjectorAttached: attachProjector,
		Verify:            verify,
		Warnings:          warnings,
	}

	// Benchmark draft_num_predict and persist the winner.
	if doTune {
		candidates := append([]int(nil), autoRepairTuneCandidates...)
		if plan.CurrentDraftPredict > 0 && !slices.Contains(candidates, plan.CurrentDraftPredict) && plan.CurrentDraftPredict != 4 {
			candidates = append(candidates, plan.CurrentDraftPredict)
		}
		bestVal := -1
		bestTPS := 0.0
		tuneResults := make([]autoRepairDraftTune, 0, len(candidates))
		for index, candidate := range candidates {
			if emit != nil {
				emit("draft_tuning", map[string]any{
					"status":            "running",
					"draft_num_predict": candidate,
					"index":             index,
					"total":             len(candidates),
				})
			}
			tps, evalCount, tuneErr := s.benchDraftNumPredict(ctx, model, candidate)
			entry := autoRepairDraftTune{DraftNumPredict: candidate, TokensPerSecond: tps, EvalCount: evalCount}
			if tuneErr != nil {
				entry.Error = tuneErr.Error()
			} else if bestVal < 0 || tps > bestTPS {
				bestVal = candidate
				bestTPS = tps
			}
			tuneResults = append(tuneResults, entry)
			if emit != nil {
				payload := map[string]any{
					"status":            "done",
					"draft_num_predict": candidate,
					"index":             index,
					"total":             len(candidates),
					"tokens_per_second": tps,
					"eval_count":        evalCount,
				}
				if tuneErr != nil {
					payload["error"] = tuneErr.Error()
				}
				if bestVal >= 0 {
					payload["best"] = bestVal
					payload["best_tokens_per_second"] = bestTPS
				}
				emit("draft_tuning", payload)
			}
		}
		result.DraftTuning = tuneResults
		type rankedTune struct {
			index int
			value int
			tps   float64
		}
		ranked := make([]rankedTune, 0, len(tuneResults))
		for i, entry := range tuneResults {
			if entry.Error == "" {
				ranked = append(ranked, rankedTune{index: i, value: entry.DraftNumPredict, tps: entry.TokensPerSecond})
			}
		}
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].tps > ranked[j].tps })
		if req.ChooseDraft && len(ranked) > 0 {
			// Leave the final choice to the user: recommend the fastest
			// benchmarked value without persisting it yet.
			result.AwaitingDraftChoice = true
			result.DraftNumPredict = ranked[0].value
			result.DraftTuning = tuneResults
		} else {
			persistedValue := -1
			for _, cand := range ranked {
				if err := s.persistDraftNumPredict(ctx, model, cand.value, draftBaseSnapshot, activeDraftHex, req.Prompt); err != nil {
					failure := "verification failed: " + err.Error()
					tuneResults[cand.index].Error = failure
					result.DraftTuning = tuneResults
					warnings = append(warnings, fmt.Sprintf("draft_num_predict=%d was rejected after benchmarking: %v", cand.value, err))
					if emit != nil {
						emit("draft_tuning", map[string]any{
							"status":            "done",
							"draft_num_predict": cand.value,
							"index":             cand.index,
							"total":             len(candidates),
							"tokens_per_second": cand.tps,
							"eval_count":        tuneResults[cand.index].EvalCount,
							"error":             failure,
						})
					}
					continue
				}
				persistedValue = cand.value
				if emit != nil {
					emit("draft_tuning", map[string]any{
						"status":                 "done",
						"draft_num_predict":      cand.value,
						"index":                  cand.index,
						"total":                  len(candidates),
						"tokens_per_second":      cand.tps,
						"eval_count":             tuneResults[cand.index].EvalCount,
						"best":                   cand.value,
						"best_tokens_per_second": cand.tps,
					})
				}
				break
			}
			if persistedValue >= 0 {
				result.DraftNumPredict = persistedValue
			} else if len(ranked) == 0 {
				warnings = append(warnings, "Draft tuning returned no valid timing; the current draft_num_predict was kept.")
			} else {
				warnings = append(warnings, "Draft tuning found no draft_num_predict value that passed verification; the current setting was kept.")
			}
		}
		result.Warnings = warnings
	}

	finalShow, err := s.ollama.Show(ctx, model)
	if err == nil && finalShow != nil {
		finalCaps := withoutProjectorCaps(append([]string(nil), finalShow.Capabilities...), len(finalShow.ProjectorInfo) > 0, finalShow.Details.Format)
		result.Capabilities = finalCaps
		result.AddedCapabilities = diffCapabilities(finalCaps, plan.CurrentCapabilities)
		for _, want := range plan.MissingCapabilities {
			if !hasCapability(finalCaps, want) {
				warnings = append(warnings, fmt.Sprintf("Ollama did not report the %s capability after the rebuild. Check the model metadata or pick a different template.", want))
			}
		}
		if n, ok := autoRepairParseDraftNumPredict(finalShow); ok && !result.AwaitingDraftChoice {
			result.DraftNumPredict = n
		}
		if result.DraftNumPredict == 0 && !plan.HasDraft && !attachDraft {
			result.DraftNumPredict = 0
		}
		if draftAttached || plan.HasDraft {
			knownDraftHex := activeDraftHex
			if knownDraftHex == "" {
				if draftDigest := repairExistingDraftDigest(finalShow.Modelfile); strings.HasPrefix(draftDigest, "sha256:") {
					knownDraftHex = strings.TrimPrefix(draftDigest, "sha256:")
				}
			}
			if knownDraftHex == "" {
				if hex, ok := s.autoRepairStoredDraftHex(ctx, model, finalShow); ok {
					knownDraftHex = hex
				}
			}
			if knownDraftHex != "" && s.customModels != nil {
				_ = s.customModels.SetDraft(model, knownDraftHex, finalShow.ModifiedAt)
			}
		}
	}
	result.Warnings = warnings
	updatedStop := preview.StopFix
	if updatedStop != nil {
		_ = updatedStop
	}
	result.Steps = plan.Steps
	return result, nil
}

func autoRepairProbeDiagnostic(verify stopFixProbeResult) string {
	var parts []string
	switch {
	case strings.TrimSpace(verify.Content) == "" && verify.Reasoning:
		parts = append(parts, "the model returned only reasoning and no visible reply")
	case strings.TrimSpace(verify.Content) == "":
		parts = append(parts, "the model returned an empty reply")
	default:
		parts = append(parts, "the reply was not usable")
	}
	if verify.DoneReason != "" {
		parts = append(parts, "done_reason="+verify.DoneReason)
	}
	if verify.EvalCount > 0 {
		parts = append(parts, fmt.Sprintf("eval_count=%d", verify.EvalCount))
	}
	if verify.ReasoningPreview != "" {
		parts = append(parts, fmt.Sprintf("reasoning excerpt=%q", truncateRunes(verify.ReasoningPreview, 240)))
	}
	return strings.Join(parts, ", ")
}

func autoRepairVerificationFailureReason(verify stopFixProbeResult, verifyErr error, plan *autoRepairPlan, rebuiltShow *ollama.ShowResponse, setStops bool, stops []string, attachProjector, attachDraft bool) string {
	var parts []string
	if verifyErr != nil {
		parts = append(parts, fmt.Sprintf("verification probe error: %v", verifyErr))
	} else {
		parts = append(parts, autoRepairProbeDiagnostic(verify))
	}
	var changes []string
	if setStops {
		if len(stops) == 0 {
			changes = append(changes, "stop tokens cleared")
		} else {
			changes = append(changes, fmt.Sprintf("stop tokens set to %v", stops))
		}
	}
	if plan != nil && plan.TemplateChanged {
		detail := fmt.Sprintf("template regenerated (preset=%s", plan.TemplatePreset)
		if plan.Renderer != "" {
			detail += ", renderer=" + plan.Renderer
		}
		if plan.Parser != "" {
			detail += ", parser=" + plan.Parser
		}
		changes = append(changes, detail+")")
	}
	if attachProjector {
		changes = append(changes, "vision projector attached")
	}
	if len(changes) > 0 {
		parts = append(parts, "changes applied: "+strings.Join(changes, "; "))
	}
	if rebuiltShow != nil {
		caps := withoutProjectorCaps(append([]string(nil), rebuiltShow.Capabilities...), len(rebuiltShow.ProjectorInfo) > 0, rebuiltShow.Details.Format)
		meta := "rebuilt model metadata: capabilities=[" + strings.Join(caps, ", ") + "]"
		if rebuiltShow.Renderer != "" {
			meta += ", renderer=" + rebuiltShow.Renderer
		}
		if rebuiltShow.Parser != "" {
			meta += ", parser=" + rebuiltShow.Parser
		}
		if strings.TrimSpace(rebuiltShow.Template) != "" {
			meta += fmt.Sprintf(", template_length=%d", len([]rune(rebuiltShow.Template)))
		}
		parts = append(parts, meta)
	}
	if attachDraft {
		parts = append(parts, "the draft was not attached yet and draft tuning did not run")
	}
	return strings.Join(parts, "; ")
}

func diffCapabilities(after, before []string) []string {
	var out []string
	for _, c := range after {
		if !hasCapability(before, c) {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) restoreAutoRepair(ctx context.Context, model, snapshot string) error {
	_ = s.ollama.Unload(ctx, model)
	return s.ollama.Create(ctx, ollama.CreateRequest{
		Model:  model,
		From:   snapshot,
		Stream: false,
	})
}

func autoRepairDigestFromText(text string) string {
	lower := strings.ToLower(text)
	for _, marker := range []string{"sha256:", "sha256-"} {
		start := 0
		for {
			idx := strings.Index(lower[start:], marker)
			if idx < 0 {
				break
			}
			pos := start + idx + len(marker)
			start = pos
			if len(text)-pos >= 64 {
				candidate := text[pos : pos+64]
				if hfSHA256Regex.MatchString(candidate) {
					return strings.ToLower(candidate)
				}
			}
		}
	}
	return ""
}

func autoRepairJSONDigest(v any) string {
	switch x := v.(type) {
	case string:
		return autoRepairDigestFromText(x)
	case []any:
		for _, item := range x {
			if d := autoRepairJSONDigest(item); d != "" {
				return d
			}
		}
	case map[string]any:
		for _, item := range x {
			if d := autoRepairJSONDigest(item); d != "" {
				return d
			}
		}
	}
	return ""
}

func autoRepairProjectorDigest(show *ollama.ShowResponse) string {
	if show == nil {
		return ""
	}
	for _, raw := range show.ProjectorInfo {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			if d := autoRepairJSONDigest(v); d != "" {
				return d
			}
		}
		if d := autoRepairDigestFromText(string(raw)); d != "" {
			return d
		}
	}
	for _, line := range strings.Split(show.Modelfile, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) > 0 && (strings.EqualFold(fields[0], "PROJECTOR") || strings.EqualFold(fields[0], "MMPROJ")) {
			if d := autoRepairDigestFromText(line); d != "" {
				return d
			}
		}
	}
	for _, projector := range parseAutoRepairModelfileBlobs(show.Modelfile).Projectors {
		if d := autoRepairDigestFromText(projector); d != "" {
			return d
		}
	}
	return ""
}

type autoRepairModelfileBlobs struct {
	Main       string
	Projectors []string
	Adapters   []string
	Draft      string
}

// parseAutoRepairModelfileBlobs separates the base model blob from projector
// and adapter blobs. Ollama emits projector layers as additional FROM lines in
// /api/show (model, adapters, draft, then projectors), so a model with vision
// legitimately has more than one FROM blob.
func parseAutoRepairModelfileBlobs(modelfile string) autoRepairModelfileBlobs {
	var out autoRepairModelfileBlobs
	for _, line := range strings.Split(modelfile, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) != 2 {
			continue
		}
		directive := strings.ToUpper(strings.TrimSpace(parts[0]))
		val := strings.TrimSpace(strings.Trim(parts[1], `"`))
		if !strings.Contains(val, "sha256-") && !strings.Contains(val, "sha256:") {
			continue
		}
		switch directive {
		case "FROM":
			if out.Main == "" {
				out.Main = val
			} else {
				out.Projectors = append(out.Projectors, val)
			}
		case "ADAPTER":
			out.Adapters = append(out.Adapters, val)
		case "DRAFT":
			out.Draft = val
		}
	}
	return out
}

func (s *Server) removeAutoRepairDraft(ctx context.Context, model, prompt string, emit func(string, any)) (*autoRepairResult, error) {
	show, err := s.ollama.Show(ctx, model)
	if err != nil {
		return nil, err
	}
	if show == nil {
		return nil, errors.New("model disappeared before removing the draft")
	}
	parsed := parseAutoRepairModelfileBlobs(show.Modelfile)
	if parsed.Main == "" {
		return nil, errors.New("cannot remove the draft: the model has no local GGUF blob to rebuild from")
	}
	if len(parsed.Adapters) > 0 {
		return nil, errors.New("cannot remove the draft safely: the model uses adapter GGUF blobs")
	}
	mainDigest := blobDigest(parsed.Main)
	if mainDigest == "" {
		return nil, errors.New("cannot remove the draft: the model blob digest was not recognized")
	}
	files := map[string]string{"model.gguf": mainDigest}
	projHex := autoRepairProjectorDigest(show)
	if len(parsed.Projectors) > 1 {
		return nil, errors.New("cannot remove the draft safely: the model uses multiple vision projector blobs")
	}
	if len(show.ProjectorInfo) > 0 && projHex == "" {
		return nil, errors.New("cannot remove the draft safely: the attached vision projector could not be identified")
	}
	if projHex != "" {
		files["mmproj.gguf"] = "sha256:" + projHex
	}
	backup, err := s.writeStopFixBackup(model, show.Modelfile)
	if err != nil {
		return nil, err
	}
	snapshot := autoRepairSnapshotTag(model)
	_ = s.ollama.Delete(ctx, snapshot)
	if err := s.ollama.Copy(ctx, model, snapshot); err != nil {
		return nil, fmt.Errorf("remove draft: snapshot failed: %w", err)
	}
	defer func() { _ = s.ollama.Delete(context.WithoutCancel(ctx), snapshot) }()
	_, stops := parseShowParameters(show.Parameters)
	params := s.autoRepairParams(show, stops, false, nil)
	for key := range params {
		if strings.HasPrefix(strings.ToLower(key), "draft_") {
			delete(params, key)
		}
	}
	template := strings.TrimSpace(show.Template)
	if template == "" {
		if tpl, tplErr := extractTripleQuotedDirective(show.Modelfile, "TEMPLATE"); tplErr == nil {
			template = strings.TrimSpace(tpl)
		}
	}
	if template == "" {
		template = strings.TrimSpace(extractLineDirective(show.Modelfile, "TEMPLATE"))
	}
	templateField := ""
	warnings := []string{}
	if template != "" {
		templateField = sanitizeOllamaTemplate(template)
		if templateField != template {
			warnings = append(warnings, "The model template used unsupported Jinja syntax and was rewritten for the rebuilt model.")
		}
	}
	system := strings.TrimSpace(show.System)
	if system == "" {
		system = strings.TrimSpace(extractModelfileSystem(show.Modelfile))
	}
	if system != "" {
		system = sanitizeOllamaTemplate(system)
	}
	req := ollama.CreateRequest{
		Model:      model,
		Files:      files,
		Parameters: params,
		Template:   templateField,
		System:     system,
		Renderer:   show.Renderer,
		Parser:     show.Parser,
		Stream:     false,
	}
	emitProgress(emit, "removing_draft", 0, 0, 0)
	_ = s.ollama.Unload(ctx, model)
	if err := s.ollama.Create(ctx, req); err != nil {
		if restoreErr := s.restoreAutoRepair(ctx, model, snapshot); restoreErr != nil {
			return nil, fmt.Errorf("remove draft: %w; restore also failed: %v (Modelfile copy saved to %s)", err, restoreErr, backup)
		}
		return nil, fmt.Errorf("remove draft: %w; the previous model was restored (Modelfile copy saved to %s)", err, backup)
	}
	emitProgress(emit, "verifying_model", 0, 0, 0)
	verify, verifyErr := s.probeStops(ctx, model, normalizeStopFixPrompt(prompt), nil, false)
	if verifyErr != nil || verify.Empty {
		reason := "the model did not return a visible reply"
		if verifyErr != nil {
			reason = verifyErr.Error()
		} else if verify.Reasoning {
			reason = "the model returned only reasoning and no visible reply"
		} else if verify.Empty {
			reason = "the model returned an empty reply"
		}
		if restoreErr := s.restoreAutoRepair(ctx, model, snapshot); restoreErr != nil {
			return nil, fmt.Errorf("draft removal verification failed: %s; restore also failed: %v (Modelfile copy saved to %s)", reason, restoreErr, backup)
		}
		return nil, fmt.Errorf("draft removal verification failed: %s; the previous model was restored (Modelfile copy saved to %s)", reason, backup)
	}
	if s.customModels != nil {
		_ = s.customModels.ClearDraft(model)
	}
	var caps []string
	if finalShow, showErr := s.ollama.Show(ctx, model); showErr == nil && finalShow != nil {
		caps = withoutProjectorCaps(append([]string(nil), finalShow.Capabilities...), len(finalShow.ProjectorInfo) > 0, finalShow.Details.Format)
	}
	return &autoRepairResult{
		Model:         model,
		Replaced:      true,
		BackupPath:    backup,
		DraftRemoved:  true,
		DraftAttached: false,
		Capabilities:  caps,
		Verify:        verify,
		Warnings:      warnings,
		Steps:         []autoRepairStep{{ID: "probe", Status: autoRepairStatusOK, Detail: "draft removed and the model answered"}},
	}, nil
}

func (s *Server) persistDraftNumPredict(ctx context.Context, model string, value int, draftBase, draftHex, prompt string) error {
	show, err := s.ollama.Show(ctx, model)
	if err != nil {
		return err
	}
	if show == nil {
		return errors.New("model disappeared before persisting draft setting")
	}
	tuneSnapshot := autoRepairTuneSnapshotTag(model)
	_ = s.ollama.Delete(ctx, tuneSnapshot)
	if err := s.ollama.Copy(ctx, model, tuneSnapshot); err != nil {
		return err
	}
	defer func() {
		_ = s.ollama.Delete(context.WithoutCancel(ctx), tuneSnapshot)
	}()
	_, stops := parseShowParameters(show.Parameters)
	params := s.autoRepairParams(show, stops, false, &value)
	req := ollama.CreateRequest{
		Model:      model,
		From:       tuneSnapshot,
		Parameters: params,
		Stream:     false,
	}
	// When auto repair just attached the draft, rebuild explicitly from the
	// pre-draft snapshot + DraftFiles so the tuning parameter cannot drop the
	// draft layer on Ollama builds that lose it during a From-snapshot rebuild.
	if draftBase != "" && draftHex != "" {
		req.From = draftBase
		req.DraftFiles = map[string]string{"draft.gguf": "sha256:" + draftHex}
	}
	_ = s.ollama.Unload(ctx, model)
	if err := s.ollama.Create(ctx, req); err != nil {
		if restoreErr := s.restoreAutoRepair(ctx, model, tuneSnapshot); restoreErr != nil {
			return fmt.Errorf("persist draft_num_predict: %w; restore also failed: %v", err, restoreErr)
		}
		return fmt.Errorf("persist draft_num_predict: %w", err)
	}
	if err := s.verifyDraftNumPredict(ctx, model, prompt, value); err != nil {
		if restoreErr := s.restoreAutoRepair(ctx, model, tuneSnapshot); restoreErr != nil {
			return fmt.Errorf("verify draft_num_predict=%d: %w; restore also failed: %v", value, err, restoreErr)
		}
		return fmt.Errorf("verify draft_num_predict=%d: %w", value, err)
	}
	return nil
}

func (s *Server) verifyDraftNumPredict(ctx context.Context, model, prompt string, value int) error {
	if _, _, err := s.benchDraftNumPredict(ctx, model, value); err != nil {
		return fmt.Errorf("benchmark verification: %w", err)
	}
	probe, err := s.probeStops(ctx, model, normalizeStopFixPrompt(prompt), nil, false)
	if err != nil {
		return fmt.Errorf("reply verification: %w", err)
	}
	if probe.Empty {
		return fmt.Errorf("reply verification: %s", autoRepairProbeDiagnostic(probe))
	}
	return nil
}

func autoRepairDraftSnapshotTag(model string) string {
	slash := strings.LastIndex(model, "/")
	colon := strings.LastIndex(model, ":")
	if colon > slash {
		return model[:colon] + ":autorepair-draft-src"
	}
	return model + ":autorepair-draft-src"
}

func (s *Server) buildAutoRepairCreateRequest(model, snapshot string, show *ollama.ShowResponse, plan *autoRepairPlan, stops []string, setStops, attachProjector bool, projectorHex string) (ollama.CreateRequest, error) {
	blobs := extractBlobs(show.Modelfile)
	if len(blobs) == 0 {
		return ollama.CreateRequest{}, errors.New("model has no GGUF blob to rebuild from")
	}
	existingDraft := repairExistingDraftDigest(show.Modelfile)
	if existingDraft == "" && plan != nil && strings.HasPrefix(plan.DraftDigest, "sha256:") {
		existingDraft = plan.DraftDigest
	}
	if attachProjector && plan != nil && plan.HasDraft && existingDraft == "" {
		return ollama.CreateRequest{}, errors.New("cannot attach a vision projector: the draft digest is unknown, so rebuilding from files would drop the draft")
	}

	createReq := ollama.CreateRequest{
		Model:  model,
		Stream: false,
	}
	if attachProjector {
		if len(blobs) != 1 {
			return ollama.CreateRequest{}, errors.New("cannot attach a vision projector: the model has multiple GGUF blobs, so rebuilding from files would drop one")
		}
		mainDigest := blobDigest(blobs[0])
		if mainDigest == "" {
			return ollama.CreateRequest{}, errors.New("cannot attach a vision projector: the model blob digest is not recognizable")
		}
		createReq.From = ""
		createReq.Files = map[string]string{
			"model.gguf":  mainDigest,
			"mmproj.gguf": "sha256:" + projectorHex,
		}
		if existingDraft != "" {
			createReq.DraftFiles = map[string]string{"draft.gguf": existingDraft}
		}
		template := plan.PlannedTemplate
		if !plan.TemplateChanged {
			template = firstNonEmpty(show.Template, extractTripleQuotedDirectiveOrEmpty(show.Modelfile, "TEMPLATE"), extractLineDirective(show.Modelfile, "TEMPLATE"))
			template = sanitizeOllamaTemplate(template)
		}
		system := strings.TrimSpace(firstNonEmpty(show.System, extractModelfileSystem(show.Modelfile)))
		if system != "" {
			system = sanitizeOllamaTemplate(system)
		}
		createReq.System = system
		createReq.Template = template
		createReq.Renderer = plan.Renderer
		createReq.Parser = plan.Parser
		params := s.autoRepairParams(show, stops, true, nil)
		createReq.Parameters = params
		return createReq, nil
	}

	createReq.From = snapshot
	// autoRepairParams keeps the inherited stop list unless the repair
	// explicitly changes it.
	createReq.Parameters = s.autoRepairParams(show, stops, setStops, nil)
	if plan.TemplateChanged {
		createReq.Template = plan.PlannedTemplate
		if plan.Renderer != "" {
			createReq.Renderer = plan.Renderer
		}
		if plan.Parser != "" {
			createReq.Parser = plan.Parser
		}
	}
	return createReq, nil
}

func extractTripleQuotedDirectiveOrEmpty(modelfile, directive string) string {
	v, _ := extractTripleQuotedDirective(modelfile, directive)
	return v
}

func emitProgress(emit func(event string, payload any), stage string, completed, total int64, percent float64) {
	if emit == nil {
		return
	}
	emit("progress", map[string]any{
		"stage":     stage,
		"completed": completed,
		"total":     total,
		"percent":   percent,
	})
}

func percentOf(done, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return float64(done) / float64(total) * 100
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

func (s *Server) handleAutoRepairPreview(w http.ResponseWriter, r *http.Request) {
	var body autoRepairRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid body: %w", err))
		return
	}
	isStream := strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	var flusher http.Flusher
	var emit func(event string, payload any)
	if isStream {
		if f, ok := w.(http.Flusher); ok {
			flusher = f
		} else {
			isStream = false
		}
	}
	if isStream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		emit = func(event string, payload any) {
			buf, _ := json.Marshal(payload)
			if event != "" {
				fmt.Fprintf(w, "event: %s\n", event)
			}
			fmt.Fprintf(w, "data: %s\n\n", buf)
			flusher.Flush()
		}
	}
	preview, _, _, err := s.buildAutoRepairPreviewWithProgress(r.Context(), body.Model, body.Prompt, emit)
	if err != nil {
		if isStream {
			emit("error", map[string]any{"error": err.Error()})
			return
		}
		writeStopFixError(w, err)
		return
	}
	if isStream {
		emit("done", preview)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleAutoRepairApply(w http.ResponseWriter, r *http.Request) {
	var body autoRepairRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid body: %w", err))
		return
	}
	if !body.Confirm {
		writeError(w, http.StatusBadRequest, errors.New("confirmation is required before rebuilding the model"))
		return
	}
	isStream := strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	var flusher http.Flusher
	if isStream {
		if f, ok := w.(http.Flusher); ok {
			flusher = f
		} else {
			isStream = false
		}
	}
	var emit func(event string, payload any)
	if isStream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		emit = func(event string, payload any) {
			buf, _ := json.Marshal(payload)
			if event != "" {
				fmt.Fprintf(w, "event: %s\n", event)
			}
			fmt.Fprintf(w, "data: %s\n\n", buf)
			flusher.Flush()
		}
	}
	result, err := s.applyAutoRepair(r.Context(), body, emit)
	if err != nil {
		if isStream {
			emit("error", map[string]any{"error": err.Error()})
			return
		}
		writeStopFixError(w, err)
		return
	}
	if isStream {
		emit("done", result)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
