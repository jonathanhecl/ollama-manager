"use strict";

// ---------- detail ----------
function openDetail(name) {
  activeName = name;
  const panel = $("detail-panel");
  panel.hidden = false;
  const m = models.find(x => x.name === name);
  const isExternal = !!(m && m.is_external);
  $("detail-name").textContent = (isExternal && m.remote_name) ? m.remote_name : name;

  if ($("detail-ext-clone")) {
    $("detail-ext-clone").hidden = !isExternal;
    $("detail-ext-clone").dataset.name = name;
    $("detail-ext-clone").title = t("detail.clone_external_title");
  }
  if ($("detail-ext-edit")) {
    $("detail-ext-edit").hidden = !isExternal;
    $("detail-ext-edit").dataset.name = name;
    $("detail-ext-edit").title = t("detail.edit_external_title");
  }
  if ($("detail-delete")) {
    $("detail-delete").hidden = false;
    $("detail-delete").dataset.name = name;
    $("detail-delete").title = isExternal ? t("detail.delete_external_title") : t("detail.delete_title");
  }
  if ($("detail-chat")) {
    $("detail-chat").hidden = false;
    $("detail-chat").dataset.name = name;
  }
  if ($("detail-modelfile")) {
    $("detail-modelfile").hidden = isExternal;
    $("detail-modelfile").dataset.name = name;
    const isCustom = !!(m && m.is_custom || (typeof isFixedModelName === "function" && isFixedModelName(name)));
    $("detail-modelfile").title = isCustom ? (t("modelfile.edit_title", { name }) || `Edit Modelfile (${name})`) : t("modelfile.derive_title");
  }
  if ($("detail-archive")) {
    $("detail-archive").hidden = isExternal;
    $("detail-archive").dataset.name = name;
    const isArchived = !!(m && m.archived);
    $("detail-archive").textContent = isArchived ? "📥" : "📦";
    $("detail-archive").title = isArchived ? t("detail.unarchive_title") : t("detail.archive_title");
  }
  $("detail-body").innerHTML = `<div class="muted">${escapeHtml(t("state.loading"))}</div>`;
  document.querySelectorAll("tbody tr.row").forEach((tr) => {
    tr.classList.toggle("active", tr.dataset.name === name);
  });
  api("/api/models/" + encodeURIComponent(name)).then(renderDetail).catch((e) => {
    $("detail-body").innerHTML = `<div class="muted">${escapeHtml(t("state.error_prefix") + e.message)}</div>`;
  });
}

