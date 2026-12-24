// Auto repair: probes a model once, fixes broken stop tokens and missing
// thinking/tools template tags in place, and optionally downloads a draft
// model (then benchmarks draft_num_predict) or a vision projector.
// Backed by /api/model-auto-repair/* (the old /api/model-stop-fix/* routes
// remain available as a stop-only fallback).

let stopFixState = null;

function stopFixVerdictClass(verdict) {
  if (verdict === "safe") return "pill-good";
  if (verdict === "partial") return "pill-warn";
  if (verdict === "inactive") return "pill-muted";
  return "pill-bad";
}

function autoRepairStatusClass(status) {
  if (status === "ok") return "pill-good";
  if (status === "fix") return "pill-warn";
  if (status === "available") return "pill-info";
  if (status === "missing") return "pill-warn";
  return "pill-muted";
}

function probePreview(probe) {
  const value = String(probe?.content || "").trim();
  if (!value) {
    const label = probe?.reasoning ? t("stopfix.reasoning_only") : t("stopfix.blank");
    return `<span class="stopfix-empty">${escapeHtml(label)}</span>`;
  }
  const capped = value.length > 600 ? value.slice(0, 600) + "…" : value;
  return `<pre class="stopfix-reply">${escapeHtml(capped)}</pre>`;
}

function formatCompanionSize(bytes) {
  const n = Number(bytes || 0);
  if (!Number.isFinite(n) || n <= 0) return "";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = n;
  let i = 0;
  while (value >= 1024 && i < units.length - 1) {
    value /= 1024;
    i += 1;
  }
  return `${value >= 100 || i === 0 ? value.toFixed(0) : value.toFixed(1)} ${units[i]}`;
}

function renderAutoRepairShell(model) {
  return `<div class="repair-card stopfix-card autorepair-card">
    <div class="stopfix-model mono">${escapeHtml(model)}</div>
    <div id="stopfix-status" class="muted stopfix-status">
      <span class="stopfix-spinner" aria-hidden="true"></span><span class="stopfix-status-text">${escapeHtml(t("autorepair.preview.connecting"))}</span>
    </div>
    <div id="stopfix-preview-steps" class="autorepair-preview-steps" aria-live="polite"></div>
    <div id="stopfix-apply-result" class="stopfix-apply-result"></div>
    <div id="autorepair-draft-choice" class="autorepair-draft-choice"></div>
    <div id="stopfix-result"></div>
  </div>`;
}

// Updates the status label in place so the spinner DOM node survives progress
// events and its CSS animation does not restart on every update.
function setAutoRepairStatusText(text) {
  const host = $("stopfix-status");
  if (!host) return;
  const value = String(text || "");
  if (!value) {
    host.textContent = "";
    return;
  }
  let spinner = host.querySelector(".stopfix-spinner");
  let label = host.querySelector(".stopfix-status-text");
  if (!spinner) {
    host.innerHTML = `<span class="stopfix-spinner" aria-hidden="true"></span><span class="stopfix-status-text"></span>`;
    spinner = host.querySelector(".stopfix-spinner");
    label = host.querySelector(".stopfix-status-text");
  } else if (!label) {
    label = document.createElement("span");
    label.className = "stopfix-status-text";
    host.appendChild(label);
  }
  if (label && label.textContent !== value) label.textContent = value;
}

function renderAutoRepairPreviewStep(payload) {
  const host = $("stopfix-preview-steps");
  if (!host || !payload || !payload.id) return;
  let row = Array.from(host.children).find((el) => el.dataset.previewStep === payload.id);
  if (!row) {
    row = document.createElement("div");
    row.dataset.previewStep = payload.id;
    host.appendChild(row);
  }
  const status = payload.status || "running";
  row.className = `autorepair-preview-step is-${status}`;
  const label = t(`autorepair.preview.${payload.id}`) || payload.id;
  const icon = status === "running"
    ? '<span class="stopfix-spinner" aria-hidden="true"></span>'
    : status === "error" ? "⚠️" : "✓";
  row.innerHTML = `<span class="autorepair-preview-icon">${icon}</span>
    <div class="autorepair-preview-body">
      <strong>${escapeHtml(label)}</strong>
      ${payload.detail ? `<span class="muted">${escapeHtml(payload.detail)}</span>` : ""}
    </div>`;
}

function renderCompanionSelect(id, companions, noneLabel, preselectSuggested = false) {
  const list = companions || [];
  let defaultRef = "";
  if (preselectSuggested && list.length > 0) {
    const picked = list.find((item) => item.suggested) || list[0];
    defaultRef = picked?.ref || "";
  }
  const options = [`<option value="">${escapeHtml(noneLabel)}</option>`];
  for (const item of list) {
    const size = formatCompanionSize(item.size);
    const suggested = item.suggested ? ` · ${t("autorepair.suggested")}` : "";
    const label = `${item.filename}${size ? ` (${size})` : ""}${suggested}`;
    const selected = defaultRef && item.ref === defaultRef ? " selected" : "";
    options.push(`<option value="${escapeHtml(item.ref)}"${selected}>${escapeHtml(label)}</option>`);
  }
  return `<select id="${id}" class="autorepair-select">${options.join("")}</select>`;
}

function autoRepairCompanionName(preview, kind, ref) {
  const list = kind === "draft" ? preview.draft_companions : preview.projector_companions;
  const found = (list || []).find((item) => String(item.ref) === String(ref));
  return found?.filename || ref;
}

