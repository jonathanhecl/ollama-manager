package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gense/ollama-manager/internal/ollama"
)

const (
	maxArtifactRounds = 30

	largeFileReplaceGuardBytes    = 6000
	largeFileReplaceGuardLines    = 150
	largeFileWriteGuardBytes      = 8000
	largeFileWriteGuardLines      = 180
	patchFileMaxAnchorBytes       = 3000
	patchFileMaxContentBytes      = 4500
	patchFileMaxTotalContentBytes = 12000
)

// artifactBrowserToolNames are the tools that cannot do any work on the server:
// they register a request channel and wait for the artifact preview panel in a
// browser to answer.
var artifactBrowserToolNames = map[string]bool{
	"take_artifact_screenshot": true,
	"eval_artifact_js":         true,
}

// filterArtifactToolDefinitions drops the browser-dependent tools (or keeps
// only them, when keep is true). It leaves every other schema untouched.
func filterArtifactToolDefinitions(tools []any, keep bool) []any {
	out := make([]any, 0, len(tools))
	for _, tool := range tools {
		fn, _ := tool.(map[string]any)["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if artifactBrowserToolNames[name] == keep {
			out = append(out, tool)
		}
	}
	return out
}

// artifactWorkspaceToolDefinitions returns the core agent workspace tools
// (file creation, targeted edits, reading, directory listing, and command
// execution) that are available immediately when Agent Mode is enabled.
func artifactWorkspaceToolDefinitions() []any {
	return []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "write_file",
				"description": "Create a new file or replace a small file in the agent workspace directory. Do NOT use write_file to rewrite large existing files — inspect slices with 'read_file' (start_line/end_line) and edit them strictly by small parts with 'patch_file' or 'append_to_file'.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"path", "content"},
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Relative path inside the workspace (e.g. script.py, notes.md, index.html, src/app.js)",
						},
						"content": map[string]any{
							"type":        "string",
							"description": "Full file content",
						},
						"overwrite": map[string]any{
							"type":        "boolean",
							"description": "Set true only if intentionally replacing an existing large file from scratch",
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "patch_file",
				"description": "Apply one or more small, surgical edits to an existing file (replace, insert_after, insert_before, or delete) by 1-based line numbers or short unique anchors. ALWAYS use this (along with read_file start_line/end_line) when editing medium or large files — never rewrite whole files or send huge blocks.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"path", "edits"},
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Relative path inside the workspace (e.g. index.html, styles.css, app.js)",
						},
						"edits": map[string]any{
							"type":        "array",
							"description": "Ordered or independent non-overlapping surgical hunks to apply atomically to the file",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"action": map[string]any{
										"type":        "string",
										"enum":        []string{"replace", "insert_after", "insert_before", "delete"},
										"description": "Surgical operation to perform (default: 'replace')",
									},
									"line": map[string]any{
										"type":        "integer",
										"description": "1-based single line number shorthand",
									},
									"start_line": map[string]any{
										"type":        "integer",
										"description": "1-based inclusive start line (alternative to anchor)",
									},
									"end_line": map[string]any{
										"type":        "integer",
										"description": "1-based inclusive end line (defaults to start_line)",
									},
									"anchor": map[string]any{
										"type":        "string",
										"description": "Short unique text anchor in the file (alternative to line/start_line)",
									},
									"content": map[string]any{
										"type":        "string",
										"description": "Small replacement or inserted text/code snippet (not needed for 'delete')",
									},
								},
							},
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "replace_in_file",
				"description": "Make a small targeted replacement in a SMALL existing file (<= 150 lines / 6 KB). Do NOT use replace_in_file on large files or with large blocks — for large files, read the relevant slice with read_file(start_line, end_line) and apply small surgical edits by parts using 'patch_file'.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"path", "new_string"},
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Relative path inside the workspace (e.g. index.html, styles.css, main.py)",
						},
						"old_string": map[string]any{
							"type":        "string",
							"description": "Short exact text or code block to replace (optional when start_line is provided)",
						},
						"new_string": map[string]any{
							"type":        "string",
							"description": "Small new text or code block to insert",
						},
						"replace_all": map[string]any{
							"type":        "boolean",
							"description": "If true with old_string, replace all matching occurrences",
						},
						"start_line": map[string]any{
							"type":        "integer",
							"description": "1-based inclusive start line for line-range replacement (alternative to old_string)",
						},
						"end_line": map[string]any{
							"type":        "integer",
							"description": "1-based inclusive end line for line-range replacement (defaults to start_line)",
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "append_to_file",
				"description": "Append text, code, or a new section to the end of an existing file (creating the file if needed) without rewriting previous content. Fast for incrementally building large HTML, CSS, JS, Markdown, or code files.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"path", "content"},
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Relative path inside the workspace (e.g. index.html, notes.md, app.js)",
						},
						"content": map[string]any{
							"type":        "string",
							"description": "Text or code fragment to append to the end of the file",
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": "Read the contents of a file in the agent workspace directory, or a numbered line slice using optional start_line/end_line.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"path"},
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Relative path inside the workspace",
						},
						"start_line": map[string]any{
							"type":        "integer",
							"description": "Optional 1-based line number to start reading from (returns numbered lines)",
						},
						"end_line": map[string]any{
							"type":        "integer",
							"description": "Optional 1-based inclusive end line number",
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "list_dir",
				"description": "List files and directories in the agent workspace directory.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Relative path inside the workspace (default '.')",
						},
					},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "exec",
				"description": "Execute a shell command inside the isolated workspace directory. The working directory (CWD) is already set to the workspace root ('.'). Never use cd or reference absolute host paths.",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"command"},
					"properties": map[string]any{
						"command": map[string]any{
							"type":        "string",
							"description": "Shell command to run directly in the workspace root directory (e.g. 'ls', 'python3 script.py', 'npm test'). Do not use cd.",
						},
					},
				},
			},
		},
	}
}

// artifactInitToolDefinition returns the create_artifact schema used to explicitly
// name and open a live web artifact preview panel.
func artifactInitToolDefinition() map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "create_artifact",
			"description": "Initialize and open a named live web preview panel for an HTML/CSS/JS artifact. Call this only when building an interactive web page, dashboard, game, animation, or visualization that needs a live preview — NOT for scripts, CLI commands, or general workspace files.",
			"parameters": map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"name": map[string]any{
						"type":        "string",
						"description": "Display name for the web artifact",
					},
					"description": map[string]any{
						"type":        "string",
						"description": "Short description of what the web artifact does",
					},
				},
			},
		},
	}
}

// artifactPreviewToolDefinitions returns tools for inspecting an active HTML artifact preview.
func artifactPreviewToolDefinitions(hasVision bool) []any {
	tools := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "get_artifact_console",
				"description": "Retrieve the console logs, outputs, and javascript runtime errors captured from the active artifact preview. Use this to verify your code execution or debug runtime issues if the user reports that the app is blank, not working, or has errors.",
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "eval_artifact_js",
				"description": "Execute JavaScript directly inside the live artifact preview iframe. Use this to interact with UI elements (click buttons, fill input fields, submit forms, trigger events) or inspect live DOM state, values, and test interactive user flows.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"code": map[string]any{
							"type":        "string",
							"description": "JavaScript code or expression to run in the iframe context. Supports async/await, 'return <value>', direct expressions, and DOM APIs like document.querySelector.",
						},
					},
					"required": []string{"code"},
				},
			},
		},
	}
	if hasVision {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "take_artifact_screenshot",
				"description": "Capture a visual screenshot of the current rendered artifact web page from the user's live browser preview. Use this to inspect the UI, visual layout, color contrast, styling, element positioning, and see what the user is seeing.",
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				},
			},
		})
	}
	return tools
}

// artifactOperationalToolDefinitions returns all filesystem, execution, preview,
// and vision tool schemas.
func artifactOperationalToolDefinitions(hasVision bool) []any {
	tools := artifactWorkspaceToolDefinitions()
	return append(tools, artifactPreviewToolDefinitions(hasVision)...)
}

// artifactSystemPrompt returns the system prompt injected when Agent Mode is enabled for a new workspace.
func artifactSystemPrompt(hasVision bool) string {
	visionNote := ""
	if hasVision {
		visionNote = "\n- 'take_artifact_screenshot': Capture a visual screenshot of the rendered web page in the user's browser to inspect UI, layout, styling, and visual rendering."
	}
	return `You are an autonomous Agent Mode assistant operating inside an isolated per-session workspace directory ('.').
You already have direct access to workspace agent tools:
- 'write_file': Create a new file (or replace a small file). Do NOT use 'write_file' to rewrite large existing files.
- 'patch_file': Surgical multi-hunk edit tool ('replace', 'insert_after', 'insert_before', 'delete') by 1-based line numbers or short unique anchors. ALWAYS use this for editing existing files by small parts.
- 'replace_in_file': Quick single-hunk edit for SMALL files ONLY (<= 150 lines / 6 KB). NEVER use 'replace_in_file' on large files or with large blocks — use 'patch_file' instead.
- 'append_to_file': Append code/HTML/text to the end of a file incrementally without rewriting earlier sections.
- 'read_file': Read an existing file (ALWAYS use 'start_line'/'end_line' for numbered slices on medium/large files).
- 'list_dir': List files and subdirectories inside the workspace (default '.').
- 'exec': Run shell commands directly inside the workspace root directory (CWD is already '.'). Never use 'cd' with absolute host paths.
- 'create_artifact': Optionally initialize and name a live web preview panel when building an HTML/CSS/JS web artifact.

HOW TO CHOOSE YOUR WORKFLOW:
1. **General Agent Tasks & Surgical Incremental Editing**: For existing files, NEVER use 'replace_in_file' on large files or with large blocks, and NEVER rewrite large existing files with 'write_file'. Always inspect only the needed lines with 'read_file(start_line, end_line)' and edit strictly by small parts using 'patch_file' (or 'append_to_file' to add new sections). Do NOT call 'create_artifact' unless building a web UI/page that should open a browser preview panel.
2. **Live Web Artifacts (web apps, dashboards, games, animations, HTML visualizations)**: Call 'create_artifact' with 'name' and 'description' to open the preview panel, then write 'index.html' (or build large pages modularly with 'write_file' + 'append_to_file' / 'patch_file'). Once a web artifact preview is active, preview inspection tools ('get_artifact_console', 'eval_artifact_js'` + visionNote + `) become available. Keep web artifacts self-contained (inline CSS/JS or CDN libraries).
3. **Ordinary Conversation (greetings, simple questions, explanations, planning before editing)**: Respond directly in chat without calling tools unless they add clear value. Never create workspace files unnecessarily when the user is just asking a question.

ISOLATED WORKSPACE ENVIRONMENT:
1. Treat this workspace directory as your complete root workspace ('.').
2. The current working directory (CWD) for all tools and shell commands ('exec') is ALREADY this workspace directory.
3. NEVER use 'cd' with absolute host paths and NEVER reference host paths (e.g. /Users/..., /home/..., C:\...).
4. All file paths MUST be relative to the workspace root (e.g. 'main.py', 'data/out.json', 'index.html').

UI/CONVERSATION RULES:
1. Do NOT repeat or dump large file contents in chat after writing/editing them via tools.
2. Report clearly what commands you executed, files you created/edited, and observed outputs or results.`
}

