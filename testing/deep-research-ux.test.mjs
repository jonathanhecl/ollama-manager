import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");

const htmlSrc = fs.readFileSync(path.join(rootDir, "web", "index.html"), "utf8");
const styleSrc = fs.readFileSync(path.join(rootDir, "web", "style.css"), "utf8");
const svgSrc = fs.readFileSync(path.join(rootDir, "web", "app-svg.js"), "utf8");
const sessionsSrc = fs.readFileSync(path.join(rootDir, "web", "app-sessions.js"), "utf8");
const agentModeSrc = fs.readFileSync(path.join(rootDir, "web", "app-agent_mode.js"), "utf8");
const i18nSrc = fs.readFileSync(path.join(rootDir, "web", "i18n.js"), "utf8");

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

function buildSessionsHarness() {
  const sandbox = {
    chatSessions: new Map([["s1", { id: "s1", model: "m1", status: "running" }]]),
    chatSessionId: "s1",
    chatSessionStopping: false,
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
    extractFunction(sessionsSrc, "mergeSessionSummary"),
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

test("syncSessionRunWithStatus ignores stale terminal summaries while a send is pending", () => {
  for (const status of ["idle", "error", "cancelled"]) {
    const sb = buildSessionsHarness();
    sb.chatSessionRunPending = true;
    sb.chatMessages[1].streamStartedAt = Date.now();

    sb.syncSessionRunWithStatus({ id: "s1", status, model: "m1" });

    assert.equal(sb.chatSessionRunPending, true, `status ${status} must not settle the pending send`);
    assert.equal(sb.chatStreamLock, true);
    assert.notEqual(sb.chatSessionRun, null);
    assert.equal(sb.chatMessages.length, 2, `status ${status} must not open a second assistant bubble`);
    assert.equal(sb.chatMessages[1].streaming, true);
    assert.equal(sb.chatMessages[1].elapsedMs, undefined);
  }
});

test("resuming after an error keeps the optimistic assistant bubble when the turn starts", () => {
  const sb = buildSessionsHarness();
  sb.chatSessions.set("s1", { id: "s1", model: "m1", status: "error" });
  sb.chatSessionRunPending = true;
  // Fresh optimistic reply: empty, streaming, just started.
  const optimistic = { id: "a-live", role: "assistant", model: "m1", content: "", streaming: true, elapsedMs: 0, streamStartedAt: Date.now(), toolLog: [], timeline: [] };
  sb.chatMessages = [{ id: "u1", role: "user", content: "Continua, revisa bien diciembre" }, optimistic];
  sb.chatSessionRun = { raw: "", turnStartedAt: optimistic.streamStartedAt, modelName: "m1" };
  sb.chatStreamLock = true;
  sb.activeStreamMessage = optimistic;

  // 1. enqueueUser broadcasts the previous turn's error status before beginTurn.
  sb.mergeSessionSummary({ id: "s1", status: "error", model: "m1" });
  // 2. beginTurn then announces the session is running.
  sb.mergeSessionSummary({ id: "s1", status: "running", model: "m1" });

  assert.equal(sb.chatSessionRunPending, false);
  assert.equal(sb.chatMessages.length, 2, "stale error status must not leave a ghost bubble behind");
  assert.equal(sb.chatMessages[1], optimistic);
  assert.equal(sb.chatMessages[1].streaming, true);
  assert.equal(sb.chatMessages[1].elapsedMs, 0);
  assert.equal(sb.chatMessages[1].isError, undefined);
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

test("HTML & CSS configure mobile full-screen report view and star toggle button", () => {
  assert.ok(htmlSrc.includes('id="chat-artifact-head-star"'), "header star toggle missing in index.html");
  assert.ok(i18nSrc.includes('"chat.artifact.back_to_chat": "Back to chat & plan"'));
  assert.ok(i18nSrc.includes('"chat.artifact.back_to_chat": "Volver al chat y plan"'));
  assert.ok(styleSrc.includes(".chat-artifact-star-btn"));
  assert.ok(styleSrc.includes(".chat-view.artifact-open:not(.chat-options-open) .chat-transcript-wrap"));
  assert.ok(styleSrc.includes("flex: 1 1 100%;"));
  assert.ok(styleSrc.includes("max-height: none;"));
  assert.ok(!styleSrc.includes("max-height: 48vh;"));
});

test("chat markdown links use the theme accent color", () => {
  assert.ok(styleSrc.includes(".chat-md a,"));
  assert.ok(styleSrc.includes(".chat-md a:visited"));
  assert.match(styleSrc, /\.chat-md a,[^{}]*\{[^}]*color:\s*var\(--accent\)/);
  assert.ok(styleSrc.includes(".chat-md a:hover"));
});

test("mobile artifact star toggles full-screen report vs chat+plan cleanly and respects auto-open guard", () => {
  function makeClassList() {
    const set = new Set();
    return {
      add: (c) => set.add(c),
      remove: (c) => set.delete(c),
      contains: (c) => set.has(c),
      toggle: (c, force) => {
        const next = force === undefined ? !set.has(c) : Boolean(force);
        if (next) set.add(c);
        else set.delete(c);
        return next;
      },
    };
  }
  function makeEl(id, hidden = false) {
    const attrs = {};
    const styleProps = {};
    return {
      id,
      hidden,
      textContent: "",
      src: "",
      srcdoc: "",
      dataset: {},
      classList: makeClassList(),
      setAttribute(k, v) {
        attrs[k] = String(v);
        if (k === "srcdoc") this.srcdoc = String(v);
      },
      getAttribute(k) {
        return attrs[k];
      },
      hasAttribute(k) {
        return Object.prototype.hasOwnProperty.call(attrs, k);
      },
      removeAttribute(k) {
        delete attrs[k];
        if (k === "srcdoc") this.srcdoc = "";
      },
      style: {
        setProperty(k, v) { styleProps[k] = v; },
        getPropertyValue(k) { return styleProps[k] || ""; },
      },
    };
  }

  const chatView = makeEl("chat-view", false);
  const panel = makeEl("chat-artifact-panel", true);
  const frame = makeEl("chat-artifact-frame", false);
  const titleEl = makeEl("chat-artifact-title", false);
  const splitter = makeEl("chat-splitter", true);
  const starBtn = makeEl("chat-artifact-btn", true);
  const headStarBtn = makeEl("chat-artifact-head-star", false);
  const optionsToggle = makeEl("chat-options-toggle", false);
  const els = {
    "chat-view": chatView,
    "chat-artifact-panel": panel,
    "chat-artifact-frame": frame,
    "chat-artifact-title": titleEl,
    "chat-splitter": splitter,
    "chat-artifact-btn": starBtn,
    "chat-artifact-head-star": headStarBtn,
    "chat-options-toggle": optionsToggle,
  };

  let now = 50000;
  class MockDate extends Date {
    static now() { return now; }
  }

  const sb = {
    window: { innerWidth: 390, location: { href: "http://localhost:7860/chat" } },
    localStorage: { getItem: () => null },
    URL,
    Date: MockDate,
    Boolean,
    String,
    Math,
    $: (id) => els[id] || null,
    activeArtifactUrl: "",
    activeArtifactTimestamp: "",
    activeArtifactName: "",
    chatArtifactVisibleBeforeOptions: false,
    chatArtifactWidthSet: false,
    t: (k) => k,
    escapeHtml: (s) => String(s ?? ""),
    applyArtifactWidth: (cv, w) => {
      cv.style.setProperty("--chat-right-width", String(w));
    },
  };

  vm.createContext(sb);
  const code = [
    "let chatArtifactNeedsReload = false;",
    extractFunction(agentModeSrc, "updateArtifactResourceBtn"),
    extractFunction(agentModeSrc, "isMobileChatViewport"),
    extractFunction(agentModeSrc, "showArtifactPanel"),
    extractFunction(agentModeSrc, "hideArtifactPanel"),
    extractFunction(agentModeSrc, "toggleArtifactPanel"),
    extractFunction(agentModeSrc, "syncChatPanels"),
  ].join("\n\n");
  vm.runInContext(code, sb);

  const reportUrl = "/api/artifacts/m/2026-12-10_01-00-00/";

  // 1. Automatic SSE event on mobile keeps report hidden and lights up star button instead.
  sb.showArtifactPanel(reportUrl, "Flux Report", false, { auto: true });
  assert.equal(panel.hidden, true);
  assert.equal(chatView.classList.contains("artifact-open"), false);
  assert.equal(starBtn.hidden, false);
  assert.equal(starBtn.classList.contains("is-active"), false);

  // 2. First star tap opens full-screen report and loads the URL.
  sb.toggleArtifactPanel();
  assert.equal(panel.hidden, false);
  assert.equal(chatView.classList.contains("artifact-open"), true);
  assert.equal(splitter.hidden, true);
  assert.ok(frame.src.includes(reportUrl));
  assert.equal(frame.dataset.loadedUrl, reportUrl);
  assert.equal(starBtn.classList.contains("is-active"), true);
  assert.equal(starBtn.getAttribute("aria-pressed"), "true");
  assert.equal(headStarBtn.getAttribute("aria-pressed"), "true");

  // 3. Second star tap hides report back to chat+plan while preserving frame.src.
  const loadedSrcBeforeHide = frame.src;
  sb.toggleArtifactPanel();
  assert.equal(panel.hidden, true);
  assert.equal(chatView.classList.contains("artifact-open"), false);
  assert.equal(frame.src, loadedSrcBeforeHide);
  assert.equal(starBtn.classList.contains("is-active"), false);
  assert.equal(headStarBtn.getAttribute("aria-pressed"), "false");

  // 4. Third star tap reopens without reloading frame.src when nothing changed.
  now += 1000;
  sb.toggleArtifactPanel();
  assert.equal(panel.hidden, false);
  assert.equal(frame.src, loadedSrcBeforeHide);

  // 5. Background update while hidden marks needsReload so reopening fetches fresh content.
  sb.toggleArtifactPanel();
  assert.equal(panel.hidden, true);
  vm.runInContext("chatArtifactNeedsReload = true;", sb);
  now += 2000;
  sb.toggleArtifactPanel();
  assert.equal(panel.hidden, false);
  assert.ok(frame.src.includes(`_t=${now}`), `expected cache-busted reload URL, got ${frame.src}`);

  // 6. Explicit hideArtifactPanel() (without keepFrame) clears iframe.
  sb.hideArtifactPanel();
  assert.equal(panel.hidden, true);
  assert.equal(frame.src, "about:blank");

  // 7. Desktop (> 1135px) still auto-opens side-by-side with splitter visible.
  sb.window.innerWidth = 1280;
  sb.showArtifactPanel(reportUrl, "Flux Report", false, { auto: true });
  assert.equal(panel.hidden, false);
  assert.equal(splitter.hidden, false);
});

test("concept store tools and concepts_count pill are wired in app-svg.js and i18n.js", () => {
  for (const key of [
    "chat.tool.research_save_concept",
    "chat.tool.research_lookup",
    "chat.tool.research_delete_article",
    "chat.research.concepts",
    "chat.research.rag_exported",
  ]) {
    assert.ok(i18nSrc.includes(`"${key}"`), `missing i18n key ${key}`);
  }
  assert.ok(svgSrc.includes("research_save_concept"));
  assert.ok(svgSrc.includes("research_lookup"));
  assert.ok(svgSrc.includes("research_delete_article"));

  const sb = {
    t: (k, vars = {}) => {
      if (k === "chat.research.concepts") return `${vars.n} concepts`;
      if (k === "chat.research.sources") return `${vars.n} sources`;
      if (k === "chat.research.articles") return `${vars.n} articles`;
      if (k === "chat.research.title") return `Deep Research · Goal #${vars.id}`;
      return k;
    },
    escapeHtml: (s) => String(s ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;"),
    isResearchDockOpen: () => true,
    formatMetaElapsed: (ms) => `${Math.round((Number(ms) || 0) / 1000)}s`,
    Date,
  };
  vm.createContext(sb);
  vm.runInContext(extractFunction(svgSrc, "renderResearchProgressCard"), sb);

  const html = sb.renderResearchProgressCard({
    goal_id: 1,
    phase: "researching",
    sources_count: 4,
    concepts_count: 3,
    articles_count: 1,
    steps_done: 1,
    steps_total: 2,
    steps: [
      { id: "s1", title: "Scout concepts", status: "done" },
      { id: "s2", title: "Write chapter", status: "in_progress" },
    ],
  });
  assert.ok(html.includes("4 sources"));
  assert.ok(html.includes("3 concepts"));
  assert.ok(html.includes("1 articles"));
});

test("stopped progress state, stale openChatSession race guard, and showChatView session guard", async () => {
  const sb = buildSessionsHarness();
  sb.chatMessages[1].streaming = false;
  sb.chatMessages[1].researchProgress = { phase: "researching", activity: "Thinking..." };

  sb.handleChatSessionStreamEvent("cancelled", { data: "{}" });
  assert.equal(sb.chatMessages[1].stopped, true);
  assert.equal(sb.chatMessages[1].researchProgress.phase, "stopped");

  const cardSb = {
    t: (k) => (k === "chat.research.phase.stopped" ? "Stopped" : k),
    escapeHtml: (s) => String(s ?? ""),
    isResearchDockOpen: (p) => p !== "completed" && p !== "stopped",
    formatMetaElapsed: (ms) => `${Math.round((Number(ms) || 0) / 1000)}s`,
    Date,
  };
  vm.createContext(cardSb);
  vm.runInContext(extractFunction(svgSrc, "renderResearchProgressCard"), cardSb);
  const stoppedHtml = cardSb.renderResearchProgressCard({
    goal_id: 1,
    phase: "stopped",
    steps_done: 1,
    steps_total: 3,
    elapsed_ms: 4000,
    _receivedAt: 99999,
  });
  assert.ok(stoppedHtml.includes("chat-research-card--stopped"));
  assert.ok(stoppedHtml.includes(">Stopped<"));
  assert.ok(stoppedHtml.includes('data-research-received="0"'));
  assert.ok(!stoppedHtml.includes("chat-research-activity"));

  // openChatSession must close the previous SSE stream before fetching and ignore stale replies.
  const resolvers = new Map();
  let closeBeforeFetch = false;
  let fetchCount = 0;
  let activeStreamClosed = false;
  const openSb = {
    chatSessionId: "prev",
    chatSessionStream: { close() { activeStreamClosed = true; } },
    chatSessionOpeningId: null,
    chatSessionOpeningEvents: [],
    chatSessionStreamSeq: 0,
    chatSessionStopping: true,
    chatSessionRun: null,
    chatSessionRunPending: false,
    chatSessionResetting: false,
    chatStreamLock: false,
    activeStreamMessage: null,
    chatSessions: new Map(),
    currentView: "chat",
    closeChatSessionStream() {
      if (openSb.chatSessionStream) {
        openSb.chatSessionStream.close();
        openSb.chatSessionStream = null;
      }
    },
    api(path) {
      fetchCount += 1;
      if (fetchCount === 1 && openSb.chatSessionStream === null && activeStreamClosed) {
        closeBeforeFetch = true;
      }
      return new Promise((resolve) => {
        resolvers.set(path, resolve);
      });
    },
    loadChatSessions: async () => {},
    settleSessionRun: () => {},
    updateStreamBar: () => {},
    updateChatSendEnabled: () => {},
    applySessionTranscript: () => {},
    mergeSessionSummary: (d) => { openSb.chatSessions.set(d.id, d); },
    openChatSessionStream: () => {},
    markChatSessionSeen: () => {},
    renderSessionList: () => {},
    renderSessionBadges: () => {},
    saveActiveChatSession: () => {},
    showChatView: () => {},
    toast: () => {},
    t: (k) => k,
    encodeURIComponent,
    Promise,
  };
  vm.createContext(openSb);
  vm.runInContext(`let openChatSessionSeq = 0;\n${extractFunction(sessionsSrc, "openChatSession")}`, openSb);
  const p1 = openSb.openChatSession("s1");
  const p2 = openSb.openChatSession("s2");
  resolvers.get("/api/chat/sessions/s2")({ id: "s2", model: "m2", status: "idle", seq: 2, messages: [] });
  await p2;
  resolvers.get("/api/chat/sessions/s1")({ id: "s1", model: "m1", status: "idle", seq: 1, messages: [] });
  await p1;
  assert.equal(closeBeforeFetch, true, "expected SSE closed before fetching next session");
  assert.equal(openSb.chatSessionId, "s2", "expected stale s1 response to be ignored");

  // showChatView must NOT call applyChatDefaultsForModel when a persistent session is active.
  let applyDefaultsCalled = 0;
  const chatSrc = fs.readFileSync(path.join(rootDir, "web", "app-chat.js"), "utf8");
  const viewSb = {
    $: (id) => (id === "chat-view"
      ? { classList: { remove: () => {}, contains: () => false }, hidden: false }
      : { classList: { add: () => {}, remove: () => {} }, hidden: false, value: "m1", focus: () => {} }),
    currentView: "models",
    chatMessages: [{ id: "u1", role: "user", content: "hi" }],
    chatSessionId: "s1",
    activeName: null,
    window: { location: { pathname: "/" } },
    document: { querySelectorAll: () => [] },
    hideAllMainViews: () => {},
    updateChatSessionChrome: () => {},
    syncChatPanels: () => {},
    syncChatModelOptions: () => {},
    updateChatCapabilityUI: () => {},
    chatRagValidateSelection: () => {},
    updateChatContextMeter: () => {},
    updateChatSendEnabled: () => {},
    applyChatDefaultsForModel() { applyDefaultsCalled += 1; },
    syncChatModelScope: () => {},
    markChatSessionSeen: () => {},
    setTimeout: () => {},
    toast: () => {},
    t: (k) => k,
  };
  vm.createContext(viewSb);
  vm.runInContext(extractFunction(chatSrc, "showChatView"), viewSb);
  viewSb.showChatView();
  assert.equal(applyDefaultsCalled, 0, "expected showChatView not to overwrite active session settings");
});