function autoRepairSameStops(a, b) {
  const left = (a || []).map((s) => String(s).trim()).filter(Boolean).sort();
  const right = (b || []).map((s) => String(s).trim()).filter(Boolean).sort();
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

function autoRepairOutcomeState(preview) {
  const removeDraft = !!preview.can_remove_draft && !!$("autorepair-remove-draft")?.checked;
  const draftRef = !removeDraft
    ? selectedAutoRepairValue("autorepair-draft-select", "autorepair-draft-manual")
    : "";
  const projectorRef = !removeDraft && !preview.has_projector
    ? selectedAutoRepairValue("autorepair-projector-select", "autorepair-projector-manual")
    : "";
  const tune = !removeDraft && !!$("autorepair-tune-toggle")?.checked;
  const stopFix = preview.stop_fix || null;

  const currentCaps = new Set((preview.current_capabilities || []).map(String));
  const caps = removeDraft
    ? Array.from(currentCaps)
    : Array.from(new Set((preview.planned_capabilities || preview.current_capabilities || []).map(String)));
  if (!removeDraft && !preview.has_projector && projectorRef && !caps.includes("vision")) caps.push("vision");
  const added = caps.filter((cap) => !currentCaps.has(cap));

  const templateParts = [];
  if (preview.template_preset) templateParts.push(`format: ${preview.template_preset}`);
  if (preview.planned_renderer) templateParts.push(`renderer: ${preview.planned_renderer}`);
  if (preview.planned_parser) templateParts.push(`parser: ${preview.planned_parser}`);
  const templateDetail = templateParts.length ? ` (${templateParts.join(", ")})` : "";
  const templateText = preview.template_changed
    ? t("autorepair.outcome.template_regenerated") + templateDetail
    : t("autorepair.outcome.template_unchanged") + templateDetail;

  const input = $("stopfix-stops");
  const selectedStops = input
    ? input.value.split("\n").map((s) => s.trim()).filter(Boolean)
    : (stopFix?.proposed_stops || stopFix?.current_stops || []);
  const stopsChanged = !!stopFix?.supported
    && (!!stopFix?.needs_fix || !autoRepairSameStops(selectedStops, stopFix?.current_stops));
  let stopsText = t("autorepair.outcome.stops_unsupported");
  if (stopFix?.supported) {
    if (!stopsChanged) {
      stopsText = t("autorepair.outcome.stops_unchanged");
    } else if (selectedStops.length) {
      stopsText = t("autorepair.outcome.stops_updated", {
        count: selectedStops.length,
        stops: selectedStops.join(", "),
      });
    } else {
      stopsText = t("autorepair.outcome.stops_cleared");
    }
  }

  let draftText = t("autorepair.outcome.draft_none_selected");
  if (removeDraft) {
    draftText = t("autorepair.outcome.draft_will_remove");
  } else if (preview.has_draft && draftRef) {
    draftText = t("autorepair.outcome.draft_will_replace", {
      name: autoRepairCompanionName(preview, "draft", draftRef),
    });
  } else if (preview.has_draft) {
    draftText = t("autorepair.outcome.draft_attached", { value: preview.current_draft_num_predict || 4 });
  } else if (draftRef) {
    draftText = t("autorepair.outcome.draft_will_attach", {
      name: autoRepairCompanionName(preview, "draft", draftRef),
    });
  }

  let visionText = t("autorepair.outcome.projector_none_selected");
  if (preview.has_projector) {
    visionText = t("autorepair.outcome.projector_attached");
  } else if (projectorRef) {
    visionText = t("autorepair.outcome.projector_will_attach", {
      name: autoRepairCompanionName(preview, "projector", projectorRef),
    });
  }

  const willTune = tune && (preview.has_draft || !!draftRef);
  const tuningText = willTune
    ? t("autorepair.outcome.tuning_yes", { candidates: (preview.tuning_candidates || []).join(", ") })
    : t("autorepair.outcome.tuning_no");

  const changes = [];
  if (removeDraft) {
    changes.push(draftText);
  } else {
    if (stopsChanged) changes.push(stopsText);
    if (preview.template_changed) changes.push(templateText);
    if (draftRef) changes.push(draftText);
    if (!preview.has_projector && projectorRef) changes.push(visionText);
    if (willTune) changes.push(t("autorepair.outcome.tuning_short", { candidates: (preview.tuning_candidates || []).join(", ") }));
  }

  return {
    caps,
    added,
    capsText: caps.join(", "),
    templateText,
    stopsText,
    draftText,
    visionText,
    tuningText,
    changesText: changes.join("; "),
  };
}

function renderAutoRepairOutcome(preview) {
  const host = $("autorepair-outcome");
  if (!host || !preview) return;
  const outcome = autoRepairOutcomeState(preview);
  const capsHtml = outcome.caps.length
    ? outcome.caps.map((cap) => {
        const isNew = outcome.added.includes(cap);
        return `<span class="pill ${isNew ? "stopfix-added" : "stopfix-verdict"}">${isNew ? "+ " : ""}${escapeHtml(cap)}</span>`;
      }).join("")
    : `<span class="muted">${escapeHtml(t("autorepair.outcome.caps_none"))}</span>`;
  host.innerHTML = `<h4>${escapeHtml(t("autorepair.outcome.title"))}</h4>
    <p class="muted">${escapeHtml(t("autorepair.outcome.same_name", { name: preview.model }))}</p>
    <div class="autorepair-outcome-caps">
      <span class="muted">${escapeHtml(t("autorepair.outcome.capabilities"))}:</span>
      <span class="autorepair-outcome-pills">${capsHtml}</span>
    </div>
    <p class="muted autorepair-outcome-note">${escapeHtml(t("autorepair.outcome.capabilities_note"))}</p>
    <ul class="autorepair-outcome-list">
      <li><strong>${escapeHtml(t("autorepair.outcome.template_label"))}:</strong> ${escapeHtml(outcome.templateText)}</li>
      <li><strong>${escapeHtml(t("autorepair.outcome.stops_label"))}:</strong> ${escapeHtml(outcome.stopsText)}</li>
      <li><strong>${escapeHtml(t("autorepair.outcome.draft_label"))}:</strong> ${escapeHtml(outcome.draftText)}</li>
      <li><strong>${escapeHtml(t("autorepair.outcome.vision_label"))}:</strong> ${escapeHtml(outcome.visionText)}</li>
      <li><strong>${escapeHtml(t("autorepair.outcome.tuning_label"))}:</strong> ${escapeHtml(outcome.tuningText)}</li>
    </ul>`;
}

function renderAutoRepairPreview(preview) {
  const host = $("stopfix-result");
  if (!host) return;
  const status = $("stopfix-status");
  if (status) status.textContent = "";
  const progress = $("stopfix-preview-steps");
  if (progress) progress.innerHTML = "";

  const stopFix = preview.stop_fix || null;
  const notes = (preview.notes || []).map((n) => `<p class="stopfix-note">${escapeHtml(n)}</p>`).join("");
  const warnings = (preview.warnings || []).map((w) => `<p class="stopfix-warning">⚠️ ${escapeHtml(w)}</p>`).join("");

  const steps = (preview.steps || []).map((step) => {
    const label = t(`autorepair.step.${step.id}`) || step.id;
    const statusLabel = t(`autorepair.status.${step.status}`) || step.status;
    return `<div class="autorepair-step">
      <span class="pill stopfix-verdict ${autoRepairStatusClass(step.status)}">${escapeHtml(statusLabel)}</span>
      <div class="autorepair-step-body">
        <strong>${escapeHtml(label)}</strong>
        ${step.detail ? `<span class="muted">${escapeHtml(step.detail)}</span>` : ""}
      </div>
    </div>`;
  }).join("");

  let stopBlock = "";
  if (stopFix && !preview.probe_error) {
    const probeBlock = `<div class="stopfix-probes">
      <div class="stopfix-probe">
        <div class="stopfix-probe-title">${escapeHtml(t("stopfix.probe_current"))}</div>
        ${probePreview(stopFix.current_probe)}
      </div>
      <div class="stopfix-probe">
        <div class="stopfix-probe-title">${escapeHtml(t("stopfix.probe_nostop"))}</div>
        ${probePreview(stopFix.no_stop_probe)}
      </div>
    </div>`;

    const rows = (stopFix.candidates || []).map((c) => `<tr>
        <td class="mono stopfix-stop">${escapeHtml(c.stop)}</td>
        <td>${escapeHtml(t(`stopfix.source.${c.source}`) || c.source)}</td>
        <td><span class="pill stopfix-verdict ${stopFixVerdictClass(c.verdict)}">${escapeHtml(t(`stopfix.verdict.${c.verdict}`) || c.verdict)}</span></td>
        <td class="muted">${escapeHtml(c.evidence)}</td>
      </tr>`).join("");
    const table = rows
      ? `<table class="stopfix-table">
          <thead><tr>
            <th>${escapeHtml(t("stopfix.col_stop"))}</th>
            <th>${escapeHtml(t("stopfix.col_source"))}</th>
            <th>${escapeHtml(t("stopfix.col_verdict"))}</th>
            <th>${escapeHtml(t("stopfix.col_evidence"))}</th>
          </tr></thead>
          <tbody>${rows}</tbody>
        </table>`
      : "";

    const stopsValue = escapeHtml((stopFix.proposed_stops || []).join("\n"));
    const stopsField = stopFix.supported
      ? `<label class="stopfix-stops-label">
          <span>${escapeHtml(t("stopfix.stops_label"))}</span>
          <textarea id="stopfix-stops" class="repair-stops stopfix-stops" spellcheck="false" placeholder="${escapeHtml(t("stopfix.stops_placeholder"))}">${stopsValue}</textarea>
        </label>`
      : "";

    const diff = [
      ...(stopFix.removed_stops || []).map((s) => `<span class="pill stopfix-removed" title="${escapeHtml(t("stopfix.removed"))}">− ${escapeHtml(s)}</span>`),
      ...(stopFix.added_stops || []).map((s) => `<span class="pill stopfix-added" title="${escapeHtml(t("stopfix.added"))}">+ ${escapeHtml(s)}</span>`),
    ].join("");

    stopBlock = `
      <div class="autorepair-section">
        <h4>${escapeHtml(t("autorepair.section_stops"))}</h4>
        <div class="stopfix-head">
          <span class="pill stopfix-badge ${stopFixVerdictClass(stopFix.diagnosis === "ok" ? "safe" : stopFix.diagnosis === "stops" ? "cuts" : "inactive")}">${escapeHtml(t(`stopfix.diagnosis.${stopFix.diagnosis}`) || stopFix.diagnosis)}</span>
          ${diff ? `<div class="stopfix-diff">${diff}</div>` : ""}
        </div>
        ${probeBlock}
        ${table}
        ${stopsField}
      </div>`;
  }

  const canAttachDraft = (preview.draft_companions || []).length > 0;
  const canAttachProjector = !preview.has_projector && (preview.projector_companions || []).length > 0;

  const companions = `<div class="autorepair-section autorepair-companions">
        <h4>${escapeHtml(t("autorepair.section_companions"))}</h4>
        <label class="autorepair-field">
          <span>${escapeHtml(t("autorepair.draft_label"))}</span>
          ${canAttachDraft
            ? renderCompanionSelect("autorepair-draft-select", preview.draft_companions, preview.has_draft ? t("autorepair.draft_keep") : t("autorepair.draft_none"), !preview.has_draft)
            : preview.has_draft
              ? `<span class="muted">${escapeHtml(t("autorepair.draft_keep"))}</span>`
              : `<span class="muted">${escapeHtml(t("autorepair.draft_none_found"))}</span>`}
          <input id="autorepair-draft-manual" class="repair-input" type="text" placeholder="${escapeHtml(t("repair.draft_placeholder"))}">
          <span class="muted autorepair-hint">${escapeHtml(preview.has_draft ? t("autorepair.draft_replace_hint") : t("repair.draft_warning"))}</span>
        </label>
        ${!preview.has_projector ? `<label class="autorepair-field">
            <span>${escapeHtml(t("autorepair.vision_label"))}</span>
            ${canAttachProjector
              ? renderCompanionSelect("autorepair-projector-select", preview.projector_companions, t("autorepair.vision_none"))
              : `<span class="muted">${escapeHtml(t("autorepair.vision_none_found"))}</span>`}
            <input id="autorepair-projector-manual" class="repair-input" type="text" placeholder="${escapeHtml(t("repair.projector_placeholder"))}">
          </label>` : ""}
        <label class="autorepair-check">
          <input id="autorepair-tune-toggle" type="checkbox" checked>
          <span>${escapeHtml(t("autorepair.tune_label"))}</span>
        </label>
      </div>`;

  const modelfile = preview.modelfile
    ? `<details class="stopfix-details">
        <summary>${escapeHtml(t("stopfix.modelfile"))}</summary>
        <textarea class="repair-preview stopfix-modelfile" readonly spellcheck="false">${escapeHtml(preview.modelfile)}</textarea>
      </details>`
    : "";

  const removeDraftBlock = preview.can_remove_draft
    ? `<div class="autorepair-section autorepair-recovery">
        <label class="autorepair-check">
          <input id="autorepair-remove-draft" type="checkbox" ${preview.remove_draft_recommended ? "checked" : ""}>
          <span>${escapeHtml(t("autorepair.remove_draft_label"))}</span>
        </label>
        ${preview.probe_error ? `<p class="stopfix-warning autorepair-error">${escapeHtml(preview.probe_error)}</p>` : ""}
      </div>`
    : "";

  const probeFailed = !!preview.probe_error;
  const badgeTone = probeFailed || preview.needs_fix ? "pill-warn" : preview.supported ? "pill-good" : "pill-muted";
  const badgeText = probeFailed
    ? t("autorepair.badge_probe_failed")
    : preview.needs_fix
      ? t("autorepair.badge_repairable")
      : preview.supported ? t("autorepair.badge_ok") : t("autorepair.badge_unsupported");

  host.innerHTML = `
    <div class="stopfix-head">
      <span class="pill stopfix-badge ${badgeTone}">${escapeHtml(badgeText)}</span>
      ${(preview.missing_capabilities || []).length
        ? `<div class="stopfix-diff">${preview.missing_capabilities.map((c) => `<span class="pill stopfix-added">+ ${escapeHtml(c)}</span>`).join("")}</div>`
        : ""}
    </div>
    ${notes}
    ${warnings}
    ${removeDraftBlock}
    <div class="autorepair-steps">${steps}</div>
    ${companions}
    ${stopBlock}
    ${modelfile}
    <div class="autorepair-section autorepair-outcome" id="autorepair-outcome"></div>
    <div class="repair-actions stopfix-actions">
      <button type="button" class="primary" id="stopfix-apply-btn" disabled>${escapeHtml(t("autorepair.apply"))}</button>
      <button type="button" class="ghost" id="stopfix-retry-btn" hidden>${escapeHtml(t("stopfix.retry"))}</button>
    </div>`;

  $("stopfix-apply-btn")?.addEventListener("click", applyStopFix);
  $("stopfix-retry-btn")?.addEventListener("click", retryStopFixChat);
  ["autorepair-draft-select", "autorepair-projector-select", "autorepair-draft-manual", "autorepair-projector-manual", "autorepair-tune-toggle", "autorepair-remove-draft", "stopfix-stops"].forEach((id) => {
    $(id)?.addEventListener("change", updateAutoRepairApplyState);
    $(id)?.addEventListener("input", updateAutoRepairApplyState);
  });
  updateAutoRepairApplyState();
}

function selectedAutoRepairValue(selectId, manualId) {
  const selected = String($(selectId)?.value || "").trim();
  if (selected) return selected;
  return String($(manualId)?.value || "").trim();
}

function updateAutoRepairApplyState() {
  const preview = stopFixState?.preview;
  const btn = $("stopfix-apply-btn");
  if (!preview || !btn) return;
  if (stopFixState?.awaitingDraftChoice) {
    btn.disabled = true;
    btn.textContent = t("autorepair.choosing_draft");
    return;
  }
  const removeDraft = !!preview.can_remove_draft && !!$("autorepair-remove-draft")?.checked;
  const tuneToggle = $("autorepair-tune-toggle");
  if (tuneToggle && preview.can_remove_draft) tuneToggle.disabled = removeDraft;
  renderAutoRepairOutcome(preview);
  const draftRef = !removeDraft ? selectedAutoRepairValue("autorepair-draft-select", "autorepair-draft-manual") : "";
  const projectorRef = !removeDraft && !preview.has_projector ? selectedAutoRepairValue("autorepair-projector-select", "autorepair-projector-manual") : "";
  const tune = !removeDraft && !!tuneToggle?.checked;
  const canApply = !!preview.supported && (
    removeDraft
    || !!preview.needs_fix
    || !!draftRef
    || (!!projectorRef && !preview.has_projector)
    || (!!preview.has_draft && tune)
  );
  btn.disabled = !canApply;
  btn.textContent = canApply && removeDraft ? t("autorepair.remove_draft_apply") : (canApply ? t("autorepair.apply") : t("autorepair.nothing_to_do"));
}

async function runStopFixPreview() {
  if (!stopFixState) return;
  const status = $("stopfix-status");
  const steps = $("stopfix-preview-steps");
  if (status) status.textContent = t("autorepair.preview.connecting");
  if (steps) steps.innerHTML = "";
  let preview = null;
  try {
    await streamAutoRepairPreview(
      { model: stopFixState.model, prompt: stopFixState.prompt || "" },
      (event, payload) => {
        if (!stopFixState) return;
        if (event === "preview_progress") {
          if (status) status.textContent = "";
          renderAutoRepairPreviewStep(payload);
        } else if (event === "done") {
          preview = payload;
        }
      },
    );
    if (!stopFixState || !preview) return;
    stopFixState.preview = preview;
    renderAutoRepairPreview(preview);
  } catch (err) {
    if (status) status.textContent = t("state.error_prefix") + (err.message || String(err));
  }
}

async function streamAutoRepairPreview(body, onEvent) {
  const res = await fetch("/api/model-auto-repair/preview", {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "text/event-stream" },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    const text = await res.text().catch(() => "");
    let message = text;
    try {
      const parsed = JSON.parse(text);
      message = parsed.error || text;
    } catch { /* keep text */ }
    throw new Error(message || `HTTP ${res.status}`);
  }
  if (!res.body) throw new Error("streaming response unavailable");
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let idx;
    while ((idx = buffer.indexOf("\n\n")) >= 0) {
      const block = buffer.slice(0, idx);
      buffer = buffer.slice(idx + 2);
      let event = "message";
      let data = "";
      for (const line of block.split("\n")) {
        if (line.startsWith("event:")) event = line.slice(6).trim();
        else if (line.startsWith("data:")) data += line.slice(5).trim();
      }
      if (!data) continue;
      let payload;
      try { payload = JSON.parse(data); } catch { continue; }
      onEvent(event, payload);
      if (event === "error") throw new Error(payload?.error || "auto repair preview failed");
    }
  }
}