// artifactExistingSystemPrompt returns the system prompt injected when continuing in an existing Agent Mode workspace.
func artifactExistingSystemPrompt(hasVision bool, hasPreview bool) string {
	previewNote := "If you create an 'index.html' (or call 'create_artifact'), the live web preview panel will open automatically."
	previewTools := ""
	if hasPreview {
		visionLine := ""
		if hasVision {
			visionLine = "\n- 'take_artifact_screenshot': Capture a visual screenshot of the rendered preview in the user's browser to inspect UI, visual layout, styling, and colors."
		}
		previewNote = "A live web artifact preview is active; any changes to web files will refresh it."
		previewTools = "\n- 'get_artifact_console': Retrieve the console logs, outputs, and javascript runtime errors from the active preview.\n- 'eval_artifact_js': Execute JavaScript directly in the rendered preview iframe to interact with the UI (click, input, submit) or inspect DOM state." + visionLine
	}
	return `You are an autonomous Agent Mode assistant continuing in an ACTIVE isolated workspace directory ('.').
All workspace tools are ALREADY AVAILABLE for you to use:
- 'write_file': Create a new file or replace a small file. Do NOT use 'write_file' to rewrite large existing files.
- 'patch_file': Surgical multi-hunk edit tool ('replace', 'insert_after', 'insert_before', 'delete') by 1-based line numbers or short unique anchors. ALWAYS use this to modify existing files strictly by small parts. Required arguments: 'path', 'edits'.
- 'replace_in_file': Quick single-hunk edit for SMALL files ONLY (<= 150 lines / 6 KB). NEVER use 'replace_in_file' on large files or with large blocks — use 'patch_file' instead.
- 'append_to_file': Append content incrementally to the end of a file. Required arguments: 'path', 'content'.
- 'read_file': Read a file (ALWAYS use 'start_line'/'end_line' for numbered line slices on medium/large files). Required argument: 'path'.
- 'list_dir': List files and folders in a directory. Optional argument: 'path' (default '.').
- 'exec': Run a shell command in the workspace directory. The CWD is already the workspace root. Do not use cd or absolute host paths. Required argument: 'command'.` + previewTools + `

ISOLATED WORKSPACE ENVIRONMENT:
1. Treat this workspace directory as your complete root workspace ('.').
2. The current working directory (CWD) for all tools and shell commands ('exec') is ALREADY this workspace directory.
3. NEVER use 'cd' with absolute host paths and NEVER reference host paths (e.g. /Users/..., /home/..., C:\...).
4. All file paths MUST be relative to the workspace root.

WORKFLOW:
1. NEVER use 'replace_in_file' on large files or with large blocks, and NEVER rewrite large existing files with 'write_file'. Always inspect only the needed lines with 'read_file(start_line, end_line)' and apply small surgical edits by parts with 'patch_file' (or 'append_to_file' to add new sections).
2. ` + previewNote + `
3. Not every message requires a tool call. If the user is just chatting or asking a question that needs no workspace action, answer directly in chat.`
}

// buildArtifactSystemPrompt returns the system prompt, including a listing of
// existing files when continuing in a previously created workspace.
func buildArtifactSystemPrompt(artifactDir string, hasVision bool) string {
	if artifactDir == "" {
		return artifactSystemPrompt(hasVision)
	}
	hasPreview := hasArtifactPreview(artifactDir)
	entries, err := os.ReadDir(artifactDir)
	if err != nil {
		return artifactExistingSystemPrompt(hasVision, hasPreview)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			files = append(files, e.Name()+"/")
		} else {
			if e.Name() == "prompt.txt" {
				continue
			}
			files = append(files, e.Name())
		}
	}
	if len(files) == 0 {
		return artifactExistingSystemPrompt(hasVision, hasPreview)
	}
	return artifactExistingSystemPrompt(hasVision, hasPreview) + "\n\n" + fmt.Sprintf(
		"The following files are already present in the active workspace:\n  %s\n"+
			"Use read_file (with start_line/end_line for large files) to inspect relevant lines before editing, and apply small surgical edits with patch_file (do NOT use replace_in_file or write_file to rewrite large files).",
		strings.Join(files, "\n  "))
}

var reHTMLTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

func hasArtifactPreview(artifactDir string) bool {
	if strings.TrimSpace(artifactDir) == "" {
		return false
	}
	if info, err := os.Stat(filepath.Join(artifactDir, "index.html")); err == nil && !info.IsDir() {
		return true
	}
	if info, err := os.Stat(filepath.Join(artifactDir, ".artifact.json")); err == nil && !info.IsDir() {
		return true
	}
	return false
}

// ensureArtifactPreviewMetadata returns the artifact display name for an
// active preview, reading .artifact.json if present or creating it from the
// HTML <title> (falling back to "Artifact") when index.html was written directly.
func ensureArtifactPreviewMetadata(artifactDir, sessionID string) string {
	meta, metaPath := readArtifactMeta(artifactDir)
	if meta != nil {
		if existingName, _ := meta["name"].(string); strings.TrimSpace(existingName) != "" {
			setArtifactSessionOwner(artifactDir, sessionID)
			return strings.TrimSpace(existingName)
		}
	}
	name := ""
	if b, err := os.ReadFile(filepath.Join(artifactDir, "index.html")); err == nil {
		if m := reHTMLTitle.FindStringSubmatch(string(b)); len(m) > 1 {
			candidate := strings.TrimSpace(html.UnescapeString(m[1]))
			candidate = strings.Join(strings.Fields(candidate), " ")
			if candidate != "" {
				name = truncateToolPreview(candidate, 80)
			}
		}
	}
	if name == "" {
		name = "Artifact"
	}
	out := map[string]any{
		"name":        name,
		"description": "",
		"created_at":  time.Now().UTC().Format(time.RFC3339),
	}
	if meta != nil {
		for k, v := range meta {
			if _, ok := out[k]; !ok {
				out[k] = v
			}
		}
	}
	if owner := artifactOwnerForDir(artifactDir); owner != "" {
		out["session_id"] = owner
	} else if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
		out["session_id"] = sessionID
	}
	if metaPath == "" {
		metaPath = filepath.Join(artifactDir, ".artifact.json")
	}
	writeArtifactMeta(metaPath, out)
	return name
}

func truncateToolPreview(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(trimmed) > maxRunes {
		return string([]rune(trimmed)[:maxRunes]) + "…"
	}
	return trimmed
}

// artifactToolStartPayload builds the SSE "tool start" payload for artifact tools.
func artifactToolStartPayload(name string, args json.RawMessage) map[string]any {
	p := map[string]any{"phase": "start", "name": name}
	m := parseToolArgs(args)
	switch name {
	case "patch_file":
		if path, _ := m["path"].(string); strings.TrimSpace(path) != "" {
			p["path"] = path
		}
		if edits, ok := m["edits"].([]any); ok && len(edits) > 0 {
			p["description"] = fmt.Sprintf("%d edit(s)", len(edits))
		}
	case "write_file", "replace_in_file", "append_to_file":
		if path, _ := m["path"].(string); strings.TrimSpace(path) != "" {
			p["path"] = path
		}
	case "read_file":
		if path, _ := m["path"].(string); strings.TrimSpace(path) != "" {
			p["path"] = path
		}
	case "list_dir":
		if path, _ := m["path"].(string); strings.TrimSpace(path) != "" {
			p["path"] = path
		} else {
			p["path"] = "."
		}
	case "exec":
		if cmd, _ := m["command"].(string); strings.TrimSpace(cmd) != "" {
			p["command"] = truncateToolPreview(cmd, 120)
		}
	case "eval_artifact_js":
		if code, _ := m["code"].(string); strings.TrimSpace(code) != "" {
			p["code"] = truncateToolPreview(code, 120)
		}
	case "create_artifact":
		if n, _ := m["name"].(string); n != "" {
			p["artifact_name"] = n
		}
		if d, _ := m["description"].(string); d != "" {
			p["description"] = d
		}
	}
	return p
}

func resolveArtifactSafePath(artifactDir, userPath string) (string, error) {
	if strings.TrimSpace(artifactDir) == "" {
		return "", errors.New("workspace not initialized")
	}
	clean := strings.TrimSpace(userPath)
	if clean == "" {
		return "", errors.New("missing path")
	}
	clean = strings.TrimPrefix(clean, "/")
	clean = strings.TrimPrefix(clean, "\\")
	full := filepath.Join(artifactDir, filepath.Clean(clean))
	if !isPathSafe(artifactDir, full) {
		return "", errors.New("path escapes project directory")
	}
	return full, nil
}

func countContentLines(content string) int {
	if content == "" {
		return 0
	}
	trimmed := strings.TrimSuffix(content, "\n")
	if trimmed == "" {
		return 1
	}
	return len(strings.Split(trimmed, "\n"))
}

type patchLineSpan struct {
	start     int
	end       int
	endWithNL int
}

type surgicalPatchSpan struct {
	startByte int
	endByte   int
	rep       string
	origIdx   int
}

