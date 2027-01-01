package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// minRecordTPS is the floor applied to a model's record tokens-per-second. A
// model that completes (or is cancelled) below this rate is indexed at 0.1
// tok/s so it is recorded as functional but extremely slow.
const minRecordTPS = 0.1

// cancelRecordThreshold is the rate above which a cancelled streaming response
// is not recorded at all: at that speed the model is usable enough that the
// response must complete normally to count.
const cancelRecordThreshold = 1.0

// maxRecordTPS is a sanity ceiling for tokens-per-second readings. Broken
// models (or broken control-token output) can make Ollama report a huge
// eval_count with a near-zero eval_duration, which would otherwise become an
// absurd speed record and destroy the analytics scale. Real local inference
// stays well below this bound, embeddings included, so faster readings are
// treated as corrupted measurements and never saved as a record.
const maxRecordTPS = 10000.0

// ModelUsageRecord stores persistent telemetry and usage stats for an Ollama model.
type ModelUsageRecord struct {
	LastUsedAt           *time.Time `json:"last_used_at,omitempty"`
	RecordTokensPerSec   float64    `json:"record_tokens_per_sec,omitempty"`
	RecordTokensPerSecAt *time.Time `json:"record_tokens_per_sec_at,omitempty"`
	MinColdLoadMs        int64      `json:"min_cold_load_ms,omitempty"`
	MinColdLoadAt        *time.Time `json:"min_cold_load_at,omitempty"`
	// VRAMBytes is the peak VRAM reported by Ollama /api/ps while the model was
	// loaded. Captured once a model runs so the list and analytics can compare
	// memory footprint even after the model is unloaded.
	VRAMBytes   int64 `json:"vram_bytes,omitempty"`
	TotalTokens int64 `json:"total_tokens,omitempty"`
	TotalCalls  int64 `json:"total_calls,omitempty"`
	// Metadata captured the last time the model was seen installed or used.
	// Kept so deleted ("ghost") models retain enough context for analytics.
	ParameterSize string `json:"parameter_size,omitempty"`
	Size          int64  `json:"size,omitempty"`
	Quantization  string `json:"quantization,omitempty"`
	Family        string `json:"family,omitempty"`
	// Additional metadata sourced from the GGUF model_info block.
	ParameterCount int64    `json:"parameter_count,omitempty"`
	Architecture   string   `json:"architecture,omitempty"`
	FileType       int64    `json:"file_type,omitempty"`
	SizeLabel      string   `json:"size_label,omitempty"`
	IsMOE          bool     `json:"is_moe,omitempty"`
	ContextLength  int64    `json:"context_length,omitempty"`
	Capabilities   []string `json:"capabilities,omitempty"`
	// Decision (System One) metrics. These models answer JSON questions rather
	// than stream tokens, so throughput is tracked as wall-clock latency and
	// question rate instead of tokens/sec.
	DecisionCalls        int64      `json:"decision_calls,omitempty"`
	DecisionQuestions    int64      `json:"decision_questions,omitempty"`
	DecisionInputTokens  int64      `json:"decision_input_tokens,omitempty"`
	DecisionOutputTokens int64      `json:"decision_output_tokens,omitempty"`
	DecisionTotalMs      int64      `json:"decision_total_ms,omitempty"`
	DecisionMinMs        int64      `json:"decision_min_ms,omitempty"`
	DecisionMaxMs        int64      `json:"decision_max_ms,omitempty"`
	DecisionLastMs       int64      `json:"decision_last_ms,omitempty"`
	DecisionColdMs       int64      `json:"decision_cold_ms,omitempty"`
	DecisionColdAt       *time.Time `json:"decision_cold_at,omitempty"`
	// Speech (text-to-speech) metrics. The OpenAI-compatible
	// /v1/audio/speech endpoint returns audio with no timing of its own, so
	// response time is measured as wall clock and load time is only observable
	// as the latency of a call that found the model not loaded.
	SpeechCalls      int64      `json:"speech_calls,omitempty"`
	SpeechInputChars int64      `json:"speech_input_chars,omitempty"`
	SpeechAudioBytes int64      `json:"speech_audio_bytes,omitempty"`
	SpeechTotalMs    int64      `json:"speech_total_ms,omitempty"`
	SpeechMinMs      int64      `json:"speech_min_ms,omitempty"`
	SpeechMaxMs      int64      `json:"speech_max_ms,omitempty"`
	SpeechLastMs     int64      `json:"speech_last_ms,omitempty"`
	SpeechColdMs     int64      `json:"speech_cold_ms,omitempty"`
	SpeechColdAt     *time.Time `json:"speech_cold_at,omitempty"`
	// RecordCharsPerSec is the best warm text throughput observed, the
	// text-to-speech counterpart of RecordTokensPerSec. A cold call also pays
	// for the model load, so it never sets the record.
	RecordCharsPerSec   float64    `json:"record_chars_per_sec,omitempty"`
	RecordCharsPerSecAt *time.Time `json:"record_chars_per_sec_at,omitempty"`
}