async function streamAutoRepairApply(body, onEvent) {
  const res = await fetch("/api/model-auto-repair/apply", {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "text/event-stream" },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    const text = await res.text().catch(() => "");
    let message = text;
    try {
      const parsed = JSON.parse(text);
      message = parsed.error || text;
    } catch { /* keep text */ }
    throw new Error(message || `HTTP ${res.status}`);
  }
  if (!res.body) throw new Error("streaming response unavailable");
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let idx;
    while ((idx = buffer.indexOf("\n\n")) >= 0) {
      const block = buffer.slice(0, idx);
      buffer = buffer.slice(idx + 2);
      let event = "message";
      let data = "";
      for (const line of block.split("\n")) {
        if (line.startsWith("event:")) event = line.slice(6).trim();
        else if (line.startsWith("data:")) data += line.slice(5).trim();
      }
      if (!data) continue;
      let payload;
      try { payload = JSON.parse(data); } catch { continue; }
      onEvent(event, payload);
      if (event === "error") throw new Error(payload?.error || "auto repair failed");
    }
  }
}

function renderAutoRepairResult(res) {
  const parts = [`<p class="stopfix-ok">✅ ${escapeHtml(t("autorepair.applied", { name: res.model }))}</p>`];
  if (res.stop_fixed) parts.push(`<p class="muted">• ${escapeHtml(t("autorepair.applied_stop"))}</p>`);
  if (res.template_changed) parts.push(`<p class="muted">• ${escapeHtml(t("autorepair.applied_template"))}</p>`);
  if ((res.added_capabilities || []).length) {
    parts.push(`<p class="muted">• ${escapeHtml(t("autorepair.applied_caps", { caps: res.added_capabilities.join(", ") }))}</p>`);
  }
  if ((res.capabilities || []).length) {
    parts.push(`<p class="muted">• ${escapeHtml(t("autorepair.applied_final_caps", { caps: res.capabilities.join(", ") }))}</p>`);
  }
  if (res.draft_attached) parts.push(`<p class="muted">• ${escapeHtml(t("autorepair.applied_draft"))}</p>`);
  if (res.projector_attached) parts.push(`<p class="muted">• ${escapeHtml(t("autorepair.applied_projector"))}</p>`);

  if ((res.draft_tuning || []).length) {
    const best = Number(res.draft_num_predict || 0);
    const rows = res.draft_tuning.map((row) => {
      const isBest = Number(row.draft_num_predict) === best && !row.error;
      return `<tr${isBest ? ` class="autorepair-best"` : ""}>
        <td class="mono">${escapeHtml(String(row.draft_num_predict))}</td>
        <td>${row.error ? "—" : escapeHtml(Number(row.tokens_per_second || 0).toFixed(2))}</td>
        <td>${row.error ? "—" : escapeHtml(String(row.eval_count || 0))}</td>
        <td class="muted">${escapeHtml(row.error || (isBest ? t("autorepair.tuning_best_row") : ""))}</td>
      </tr>`;
    }).join("");
    parts.push(`<div class="autorepair-section">
      <h4>${escapeHtml(t("autorepair.tuning_title"))}</h4>
      <table class="stopfix-table">
        <thead><tr>
          <th>${escapeHtml(t("autorepair.tuning_col_value"))}</th>
          <th>${escapeHtml(t("autorepair.tuning_col_tps"))}</th>
          <th>${escapeHtml(t("autorepair.tuning_col_tokens"))}</th>
          <th>${escapeHtml(t("autorepair.tuning_col_note"))}</th>
        </tr></thead>
        <tbody>${rows}</tbody>
      </table>
      <p class="muted">${escapeHtml(t("autorepair.tuning_saved", { value: best }))}</p>
    </div>`);
  }

  if ((res.warnings || []).length) {
    parts.push(res.warnings.map((w) => `<p class="stopfix-warning">⚠️ ${escapeHtml(w)}</p>`).join(""));
  }
  if (res.verify) {
    parts.push(`<div class="stopfix-probe">
      <div class="stopfix-probe-title">${escapeHtml(t("autorepair.verify_title"))}</div>
      ${probePreview(res.verify)}
    </div>`);
  }
  if (res.backup_path) {
    parts.push(`<p class="muted stopfix-backup">${escapeHtml(t("stopfix.backup", { path: res.backup_path }))}</p>`);
  }
  return parts.join("");
}