function modelHomepageUrl(name, isCustom) {
  if (!name) return "";
  let cleanName = String(name).trim();
  if (cleanName.startsWith("https://ollama.com/library/")) {
    cleanName = cleanName.slice("https://ollama.com/library/".length);
  } else if (cleanName.startsWith("https://ollama.com/")) {
    cleanName = cleanName.slice("https://ollama.com/".length);
  } else if (cleanName.startsWith("http://ollama.com/library/")) {
    cleanName = cleanName.slice("http://ollama.com/library/".length);
  } else if (cleanName.startsWith("http://ollama.com/")) {
    cleanName = cleanName.slice("http://ollama.com/".length);
  }

  let base = cleanName.split(":")[0];
  if (base.startsWith("hf.co/") || base.startsWith("huggingface.co/")) {
    const repo = base.replace(/^(hf\.co|huggingface\.co)\//, "");
    return repo ? "https://huggingface.co/" + repo : "";
  }
  if (isCustom || (typeof isFixedModelName === "function" && isFixedModelName(cleanName))) {
    return "";
  }
  if (base.includes("/")) {
    return "https://ollama.com/" + base;
  }
  return base ? "https://ollama.com/library/" + base : "";
}
window.modelHomepageUrl = modelHomepageUrl;

function getHFRepoFromModel(name) {
  if (!name) return "";
  let clean = String(name).trim();
  if (clean.startsWith("https://ollama.com/") || clean.startsWith("http://ollama.com/")) {
    clean = clean.replace(/^https?:\/\/ollama\.com\/(library\/)?/, "");
  }
  const base = clean.split(":")[0];
  if (/^(hf\.co|huggingface\.co)\//i.test(base)) {
    return base.replace(/^(hf\.co|huggingface\.co)\//i, "").trim();
  }
  return "";
}

const _hfRepoCache = new Map();

function loadHFRepoUpdatedDate(modelName, repoId) {
  const applyData = (data) => {
    if (activeName !== modelName) return;
    const el = $("detail-hf-updated");
    const textEl = $("detail-hf-updated-text");
    if (!el || !textEl) return;
    const raw = data?.last_modified;
    if (raw && !String(raw).startsWith("0001")) {
      const relTime = fmtRelativeTime(raw);
      const fullDate = fmtDateTimeFull(raw);
      const label = relTime && relTime !== "—" ? (t("hf.updated", { time: relTime }) || relTime) : fullDate;
      const tip = fullDate && fullDate !== "—" ? (t("hf.updated", { time: fullDate }) || fullDate) : "";
      el.classList.remove("muted");
      textEl.textContent = label;
      el.title = tip;
    } else {
      textEl.textContent = "—";
    }
  };

  if (_hfRepoCache.has(repoId)) {
    applyData(_hfRepoCache.get(repoId));
    return;
  }

  api(`/api/hf/model?id=${encodeURIComponent(repoId)}`)
    .then((data) => {
      _hfRepoCache.set(repoId, data);
      applyData(data);
    })
    .catch(() => {
      if (activeName === modelName) {
        const textEl = $("detail-hf-updated-text");
        if (textEl) textEl.textContent = "—";
      }
    });
}

function isBlobOrLocalPath(s) {
  if (!s || typeof s !== "string") return false;
  const str = s.trim().toLowerCase();
  return str.startsWith("/") || str.startsWith("\\") || str.startsWith("~") ||
         str.includes("/blobs/") || str.includes("\\blobs\\") ||
         str.includes("/.ollama/") || str.includes("\\.ollama\\") ||
         str.includes("sha256-") || str.includes("sha256:") ||
         /^[a-z]:[/\\]/i.test(str) ||
         str.endsWith(".gguf") || str.endsWith(".bin") || str.endsWith(".safetensors");
}
window.isBlobOrLocalPath = isBlobOrLocalPath;

function renderDetail(d) {
  const m = models.find((x) => x.name === d.name) || {};
  const isExternal = !!(d.is_external || m.is_external);
  const isCustom = !!(d.is_custom || m.is_custom || (typeof isFixedModelName === "function" && isFixedModelName(d.name)));
  let baseModel = d.base_model || m.base_model || (typeof isFixedModelName === "function" && isFixedModelName(d.name) ? (typeof fixedBaseName === "function" ? fixedBaseName(d.name) : "") : "");
  if (baseModel && isBlobOrLocalPath(baseModel)) {
    baseModel = "";
  }
  if (baseModel && (!baseModel.includes(":") || baseModel.endsWith(":latest")) && typeof models !== "undefined" && Array.isArray(models)) {
    const prefix = baseModel.replace(/:latest$/, "");
    const match = models.find(x => x && x.name !== d.name && (x.name === prefix || x.name === prefix + ":latest"));
    if (match) baseModel = match.name;
  }

  const parentNameEl = $("detail-parent-name");
  if (parentNameEl) {
    if (isCustom && baseModel) {
      parentNameEl.textContent = `↳ ${baseModel}`;
      parentNameEl.title = t("models.custom_based_on", { base: baseModel });
      parentNameEl.hidden = false;
    } else {
      parentNameEl.textContent = "";
      parentNameEl.hidden = true;
    }
  }

  const stateText = isExternal
    ? (d.disabled
      ? `<span class="badge" style="background:rgba(234,179,8,0.15);color:#facc15;border:1px solid rgba(234,179,8,0.4);">${escapeHtml(t("settings.ext_model_paused_badge"))}</span>`
      : `<span class="badge" style="background:rgba(192,132,252,0.15);color:#c084fc;border:1px solid rgba(192,132,252,0.4);">${escapeHtml(externalProviderLabel(d.provider || m.provider))}</span>`)
    : (m.loaded ? t("detail.loaded_vram", { size: fmtBytes(m.size_vram) }) : t("detail.not_loaded"));
  const lastUsedVal = (d.last_used_at || m.last_used_at)
    ? fmtDateTimeFull(d.last_used_at || m.last_used_at)
    : "—";
  const draftAttached = !!(d.draft_attached ?? m.draft_attached);
  const draftNum = Number(d.draft_num_predict ?? m.draft_num_predict ?? 4);
  const draftEditBtn = draftAttached
    ? ` <button type="button" class="ghost detail-draft-edit" data-name="${escapeHtml(d.name)}" data-value="${escapeHtml(String(draftNum))}" title="${escapeHtml(t("detail.draft_edit_title"))}">✎ ${escapeHtml(t("detail.draft_edit_btn"))}</button>`
    : "";
  const draftVal = draftAttached
    ? `${escapeHtml(t("detail.draft_attached_value", { value: draftNum }))}${draftEditBtn}`
    : escapeHtml(t("detail.draft_none"));

  const recordToksNum = Number(d.record_tokens_per_sec || m.record_tokens_per_sec) || 0;
  const recordCharsNum = Number(d.record_chars_per_sec || m.record_chars_per_sec) || 0;
  const recordToksVal = recordToksNum > 0
    ? `${recordToksNum.toFixed(1)} tok/s${(d.record_tokens_per_sec_at || m.record_tokens_per_sec_at) ? ` (${fmtDate(d.record_tokens_per_sec_at || m.record_tokens_per_sec_at)})` : ""}`
    : recordCharsNum > 0
      ? `${Math.round(recordCharsNum)} chars/s${(d.record_chars_per_sec_at || m.record_chars_per_sec_at) ? ` (${fmtDate(d.record_chars_per_sec_at || m.record_chars_per_sec_at)})` : ""}`
      : "—";
  const minColdLoadVal = (!isExternal && (d.min_cold_load_ms || m.min_cold_load_ms) > 0)
    ? `${fmtColdLoad(d.min_cold_load_ms || m.min_cold_load_ms)}${(d.min_cold_load_at || m.min_cold_load_at) ? ` (${fmtDate(d.min_cold_load_at || m.min_cold_load_at)})` : ""}`
    : "—";
  const isDecisionModel = (d.capabilities || []).some((c) => String(c).toLowerCase() === "decision");
  const decisionCalls = Number(d.decision_calls) || 0;
  const decisionAvgMs = Number(d.decision_avg_ms) || 0;
  const decisionMinMs = Number(d.decision_min_ms) || 0;
  const decisionMaxMs = Number(d.decision_max_ms) || 0;
  const decisionQps = Number(d.decision_questions_per_sec) || 0;
  const decisionColdMs = Number(d.decision_cold_ms) || 0;
  const decisionTokens = (Number(d.decision_input_tokens) || 0) + (Number(d.decision_output_tokens) || 0);
  const fmtMs = (v) => (v > 0 ? `${Math.round(v)} ms` : "—");
  const decisionLatencyVal = decisionAvgMs > 0
    ? `${fmtMs(decisionAvgMs)}${decisionQps > 0 ? ` · ${decisionQps.toFixed(2)} dec/s` : ""}`
    : "—";
  const decisionRangeVal = (decisionMinMs > 0 || decisionMaxMs > 0)
    ? `${fmtMs(decisionMinMs)} – ${fmtMs(decisionMaxMs)}`
    : "—";
  const decisionCallsVal = decisionCalls > 0
    ? `${decisionCalls.toLocaleString()} (${(Number(d.decision_questions) || 0).toLocaleString()} q)`
    : "—";
  const decisionTokensVal = decisionTokens > 0
    ? `${decisionTokens.toLocaleString()} (in ${(Number(d.decision_input_tokens) || 0).toLocaleString()} · out ${(Number(d.decision_output_tokens) || 0).toLocaleString()})`
    : "—";
  const decisionColdVal = decisionColdMs > 0
    ? `${fmtMs(decisionColdMs)}${d.decision_cold_at ? ` (${fmtDate(d.decision_cold_at)})` : ""}`
    : "—";
  const isSpeechModel = [...(d.capabilities || []), ...(m.capabilities || [])].some((c) => String(c).toLowerCase() === "speech");
  const speechCalls = Number(d.speech_calls || m.speech_calls) || 0;
  const speechAvgMs = Number(d.speech_avg_ms || m.speech_avg_ms) || 0;
  const speechMinMs = Number(d.speech_min_ms || m.speech_min_ms) || 0;
  const speechMaxMs = Number(d.speech_max_ms || m.speech_max_ms) || 0;
  const speechCps = Number(d.speech_chars_per_sec || m.speech_chars_per_sec) || 0;
  const speechColdMs = Number(d.speech_cold_ms || m.speech_cold_ms) || 0;
  const speechChars = Number(d.speech_input_chars || m.speech_input_chars) || 0;
  const speechAudioBytes = Number(d.speech_audio_bytes || m.speech_audio_bytes) || 0;
  const speechRespVal = speechAvgMs > 0
    ? `${fmtMs(speechAvgMs)}${speechCps > 0 ? ` · ${Math.round(speechCps)} chars/s` : ""}`
    : "—";
  const speechRangeVal = (speechMinMs > 0 || speechMaxMs > 0)
    ? `${fmtMs(speechMinMs)} – ${fmtMs(speechMaxMs)}`
    : "—";
  const speechCallsVal = speechCalls > 0
    ? `${speechCalls.toLocaleString()}${speechChars > 0 ? ` (${speechChars.toLocaleString()} chars)` : ""}`
    : "—";
  const speechAudioVal = speechAudioBytes > 0 ? fmtBytes(speechAudioBytes) : "—";
  const speechColdVal = speechColdMs > 0
    ? `${fmtMs(speechColdMs)}${(d.speech_cold_at || m.speech_cold_at) ? ` (${fmtDate(d.speech_cold_at || m.speech_cold_at)})` : ""}`
    : "—";
  const siteUrl = !isExternal ? modelHomepageUrl(d.name, isCustom) : "";
  const hostLabel = siteUrl ? (siteUrl.startsWith("https://huggingface.co") ? "Hugging Face" : "Ollama") : "";
  let hfRepoId = getHFRepoFromModel(d.name);
  if (!hfRepoId && baseModel) hfRepoId = getHFRepoFromModel(baseModel);
  if (!hfRepoId && siteUrl && siteUrl.startsWith("https://huggingface.co/")) {
    hfRepoId = siteUrl.replace("https://huggingface.co/", "").trim();
  }
  const rows = [];
  if (isExternal) {
    rows.push([t("detail.external_model"), `<span class="model-external-tag">${escapeHtml(externalProviderLabel(d.provider || m.provider))}</span> <span class="muted" style="margin-left: 6px;">${escapeHtml(t("detail.external_desc"))}</span>`, false]);
    rows.push([t("detail.endpoint_url"), `<span class="mono">${escapeHtml(d.url || m.url || "—")}</span>`, false]);
    rows.push([t("detail.state"), stateText, false]);
    rows.push([t("detail.record_tokens"), recordToksVal, false]);
    rows.push([t("detail.last_used"), lastUsedVal, false]);
    rows.push([t("detail.modified"), d.modified_at ? new Date(d.modified_at).toLocaleString() : "—", false]);
  } else {
    if (isCustom) {
      const customDesc = baseModel ? t("detail.custom_from_base", { base: baseModel }) : t("detail.type_custom");
      rows.push([t("detail.custom_model"), `<span class="model-custom-tag">${escapeHtml(t("models.custom_badge"))}</span> <span class="muted" style="margin-left: 6px;">${escapeHtml(customDesc)}</span>`, false]);
    }
    rows.push(
      [t("detail.family"), d.details?.family || "—", false],
      [t("detail.architecture"), d.architecture || "—", false],
      [t("detail.params"), d.details?.parameter_size || (d.parameter_count ? `${(d.parameter_count / 1e9).toFixed(2)}B` : "—"), false],
      [t("detail.quant"), d.details?.quantization_level || "—", false],
      [t("detail.format"), d.details?.format || "—", false],
      [t("detail.draft"), draftVal, false],
      [t("detail.context"), fmtCtx(d.context_length), false],
      [t("detail.size"), fmtBytes(m.size), false],
      ...((Array.isArray(d.voices) && d.voices.length > 1) ? [
        [t("detail.voices"), d.voices.map((v) => escapeHtml(String(v))).join(", "), false],
      ] : []),
      [t("detail.record_tokens"), recordToksVal, false],
      [t("detail.min_cold_load"), minColdLoadVal, false],
      [t("detail.last_used"), lastUsedVal, false],
      ...((isDecisionModel || decisionCalls > 0) ? [
        [t("analytics.usage_stat_decision_avg"), decisionLatencyVal, false],
        [t("analytics.usage_stat_decision_min"), decisionRangeVal, false],
        [t("analytics.usage_stat_decision_calls"), decisionCallsVal, false],
        [t("analytics.usage_stat_decision_tokens"), decisionTokensVal, false],
        [t("analytics.usage_stat_decision_cold"), decisionColdVal, false],
      ] : []),
      ...((isSpeechModel || speechCalls > 0) ? [
        [t("analytics.usage_stat_speech_avg"), speechRespVal, false],
        [t("analytics.usage_stat_speech_range"), speechRangeVal, false],
        [t("analytics.usage_stat_speech_calls"), speechCallsVal, false],
        [t("analytics.usage_stat_speech_audio"), speechAudioVal, false],
        [t("analytics.usage_stat_speech_cold"), speechColdVal, false],
      ] : []),
      [t("detail.state"), stateText, true],
      [t("detail.modified"), new Date(d.modified_at).toLocaleString(), false],
      [t("detail.digest"), `<span class="mono">${escapeHtml((m.digest || "").slice(0, 16))}…</span>`, false]
    );
    if (hfRepoId) {
      rows.push([
        t("detail.hf_updated") || "HF Last Update",
        `<span id="detail-hf-updated" class="detail-hf-updated muted" title="${escapeHtml(t("state.loading"))}"><span class="hf-stat-time-icon">🕒</span> <span id="detail-hf-updated-text">${escapeHtml(t("state.loading"))}</span></span>`,
        false
      ]);
    }
  }
  if (siteUrl) {
    rows.push([t("detail.site"), `<a class="detail-site-link" href="${siteUrl}" target="_blank" rel="noopener noreferrer">${escapeHtml(hostLabel)}</a>`, false]);
  }
  if (d.artifact_count > 0) {
    const artSize = d.artifact_bytes ? ` · ${fmtBytes(d.artifact_bytes)}` : "";
    rows.push([t("detail.artifacts"), `${d.artifact_count}${artSize}`, false]);
  }
  const grid = rows.map(([k, v, isState]) =>
    `<div class="k">${escapeHtml(k)}</div><div class="v"${isState ? " id=\"detail-state-value\"" : ""}>${isState ? escapeHtml(v) : v}</div>`).join("");

  const caps = renderCapabilityPills(d.capabilities);
  const capsBlock = caps ? `<div class="detail-section"><h3>${escapeHtml(t("detail.capabilities"))}</h3><div class="cap-list">${caps}</div></div>` : "";

  const paramsBlock = !isExternal && d.parameters ? detailCodeSection(t("detail.parameters_section"), d.parameters) : "";
  const tmplBlock = !isExternal && d.template ? detailCodeSection(t("detail.template"), d.template) : "";
  const systemBlock = !isExternal ? detailCodeSection(t("detail.system"), d.system || "", true) : "";
  const repairBlock = !isExternal ? renderRepairEntry(d) : "";

  const updateBlock = !isExternal ? `<div class="detail-section detail-update-section">
    <button type="button" class="ghost detail-update-btn" id="detail-update-btn" data-name="${escapeHtml(d.name)}">⟳ ${escapeHtml(t("detail.update_btn"))}</button>
  </div>` : "";

  const extActionBlock = isExternal ? `<div class="detail-section detail-update-section" style="display:flex;gap:8px;flex-wrap:wrap;">
    <button type="button" class="ghost" id="detail-ext-btn-clone" data-name="${escapeHtml(d.name)}" style="font-size:12px;padding:5px 12px;">📋 ${escapeHtml(t("settings.ext_model_clone"))}</button>
    <button type="button" class="ghost" id="detail-ext-btn-edit" data-name="${escapeHtml(d.name)}" style="font-size:12px;padding:5px 12px;">⚙️ ${escapeHtml(t("settings.ext_model_edit"))}</button>
  </div>` : "";

  $("detail-body").innerHTML = `<div class="detail-grid">${grid}</div>${updateBlock}${extActionBlock}${capsBlock}${repairBlock}${paramsBlock}${tmplBlock}${systemBlock}`;
  if (hfRepoId) {
    loadHFRepoUpdatedDate(d.name, hfRepoId);
  }
  if (!isExternal) {
    bindRepairEntry(d);
    bindUpdateButton();
    bindDraftNumEdit(d);
  } else {
    const cBtn = $("detail-ext-btn-clone");
    if (cBtn) {
      cBtn.addEventListener("click", () => openExternalModelClone(d.name));
    }
    const eBtn = $("detail-ext-btn-edit");
    if (eBtn) {
      eBtn.addEventListener("click", () => openExternalModelSettings(d.name));
    }
  }
}

function openExternalModelSettings(name) {
  if (!name) return;
  $("detail-panel").hidden = true;
  activeName = null;
  document.querySelectorAll("tbody tr.row.active").forEach((tr) => tr.classList.remove("active"));
  if (typeof openSettingsExternalModel === "function") {
    openSettingsExternalModel(name);
  }
}

function openExternalModelClone(name) {
  if (!name) return;
  $("detail-panel").hidden = true;
  activeName = null;
  document.querySelectorAll("tbody tr.row.active").forEach((tr) => tr.classList.remove("active"));
  if (typeof openSettingsCloneExternalModel === "function") {
    openSettingsCloneExternalModel(name);
  }
}

function detailCodeSection(title, text, alwaysShow) {
  const val = String(text ?? "");
  if (!alwaysShow && !val) return "";
  const emptyCls = val ? "" : " empty";
  return `<div class="detail-section${emptyCls}" data-copy-target>
    <div class="detail-section-head">
      <h3>${escapeHtml(title)}</h3>
      <button type="button" class="detail-copy-btn" title="${escapeHtml(t("detail.copy"))}" aria-label="${escapeHtml(t("detail.copy"))}">${escapeHtml(t("detail.copy"))}</button>
    </div>
    <pre>${escapeHtml(val)}</pre>
  </div>`;
}

$("detail-body").addEventListener("click", async (e) => {
  const btn = e.target.closest(".detail-copy-btn");
  if (!btn) return;
  const section = btn.closest("[data-copy-target]");
  if (!section) return;
  const pre = section.querySelector("pre");
  if (!pre) return;
  const ok = await copyTextToClipboard(pre.textContent);
  if (ok) {
    const prev = btn.textContent;
    btn.textContent = t("detail.copied");
    btn.classList.add("copied");
    setTimeout(() => {
      btn.textContent = prev;
      btn.classList.remove("copied");
    }, 1500);
  }
});

function bindDraftNumEdit(d) {
  const btn = document.querySelector(".detail-draft-edit");
  if (!btn) return;
  btn.addEventListener("click", () => {
    const cell = btn.closest(".v");
    if (!cell) return;
    const current = Number(btn.dataset.value ?? 4);
    const name = btn.dataset.name || d.name;
    cell.innerHTML = `<span class="detail-draft-editor">
      <input type="number" min="0" step="1" class="detail-draft-input" value="${escapeHtml(String(current))}" aria-label="draft_num_predict">
      <button type="button" class="primary detail-draft-save">${escapeHtml(t("detail.draft_save_btn"))}</button>
      <button type="button" class="ghost detail-draft-cancel">${escapeHtml(t("detail.draft_cancel_btn"))}</button>
      <span class="detail-draft-status muted"></span>
    </span>`;
    const input = cell.querySelector(".detail-draft-input");
    const saveBtn = cell.querySelector(".detail-draft-save");
    const cancelBtn = cell.querySelector(".detail-draft-cancel");
    const status = cell.querySelector(".detail-draft-status");
    const restore = () => {
      if (activeName === name) openDetail(name);
    };
    cancelBtn.addEventListener("click", restore);
    const submit = async () => {
      const raw = String(input.value || "").trim();
      if (!/^\d+$/.test(raw)) {
        status.textContent = t("detail.draft_invalid");
        input.focus();
        return;
      }
      const value = Number(raw);
      if (value === current) {
        restore();
        return;
      }
      input.disabled = true;
      saveBtn.disabled = true;
      cancelBtn.disabled = true;
      status.textContent = t("detail.draft_saving", { value });
      try {
        const res = await api("/api/model-auto-repair/apply", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ model: name, draft_num_predict: value, confirm: true }),
        });
        if (res && res.error) throw new Error(res.error);
        const saved = Number(res?.draft_num_predict ?? value);
        toast(t("detail.draft_saved", { value: saved }), "success");
        if (typeof loadModels === "function") {
          try { await loadModels(); } catch { /* the detail refresh below still reads server state */ }
        }
        restore();
      } catch (err) {
        input.disabled = false;
        saveBtn.disabled = false;
        cancelBtn.disabled = false;
        status.textContent = "";
        toast(t("toast.error", { msg: err.message || String(err) }), "error");
      }
    };
    saveBtn.addEventListener("click", submit);
    input.addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        submit();
      }
      if (e.key === "Escape") restore();
    });
    input.focus();
    input.select();
  });
}