func computePatchLineSpans(content string) []patchLineSpan {
	if content == "" {
		return nil
	}
	var spans []patchLineSpan
	lineStart := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '\n' {
			spans = append(spans, patchLineSpan{
				start:     lineStart,
				end:       i,
				endWithNL: i + 1,
			})
			lineStart = i + 1
		}
	}
	if lineStart < len(content) {
		spans = append(spans, patchLineSpan{
			start:     lineStart,
			end:       len(content),
			endWithNL: len(content),
		})
	}
	return spans
}

func applySurgicalPatch(path, content string, rawEdits []any) (string, int, error) {
	if len(rawEdits) == 0 {
		return "", 0, errors.New("patch_file requires a non-empty 'edits' array")
	}
	lineSpans := computePatchLineSpans(content)
	spans := make([]surgicalPatchSpan, 0, len(rawEdits))
	totalNewBytes := 0

	for idx, raw := range rawEdits {
		em, ok := raw.(map[string]any)
		if !ok {
			return "", 0, fmt.Errorf("edit #%d must be an object", idx+1)
		}
		action, _ := em["action"].(string)
		action = strings.ToLower(strings.TrimSpace(action))
		if action == "" {
			action = "replace"
		}
		switch action {
		case "replace", "insert_after", "insert_before", "delete":
		default:
			return "", 0, fmt.Errorf("edit #%d has invalid action %q (allowed: replace, insert_after, insert_before, delete)", idx+1, action)
		}

		line := int(numFromAny(em["line"]))
		startLine := int(numFromAny(em["start_line"]))
		endLine := int(numFromAny(em["end_line"]))
		if startLine <= 0 && line > 0 {
			startLine = line
		}
		if startLine > 0 && endLine <= 0 {
			endLine = startLine
		}

		anchor, _ := em["anchor"].(string)
		if anchor == "" {
			anchor, _ = em["old_string"].(string)
		}
		newContent, _ := em["content"].(string)
		if newContent == "" {
			newContent, _ = em["new_string"].(string)
		}

		if len(anchor) > patchFileMaxAnchorBytes {
			return "", 0, fmt.Errorf("edit #%d anchor is too large (%d bytes > %d); keep anchors short and unique", idx+1, len(anchor), patchFileMaxAnchorBytes)
		}
		if len(newContent) > patchFileMaxContentBytes {
			return "", 0, fmt.Errorf("edit #%d content is too large (%d bytes > %d); split into smaller surgical edits or use append_to_file", idx+1, len(newContent), patchFileMaxContentBytes)
		}
		totalNewBytes += len(newContent)
		if totalNewBytes > patchFileMaxTotalContentBytes {
			return "", 0, fmt.Errorf("patch_file total edit payload is too large (%d bytes > %d); apply edits in smaller calls by parts", totalNewBytes, patchFileMaxTotalContentBytes)
		}
		if (action == "insert_after" || action == "insert_before") && newContent == "" {
			return "", 0, fmt.Errorf("edit #%d (%s) requires non-empty 'content'", idx+1, action)
		}

		var sp surgicalPatchSpan
		sp.origIdx = idx

		if startLine > 0 {
			if len(lineSpans) == 0 {
				return "", 0, fmt.Errorf("edit #%d: %s is empty", idx+1, path)
			}
			if startLine > len(lineSpans) || endLine < startLine || endLine > len(lineSpans) {
				return "", 0, fmt.Errorf("edit #%d: invalid line range %d-%d for %s (%d lines)", idx+1, startLine, endLine, path, len(lineSpans))
			}
			switch action {
			case "replace":
				sp.startByte = lineSpans[startLine-1].start
				sp.endByte = lineSpans[endLine-1].end
				sp.rep = strings.TrimSuffix(newContent, "\n")
			case "delete":
				sp.startByte = lineSpans[startLine-1].start
				sp.endByte = lineSpans[endLine-1].endWithNL
				sp.rep = ""
			case "insert_after":
				ins := strings.TrimSuffix(newContent, "\n")
				ls := lineSpans[endLine-1]
				if ls.endWithNL > ls.end {
					sp.startByte = ls.endWithNL
					sp.endByte = ls.endWithNL
					sp.rep = ins + "\n"
				} else {
					sp.startByte = ls.end
					sp.endByte = ls.end
					sp.rep = "\n" + ins
				}
			case "insert_before":
				ins := strings.TrimSuffix(newContent, "\n")
				ls := lineSpans[startLine-1]
				sp.startByte = ls.start
				sp.endByte = ls.start
				sp.rep = ins + "\n"
			}
		} else {
			if anchor == "" {
				return "", 0, fmt.Errorf("edit #%d requires either line/start_line or a short unique 'anchor'", idx+1)
			}
			matches := strings.Count(content, anchor)
			if matches == 0 {
				return "", 0, fmt.Errorf("edit #%d anchor not found in %s (use read_file with start_line/end_line to verify exact text or line numbers)", idx+1, path)
			}
			if matches > 1 {
				return "", 0, fmt.Errorf("edit #%d anchor matches %d occurrences in %s; use line/start_line or a slightly more specific anchor", idx+1, matches, path)
			}
			aStart := strings.Index(content, anchor)
			aEnd := aStart + len(anchor)
			switch action {
			case "replace":
				sp.startByte = aStart
				sp.endByte = aEnd
				sp.rep = newContent
			case "delete":
				delEnd := aEnd
				if (aStart == 0 || content[aStart-1] == '\n') && delEnd < len(content) && content[delEnd] == '\n' && !strings.HasSuffix(anchor, "\n") {
					delEnd++
				}
				sp.startByte = aStart
				sp.endByte = delEnd
				sp.rep = ""
			case "insert_after":
				if aEnd < len(content) && content[aEnd] == '\n' {
					sp.startByte = aEnd + 1
					sp.endByte = aEnd + 1
					sp.rep = strings.TrimSuffix(newContent, "\n") + "\n"
				} else if aEnd == len(content) && !strings.HasSuffix(content, "\n") && !strings.HasPrefix(newContent, "\n") {
					sp.startByte = aEnd
					sp.endByte = aEnd
					sp.rep = "\n" + newContent
				} else {
					sp.startByte = aEnd
					sp.endByte = aEnd
					sp.rep = newContent
				}
			case "insert_before":
				if aStart == 0 || content[aStart-1] == '\n' {
					sp.startByte = aStart
					sp.endByte = aStart
					sp.rep = strings.TrimSuffix(newContent, "\n") + "\n"
				} else {
					sp.startByte = aStart
					sp.endByte = aStart
					sp.rep = newContent
				}
			}
		}
		spans = append(spans, sp)
	}

	sort.Slice(spans, func(i, j int) bool {
		if spans[i].startByte != spans[j].startByte {
			return spans[i].startByte < spans[j].startByte
		}
		if spans[i].endByte != spans[j].endByte {
			return spans[i].endByte < spans[j].endByte
		}
		return spans[i].origIdx < spans[j].origIdx
	})

	for i := 1; i < len(spans); i++ {
		if spans[i-1].endByte > spans[i].startByte {
			return "", 0, fmt.Errorf("edits #%d and #%d overlap; adjust line ranges or anchors so edits do not overlap", spans[i-1].origIdx+1, spans[i].origIdx+1)
		}
	}

	updated := content
	for i := len(spans) - 1; i >= 0; i-- {
		sp := spans[i]
		updated = updated[:sp.startByte] + sp.rep + updated[sp.endByte:]
	}
	return updated, len(spans), nil
}

