import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const web = join(root, "web");
const i18nSrc = readFileSync(join(web, "i18n.js"), "utf8");
const stopfixSrc = readFileSync(join(web, "app-stopfix.js"), "utf8");
const indexSrc = readFileSync(join(web, "index.html"), "utf8");
const detailSrc = readFileSync(join(web, "app-detail.js"), "utf8");

test("auto repair i18n keys exist in English and Spanish", () => {
  const keys = [
    "repair.stopfix_btn",
    "repair.stopfix_note",
    "stopfix.title",
    "autorepair.running",
    "autorepair.preview.connecting",
    "autorepair.preview.read_model",
    "autorepair.preview.probe_current",
    "autorepair.preview.probe_no_stops",
    "autorepair.preview.evaluate_stops",
    "autorepair.preview.check_capabilities",
    "autorepair.preview.check_companions",
    "autorepair.preview.build_plan",
    "autorepair.badge_repairable",
    "autorepair.section_companions",
    "autorepair.draft_label",
    "autorepair.vision_label",
    "autorepair.tune_label",
    "autorepair.apply",
    "autorepair.confirm",
    "autorepair.applied",
    "autorepair.tuning_title",
    "autorepair.tuning_saved",
    "autorepair.tuning_live_title",
    "autorepair.tuning_live_waiting",
    "autorepair.tuning_live_running",
    "autorepair.tuning_live_best",
    "autorepair.tuning_status_pending",
    "autorepair.tuning_status_running",
    "autorepair.tuning_status_done",
    "autorepair.stage.downloading_draft",
    "autorepair.stage.saving_draft",
    "autorepair.choosing_draft",
    "autorepair.tuning_choice_status",
    "autorepair.tuning_choice_title",
    "autorepair.tuning_choice_hint",
    "autorepair.tuning_choice_recommended",
    "autorepair.tuning_choice_save",
    "autorepair.tuning_choice_saving",
    "autorepair.tuning_choice_saving_value",
    "autorepair.tuning_choice_cancel",
    "autorepair.tuning_choice_error",
    "autorepair.stage.reusing_projector",
    "autorepair.stage.reusing_draft",
    "autorepair.stage.verifying_model",
    "autorepair.stage.verifying_draft",
    "autorepair.stage.tuning_draft",
    "autorepair.stage.removing_draft",
    "autorepair.step.probe",
    "autorepair.badge_probe_failed",
    "autorepair.toast_draft_removed",
    "autorepair.remove_draft_label",
    "autorepair.remove_draft_apply",
    "autorepair.outcome.draft_will_remove",
    "autorepair.step.stops",
    "autorepair.step.thinking",
    "autorepair.step.tools",
    "autorepair.step.draft",
    "autorepair.step.vision",
    "autorepair.status.fix",
    "autorepair.status.available",
    "autorepair.outcome.title",
    "autorepair.outcome.same_name",
    "autorepair.outcome.capabilities",
    "autorepair.outcome.capabilities_note",
    "autorepair.outcome.caps_none",
    "autorepair.outcome.template_label",
    "autorepair.outcome.template_regenerated",
    "autorepair.outcome.template_unchanged",
    "autorepair.outcome.stops_label",
    "autorepair.outcome.stops_unchanged",
    "autorepair.outcome.stops_updated",
    "autorepair.outcome.stops_cleared",
    "autorepair.outcome.draft_label",
    "autorepair.outcome.draft_attached",
    "autorepair.outcome.draft_will_attach",
    "autorepair.outcome.draft_will_replace",
    "autorepair.draft_keep",
    "autorepair.draft_replace_hint",
    "autorepair.outcome.draft_none_selected",
    "autorepair.outcome.vision_label",
    "autorepair.outcome.projector_attached",
    "autorepair.outcome.projector_will_attach",
    "autorepair.outcome.projector_none_selected",
    "autorepair.outcome.tuning_label",
    "autorepair.outcome.tuning_yes",
    "autorepair.outcome.tuning_short",
    "autorepair.outcome.tuning_no",
    "autorepair.outcome.no_changes",
    "autorepair.applied_final_caps",
    "autorepair.toast_applied",
    "autorepair.toast_applied_draft",
    "autorepair.toast_applied_tuned",
    "detail.draft",
    "detail.draft_none",
    "detail.draft_attached_value",
    "detail.draft_edit_btn",
    "detail.draft_edit_title",
    "detail.draft_save_btn",
    "detail.draft_cancel_btn",
    "detail.draft_saving",
    "detail.draft_saved",
    "detail.draft_invalid",
    "autorepair.toast_tuning_breakdown",
  ];
  for (const key of keys) {
    const matches = i18nSrc.match(new RegExp(`"${key.replace(".", "\\.")}"`, "g")) || [];
    assert.equal(matches.length, 2, `EN+ES label ${key}`);
  }
  assert.ok(i18nSrc.includes('"repair.stopfix_btn": "Auto repair"'));
  assert.ok(i18nSrc.includes('"repair.stopfix_btn": "Auto-reparar"'));
});

