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

const doneReasonLabels = {
  "chat.done_reason.stop": "stop",
  "chat.done_reason.length": "length limit",
  "chat.done_reason.loop_detected": "loop detected",
  "chat.done_reason.aborted": "stopped",
  "chat.done_reason.tool_limit": "tool limit",
  "chat.done_reason.error": "error",
};
const sandbox = {
  console,
  Date,
  Math,
  Number,
  String,
  Boolean,
  Array,
  Object,
  Promise,
  chatLastUsedTokens: 0,
  toast() {},
  t: (key) => doneReasonLabels[key] || key,
  modelCaps: () => new Set(),
  modelByName: () => null,
  nanoid: () => "seg-id",
  flushChatRender() {},
  updateLiveAssistantTPS() {},
  updateStreamBar() {},
  scheduleRenderChatMessages() {},
  startThinkTicker() {},
  stopThinkTicker() {},
  stopStreamTicker() {},
  updateChatContextMeter() {},
  refreshModels: async () => {},
};
sandbox.window = sandbox;
vm.createContext(sandbox);

for (const name of ["normalizeReasoningTags", "splitThink", "splitThinkSegment", "flushSegmentToTimeline", "formatDoneReason", "applyChatStreamEvent"]) {
  vm.runInContext(extractFunction(svgSrc, name), sandbox, { filename: `app-svg.js:${name}` });
}

function newAssistantMessage() {
  return {
    role: "assistant",
    model: "m",
    content: "",
    thinkContent: "",
    thinkOpen: true,
    streaming: true,
    toolLog: [],
    timeline: [],
    segmentFlushIndex: 0,
    thinkBlockStarted: false,
    thinkBlockClosed: false,
    _lastSegInThink: false,
    promptTokens: 0,
    completionTokens: 0,
    tokens: 0,
  };
}

function runTurn(events) {
  const msg = newAssistantMessage();
  const ctx = { raw: "", turnStartedAt: Date.now(), modelName: "m" };
  for (const [event, data] of events) {
    sandbox.applyChatStreamEvent(msg, event, data, ctx);
  }
  return { msg, ctx };
}

test("unclosed thinking field on stop is promoted to the visible answer", () => {
  const { msg, ctx } = runTurn([
    ["chunk", { message: { role: "assistant", thinking: "bright white headlights" } }],
    ["chunk", { message: { role: "assistant", thinking: " on a dark city street." } }],
    ["done", { elapsed_ms: 600, done_reason: "stop" }],
  ]);
  const want = "bright white headlights on a dark city street.";
  assert.equal(msg.content, want);
  assert.equal(msg.thinkContent, "");
  assert.equal(ctx.raw, want);
  assert.equal(msg.thinkBlockStarted, false);
  assert.equal(msg.timeline.length, 1);
  assert.equal(msg.timeline[0].type, "md");
  assert.equal(msg.timeline[0].content, want);
});

test("unclosed think tag in raw content on stop is promoted to the answer", () => {
  const { msg, ctx } = runTurn([
    ["chunk", { message: { role: "assistant", content: "bright white headlights on a dark city street." } }],
    ["done", { done_reason: "stop" }],
  ]);
  const want = "bright white headlights on a dark city street.";
  assert.equal(msg.content, want);
  assert.equal(msg.thinkContent, "");
  assert.equal(ctx.raw, want);
  assert.equal(msg.timeline.length, 1);
  assert.equal(msg.timeline[0].type, "md");
  assert.equal(msg.timeline[0].content, want);
});

test("closed thinking followed by content keeps the existing split", () => {
  const { msg } = runTurn([
    ["chunk", { message: { role: "assistant", thinking: "reasoning" } }],
    ["chunk", { message: { role: "assistant", content: "final answer" } }],
    ["done", { done_reason: "stop" }],
  ]);
  assert.equal(msg.thinkContent.trim(), "reasoning");
  assert.equal(msg.content.trim(), "final answer");
  assert.deepEqual(msg.timeline.map((it) => it.type), ["think", "md"]);
});

test("aborted unclosed thinking is not promoted", () => {
  const { msg } = runTurn([
    ["chunk", { message: { role: "assistant", thinking: "partial reasoning" } }],
    ["done", { done_reason: "aborted" }],
  ]);
  assert.equal(msg.content, "");
  assert.equal(msg.thinkContent.trim(), "partial reasoning");
});

test("earlier closed thinking plus unclosed tail is not promoted as a reply", () => {
  const { msg } = runTurn([
    ["chunk", { message: { role: "assistant", content: "<think>hidden thought</think><think>tail caption" } }],
    ["done", { done_reason: "stop" }],
  ]);
  assert.equal(msg.content, "");
  assert.match(msg.thinkContent, /tail caption/);
});

test("loop_detected stops unclosed thinking without promoting it", () => {
  const { msg, ctx } = runTurn([
    ["chunk", { message: { role: "assistant", thinking: "* **Okay, I will write a caption.**\n" } }],
    ["done", { done_reason: "loop_detected" }],
  ]);
  assert.equal(msg.content, "");
  assert.equal(msg.doneReason, "loop_detected");
  assert.match(msg.thinkContent, /Okay, I will write a caption/);
  assert.equal(msg.timeline[0].type, "think");
  assert.match(ctx.raw, /Okay, I will write a caption/);
});

test("loop_detected done reason has a readable label", () => {
  assert.equal(sandbox.formatDoneReason("loop_detected"), "loop detected");
  assert.equal(sandbox.formatDoneReason("length"), "length limit");
});