// runArtifactTool executes a single tool against the artifact directory.
func (s *Server) runArtifactTool(ctx context.Context, artifactDir, name string, args json.RawMessage) (string, error) {
	m := parseToolArgs(args)
	switch name {
	case "write_file":
		path, _ := m["path"].(string)
		content, _ := m["content"].(string)
		overwrite, _ := m["overwrite"].(bool)
		full, err := resolveArtifactSafePath(artifactDir, path)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if !overwrite {
			if existing, readErr := os.ReadFile(full); readErr == nil {
				lineCount := countContentLines(string(existing))
				if len(existing) > largeFileWriteGuardBytes || lineCount > largeFileWriteGuardLines {
					return fmt.Sprintf("Error: refusing full overwrite of large existing file %s (%d bytes, %d lines) with write_file. Edit it strictly by small parts using read_file(start_line, end_line) + 'patch_file' (or 'append_to_file'). Only pass overwrite=true if a full rewrite is strictly unavoidable.", path, len(existing), lineCount), nil
				}
			}
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("wrote %s (%d bytes)", path, len(content)), nil

	case "patch_file":
		path, _ := m["path"].(string)
		rawEdits, _ := m["edits"].([]any)
		full, err := resolveArtifactSafePath(artifactDir, path)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		b, err := os.ReadFile(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Sprintf("Error: file %s does not exist (use write_file for new files)", path), nil
			}
			return "", err
		}
		updated, applied, patchErr := applySurgicalPatch(path, string(b), rawEdits)
		if patchErr != nil {
			return "Error: " + patchErr.Error(), nil
		}
		if err := os.WriteFile(full, []byte(updated), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("patched %s: applied %d surgical edit(s) (%d bytes)", path, applied, len(updated)), nil

	case "replace_in_file":
		path, _ := m["path"].(string)
		oldStr, _ := m["old_string"].(string)
		newStr, _ := m["new_string"].(string)
		replaceAll, _ := m["replace_all"].(bool)
		startLine := int(numFromAny(m["start_line"]))
		endLine := int(numFromAny(m["end_line"]))

		full, err := resolveArtifactSafePath(artifactDir, path)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return "", err
		}
		content := string(b)
		lineCount := countContentLines(content)
		if len(content) > largeFileReplaceGuardBytes || lineCount > largeFileReplaceGuardLines {
			return fmt.Sprintf("Error: do NOT use replace_in_file on large files (%s is %d bytes, %d lines). Inspect only the needed lines with read_file(start_line, end_line) and apply small surgical edits by parts using 'patch_file' (or 'append_to_file' to add new sections).", path, len(content), lineCount), nil
		}
		if len(oldStr) > patchFileMaxAnchorBytes || len(newStr) > patchFileMaxContentBytes || (startLine > 0 && endLine >= startLine && (endLine-startLine) > 60) {
			return fmt.Sprintf("Error: replacement block is too large for replace_in_file on %s. Split the change into small surgical hunks using 'patch_file'.", path), nil
		}

		if oldStr != "" {
			if !strings.Contains(content, oldStr) {
				return fmt.Sprintf("Error: old_string not found in %s (use read_file with start_line/end_line or pass start_line/end_line to replace_in_file)", path), nil
			}
			var updated string
			var replacedCount int
			if replaceAll {
				replacedCount = strings.Count(content, oldStr)
				updated = strings.ReplaceAll(content, oldStr, newStr)
			} else {
				count := strings.Count(content, oldStr)
				if count > 1 {
					return fmt.Sprintf("Error: old_string matches %d occurrences in %s. Provide more surrounding context, set replace_all=true, or pass start_line/end_line.", count, path), nil
				}
				replacedCount = 1
				updated = strings.Replace(content, oldStr, newStr, 1)
			}
			if err := os.WriteFile(full, []byte(updated), 0o644); err != nil {
				return "", err
			}
			return fmt.Sprintf("replaced text in %s (%d occurrence(s), %d bytes)", path, replacedCount, len(updated)), nil
		}

		if startLine <= 0 {
			return "Error: replace_in_file requires either 'old_string' or 1-based 'start_line'", nil
		}
		hasTrailingNL := strings.HasSuffix(content, "\n")
		trimmed := strings.TrimSuffix(content, "\n")
		var lines []string
		if trimmed != "" || len(content) > 0 {
			lines = strings.Split(trimmed, "\n")
		}
		if startLine > len(lines) {
			return fmt.Sprintf("Error: start_line %d exceeds file length (%d lines) in %s", startLine, len(lines), path), nil
		}
		if endLine <= 0 {
			endLine = startLine
		}
		if endLine < startLine || endLine > len(lines) {
			return fmt.Sprintf("Error: invalid line range %d-%d for %s (%d lines)", startLine, endLine, path, len(lines)), nil
		}
		var newLines []string
		if newStr != "" {
			newLines = strings.Split(strings.TrimSuffix(newStr, "\n"), "\n")
		}
		outLines := make([]string, 0, len(lines)-(endLine-startLine+1)+len(newLines))
		outLines = append(outLines, lines[:startLine-1]...)
		outLines = append(outLines, newLines...)
		outLines = append(outLines, lines[endLine:]...)
		updated := strings.Join(outLines, "\n")
		if hasTrailingNL && updated != "" {
			updated += "\n"
		}
		if err := os.WriteFile(full, []byte(updated), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("replaced lines %d-%d in %s (%d bytes)", startLine, endLine, path, len(updated)), nil

	case "append_to_file":
		path, _ := m["path"].(string)
		content, _ := m["content"].(string)
		full, err := resolveArtifactSafePath(artifactDir, path)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return "", err
		}
		existing, err := os.ReadFile(full)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		combined := string(existing) + content
		if err := os.WriteFile(full, []byte(combined), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("appended %d bytes to %s (total %d bytes)", len(content), path, len(combined)), nil

	case "read_file":
		path, _ := m["path"].(string)
		if strings.TrimSpace(artifactDir) == "" {
			if strings.TrimSpace(path) == "" {
				return "Error: missing path", nil
			}
			return "Error: file not found", nil
		}
		full, err := resolveArtifactSafePath(artifactDir, path)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if filepath.Clean(full) == filepath.Clean(filepath.Join(artifactDir, "prompt.txt")) {
			return "Error: file not found", nil
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return "", err
		}
		startLine := int(numFromAny(m["start_line"]))
		endLine := int(numFromAny(m["end_line"]))
		if startLine > 0 || endLine > 0 {
			content := string(b)
			trimmed := strings.TrimSuffix(content, "\n")
			var lines []string
			if trimmed != "" || len(content) > 0 {
				lines = strings.Split(trimmed, "\n")
			}
			if len(lines) == 0 {
				return "(empty file)", nil
			}
			if startLine <= 0 {
				startLine = 1
			}
			if startLine > len(lines) {
				return fmt.Sprintf("Error: start_line %d exceeds file length (%d lines)", startLine, len(lines)), nil
			}
			if endLine <= 0 {
				endLine = startLine + 199
			}
			if endLine > len(lines) {
				endLine = len(lines)
			}
			if endLine < startLine {
				endLine = startLine
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Lines %d-%d of %d (%s):\n", startLine, endLine, len(lines), path)
			for ln := startLine; ln <= endLine; ln++ {
				fmt.Fprintf(&sb, "%d: %s\n", ln, lines[ln-1])
			}
			return sb.String(), nil
		}
		return string(b), nil

	case "list_dir":
		path, _ := m["path"].(string)
		if path == "" {
			path = "."
		}
		if strings.TrimSpace(artifactDir) == "" {
			clean := filepath.Clean(strings.TrimSpace(path))
			if clean == "." {
				return "(empty)", nil
			}
			if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) || filepath.IsAbs(path) {
				return "Error: path escapes project directory", nil
			}
			return "Error: directory not found", nil
		}
		full, err := resolveArtifactSafePath(artifactDir, path)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		entries, err := os.ReadDir(full)
		if err != nil {
			return "", err
		}
		var lines []string
		for _, e := range entries {
			if !e.IsDir() && e.Name() == "prompt.txt" {
				continue
			}
			kind := "file"
			if e.IsDir() {
				kind = "dir"
			}
			lines = append(lines, fmt.Sprintf("%s %s", kind, e.Name()))
		}
		if len(lines) == 0 {
			return "(empty)", nil
		}
		return strings.Join(lines, "\n"), nil

	case "exec":
		command, _ := m["command"].(string)
		if strings.TrimSpace(command) == "" {
			return "Error: missing command for exec", nil
		}
		return execInDir(ctx, artifactDir, command)

	case "create_artifact":
		if hasArtifactPreview(artifactDir) {
			return "Error: an artifact preview is already active in this session. Do NOT call create_artifact again. You already have full access to patch_file, write_file, replace_in_file, append_to_file, read_file, list_dir, exec, eval_artifact_js, and get_artifact_console.", nil
		}
		// No I/O — the loop handles sending the SSE artifact event.
		return "Artifact preview workspace initialized. You can write index.html and other project files inside the workspace root directory ('.').", nil

	case "get_artifact_console":
		ts := artifactRelID(artifactDir)
		s.artifactConsoleMu.RLock()
		logs := s.artifactConsoleLogs[ts]
		s.artifactConsoleMu.RUnlock()
		if len(logs) == 0 {
			return "No console logs or javascript errors captured yet.", nil
		}
		start := 0
		if len(logs) > 50 {
			start = len(logs) - 50
		}
		return strings.Join(logs[start:], "\n"), nil

	default:
		return fmt.Sprintf("Error: tool %q is not implemented", name), nil
	}
}

// isPathSafe checks that target is inside base (no path traversal).
func isPathSafe(base, target string) bool {
	cleanBase := filepath.Clean(base)
	cleanTarget := filepath.Clean(target)
	return cleanTarget == cleanBase || strings.HasPrefix(cleanTarget, cleanBase+string(os.PathSeparator))
}

// execMaxOutputBytes caps each captured stream (stdout, stderr) per command so
// a runaway process cannot balloon server memory before the timeout.
const execMaxOutputBytes = 1 << 20

// execEnvDenySubstrings are name fragments that commonly mark credentials.
// Model-driven shell commands are untrusted code and must not be able to read
// or exfiltrate the server's secrets through the inherited environment.
//
// This is defense in depth, not a sandbox: exec still runs as the same user
// with the same filesystem access. It only closes the easiest leak.
var execEnvDenySubstrings = []string{
	"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "COOKIE", "PRIVATE", "DSN",
}

// execEnvDenyNames are exact variable names pointing at credentials that the
// substring list would not catch.
var execEnvDenyNames = map[string]bool{
	"DATABASE_URL":  true,
	"SSH_AUTH_SOCK": true,
	"NETRC":         true,
	"KUBECONFIG":    true,
}

// execCommandEnv returns the current environment without credential-like
// variables.
func execCommandEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			name = kv[:i]
		}
		upper := strings.ToUpper(name)
		if execEnvDenyNames[upper] {
			continue
		}
		denied := false
		for _, frag := range execEnvDenySubstrings {
			if strings.Contains(upper, frag) {
				denied = true
				break
			}
		}
		if !denied {
			out = append(out, kv)
		}
	}
	return out
}

// limitedBuilder collects output up to limit bytes, then silently drops the
// rest while reporting full writes so the child process keeps running.
type limitedBuilder struct {
	sb        strings.Builder
	limit     int
	truncated bool
}