// SpeechAvgMs is the mean wall-clock latency of recorded speech calls.
func (r ModelUsageRecord) SpeechAvgMs() int64 {
	if r.SpeechCalls > 0 && r.SpeechTotalMs > 0 {
		return r.SpeechTotalMs / r.SpeechCalls
	}
	return 0
}

// SpeechCharsPerSec is the observed text throughput of recorded speech calls,
// the text-to-speech counterpart of tokens per second.
func (r ModelUsageRecord) SpeechCharsPerSec() float64 {
	if r.SpeechTotalMs > 0 && r.SpeechInputChars > 0 {
		return float64(r.SpeechInputChars) / (float64(r.SpeechTotalMs) / 1000)
	}
	return 0
}

// DecisionAvgMs is the mean wall-clock latency of recorded decision calls.
func (r ModelUsageRecord) DecisionAvgMs() int64 {
	if r.DecisionCalls > 0 && r.DecisionTotalMs > 0 {
		return r.DecisionTotalMs / r.DecisionCalls
	}
	return 0
}

// DecisionQuestionsPerSec is the observed question throughput of recorded
// decision calls.
func (r ModelUsageRecord) DecisionQuestionsPerSec() float64 {
	if r.DecisionTotalMs > 0 && r.DecisionQuestions > 0 {
		return float64(r.DecisionQuestions) / (float64(r.DecisionTotalMs) / 1000)
	}
	return 0
}

// modelUsageMeta carries the persistent metadata fields stored per model.
type modelUsageMeta struct {
	ParameterSize  string
	Size           int64
	Quantization   string
	Family         string
	ParameterCount int64
	Architecture   string
	FileType       int64
	SizeLabel      string
	IsMOE          bool
	ContextLength  int64
	Capabilities   []string
}

type modelUsageStore struct {
	path         string
	mu           sync.RWMutex
	currentID    string
	currentSpecs DeviceSpecs
	entries      []*DeviceUsageEntry
}

func newModelUsageStore(path string) *modelUsageStore {
	specs, id := DetectCurrentDeviceSpecs()
	entry := &DeviceUsageEntry{
		ID:     id,
		Specs:  specs,
		Models: make(map[string]ModelUsageRecord),
	}
	return &modelUsageStore{
		path:         path,
		currentID:    id,
		currentSpecs: specs,
		entries:      []*DeviceUsageEntry{entry},
	}
}

// SetCurrentSpecs allows overriding the active device specifications and ID (useful in tests).
func (s *modelUsageStore) SetCurrentSpecs(specs DeviceSpecs, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentSpecs = specs
	s.currentID = id
	cur := s.findOrCreateCurrentLocked()
	cur.ID = id
	cur.Specs = specs
}

func (s *modelUsageStore) CurrentDeviceID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentID
}

func (s *modelUsageStore) CurrentSpecs() DeviceSpecs {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentSpecs
}

func (s *modelUsageStore) findOrCreateCurrentLocked() *DeviceUsageEntry {
	for _, e := range s.entries {
		if e.ID == s.currentID {
			return e
		}
	}
	// Fallback match by hardware
	for _, e := range s.entries {
		if e.Specs.CPU == s.currentSpecs.CPU && e.Specs.RAM == s.currentSpecs.RAM && e.Specs.GPU == s.currentSpecs.GPU {
			e.ID = s.currentID
			e.Specs.OS = s.currentSpecs.OS
			return e
		}
	}
	newEntry := &DeviceUsageEntry{
		ID:     s.currentID,
		Specs:  s.currentSpecs,
		Models: make(map[string]ModelUsageRecord),
	}
	s.entries = append(s.entries, newEntry)
	return newEntry
}

// findCurrent returns the entry for the current device without mutating the
// store, so it is safe to call under RLock. It returns nil when the entry
// does not exist yet (callers must then take the write lock and use
// findOrCreateCurrentLocked).
func (s *modelUsageStore) findCurrent() *DeviceUsageEntry {
	for _, e := range s.entries {
		if e.ID == s.currentID {
			return e
		}
	}
	return nil
}