function autoRepairTuningCandidates() {
  const list = stopFixState?.preview?.tuning_candidates;
  if (Array.isArray(list) && list.length) return list.map(Number).filter(Number.isFinite);
  return [0, 1, 2, 3, 4, 5, 6, 7, 8];
}

function initAutoRepairLiveTuning(host) {
  if (!host || !stopFixState) return;
  const candidates = autoRepairTuningCandidates();
  const rows = new Map();
  for (const value of candidates) rows.set(String(value), { value, status: "pending" });
  stopFixState.liveTuning = { candidates: candidates.slice(), rows, best: null, bestTps: 0, running: null };
  host.innerHTML = `<div id="autorepair-live-tuning" class="autorepair-section autorepair-live-tuning">
    <h4>${escapeHtml(t("autorepair.tuning_live_title"))}</h4>
    <table class="stopfix-table autorepair-live-table">
      <thead><tr>
        <th>${escapeHtml(t("autorepair.tuning_col_value"))}</th>
        <th>${escapeHtml(t("autorepair.tuning_col_tps"))}</th>
        <th>${escapeHtml(t("autorepair.tuning_col_tokens"))}</th>
        <th>${escapeHtml(t("autorepair.tuning_col_note"))}</th>
      </tr></thead>
      <tbody id="autorepair-live-tuning-body">${renderAutoRepairLiveTuningRows()}</tbody>
    </table>
    <p class="muted" id="autorepair-live-tuning-summary">${escapeHtml(t("autorepair.tuning_live_waiting"))}</p>
  </div>`;
  host.scrollIntoView({ block: "nearest", behavior: "smooth" });
}