func (b *limitedBuilder) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.sb.Write(p)
	}
	if room := b.limit - b.sb.Len(); room > 0 {
		if len(p) > room {
			_, _ = b.sb.Write(p[:room])
			b.truncated = true
		} else {
			_, _ = b.sb.Write(p)
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuilder) String() string {
	s := b.sb.String()
	if b.truncated {
		s += "\n…(output truncated)"
	}
	return s
}

// execInDir runs a shell command in dir with a 120-second timeout.
// parentCtx allows cancellation to propagate from the request context.
func execInDir(parentCtx context.Context, dir, command string) (string, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 120*time.Second)
	defer cancel()

	cmdStr := strings.TrimSpace(command)
	// Strip redundant "cd <dir> && " or "cd <dir> ; " if the model attempts to cd into the artifact directory
	if strings.HasPrefix(cmdStr, "cd ") {
		absDir, _ := filepath.Abs(dir)
		for _, sep := range []string{"&&", ";"} {
			if idx := strings.Index(cmdStr, sep); idx != -1 {
				cdTarget := strings.TrimSpace(strings.TrimPrefix(cmdStr[:idx], "cd "))
				cdTargetClean := filepath.Clean(cdTarget)
				if cdTargetClean == "." || cdTargetClean == dir || (absDir != "" && cdTargetClean == absDir) || strings.Contains(cdTargetClean, "artifacts") {
					cmdStr = strings.TrimSpace(cmdStr[idx+len(sep):])
					break
				}
			}
		}
	}

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/c", cmdStr)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", cmdStr)
	}
	cmd.Dir = dir
	cmd.Env = execCommandEnv()

	outBuf := &limitedBuilder{limit: execMaxOutputBytes}
	errBuf := &limitedBuilder{limit: execMaxOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf

	log.Printf("[artifact] exec: %q in %s", command, dir)
	if err := cmd.Start(); err != nil {
		return "", err
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case <-ctx.Done():
		killProcessTree(cmd)
		<-done
		return outBuf.String(), fmt.Errorf("exec timed out or was cancelled after 120s")
	case err := <-done:
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				output := outBuf.String()
				if errBuf.String() != "" {
					output += "\n[stderr]\n" + errBuf.String()
				}
				output += fmt.Sprintf("\n[exit:%d]", exitErr.ExitCode())
				return output, nil
			}
			return outBuf.String(), err
		}
		output := outBuf.String()
		if errBuf.String() != "" {
			output += "\n[stderr]\n" + errBuf.String()
		}
		output += "\n[exit:0]"
		return output, nil
	}
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return
	}
	if runtime.GOOS == "windows" {
		_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid)).Run()
	} else {
		_ = exec.Command("kill", "-9", fmt.Sprintf("-%d", pid)).Run()
		_ = cmd.Process.Kill()
	}
}