test("auto repair frontend talks to the new preview/apply endpoints and streams SSE", () => {
  assert.ok(stopfixSrc.includes("/api/model-auto-repair/preview"));
  assert.ok(stopfixSrc.includes("/api/model-auto-repair/apply"));
  assert.ok(stopfixSrc.includes("Accept: \"text/event-stream\""));
  assert.ok(stopfixSrc.includes("autorepair-draft-select"));
  assert.ok(stopfixSrc.includes("preselectSuggested = false"));
  assert.ok(stopfixSrc.includes("const selected = defaultRef && item.ref === defaultRef ? \" selected\" : \"\";"));
  assert.ok(stopfixSrc.includes('preview.has_draft ? t("autorepair.draft_keep") : t("autorepair.draft_none")'));
  assert.ok(stopfixSrc.includes("autorepair.outcome.draft_will_replace"));
  assert.ok(stopfixSrc.includes("autorepair-projector-manual"));
  assert.ok(stopfixSrc.includes("autorepair-tune-toggle"));
  assert.ok(stopfixSrc.includes("draft_tuning"));
  assert.ok(stopfixSrc.includes("initAutoRepairLiveTuning"));
  assert.ok(stopfixSrc.includes("updateAutoRepairLiveTuning"));
  assert.ok(stopfixSrc.includes("autorepair-live-tuning-body"));
  assert.ok(stopfixSrc.includes("streamAutoRepairPreview"));
  assert.ok(stopfixSrc.includes("preview_progress"));
  assert.ok(stopfixSrc.includes("renderAutoRepairPreviewStep"));
  assert.ok(stopfixSrc.includes("stopfix-preview-steps"));
  assert.ok(stopfixSrc.includes("autorepair-outcome"));
  assert.ok(stopfixSrc.includes("renderAutoRepairOutcome"));
  assert.ok(stopfixSrc.includes("autoRepairOutcomeState"));
  assert.ok(stopfixSrc.includes("autorepair.outcome.capabilities"));
  assert.ok(stopfixSrc.includes("outcome.capsText"));
  assert.ok(stopfixSrc.includes("outcome.changesText"));
  assert.ok(stopfixSrc.includes("autorepair-remove-draft"));
  assert.ok(stopfixSrc.includes("remove_draft"));
  assert.ok(stopfixSrc.includes("autorepair.toast_draft_removed"));
  assert.ok(stopfixSrc.includes("autorepair.remove_draft_apply"));
});

test("the repair entry button and modal now present auto repair", () => {
  assert.ok(detailSrc.includes('t("repair.stopfix_btn")'));
  assert.ok(detailSrc.includes("openStopFixModal"));
  assert.ok(indexSrc.includes("Auto repair"));
  assert.ok(indexSrc.includes("/static/app-stopfix.js?v=20261224_15"));
  assert.ok(stopfixSrc.includes("setAutoRepairStatusText"));
  assert.ok(stopfixSrc.includes("closeStopFixModal();"));
  assert.ok(stopfixSrc.includes("choose_draft: !removeDraft && tuneDraft"));
  assert.ok(stopfixSrc.includes("awaiting_draft_choice"));
  assert.ok(stopfixSrc.includes("renderAutoRepairDraftChoice"));
  assert.ok(stopfixSrc.includes("saveChosenDraftChoice"));
  assert.ok(stopfixSrc.includes("draft_num_predict: value"));
  assert.ok(stopfixSrc.includes("autorepair.toast_applied_draft"));
  assert.ok(stopfixSrc.includes("autorepair.toast_tuning_breakdown"));
  assert.ok(stopfixSrc.includes("autorepair.toast_applied_tuned"));
  assert.ok(detailSrc.includes('t("detail.draft")'));
  assert.ok(detailSrc.includes("detail.draft_attached_value"));
  assert.ok(detailSrc.includes("detail-draft-edit"));
  assert.ok(detailSrc.includes("bindDraftNumEdit"));
  assert.ok(detailSrc.includes("draft_num_predict: value"));
  assert.ok(detailSrc.includes("confirm: true"));
  assert.ok(indexSrc.includes("/static/app-detail.js?v=20261224_11"));
  assert.ok(indexSrc.includes("/static/i18n.js?v=20261224_17"));
  assert.ok(indexSrc.includes("/static/style.css?v=20261224_05"));
});