func (s *modelUsageStore) currentModelsLocked() map[string]ModelUsageRecord {
	cur := s.findOrCreateCurrentLocked()
	if cur.Models == nil {
		cur.Models = make(map[string]ModelUsageRecord)
	}
	return cur.Models
}

func (s *modelUsageStore) Load() error {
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
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}

	var loadedEntries []*DeviceUsageEntry
	migratedFromLegacy := false

	// Parse before taking the lock so a corrupt file can be quarantined
	// without holding it. A corrupt file is renamed aside (forensics) and
	// Load reports an error instead of silently starting empty — otherwise
	// the next save() would overwrite the evidence forever.
	var parseErr error
	switch {
	case trimmed[0] == '[':
		// New array format: [ {"specs": ..., "models": ...}, ... ]
		parseErr = json.Unmarshal(trimmed, &loadedEntries)
	case trimmed[0] == '{':
		// Legacy format: {"models": {...}} or wrapper {"devices": [...]}
		var wrapper struct {
			Devices []*DeviceUsageEntry         `json:"devices"`
			Models  map[string]ModelUsageRecord `json:"models"`
		}
		if err := json.Unmarshal(trimmed, &wrapper); err != nil {
			parseErr = err
		} else if len(wrapper.Devices) > 0 {
			loadedEntries = wrapper.Devices
		} else if wrapper.Models != nil {
			// Legacy migration: preserve all existing model telemetry under the current machine's specs.
			migratedFromLegacy = true
			legacyEntry := &DeviceUsageEntry{
				ID:     s.currentID,
				Specs:  s.currentSpecs,
				Models: wrapper.Models,
			}
			loadedEntries = []*DeviceUsageEntry{legacyEntry}
		}
	default:
		parseErr = errors.New("unrecognized content (not a JSON object or array)")
	}
	if parseErr != nil {
		if q := quarantineCorrupt(s.path); q != "" {
			return fmt.Errorf("model_usage: corrupt %s quarantined to %s: %w", s.path, q, parseErr)
		}
		return fmt.Errorf("model_usage: corrupt %s (quarantine failed): %w", s.path, parseErr)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(loadedEntries) > 0 {
		s.entries = loadedEntries
	}

	// Ensure current device exists and reflects any minor OS updates
	cur := s.findOrCreateCurrentLocked()
	if cur.Specs.OS == "" || cur.Specs.OS != s.currentSpecs.OS {
		cur.Specs.OS = s.currentSpecs.OS
	}
	if cur.Specs.CPU == "" {
		cur.Specs.CPU = s.currentSpecs.CPU
	}
	if cur.Specs.RAM == "" {
		cur.Specs.RAM = s.currentSpecs.RAM
	}
	if cur.Models == nil {
		cur.Models = make(map[string]ModelUsageRecord)
	}

	if migratedFromLegacy {
		return s.saveLocked()
	}
	return nil
}

func (s *modelUsageStore) All() map[string]ModelUsageRecord {
	s.mu.RLock()
	if cur := s.findCurrent(); cur != nil && cur.Models != nil {
		res := make(map[string]ModelUsageRecord, len(cur.Models))
		for k, v := range cur.Models {
			res[k] = v
		}
		s.mu.RUnlock()
		return res
	}
	s.mu.RUnlock()

	// Current entry missing: take the write lock and create it lazily.
	s.mu.Lock()
	defer s.mu.Unlock()
	models := s.currentModelsLocked()
	res := make(map[string]ModelUsageRecord, len(models))
	for k, v := range models {
		res[k] = v
	}
	return res
}

func (s *modelUsageStore) Devices() []DeviceUsageSummary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DeviceUsageSummary, 0, len(s.entries))
	for _, e := range s.entries {
		isCur := e.ID == s.currentID
		out = append(out, DeviceUsageSummary{
			ID:          e.ID,
			Name:        DeviceDisplayName(e.Specs, isCur),
			Specs:       e.Specs,
			IsCurrent:   isCur,
			ModelsCount: len(e.Models),
		})
	}
	return out
}