function bindUpdateButton() {
  const btn = $("detail-update-btn");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    const name = btn.dataset.name;
    if (!name) return;
    btn.disabled = true;
    try {
      await api("/api/pull", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name }),
      });
      toast(t("detail.update_enqueued", { name }), "success");
      openDownloads();
    } catch (err) {
      toast(t("toast.error", { msg: err.message }), "error");
    } finally {
      btn.disabled = false;
    }
  });
}

$("detail-close").addEventListener("click", () => {
  $("detail-panel").hidden = true;
  if ($("detail-ext-clone")) {
    $("detail-ext-clone").hidden = true;
    $("detail-ext-clone").dataset.name = "";
  }
  if ($("detail-ext-edit")) {
    $("detail-ext-edit").hidden = true;
    $("detail-ext-edit").dataset.name = "";
  }
  if ($("detail-delete")) {
    $("detail-delete").hidden = true;
    $("detail-delete").dataset.name = "";
  }
  if ($("detail-archive")) {
    $("detail-archive").hidden = true;
    $("detail-archive").dataset.name = "";
  }
  if ($("detail-chat")) {
    $("detail-chat").hidden = true;
    $("detail-chat").dataset.name = "";
  }
  if ($("detail-modelfile")) {
    $("detail-modelfile").hidden = true;
    $("detail-modelfile").dataset.name = "";
  }
  activeName = null;
  document.querySelectorAll("tbody tr.row.active").forEach((tr) => tr.classList.remove("active"));
});

