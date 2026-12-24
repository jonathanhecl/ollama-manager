import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import vm from "node:vm";

const web = join(dirname(fileURLToPath(import.meta.url)), "..", "web");
const svgSrc = readFileSync(join(web, "app-svg.js"), "utf8");

function extractFunction(src, name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `${name} not found`);
  const braceStart = src.indexOf("{", start);
  let depth = 0;
  for (let i = braceStart; i < src.length; i++) {
    const ch = src[i];
    if (ch === "{") depth++;
    else if (ch === "}") {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error(`unbalanced braces in ${name}`);
}

const models = new Map();
const sandbox = {
  Number,
  Math,
  NUM_CTX_PRESETS: [10, 25, 50, 75, 100],
  modelByName: (name) => models.get(name) || null,
};
vm.createContext(sandbox);
for (const name of ["normalizeNumCtxPct", "numCtxTokensForPct"]) {
  vm.runInContext(extractFunction(svgSrc, name), sandbox, { filename: `app-svg.js:${name}` });
}

test("100% sends the model's actual context length instead of omitting num_ctx", () => {
  models.set("qwen3.5:4b", { context_length: 262144 });
  assert.equal(sandbox.numCtxTokensForPct(100, "qwen3.5:4b"), 262144);
  assert.equal(sandbox.numCtxTokensForPct(50, "qwen3.5:4b"), 131072);
});

test("100% omits num_ctx only when the model context is unknown", () => {
  models.set("unknown-ctx", {});
  assert.equal(sandbox.numCtxTokensForPct(100, "unknown-ctx"), 0);
  assert.equal(sandbox.numCtxTokensForPct(50, "unknown-ctx"), 16384);
});