// runArtifactAgentLoop is the main agent loop for artifact creation.
// It streams chunks to the sink (either the live SSE response or a detached
// chat session), executes tools, and sends an "artifact" event when the model
// calls create_artifact.
func (s *Server) runArtifactAgentLoop(ctx context.Context, sink chatSink, body chatRequestBody) {
	send := sink.Send

	startedAt := time.Now()
	cont := body.Continuation

	// Use existing artifact directory if provided. For new requests, do NOT create
	// a directory yet — it will be created on-demand when the agent actually
	// writes a file. This avoids leaving empty artifact folders for messages
	// that never create anything.
	var artifactDir string
	var ts string
	if cont != nil {
		artifactDir = cont.ArtifactDir
		ts = cont.ArtifactTS
	} else if body.ArtifactDir != "" {
		if dir, dirErr := resolveArtifactDirUnderRoot(body.ArtifactDir); dirErr == nil {
			artifactDir = dir
			ts = artifactRelID(artifactDir)
			log.Printf("[artifact] reusing existing dir: %s", artifactDir)
		} else {
			log.Printf("[artifact] ignoring invalid artifact dir %q: %v", body.ArtifactDir, dirErr)
		}
	}

	// Lazy directory creation helper: only makes the artifacts/<digest>/<ts>/
	// folder when the agent is about to write something for the first time.
	// The digest uniquely identifies the model, so artifacts are grouped per
	// model; the timestamp identifies each artifact.
	ensureArtifactDir := func() error {
		if artifactDir != "" {
			return nil
		}
		digest := s.artifactModelDigest(ctx, body.Model)
		if digest == "" {
			digest = cleanModelName(body.Model)
		}
		ts = filepath.Join(digest, time.Now().Format("2006-01-02_15-04-05"))
		artifactDir = filepath.Join("artifacts", ts)
		if err := os.MkdirAll(artifactDir, 0o755); err != nil {
			return fmt.Errorf("create artifact dir: %w", err)
		}
		log.Printf("[artifact] created dir on demand: %s", artifactDir)

		// Save initial user prompt to prompt.txt inside the new folder.
		var initialUserPrompt string
		for i := len(body.Messages) - 1; i >= 0; i-- {
			if body.Messages[i].Role == "user" {
				initialUserPrompt = body.Messages[i].Content
				break
			}
		}
		if initialUserPrompt != "" {
			promptPath := filepath.Join(artifactDir, "prompt.txt")
			if err := os.WriteFile(promptPath, []byte(initialUserPrompt), 0o644); err != nil {
				log.Printf("[artifact] warning: failed to write prompt.txt: %v", err)
			} else {
				log.Printf("[artifact] saved initial user prompt to prompt.txt")
			}
		}

		return nil
	}

	// Prepare system prompt and messages cleanly
	var customSystem string
	filteredMessages := make([]ollama.ChatMessage, 0, len(body.Messages))
	for _, m := range body.Messages {
		if m.Role == "system" {
			if strings.TrimSpace(m.Content) != "" {
				if customSystem != "" {
					customSystem += "\n\n"
				}
				customSystem += m.Content
			}
		} else {
			filteredMessages = append(filteredMessages, m)
		}
	}

	hasVision := s.sessionModelCaps(ctx, body.Model).HasVision

	comfyOn := s.comfyToolEnabled(body)
	ragOn := s.ragAgentEnabled(ctx, body)
	skills := s.selectedSkillsForChat(body)
	skillsOn := len(skills) > 0
	webOn := body.WebTools != nil && *body.WebTools
	var mcpTurn *mcpTurnSession
	if s.mcpEnabled(body) {
		var mcpErr error
		mcpTurn, mcpErr = s.prepareMCPForChat(ctx, body)
		if mcpTurn != nil {
			defer mcpTurn.Close()
		}
		if mcpErr != nil && !mcpTurn.HasTools() {
			log.Printf("[artifact] MCP connect warning: %v", mcpErr)
		}
	}
	deepResearchOn := body.DeepResearch != nil && *body.DeepResearch

	var msgs []ollama.ChatMessage
	var artifactLoaded bool
	var artifactPreviewActive bool
	var workspaceEventSent bool
	var priorComp int
	var priorEvalNS int64
	var priorElapsedMs int64
	var baseRounds int
	var grantRounds int
	var priorRoundsUsed int
	var continueCount int

	if cont != nil {
		msgs = append([]ollama.ChatMessage(nil), cont.Messages...)
		artifactLoaded = cont.ArtifactLoaded
		artifactPreviewActive = cont.ArtifactPreviewActive
		workspaceEventSent = cont.WorkspaceEventSent
		priorComp = cont.AccComp
		priorEvalNS = cont.AccEvalNS
		priorElapsedMs = cont.AccElapsedMs
		baseRounds = cont.BaseRounds
		if baseRounds <= 0 {
			baseRounds = artifactLoopBaseRounds(body)
		}
		grantRounds = cont.NextRounds
		if grantRounds <= 0 {
			grantRounds = baseRounds
		}
		priorRoundsUsed = cont.RoundsUsed
		continueCount = cont.ContinueCount + 1
	} else {
		sysPrompt := buildArtifactSystemPrompt(artifactDir, hasVision)
		if ragOn {
			sysPrompt += "\n\n" + ragAgentSystemInstruction
		}
		if skillsOn {
			sysPrompt += "\n\n" + skillsSystemPromptSection(skills, true, webOn)
		}
		if mcpTurn != nil {
			if sec := mcpTurn.SystemPrompt(); sec != "" {
				sysPrompt += "\n\n" + sec
			}
		}
		if comfyOn {
			sysPrompt += "\n\n" + comfySystemPromptSection(s.comfyWorkflows.ListEnabled(), hasVision, body.ComfyWorkflow)
		}
		if webOn {
			sysPrompt += "\n\n" + webToolSystemInstruction
		}
		if deepResearchOn {
			sysPrompt += "\n\n" + researchPresetSystemPrompt(body.DeepResearchDepth)
		}
		if customSystem != "" {
			sysPrompt += "\n\nAdditional User System Instructions:\n" + customSystem
		}

		msgs = make([]ollama.ChatMessage, 0, len(filteredMessages)+1)
		msgs = append(msgs, ollama.ChatMessage{
			Role:    "system",
			Content: sysPrompt,
		})
		msgs = append(msgs, filteredMessages...)

		hasExistingIndex := false
		if artifactDir != "" {
			if info, err := os.Stat(filepath.Join(artifactDir, "index.html")); err == nil && !info.IsDir() {
				hasExistingIndex = true
			}
		}
		// For existing HTML artifacts the preview is already live, so subsequent writes
		// trigger reload events rather than a fresh loaded event.
		artifactLoaded = hasExistingIndex
		artifactPreviewActive = hasArtifactPreview(artifactDir)
		baseRounds = artifactLoopBaseRounds(body)
		grantRounds = baseRounds
	}

	runComp := 0
	var runEvalNS int64
	var lastPromptEvalCount int
	var lastPromptEvalDuration int64
	var lastTotalDuration int64

	for round := 0; round < grantRounds; round++ {
		if ctx.Err() != nil {
			log.Printf("[artifact] context cancelled at round %d", priorRoundsUsed+round)
			return
		}
		imgCount := 0
		for _, m := range msgs {
			imgCount += len(m.Images)
		}
		log.Printf("[artifact] round %d start, messages: %d, images: %d", priorRoundsUsed+round, len(msgs), imgCount)

		tools := artifactWorkspaceToolDefinitions()
		if !artifactPreviewActive {
			// Offer create_artifact until a preview is active so the model can still
			// initialize and name a live web preview panel whenever needed, while keeping
			// all workspace tools immediately usable from round 0.
			tools = append(tools, artifactInitToolDefinition())
		} else {
			previewTools := artifactPreviewToolDefinitions(hasVision)
			if !body.browserToolsAllowed() {
				// Nobody is watching this run in a browser, so the two tools
				// that rendezvous with the artifact preview panel would only burn
				// their 8-10s timeout before erroring out. Keep them out of the
				// tool list until a tab subscribes again, which is why the
				// condition is re-checked on every round rather than once.
				previewTools = filterArtifactToolDefinitions(previewTools, false)
			}
			tools = append(tools, previewTools...)
		}
		if body.WebTools != nil && *body.WebTools {
			tools = append(tools, webToolDefinitions()...)
		}
		if ragOn {
			tools = append(tools, s.ragToolDefinitions(body)...)
		}
		if skillsOn {
			tools = append(tools, skillToolDefinitions()...)
		}
		if mcpTurn != nil && mcpTurn.HasTools() {
			tools = append(tools, mcpTurn.Tools()...)
		}
		if comfyOn {
			// Re-read every round: the user can register or disable a workflow
			// from Settings while a turn is running.
			tools = append(tools, s.comfyToolDefinitions(body.ComfyWorkflow)...)
		}

		req := ollama.ChatRequest{
			Model:    body.Model,
			Messages: msgs,
			Stream:   true,
			Think:    body.Think,
			Options:  body.Options,
			Tools:    tools,
		}
		var last ollama.ChatChunk
		var acc ollama.ChatMessage
		acc.Role = "assistant"
		sentTools := make(map[int]*toolSentState)

		looped, err := s.chatWithModelGuarded(ctx, req, func(ev ollama.ChatChunk) error {
			last = ev
			m := ev.Message
			if m.Thinking != "" {
				acc.Thinking += m.Thinking
			}
			if m.Content != "" {
				acc.Content += m.Content
			}
			if len(m.ToolCalls) > 0 {
				acc.ToolCalls = mergeStreamedToolCalls(acc.ToolCalls, m.ToolCalls)
				allZero := len(m.ToolCalls) > 1
				if allZero {
					for _, x := range m.ToolCalls {
						if x.Function.Index != 0 {
							allZero = false
							break
						}
					}
				}
				for i, tc := range m.ToolCalls {
					name := tc.Function.Name
					if name == "" {
						continue
					}
					slot := tc.Function.Index
					if allZero {
						slot = i
					}
					partial := parseToolArgs(tc.Function.Arguments)
					var path, cmd, code, artName, skill string
					if partial != nil {
						path, _ = partial["path"].(string)
						if rawCmd, _ := partial["command"].(string); rawCmd != "" {
							cmd = truncateToolPreview(rawCmd, 120)
						}
						if rawCode, _ := partial["code"].(string); rawCode != "" {
							code = truncateToolPreview(rawCode, 120)
						}
						if name == "create_artifact" {
							artName, _ = partial["name"].(string)
						} else if isSkillTool(name) {
							skill, _ = partial["skill"].(string)
							if skill == "" && name == "load_skill" {
								skill, _ = partial["name"].(string)
							}
						}
					}

					state, exists := sentTools[slot]
					if !exists {
						state = &toolSentState{name: name}
						sentTools[slot] = state
						p := map[string]any{"phase": "generating", "name": name, "tool_index": slot}
						if mcpSrv, mcpTool, ok := mcpTurn.LookupTool(name); ok {
							p["mcp_server"] = mcpSrv
							p["mcp_tool"] = mcpTool
						}
						if path != "" {
							p["path"] = path
							state.path = path
						}
						if cmd != "" {
							p["command"] = cmd
							state.command = cmd
						}
						if code != "" {
							p["code"] = code
							state.code = code
						}
						if artName != "" {
							p["artifact_name"] = artName
							state.artifactName = artName
						}
						if skill != "" {
							p["skill"] = skill
						}
						send("tool", p)
					} else {
						updated := false
						p := map[string]any{"phase": "generating", "name": name, "tool_index": slot}
						if path != "" && path != state.path {
							p["path"] = path
							state.path = path
							updated = true
						}
						if cmd != "" && cmd != state.command {
							p["command"] = cmd
							state.command = cmd
							updated = true
						}
						if code != "" && code != state.code {
							p["code"] = code
							state.code = code
							updated = true
						}
						if artName != "" && artName != state.artifactName {
							p["artifact_name"] = artName
							state.artifactName = artName
							updated = true
						}
						if updated {
							send("tool", p)
						}
					}
				}
			}
			send("chunk", ev)
			return nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			send("error", map[string]any{"error": err.Error()})
			return
		}
		if acc.Role == "" {
			acc.Role = "assistant"
		}

		assistant := acc
		if len(assistant.ToolCalls) == 0 && len(last.Message.ToolCalls) > 0 {
			assistant.ToolCalls = last.Message.ToolCalls
		}
		msgs = append(msgs, assistant)
		runComp += last.EvalCount
		runEvalNS += last.EvalDuration
		lastPromptEvalCount = last.PromptEvalCount
		lastPromptEvalDuration = last.PromptEvalDuration
		lastTotalDuration = last.TotalDuration

		if looped || len(assistant.ToolCalls) == 0 {
			emptyFinal := strings.TrimSpace(assistant.Content) == "" && strings.TrimSpace(assistant.Thinking) == ""
			if emptyFinal {
				log.Printf("[artifact] round %d: empty response (no content, no tool calls), stopping", priorRoundsUsed+round)
				// Nothing was answered: the reported eval tokens and their
				// near-zero duration are not real throughput, so this run does
				// not count as usage nor as a tok/s record.
				runComp -= last.EvalCount
				runEvalNS -= last.EvalDuration
				if runComp < 0 {
					runComp = 0
				}
				if runEvalNS < 0 {
					runEvalNS = 0
				}
			} else {
				s.recordModelUsage(body.Model, runComp, runEvalNS, last.PromptEvalCount, time.Now())
			}
			totalComp := priorComp + runComp
			totalEvalNS := priorEvalNS + runEvalNS
			totalElapsedMs := priorElapsedMs + time.Since(startedAt).Milliseconds()
			send("done", map[string]any{
				"elapsed_ms":         totalElapsedMs,
				"prompt_tokens":      last.PromptEvalCount,
				"completion_tokens":  totalComp,
				"total_tokens":       last.PromptEvalCount + totalComp,
				"prompt_duration_ns": last.PromptEvalDuration,
				"eval_duration_ns":   totalEvalNS,
				"total_duration_ns":  last.TotalDuration,
				"done_reason":        last.DoneReason,
			})
			return
		}

		for tcIdx, tc := range assistant.ToolCalls {
			if ctx.Err() != nil {
				return
			}
			n := tc.Function.Name
			if n == "" {
				continue
			}

			// Use artifact-aware payload for artifact tools, web payload for web/rag/skill/mcp tools.
			mcpSrv, mcpTool, isMCP := mcpTurn.LookupTool(n)
			startPayload := artifactToolStartPayload(n, tc.Function.Arguments)
			if isMCP {
				startPayload = mcpToolStartPayload(mcpSrv, mcpTool, n, tc.Function.Arguments)
			} else if isWebTool(n) || isRAGTool(n) || isSkillTool(n) {
				startPayload = toolStartPayload(n, tc.Function.Arguments)
			}
			if n == comfyToolName {
				startPayload = comfyToolStartPayload(startPayload, tc.Function.Arguments,
					s.comfyWorkflowLabelFor(s.comfyConfiguredWorkflowID(body.ComfyWorkflow), tc.Function.Arguments))
			}
			startPayload["tool_index"] = tcIdx
			send("tool", startPayload)
			toolStartedAt := time.Now()

			var out string
			var toolErr error
			var toolImageBase64 string
			var toolImages []string
			var toolMedia []ChatMedia
			toolWorkflow := ""
			if isMCP {
				out, mcpSrv, mcpTool, _, toolErr = mcpTurn.Call(ctx, n, tc.Function.Arguments)
			} else if n == comfyToolName {
				res, runErr := s.executeComfyTool(ctx, body, tc.Function.Arguments, func(status string) {
					send("tool", map[string]any{"phase": "running", "name": n, "run_status": status})
				})
				out, toolErr, toolImages, toolMedia = res.Text, runErr, res.Images, res.Media
				toolWorkflow = res.WorkflowName
			} else if n == "take_artifact_screenshot" {
				reqID := fmt.Sprintf("ss-%d-%d", time.Now().UnixNano(), round)
				ch := make(chan artifactScreenshotResponse, 1)
				s.artifactScreenshotMu.Lock()
				s.artifactScreenshotCh[reqID] = ch
				s.artifactScreenshotMu.Unlock()

				defer func(id string) {
					s.artifactScreenshotMu.Lock()
					delete(s.artifactScreenshotCh, id)
					s.artifactScreenshotMu.Unlock()
				}(reqID)

				send("artifact_screenshot_request", map[string]any{
					"request_id": reqID,
					"timestamp":  ts,
				})

				select {
				case res := <-ch:
					if res.Error != "" {
						out = "Error capturing screenshot: " + res.Error
					} else if res.Image != "" {
						imgStr := strings.TrimPrefix(res.Image, "data:image/jpeg;base64,")
						imgStr = strings.TrimPrefix(imgStr, "data:image/png;base64,")
						toolImageBase64 = imgStr
						out = "Artifact screenshot captured successfully. The visual screenshot image of the rendered artifact is attached to this message."
					} else {
						out = "Error: empty screenshot data received from preview."
					}
				case <-time.After(8 * time.Second):
					out = "Error: screenshot request timed out. Make sure the artifact preview panel is currently open in your browser."
				case <-ctx.Done():
					out = "Error: context cancelled"
					toolErr = ctx.Err()
				}
			} else if n == "eval_artifact_js" {
				m := parseToolArgs(tc.Function.Arguments)
				code, _ := m["code"].(string)
				if strings.TrimSpace(code) == "" {
					out = "Error: missing 'code' argument for eval_artifact_js"
				} else {
					reqID := fmt.Sprintf("eval-%d-%d", time.Now().UnixNano(), round)
					ch := make(chan artifactEvalResponse, 1)
					s.artifactEvalMu.Lock()
					s.artifactEvalCh[reqID] = ch
					s.artifactEvalMu.Unlock()

					defer func(id string) {
						s.artifactEvalMu.Lock()
						delete(s.artifactEvalCh, id)
						s.artifactEvalMu.Unlock()
					}(reqID)

					send("artifact_eval_request", map[string]any{
						"request_id": reqID,
						"code":       code,
						"timestamp":  ts,
					})

					select {
					case res := <-ch:
						if res.Error != "" {
							out = "Error evaluating JavaScript: " + res.Error
						} else if res.Result != "" {
							out = res.Result
						} else {
							out = "undefined (executed successfully with no return value)"
						}
					case <-time.After(10 * time.Second):
						out = "Error: eval request timed out. Make sure the artifact preview panel is currently open in your browser."
					case <-ctx.Done():
						out = "Error: context cancelled"
						toolErr = ctx.Err()
					}
				}
			} else if isRAGTool(n) {
				var ragFile string
				out, ragFile, toolErr = s.runRAGTool(ctx, sink, body, n, tc.Function.Arguments)
				if toolErr == nil && ragFile != "" {
					send("rag_updated", map[string]any{"filename": ragFile})
				}
			} else if isSkillTool(n) {
				if !skillsOn {
					toolErr = errors.New("skills are not enabled for this chat")
				} else {
					out, toolErr = s.runSkillToolWithAllowed(ctx, n, tc.Function.Arguments, skills)
				}
			} else if isWebTool(n) {
				if body.WebTools == nil || !*body.WebTools {
					toolErr = errors.New("web tools are not enabled for this chat")
				} else {
					out, toolErr = s.runWebTool(ctx, n, tc.Function.Arguments)
				}
			} else if strings.HasPrefix(n, "mcp__") {
				toolErr = fmt.Errorf("MCP tool %q is not enabled for this chat", n)
			} else {
				// Only create the artifacts directory when the agent is actually
				// about to write or run a command in the project.
				if n == "write_file" || n == "patch_file" || n == "replace_in_file" || n == "append_to_file" || n == "exec" {
					if err := ensureArtifactDir(); err != nil {
						toolErr = err
					}
				}
				if toolErr == nil {
					out, toolErr = s.runArtifactTool(ctx, artifactDir, n, tc.Function.Arguments)
				}
			}
			if toolErr != nil {
				if ctx.Err() != nil {
					return
				}
				out = "Error: " + toolErr.Error()
			}
			if toolErr != nil || strings.HasPrefix(out, "Error:") {
				if guide := toolUsageGuide(n); guide != "" {
					out += guide
				}
			}
			if !(isRAGTool(n) && toolErr == nil) {
				out = truncateRunes(out, maxToolResultRunes)
			}

			// Handle create_artifact: reveal the artifact panel.
			// If index.html is already present we can load the preview immediately;
			// otherwise show a loading screen until the entry point is written.
			if n == "create_artifact" && toolErr == nil && !strings.HasPrefix(out, "Error:") {
				artifactPreviewActive = true
				workspaceEventSent = true
				if artifactDir == "" {
					if err := ensureArtifactDir(); err != nil {
						toolErr = err
					}
				}
				if toolErr == nil {
					m := parseToolArgs(tc.Function.Arguments)
					artName, _ := m["name"].(string)
					artDesc, _ := m["description"].(string)
					if artName == "" {
						artName = "Artifact"
					}
					previewURL := fmt.Sprintf("/api/artifacts/%s/", ts)
					metaFile := filepath.Join(artifactDir, ".artifact.json")
					owner := artifactOwnerForDir(artifactDir)
					if owner == "" {
						owner = strings.TrimSpace(body.SessionID)
					}
					meta := map[string]any{
						"name":        artName,
						"description": artDesc,
						"created_at":  time.Now().UTC().Format(time.RFC3339),
					}
					if owner != "" {
						meta["session_id"] = owner
					}
					metaBytes, _ := json.MarshalIndent(meta, "", "  ")
					_ = os.WriteFile(metaFile, metaBytes, 0o644)

					indexPath := filepath.Join(artifactDir, "index.html")
					hasIndex := false
					if info, err := os.Stat(indexPath); err == nil && !info.IsDir() {
						hasIndex = true
					}
					event := map[string]any{
						"url":         previewURL,
						"name":        artName,
						"description": artDesc,
						"timestamp":   ts,
					}
					if !artifactLoaded && hasIndex {
						artifactLoaded = true
						event["loaded"] = true
					} else if !artifactLoaded {
						event["generating"] = true
					}
					send("artifact", event)
					out = "Artifact preview initialized. Write index.html (and any supporting CSS/JS files) in the workspace root directory ('.')."
				}
			}
			// After workspace mutating tools:
			// - loaded: first time index.html is written (transition from loading screen, or direct index.html write)
			// - reload: subsequent writes once preview is loaded (refresh the live preview)
			// - workspace_only: first workspace file/command action without an HTML preview, so the session records ArtifactTS
			if (n == "write_file" || n == "patch_file" || n == "replace_in_file" || n == "append_to_file") && toolErr == nil && !strings.HasPrefix(out, "Error:") {
				writePath, _ := parseToolArgs(tc.Function.Arguments)["path"].(string)
				normalizedPath := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(writePath)), "./")
				previewURL := fmt.Sprintf("/api/artifacts/%s/", ts)
				if !artifactLoaded && normalizedPath == "index.html" {
					artifactLoaded = true
					artifactPreviewActive = true
					workspaceEventSent = true
					artName := ensureArtifactPreviewMetadata(artifactDir, body.SessionID)
					send("artifact", map[string]any{
						"url":       previewURL,
						"name":      artName,
						"loaded":    true,
						"timestamp": ts,
					})
				} else if artifactLoaded {
					send("artifact", map[string]any{
						"url":       previewURL,
						"reload":    true,
						"timestamp": ts,
					})
				}
			}
			if (n == "write_file" || n == "patch_file" || n == "replace_in_file" || n == "append_to_file" || n == "read_file" || n == "list_dir" || n == "exec") && toolErr == nil && !artifactPreviewActive && !workspaceEventSent && ts != "" {
				workspaceEventSent = true
				send("artifact", map[string]any{
					"timestamp":      ts,
					"workspace_only": true,
				})
			}

			toolMsg := ollama.ChatMessage{
				Role:     "tool",
				ToolName: n,
				Content:  out,
			}
			if toolImageBase64 != "" {
				toolMsg.Images = []string{toolImageBase64}
			}
			if len(toolImages) > 0 {
				toolMsg.Images = toolImages
			}
			msgs = append(msgs, toolMsg)

			done := map[string]any{
				"phase":       "done",
				"name":        n,
				"ok":          toolErr == nil,
				"tool_index":  tcIdx,
				"duration_ms": time.Since(toolStartedAt).Milliseconds(),
			}
			for _, field := range []string{"path", "command", "code", "artifact_name", "description"} {
				if v, ok := startPayload[field]; ok && v != "" {
					done[field] = v
				}
			}
			if mcpSrv != "" {
				done["mcp_server"] = mcpSrv
			}
			if mcpTool != "" {
				done["mcp_tool"] = mcpTool
			}
			if toolImageBase64 != "" {
				done["image"] = "data:image/jpeg;base64," + toolImageBase64
			}
			if toolWorkflow != "" {
				done["workflow"] = toolWorkflow
			}
			applyComfyMediaToToolEvent(done, toolImages, toolMedia)
			if toolErr != nil {
				done["error"] = toolErr.Error()
			} else if out != "" {
				done["result_preview"] = truncateRunes(out, 320)
				done["result_runes"] = utf8.RuneCountInString(out)
			}
			send("tool", done)
		}
	}
	if ctx.Err() != nil {
		return
	}
	roundsUsed := priorRoundsUsed + grantRounds
	totalComp := priorComp + runComp
	totalEvalNS := priorEvalNS + runEvalNS
	totalElapsedMs := priorElapsedMs + time.Since(startedAt).Milliseconds()
	if runComp > 0 {
		s.recordModelUsage(body.Model, runComp, runEvalNS, lastPromptEvalCount, time.Now())
	}
	nextCont := &ToolContinuation{
		Runner:                "artifact",
		BaseRounds:            baseRounds,
		RoundsUsed:            roundsUsed,
		NextRounds:            baseRounds,
		ContinueCount:         continueCount,
		Messages:              msgs,
		ArtifactDir:           artifactDir,
		ArtifactTS:            ts,
		ArtifactLoaded:        artifactLoaded,
		ArtifactPreviewActive: artifactPreviewActive,
		WorkspaceEventSent:    workspaceEventSent,
		AccComp:               totalComp,
		AccEvalNS:             totalEvalNS,
		AccElapsedMs:          totalElapsedMs,
	}
	token := ""
	if body.SessionID != "" && s.chatSessions != nil {
		s.chatSessions.SetPendingContinuation(body.SessionID, nextCont)
	} else {
		token = s.saveQuickToolContinuation(body, nextCont)
	}
	log.Printf("[artifact] reached max rounds (%d, grant=%d, continue=%d), pausing for continuation", roundsUsed, grantRounds, continueCount)
	send("done", map[string]any{
		"elapsed_ms":         totalElapsedMs,
		"prompt_tokens":      lastPromptEvalCount,
		"completion_tokens":  totalComp,
		"total_tokens":       lastPromptEvalCount + totalComp,
		"prompt_duration_ns": lastPromptEvalDuration,
		"eval_duration_ns":   totalEvalNS,
		"total_duration_ns":  lastTotalDuration,
		"done_reason":        toolLimitDoneReason,
		"tool_limit": map[string]any{
			"rounds_used":    nextCont.RoundsUsed,
			"base_rounds":    nextCont.BaseRounds,
			"next_rounds":    nextCont.NextRounds,
			"continue_count": nextCont.ContinueCount,
			"token":          token,
		},
	})
}