$("detail-ext-clone")?.addEventListener("click", (e) => {
  const name = e.currentTarget?.dataset?.name || activeName;
  if (name) openExternalModelClone(name);
});

$("detail-ext-edit")?.addEventListener("click", (e) => {
  const name = e.currentTarget?.dataset?.name || activeName;
  if (name) openExternalModelSettings(name);
});

$("detail-modelfile")?.addEventListener("click", (e) => {
  const name = e.currentTarget?.dataset?.name || activeName;
  if (!name) return;
  $("detail-panel").hidden = true;
  if ($("detail-ext-clone")) $("detail-ext-clone").hidden = true;
  if ($("detail-ext-edit")) $("detail-ext-edit").hidden = true;
  if ($("detail-delete")) {
    $("detail-delete").hidden = true;
    $("detail-delete").dataset.name = "";
  }
  if ($("detail-archive")) {
    $("detail-archive").hidden = true;
    $("detail-archive").dataset.name = "";
  }
  if ($("detail-chat")) {
    $("detail-chat").hidden = true;
    $("detail-chat").dataset.name = "";
  }
  if ($("detail-modelfile")) {
    $("detail-modelfile").hidden = true;
    $("detail-modelfile").dataset.name = "";
  }
  activeName = null;
  document.querySelectorAll("tbody tr.row.active").forEach((tr) => tr.classList.remove("active"));
  if (typeof openModelfileStudio === "function") {
    openModelfileStudio(name);
  }
});