func (s *modelUsageStore) GetDeviceModels(deviceID string) (map[string]ModelUsageRecord, bool) {
	if deviceID == "" || deviceID == "current" || deviceID == s.currentID {
		// Fast path first: read-only lookup under RLock (no lazy creation).
		s.mu.RLock()
		var snapshot map[string]ModelUsageRecord
		if cur := s.findCurrent(); cur != nil && cur.Models != nil {
			snapshot = make(map[string]ModelUsageRecord, len(cur.Models))
			for k, v := range cur.Models {
				snapshot[k] = v
			}
		}
		s.mu.RUnlock()
		if snapshot != nil {
			return snapshot, true
		}
		// Current entry missing: create it lazily under the write lock.
		s.mu.Lock()
		defer s.mu.Unlock()
		models := s.currentModelsLocked()
		res := make(map[string]ModelUsageRecord, len(models))
		for k, v := range models {
			res[k] = v
		}
		return res, true
	}
	if deviceID == "all" {
		s.mu.RLock()
		defer s.mu.RUnlock()
		merged := make(map[string]ModelUsageRecord)
		for _, e := range s.entries {
			for k, v := range e.Models {
				if existing, ok := merged[k]; ok {
					merged[k] = mergeBaseUsage(existing, v)
				} else {
					merged[k] = v
				}
			}
		}
		return merged, true
	}
	for _, e := range s.entries {
		if e.ID == deviceID {
			res := make(map[string]ModelUsageRecord, len(e.Models))
			for k, v := range e.Models {
				res[k] = v
			}
			return res, true
		}
	}
	return nil, false
}

func mergeBaseUsage(target, base ModelUsageRecord) ModelUsageRecord {
	out := base
	if target.RecordTokensPerSec > out.RecordTokensPerSec {
		out.RecordTokensPerSec = target.RecordTokensPerSec
		out.RecordTokensPerSecAt = target.RecordTokensPerSecAt
	}
	if target.MinColdLoadMs > 0 && (out.MinColdLoadMs == 0 || target.MinColdLoadMs < out.MinColdLoadMs) {
		out.MinColdLoadMs = target.MinColdLoadMs
		out.MinColdLoadAt = target.MinColdLoadAt
	}
	if target.VRAMBytes > out.VRAMBytes {
		out.VRAMBytes = target.VRAMBytes
	}
	if target.LastUsedAt != nil {
		if out.LastUsedAt == nil || target.LastUsedAt.After(*out.LastUsedAt) {
			out.LastUsedAt = target.LastUsedAt
		}
	}
	if target.TotalCalls > out.TotalCalls {
		out.TotalCalls = target.TotalCalls
		out.TotalTokens = target.TotalTokens
	}
	if target.DecisionCalls > out.DecisionCalls {
		out.DecisionCalls = target.DecisionCalls
		out.DecisionQuestions = target.DecisionQuestions
		out.DecisionInputTokens = target.DecisionInputTokens
		out.DecisionOutputTokens = target.DecisionOutputTokens
		out.DecisionTotalMs = target.DecisionTotalMs
		out.DecisionLastMs = target.DecisionLastMs
	}
	if target.DecisionMinMs > 0 && (out.DecisionMinMs == 0 || target.DecisionMinMs < out.DecisionMinMs) {
		out.DecisionMinMs = target.DecisionMinMs
	}
	if target.DecisionMaxMs > out.DecisionMaxMs {
		out.DecisionMaxMs = target.DecisionMaxMs
	}
	if target.DecisionColdMs > 0 && (out.DecisionColdMs == 0 || target.DecisionColdMs < out.DecisionColdMs) {
		out.DecisionColdMs = target.DecisionColdMs
		out.DecisionColdAt = target.DecisionColdAt
	}
	if target.RecordCharsPerSec > out.RecordCharsPerSec {
		out.RecordCharsPerSec = target.RecordCharsPerSec
		out.RecordCharsPerSecAt = target.RecordCharsPerSecAt
	}
	if target.SpeechCalls > out.SpeechCalls {
		out.SpeechCalls = target.SpeechCalls
		out.SpeechInputChars = target.SpeechInputChars
		out.SpeechAudioBytes = target.SpeechAudioBytes
		out.SpeechTotalMs = target.SpeechTotalMs
		out.SpeechLastMs = target.SpeechLastMs
	}
	if target.SpeechMinMs > 0 && (out.SpeechMinMs == 0 || target.SpeechMinMs < out.SpeechMinMs) {
		out.SpeechMinMs = target.SpeechMinMs
	}
	if target.SpeechMaxMs > out.SpeechMaxMs {
		out.SpeechMaxMs = target.SpeechMaxMs
	}
	if target.SpeechColdMs > 0 && (out.SpeechColdMs == 0 || target.SpeechColdMs < out.SpeechColdMs) {
		out.SpeechColdMs = target.SpeechColdMs
		out.SpeechColdAt = target.SpeechColdAt
	}
	if target.ParameterSize != "" {
		out.ParameterSize = target.ParameterSize
	}
	if target.Size != 0 {
		out.Size = target.Size
	}
	if target.Quantization != "" {
		out.Quantization = target.Quantization
	}
	if target.Family != "" {
		out.Family = target.Family
	}
	if target.ParameterCount != 0 {
		out.ParameterCount = target.ParameterCount
	}
	if target.Architecture != "" {
		out.Architecture = target.Architecture
	}
	if target.FileType != 0 {
		out.FileType = target.FileType
	}
	if target.SizeLabel != "" {
		out.SizeLabel = target.SizeLabel
	}
	if target.ContextLength != 0 {
		out.ContextLength = target.ContextLength
	}
	if target.IsMOE || base.IsMOE {
		out.IsMOE = true
	}
	return out
}