function renderAutoRepairLiveTuningRows() {
  const live = stopFixState?.liveTuning;
  if (!live) return "";
  return live.candidates.map((value) => {
    const row = live.rows.get(String(value)) || { value, status: "pending" };
    const isBest = live.best !== null && Number(live.best) === Number(value);
    const cls = ["autorepair-live-row", `autorepair-live-${row.status}`];
    if (isBest) cls.push("autorepair-best");
    let note = t("autorepair.tuning_status_pending");
    if (row.status === "running") {
      note = `<span class="stopfix-spinner" aria-hidden="true"></span>${escapeHtml(t("autorepair.tuning_status_running"))}`;
    } else if (row.error) {
      note = escapeHtml(row.error);
    } else if (row.status === "done") {
      note = escapeHtml(isBest ? t("autorepair.tuning_best_row") : t("autorepair.tuning_status_done"));
    } else {
      note = escapeHtml(note);
    }
    const hasTiming = row.status === "done" && !row.error;
    return `<tr data-tune-value="${escapeHtml(String(value))}" class="${cls.join(" ")}">
      <td class="mono">${escapeHtml(String(value))}</td>
      <td>${hasTiming ? escapeHtml(Number(row.tokens_per_second || 0).toFixed(2)) : "—"}</td>
      <td>${hasTiming ? escapeHtml(String(row.eval_count || 0)) : "—"}</td>
      <td class="muted">${note}</td>
    </tr>`;
  }).join("");
}