$("detail-chat")?.addEventListener("click", (e) => {
  const name = e.currentTarget?.dataset?.name || activeName;
  if (!name) return;
  $("detail-panel").hidden = true;
  if ($("detail-ext-clone")) $("detail-ext-clone").hidden = true;
  if ($("detail-ext-edit")) $("detail-ext-edit").hidden = true;
  if ($("detail-delete")) {
    $("detail-delete").hidden = true;
    $("detail-delete").dataset.name = "";
  }
  if ($("detail-archive")) {
    $("detail-archive").hidden = true;
    $("detail-archive").dataset.name = "";
  }
  if ($("detail-chat")) {
    $("detail-chat").hidden = true;
    $("detail-chat").dataset.name = "";
  }
  activeName = null;
  document.querySelectorAll("tbody tr.row.active").forEach((tr) => tr.classList.remove("active"));
  showChatViewWithModel(name);
});

$("detail-archive")?.addEventListener("click", (e) => {
  const name = e.currentTarget?.dataset?.name || activeName;
  if (!name) return;
  const m = models.find(x => x.name === name);
  if (m) {
    toggleArchived(name, !m.archived);
  }
});

$("detail-delete")?.addEventListener("click", (e) => {
  const name = e.currentTarget?.dataset?.name || activeName;
  if (!name) return;
  confirmDelete(name);
});

async function toggleArchived(name, toArchive) {
  try {
    const endpoint = toArchive ? "/api/models/archive" : "/api/models/unarchive";
    await api(endpoint, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name }),
    });
    toast(toArchive ? t("toast.archived", { name }) : t("toast.unarchived", { name }), "success");
    await refreshModels();
    if (activeName === name) {
      openDetail(name);
    }
  } catch (err) {
    toast(t("toast.error", { msg: err.message }), "error");
  }
}
window.toggleArchived = toggleArchived;

const REPAIR_CAPS = ["completion", "tools", "thinking", "vision", "audio", "speech", "embedding", "decision"];

function isFixedModelName(name) {
  return String(name || "").trim().endsWith(":fixed");
}
window.isFixedModelName = isFixedModelName;

function fixedBaseName(name) {
  if (!isFixedModelName(name)) return String(name || "").trim();
  const basePrefix = String(name).trim().slice(0, -":fixed".length);
  if (typeof models !== "undefined" && Array.isArray(models)) {
    const match = models.find(x => x && x.name !== name && (x.name === basePrefix || x.name === basePrefix + ":latest"));
    if (match) return match.name;
  }
  return basePrefix;
}
window.fixedBaseName = fixedBaseName;

function fixedModelName(name) {
  const s = String(name || "").trim();
  if (!s) return "";
  const slash = s.lastIndexOf("/");
  const colon = s.lastIndexOf(":");
  if (colon > slash) return `${s.slice(0, colon)}:fixed`;
  return `${s}:fixed`;
}
window.fixedModelName = fixedModelName;

function repairDefaultTemplate(d) {
  if (String(d?.template || "").trim()) return "keep";
  const arch = String(d?.architecture || d?.details?.family || "").toLowerCase();
  const name = String(d?.name || "").toLowerCase();
  if (arch.includes("glimmer") || arch.includes("muse") || name.includes("glimmer") || name.includes("muse")) return "muse_glimmer";
  if (arch.includes("qwen")) return "qwen35";
  if (arch.includes("llama")) return "llama3";
  if (arch.includes("gemma4") || arch.includes("gemma-4")) return "gemma4";
  if (arch.includes("gemma")) return "gemma";
  return "generic";
}

function extractStopTokens(modelfile) {
  const out = [];
  for (const line of String(modelfile || "").split("\n")) {
    const t = line.trim();
    if (!t || t.startsWith("#")) continue;
    const m = t.match(/^PARAMETER\s+stop\s+(.+)$/i);
    if (!m) continue;
    let v = m[1].trim();
    if ((v.startsWith('"') && v.endsWith('"')) || (v.startsWith("'") && v.endsWith("'"))) {
      try { v = JSON.parse(v); } catch { v = v.slice(1, -1); }
    }
    out.push(v);
  }
  return out;
}

function renderRepairEntry(d) {
  const resetBtnHtml = `<button type="button" class="ghost reset-analytics-btn" data-name="${escapeHtml(d.name)}" title="${escapeHtml(t("detail.reset_analytics_title"))}">⚠️ ${escapeHtml(t("detail.reset_analytics_btn"))}</button>`;
  const stopFixBtn = `<button type="button" class="ghost repair-open-stopfix" data-name="${escapeHtml(d.name)}">🩹 ${escapeHtml(t("repair.stopfix_btn"))}</button>`;
  if (isFixedModelName(d.name)) {
    const base = d.base_model || fixedBaseName(d.name);
    return `<div class="detail-section repair-entry">
      <h3>${escapeHtml(t("repair.title"))}</h3>
      <div class="repair-note">${escapeHtml(t("repair.fixed_note", { base }))}</div>
      <div class="repair-entry-actions" style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px;">
        <button type="button" class="ghost repair-open-base" data-base="${escapeHtml(base)}">${escapeHtml(t("repair.open_base"))}</button>
        ${stopFixBtn}
        ${resetBtnHtml}
      </div>
      <div class="repair-note repair-stopfix-note">${escapeHtml(t("repair.stopfix_note"))}</div>
    </div>`;
  }
  const target = fixedModelName(d.name);
  return `<div class="detail-section repair-entry">
    <h3>${escapeHtml(t("repair.title"))}</h3>
    <div class="repair-note">${escapeHtml(t("repair.entry_note", { name: target }))}</div>
    <div class="repair-entry-actions" style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px;">
      <button type="button" class="ghost repair-open-modal">${escapeHtml(t("repair.options_btn"))}</button>
      ${stopFixBtn}
      ${resetBtnHtml}
    </div>
    <div class="repair-note repair-stopfix-note">${escapeHtml(t("repair.stopfix_note"))}</div>
  </div>`;
}

