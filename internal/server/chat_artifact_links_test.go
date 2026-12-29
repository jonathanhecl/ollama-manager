package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gense/ollama-manager/internal/config"
)

func artifactTestDir(t *testing.T, ref, meta string) string {
	t.Helper()
	parts := append([]string{artifactRootDir}, strings.Split(ref, "/")...)
	dir := filepath.Join(parts...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html><title>Test</title></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if meta != "" {
		if err := os.WriteFile(filepath.Join(dir, ".artifact.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func addSessionArtifactRef(st *chatSessionStore, sess *ChatSession, ref string) {
	st.mu.Lock()
	sess.Messages = append(sess.Messages, SessionMessage{
		Role:        "assistant",
		ArtifactTS:  ref,
		ArtifactNm:  "Test",
		ArtifactURL: "/api/artifacts/" + ref + "/",
	})
	st.mu.Unlock()
	st.flush(sess.ID)
}

func useScratchArtifactsDir(t *testing.T) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
}

func TestDeleteChatSessionRemovesLinkedArtifact(t *testing.T) {
	useScratchArtifactsDir(t)
	st := newTestSessionStore(t)
	enabled := true
	srv := &Server{
		cfg:          &config.Config{ChatSessions: config.ChatSessionsConfig{Enabled: &enabled}},
		chatSessions: st,
	}
	sess := st.Create("m", defaultSessionSettings())
	ref := "digest-a/2026-12-22_20-06-33"
	dir := artifactTestDir(t, ref, `{"name":"Loaded artifact","description":"old"}`)
	addSessionArtifactRef(st, sess, ref)

	req := httptest.NewRequest(http.MethodDelete, "/api/chat/sessions/"+sess.ID, nil)
	req.SetPathValue("id", sess.ID)
	rec := httptest.NewRecorder()
	srv.handleChatSessionDelete(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("artifact directory should be gone after session delete, err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(artifactRootDir, "digest-a")); !os.IsNotExist(err) {
		t.Fatalf("empty digest folder should be removed, err = %v", err)
	}
}

func TestDeleteChatSessionPreservesSharedOrForeignArtifacts(t *testing.T) {
	useScratchArtifactsDir(t)
	st := newTestSessionStore(t)

	// Two sessions reference the same artifact. Deleting either one keeps it
	// alive until the last reference is gone.
	ref := "digest-b/2026-12-22_20-00-00"
	owner := st.Create("m", defaultSessionSettings())
	loader := st.Create("m", defaultSessionSettings())
	dir := artifactTestDir(t, ref, `{"name":"Shared","session_id":"`+owner.ID+`"}`)
	addSessionArtifactRef(st, owner, ref)
	addSessionArtifactRef(st, loader, ref)

	if !st.Delete(loader.ID) {
		t.Fatal("delete loader failed")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("shared artifact must survive while another session references it: %v", err)
	}
	if !st.Delete(owner.ID) {
		t.Fatal("delete owner failed")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("last session delete should remove artifact, err = %v", err)
	}

	// A session referencing an artifact created by a different session must not
	// delete that other session's workspace.
	foreignRef := "digest-c/2026-12-22_21-00-00"
	foreignDir := artifactTestDir(t, foreignRef, `{"name":"Foreign","session_id":"someone-else"}`)
	borrower := st.Create("m", defaultSessionSettings())
	addSessionArtifactRef(st, borrower, foreignRef)
	if !st.Delete(borrower.ID) {
		t.Fatal("delete borrower failed")
	}
	if _, err := os.Stat(foreignDir); err != nil {
		t.Fatalf("foreign-owned artifact must be preserved: %v", err)
	}
}

func TestDeleteChatSessionUsesMetadataOwnerWithoutTranscriptRef(t *testing.T) {
	useScratchArtifactsDir(t)
	st := newTestSessionStore(t)
	sess := st.Create("m", defaultSessionSettings())
	ref := "digest-d/2026-12-22_22-00-00"
	dir := artifactTestDir(t, ref, `{"name":"Owned","session_id":"`+sess.ID+`"}`)

	if !st.Delete(sess.ID) {
		t.Fatal("delete failed")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("artifact linked only by metadata owner should be removed, err = %v", err)
	}
}

func TestEnsureArtifactPreviewMetadataLinksSession(t *testing.T) {
	useScratchArtifactsDir(t)
	dir := filepath.Join(artifactRootDir, "digest-e", "2026-12-22_23-00-00")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html><title>My Dashboard</title></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if name := ensureArtifactPreviewMetadata(dir, "session-1"); name != "My Dashboard" {
		t.Fatalf("name = %q", name)
	}
	if owner := artifactOwnerForDir(dir); owner != "session-1" {
		t.Fatalf("owner = %q, want session-1", owner)
	}
	// Reloading the artifact into another session must not steal ownership.
	if name := ensureArtifactPreviewMetadata(dir, "session-2"); name != "My Dashboard" {
		t.Fatalf("name = %q", name)
	}
	if owner := artifactOwnerForDir(dir); owner != "session-1" {
		t.Fatalf("owner changed to %q, want session-1", owner)
	}
}
