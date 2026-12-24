import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const read = (name) => readFileSync(new URL(`../web/${name}`, import.meta.url), "utf8");

test("RAM modal exposes the Restart Ollama action", () => {
  const indexSrc = read("index.html");
  assert.ok(indexSrc.includes('id="running-restart-ollama"'));
  assert.ok(indexSrc.includes('data-i18n="running.restart_ollama"'));
  assert.ok(indexSrc.includes('id="running-unload-all"'));
  assert.ok(indexSrc.includes("/static/i18n.js?v=20261224_12"));
  assert.ok(indexSrc.includes("/static/app-downloads.js?v=20261224_12"));
});

test("restart Ollama strings are available in English and Spanish", () => {
  const i18nSrc = read("i18n.js");
  const keys = [
    "running.restart_ollama",
    "running.restart_ollama_confirm",
    "running.restarting_ollama",
    "running.restart_ollama_done",
    "running.restart_ollama_failed",
  ];
  for (const key of keys) {
    const matches = i18nSrc.split(`"${key}":`).length - 1;
    assert.ok(matches >= 2, `${key} must exist in both locales (found ${matches})`);
  }
  assert.ok(i18nSrc.includes('"running.restart_ollama": "Restart Ollama"'));
  assert.ok(i18nSrc.includes('"running.restart_ollama": "Reiniciar Ollama"'));
});

test("restart button confirms, calls the restart endpoint and refreshes memory state", () => {
  const downloadsSrc = read("app-downloads.js");
  assert.ok(downloadsSrc.includes('$("running-restart-ollama")?.addEventListener("click"'));
  assert.ok(downloadsSrc.includes("running.restart_ollama_confirm"));
  assert.ok(downloadsSrc.includes("running.restarting_ollama"));
  assert.ok(downloadsSrc.includes('api("/api/ollama/restart", { method: "POST" })'));
  assert.ok(downloadsSrc.includes("running.restart_ollama_done"));
  assert.ok(downloadsSrc.includes("running.restart_ollama_failed"));
  assert.ok(downloadsSrc.includes("refreshRunningModalList"));
  assert.ok(downloadsSrc.includes("refreshLoadedState"));
  assert.ok(downloadsSrc.includes("refreshStatus"));
});