// isWebTool returns true for the web tools (web_search, web_fetch).
func isWebTool(name string) bool {
	return name == "web_search" || name == "web_fetch"
}

func toolUsageGuide(name string) string {
	switch name {
	case "write_file":
		return "\n\nCorrect usage of 'write_file':\n" +
			"- Description: Create or overwrite a file in the project.\n" +
			"- Required Arguments:\n" +
			"  * 'path': string (relative path inside the project, e.g. 'index.html', 'js/app.js')\n" +
			"  * 'content': string (complete file content)"
	case "patch_file":
		return "\n\nCorrect usage of 'patch_file':\n" +
			"- Description: Apply one or more small, surgical edits ('replace', 'insert_after', 'insert_before', 'delete') by 1-based line numbers or short unique anchors without rewriting the file.\n" +
			"- Required Arguments:\n" +
			"  * 'path': string (relative path, e.g. 'index.html')\n" +
			"  * 'edits': array of {action ('replace'|'insert_after'|'insert_before'|'delete'), line OR start_line/end_line OR short unique anchor, content (for replace/insert)}"
	case "replace_in_file":
		return "\n\nCorrect usage of 'replace_in_file':\n" +
			"- Description: Replace a small snippet or line range in SMALL files ONLY (<= 150 lines / 6 KB). Do NOT use on large files — use 'patch_file' + 'read_file(start_line, end_line)' instead.\n" +
			"- Arguments:\n" +
			"  * 'path': string (relative path, e.g. 'app.js')\n" +
			"  * 'old_string': string (short exact block to find) OR 'start_line'/'end_line' (integers)\n" +
			"  * 'new_string': string (small replacement text/code block)"
	case "append_to_file":
		return "\n\nCorrect usage of 'append_to_file':\n" +
			"- Description: Append text/code to the end of a file.\n" +
			"- Required Arguments:\n" +
			"  * 'path': string (relative path, e.g. 'index.html')\n" +
			"  * 'content': string (content to append)"
	case "read_file":
		return "\n\nCorrect usage of 'read_file':\n" +
			"- Description: Read the contents of a file (or a numbered slice with start_line/end_line).\n" +
			"- Required Arguments:\n" +
			"  * 'path': string (relative path of the file, e.g. 'index.html')\n" +
			"- Optional Arguments:\n" +
			"  * 'start_line', 'end_line': integers (1-based line numbers)"
	case "list_dir":
		return "\n\nCorrect usage of 'list_dir':\n" +
			"- Description: List files and folders in a directory.\n" +
			"- Optional Arguments:\n" +
			"  * 'path': string (relative directory path, e.g. '.' or 'css')"
	case "exec":
		return "\n\nCorrect usage of 'exec':\n" +
			"- Description: Execute a shell command in the project directory.\n" +
			"- Required Arguments:\n" +
			"  * 'command': string (shell command to run, e.g. 'npm install')"
	case "create_artifact":
		return "\n\nCorrect usage of 'create_artifact':\n" +
			"- Description: Initialize a new project space.\n" +
			"- Required Arguments:\n" +
			"  * 'name': string (display name)\n" +
			"- Optional Arguments:\n" +
			"  * 'description': string"
	case "web_search":
		return "\n\nCorrect usage of 'web_search':\n" +
			"- Description: Search the public web for information.\n" +
			"- Required Arguments:\n" +
			"  * 'query': string (search query)\n" +
			"- Optional Arguments:\n" +
			"  * 'max_results': integer"
	case "web_fetch":
		return "\n\nCorrect usage of 'web_fetch':\n" +
			"- Description: Fetch main text content of a URL.\n" +
			"- Required Arguments:\n" +
			"  * 'url': string (http/https URL)"
	case comfyToolName:
		return "\n\nCorrect usage of '" + comfyToolName + "':\n" +
			"- Description: run a registered ComfyUI workflow and show the result in the chat.\n" +
			"- Required Arguments:\n" +
			"  * 'prompt': string, describing the image in plain language, including subject, style and lighting\n" +
			"- Optional Arguments: only the parameters the workflow exposes, for example " +
			"'negative_prompt', 'seed', 'steps', 'cfg', 'width', 'height', and 'workflow' to pick a different one.\n" +
			"Pass only what you want to change; anything you leave out keeps the workflow's current value.\n" +
			"If the tool reports an unknown parameter, call it again with only the parameters listed in its schema."
	default:
		if guide := skillToolUsageGuide(name); guide != "" {
			return guide
		}
		return ""
	}
}

