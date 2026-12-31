import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");
const appSvgSrc = fs.readFileSync(path.join(rootDir, "web", "app-svg.js"), "utf8");
const sessionsSrc = fs.readFileSync(path.join(rootDir, "web", "app-sessions.js"), "utf8");

function extractFunction(src, name) {
  const asyncSig = `async function ${name}(`;
  const syncSig = `function ${name}(`;
  let start = src.indexOf(asyncSig);
  if (start === -1) start = src.indexOf(syncSig);
  assert.notEqual(start, -1, `Could not find ${syncSig}`);
  let parenDepth = 0;
  const paramStart = src.indexOf("(", start);
  let paramEnd = paramStart;
  for (let i = paramStart; i < src.length; i += 1) {
    if (src[i] === "(") parenDepth += 1;
    else if (src[i] === ")") {
      parenDepth -= 1;
      if (parenDepth === 0) {
        paramEnd = i;
        break;
      }
    }
  }
  const braceStart = src.indexOf("{", paramEnd);
  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let inTemplate = false;
  let inLineComment = false;
  let inBlockComment = false;
  let escaped = false;
  for (let i = braceStart; i < src.length; i += 1) {
    const ch = src[i];
    const next = src[i + 1];
    if (inLineComment) {
      if (ch === "\n") inLineComment = false;
      continue;
    }
    if (inBlockComment) {
      if (ch === "*" && next === "/") {
        inBlockComment = false;
        i += 1;
      }
      continue;
    }
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === "\\" && (inSingle || inDouble || inTemplate)) {
      escaped = true;
      continue;
    }
    if (!inSingle && !inDouble && !inTemplate) {
      if (ch === "/" && next === "/") {
        inLineComment = true;
        i += 1;
        continue;
      }
      if (ch === "/" && next === "*") {
        inBlockComment = true;
        i += 1;
        continue;
      }
    }
    if (inSingle) {
      if (ch === "'") inSingle = false;
      continue;
    }
    if (inDouble) {
      if (ch === '"') inDouble = false;
      continue;
    }
    if (inTemplate) {
      if (ch === "`") inTemplate = false;
      continue;
    }
    if (ch === "'") {
      inSingle = true;
      continue;
    }
    if (ch === '"') {
      inDouble = true;
      continue;
    }
    if (ch === "`") {
      inTemplate = true;
      continue;
    }
    if (ch === "{") depth += 1;
    else if (ch === "}") {
      depth -= 1;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error(`Unterminated function ${name}`);
}

function makeSandbox() {
  let idSeq = 0;
  const ctx = {
    Math,
    Date,
    Number,
    String,
    Boolean,
    Array,
    Object,
    JSON,
    Map,
    Set,
    RegExp,
    Error,
    setTimeout,
    clearTimeout,
    chatMessages: [],
    chatStreamLock: false,
    chatEditingMessageId: "",
    chatEditingDraft: "",
    chatEditingAttachments: [],
    speakingMsgId: "",
    chatLastUsedTokens: 0,
    chatSessions: new Map(),
    nanoid: () => `id-${++idSeq}`,
    escapeHtml: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    t: (k, params = {}) => {
      let s = k;
      for (const [pk, pv] of Object.entries(params)) s += ` ${pk}=${pv}`;
      return s;
    },
    modelCaps: () => new Set(["tools"]),
    modelByName: () => ({ context_length: 8192 }),
    renderMarkdownSafe: (s) => `<p>${s}</p>`,
    renderAssistantToolLog: (m) => `<div class="tools">${m.toolLog.length}</div>`,
    renderAssistantTimeline: (m) => `<div class="tl">${m.timeline.length}</div>`,
    assistantMetricHTML: () => "",
    formatMetaElapsedSecondsTitle: () => "",
    thinkLabel: () => "Thinking",
    splitThink: (raw) => {
      const idx = raw.indexOf("</think>");
      if (raw.startsWith("<think>") && idx !== -1) {
        return { think: raw.slice(7, idx), answer: raw.slice(idx + 8), inThink: false };
      }
      if (raw.startsWith("<think>")) {
        return { think: raw.slice(7), answer: "", inThink: true };
      }
      return { think: "", answer: raw, inThink: false };
    },
    splitThinkSegment: (seg) => ({ think: "", answer: seg, inThink: false, closePrevious: false }),
    stopStreamTicker: () => {},
    stopThinkTicker: () => {},
    startThinkTicker: () => {},
    updateLiveAssistantTPS: () => {},
    updateStreamBar: () => {},
    updateChatContextMeter: () => {},
    scheduleRenderChatMessages: () => {},
    flushChatRender: () => {},
    attachSpeechToAssistantReply: () => {
      ctx.speechCalled = true;
    },
    speechCalled: false,
    refreshModels: async () => {},
    toast: () => {},
    $: () => ({ value: "test-model" }),
  };
  vm.createContext(ctx);
  vm.runInContext(
    [
      extractFunction(appSvgSrc, "flushSegmentToTimeline"),
      extractFunction(appSvgSrc, "applyChatStreamEvent"),
      extractFunction(appSvgSrc, "prepareAssistantMessageForContinue"),
      extractFunction(appSvgSrc, "renderSingleChatMessageHTML"),
      extractFunction(appSvgSrc, "clearAutoContinueTimer"),
      extractFunction(appSvgSrc, "stopAutoContinue"),
      extractFunction(appSvgSrc, "maybeAutoContinueToolLimitedMessage"),
      extractFunction(sessionsSrc, "sessionBadgeState"),
      extractFunction(sessionsSrc, "sessionRowBadgeHtml"),
    ].join("\n\n"),
    ctx,
  );
  return ctx;
}

test("applyChatStreamEvent sets toolLimit cleanly on done_reason=tool_limit without error or speech", () => {
  const ctx = makeSandbox();
  const msg = {
    id: "m1",
    role: "assistant",
    model: "m",
    content: "",
    thinkContent: "",
    toolLog: [{ name: "web_search", status: "ok" }],
    timeline: [],
    segmentFlushIndex: 0,
    streaming: true,
  };
  const streamCtx = { raw: "Partial answer", turnStartedAt: Date.now() - 1000, modelName: "m" };
  ctx.applyChatStreamEvent(msg, "done", {
    done_reason: "tool_limit",
    elapsed_ms: 1000,
    completion_tokens: 50,
    tool_limit: {
      rounds_used: 30,
      base_rounds: 30,
      next_rounds: 30,
      continue_count: 0,
      token: "tc-123",
    },
  }, streamCtx);

  assert.equal(msg.isError, undefined);
  assert.equal(msg.streaming, false);
  assert.equal(msg.raw, "Partial answer");
  assert.equal(ctx.speechCalled, false);
  assert.deepEqual(JSON.parse(JSON.stringify(msg.toolLimit)), {
    roundsUsed: 30,
    baseRounds: 30,
    nextRounds: 30,
    continueCount: 0,
    token: "tc-123",
  });
});

test("renderSingleChatMessageHTML shows Continue button only on last non-streaming paused assistant message", () => {
  const ctx = makeSandbox();
  const msg = {
    id: "m1",
    role: "assistant",
    model: "m",
    content: "Done so far",
    streaming: false,
    toolLog: [{ name: "list_dir", status: "ok" }],
    toolLimit: { roundsUsed: 45, baseRounds: 45, nextRounds: 45, continueCount: 0, token: "tok" },
  };
  ctx.chatMessages = [msg];
  const html = ctx.renderSingleChatMessageHTML(msg, 0, -1);
  assert.match(html, /class="chat-continue-btn"/);
  assert.match(html, /chat\.tool_limit_continue next=45/);
  assert.match(html, /used=45 next=45 total=90/);

  msg.streaming = true;
  const streamingHtml = ctx.renderSingleChatMessageHTML(msg, 0, -1);
  assert.doesNotMatch(streamingHtml, /class="chat-continue-btn"/);
});

test("renderSingleChatMessageHTML renders the always-continue toggle with active state", () => {
  const ctx = makeSandbox();
  const msg = {
    id: "m1",
    role: "assistant",
    model: "m",
    content: "Done so far",
    streaming: false,
    toolLog: [],
    toolLimit: { roundsUsed: 45, baseRounds: 45, nextRounds: 45, continueCount: 0, token: "tok" },
  };
  ctx.chatMessages = [msg];
  const offHtml = ctx.renderSingleChatMessageHTML(msg, 0, -1);
  assert.match(offHtml, /class="chat-continue-always-btn"/);
  assert.match(offHtml, /aria-pressed="false"/);
  assert.match(offHtml, /chat\.tool_limit_continue_always/);

  msg.autoContinue = true;
  const onHtml = ctx.renderSingleChatMessageHTML(msg, 0, -1);
  assert.match(onHtml, /class="chat-continue-always-btn active"/);
  assert.match(onHtml, /aria-pressed="true"/);
  assert.match(onHtml, /chat\.tool_limit_continue_always_on/);
});

test("maybeAutoContinueToolLimitedMessage resumes paused auto-continue when idle", async () => {
  const ctx = makeSandbox();
  const msg = {
    id: "m1",
    role: "assistant",
    streaming: false,
    autoContinue: true,
    toolLimit: { roundsUsed: 45, baseRounds: 45, nextRounds: 45, continueCount: 0, token: "tok" },
  };
  ctx.chatMessages = [msg];
  const calls = [];
  ctx.continueToolLimitedMessage = (id) => {
    calls.push(id);
    return Promise.resolve();
  };
  ctx.maybeAutoContinueToolLimitedMessage(msg);
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(calls, ["m1"]);

  ctx.chatStreamLock = true;
  ctx.maybeAutoContinueToolLimitedMessage(msg);
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(calls, ["m1"]);

  msg.autoContinue = false;
  ctx.chatStreamLock = false;
  ctx.maybeAutoContinueToolLimitedMessage(msg);
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(calls, ["m1"]);
});

test("prepareAssistantMessageForContinue preserves restored session history and cursor", () => {
  const ctx = makeSandbox();
  const msg = {
    id: "m1",
    role: "assistant",
    model: "m",
    raw: "<think>\nplan\n</think>\nfirst part",
    thinkContent: "plan",
    content: "first part",
    toolLog: [{ name: "web_search", status: "ok" }],
    timeline: [],
    streaming: false,
    doneReason: "tool_limit",
    elapsedMs: 2500,
    toolLimit: { roundsUsed: 30, baseRounds: 30, nextRounds: 30, continueCount: 0 },
  };

  const runCtx = ctx.prepareAssistantMessageForContinue(msg);
  assert.equal(msg.streaming, true);
  assert.equal(msg.toolLimit, null);
  assert.equal(msg.doneReason, "");
  assert.equal(msg.segmentFlushIndex, msg.raw.length);
  assert.equal(msg.thinkBlockClosed, true);
  assert.equal(runCtx.raw, msg.raw);
  assert.deepEqual(
    JSON.parse(JSON.stringify(msg.timeline.map((s) => s.type))),
    ["think", "tool", "md"],
  );
});

test("session badges render white dot when awaiting_continue is true even if unseen is false", () => {
  const ctx = makeSandbox();
  ctx.chatSessions.set("s1", {
    id: "s1",
    model: "m1",
    status: "idle",
    unseen: false,
    awaiting_continue: true,
  });

  const st = ctx.sessionBadgeState("m1");
  assert.deepEqual(JSON.parse(JSON.stringify(st)), { running: 0, unseen: 1 });

  const badgeHtml = ctx.sessionRowBadgeHtml(ctx.chatSessions.get("s1"));
  assert.match(badgeHtml, /session-badge-unseen/);
  assert.match(badgeHtml, /chat\.session_badge_continue/);
});
