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
    "autorepair.stage.tuning_draft",
    "autorepair.step.stops",
    "autorepair.step.thinking",
    "autorepair.step.tools",
    "autorepair.step.draft",
    "autorepair.step.vision",
    "autorepair.status.fix",
    "autorepair.status.available",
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
  assert.ok(stopfixSrc.includes('t("autorepair.draft_none"), true)'));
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
});

test("the repair entry button and modal now present auto repair", () => {
  assert.ok(detailSrc.includes('t("repair.stopfix_btn")'));
  assert.ok(detailSrc.includes("openStopFixModal"));
  assert.ok(indexSrc.includes("Auto repair"));
  assert.ok(indexSrc.includes("/static/app-stopfix.js?v=20261224_04"));
});