function renderRepairModalContent(d) {
  if (isFixedModelName(d.name)) {
    const base = d.base_model || fixedBaseName(d.name);
    return `<div class="repair-card">
      <div class="repair-note">${escapeHtml(t("repair.fixed_note", { base }))}</div>
      <button type="button" class="ghost repair-open-base" data-base="${escapeHtml(base)}">${escapeHtml(t("repair.open_base"))}</button>
    </div>`;
  }

  const detected = new Set((d.capabilities || []).map((c) => String(c).toLowerCase()));
  const detectedHtml = (d.capabilities || []).length
    ? `<div class="cap-list repair-detected">${(d.capabilities || []).map((c) => `<span class="pill">${escapeHtml(c)}</span>`).join("")}</div>`
    : `<div class="muted">${escapeHtml(t("repair.detected_none"))}</div>`;
  const capsHtml = REPAIR_CAPS.map((cap) => {
    const label = t(`chat.cap.${cap}`);
    const isDetected = detected.has(cap);
    const hint = isDetected ? `<span>${escapeHtml(t("repair.detected"))}</span>` : "";
    return `<label class="repair-check">
      <input type="checkbox" name="repair-cap" value="${escapeHtml(cap)}"${isDetected ? " checked disabled" : ""}>
      <span>${escapeHtml(label)}</span>
      ${hint}
    </label>`;
  }).join("");
  const target = fixedModelName(d.name);
  const template = repairDefaultTemplate(d);
  const baseStops = extractStopTokens(d.modelfile);
  const stopsValue = escapeHtml(baseStops.join("\n"));
  return `<div class="repair-card">
    <label class="repair-check repair-fix-load">
      <input type="checkbox" id="repair-fix-load">
      <span>${escapeHtml(t("repair.fix_load"))}</span>
    </label>
    <div class="repair-warning">${escapeHtml(t("repair.warning"))}</div>
    <div class="repair-subtitle">${escapeHtml(t("repair.detected_caps"))}</div>
    ${detectedHtml}
    <div class="repair-subtitle">${escapeHtml(t("repair.flags"))}</div>
    <div class="repair-caps">${capsHtml}</div>
    <div class="repair-form-grid">
      <label>
        <span>${escapeHtml(t("repair.template"))}</span>
        <select id="repair-template">
          <option value="keep"${template === "keep" ? " selected" : ""}>${escapeHtml(t("repair.template_keep"))}</option>
          <option value="qwen35"${template === "qwen35" ? " selected" : ""}>Qwen 3 / 3.5</option>
          <option value="llama3"${template === "llama3" ? " selected" : ""}>Llama 3</option>
          <option value="gemma"${template === "gemma" ? " selected" : ""}>Gemma</option>
          <option value="gemma4"${template === "gemma4" ? " selected" : ""}>Gemma 4</option>
          <option value="gemma2_unsloth"${template === "gemma2_unsloth" ? " selected" : ""}>Gemma 2 / 4 (Unsloth)</option>
          <option value="muse_glimmer"${template === "muse_glimmer" ? " selected" : ""}>Muse Glimmer</option>
          <option value="hf_generic"${template === "hf_generic" ? " selected" : ""}>HuggingFace / GGUF</option>
          <option value="generic"${template === "generic" ? " selected" : ""}>ChatML</option>
        </select>
      </label>
      <label>
        <span>${escapeHtml(t("repair.context"))}</span>
        <select id="repair-context">
          <option value="keep" selected>${escapeHtml(t("repair.keep"))}</option>
          <option value="safe">${escapeHtml(t("repair.context_safe"))}</option>
          <option value="thinking">${escapeHtml(t("repair.context_thinking"))}</option>
        </select>
      </label>
      <label>
        <span>${escapeHtml(t("repair.temperature"))}</span>
        <select id="repair-temperature">
          <option value="keep">${escapeHtml(t("repair.keep"))}</option>
          <option value="tools">${escapeHtml(t("repair.temp_tools"))}</option>
          <option value="low">${escapeHtml(t("repair.temp_low"))}</option>
        </select>
      </label>
    </div>
    <div class="repair-subtitle">${escapeHtml(t("repair.stops"))}</div>
    <div class="repair-stops-row">
      <select id="repair-stops-mode">
        <option value="auto" selected>${escapeHtml(t("repair.stops_auto"))}</option>
        <option value="custom">${escapeHtml(t("repair.stops_custom"))}</option>
      </select>
    </div>
    <textarea id="repair-stops" class="repair-stops" spellcheck="false" placeholder="${escapeHtml(t("repair.stops_placeholder"))}" disabled>${stopsValue}</textarea>
    <div class="repair-stops-warn">${escapeHtml(t("repair.stops_warning"))}</div>
    <label class="repair-projector-field">
      <span>${escapeHtml(t("repair.projector"))}</span>
      <input id="repair-projector" type="text" placeholder="${escapeHtml(t("repair.projector_placeholder"))}" autocomplete="off" spellcheck="false">
    </label>
    <label class="repair-projector-field">
      <span>${escapeHtml(t("repair.draft"))}</span>
      <input id="repair-draft" type="text" placeholder="${escapeHtml(t("repair.draft_placeholder"))}" autocomplete="off" spellcheck="false">
    </label>
    <div class="repair-target">${escapeHtml(t("repair.target", { name: target }))}</div>
    <label class="repair-confirm">
      <input id="repair-confirm" type="checkbox">
      <span>${escapeHtml(t("repair.confirm"))}</span>
    </label>
    <div class="repair-actions">
      <button type="button" class="ghost" id="repair-preview-btn">${escapeHtml(t("repair.preview"))}</button>
      <button type="button" class="primary" id="repair-apply-btn" disabled>${escapeHtml(t("repair.apply"))}</button>
    </div>
    <div id="repair-status" class="muted repair-status"></div>
    <div id="repair-warnings" class="repair-warnings" hidden></div>
    <textarea id="repair-preview" class="repair-preview" spellcheck="false" hidden></textarea>
  </div>`;
}

