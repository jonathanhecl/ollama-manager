import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");

const svgSrc = fs.readFileSync(path.join(rootDir, "web", "app-svg.js"), "utf8");
const sessionsSrc = fs.readFileSync(path.join(rootDir, "web", "app-sessions.js"), "utf8");
const agentModeSrc = fs.readFileSync(path.join(rootDir, "web", "app-agent_mode.js"), "utf8");
const i18nSrc = fs.readFileSync(path.join(rootDir, "web", "i18n.js"), "utf8");

function extractFunction(src, name) {
  const sig = `function ${name}(`;
  const start = src.indexOf(sig);
  assert.notEqual(start, -1, `Could not find ${sig}`);
  let braceStart = src.indexOf("{", start);
  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let inTemplate = false;
  let escaped = false;
  for (let i = braceStart; i < src.length; i += 1) {
    const ch = src[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === "\\" && (inSingle || inDouble || inTemplate)) {
      escaped = true;
      continue;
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

function buildSessionsHarness() {
  const sandbox = {
    chatSessions: new Map([["s1", { id: "s1", model: "m1", status: "running" }]]),
    chatSessionId: "s1",
    chatSessionRun: { raw: "", turnStartedAt: 1000, modelName: "m1" },
    chatSessionRunPending: false,
    chatSessionResetting: false,
    chatStreamLock: true,
    activeStreamMessage: null,
    chatMessages: [
      { id: "u1", role: "user", content: "Research Flux" },
      { id: "a1", role: "assistant", roleName: "assistant", content: "Partial", streaming: true, streamStartedAt: 1000 },
    ],
    chatPendingQueue: [
      { id: "q1", text: "Fix chapter 1" },
      { id: "q2", text: "Keep this queued" },
    ],
    chatResearchStepsOpen: null,
    currentView: "chat",
    renderQueueCalls: 0,
    Date,
    Set,
    Map,
    Array,
    JSON,
    String,
    Number,
    Boolean,
    $: () => null,
    t: (k) => k,
    nanoid: () => "id-1",
    newAssistantMessage: () => ({ id: "a-new", role: "assistant", content: "", streaming: true, toolLog: [], timeline: [] }),
    updateStreamBar: () => {},
    updateChatSendEnabled: () => {},
    stopThinkTicker: () => {},
    stopStreamTicker: () => {},
    startStreamTicker: () => {},
    flushChatRender: () => {},
    renderChatMessages: () => {},
    scheduleRenderChatMessages: () => {},
    scrollChatToBottom: () => {},
    renderChatQueue() { sandbox.renderQueueCalls += 1; },
    refreshModelArtifactCount: async () => {},
    refreshModels: async () => {},
    markChatSessionSeen: () => {},
    resetChatState: () => {},
    applyChatStreamEvent: () => {},
    toast: () => {},
  };
  vm.createContext(sandbox);
  const code = [
    extractFunction(sessionsSrc, "sessionLiveMessage"),
    extractFunction(sessionsSrc, "ensureSessionLiveMessage"),
    extractFunction(sessionsSrc, "adoptBarrierAssistant"),
    extractFunction(sessionsSrc, "syncSessionRunWithStatus"),
    extractFunction(sessionsSrc, "settleSessionRun"),
    extractFunction(sessionsSrc, "handleChatSessionStreamEvent"),
  ].join("\n\n");
  vm.runInContext(code, sandbox);
  return sandbox;
}

test("handleChatSessionStreamEvent handles cancelled cleanly without setting error state", () => {
  const sb = buildSessionsHarness();
  sb.chatSessionRunPending = true;

  sb.handleChatSessionStreamEvent("cancelled", { data: "{}" });

  assert.equal(sb.chatStreamLock, false);
  assert.equal(sb.chatSessionRunPending, false);
  assert.equal(sb.chatSessionRun, null);
  assert.equal(sb.chatMessages[1].streaming, false);
  assert.equal(sb.chatMessages[1].stopped, true);
  assert.notEqual(sb.chatMessages[1].isError, true);
  assert.equal(sb.chatMessages[1].error, undefined);
});

test("handleChatSessionStreamEvent consumes queued messages on queue_consumed", () => {
  const sb = buildSessionsHarness();

  sb.handleChatSessionStreamEvent("queue_consumed", {
    data: JSON.stringify({ data: { queue_ids: ["q1"] } }),
  });

  assert.equal(sb.chatPendingQueue.length, 1);
  assert.equal(sb.chatPendingQueue[0].id, "q2");
  assert.equal(sb.renderQueueCalls, 1);
});

test("syncSessionRunWithStatus settles cancelled even when chatSessionRunPending is true", () => {
  const sb = buildSessionsHarness();
  sb.chatSessionRunPending = true;

  sb.syncSessionRunWithStatus({ id: "s1", status: "cancelled", model: "m1" });
  assert.equal(sb.chatSessionRunPending, false);
  assert.equal(sb.chatStreamLock, false);
  assert.equal(sb.chatSessionRun, null);
});

test("Escape handler closes panels progressively and does not abort active Deep Research", () => {
  let keydownHandler = null;
  let hidePanelCalls = 0;
  let renderDockCalls = 0;
  let stopCalls = 0;
  let blurred = false;

  const elements = {
    "chat-view": { classList: { contains: () => false, remove: () => {} } },
    "chat-artifact-panel": { hidden: false },
    "chat-research-dock": { hidden: false },
    "chat-deep-research": { checked: true },
    "chat-stop-btn": null,
    "chat-input": null,
  };

  const doc = {
    activeElement: null,
    querySelector: () => null,
    addEventListener(type, fn) {
      if (type === "keydown") keydownHandler = fn;
    },
  };

  // Extract only the keydown listener block in wireChatComposerShortcuts (lines around stop-btn + document keydown).
  const keydownStart = agentModeSrc.indexOf('  document.addEventListener("keydown", (e) => {');
  const keydownEnd = agentModeSrc.indexOf('  $("chat-input")?.addEventListener("keydown"', keydownStart);
  assert.ok(keydownStart > 0 && keydownEnd > keydownStart, "Could not locate document keydown handler");
  const keydownSnippet = agentModeSrc.slice(keydownStart, keydownEnd);

  let phase = "researching";
  let dockOpen = true;
  const sb = {
    document: doc,
    Boolean,
    String,
    $: (id) => elements[id] || null,
    currentView: "chat",
    chatStreamLock: true,
    chatSessionId: "s1",
    chatResearchStepsOpen: true,
    hideArtifactPanel() {
      elements["chat-artifact-panel"].hidden = true;
      hidePanelCalls += 1;
    },
    isResearchDockOpen: () => dockOpen,
    latestChatResearchProgress: () => ({ phase }),
    renderChatResearchDock() {
      dockOpen = Boolean(sb.chatResearchStepsOpen);
      renderDockCalls += 1;
    },
    stopChatGeneration() {
      stopCalls += 1;
    },
    syncChatPanels: () => {},
  };

  vm.createContext(sb);
  vm.runInContext(keydownSnippet, sb);
  assert.equal(typeof keydownHandler, "function");

  const makeEvt = (overrides = {}) => ({
    key: "Escape",
    defaultPrevented: false,
    preventDefault() {
      this.prevented = true;
    },
    ...overrides,
  });

  // 1st Escape: closes artifact panel first, does NOT stop Deep Research.
  keydownHandler(makeEvt());
  assert.equal(hidePanelCalls, 1);
  assert.equal(stopCalls, 0);

  // 2nd Escape: collapses expanded research dock, does NOT stop Deep Research.
  keydownHandler(makeEvt());
  assert.equal(renderDockCalls, 1);
  assert.equal(sb.chatResearchStepsOpen, false);
  assert.equal(stopCalls, 0);

  // 3rd Escape with focused input inside #chat-view: blurs input, does NOT stop.
  doc.activeElement = {
    tagName: "TEXTAREA",
    closest: (sel) => (sel === "#chat-view" ? elements["chat-view"] : null),
    blur() {
      blurred = true;
    },
  };
  keydownHandler(makeEvt());
  assert.equal(blurred, true);
  assert.equal(stopCalls, 0);

  // 4th Escape with nothing focused while Deep Research is running: still does NOT abort.
  doc.activeElement = null;
  keydownHandler(makeEvt());
  assert.equal(stopCalls, 0);

  // Explicit Ctrl+Shift+Backspace still stops Deep Research immediately.
  keydownHandler(makeEvt({ key: "Backspace", code: "Backspace", ctrlKey: true, shiftKey: true }));
  assert.equal(stopCalls, 1);

  // Normal plain chat (Deep Research completed and checkbox unchecked): Escape stops normally.
  phase = "completed";
  elements["chat-deep-research"].checked = false;
  keydownHandler(makeEvt());
  assert.equal(stopCalls, 2);
});

test("renderAssistantToolLogEntry renders user_steering and research_read_source with i18n keys", () => {
  assert.ok(i18nSrc.includes('"chat.tool.user_steering": "Live user instruction"'));
  assert.ok(i18nSrc.includes('"chat.tool.user_steering": "Instrucción en vivo"'));
  assert.ok(i18nSrc.includes('"chat.tool.research_read_source": "Read saved source"'));
  assert.ok(i18nSrc.includes('"chat.tool.research_read_source": "Leer fuente guardada"'));

  const sb = {
    Object,
    String,
    Array,
    Number,
    Boolean,
    chatMessages: [],
    activeArtifactTimestamp: "",
    t: (k) => k,
    escapeHtml: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"),
    renderAssistantToolMediaHtml: () => "",
    fmtMs: (ms) => `${ms}ms`,
  };
  vm.createContext(sb);
  vm.runInContext(extractFunction(svgSrc, "renderAssistantToolLogEntry"), sb);

  const steerHtml = sb.renderAssistantToolLogEntry(
    { name: "user_steering", status: "ok", description: "Corrige el capítulo 2" },
    0,
    "m1"
  );
  assert.ok(steerHtml.includes("chat.tool.user_steering"));
  assert.ok(steerHtml.includes("Corrige el capítulo 2"));

  const srcHtml = sb.renderAssistantToolLogEntry(
    { name: "research_read_source", status: "ok", path: "source#4" },
    1,
    "m1"
  );
  assert.ok(srcHtml.includes("chat.tool.research_read_source"));
  assert.ok(srcHtml.includes("source#4"));
});
