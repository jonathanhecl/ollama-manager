package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/gense/ollama-manager/internal/jobs"
)

// handleEvents multiplexes every live feed the browser needs (job queue, chat
// session badges, and the open session's stream) over a single SSE connection.
//
// Browsers cap HTTP/1.1 connections per origin (six in Chrome). A tab used to
// open one EventSource for jobs, one for chat badges and a third for the open
// session; with a couple of tabs open the pool filled up and ordinary fetches
// (like opening a session) stayed queued forever with no error. One connection
// per tab keeps that from happening.
//
// The optional ?session=<id> query selects the chat session whose live stream
// this connection tails. Changing session reconnects the stream with the new
// id, which also keeps the server's watcher count accurate.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("streaming not supported"))
		return
	}
	writeSSEHeaders(w)
	send := func(event string, payload any) {
		buf, err := json.Marshal(payload)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\n", event)
		fmt.Fprintf(w, "data: %s\n\n", buf)
		flusher.Flush()
	}

	// Subscribe before sending snapshots so nothing produced in between is lost.
	jobsCh, cancelJobs := s.jobs.Subscribe()
	defer cancelJobs()
	chatCh, cancelChat := s.chatSessions.Subscribe()
	defer cancelChat()

	watchedID := r.URL.Query().Get("session")
	if watchedID != "" {
		sess := s.chatSessions.Get(watchedID)
		if sess != nil {
			s.chatSessions.AddWatcher(watchedID)
			defer s.chatSessions.RemoveWatcher(watchedID)
			// Replay the current turn so a browser that opens a running session
			// catches up even if the session fetch raced the stream handshake.
			s.chatSessions.mu.Lock()
			replay := append([]SessionEvent(nil), sess.Events...)
			s.chatSessions.mu.Unlock()
			for _, ev := range replay {
				send("chat_event", ChatSessionEvent{
					Kind:  chatSessionEventStream,
					ID:    watchedID,
					Seq:   ev.Seq,
					Event: ev.Event,
					Data:  ev.Data,
				})
			}
		} else {
			watchedID = ""
		}
	}

	send("jobs_snapshot", map[string]any{
		"jobs":         s.jobs.List(),
		"queue_paused": s.jobs.IsQueuePaused(),
	})
	send("chat_snapshot", map[string]any{
		"sessions":     s.chatSessions.List(),
		"max_parallel": maxConcurrentChatSessions,
	})

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-jobsCh:
			if !ok {
				jobsCh = nil
				continue
			}
			switch ev.Kind {
			case jobs.EventUpdate:
				send("jobs_update", map[string]any{"job": ev.Job, "queue_paused": s.jobs.IsQueuePaused()})
			case jobs.EventRemove:
				send("jobs_remove", map[string]any{"id": ev.ID, "queue_paused": s.jobs.IsQueuePaused()})
			}
		case ev, ok := <-chatCh:
			if !ok {
				chatCh = nil
				continue
			}
			if ev.Kind == chatSessionEventStream {
				if watchedID == "" || ev.ID != watchedID {
					continue
				}
				send("chat_event", ev)
				continue
			}
			send("chat_session", ev)
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
