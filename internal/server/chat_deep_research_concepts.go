package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gense/ollama-manager/internal/rag"
)

type researchConcept struct {
	ID             string   `json:"id"`
	Term           string   `json:"term"`
	Aliases        []string `json:"aliases,omitempty"`
	Category       string   `json:"category,omitempty"`
	Definition     string   `json:"definition"`
	Facts          []string `json:"facts,omitempty"`
	Distinctions   []string `json:"distinctions,omitempty"`
	CorrectedPrior string   `json:"corrected_prior,omitempty"`
	SourceIDs      []int    `json:"source_ids"`
	GoalID         int      `json:"goal_id,omitempty"`
	VerifiedBy     string   `json:"verified_by,omitempty"`
	UpdatedAt      string   `json:"updated_at"`
}

func foldResearchAccentRune(r rune) rune {
	r = unicode.ToLower(r)
	switch r {
	case 'á', 'à', 'â', 'ä', 'ã', 'å', 'ā', 'ă', 'ą':
		return 'a'
	case 'é', 'è', 'ê', 'ë', 'ē', 'ĕ', 'ė', 'ę', 'ě':
		return 'e'
	case 'í', 'ì', 'î', 'ï', 'ĩ', 'ī', 'ĭ', 'į', 'ı':
		return 'i'
	case 'ó', 'ò', 'ô', 'ö', 'õ', 'ø', 'ō', 'ŏ', 'ő':
		return 'o'
	case 'ú', 'ù', 'û', 'ü', 'ũ', 'ū', 'ŭ', 'ů', 'ű', 'ų':
		return 'u'
	case 'ñ', 'ń', 'ņ', 'ň':
		return 'n'
	case 'ç', 'ć', 'ĉ', 'ċ', 'č':
		return 'c'
	case 'ý', 'ÿ', 'ŷ':
		return 'y'
	case 'ž', 'ź', 'ż':
		return 'z'
	case 'š', 'ś', 'ŝ', 'ş':
		return 's'
	case 'ř', 'ŕ', 'ŗ':
		return 'r'
	case 'ł', 'ĺ', 'ļ', 'ľ':
		return 'l'
	case 'ď', 'đ':
		return 'd'
	case 'ť', 'ţ', 'ŧ':
		return 't'
	case 'ğ', 'ĝ', 'ġ', 'ģ':
		return 'g'
	}
	return r
}

func normalizeConceptText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		fr := foldResearchAccentRune(r)
		if unicode.IsSpace(fr) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(fr)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

// compactConceptKey folds case/accent and collapses every punctuation/space
// run into a single space, so "Flux.2" and "Flux 2" share one canonical key.
func compactConceptKey(s string) string {
	norm := normalizeConceptText(s)
	if norm == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(norm))
	lastSpace := true
	for _, r := range norm {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
			continue
		}
		if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// conceptBaseKey strips parenthetical/bracketed/slash/pipe qualifiers so
// "Claude / claude.ai" and "Claude (escandalo)" can both match a plain "Claude".
func conceptBaseKey(s string) string {
	norm := normalizeConceptText(s)
	if norm == "" {
		return ""
	}
	cut := len(norm)
	for _, sep := range []string{"(", "[", "{", "/", "|", " - "} {
		if idx := strings.Index(norm, sep); idx > 0 && idx < cut {
			cut = idx
		}
	}
	return compactConceptKey(norm[:cut])
}

func conceptNamesLikelySame(a, b string) bool {
	ka := compactConceptKey(a)
	kb := compactConceptKey(b)
	if ka == "" || kb == "" {
		return false
	}
	if ka == kb {
		return true
	}
	ba := conceptBaseKey(a)
	bb := conceptBaseKey(b)
	return (ba != "" && ka == bb) || (bb != "" && kb == ba)
}

func conceptMatchesTermOrAliases(c *researchConcept, key string) bool {
	if c == nil || key == "" {
		return false
	}
	if conceptNamesLikelySame(c.Term, key) {
		return true
	}
	for _, al := range c.Aliases {
		if conceptNamesLikelySame(al, key) {
			return true
		}
	}
	return false
}