func (s *modelUsageStore) Get(name string) (ModelUsageRecord, bool) {
	if name == "" {
		return ModelUsageRecord{}, false
	}
	// Fast path: read-only lookup under RLock (no lazy creation).
	s.mu.RLock()
	if cur := s.findCurrent(); cur != nil && cur.Models != nil {
		rec, ok := lookupUsageModel(cur.Models, name)
		s.mu.RUnlock()
		return rec, ok
	}
	s.mu.RUnlock()

	// Current entry missing: take the write lock and create it lazily.
	s.mu.Lock()
	defer s.mu.Unlock()
	return lookupUsageModel(s.currentModelsLocked(), name)
}

// lookupUsageModel resolves a model record with the :latest-alias and :fixed
// fallbacks. Pure function over the given map: holds no locks itself.
func lookupUsageModel(models map[string]ModelUsageRecord, name string) (ModelUsageRecord, bool) {
	rec, ok := models[name]
	if ok && (rec.TotalCalls > 0 || rec.RecordTokensPerSec > 0 || rec.LastUsedAt != nil || rec.MinColdLoadMs > 0 || rec.DecisionCalls > 0 || rec.SpeechCalls > 0) {
		return rec, true
	}
	// Fallback for :latest aliases
	if strings.HasSuffix(name, ":latest") {
		trimmed := strings.TrimSuffix(name, ":latest")
		if baseRec, baseOk := models[trimmed]; baseOk && (baseRec.TotalCalls > 0 || baseRec.RecordTokensPerSec > 0 || baseRec.LastUsedAt != nil || baseRec.MinColdLoadMs > 0 || baseRec.DecisionCalls > 0 || baseRec.SpeechCalls > 0) {
			return mergeBaseUsage(rec, baseRec), true
		}
	} else if !strings.Contains(name, ":") {
		if baseRec, baseOk := models[name+":latest"]; baseOk && (baseRec.TotalCalls > 0 || baseRec.RecordTokensPerSec > 0 || baseRec.LastUsedAt != nil || baseRec.MinColdLoadMs > 0 || baseRec.DecisionCalls > 0 || baseRec.SpeechCalls > 0) {
			return mergeBaseUsage(rec, baseRec), true
		}
	}
	// Fallback for :fixed models inheriting from their base model (exact name or :latest alias)
	if isFixedModelName(name) {
		base := fixedBaseName(name)
		if baseRec, baseOk := models[base]; baseOk && (baseRec.TotalCalls > 0 || baseRec.RecordTokensPerSec > 0 || baseRec.LastUsedAt != nil || baseRec.MinColdLoadMs > 0 || baseRec.DecisionCalls > 0 || baseRec.SpeechCalls > 0) {
			return mergeBaseUsage(rec, baseRec), true
		}
		if baseRec, baseOk := models[base+":latest"]; baseOk && (baseRec.TotalCalls > 0 || baseRec.RecordTokensPerSec > 0 || baseRec.LastUsedAt != nil || baseRec.MinColdLoadMs > 0 || baseRec.DecisionCalls > 0 || baseRec.SpeechCalls > 0) {
			return mergeBaseUsage(rec, baseRec), true
		}
	}
	return rec, ok
}

