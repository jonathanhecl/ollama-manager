package server

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const artifactRootDir = "artifacts"

// artifactMetaPaths lists the metadata filenames an artifact project may carry.
// New artifacts use .artifact.json; artifact.json is the legacy name.
func artifactMetaPaths() []string {
	return []string{".artifact.json", "artifact.json"}
}

// readArtifactMeta reads the first readable metadata object for an artifact
// project and returns it together with the path it came from.
func readArtifactMeta(artifactDir string) (map[string]any, string) {
	for _, name := range artifactMetaPaths() {
		path := filepath.Join(artifactDir, name)
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var meta map[string]any
		if json.Unmarshal(b, &meta) == nil && meta != nil {
			return meta, path
		}
	}
	return nil, ""
}

func writeArtifactMeta(path string, meta map[string]any) {
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, b, 0o644)
}

// artifactOwnerForDir returns the session id that created an artifact project,
// or "" when the project predates session linking or has no metadata.
func artifactOwnerForDir(artifactDir string) string {
	meta, _ := readArtifactMeta(artifactDir)
	if meta == nil {
		return ""
	}
	owner, _ := meta["session_id"].(string)
	return strings.TrimSpace(owner)
}

// setArtifactSessionOwner records the creating session on an artifact project
// without overwriting an owner that is already recorded. An existing metadata
// file keeps its other fields and its name.
func setArtifactSessionOwner(artifactDir, sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if artifactDir == "" || sessionID == "" {
		return
	}
	meta, path := readArtifactMeta(artifactDir)
	if meta == nil {
		meta = map[string]any{}
		path = filepath.Join(artifactDir, ".artifact.json")
	}
	if existing, _ := meta["session_id"].(string); strings.TrimSpace(existing) != "" {
		return
	}
	meta["session_id"] = sessionID
	writeArtifactMeta(path, meta)
}

// sessionArtifactRefs collects every artifact project id referenced by a
// session transcript or queue.
func sessionArtifactRefs(sess *ChatSession) []string {
	if sess == nil {
		return nil
	}
	seen := map[string]bool{}
	var refs []string
	add := func(ts string) {
		clean := strings.Trim(strings.TrimSpace(ts), "/")
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		refs = append(refs, clean)
	}
	for i := range sess.Messages {
		add(sess.Messages[i].ArtifactTS)
	}
	for i := range sess.Queue {
		add(sess.Queue[i].ArtifactTS)
	}
	return refs
}

// remainingArtifactRefsLocked returns artifact project ids still referenced by
// any session other than excludeID. Callers must hold st.mu.
func (st *chatSessionStore) remainingArtifactRefsLocked(excludeID string) map[string]bool {
	out := map[string]bool{}
	for id, sess := range st.sessions {
		if id == excludeID {
			continue
		}
		for _, ref := range sessionArtifactRefs(sess) {
			out[ref] = true
		}
	}
	return out
}

// artifactDirForRelID resolves a project id (digest/date or legacy date) to a
// directory under the artifacts root. Anything that escapes the root is
// rejected so a malformed transcript cannot wipe arbitrary paths.
func artifactDirForRelID(ref string) (string, bool) {
	clean := strings.Trim(strings.TrimSpace(ref), "/")
	if clean == "" || strings.ContainsRune(clean, 0) || strings.Contains(clean, "\\") {
		return "", false
	}
	parts := strings.Split(clean, "/")
	if len(parts) < 1 || len(parts) > 2 {
		return "", false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", false
		}
	}
	rootAbs, err := filepath.Abs(artifactRootDir)
	if err != nil {
		return "", false
	}
	target := filepath.Join(append([]string{artifactRootDir}, parts...)...)
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", false
	}
	if !strings.HasPrefix(targetAbs, rootAbs+string(filepath.Separator)) {
		return "", false
	}
	return target, true
}

func removeArtifactProject(ref string) error {
	dir, ok := artifactDirForRelID(ref)
	if !ok {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	parts := strings.Split(ref, "/")
	if len(parts) == 2 {
		parent := filepath.Join(artifactRootDir, parts[0])
		if entries, err := os.ReadDir(parent); err == nil && len(entries) == 0 {
			_ = os.Remove(parent)
		}
	}
	return nil
}

// artifactProjectsOnDisk enumerates artifact projects in both the current
// layout (artifacts/<digest>/<date>) and the legacy one (artifacts/<date>).
func artifactProjectsOnDisk() []string {
	entries, err := os.ReadDir(artifactRootDir)
	if err != nil {
		return nil
	}
	var refs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		top := filepath.Join(artifactRootDir, e.Name())
		subs, err := os.ReadDir(top)
		if err != nil {
			continue
		}
		// A legacy project stores its files directly under the top folder.
		topIsProject := false
		for _, se := range subs {
			if se.IsDir() {
				continue
			}
			switch se.Name() {
			case ".artifact.json", "artifact.json", "index.html":
				topIsProject = true
			}
		}
		if topIsProject {
			refs = append(refs, e.Name())
			continue
		}
		hasSubdir := false
		for _, se := range subs {
			if se.IsDir() {
				hasSubdir = true
				refs = append(refs, e.Name()+"/"+se.Name())
			}
		}
		if !hasSubdir {
			refs = append(refs, e.Name())
		}
	}
	return refs
}

// cleanupArtifactsForDeletedSession removes artifact projects linked to a
// deleted session. A project is removed when it is owned by that session or
// referenced only by its transcript, and is not still referenced by another
// session. Projects owned by a different session are always preserved.
func cleanupArtifactsForDeletedSession(sessionID string, refs []string, remaining map[string]bool) int {
	sessionID = strings.TrimSpace(sessionID)
	candidates := map[string]bool{}
	for _, ref := range refs {
		candidates[ref] = true
	}
	if sessionID != "" {
		for _, ref := range artifactProjectsOnDisk() {
			dir, ok := artifactDirForRelID(ref)
			if !ok {
				continue
			}
			if artifactOwnerForDir(dir) == sessionID {
				candidates[ref] = true
			}
		}
	}
	deleted := 0
	for ref := range candidates {
		dir, ok := artifactDirForRelID(ref)
		if !ok {
			continue
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		owner := artifactOwnerForDir(dir)
		if owner != "" && owner != sessionID {
			continue
		}
		if remaining[ref] {
			continue
		}
		if err := removeArtifactProject(ref); err != nil {
			log.Printf("[chat-sessions] remove artifact %s: %v", ref, err)
			continue
		}
		deleted++
	}
	if deleted > 0 {
		log.Printf("[chat-sessions] removed %d artifact project(s) linked to session %s", deleted, sessionID)
	}
	return deleted
}