function renderAutoRepairLiveTuningSummary() {
  const live = stopFixState?.liveTuning;
  if (!live) return "";
  if (live.best !== null) {
    return t("autorepair.tuning_live_best", {
      value: live.best,
      tps: Number(live.bestTps || 0).toFixed(2),
    });
  }
  if (live.running !== null) return t("autorepair.tuning_live_running");
  return t("autorepair.tuning_live_waiting");
}

function updateAutoRepairLiveTuning(payload) {
  const live = stopFixState?.liveTuning;
  if (!live || payload?.draft_num_predict === undefined) return;
  const value = Number(payload.draft_num_predict);
  if (!Number.isFinite(value)) return;
  const key = String(value);
  if (!live.rows.has(key)) {
    live.candidates.push(value);
    live.rows.set(key, { value, status: "pending" });
  }
  const row = live.rows.get(key);
  if (payload.status === "running") {
    row.status = "running";
    live.running = value;
  } else if (payload.status === "done") {
    row.status = payload.error ? "error" : "done";
    row.tokens_per_second = Number(payload.tokens_per_second || 0);
    row.eval_count = Number(payload.eval_count || 0);
    row.error = payload.error || "";
    if (live.running === value) live.running = null;
    if (payload.error && live.best !== null && Number(live.best) === value) {
      live.best = null;
      live.bestTps = 0;
    }
    if (payload.best !== undefined && payload.best !== null) {
      live.best = Number(payload.best);
      live.bestTps = Number(payload.best_tokens_per_second || 0);
    }
  }
  const body = $("autorepair-live-tuning-body");
  if (body) body.innerHTML = renderAutoRepairLiveTuningRows();
  const summary = $("autorepair-live-tuning-summary");
  if (summary) summary.textContent = renderAutoRepairLiveTuningSummary();
}

function renderAutoRepairDraftChoice(result) {
  const host = $("autorepair-draft-choice");
  if (!host) return;
  const tuning = Array.isArray(result.draft_tuning) ? result.draft_tuning : [];
  const rows = tuning.filter((row) => !row.error).sort((a, b) => Number(b.tokens_per_second || 0) - Number(a.tokens_per_second || 0));
  if (!rows.length) return;
  const recommended = Number(result.draft_num_predict ?? rows[0].draft_num_predict);
  const options = rows.map((row) => {
    const value = Number(row.draft_num_predict);
    const tps = Number(row.tokens_per_second || 0).toFixed(2);
    const best = value === recommended ? ` · ${t("autorepair.tuning_choice_recommended")}` : "";
    return `<option value="${value}"${value === recommended ? " selected" : ""}>${escapeHtml(`${value} — ${tps} tok/s${best}`)}</option>`;
  }).join("");
  host.innerHTML = `<div class="autorepair-section autorepair-draft-choice-card">
    <h4>${escapeHtml(t("autorepair.tuning_choice_title"))}</h4>
    <p class="muted">${escapeHtml(t("autorepair.tuning_choice_hint"))}</p>
    <label class="autorepair-field"><span>${escapeHtml(t("autorepair.tuning_choice_label"))}</span>
      <select id="autorepair-choice-select" class="autorepair-select">${options}</select>
    </label>
    <div class="repair-actions">
      <button type="button" class="primary" id="autorepair-choice-save">${escapeHtml(t("autorepair.tuning_choice_save"))}</button>
      <button type="button" class="ghost" id="autorepair-choice-cancel">${escapeHtml(t("autorepair.tuning_choice_cancel"))}</button>
    </div>
  </div>`;
  $("autorepair-choice-save")?.addEventListener("click", () => {
    const value = Number($("autorepair-choice-select")?.value ?? recommended);
    void saveChosenDraftChoice(result, value);
  });
  $("autorepair-choice-cancel")?.addEventListener("click", () => closeStopFixModal());
  host.scrollIntoView({ block: "nearest", behavior: "smooth" });
}

