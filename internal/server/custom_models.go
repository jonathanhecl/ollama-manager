package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// CustomModelRecord stores persistent metadata about a locally created or repaired model.
type CustomModelRecord struct {
	BaseModel string    `json:"base_model,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// DraftRecord remembers a draft layer attached by auto repair so a later run
// still recognizes it when Ollama's /api/show omits the DRAFT directive.
type DraftRecord struct {
	Digest          string    `json:"digest"`
	ModelModifiedAt time.Time `json:"model_modified_at,omitempty"`
	UpdatedAt       time.Time `json:"updated_at,omitempty"`
}

type customModelsFile struct {
	Models map[string]CustomModelRecord `json:"models"`
	Drafts map[string]DraftRecord       `json:"drafts,omitempty"`
}

type customModelsStore struct {
	path   string
	mu     sync.RWMutex
	models map[string]CustomModelRecord
	drafts map[string]DraftRecord
}

func newCustomModelsStore(path string) *customModelsStore {
	return &customModelsStore{
		path:   path,
		models: make(map[string]CustomModelRecord),
		drafts: make(map[string]DraftRecord),
	}
}

func (s *customModelsStore) Load() error {
	if s.path == "" {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var file customModelsFile
	if err := json.Unmarshal(data, &file); err != nil {
		if q := quarantineCorrupt(s.path); q != "" {
			return fmt.Errorf("custom_models: corrupt %s quarantined to %s: %w", s.path, q, err)
		}
		return fmt.Errorf("custom_models: corrupt %s (quarantine failed): %w", s.path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cleaned := false
	s.models = make(map[string]CustomModelRecord)
	s.drafts = make(map[string]DraftRecord)
	if file.Models != nil {
		for k, v := range file.Models {
			// If an entry was mistakenly registered with a local path/blob as base_model, purge it.
			if v.BaseModel != "" && isLocalFilePathOrDigest(v.BaseModel) {
				cleaned = true
				continue
			}
			s.models[k] = v
		}
	}
	if file.Drafts != nil {
		for k, v := range file.Drafts {
			v.Digest = strings.ToLower(strings.TrimSpace(v.Digest))
			if !hfSHA256Regex.MatchString(v.Digest) {
				cleaned = true
				continue
			}
			s.drafts[strings.TrimSpace(k)] = v
		}
	}
	if cleaned {
		// Save sanitized file to disk
		cleanFile := customModelsFile{
			Models: make(map[string]CustomModelRecord, len(s.models)),
			Drafts: make(map[string]DraftRecord, len(s.drafts)),
		}
		for k, v := range s.models {
			cleanFile.Models[k] = v
		}
		for k, v := range s.drafts {
			cleanFile.Drafts[k] = v
		}
		_ = writeJSONFileAtomic(s.path, cleanFile, 0o600)
	}
	return nil
}

func (s *customModelsStore) IsCustom(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rec, ok := s.models[name]; ok {
		if rec.BaseModel == "" || !isLocalFilePathOrDigest(rec.BaseModel) {
			return true
		}
	}
	if strings.HasSuffix(name, ":latest") {
		if rec, ok := s.models[strings.TrimSuffix(name, ":latest")]; ok {
			if rec.BaseModel == "" || !isLocalFilePathOrDigest(rec.BaseModel) {
				return true
			}
		}
	} else {
		if rec, ok := s.models[name+":latest"]; ok {
			if rec.BaseModel == "" || !isLocalFilePathOrDigest(rec.BaseModel) {
				return true
			}
		}
	}
	return isFixedModelName(name)
}

func (s *customModelsStore) GetBase(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rec, ok := s.models[name]; ok && rec.BaseModel != "" && !isLocalFilePathOrDigest(rec.BaseModel) {
		return rec.BaseModel
	}
	if strings.HasSuffix(name, ":latest") {
		if rec, ok := s.models[strings.TrimSuffix(name, ":latest")]; ok && rec.BaseModel != "" && !isLocalFilePathOrDigest(rec.BaseModel) {
			return rec.BaseModel
		}
	} else {
		if rec, ok := s.models[name+":latest"]; ok && rec.BaseModel != "" && !isLocalFilePathOrDigest(rec.BaseModel) {
			return rec.BaseModel
		}
	}
	if isFixedModelName(name) {
		return fixedBaseName(name)
	}
	return ""
}

func (s *customModelsStore) Register(name, baseModel string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	baseModel = strings.TrimSpace(baseModel)
	if isLocalFilePathOrDigest(baseModel) {
		baseModel = ""
	}
	s.mu.Lock()
	rec := s.models[name]
	rec.BaseModel = baseModel
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	s.models[name] = rec
	s.mu.Unlock()

	return s.save()
}

func (s *customModelsStore) Unregister(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	s.mu.Lock()
	existed := false
	if _, ok := s.models[name]; ok {
		delete(s.models, name)
		existed = true
	}
	if strings.HasSuffix(name, ":latest") {
		trimmed := strings.TrimSuffix(name, ":latest")
		if _, ok := s.models[trimmed]; ok {
			delete(s.models, trimmed)
			existed = true
		}
	} else {
		withLatest := name + ":latest"
		if _, ok := s.models[withLatest]; ok {
			delete(s.models, withLatest)
			existed = true
		}
	}
	for _, key := range draftLookupKeys(name) {
		if _, ok := s.drafts[key]; ok {
			delete(s.drafts, key)
			existed = true
		}
	}
	s.mu.Unlock()

	if !existed {
		return nil
	}
	return s.save()
}

func (s *customModelsStore) All() map[string]CustomModelRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	res := make(map[string]CustomModelRecord, len(s.models))
	for k, v := range s.models {
		res[k] = v
	}
	return res
}

func draftLookupKeys(name string) []string {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	if strings.HasSuffix(name, ":latest") {
		return []string{name, strings.TrimSuffix(name, ":latest")}
	}
	return []string{name, name + ":latest"}
}

func (s *customModelsStore) GetDraft(name string) (DraftRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, key := range draftLookupKeys(name) {
		if rec, ok := s.drafts[key]; ok {
			return rec, true
		}
	}
	return DraftRecord{}, false
}

func (s *customModelsStore) SetDraft(name, digest string, modified time.Time) error {
	name = strings.TrimSpace(name)
	digest = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(digest, "sha256:")))
	if name == "" || !hfSHA256Regex.MatchString(digest) {
		return nil
	}
	s.mu.Lock()
	if s.drafts == nil {
		s.drafts = make(map[string]DraftRecord)
	}
	s.drafts[name] = DraftRecord{
		Digest:          digest,
		ModelModifiedAt: modified,
		UpdatedAt:       time.Now().UTC(),
	}
	s.mu.Unlock()
	return s.save()
}

func (s *customModelsStore) ClearDraft(name string) error {
	keys := draftLookupKeys(name)
	if len(keys) == 0 {
		return nil
	}
	s.mu.Lock()
	removed := false
	for _, key := range keys {
		if _, ok := s.drafts[key]; ok {
			delete(s.drafts, key)
			removed = true
		}
	}
	s.mu.Unlock()
	if !removed {
		return nil
	}
	return s.save()
}

func (s *customModelsStore) save() error {
	if s.path == "" {
		return nil
	}
	// Full write lock for the whole snapshot+write: concurrent saves share
	// the same ".tmp" file, so they must serialize (last writer wins, but
	// the file on disk is always complete and valid).
	s.mu.Lock()
	defer s.mu.Unlock()
	file := customModelsFile{
		Models: make(map[string]CustomModelRecord, len(s.models)),
	}
	for k, v := range s.models {
		file.Models[k] = v
	}
	if len(s.drafts) > 0 {
		file.Drafts = make(map[string]DraftRecord, len(s.drafts))
		for k, v := range s.drafts {
			file.Drafts[k] = v
		}
	}

	return writeJSONFileAtomic(s.path, file, 0o600)
}