func (s *modelUsageStore) InheritUsage(srcName, targetName string) error {
	if srcName == "" || targetName == "" || srcName == targetName {
		return nil
	}
	s.mu.Lock()
	models := s.currentModelsLocked()
	src, okSrc := models[srcName]
	if !okSrc {
		if strings.HasSuffix(srcName, ":latest") {
			src, okSrc = models[strings.TrimSuffix(srcName, ":latest")]
		} else {
			src, okSrc = models[srcName+":latest"]
		}
	}
	target, okTarget := models[targetName]
	if !okTarget {
		if strings.HasSuffix(targetName, ":latest") {
			target, okTarget = models[strings.TrimSuffix(targetName, ":latest")]
		} else {
			target, okTarget = models[targetName+":latest"]
		}
	}
	if !okSrc && !okTarget {
		s.mu.Unlock()
		return nil
	}
	models[targetName] = mergeBaseUsage(target, src)
	models[srcName] = mergeBaseUsage(src, target)
	s.mu.Unlock()

	return s.save()
}

func (s *modelUsageStore) Record(name string, evalCount int, evalDurationNs int64, promptEvalCount int, usedAt time.Time) error {
	if name == "" {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now()
	}

	s.mu.Lock()
	models := s.currentModelsLocked()
	rec := models[name]
	rec.LastUsedAt = &usedAt
	rec.TotalCalls++
	rec.TotalTokens += int64(evalCount + promptEvalCount)

	if evalCount > 0 && evalDurationNs > 0 {
		tps := float64(evalCount) / (float64(evalDurationNs) / 1e9)
		if tps < minRecordTPS {
			tps = minRecordTPS
		}
		if tps <= maxRecordTPS && tps > rec.RecordTokensPerSec {
			rec.RecordTokensPerSec = tps
			rec.RecordTokensPerSecAt = &usedAt
		}
	}
	models[name] = rec
	s.mu.Unlock()

	return s.save()
}

func (s *modelUsageStore) RecordTPS(name string, tps float64, usedAt time.Time) error {
	if name == "" {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now()
	}

	s.mu.Lock()
	models := s.currentModelsLocked()
	rec := models[name]
	rec.LastUsedAt = &usedAt
	rec.TotalCalls++
	if tps > 0 && tps <= maxRecordTPS && tps > rec.RecordTokensPerSec {
		rec.RecordTokensPerSec = tps
		rec.RecordTokensPerSecAt = &usedAt
	}
	models[name] = rec
	s.mu.Unlock()

	return s.save()
}

func (s *modelUsageStore) RecordColdLoad(name string, durationMs int64, at time.Time) error {
	if name == "" || durationMs <= 0 {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}

	s.mu.Lock()
	models := s.currentModelsLocked()
	rec := models[name]
	if rec.MinColdLoadMs == 0 || durationMs < rec.MinColdLoadMs {
		rec.MinColdLoadMs = durationMs
		rec.MinColdLoadAt = &at
	}
	models[name] = rec
	s.mu.Unlock()

	return s.save()
}

// SetVRAM persists the peak VRAM observed for a model while it is loaded.
// Zero/negative values are ignored, and unchanged values do not write disk.
func (s *modelUsageStore) SetVRAM(name string, vramBytes int64) error {
	if name == "" || vramBytes <= 0 {
		return nil
	}
	s.mu.Lock()
	models := s.currentModelsLocked()
	rec := models[name]
	if vramBytes <= rec.VRAMBytes {
		s.mu.Unlock()
		return nil
	}
	rec.VRAMBytes = vramBytes
	models[name] = rec
	s.mu.Unlock()

	return s.save()
}

// RecordDecision stores one System One ("decision") invocation: wall-clock
// latency, question count and token usage. When cold is true the request found
// the model unloaded, so the latency also captures model load time (the
// /v1/systemone response reports no load/eval timing of its own).
func (s *modelUsageStore) RecordDecision(name string, questions, inputTokens, outputTokens int, latencyMs int64, cold bool, usedAt time.Time) error {
	if name == "" {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now()
	}

	s.mu.Lock()
	models := s.currentModelsLocked()
	rec := models[name]
	rec.LastUsedAt = &usedAt
	rec.TotalCalls++
	rec.DecisionCalls++
	if questions > 0 {
		rec.DecisionQuestions += int64(questions)
	}
	if inputTokens > 0 {
		rec.DecisionInputTokens += int64(inputTokens)
	}
	if outputTokens > 0 {
		rec.DecisionOutputTokens += int64(outputTokens)
	}
	if inputTokens > 0 || outputTokens > 0 {
		rec.TotalTokens += int64(inputTokens + outputTokens)
	}
	if latencyMs > 0 {
		rec.DecisionTotalMs += latencyMs
		rec.DecisionLastMs = latencyMs
		if rec.DecisionMinMs == 0 || latencyMs < rec.DecisionMinMs {
			rec.DecisionMinMs = latencyMs
		}
		if latencyMs > rec.DecisionMaxMs {
			rec.DecisionMaxMs = latencyMs
		}
		if cold && (rec.DecisionColdMs == 0 || latencyMs < rec.DecisionColdMs) {
			rec.DecisionColdMs = latencyMs
			rec.DecisionColdAt = &usedAt
		}
	}
	models[name] = rec
	s.mu.Unlock()

	return s.save()
}

