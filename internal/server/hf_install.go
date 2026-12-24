package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gense/ollama-manager/internal/jobs"
)

type hfInstallBody struct {
	Name      string `json:"name"`
	Filename  string `json:"filename"`
	Draft     string `json:"draft"`
	Projector string `json:"projector"`
}

func findHFRecoveryOption(options []hfRecoveryOption, filename string) *hfRecoveryOption {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return nil
	}
	for i := range options {
		if options[i].Filename == filename {
			return &options[i]
		}
		for _, f := range options[i].Files {
			if f.Filename == filename {
				return &options[i]
			}
		}
	}
	return nil
}

func hfRecoveryFileMatches(list []hfRecoveryFileInfo, filename string) *hfRecoveryFileInfo {
	for i := range list {
		if list[i].Filename == filename {
			f := list[i]
			return &f
		}
	}
	return nil
}

// handleHFInstall enqueues a complete HuggingFace install: the selected model
// quant plus, when present in the repo, the compatible vision projector and
// speculative-decoding draft layer.
func (s *Server) handleHFInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body hfInstallBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid body: %w", err))
		return
	}
	name := jobs.NormalizePullName(strings.TrimSpace(body.Name))
	if name == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing model name"))
		return
	}
	repo, tag, ok := parseHFJobName(name)
	if !ok {
		writeError(w, http.StatusBadRequest, errors.New("model is not a HuggingFace repository reference"))
		return
	}
	preview, err := s.buildHFRecoveryPreview(r.Context(), repo, tag)
	if err != nil {
		writeHFError(w, err, http.StatusBadGateway)
		return
	}
	filename := strings.TrimSpace(body.Filename)
	if filename == "" {
		filename = preview.SelectedFilename
	}
	selected := findHFRecoveryOption(preview.Options, filename)
	if selected == nil {
		if filename == "" {
			writeError(w, http.StatusBadRequest, errors.New("could not determine a model file; install from the HuggingFace explorer to pick a quant"))
		} else {
			writeError(w, http.StatusBadRequest, errors.New("selected filename is not a recoverable model file at this revision"))
		}
		return
	}

	var draftSpec *jobs.HFRecoveryFile
	requestedDraft := strings.TrimSpace(body.Draft)
	if requestedDraft != "" || len(preview.Drafts) > 0 {
		picked := hfSelectDraft(preview.Drafts, selected.Quant, requestedDraft)
		if picked == nil {
			writeError(w, http.StatusBadRequest, errors.New("selected draft is not available at this revision"))
			return
		}
		f := hfRecoveryJobFile(*picked)
		draftSpec = &f
	}

	var projSpec *jobs.HFRecoveryFile
	requestedProj := strings.TrimSpace(body.Projector)
	if requestedProj != "" {
		picked := hfRecoveryFileMatches(preview.Projectors, requestedProj)
		if picked == nil {
			writeError(w, http.StatusBadRequest, errors.New("selected projector is not available at this revision"))
			return
		}
		f := hfRecoveryJobFile(*picked)
		projSpec = &f
	} else if len(preview.Projectors) > 0 {
		f := hfRecoveryJobFile(preview.Projectors[0])
		projSpec = &f
	}

	spec := jobs.HFRecoverySpec{
		Repo:      repo,
		Revision:  preview.Revision,
		Projector: projSpec,
		Draft:     draftSpec,
	}
	var total int64
	for _, f := range selected.Files {
		total += f.Size
		if total > hfRecoveryMaxTotalBytes {
			writeError(w, http.StatusBadRequest, errors.New("selected files exceed the install size limit"))
			return
		}
		spec.Files = append(spec.Files, hfRecoveryJobFile(f))
	}
	if projSpec != nil {
		total += projSpec.Size
		if total > hfRecoveryMaxTotalBytes {
			writeError(w, http.StatusBadRequest, errors.New("selected files exceed the install size limit"))
			return
		}
	}
	if draftSpec != nil {
		total += draftSpec.Size
		if total > hfRecoveryMaxTotalBytes {
			writeError(w, http.StatusBadRequest, errors.New("selected files exceed the install size limit"))
			return
		}
	}
	if err := s.hfRecoveryEnsureModelAbsent(r.Context(), name); err != nil {
		writeHFError(w, err, http.StatusBadGateway)
		return
	}
	job, err := s.jobs.EnqueueRecovery(name, spec)
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job_id": job.ID,
		"status": job.Status,
		"name":   job.Name,
	})
}