function bindRepairEntry(d) {
  const openBase = document.querySelector(".repair-open-base");
  if (openBase) {
    openBase.addEventListener("click", () => openDetail(openBase.dataset.base));
  }
  const openModal = document.querySelector(".repair-open-modal");
  if (openModal) {
    openModal.addEventListener("click", () => openRepairModal(d));
  }
  const stopFixBtn = document.querySelector(".repair-open-stopfix");
  if (stopFixBtn) {
    stopFixBtn.addEventListener("click", () => {
      const name = stopFixBtn.dataset.name || d.name;
      if (name && typeof openStopFixModal === "function") openStopFixModal(name, "", "");
    });
  }
  const resetBtn = document.querySelector(".reset-analytics-btn");
  if (resetBtn) {
    resetBtn.addEventListener("click", async () => {
      const name = resetBtn.dataset.name || d.name;
      if (!name) return;
      const { ok } = await askConfirm({
        title: t("detail.reset_analytics_btn"),
        text: t("detail.reset_analytics_confirm", { name }),
        okText: t("detail.reset_analytics_btn"),
        okClass: "danger",
        mono: name,
      });
      if (!ok) return;
      resetBtn.disabled = true;
      try {
        const res = await api("/api/models/analytics/reset", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ name }),
        });
        if (res?.error) throw new Error(res.error);
        toast(t("detail.reset_analytics_success", { name }), "success");
        if (typeof loadModels === "function") {
          await loadModels();
        }
        if (typeof openDetail === "function") {
          openDetail(name);
        }
      } catch (err) {
        toast(err.message || String(err), "error");
      } finally {
        resetBtn.disabled = false;
      }
    });
  }
}

function openRepairModal(d) {
  $("repair-modal-title").textContent = `${t("repair.title")} · ${d.name}`;
  $("repair-modal-body").innerHTML = renderRepairModalContent(d);
  $("repair-modal").hidden = false;
  bindRepairControls(d);
}

function closeRepairModal() {
  const modal = $("repair-modal");
  if (!modal) return;
  modal.hidden = true;
  $("repair-modal-body").innerHTML = "";
}