// RecordSpeech stores one text-to-speech invocation: wall-clock response time,
// input size and produced audio size. When cold is true the request found the
// model unloaded, so the latency also captures model load time (the
// /v1/audio/speech response reports no load/eval timing of its own).
func (s *modelUsageStore) RecordSpeech(name string, inputChars, audioBytes int, latencyMs int64, cold bool, usedAt time.Time) error {
	if name == "" {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now()
	}

	s.mu.Lock()
	models := s.currentModelsLocked()
	rec := models[name]
	rec.LastUsedAt = &usedAt
	rec.TotalCalls++
	rec.SpeechCalls++
	if inputChars > 0 {
		rec.SpeechInputChars += int64(inputChars)
	}
	if audioBytes > 0 {
		rec.SpeechAudioBytes += int64(audioBytes)
	}
	if latencyMs > 0 {
		rec.SpeechTotalMs += latencyMs
		rec.SpeechLastMs = latencyMs
		if rec.SpeechMinMs == 0 || latencyMs < rec.SpeechMinMs {
			rec.SpeechMinMs = latencyMs
		}
		if latencyMs > rec.SpeechMaxMs {
			rec.SpeechMaxMs = latencyMs
		}
		if cold {
			if rec.SpeechColdMs == 0 || latencyMs < rec.SpeechColdMs {
				rec.SpeechColdMs = latencyMs
				rec.SpeechColdAt = &usedAt
			}
			// A cold call is also a model load, so it feeds the same minimum
			// load time that chat completions report. Without this a speech
			// model would never show a cold load in the panel.
			if rec.MinColdLoadMs == 0 || latencyMs < rec.MinColdLoadMs {
				rec.MinColdLoadMs = latencyMs
				rec.MinColdLoadAt = &usedAt
			}
		} else if inputChars > 0 {
			// Only warm calls measure synthesis itself; a cold call would mix
			// the model load into the throughput and understate it.
			cps := float64(inputChars) / (float64(latencyMs) / 1000)
			if cps > rec.RecordCharsPerSec {
				rec.RecordCharsPerSec = cps
				rec.RecordCharsPerSecAt = &usedAt
			}
		}
	}
	models[name] = rec
	s.mu.Unlock()

	return s.save()
}

// SetMeta records model metadata (parameter size, disk size, quantization,
// family, exact parameter count, architecture, GGUF file type and size label)
// keyed by model name. It only persists when a value actually changes, so it is
// safe to call on every model listing. Empty/zero values never overwrite a
// previously known value.
func (s *modelUsageStore) SetMeta(name string, meta modelUsageMeta) error {
	if name == "" {
		return nil
	}
	s.mu.Lock()
	models := s.currentModelsLocked()
	rec := models[name]
	changed := false
	if meta.ParameterSize != "" && rec.ParameterSize != meta.ParameterSize {
		rec.ParameterSize = meta.ParameterSize
		changed = true
	}
	if meta.Size > 0 && rec.Size != meta.Size {
		rec.Size = meta.Size
		changed = true
	}
	if meta.Quantization != "" && rec.Quantization != meta.Quantization {
		rec.Quantization = meta.Quantization
		changed = true
	}
	if meta.Family != "" && rec.Family != meta.Family {
		rec.Family = meta.Family
		changed = true
	}
	if meta.ParameterCount > 0 && rec.ParameterCount != meta.ParameterCount {
		rec.ParameterCount = meta.ParameterCount
		changed = true
	}
	if meta.Architecture != "" && rec.Architecture != meta.Architecture {
		rec.Architecture = meta.Architecture
		changed = true
	}
	if meta.FileType > 0 && rec.FileType != meta.FileType {
		rec.FileType = meta.FileType
		changed = true
	}
	if meta.SizeLabel != "" && rec.SizeLabel != meta.SizeLabel {
		rec.SizeLabel = meta.SizeLabel
		changed = true
	}
	if meta.ContextLength > 0 && rec.ContextLength != meta.ContextLength {
		rec.ContextLength = meta.ContextLength
		changed = true
	}
	if meta.IsMOE && !rec.IsMOE {
		rec.IsMOE = true
		changed = true
	}
	if len(meta.Capabilities) > 0 && !slices.Equal(rec.Capabilities, meta.Capabilities) {
		rec.Capabilities = append([]string(nil), meta.Capabilities...)
		changed = true
	}
	models[name] = rec

	// Also propagate static model metadata across other device entries if model exists there
	if changed {
		for _, entry := range s.entries {
			if entry.ID == s.currentID || entry.Models == nil {
				continue
			}
			if otherRec, ok := entry.Models[name]; ok {
				if meta.ParameterSize != "" {
					otherRec.ParameterSize = meta.ParameterSize
				}
				if meta.Size > 0 {
					otherRec.Size = meta.Size
				}
				if meta.Quantization != "" {
					otherRec.Quantization = meta.Quantization
				}
				if meta.Family != "" {
					otherRec.Family = meta.Family
				}
				if meta.ParameterCount > 0 {
					otherRec.ParameterCount = meta.ParameterCount
				}
				if meta.Architecture != "" {
					otherRec.Architecture = meta.Architecture
				}
				if meta.FileType > 0 {
					otherRec.FileType = meta.FileType
				}
				if meta.SizeLabel != "" {
					otherRec.SizeLabel = meta.SizeLabel
				}
				if meta.ContextLength > 0 {
					otherRec.ContextLength = meta.ContextLength
				}
				if meta.IsMOE {
					otherRec.IsMOE = true
				}
				if len(meta.Capabilities) > 0 {
					otherRec.Capabilities = append([]string(nil), meta.Capabilities...)
				}
				entry.Models[name] = otherRec
			}
		}
	}
	s.mu.Unlock()

	if !changed {
		return nil
	}
	return s.save()
}

