package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"

	"github.com/gense/ollama-manager/internal/ollama"
)

const (
	chatLoopDoneReason     = "loop_detected"
	chatLoopMinPeriodRunes = 24
	chatLoopMaxPeriodRunes = 512
	chatLoopMinSpanRunes   = 600
	chatLoopMinCycles      = 6
)

var errChatLoopDetected = errors.New("chat loop detected")

// chatLoopMatch describes the periodic suffix that triggered the guard.
type chatLoopMatch struct {
	periodRunes int
	cycles      int
	spanRunes   int
}

func (m chatLoopMatch) String() string {
	return fmt.Sprintf("periodic repetition at end of output (period=%d runes, cycles=%d, span=%d runes)",
		m.periodRunes, m.cycles, m.spanRunes)
}

// chatLoopDetector watches one output channel (thinking or content) for an
// exact periodic suffix. It only trips while the repetition is still at the
// live end of the stream, so repeated lines earlier in a valid answer do not
// cause a false stop. Text is lowercased and whitespace-collapsed first.
type chatLoopDetector struct {
	minPeriod int
	maxPeriod int
	minSpan   int
	minCycles int

	buf       []rune
	runLen    []int
	started   bool
	lastSpace bool
	looped    bool
	match     chatLoopMatch
}

func newChatLoopDetector() *chatLoopDetector {
	return &chatLoopDetector{
		minPeriod: chatLoopMinPeriodRunes,
		maxPeriod: chatLoopMaxPeriodRunes,
		minSpan:   chatLoopMinSpanRunes,
		minCycles: chatLoopMinCycles,
		runLen:    make([]int, chatLoopMaxPeriodRunes+1),
	}
}

// Observe appends streamed text and reports once a repetitive suffix is
// established. Chunk boundaries do not change the result.
func (d *chatLoopDetector) Observe(text string) (chatLoopMatch, bool) {
	if d.looped {
		return d.match, true
	}
	for _, r := range text {
		if unicode.IsSpace(r) {
			if !d.started || d.lastSpace {
				continue
			}
			d.lastSpace = true
			r = ' '
		} else {
			d.started = true
			d.lastSpace = false
			r = unicode.ToLower(r)
		}
		d.appendRune(r)
		if d.looped {
			return d.match, true
		}
	}
	return chatLoopMatch{}, false
}

func (d *chatLoopDetector) appendRune(r rune) {
	n := len(d.buf)
	candidate := false
	for p := d.minPeriod; p <= d.maxPeriod; p++ {
		if n >= p && d.buf[n-p] == r {
			d.runLen[p]++
		} else {
			d.runLen[p] = 0
		}
		if d.runLen[p]+p >= d.minSpan && d.runLen[p] >= (d.minCycles-1)*p {
			candidate = true
		}
	}

	d.buf = append(d.buf, r)
	if len(d.buf) > d.maxPeriod {
		copy(d.buf, d.buf[len(d.buf)-d.maxPeriod:])
		d.buf = d.buf[:d.maxPeriod]
	}
	if !candidate {
		return
	}

	for p := d.minPeriod; p <= d.maxPeriod; p++ {
		span := d.runLen[p] + p
		if span < d.minSpan || span < d.minCycles*p {
			continue
		}
		if !d.periodHasMeaningfulContent(p) {
			continue
		}
		d.looped = true
		d.match = chatLoopMatch{
			periodRunes: p,
			cycles:      span / p,
			spanRunes:   span,
		}
		return
	}
}

// periodHasMeaningfulContent rejects separators, table borders, markup-only
// cycles and repeated single characters that can legitimately repeat.
func (d *chatLoopDetector) periodHasMeaningfulContent(period int) bool {
	if period <= 0 || len(d.buf) < period {
		return false
	}
	periodRunes := d.buf[len(d.buf)-period:]
	alnum := 0
	distinct := make(map[rune]struct{}, 4)
	for _, r := range periodRunes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			alnum++
			distinct[r] = struct{}{}
		}
	}
	minAlnum := period / 3
	if minAlnum < 8 {
		minAlnum = 8
	}
	return alnum >= minAlnum && len(distinct) >= 4
}

// chatWithModelGuarded wraps chatWithModel with an automatic loop guard for
// live chat. When an exact repetitive suffix takes over the stream it aborts
// the upstream request and emits a synthetic final chunk with done_reason
// "loop_detected" so the normal done/stats path can run without an error.
func (s *Server) chatWithModelGuarded(ctx context.Context, req ollama.ChatRequest, onChunk func(ollama.ChatChunk) error) (bool, error) {
	startedAt := time.Now()
	thinkingDetector := newChatLoopDetector()
	contentDetector := newChatLoopDetector()
	var observedThinking strings.Builder
	var observedContent strings.Builder
	var match chatLoopMatch
	source := ""

	err := s.chatWithModel(ctx, req, func(chunk ollama.ChatChunk) error {
		if onChunk != nil {
			if err := onChunk(chunk); err != nil {
				return err
			}
		}
		if chunk.Done {
			return nil
		}
		if chunk.Message.Thinking != "" {
			observedThinking.WriteString(chunk.Message.Thinking)
			if m, ok := thinkingDetector.Observe(chunk.Message.Thinking); ok {
				match = m
				source = "thinking"
				return errChatLoopDetected
			}
		}
		if chunk.Message.Content != "" {
			observedContent.WriteString(chunk.Message.Content)
			if m, ok := contentDetector.Observe(chunk.Message.Content); ok {
				match = m
				source = "content"
				return errChatLoopDetected
			}
		}
		return nil
	})

	if errors.Is(err, errChatLoopDetected) {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		elapsed := time.Since(startedAt)
		log.Printf("[chat] model=%s loop_detected in %s: %s", req.Model, source, match.String())
		if onChunk != nil {
			final := ollama.ChatChunk{
				Model:         req.Model,
				Done:          true,
				DoneReason:    chatLoopDoneReason,
				EvalCount:     estimateTextTokens(observedContent.String() + "\n" + observedThinking.String()),
				EvalDuration:  elapsed.Nanoseconds(),
				TotalDuration: elapsed.Nanoseconds(),
				Message:       ollama.ChatMessage{Role: "assistant"},
			}
			if cbErr := onChunk(final); cbErr != nil {
				return true, cbErr
			}
		}
		return true, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, err
	}
	return false, nil
}