// dedupeResearchConcepts merges legacy near-duplicate Concept Cards that share
// a canonical key (case/accent/punctuation-insensitive) or whose term is a
// qualified variant of an existing plain term.
func dedupeResearchConcepts(concepts []researchConcept) []researchConcept {
	if len(concepts) < 2 {
		return concepts
	}
	out := make([]researchConcept, 0, len(concepts))
	for _, c := range concepts {
		matched := -1
		for i := range out {
			if conceptMatchesTermOrAliases(&out[i], c.Term) {
				matched = i
				break
			}
			for _, al := range c.Aliases {
				if conceptMatchesTermOrAliases(&out[i], al) {
					matched = i
					break
				}
			}
			if matched >= 0 {
				break
			}
		}
		if matched < 0 {
			out = append(out, c)
			continue
		}
		dst := &out[matched]
		variants := append([]string{c.Term}, c.Aliases...)
		filtered := make([]string, 0, len(variants))
		for _, v := range variants {
			if compactConceptKey(v) == compactConceptKey(dst.Term) {
				continue
			}
			filtered = append(filtered, v)
		}
		dst.Aliases = appendConceptBoundedStrings(dst.Aliases, filtered, 20, 64)
		if dst.Category == "" {
			dst.Category = c.Category
		}
		if strings.TrimSpace(dst.Definition) == "" {
			dst.Definition = c.Definition
		}
		dst.Facts = appendConceptBoundedStrings(dst.Facts, c.Facts, 20, 400)
		dst.Distinctions = appendConceptBoundedStrings(dst.Distinctions, c.Distinctions, 12, 400)
		if dst.CorrectedPrior == "" {
			dst.CorrectedPrior = c.CorrectedPrior
		}
		dst.SourceIDs = mergeResearchCitations(dst.SourceIDs, c.SourceIDs)
		if c.GoalID > 0 {
			dst.GoalID = c.GoalID
		}
		if dst.VerifiedBy == "" {
			dst.VerifiedBy = c.VerifiedBy
		}
		if c.UpdatedAt > dst.UpdatedAt {
			dst.UpdatedAt = c.UpdatedAt
		}
	}
	return out
}

func isConceptTechJoiner(r rune) bool {
	switch r {
	case '.', ':', '-', '+', '_', '/':
		return true
	}
	return false
}

// tokenizeConceptText emits both punctuation-bearing technical tokens (e.g.
// flux.2, qwen3.5:27b, c++) and split alphanumeric sub-tokens, deduplicated.
func tokenizeConceptText(s string) []string {
	norm := normalizeConceptText(s)
	if norm == "" {
		return nil
	}
	runes := []rune(norm)
	out := make([]string, 0, 16)
	seen := make(map[string]bool, 16)
	addTok := func(tok string) {
		tok = strings.Trim(tok, ".:-_/")
		if tok == "" || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}

	var cur strings.Builder
	flushTech := func() {
		if cur.Len() == 0 {
			return
		}
		raw := cur.String()
		cur.Reset()
		addTok(raw)
		sub := strings.FieldsFunc(raw, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		for _, part := range sub {
			addTok(part)
		}
	}

	for i, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
			continue
		}
		if isConceptTechJoiner(r) && cur.Len() > 0 {
			// Keep '+' unconditionally inside tech tokens (e.g. c++), and keep
			// other joiners when followed by another alnum or another '+'.
			if r == '+' {
				cur.WriteRune(r)
				continue
			}
			if i+1 < len(runes) && (unicode.IsLetter(runes[i+1]) || unicode.IsDigit(runes[i+1])) {
				cur.WriteRune(r)
				continue
			}
		}
		flushTech()
	}
	flushTech()
	return out
}

func totalFetchedSources(state *researchState) int {
	if state == nil {
		return 0
	}
	count := 0
	for _, src := range state.Sources {
		if src.Fetched {
			count++
		}
	}
	return count
}

func fetchedSourceIDs(state *researchState) []int {
	if state == nil {
		return nil
	}
	var ids []int
	for _, src := range state.Sources {
		if src.Fetched && src.ID > 0 {
			ids = append(ids, src.ID)
		}
	}
	sort.Ints(ids)
	return ids
}

func findResearchSourceByID(state *researchState, id int) *researchSource {
	if state == nil || id <= 0 {
		return nil
	}
	for i := range state.Sources {
		if state.Sources[i].ID == id {
			return &state.Sources[i]
		}
	}
	return nil
}

