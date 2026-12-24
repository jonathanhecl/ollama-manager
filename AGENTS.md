# Agent Chat Timeline Ordering

## Git Workflow: Main Only

Always work and commit directly on `main`. Never create feature branches, worktrees, or push new branches autonomously. Do not switch to another branch for work unless the user explicitly instructs it. If publishing is requested, push `main` directly. If a temporary branch exists, do not leave it behind; clean it up instead of creating dangling branches.

## No Model-Specific Hardcoding

Do not hardcode configuration, fixes, or detection rules for concrete model names, architectures, or filename patterns. Model names and file names are arbitrary labels and can be misleading ("fantasy names"); never rely on them to infer behavior.

Fixes and capabilities must be determined **organically** from trustworthy runtime/model metadata (GGUF metadata, Ollama `/api/show` output, installed reference models, chat-template markers, etc.) and applied generically to any model that exhibits the corresponding signal. When the signal cannot be determined, degrade gracefully instead of guessing by name.

## Principle

The chat must **always** represent the faithful chronological order of actions the agent performed. Every element — thinking, tool usage, speaking — must appear below the previous one, in the exact order it happened.

## Timeline Architecture

Every assistant message uses a **timeline** — an ordered array of segments that represents the sequence of actions:

```
think → tool (using) → tool (used) → speak → tool (using) → tool (used) → think → speak → ...
```

### Segment Types

| Type | Description |
|------|-------------|
| `think` | The agent was thinking (inside `<think>` tags). Rendered as a collapsible `<details>` block. |
| `md` | The agent produced visible content (markdown). Rendered as a styled markdown block. |
| `tool` | The agent used a tool. Rendered as a tool log entry with status indicator. |

### Tool States

Tools have two visual states that transition in order:

1. **Using** (`generating` / `running`) — the tool is being called or executing. Shows a pulse animation (`◌` or `✎`).
2. **Used** (`ok` / `error`) — the tool finished. Shows a checkmark (`✓`) or cross (`✗`) with optional result preview.

The transition happens when the backend sends a `done` event for the tool, changing the entry's status from `running` to `ok` or `error`.

## How the Timeline is Built

### During Streaming (`chunk` events)

Content accumulates in `assistantRaw`. Think blocks (`<think>...</think>`) and answer text are tracked via `splitThink()`. The raw text is NOT yet in the timeline — it's rendered as "tail" content (live preview after the last timeline segment).

### When a Tool Event Arrives (`tool` event)

1. **`generating`** — Model is generating tool call arguments. Before adding the tool to the timeline, `flushSegmentToTimeline()` is called to push any accumulated think/md content to the timeline first. Then the tool entry is added.
2. **`start`** — Tool execution begins. If upgrading from `generating`, the existing timeline entry is updated in place. If no prior entry exists, content is flushed first, then a new entry is added.
3. **`done`** — Tool finished. The existing timeline entry's status is updated to `ok` or `error`.

### On Completion (`done` event)

`flushSegmentToTimeline()` is called one final time to push any remaining think/md content to the timeline. This ensures the full response is captured in order.

### Key Rule: Flush Before Tool

Before adding any tool entry to the timeline, `flushSegmentToTimeline()` is called. This ensures that content produced before the tool call (think blocks, markdown) appears **above** the tool entry in the timeline, preserving chronological order.

## Rendering

### Timeline Mode (always used for text models)

```html
<div class="chat-timeline">
  <details class="chat-think">...</details>           <!-- think segment -->
  <div class="chat-md chat-timeline-md">...</div>      <!-- md segment -->
  <div class="chat-tool-log chat-tool-log--tl">...</div> <!-- tool segment -->
  <div class="chat-md chat-timeline-md">...</div>      <!-- md segment -->
</div>
```

### Simple Mode (fallback for image models)

Image models bypass the timeline and render directly: think block + content.

## Stale Generating Entries

If the response ends with only `generating` entries (no real tool execution completed), they are cleaned up and removed from the timeline.

## Tool States Are Not Progress Reports

`status` drives the two-state machine above (`generating` / `running` / `ok` / `error`). A tool that needs to report progress while it runs must not reuse it: an entry flipped to `ok` mid-run is never revisited, and a progress payload sent as `phase: "running"` with a `status` key is ignored by `applyToolLocked`. ComfyUI is the worked example of the correct shape — see [comfyui-guide.md](docs/comfyui-guide.md).

## Server-Produced Media

`take_artifact_screenshot` is the only tool whose image the browser has to fetch and post back, which is why it needs a request/response rendezvous over SSE. A tool whose output the **server** produces (ComfyUI renders) skips all of that: the bytes are stored on disk, the model gets them base64-encoded on `toolMsg.Images`, and the chat gets a URL in `done.media`. No WebSocket, no browser round trip.

## Other Guides

- [comfyui-guide.md](docs/comfyui-guide.md) — ComfyUI as a tool: bindings, polling, media storage, cross-turn image replay.

## Verification Commands

- `go test ./internal/rag ./internal/server -run 'RAG|Rag|Search|AugmentPreserves|ChatSession|Agent|Mutate'` — RAG package, chat retrieval, agent tools, mutations, and session coverage.
- `node --test testing/chat-rag.test.mjs` — frontend RAG chat behavior (warning events, selection gating, payload forwarding).
- `go test ./internal/jobs ./internal/server -run 'HFRecovery|HfRecovery|ParseHFJobName|Recover|Recovery'` — HF recovery queueing, preview, blob reuse/download, redirect policy and create.
- `node --test testing/hf-recovery.test.mjs` — frontend HF recovery card/modal behavior (button gating, preview-before-POST, selection, error handling).
- `go test ./internal/server -run 'SecretReveal|HFToken|External.*Credential|External.*Key'` — settings secret reveal endpoint, same-origin guards, auth and masking.
- `node --test testing/settings-secrets.test.mjs` — frontend secret eye toggles, on-demand reveal, draft semantics, stale-request handling.
