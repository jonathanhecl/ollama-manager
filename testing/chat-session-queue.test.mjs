import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");
const sessionsSrc = fs.readFileSync(path.join(rootDir, "web", "app-sessions.js"), "utf8");

function extractFunction(src, name) {
  const asyncSig = `async function ${name}(`;
  const syncSig = `function ${name}(`;
  let start = src.indexOf(asyncSig);
  if (start === -1) start = src.indexOf(syncSig);
  assert.notEqual(start, -1, `Could not find ${syncSig}`);
  let parenDepth = 0;
  let paramEnd = src.indexOf("(", start);
  for (let i = paramEnd; i < src.length; i += 1) {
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
  throw new Error(`Unclosed function ${name}`);
}

function buildQueueHarness({ apiImpl } = {}) {
  let idSeq = 0;
  const elements = {
    "chat-model": { value: "m1" },
  };
  const sandbox = {
    chatSessions: new Map([["s1", { id: "s1", model: "m1", status: "idle" }]]),
    chatSessionId: "s1",
    chatSessionStopping: false,
    chatSessionRun: null,
    chatSessionRunPending: false,
    chatSessionResetting: false,
    chatStreamLock: false,
    activeStreamMessage: null,
    activeName: "m1",
    chatMessages: [],
    chatPendingQueue: [],
    chatEditingMessageId: "",
    chatEditingDraft: "",
    chatResearchStepsOpen: null,
    currentView: "chat",
    renderQueueCalls: 0,
    renderMessagesCalls: 0,
    Date,
    Set,
    Map,
    Array,
    JSON,
    String,
    Number,
    Boolean,
    $: (id) => elements[id] || null,
    t: (k, params) => (params && params.msg ? `${k}: ${params.msg}` : k),
    nanoid: () => `id-${++idSeq}`,
    newAssistantMessage: () => ({
      id: `a-${++idSeq}`,
      role: "assistant",
      content: "",
      raw: "",
      streaming: true,
      toolLog: [],
      timeline: [],
      _rev: 0,
    }),
    splitThink: (raw) => ({ think: "", answer: raw || "" }),
    updateStreamBar: () => {},
    updateChatSendEnabled: () => {},
    stopThinkTicker: () => {},
    stopStreamTicker: () => {},
    startStreamTicker: () => {},
    flushChatRender: () => {},
    renderChatMessages() { sandbox.renderMessagesCalls += 1; },
    scheduleRenderChatMessages: () => {},
    scrollChatToBottom: () => {},
    renderChatQueue() { sandbox.renderQueueCalls += 1; },
    refreshModelArtifactCount: async () => {},
    refreshModels: async () => {},
    markChatSessionSeen: () => {},
    resetChatState: () => {},
    saveActiveChatSession: () => {},
    toast: () => {},
    api: apiImpl || (async () => ({ ok: true, status: "running", queued: false, queue_id: "q-direct", queue: [] })),
    applyChatStreamEvent: (msg, name, data) => {
      if (name === "error") {
        msg.isError = true;
        msg.error = data?.error || "error";
        msg.streaming = false;
      }
    },
  };
  vm.createContext(sandbox);
  const code = [
    extractFunction(sessionsSrc, "sessionMessageToChatMessage"),
    extractFunction(sessionsSrc, "sessionQueueMessageToChatMessage"),
    extractFunction(sessionsSrc, "setSessionQueueFromDetail"),
    extractFunction(sessionsSrc, "chatSessionQueueHas"),
    extractFunction(sessionsSrc, "chatAttachForWire"),
    extractFunction(sessionsSrc, "sessionLiveMessage"),
    extractFunction(sessionsSrc, "ensureSessionLiveMessage"),
    extractFunction(sessionsSrc, "adoptBarrierAssistant"),
    extractFunction(sessionsSrc, "mergeSessionSummary"),
    extractFunction(sessionsSrc, "syncSessionRunWithStatus"),
    extractFunction(sessionsSrc, "settleSessionRun"),
    extractFunction(sessionsSrc, "handleChatSessionStreamEvent"),
    extractFunction(sessionsSrc, "sendChatSessionMessage"),
  ].join("\n\n");
  vm.runInContext(code, sandbox);
  return sandbox;
}

test("direct send clears _optimistic so subsequent organic queued_user appends to chatMessages", async () => {
  const sb = buildQueueHarness({
    apiImpl: async (_url, opts) => {
      if (opts?.body?.content === "turn 1") {
        return { ok: true, status: "running", queued: false, queue_id: "q-1", queue: [] };
      }
      return {
        ok: true,
        status: "running",
        queued: true,
        queue_id: "q-2",
        queue: [{ role: "user", content: "turn 2 queued", queue_id: "q-2" }],
      };
    },
  });

  // Direct send while idle.
  await sb.sendChatSessionMessage("turn 1", []);
  assert.equal(sb.chatMessages.length, 2);
  assert.equal(sb.chatMessages[0].role, "user");
  assert.equal(sb.chatMessages[0]._optimistic, false);
  assert.equal(sb.chatMessages[0].queueId, "q-1");

  // Turn 1 finishes.
  sb.mergeSessionSummary({ id: "s1", model: "m1", status: "running" });

  // Second message queued while busy.
  await sb.sendChatSessionMessage("turn 2 queued", []);
  assert.equal(sb.chatPendingQueue.length, 1);
  assert.equal(sb.chatPendingQueue[0].id, "q-2");

  // Turn 1 finishes and turn 2 drains organically -> emits queued_user.
  sb.chatMessages[1].streaming = false;
  sb.settleSessionRun();
  sb.handleChatSessionStreamEvent("queued_user", {
    data: JSON.stringify({
      data: { role: "user", content: "turn 2 queued", queue_id: "q-2" },
    }),
  });

  assert.equal(sb.chatPendingQueue.length, 0);
  // queued_user appends the dequeued user message and ensureSessionLiveMessage()
  // immediately opens the streaming assistant bubble while status is running.
  assert.equal(sb.chatMessages.length, 4);
  assert.equal(sb.chatMessages[2].role, "user");
  assert.equal(sb.chatMessages[2].content, "turn 2 queued");
  assert.equal(sb.chatMessages[2].queueId, "q-2");
  assert.equal(sb.chatMessages[3].role, "assistant");
  assert.equal(sb.chatMessages[3].streaming, true);
});

test("promoted message flow: cancelled bumps _rev, queued_user moves item into transcript, running opens assistant", () => {
  const sb = buildQueueHarness();
  sb.chatSessions.set("s1", { id: "s1", model: "m1", status: "running" });
  sb.chatMessages = [
    { id: "u1", role: "user", content: "first", _optimistic: false, queueId: "q-1" },
    { id: "a1", role: "assistant", content: "partial", streaming: true, _rev: 1, streamStartedAt: 1000 },
  ];
  sb.chatPendingQueue = [{ id: "q-2", text: "promoted msg", attachments: [] }];
  sb.chatSessionRun = { raw: "partial", turnStartedAt: 1000, modelName: "m1" };
  sb.chatStreamLock = true;

  sb.handleChatSessionStreamEvent("cancelled", { data: "{}" });
  assert.equal(sb.chatMessages[1].streaming, false);
  assert.equal(sb.chatMessages[1].stopped, true);
  assert.ok(sb.chatMessages[1]._rev > 1, "cancelled must bump _rev so renderer refreshes row");

  sb.handleChatSessionStreamEvent("queued_user", {
    data: JSON.stringify({
      data: { role: "user", content: "promoted msg", queue_id: "q-2" },
    }),
  });
  assert.equal(sb.chatPendingQueue.length, 0);
  assert.equal(sb.chatMessages.length, 4);
  assert.equal(sb.chatMessages[2].role, "user");
  assert.equal(sb.chatMessages[2].content, "promoted msg");
  assert.equal(sb.chatMessages[3].role, "assistant");
  assert.equal(sb.chatMessages[3].streaming, true);

  sb.mergeSessionSummary({ id: "s1", model: "m1", status: "running" });
  assert.equal(sb.chatMessages.length, 4);
  assert.equal(sb.chatMessages[3].role, "assistant");
  assert.equal(sb.chatMessages[3].streaming, true);
});

test("pre-beginTurn error stream event creates and renders an assistant error bubble", () => {
  const sb = buildQueueHarness();
  sb.chatSessions.set("s1", { id: "s1", model: "m1", status: "error" });
  sb.chatMessages = [
    { id: "u1", role: "user", content: "hello", queueId: "q-1" },
  ];

  sb.handleChatSessionStreamEvent("error", {
    data: JSON.stringify({ data: { error: "boom before beginTurn" } }),
  });

  assert.equal(sb.chatMessages.length, 2);
  assert.equal(sb.chatMessages[1].role, "assistant");
  assert.equal(sb.chatMessages[1].isError, true);
  assert.equal(sb.chatMessages[1].error, "boom before beginTurn");
  assert.equal(sb.chatMessages[1].streaming, false);
});

test("setSessionQueueFromDetail ignores queue_id already moved into chatMessages by queued_user", () => {
  const sb = buildQueueHarness();
  sb.chatMessages = [
    { id: "u1", role: "user", content: "already started", queueId: "q-2" },
  ];

  sb.setSessionQueueFromDetail([
    { role: "user", content: "already started", queue_id: "q-2" },
    { role: "user", content: "still waiting", queue_id: "q-3" },
  ]);

  assert.equal(sb.chatPendingQueue.length, 1);
  assert.equal(sb.chatPendingQueue[0].id, "q-3");
});

test("direct send per-session busy race rolls back optimistic bubbles when server reports queued", async () => {
  const sb = buildQueueHarness({
    apiImpl: async () => ({
      ok: true,
      status: "running",
      queued: true,
      queue_id: "q-race",
      queue: [{ role: "user", content: "raced message", queue_id: "q-race" }],
    }),
  });

  await sb.sendChatSessionMessage("raced message", []);

  assert.equal(sb.chatMessages.length, 0, "optimistic user and assistant bubbles must be rolled back");
  assert.equal(sb.chatPendingQueue.length, 1);
  assert.equal(sb.chatPendingQueue[0].id, "q-race");
  assert.equal(sb.chatSessionRunPending, false);
});