type toolSentState struct {
	name         string
	path         string
	command      string
	code         string
	artifactName string
}

// mergeStreamedToolCalls folds partial tool-call deltas from streamed model
// chunks into one stable list indexed by tool slot.
func mergeStreamedToolCalls(existing, incoming []ollama.ToolCall) []ollama.ToolCall {
	if len(incoming) == 0 {
		return existing
	}
	byIdx := make(map[int]ollama.ToolCall, len(existing)+len(incoming))
	allZeroExisting := len(existing) > 1
	if allZeroExisting {
		for _, tc := range existing {
			if tc.Function.Index != 0 {
				allZeroExisting = false
				break
			}
		}
	}
	for i, tc := range existing {
		slot := tc.Function.Index
		if allZeroExisting {
			slot = i
		}
		cp := tc
		cp.Function.Index = slot
		cp.Function.Arguments = append(json.RawMessage(nil), tc.Function.Arguments...)
		byIdx[slot] = cp
	}
	allZeroIncoming := len(incoming) > 1
	if allZeroIncoming {
		for _, tc := range incoming {
			if tc.Function.Index != 0 {
				allZeroIncoming = false
				break
			}
		}
	}
	for i, tc := range incoming {
		slot := tc.Function.Index
		if allZeroIncoming {
			slot = i
		}
		cp := tc
		cp.Function.Index = slot
		cp.Function.Arguments = append(json.RawMessage(nil), tc.Function.Arguments...)
		if prev, ok := byIdx[slot]; ok {
			if cp.Function.Name == "" {
				cp.Function.Name = prev.Function.Name
			}
			if len(cp.Function.Arguments) == 0 && len(prev.Function.Arguments) > 0 {
				cp.Function.Arguments = append(json.RawMessage(nil), prev.Function.Arguments...)
			}
		}
		byIdx[slot] = cp
	}
	keys := make([]int, 0, len(byIdx))
	for k := range byIdx {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make([]ollama.ToolCall, 0, len(keys))
	for _, k := range keys {
		out = append(out, byIdx[k])
	}
	return out
}

// artifactRelID returns the artifact folder's identifier relative to the
// artifacts/ directory, e.g. "<digest>/<timestamp>". This is the value sent
// to the browser as the artifact timestamp and used as the console-log key.
func artifactRelID(artifactDir string) string {
	if rel, err := filepath.Rel("artifacts", artifactDir); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return filepath.Base(artifactDir)
}

// errInvalidArtifactDir marks a client-provided artifact directory that is
// malformed or escapes the artifacts/ root.
var errInvalidArtifactDir = errors.New("invalid artifact directory")

// resolveArtifactDirUnderRoot validates a client-provided artifact directory
// path (relative to the artifacts/ root) and returns the cleaned relative
// path, e.g. "artifacts/<digest>/<timestamp>". It refuses absolute paths,
// backslashes, NUL bytes, empty or dot segments, and any path that resolves
// outside artifacts/. A well-formed path that does not exist as a directory
// returns os.ErrNotExist.
func resolveArtifactDirUnderRoot(rawTS string) (string, error) {
	ts := strings.TrimSpace(rawTS)
	if ts == "" || strings.ContainsRune(ts, 0) || strings.Contains(ts, "\\") || strings.HasPrefix(ts, "/") {
		return "", errInvalidArtifactDir
	}
	parts := strings.Split(ts, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", errInvalidArtifactDir
		}
	}
	rel := filepath.Join(append([]string{"artifacts"}, parts...)...)
	rootAbs, err := filepath.Abs("artifacts")
	if err != nil {
		return "", err
	}
	targetAbs, err := filepath.Abs(rel)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(targetAbs, rootAbs+string(filepath.Separator)) {
		return "", errInvalidArtifactDir
	}
	info, err := os.Stat(targetAbs)
	if err != nil || !info.IsDir() {
		return "", os.ErrNotExist
	}
	return rel, nil
}

// artifactModelDigest returns the unique digest of modelName (without the
// "sha256:" prefix) for Ollama models, or a sanitized model identifier for
// external models, or "" if modelName is empty.
func (s *Server) artifactModelDigest(ctx context.Context, modelName string) string {
	name := strings.TrimSpace(modelName)
	if name == "" {
		return ""
	}
	if s.ollama != nil {
		models, err := s.ollama.List(ctx)
		if err == nil {
			for _, m := range models {
				if m.Name == name || m.Model == name {
					if m.Digest != "" {
						return strings.TrimPrefix(m.Digest, "sha256:")
					}
				}
			}
			nameNorm := strings.ToLower(name)
			if !strings.Contains(nameNorm, ":") {
				nameNorm += ":latest"
			}
			for _, m := range models {
				mNorm := strings.ToLower(m.Name)
				if !strings.Contains(mNorm, ":") {
					mNorm += ":latest"
				}
				if mNorm == nameNorm || strings.ToLower(m.Model) == nameNorm {
					if m.Digest != "" {
						return strings.TrimPrefix(m.Digest, "sha256:")
					}
				}
			}
		}
	}
	return cleanModelName(name)
}

// artifactInfoForModel reports how many artifact projects belong to modelName
// and their total size on disk, using the model's unique digest as the key.
func (s *Server) artifactInfoForModel(ctx context.Context, modelName string) (count int, totalBytes int64) {
	digest := s.artifactModelDigest(ctx, modelName)
	if digest == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(filepath.Join("artifacts", digest))
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		count++
		totalBytes += dirSize(filepath.Join("artifacts", digest, e.Name()))
	}
	return count, totalBytes
}

// deleteArtifactsForModel removes every artifact project created by modelName
// (folders under artifacts/<digest>/) and returns how many were deleted.
func (s *Server) deleteArtifactsForModel(ctx context.Context, modelName string) int {
	digest := s.artifactModelDigest(ctx, modelName)
	if digest == "" {
		return 0
	}
	root := filepath.Join("artifacts", digest)
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	deleted := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err == nil {
			deleted++
		}
	}
	os.Remove(root) // drop the now-empty digest folder
	return deleted
}

// dirSize sums the byte size of every regular file inside dir (recursively).
func dirSize(dir string) int64 {
	_, size := dirInfo(dir)
	return size
}

// dirInfo returns the number of regular files and the total byte size inside
// dir (recursively).
func dirInfo(dir string) (count int, size int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		count++
		if info, err := d.Info(); err == nil {
			size += info.Size()
		}
		return nil
	})
	return count, size
}

func cleanModelName(model string) string {
	s := strings.ReplaceAll(model, ":", "-")
	invalid := []string{"\\", "/", "*", "?", "\"", "<", ">", "|", " ", "\n", "\r", "\t"}
	for _, char := range invalid {
		s = strings.ReplaceAll(s, char, "-")
	}
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = strings.Trim(s, "-._")
	if s == "" {
		s = "ext-model"
	}
	return s
}