async function saveChosenDraftChoice(pending, value) {
  if (!stopFixState || stopFixState.applying) return;
  const choiceHost = $("autorepair-draft-choice");
  const saveBtn = $("autorepair-choice-save");
  const cancelBtn = $("autorepair-choice-cancel");
  stopFixState.applying = true;
  if (saveBtn) { saveBtn.disabled = true; saveBtn.textContent = t("autorepair.tuning_choice_saving"); }
  if (cancelBtn) cancelBtn.disabled = true;
  setAutoRepairStatusText(t("autorepair.tuning_choice_saving_value", { value }));
  const restoreButtons = () => {
    if (saveBtn) { saveBtn.disabled = false; saveBtn.textContent = t("autorepair.tuning_choice_save"); }
    if (cancelBtn) cancelBtn.disabled = false;
  };
  try {
    let result = null;
    await streamAutoRepairApply({
      model: pending.model,
      prompt: stopFixState.prompt || "",
      confirm: true,
      draft_num_predict: value,
      tune_draft: false,
    }, (event, payload) => {
      if (event === "progress") {
        const stageKey = `autorepair.stage.${payload.stage}`;
        setAutoRepairStatusText(t(stageKey) || payload.stage);
      } else if (event === "error") {
        throw new Error(payload?.error || String(payload || ""));
      } else if (event === "done") {
        result = payload;
      }
    });
    if (!result) throw new Error("auto repair finished without a result");
    if (typeof refreshModels === "function") await refreshModels().catch(() => {});
    const tuning = Array.isArray(pending.draft_tuning) ? pending.draft_tuning : [];
    const chosen = tuning.find((row) => Number(row.draft_num_predict) === Number(value));
    const modelName = result.model || pending.model;
    let message = t("autorepair.toast_applied_tuned", {
      name: modelName,
      count: tuning.length || 1,
      draft: value,
    });
    if (chosen && Number(chosen.tokens_per_second) > 0) {
      message += ` (${Number(chosen.tokens_per_second).toFixed(2)} tok/s)`;
    }
    const breakdown = tuning
      .filter((row) => !row.error)
      .map((row) => `${row.draft_num_predict}=${Number(row.tokens_per_second || 0).toFixed(2)} tok/s`)
      .join(" · ");
    if (breakdown) message += ` · ${t("autorepair.toast_tuning_breakdown", { results: breakdown })}`;
    const warnings = result.warnings || [];
    closeStopFixModal();
    if (typeof toast === "function") {
      toast(message, "success");
      if (warnings.length) toast(warnings.join(" "), "warning");
    }
  } catch (err) {
    if (stopFixState) stopFixState.applying = false;
    if (choiceHost) {
      const errorHtml = `<p class="stopfix-warning autorepair-error autorepair-choice-error">⚠️ ${escapeHtml(t("state.error_prefix") + (err.message || String(err)))}</p>`;
      const existing = choiceHost.querySelector(".autorepair-choice-error");
      if (existing) existing.outerHTML = errorHtml;
      else choiceHost.insertAdjacentHTML("afterbegin", errorHtml);
    }
    setAutoRepairStatusText(t("autorepair.tuning_choice_error"));
    restoreButtons();
  } finally {
    if (stopFixState) stopFixState.applying = false;
  }
}