func parseStringSliceAny(v any) []string {
	if v == nil {
		return nil
	}
	var out []string
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
	case []string:
		for _, s := range t {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	case string:
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func appendConceptBoundedStrings(existing, incoming []string, maxItems, maxRunes int) []string {
	seen := make(map[string]bool, len(existing)+len(incoming))
	out := make([]string, 0, len(existing)+len(incoming))
	push := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		if maxRunes > 0 {
			trimmed = truncateRunes(trimmed, maxRunes)
		}
		key := normalizeConceptText(trimmed)
		if key == "" || seen[key] {
			return
		}
		if maxItems > 0 && len(out) >= maxItems {
			return
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	for _, s := range existing {
		push(s)
	}
	for _, s := range incoming {
		push(s)
	}
	return out
}

func formatFetchedIDsList(ids []int) string {
	if len(ids) == 0 {
		return "none (run web_search + web_fetch first)"
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("[%d]", id)
	}
	return strings.Join(parts, ", ")
}

func upsertResearchConcept(state *researchState, goal *researchGoal, webOn bool, args map[string]any) (*researchConcept, bool, string) {
	if state == nil {
		return nil, false, "Error: research state is not initialized"
	}
	term, _ := args["term"].(string)
	term = strings.TrimSpace(term)
	if term == "" {
		return nil, false, "Error: 'term' is required for research_save_concept"
	}
	if utf8.RuneCountInString(term) > 160 {
		return nil, false, "Error: 'term' must be at most 160 characters"
	}
	definition, _ := args["definition"].(string)
	definition = strings.TrimSpace(definition)
	if definition == "" {
		return nil, false, "Error: 'definition' is required for research_save_concept"
	}
	if utf8.RuneCountInString(definition) > 2000 {
		return nil, false, "Error: 'definition' must be at most 2000 characters"
	}

	rawSourceIDs := parseIntSliceAny(args["source_ids"])
	verifiedBy, _ := args["verified_by"].(string)
	verifiedBy = strings.TrimSpace(strings.ToLower(verifiedBy))

	fetchedIDs := fetchedSourceIDs(state)
	validFetched := make([]int, 0, len(rawSourceIDs))
	seenSrc := make(map[int]bool)
	for _, sid := range rawSourceIDs {
		if sid <= 0 {
			continue
		}
		src := findResearchSourceByID(state, sid)
		if src == nil {
			return nil, false, fmt.Sprintf("Error: Source Ledger ID [%d] does not exist. Currently fetched source IDs: %s. Investigate via 'web_search' + 'web_fetch' first.",
				sid, formatFetchedIDsList(fetchedIDs))
		}
		if !src.Fetched {
			return nil, false, fmt.Sprintf("Error: Source [%d] (%s) is only a search snippet (not fetched). Call 'web_fetch' on %s first to verify primary content before saving concept %q — never conceive or assume concepts from snippets or pretraining memory.",
				src.ID, src.Title, src.URL, term)
		}
		if !seenSrc[sid] {
			seenSrc[sid] = true
			validFetched = append(validFetched, sid)
		}
	}
	sort.Ints(validFetched)

	if len(validFetched) == 0 {
		if (verifiedBy == "exec" || !webOn) && goal != nil && len(goal.Experiments) > 0 {
			verifiedBy = "exec"
		} else {
			return nil, false, fmt.Sprintf("Error: EVIDENCE-FIRST GATE — cannot save concept %q without at least one fetched Source Ledger ID in 'source_ids'. Currently fetched source IDs: %s. Investigate the concept with 'web_search' + 'web_fetch' first — NEVER define or assume concepts from pretraining memory.",
				term, formatFetchedIDsList(fetchedIDs))
		}
	} else {
		verifiedBy = "web_fetch"
	}

	category, _ := args["category"].(string)
	category = strings.TrimSpace(truncateRunes(category, 80))
	correctedPrior, _ := args["corrected_prior"].(string)
	correctedPrior = strings.TrimSpace(truncateRunes(correctedPrior, 500))
	inAliases := appendConceptBoundedStrings(nil, parseStringSliceAny(args["aliases"]), 20, 64)
	inFacts := appendConceptBoundedStrings(nil, parseStringSliceAny(args["facts"]), 20, 400)
	inDistinctions := appendConceptBoundedStrings(nil, parseStringSliceAny(args["distinctions"]), 12, 400)

	slug := sanitizeResearchSlug(term)
	if slug == "" {
		slug = fmt.Sprintf("concept-%d", len(state.Concepts)+1)
	}
	normTerm := normalizeConceptText(term)

	matchIdx := -1
	for i := range state.Concepts {
		c := &state.Concepts[i]
		if c.ID == slug || conceptMatchesTermOrAliases(c, term) {
			matchIdx = i
			break
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	goalID := 0
	if goal != nil {
		goalID = goal.ID
	}

	if matchIdx >= 0 {
		c := &state.Concepts[matchIdx]
		c.Aliases = appendConceptBoundedStrings(c.Aliases, inAliases, 20, 64)
		// If caller passed a different casing/variant as Term, preserve old Term as alias if helpful
		if normTerm != normalizeConceptText(c.Term) {
			c.Aliases = appendConceptBoundedStrings(c.Aliases, []string{term}, 20, 64)
		} else {
			c.Term = term
		}
		c.Definition = definition
		if category != "" {
			c.Category = category
		}
		c.Facts = appendConceptBoundedStrings(c.Facts, inFacts, 20, 400)
		c.Distinctions = appendConceptBoundedStrings(c.Distinctions, inDistinctions, 12, 400)
		if correctedPrior != "" {
			c.CorrectedPrior = correctedPrior
		}
		c.SourceIDs = mergeResearchCitations(c.SourceIDs, validFetched)
		if goalID > 0 {
			c.GoalID = goalID
		}
		if c.VerifiedBy == "" || verifiedBy == "web_fetch" {
			c.VerifiedBy = verifiedBy
		}
		c.UpdatedAt = now
		return c, true, ""
	}

	created := researchConcept{
		ID:             slug,
		Term:           term,
		Aliases:        inAliases,
		Category:       category,
		Definition:     definition,
		Facts:          inFacts,
		Distinctions:   inDistinctions,
		CorrectedPrior: correctedPrior,
		SourceIDs:      validFetched,
		GoalID:         goalID,
		VerifiedBy:     verifiedBy,
		UpdatedAt:      now,
	}
	state.Concepts = append(state.Concepts, created)
	return &state.Concepts[len(state.Concepts)-1], false, ""
}

func scoreFieldTokens(field string, queryTokens []string, weight float64, matched map[string]bool) float64 {
	if strings.TrimSpace(field) == "" || len(queryTokens) == 0 {
		return 0
	}
	toks := tokenizeConceptText(field)
	if len(toks) == 0 {
		return 0
	}
	tokFreq := make(map[string]int, len(toks))
	for _, tk := range toks {
		tokFreq[tk]++
	}
	normField := normalizeConceptText(field)
	score := 0.0
	for _, qt := range queryTokens {
		if c := tokFreq[qt]; c > 0 {
			matched[qt] = true
			score += weight * float64(min(c, 3))
		} else if utf8.RuneCountInString(qt) >= 3 && strings.Contains(normField, qt) {
			matched[qt] = true
			score += weight * 0.65
		}
	}
	return score
}

func lookupResearchKnowledge(artifactDir string, state *researchState, query, scope string, limit int) string {
	query = strings.TrimSpace(query)
	if query == "" {
		return "Error: 'query' is required for research_lookup"
	}
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "concepts", "sources":
		scope = strings.ToLower(strings.TrimSpace(scope))
	default:
		scope = "all"
	}
	if limit <= 0 {
		limit = 6
	}
	if limit > 12 {
		limit = 12
	}

	normQ := normalizeConceptText(query)
	queryTokens := tokenizeConceptText(query)
	if len(queryTokens) == 0 && normQ != "" {
		queryTokens = []string{normQ}
	}

	type scoredConcept struct {
		idx   int
		score float64
	}
	var conceptHits []scoredConcept
	if scope != "sources" && state != nil && len(state.Concepts) > 0 {
		qRunes := utf8.RuneCountInString(normQ)
		for i, c := range state.Concepts {
			s := 0.0
			normTerm := normalizeConceptText(c.Term)
			if normTerm == normQ {
				s += 120
			} else if qRunes >= 3 && (strings.Contains(normTerm, normQ) || (utf8.RuneCountInString(normTerm) >= 3 && strings.Contains(normQ, normTerm))) {
				s += 45
			}
			for _, al := range c.Aliases {
				normAl := normalizeConceptText(al)
				if normAl == normQ {
					s += 120
				} else if qRunes >= 3 && (strings.Contains(normAl, normQ) || (utf8.RuneCountInString(normAl) >= 3 && strings.Contains(normQ, normAl))) {
					s += 45
				}
			}
			matched := make(map[string]bool, len(queryTokens))
			primaryScore := s
			primaryScore += scoreFieldTokens(c.Term, queryTokens, 4.0, matched)
			if len(c.Aliases) > 0 {
				primaryScore += scoreFieldTokens(strings.Join(c.Aliases, " "), queryTokens, 3.0, matched)
			}
			primaryScore += scoreFieldTokens(c.Definition, queryTokens, 2.5, matched)
			if len(c.Facts) > 0 {
				primaryScore += scoreFieldTokens(strings.Join(c.Facts, " "), queryTokens, 1.5, matched)
			}
			// Only boost with Distinctions/CorrectedPrior when the query already matched
			// the concept itself; otherwise "Do NOT confuse with X" would false-match X.
			if primaryScore > 0 {
				s = primaryScore
				if len(c.Distinctions) > 0 {
					s += scoreFieldTokens(strings.Join(c.Distinctions, " "), queryTokens, 2.2, matched)
				}
				s += scoreFieldTokens(c.CorrectedPrior, queryTokens, 2.0, matched)
				s += float64(len(matched)) * 12.0
				conceptHits = append(conceptHits, scoredConcept{idx: i, score: s})
			}
		}
		sort.SliceStable(conceptHits, func(i, j int) bool {
			if conceptHits[i].score != conceptHits[j].score {
				return conceptHits[i].score > conceptHits[j].score
			}
			return conceptHits[i].idx < conceptHits[j].idx
		})
		if len(conceptHits) > limit {
			conceptHits = conceptHits[:limit]
		}
	}

	type scoredPassage struct {
		srcID   int
		title   string
		domain  string
		passage string
		score   int
	}
	var sourcePassages []scoredPassage
	if scope != "concepts" && state != nil && strings.TrimSpace(artifactDir) != "" {
		var candidates []scoredPassage
		for _, src := range state.Sources {
			if !src.Fetched || src.ID <= 0 {
				continue
			}
			rawBytes, err := os.ReadFile(researchSourceFilePath(artifactDir, src.ID))
			if err != nil {
				continue
			}
			text := strings.ReplaceAll(sanitizeDeepResearchControlTokens(string(rawBytes)), "\r\n", "\n")
			chunks := strings.Split(text, "\n\n")
			if len(chunks) <= 2 {
				chunks = strings.Split(text, "\n")
			}
			for _, rawChunk := range chunks {
				ch := strings.TrimSpace(rawChunk)
				if ch == "" {
					continue
				}
				normChunk := normalizeConceptText(ch)
				score := 0
				if normQ != "" && utf8.RuneCountInString(normQ) >= 3 && strings.Contains(normChunk, normQ) {
					score += 25
				}
				distinct := 0
				hits := 0
				for _, qt := range queryTokens {
					if c := strings.Count(normChunk, qt); c > 0 {
						distinct++
						hits += c
					}
				}
				if distinct == 0 && score == 0 {
					continue
				}
				score += distinct*10 + min(hits, 6)
				candidates = append(candidates, scoredPassage{
					srcID:   src.ID,
					title:   src.Title,
					domain:  src.Domain,
					passage: truncateRunes(ch, 1600),
					score:   score,
				})
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].score != candidates[j].score {
				return candidates[i].score > candidates[j].score
			}
			return candidates[i].srcID < candidates[j].srcID
		})
		perSourceCount := make(map[int]int)
		usedRunes := 0
		for _, cand := range candidates {
			if perSourceCount[cand.srcID] >= 2 {
				continue
			}
			rLen := utf8.RuneCountInString(cand.passage) + 120
			if usedRunes > 0 && usedRunes+rLen > 14000 {
				continue
			}
			perSourceCount[cand.srcID]++
			sourcePassages = append(sourcePassages, cand)
			usedRunes += rLen
			if len(sourcePassages) >= limit {
				break
			}
		}
	}

	conceptTotal := 0
	if state != nil {
		conceptTotal = len(state.Concepts)
	}
	fetchedTotal := totalFetchedSources(state)

	if len(conceptHits) == 0 && len(sourcePassages) == 0 {
		return fmt.Sprintf("[NOT YET INVESTIGATED]: No verified concept or fetched source matches %q (concepts stored: %d, fetched sources: %d).\nDO NOT assume, define, or extrapolate this from pretraining memory. Run 'web_search' + 'web_fetch' to investigate it from primary sources first, then record the verified concept via 'research_save_concept'.",
			query, conceptTotal, fetchedTotal)
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "RESEARCH LOOKUP for %q (concepts matched: %d, source passages matched: %d):\n",
		query, len(conceptHits), len(sourcePassages))

	if len(conceptHits) > 0 {
		sb.WriteString("\n=== VERIFIED CONCEPT CARDS ===\n")
		for _, hit := range conceptHits {
			c := state.Concepts[hit.idx]
			fmt.Fprintf(&sb, "\n### %s", c.Term)
			if c.Category != "" {
				fmt.Fprintf(&sb, " [%s]", c.Category)
			}
			sb.WriteString("\n")
			if len(c.Aliases) > 0 {
				fmt.Fprintf(&sb, "Aliases: %s\n", strings.Join(c.Aliases, ", "))
			}
			fmt.Fprintf(&sb, "Definition: %s\n", c.Definition)
			if len(c.Facts) > 0 {
				sb.WriteString("Verified Facts:\n")
				for _, f := range c.Facts {
					fmt.Fprintf(&sb, "  - %s\n", f)
				}
			}
			if len(c.Distinctions) > 0 {
				sb.WriteString("Distinctions (Do NOT assume / Not to be confused with):\n")
				for _, d := range c.Distinctions {
					fmt.Fprintf(&sb, "  - %s\n", d)
				}
			}
			if c.CorrectedPrior != "" {
				fmt.Fprintf(&sb, "Corrected Preconception: %s\n", c.CorrectedPrior)
			}
			if len(c.SourceIDs) > 0 {
				srcRefs := make([]string, 0, len(c.SourceIDs))
				for _, sid := range c.SourceIDs {
					if src := findResearchSourceByID(state, sid); src != nil {
						srcRefs = append(srcRefs, fmt.Sprintf("[%d] %s (%s)", sid, truncateToolPreview(src.Title, 60), src.Domain))
					} else {
						srcRefs = append(srcRefs, fmt.Sprintf("[%d]", sid))
					}
				}
				fmt.Fprintf(&sb, "Sources: %s\n", strings.Join(srcRefs, "; "))
			}
		}
	}

	if len(sourcePassages) > 0 {
		sb.WriteString("\n=== FETCHED SOURCE PASSAGES ===\n")
		for _, sp := range sourcePassages {
			fmt.Fprintf(&sb, "\n[%d] %s (%s)\n%s\n", sp.srcID, sp.title, sp.domain, sp.passage)
		}
	}

	if len(conceptHits) == 0 && len(sourcePassages) > 0 && scope != "sources" {
		fmt.Fprintf(&sb, "\n[CONCEPT GAP]: Found primary source passages above, but no verified Concept Card exists yet for %q. Call 'research_save_concept' citing the fetched source ID(s) to lock in the verified definition for fast reuse.", query)
	}

	return strings.TrimSpace(sb.String())
}

func formatVerifiedConceptGlossaryForCheckpoint(concepts []researchConcept, maxItems int) string {
	if len(concepts) == 0 || maxItems <= 0 {
		return ""
	}
	ordered := make([]researchConcept, len(concepts))
	copy(ordered, concepts)
	// Sort most recently updated first; preserve reverse slice order on ties.
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].UpdatedAt != ordered[j].UpdatedAt {
			return ordered[i].UpdatedAt > ordered[j].UpdatedAt
		}
		return false
	})
	if len(ordered) > maxItems {
		ordered = ordered[:maxItems]
	}
	var sb strings.Builder
	for _, c := range ordered {
		sb.WriteString("- **")
		sb.WriteString(c.Term)
		sb.WriteString("**")
		if len(c.Aliases) > 0 {
			shown := c.Aliases
			if len(shown) > 3 {
				shown = shown[:3]
			}
			fmt.Fprintf(&sb, " (aka %s)", strings.Join(shown, ", "))
		}
		fmt.Fprintf(&sb, ": %s", truncateRunes(strings.TrimSpace(c.Definition), 220))
		if len(c.Distinctions) > 0 {
			fmt.Fprintf(&sb, " | Distinctions: %s", truncateRunes(strings.TrimSpace(c.Distinctions[0]), 140))
		}
		if len(c.SourceIDs) > 0 {
			nums := make([]string, len(c.SourceIDs))
			for i, id := range c.SourceIDs {
				nums[i] = fmt.Sprintf("%d", id)
			}
			fmt.Fprintf(&sb, " | Sources: [%s]", strings.Join(nums, ", "))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func resolveSafeArtifactWorkspaceDir(rawTS string) (string, error) {
	artifactDir, err := resolveArtifactDirUnderRoot(rawTS)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", os.ErrNotExist
		}
		return "", errors.New("invalid artifact_ts")
	}
	stateFile := filepath.Join(artifactDir, deepResearchStateRelPath)
	if stInfo, err := os.Stat(stateFile); err != nil || stInfo.IsDir() {
		return "", errors.New("research state not found for this artifact")
	}
	return artifactDir, nil
}

func formatConceptForRAGContent(c researchConcept, sources []researchSource) string {
	srcMap := make(map[int]researchSource, len(sources))
	for _, src := range sources {
		srcMap[src.ID] = src
	}
	var sb strings.Builder
	if c.Category != "" {
		fmt.Fprintf(&sb, "Category: %s\n\n", c.Category)
	}
	sb.WriteString(strings.TrimSpace(c.Definition))
	if len(c.Facts) > 0 {
		sb.WriteString("\n\nVerified Facts:\n")
		for _, f := range c.Facts {
			fmt.Fprintf(&sb, "- %s\n", f)
		}
	}
	if len(c.Distinctions) > 0 {
		sb.WriteString("\nDistinctions:\n")
		for _, d := range c.Distinctions {
			fmt.Fprintf(&sb, "- %s\n", d)
		}
	}
	if c.CorrectedPrior != "" {
		fmt.Fprintf(&sb, "\nCorrected Prior Assumption: %s\n", c.CorrectedPrior)
	}
	if len(c.SourceIDs) > 0 {
		sb.WriteString("\nVerified Sources:\n")
		for _, sid := range c.SourceIDs {
			if src, ok := srcMap[sid]; ok {
				fmt.Fprintf(&sb, "- [%d] %s (%s)\n", sid, src.Title, src.URL)
			} else {
				fmt.Fprintf(&sb, "- [%d]\n", sid)
			}
		}
	}
	return truncateRunes(strings.TrimSpace(sb.String()), ragMaxContentLen)
}

func (s *Server) handleExportResearchRAG(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, ragMaxBody)
	var body struct {
		ArtifactTS     string `json:"artifact_ts"`
		Name           string `json:"name"`
		EmbeddingModel string `json:"embedding_model"`
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&body); err != nil {
		var mbErr *http.MaxBytesError
		if errors.As(err, &mbErr) {
			writeError(w, http.StatusRequestEntityTooLarge, errors.New("request body too large"))
			return
		}
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid body: %w", err))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, errors.New("invalid body: trailing data"))
		return
	}

	artifactDir, err := resolveSafeArtifactWorkspaceDir(body.ArtifactTS)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, errors.New("research artifact not found"))
			return
		}
		writeError(w, http.StatusBadRequest, err)
		return
	}

	state := loadResearchState(artifactDir)
	if len(state.Concepts) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("no verified concepts found in this research workspace"))
		return
	}
	if len(state.Concepts) > ragMaxEntries {
		writeError(w, http.StatusBadRequest, fmt.Errorf("concept count %d exceeds maximum %d entries per base", len(state.Concepts), ragMaxEntries))
		return
	}

	dir, defaultModel := s.ragConfigSnapshot()
	modelName := strings.TrimSpace(body.EmbeddingModel)
	if modelName == "" {
		modelName = defaultModel
	}
	if modelName == "" {
		writeError(w, http.StatusBadRequest, errors.New("no embedding model configured; set a default embedding model in Settings"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), ragCreateTimeout)
	defer cancel()
	unlock, lockErr := s.lockRAGWrite(ctx)
	if lockErr != nil {
		writeError(w, http.StatusRequestTimeout, errors.New("rag write is busy"))
		return
	}
	defer unlock()

	models, err := s.ollama.List(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("could not list models: %w", err))
		return
	}
	installed, ok := findInstalledModel(models, modelName)
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Errorf("embedding model %q is not installed", modelName))
		return
	}
	show, err := s.ollama.Show(ctx, installed.Name)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("could not inspect model %q: %w", installed.Name, err))
		return
	}
	if !hasCapability(ragModelCaps(show), "embedding") {
		writeError(w, http.StatusBadRequest, fmt.Errorf("model %q does not report the embedding capability", installed.Name))
		return
	}

	baseName := strings.TrimSpace(body.Name)
	if baseName == "" {
		baseName = strings.TrimSpace(state.PortalTitle)
		if baseName == "" {
			baseName = "Deep Research Concepts"
		} else {
			baseName = baseName + " — Verified Concepts"
		}
	}
	baseName = truncateRunes(baseName, ragMaxNameLen)

	desc := fmt.Sprintf("Verified concept glossary exported from Deep Research (%d concepts, %d sources)",
		len(state.Concepts), len(state.Sources))
	desc = truncateRunes(desc, ragMaxDescLen)

	now := time.Now().Unix()
	entries := make([]rag.Entry, 0, len(state.Concepts))
	dims := 0
	for i, c := range state.Concepts {
		term := strings.TrimSpace(truncateRunes(c.Term, ragMaxTermLen))
		if term == "" {
			continue
		}
		aliases, normErr := rag.NormalizeAliases(c.Aliases)
		if normErr != nil {
			aliases = []string{}
		}
		content := formatConceptForRAGContent(c, state.Sources)
		embedText := ragEmbedText(term, content, aliases...)
		resp, err := s.ollama.Embed(ctx, installed.Name, embedText)
		if err != nil {
			if ctx.Err() != nil {
				writeError(w, http.StatusGatewayTimeout, errors.New("embedding timed out or was cancelled"))
				return
			}
			writeError(w, http.StatusBadGateway, fmt.Errorf("embedding concept %d (%s) failed: %w", i+1, term, err))
			return
		}
		vec := resp.Embedding
		if len(vec) == 0 {
			writeError(w, http.StatusBadGateway, fmt.Errorf("embedding concept %d (%s) returned an empty vector", i+1, term))
			return
		}
		for _, f := range vec {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				writeError(w, http.StatusBadGateway, fmt.Errorf("embedding concept %d (%s) returned a non-finite vector", i+1, term))
				return
			}
		}
		if dims == 0 {
			dims = len(vec)
		} else if len(vec) != dims {
			writeError(w, http.StatusBadGateway, fmt.Errorf("concept %d (%s) embedding has %d dims, want %d", i+1, term, len(vec), dims))
			return
		}
		entries = append(entries, rag.Entry{
			Term:      term,
			Content:   content,
			InputMode: "combined",
			Aliases:   aliases,
			CreatedAt: now,
			UpdatedAt: now,
			Embedding: vec,
		})
	}
	if len(entries) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("no valid concepts available for export"))
		return
	}

	metaIn := rag.Meta{
		Name:            baseName,
		Description:     desc,
		EmbeddingModel:  installed.Name,
		EmbeddingDigest: installed.Digest,
		Dimensions:      dims,
	}
	meta, filename, err := rag.Create(ctx, dir, metaIn, entries)
	if err != nil {
		if ctx.Err() != nil {
			writeError(w, http.StatusGatewayTimeout, errors.New("embedding timed out or was cancelled"))
			return
		}
		writeError(w, http.StatusInternalServerError, fmt.Errorf("could not write rag base: %w", err))
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"filename":        filename,
		"name":            meta.Name,
		"description":     meta.Description,
		"entries":         len(entries),
		"embedding_model": meta.EmbeddingModel,
		"dimensions":      meta.Dimensions,
	})
}
