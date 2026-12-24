# Auto repair

The **Auto repair** button (formerly "Fix blank replies") runs a health pass on a local model and rebuilds it **in place, keeping the same model name**.

## What it checks

1. **Blank replies / stop tokens** — probes the model with its current stops and with stops disabled; removes or adjusts stop tokens that cut the reply before the first character.
2. **Thinking** — if `/api/show` does not advertise `thinking` but the model template, model metadata, or an installed same-architecture reference model signals thinking support, the chat template is regenerated with the thinking tag.
3. **Tools** — same organic detection for tool support; the template gets the tools tags when a safe template format can be built.
4. **Draft acceleration** — the modal always lists the draft GGUF candidates exposed by the model's Hugging Face repo (plus manual references/URLs). When no draft is attached, the suggested draft is preselected automatically (choosing "Do not download a draft" still opts out). When a draft is already attached, "Keep the attached draft" is the default, but you can pick another companion or enter a manual reference to replace it: apply first rebuilds the model without the old draft and then attaches and verifies the newly chosen draft before tuning. If the selected companion's SHA-256 blob is already present in Ollama, auto repair reuses it instead of downloading it again. After attaching (or when a draft already exists), auto repair benchmarks every integer `draft_num_predict` value from `0` through `8`, streaming each candidate's throughput into a live table as it finishes (a current value above 8 is also added to the sweep). When the benchmark finishes, the modal stays open and lists the passing candidates so the user can choose which `draft_num_predict` to save, with the fastest preselected; saving the choice verifies it and restores the previous value if it fails. The legacy API behavior without `choose_draft` still persists the fastest verified value automatically. The winning value is verified again after it is persisted (same benchmark prompt plus a short reply probe); if verification fails, the previous model is restored, that candidate is marked failed in the live table, and the next-best candidate is tried instead so an unstable value is never left applied. Draft attachments are remembered persistently and confirmed by the stored digest, the existing draft blob, and the saved `draft_num_predict` parameter, so an already-attached draft is recognized even if `/api/show` omits the `DRAFT` directive; auto repair tunes it directly without downloading or re-attaching. Reused projector/draft blobs report `reusing_projector`/`reusing_draft` progress instead of a download.
5. **Vision** — if the model has no projector and its Hugging Face repo exposes an `mmproj` file, the modal offers to download and attach it.

Manual Hugging Face references (`user/repo/file` or a full URL) are also accepted for draft and projector downloads.

## Outcome preview

Before applying, the modal shows how the model will end up:

- The resulting model name (always rebuilt in place, same name).
- Expected recognized capabilities, marking newly added ones (`completion`, `thinking`, `tools`, `vision`, etc.).
- Template/renderer/parser plan, stop-token changes, draft attachment and `draft_num_predict` tuning, and vision projector attachment.

The confirmation dialog includes the expected capabilities and the changes that will be applied. Options update the outcome live as you change the draft/projector selectors, manual references, tuning checkbox, or stop-token textarea.

On success the modal closes and a toast reports the final `draft_num_predict` when draft tuning ran, including the tested value count, the saved number (even when `0` is the fastest option), the best throughput, and a per-test `value=tok/s` breakdown. While apply is running, the live draft tuning table sits at the top of the modal (auto-scrolled into view) instead of below the apply button, and errors keep the modal open with diagnostics.

When applying succeeds, the modal closes automatically and a toast confirms the repair; when draft tuning ran, the toast includes the final saved `draft_num_predict` value. Warnings are surfaced as toasts, while errors remain visible in the modal with the verification diagnostics.

The model detail card also shows a **Draft** row: `Not attached`, or `Attached · draft_num_predict={value}`, with a **Change** button. It is derived from the `/api/show` `DRAFT` directive and the model's `draft_num_predict` parameter (defaulting to `4`, Ollama's default, when a draft is attached but the parameter is unset). Changing the value from the detail card posts `draft_num_predict` to `/api/model-auto-repair/apply` with `confirm: true`: it rebuilds from the local snapshot, verifies the result, restores the previous value on failure, and never re-runs auto repair or re-downloads the draft.

## Safety

- Detection uses runtime/model metadata only (Ollama `/api/show`, template markers, installed reference models, Hugging Face repo files); unknown signals are reported as unsupported instead of guessed from model or architecture names.
- The core rebuild (stops, template, projector) is verified with a chat probe before any draft is attached. A draft is attached and verified as a separate step; if the draft probe fails, the repaired core is restored without the draft, tuning is skipped, and a warning explains why. If the core probe fails, the previous model is restored.
- Verification failures include diagnostics instead of a generic message: whether the reply was empty or only reasoning, `done_reason`, token count, a reasoning excerpt, which changes were applied, and the rebuilt model's reported capabilities/renderer/parser/template length. The error also states that draft attachment and tuning were skipped when applicable.
- Probe retries use a larger token budget (64 -> 1024 tokens, 300s timeout) so reasoning models can finish thinking before producing the visible reply instead of being restored as broken.
- The model is snapshotted before rebuilding and the previous Modelfile is backed up.
- When auto repair attaches a draft itself, persisting `draft_num_predict` rebuilds from the pre-draft snapshot with `DraftFiles` so the draft layer cannot be lost; the draft digest is persisted in `custom_models.json` for later detection.
- If the verification probe fails with a model-level error such as `Compute error` and the model has a draft attached, the preview still opens as a recovery mode instead of aborting: it marks the probe step as failed, suppresses unrelated template/capability repairs, and offers a **Remove the attached draft model and rebuild without it** checkbox (`remove_draft`). Applying rebuilds the same model from its base GGUF blob (preserving projector, template, renderer/parser/parameters), removes `draft_num_predict`, verifies the result, restores the snapshot on failure, and clears stored draft metadata on success. When `/api/show` lists the vision projector as an extra `FROM` line, the rebuild identifies the main model blob and the projector blob separately so the projector is preserved; models with adapter blobs or multiple projector blobs are refused with a clear error instead of guessing.
- Existing manual repair (`:fixed` flow) and the stop-only endpoints remain available.

## API

- `POST /api/model-auto-repair/preview` — returns the diagnosis steps, stop-fix details, companion candidates, and the planned template/capability changes. With `Accept: text/event-stream` it streams `preview_progress` events for each diagnostic step (`read_model`, `probe_current`, `probe_no_stops`, `evaluate_stops`, `check_capabilities`, `check_companions`, `build_plan`) followed by `done` with the preview or `error`.
- `POST /api/model-auto-repair/apply` — streams SSE progress events (`progress`, `done`, `error`) and rebuilds the model in place. Request fields: `model`, `prompt`, optional `stops`, optional `draft`, `projector`, `tune_draft`, `remove_draft`, and `confirm: true`.