async function applyStopFix() {
  if (!stopFixState || stopFixState.applying) return;
  const model = stopFixState.model;
  const preview = stopFixState.preview || {};
  const input = $("stopfix-stops");
  let stops;
  if (input) {
    stops = input.value.split("\n").map((s) => s.trim()).filter((s) => s.length > 0);
  } else if (preview.stop_fix?.supported) {
    stops = preview.stop_fix.proposed_stops || [];
  }
  const removeDraft = !!preview.can_remove_draft && !!$("autorepair-remove-draft")?.checked;
  const draft = !removeDraft
    ? selectedAutoRepairValue("autorepair-draft-select", "autorepair-draft-manual")
    : "";
  const projector = !removeDraft && !preview.has_projector
    ? selectedAutoRepairValue("autorepair-projector-select", "autorepair-projector-manual")
    : "";
  const tuneToggle = $("autorepair-tune-toggle");
  const tuneDraft = removeDraft ? false : (tuneToggle ? !!tuneToggle.checked : true);

  const outcome = autoRepairOutcomeState(preview);
  const confirmText = t("autorepair.confirm", {
    name: model,
    caps: outcome.capsText || t("autorepair.outcome.caps_none"),
    changes: outcome.changesText || t("autorepair.outcome.no_changes"),
  });
  const { ok } = await askConfirm({
    title: removeDraft ? t("autorepair.remove_draft_apply") : t("autorepair.apply"),
    text: confirmText,
    okText: removeDraft ? t("autorepair.remove_draft_apply") : t("autorepair.apply"),
    okClass: removeDraft ? "danger" : "primary",
    mono: model,
  });
  if (!ok) return;

  const btn = $("stopfix-apply-btn");
  const resultHost = $("stopfix-apply-result");
  const statusHost = $("stopfix-status");
  stopFixState.applying = true;
  if (btn) {
    btn.disabled = true;
    btn.textContent = t("autorepair.applying");
  }
  const setStage = (text) => {
    setAutoRepairStatusText(text);
  };
  setStage(t("autorepair.applying"));
  if (resultHost) resultHost.innerHTML = "";
  const choiceHost = $("autorepair-draft-choice");
  if (choiceHost) choiceHost.innerHTML = "";
  if (resultHost) resultHost.scrollIntoView({ block: "nearest", behavior: "smooth" });
  stopFixState.liveTuning = null;
  stopFixState.awaitingDraftChoice = false;
  stopFixState.pendingDraftChoice = null;
  try {
    const body = {
      model,
      prompt: stopFixState.prompt || "",
      draft: draft || undefined,
      projector: projector || undefined,
      attach_draft: !removeDraft && !!draft,
      attach_projector: !removeDraft && !!projector,
      tune_draft: tuneDraft,
      choose_draft: !removeDraft && tuneDraft,
      confirm: true,
    };
    if (removeDraft) body.remove_draft = true;
    if (stops !== undefined) body.stops = stops;
    let result = null;
    await streamAutoRepairApply(body, (event, payload) => {
      if (event === "progress") {
        const stageKey = `autorepair.stage.${payload.stage}`;
        setStage(t(stageKey) || payload.stage);
      } else if (event === "draft_tuning") {
        if (!stopFixState.liveTuning && resultHost) initAutoRepairLiveTuning(resultHost);
        if (payload.status === "running") {
          setStage(t("autorepair.tuning_testing", { value: payload.draft_num_predict }));
        }
        updateAutoRepairLiveTuning(payload);
      } else if (event === "done") {
        result = payload;
      }
    });
    if (!result) throw new Error("auto repair finished without a result");
    if (result.awaiting_draft_choice) {
      if (typeof refreshModels === "function") await refreshModels().catch(() => {});
      stopFixState.awaitingDraftChoice = true;
      stopFixState.pendingDraftChoice = result;
      setAutoRepairStatusText(t("autorepair.tuning_choice_status"));
      renderAutoRepairDraftChoice(result);
      return;
    }
    if (typeof refreshModels === "function") await refreshModels().catch(() => {});
    const tuning = Array.isArray(result.draft_tuning) ? result.draft_tuning : [];
    const draftValue = Number(result.draft_num_predict ?? 0);
    const tuningBest = tuning.find((row) => !row.error && Number(row.draft_num_predict) === draftValue);
    const tuningValid = tuning.some((row) => !row.error);
    let message;
    if (result.draft_removed) {
      message = t("autorepair.toast_draft_removed", { name: result.model });
    } else if (tuning.length > 0 && tuningValid) {
      message = t("autorepair.toast_applied_tuned", {
        name: result.model,
        count: tuning.length,
        draft: draftValue,
      });
      if (tuningBest && Number(tuningBest.tokens_per_second) > 0) {
        message += ` (${Number(tuningBest.tokens_per_second).toFixed(2)} tok/s)`;
      }
    } else if (draftValue > 0) {
      message = t("autorepair.toast_applied_draft", { name: result.model, draft: draftValue });
    } else {
      message = t("autorepair.toast_applied", { name: result.model });
    }
    const tuningBreakdown = result.draft_removed ? "" : tuning
      .filter((row) => !row.error)
      .map((row) => `${row.draft_num_predict}=${Number(row.tokens_per_second || 0).toFixed(2)} tok/s`)
      .join(" · ");
    if (tuningBreakdown) {
      message += ` · ${t("autorepair.toast_tuning_breakdown", { results: tuningBreakdown })}`;
    }
    const warnings = result.warnings || [];
    closeStopFixModal();
    if (typeof toast === "function") {
      toast(message, "success");
      if (warnings.length) toast(warnings.join(" "), "warning");
    }
  } catch (err) {
    if (statusHost) statusHost.textContent = "";
    if (resultHost) {
      resultHost.innerHTML = `<p class="stopfix-warning autorepair-error">⚠️ ${escapeHtml(t("state.error_prefix") + (err.message || String(err)))}</p>`;
      resultHost.scrollIntoView({ block: "nearest", behavior: "smooth" });
    }
  } finally {
    if (stopFixState) stopFixState.applying = false;
    if (btn) {
      btn.disabled = false;
      updateAutoRepairApplyState();
    }
  }
}

function retryStopFixChat() {
  const msgId = stopFixState?.msgId || "";
  closeStopFixModal();
  if (msgId && typeof regenerateLastAssistantMessage === "function") {
    void regenerateLastAssistantMessage(msgId);
  }
}

function openStopFixModal(model, prompt = "", msgId = "") {
  const modal = $("stopfix-modal");
  if (!modal) return;
  const name = String(model || "").trim();
  if (!name) return;
  stopFixState = { model: name, prompt: prompt || "", msgId: msgId || "", preview: null, applying: false, awaitingDraftChoice: false, pendingDraftChoice: null };
  $("stopfix-modal-title").textContent = `${t("stopfix.title")} · ${name}`;
  $("stopfix-modal-body").innerHTML = renderAutoRepairShell(name);
  modal.hidden = false;
  void runStopFixPreview();
}

function closeStopFixModal() {
  const modal = $("stopfix-modal");
  if (!modal) return;
  modal.hidden = true;
  const body = $("stopfix-modal-body");
  if (body) body.innerHTML = "";
  stopFixState = null;
}

window.openStopFixModal = openStopFixModal;
window.closeStopFixModal = closeStopFixModal;

document.addEventListener("DOMContentLoaded", () => {
  $("stopfix-modal-x")?.addEventListener("click", closeStopFixModal);
  $("stopfix-modal-close")?.addEventListener("click", closeStopFixModal);
});