function bindRepairControls(d) {
  const root = $("repair-modal-body");
  const openBase = root?.querySelector(".repair-open-base");
  if (openBase) {
    openBase.addEventListener("click", () => {
      closeRepairModal();
      openDetail(openBase.dataset.base);
    });
    return;
  }

  const previewBtn = $("repair-preview-btn");
  const applyBtn = $("repair-apply-btn");
  const confirm = $("repair-confirm");
  if (!previewBtn || !applyBtn || !confirm) return;

  let hasPreview = false;
  let lastRepairPreview = null;
  const updateApply = () => {
    const modelfile = $("repair-preview")?.value?.trim() || "";
    applyBtn.disabled = !(hasPreview && confirm.checked && modelfile);
  };
  const resetPreview = () => {
    hasPreview = false;
    lastRepairPreview = null;
    const pre = $("repair-preview");
    if (pre) {
      pre.hidden = true;
      pre.value = "";
    }
    const warnings = $("repair-warnings");
    if (warnings) {
      warnings.hidden = true;
      warnings.innerHTML = "";
    }
    $("repair-status").textContent = "";
    updateApply();
  };
  confirm.addEventListener("change", updateApply);
  $("repair-preview")?.addEventListener("input", updateApply);
  root.querySelectorAll("input[name='repair-cap'], select").forEach((el) => {
    el.addEventListener("change", resetPreview);
  });
  $("repair-fix-load")?.addEventListener("change", resetPreview);

  const stopsMode = $("repair-stops-mode");
  const stopsArea = $("repair-stops");
  const syncStopsArea = () => {
    if (!stopsArea || !stopsMode) return;
    stopsArea.disabled = stopsMode.value !== "custom";
  };
  stopsMode?.addEventListener("change", syncStopsArea);
  syncStopsArea();
  stopsArea?.addEventListener("input", resetPreview);

  const projInput = $("repair-projector");
  const visionCapChk = root?.querySelector("input[name='repair-cap'][value='vision']");
  const syncVisionCap = () => {
    if (!projInput || !visionCapChk) return;
    const val = projInput.value.trim();
    if (val) {
      visionCapChk.checked = true;
    }
  };
  projInput?.addEventListener("input", () => {
    syncVisionCap();
    resetPreview();
  });
  projInput?.addEventListener("change", syncVisionCap);
  projInput?.addEventListener("paste", () => setTimeout(syncVisionCap, 10));

  const draftInput = $("repair-draft");
  draftInput?.addEventListener("input", resetPreview);
  draftInput?.addEventListener("change", resetPreview);

  previewBtn.addEventListener("click", async () => {
    try {
      previewBtn.disabled = true;
      $("repair-status").textContent = t("repair.previewing");
      const out = await api("/api/model-repair/preview", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(collectRepairRequest(d, false)),
      });
      renderRepairPreview(out);
      hasPreview = true;
      lastRepairPreview = out;
      $("repair-status").textContent = t("repair.preview_ready");
    } catch (e) {
      hasPreview = false;
      lastRepairPreview = null;
      $("repair-status").textContent = t("state.error_prefix") + e.message;
    } finally {
      previewBtn.disabled = false;
      updateApply();
    }
  });

  applyBtn.addEventListener("click", async () => {
    if (!confirm.checked) return;

    const projVal = projInput?.value?.trim() || "";
    const draftVal = draftInput?.value?.trim() || "";
    let ignoreDiskSpace = false;

    if (projVal || draftVal) {
      let previewData = lastRepairPreview;
      if (!previewData || (previewData.projector || "") !== projVal || (previewData.draft || "") !== draftVal) {
        try {
          previewData = await api("/api/model-repair/preview", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(collectRepairRequest(d, false)),
          });
          lastRepairPreview = previewData;
        } catch (_) {}
      }

      let hasDiskWarning = previewData?.disk_space_warning;
      let reqBytes = previewData?.required_disk_bytes;
      let projBytes = previewData?.projector_bytes;
      let draftBytes = previewData?.draft_bytes;
      let freeBytes = previewData?.free_disk_bytes;

      if (!hasDiskWarning && typeof status !== "undefined" && status?.disk_free_bytes) {
        const free = Number(status.disk_free_bytes) || 0;
        const estProj = projVal ? (projBytes || 850 * 1024 * 1024) : 0;
        const estDraft = draftVal ? (draftBytes || 2 * 1024 * 1024 * 1024) : 0;
        const estCompanion = estProj + estDraft;
        const req = estCompanion * 2 + 512 * 1024 * 1024;
        if (free > 0 && free < req) {
          hasDiskWarning = true;
          reqBytes = req;
          projBytes = estProj;
          draftBytes = estDraft;
          freeBytes = free;
        }
      }

      if (hasDiskWarning) {
        const reqStr = fmtBytes(reqBytes || 2 * 1024 * 1024 * 1024);
        const freeStr = fmtBytes(freeBytes || 0);
        const projStr = fmtBytes((projBytes || 0) + (draftBytes || 0));
        const warnKey = draftVal ? "repair.disk_warning_text_companion" : "repair.disk_warning_text";
        const fallbackText = `Low disk space warning: Installing companion model files (${projStr}) requires ~${reqStr} free on disk, but only ${freeStr} is available. Installation might fail due to lack of space. Do you want to continue anyway?`;
        const warnMsg = t(warnKey, {
          req: reqStr,
          free: freeStr,
          proj: projStr,
        }) || fallbackText;

        const { ok: proceedWithLowDisk } = await askConfirm({
          title: t("repair.disk_warning_title") || "⚠️ Low Disk Space Warning",
          text: warnMsg,
          okText: t("repair.continue_anyway") || "Continue anyway",
          okClass: "primary",
        });
        if (!proceedWithLowDisk) return;
        ignoreDiskSpace = true;
      }
    }

    const target = fixedModelName(d.name);
    const exists = models.some((m) => m.name === target || m.model === target);
    const msg = exists ? t("repair.replace_confirm", { name: target }) : t("repair.apply_confirm", { name: target });
    const { ok } = await askConfirm({
      title: t("repair.apply"),
      text: msg,
      okText: exists ? t("repair.replace") : t("repair.create"),
      okClass: "primary",
      mono: target,
    });
    if (!ok) return;

    const setRepairProgress = (pct, text) => {
      const clamped = Math.max(0, Math.min(100, pct || 0));
      $("repair-status").innerHTML = `<div class="repair-progress-wrap">
        <div class="repair-progress-track"><div class="repair-progress-fill" style="width: ${clamped.toFixed(1)}%"></div></div>
        <div class="repair-progress-text">${escapeHtml(text)}</div>
      </div>`;
    };

    try {
      applyBtn.disabled = true;
      previewBtn.disabled = true;
      setRepairProgress(0, t("repair.applying"));

      const res = await fetch("/api/model-repair/apply", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Accept": "text/event-stream",
        },
        body: JSON.stringify(collectRepairRequest(d, true, ignoreDiskSpace)),
      });

      if (!res.ok) {
        const txt = await res.text();
        let errMsg = txt;
        try {
          const errObj = JSON.parse(txt);
          if (errObj.error) errMsg = errObj.error;
        } catch (_) {}
        throw new Error(errMsg || `HTTP ${res.status}`);
      }

      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buffer = "";
      let finalResult = null;

      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        const lines = buffer.split("\n");
        buffer = lines.pop();

        let currentEvent = "message";
        for (const line of lines) {
          const trimmed = line.trim();
          if (!trimmed) continue;
          if (trimmed.startsWith("event:")) {
            currentEvent = trimmed.slice(6).trim();
            continue;
          }
          if (trimmed.startsWith("data:")) {
            const dataStr = trimmed.slice(5).trim();
            try {
              const data = JSON.parse(dataStr);
              if (currentEvent === "progress") {
                if (data.stage === "downloading_projector" || data.stage === "downloading_draft") {
                  const completed = data.completed || 0;
                  const total = data.total || 0;
                  const pct = data.percent || 0;
                  let text = t(data.stage === "downloading_draft" ? "repair.downloading_draft" : "repair.downloading_projector");
                  if (total > 0) {
                    text += ` ${formatBytes(completed)} / ${formatBytes(total)} (${pct.toFixed(1)}%)`;
                  } else if (completed > 0) {
                    text += ` ${formatBytes(completed)}`;
                  }
                  setRepairProgress(pct, text);
                } else if (data.stage === "creating_model") {
                  let text = t("repair.creating_model");
                  const completed = data.completed || 0;
                  const total = data.total || 0;
                  const pct = data.percent || 0;
                  if (data.status) {
                    text = data.status;
                    if (total > 0) {
                      text += `: ${formatBytes(completed)} / ${formatBytes(total)} (${pct.toFixed(1)}%)`;
                    }
                  }
                  setRepairProgress(total > 0 ? pct : 100, text);
                }
              } else if (currentEvent === "done") {
                finalResult = data;
              } else if (currentEvent === "error") {
                throw new Error(data.error || "Repair failed");
              }
            } catch (err) {
              if (currentEvent === "error" || err.message !== "Unexpected end of JSON input") {
                throw err;
              }
            }
          }
        }
      }

      if (finalResult) {
        toast(t(finalResult.replaced ? "repair.replaced" : "repair.created", { name: finalResult.target_name }), "success");
        await refreshModels();
        closeRepairModal();
        openDetail(finalResult.target_name);
      } else {
        toast(t("repair.created", { name: target }), "success");
        await refreshModels();
        closeRepairModal();
        openDetail(target);
      }
    } catch (e) {
      toast(t("toast.error", { msg: e.message }), "error");
      $("repair-status").textContent = t("state.error_prefix") + e.message;
      updateApply();
    } finally {
      previewBtn.disabled = false;
    }
  });
}

function collectRepairRequest(d, confirmed, ignoreDiskSpace = false) {
  const capabilities = Array.from(document.querySelectorAll("input[name='repair-cap']"))
    .filter((el) => el.checked)
    .map((el) => el.value);
  const modelfile = $("repair-preview")?.value || "";
  const stopsMode = $("repair-stops-mode")?.value || "auto";
  const stops = stopsMode === "custom"
    ? ($("repair-stops")?.value || "").split("\n").map((s) => s.replace(/\r$/, "")).filter((s) => s.length > 0)
    : null;
  return {
    model: d.name,
    capabilities,
    template_preset: $("repair-template")?.value || "generic",
    context_preset: $("repair-context")?.value || "keep",
    temperature_preset: $("repair-temperature")?.value || "keep",
    stops,
    projector: $("repair-projector")?.value?.trim() || "",
    draft: $("repair-draft")?.value?.trim() || "",
    fix_load: $("repair-fix-load")?.checked || false,
    modelfile: confirmed ? modelfile : "",
    confirm: !!confirmed,
    ignore_disk_space: !!ignoreDiskSpace,
  };
}

function renderRepairPreview(out) {
  const pre = $("repair-preview");
  pre.hidden = false;
  pre.value = out.modelfile || "";
  const warnings = $("repair-warnings");
  const list = out.warnings || [];
  warnings.hidden = !list.length;
  warnings.innerHTML = list.map((w) => `<div>${escapeHtml(w)}</div>`).join("");
}

$("repair-modal-x")?.addEventListener("click", closeRepairModal);
$("repair-modal-close")?.addEventListener("click", closeRepairModal);

document.addEventListener("keydown", (e) => {
  if (e.key !== "Escape") return;
  const modal = $("repair-modal");
  if (modal && !modal.hidden) {
    e.preventDefault();
    e.stopPropagation();
    e.stopImmediatePropagation();
    closeRepairModal();
  }
});