// Delete removes the persistent usage/metadata record for a model entirely.
// It does not touch the uninstall-history store, so the deletion reason remains
// available. Returns true if a record existed and was removed.
func (s *modelUsageStore) Delete(name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	s.mu.Lock()
	models := s.currentModelsLocked()
	_, existed := models[name]
	if existed {
		delete(models, name)
	}
	s.mu.Unlock()
	if !existed {
		return false, nil
	}
	return true, s.save()
}

// ResetAnalytics clears runtime performance metrics and token counts (tokens/sec,
// cold load times, call counts, token counters, last used timestamps) for a model,
// preserving static metadata (parameter count, architecture, quantization, etc.).
func (s *modelUsageStore) ResetAnalytics(name string) error {
	if name == "" {
		return nil
	}
	s.mu.Lock()
	models := s.currentModelsLocked()
	resetRecord := func(k string) bool {
		rec, ok := models[k]
		if !ok {
			return false
		}
		rec.RecordTokensPerSec = 0
		rec.RecordTokensPerSecAt = nil
		rec.MinColdLoadMs = 0
		rec.MinColdLoadAt = nil
		rec.TotalTokens = 0
		rec.TotalCalls = 0
		rec.LastUsedAt = nil
		rec.DecisionCalls = 0
		rec.DecisionQuestions = 0
		rec.DecisionInputTokens = 0
		rec.DecisionOutputTokens = 0
		rec.DecisionTotalMs = 0
		rec.DecisionMinMs = 0
		rec.DecisionMaxMs = 0
		rec.DecisionLastMs = 0
		rec.DecisionColdMs = 0
		rec.DecisionColdAt = nil
		rec.SpeechCalls = 0
		rec.SpeechInputChars = 0
		rec.SpeechAudioBytes = 0
		rec.SpeechTotalMs = 0
		rec.SpeechMinMs = 0
		rec.SpeechMaxMs = 0
		rec.SpeechLastMs = 0
		rec.SpeechColdMs = 0
		rec.SpeechColdAt = nil
		rec.RecordCharsPerSec = 0
		rec.RecordCharsPerSecAt = nil
		models[k] = rec
		return true
	}

	found := resetRecord(name)
	if strings.HasSuffix(name, ":latest") {
		if resetRecord(strings.TrimSuffix(name, ":latest")) {
			found = true
		}
	} else if !strings.Contains(name, ":") {
		if resetRecord(name + ":latest") {
			found = true
		}
	}
	s.mu.Unlock()

	if !found {
		return nil
	}
	return s.save()
}

func (s *modelUsageStore) save() error {
	// Full write lock for the whole snapshot+write: concurrent saves share
	// the same ".tmp" file, so they must serialize (last writer wins, but
	// the file on disk is always complete and valid).
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

func (s *modelUsageStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	return writeJSONFileAtomic(s.path, s.entries, 0o600)
}
