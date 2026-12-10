import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import vm from "node:vm";

const web = join(dirname(fileURLToPath(import.meta.url)), "..", "web");
const svgSrc = readFileSync(join(web, "app-svg.js"), "utf8");
const i18nSrc = readFileSync(join(web, "i18n.js"), "utf8");
const htmlSrc = readFileSync(join(web, "index.html"), "utf8");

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

function extractScrollSection(src) {
  const startMarker = "/** Keep the chat pane pinned to the latest content unless the user scrolled up. */";
  const endMarker = "// applyChatStreamEvent folds one server-sent chat event";
  const start = src.indexOf(startMarker);
  const end = src.indexOf(endMarker);
  assert.notEqual(start, -1, "scroll section start not found");
  assert.notEqual(end, -1, "scroll section end not found");
  return src.slice(start, end);
}

function extractResearchSection(src) {
  const startMarker = "let chatResearchStepsOpen = null;";
  const endMarker = "function renderSingleChatMessageHTML(";
  const start = src.indexOf(startMarker);
  const end = src.indexOf(endMarker);
  assert.notEqual(start, -1, "research section start not found");
  assert.notEqual(end, -1, "research section end not found");
  return src.slice(start, end);
}

function kebabToCamel(s) {
  return s.replace(/-([a-z])/g, (_, c) => c.toUpperCase());
}

function decodeHtml(str) {
  return String(str)
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&amp;/g, "&");
}

function parseHTMLFragment(html, ownerDocument) {
  const root = new MockElement("fragment", ownerDocument);
  const stack = [root];
  const tokenRe = /<\/?([a-zA-Z0-9-]+)([^>]*)>|([^<]+)/g;
  let match;
  while ((match = tokenRe.exec(html)) !== null) {
    if (match[3] !== undefined) {
      const text = decodeHtml(match[3]);
      if (text) stack[stack.length - 1]._textChunks.push(text);
      continue;
    }
    const raw = match[0];
    const tag = match[1].toLowerCase();
    const attrStr = match[2] || "";
    const isClosing = raw.startsWith("</");
    const isSelfClosing = raw.endsWith("/>") || tag === "input" || tag === "br" || tag === "hr" || tag === "path";

    if (isClosing) {
      for (let i = stack.length - 1; i >= 1; i--) {
        if (stack[i].tagName === tag) {
          stack.length = i;
          break;
        }
      }
      continue;
    }

    const el = new MockElement(tag, ownerDocument);
    const attrRe = /([a-zA-Z0-9_:-]+)(?:\s*=\s*"([^"]*)")?/g;
    let a;
    while ((a = attrRe.exec(attrStr)) !== null) {
      const name = a[1];
      const val = a[2] !== undefined ? decodeHtml(a[2]) : "";
      el.setAttribute(name, val);
    }
    stack[stack.length - 1].appendChild(el);
    if (!isSelfClosing) stack.push(el);
  }
  return root.children;
}

class MockClassList {
  constructor(el) {
    this.el = el;
    this.set = new Set();
  }
  _syncFromString(str) {
    this.set = new Set(String(str || "").split(/\s+/).filter(Boolean));
  }
  contains(cls) {
    return this.set.has(cls);
  }
  add(...classes) {
    for (const c of classes) this.set.add(c);
  }
  remove(...classes) {
    for (const c of classes) this.set.delete(c);
  }
  toggle(cls, force) {
    const next = force !== undefined ? !!force : !this.set.has(cls);
    if (next) this.set.add(cls);
    else this.set.delete(cls);
    return next;
  }
}

class MockElement {
  constructor(tagName, ownerDocument) {
    this.tagName = String(tagName || "div").toLowerCase();
    this.ownerDocument = ownerDocument;
    this.id = "";
    this.children = [];
    this.parentNode = null;
    this.attributes = new Map();
    this.dataset = {};
    this.listeners = {};
    this._className = "";
    this.classList = new MockClassList(this);
    this._innerHTML = "";
    this._textChunks = [];
    this.hidden = false;
    this.open = false;
    this._scrollTop = 0;
    this.scrollHeight = 0;
    this.clientHeight = 0;
    this.replaceCount = 0;
    this.insertBeforeCount = 0;
  }
  get scrollTop() {
    return this._scrollTop;
  }
  set scrollTop(v) {
    const num = Number(v) || 0;
    if (this.scrollHeight > 0 || this.clientHeight > 0) {
      const maxTop = Math.max(0, this.scrollHeight - this.clientHeight);
      this._scrollTop = Math.max(0, Math.min(num, maxTop));
    } else {
      this._scrollTop = Math.max(0, num);
    }
  }
  get className() {
    return this._className;
  }
  set className(val) {
    this._className = String(val || "");
    this.classList._syncFromString(this._className);
  }
  get firstElementChild() {
    return this.children[0] || null;
  }
  get lastElementChild() {
    return this.children[this.children.length - 1] || null;
  }
  get innerHTML() {
    return this._innerHTML;
  }
  set innerHTML(val) {
    this._innerHTML = String(val ?? "");
    this.children = [];
    this._textChunks = [];
    if (this._innerHTML.trim()) {
      const parsed = parseHTMLFragment(this._innerHTML, this.ownerDocument);
      for (const ch of parsed) {
        this.appendChild(ch);
      }
    }
  }
  setAttribute(name, val) {
    const k = name.toLowerCase();
    this.attributes.set(k, String(val));
    if (k === "id") {
      this.id = String(val);
      this.ownerDocument?.byId?.set(this.id, this);
    } else if (k === "class") {
      this.className = String(val);
    } else if (k === "open") {
      this.open = true;
    } else if (k === "hidden") {
      this.hidden = true;
    } else if (k.startsWith("data-")) {
      this.dataset[kebabToCamel(k.slice(5))] = String(val);
    }
  }
  getAttribute(name) {
    return this.attributes.get(name.toLowerCase()) ?? null;
  }
  appendChild(child) {
    if (child.parentNode) child.remove();
    child.parentNode = this;
    this.children.push(child);
    return child;
  }
  insertBefore(newChild, refChild) {
    this.insertBeforeCount++;
    if (newChild.parentNode) newChild.remove();
    newChild.parentNode = this;
    if (!refChild) {
      this.children.push(newChild);
      return newChild;
    }
    const idx = this.children.indexOf(refChild);
    if (idx === -1) this.children.push(newChild);
    else this.children.splice(idx, 0, newChild);
    return newChild;
  }
  replaceChild(newChild, oldChild) {
    this.replaceCount++;
    const idx = this.children.indexOf(oldChild);
    if (idx === -1) {
      this.appendChild(newChild);
      return oldChild;
    }
    if (newChild.parentNode) newChild.remove();
    newChild.parentNode = this;
    oldChild.parentNode = null;
    this.children[idx] = newChild;
    return oldChild;
  }
  remove() {
    if (!this.parentNode) return;
    const idx = this.parentNode.children.indexOf(this);
    if (idx >= 0) this.parentNode.children.splice(idx, 1);
    this.parentNode = null;
  }
  matchesSelectorPart(part) {
    if (!part) return false;
    const tagMatch = part.match(/^[a-zA-Z0-9-]+/);
    const tag = tagMatch ? tagMatch[0].toLowerCase() : null;
    const idMatch = part.match(/#([a-zA-Z0-9_-]+)/);
    const id = idMatch ? idMatch[1] : null;
    const classes = [...part.matchAll(/\.([a-zA-Z0-9_-]+)/g)].map((m) => m[1]);
    if (tag && this.tagName !== tag) return false;
    if (id && this.id !== id) return false;
    for (const c of classes) {
      if (!this.classList.contains(c)) return false;
    }
    return true;
  }
  closest(selector) {
    let cur = this;
    while (cur) {
      if (cur.matchesSelectorPart && cur.matchesSelectorPart(selector)) return cur;
      cur = cur.parentNode;
    }
    return null;
  }
  querySelectorAll(selector) {
    const groups = selector.split(",").map((s) => s.trim()).filter(Boolean);
    const results = [];
    const seen = new Set();
    for (const g of groups) {
      if (g.startsWith(":scope >")) {
        const leaf = g.slice(":scope >".length).trim();
        for (const child of this.children) {
          if (child.matchesSelectorPart(leaf) && !seen.has(child)) {
            seen.add(child);
            results.push(child);
          }
        }
        continue;
      }
      const parts = g.split(/\s+/).filter(Boolean);
      const leaf = parts[parts.length - 1];
      const walk = (node) => {
        for (const child of node.children) {
          if (child.matchesSelectorPart(leaf)) {
            let ok = true;
            if (parts.length > 1) {
              let ancestor = child.parentNode;
              for (let p = parts.length - 2; p >= 0; p--) {
                while (ancestor && !ancestor.matchesSelectorPart(parts[p])) {
                  ancestor = ancestor.parentNode;
                }
                if (!ancestor) {
                  ok = false;
                  break;
                }
                ancestor = ancestor.parentNode;
              }
            }
            if (ok && !seen.has(child)) {
              seen.add(child);
              results.push(child);
            }
          }
          walk(child);
        }
      };
      walk(this);
    }
    return results;
  }
  querySelector(selector) {
    return this.querySelectorAll(selector)[0] || null;
  }
  addEventListener(ev, fn) {
    (this.listeners[ev] ||= []).push(fn);
  }
  dispatch(ev, eventObj = {}) {
    const e = { target: this, preventDefault() {}, stopPropagation() {}, ...eventObj };
    for (const fn of this.listeners[ev] || []) {
      fn(e);
    }
    return e;
  }
}

class MockDocument {
  constructor() {
    this.body = new MockElement("body", this);
    this.byId = new Map();
  }
  createElement(tag) {
    return new MockElement(tag, this);
  }
  getElementById(id) {
    return this.byId.get(id) || null;
  }
  register(el) {
    if (el.id) this.byId.set(el.id, el);
    return el;
  }
  querySelector(selector) {
    return this.body.querySelector(selector);
  }
  querySelectorAll(selector) {
    return this.body.querySelectorAll(selector);
  }
}

function buildHarness({ innerWidth = 1280 } = {}) {
  const doc = new MockDocument();
  const shell = doc.register(new MockElement("section", doc));
  shell.className = "chat-shell";

  const scrollShell = new MockElement("section", doc);
  scrollShell.id = "chat-scroll-shell";
  scrollShell.className = "chat-scroll-shell";
  scrollShell.clientHeight = 400;
  scrollShell.scrollHeight = 400;
  doc.register(scrollShell);

  const messagesHost = new MockElement("section", doc);
  messagesHost.id = "chat-messages";
  messagesHost.className = "chat-messages";
  doc.register(messagesHost);

  const jumpBtn = new MockElement("button", doc);
  jumpBtn.id = "chat-scroll-bottom-btn";
  jumpBtn.className = "chat-scroll-bottom-btn";
  jumpBtn.hidden = true;
  doc.register(jumpBtn);

  const dock = new MockElement("div", doc);
  dock.id = "chat-research-dock";
  dock.className = "chat-research-dock";
  dock.hidden = true;
  doc.register(dock);

  const transcriptWrap = new MockElement("div", doc);
  transcriptWrap.className = "chat-transcript-wrap";

  scrollShell.appendChild(messagesHost);
  transcriptWrap.appendChild(scrollShell);
  transcriptWrap.appendChild(jumpBtn);
  shell.appendChild(dock);
  shell.appendChild(transcriptWrap);
  doc.body.appendChild(shell);

  let now = 10000;
  class MockDate extends Date {
    static now() {
      return now;
    }
  }

  const sandbox = {
    window: { innerWidth },
    document: doc,
    Date: MockDate,
    Math,
    Number,
    String,
    Boolean,
    Array,
    Set,
    Map,
    Object,
    $: (id) => doc.getElementById(id),
    chatMessages: [],
    chatStreamLock: false,
    escapeHtml: (s) =>
      String(s ?? "")
        .replace(/&/g, "&amp;")
        .replace(/</g, "&lt;")
        .replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;")
        .replace(/'/g, "&#39;"),
    formatMetaElapsed: (ms) => `${Math.round(Number(ms) / 1000)}s`,
    t: (key, vars = {}) => {
      if (key === "chat.empty") return "Start a conversation";
      if (key === "chat.research.title") return `Deep Research · Goal #${vars.id ?? 1}`;
      if (key === "chat.research.phase.researching") return "Researching";
      if (key === "chat.research.phase.completed") return "Completed";
      if (key === "chat.research.steps") return `${vars.done}/${vars.total} steps`;
      if (key === "chat.research.round") return `Round ${vars.n}`;
      if (key === "chat.research.round_time") return `Round ${vars.n} (${vars.time})`;
      if (key === "chat.research.total_time") return `Total ${vars.time}`;
      if (key === "chat.research.sources") return `${vars.n} sources`;
      if (key === "chat.research.articles") return `${vars.n} articles`;
      if (key === "chat.research.experiments") return `${vars.n} experiments`;
      if (key === "chat.research.toggle_plan") return "Toggle research plan";
      if (key === "chat.research.audit_note") return `Audit note: ${vars.note}`;
      return key;
    },
    renderSingleChatMessageHTML: (m) => {
      const cls = m.role === "user" ? "chat-user" : `chat-assistant${m.streaming ? " chat-streaming" : ""}`;
      const thinkAttr = m.thinkOpen === false ? "" : "open";
      const thinkBlock = m.thinkContent
        ? `<details class="chat-think" ${thinkAttr}><summary>Thinking</summary><pre>${m.thinkContent}</pre></details>`
        : "";
      return `<article class="chat-msg ${cls}" data-id="${m.id}">${thinkBlock}<div class="chat-md">${m.content || ""}</div></article>`;
    },
    bindMessageDetails: () => {},
    renderChatMath: () => {},
    autoResizeEditTextarea: () => {},
    saveActiveChatSession: () => {},
  };

  vm.createContext(sandbox);
  const code = [
    extractResearchSection(svgSrc),
    extractFunction(svgSrc, "renderChatMessages"),
    extractScrollSection(svgSrc),
  ].join("\n\n");
  vm.runInContext(code, sandbox);

  return {
    sandbox,
    doc,
    shell,
    dock,
    scrollShell,
    messagesHost,
    jumpBtn,
    isScrolledUp: () => vm.runInContext("chatUserScrolledUp", sandbox),
    advanceTime: (ms) => {
      now += ms;
    },
  };
}

test("HTML & i18n wiring places dock outside scroll shell and defines required strings", () => {
  const dockPos = htmlSrc.indexOf('id="chat-research-dock"');
  const wrapPos = htmlSrc.indexOf('class="chat-transcript-wrap"');
  const scrollShellPos = htmlSrc.indexOf('id="chat-scroll-shell"');
  const btnPos = htmlSrc.indexOf('id="chat-scroll-bottom-btn"');
  assert.ok(dockPos > 0 && wrapPos > dockPos && scrollShellPos > wrapPos && btnPos > scrollShellPos);
  assert.ok(i18nSrc.includes('"chat.scroll_to_bottom": "Jump to latest"'));
  assert.ok(i18nSrc.includes('"chat.scroll_to_bottom": "Ir al final"'));
  assert.ok(i18nSrc.includes('"chat.research.toggle_plan":'));
});

test("auto-scroll stays pinned to bottom while streaming when user has not scrolled up", () => {
  const { sandbox, scrollShell, jumpBtn, isScrolledUp } = buildHarness();
  sandbox.bindChatScrollHandlers();

  sandbox.chatMessages.push({ id: "u1", role: "user", content: "Hi" });
  sandbox.chatMessages.push({ id: "a1", role: "assistant", content: "Chunk 1", streaming: true });
  sandbox.chatStreamLock = true;

  scrollShell.scrollHeight = 950;
  sandbox.scrollChatToBottom(false);

  assert.equal(scrollShell.scrollTop, 550);
  assert.equal(isScrolledUp(), false);
  assert.equal(jumpBtn.hidden, true);

  scrollShell.scrollHeight = 1120;
  sandbox.scrollChatToBottom(false);
  assert.equal(scrollShell.scrollTop, 720);
});

test("desktop wheel upward (even small deltaY=-1) detaches auto-scroll and shows Jump button", () => {
  const { sandbox, scrollShell, jumpBtn, isScrolledUp } = buildHarness();
  sandbox.bindChatScrollHandlers();
  sandbox.chatMessages.push({ id: "u1", role: "user", content: "Hi" });
  sandbox.chatMessages.push({ id: "a1", role: "assistant", content: "Stream", streaming: true });
  sandbox.chatStreamLock = true;

  scrollShell.scrollHeight = 1200;
  sandbox.scrollChatToBottom(true);
  assert.equal(scrollShell.scrollTop, 800);

  scrollShell.dispatch("wheel", { deltaY: -1 });
  scrollShell.scrollTop = 700;
  scrollShell.dispatch("scroll");

  assert.equal(isScrolledUp(), true);
  assert.equal(jumpBtn.hidden, false);
  assert.equal(jumpBtn.classList.contains("is-streaming"), true);

  scrollShell.scrollHeight = 1500;
  sandbox.scrollChatToBottom(false);
  assert.equal(scrollShell.scrollTop, 700);
});

test("desktop scrollbar drag / keyboard scroll detaches auto-scroll without wheel or touch", () => {
  const { sandbox, scrollShell, jumpBtn, isScrolledUp } = buildHarness();
  sandbox.bindChatScrollHandlers();
  sandbox.chatMessages.push({ id: "u1", role: "user", content: "Hi" });
  sandbox.chatMessages.push({ id: "a1", role: "assistant", content: "Stream", streaming: true });

  scrollShell.scrollHeight = 1000;
  sandbox.scrollChatToBottom(true);
  assert.equal(scrollShell.scrollTop, 600);

  // User drags scrollbar up directly or hits PageUp -> only scroll event fires.
  scrollShell.scrollTop = 420;
  scrollShell.dispatch("scroll");

  assert.equal(isScrolledUp(), true);
  assert.equal(jumpBtn.hidden, false);

  scrollShell.scrollHeight = 1400;
  sandbox.scrollChatToBottom(false);
  assert.equal(scrollShell.scrollTop, 420);
});

test("mobile touch drag + momentum refuses programmatic scroll and stays detached after touchend", () => {
  const { sandbox, scrollShell, jumpBtn, advanceTime, isScrolledUp } = buildHarness({ innerWidth: 390 });
  sandbox.bindChatScrollHandlers();
  sandbox.chatMessages.push({ id: "u1", role: "user", content: "Hi" });
  sandbox.chatMessages.push({ id: "a1", role: "assistant", content: "Stream", streaming: true });

  scrollShell.scrollHeight = 1200;
  sandbox.scrollChatToBottom(true);

  scrollShell.dispatch("touchstart", { touches: [{ clientY: 300 }] });
  // Finger drags downward -> user wants to scroll UP.
  scrollShell.dispatch("touchmove", { touches: [{ clientY: 330 }] });
  scrollShell.scrollTop = 760;
  scrollShell.dispatch("scroll");

  // Streaming chunk arrives mid-touch: must NOT yank scrollTop down.
  scrollShell.scrollHeight = 1350;
  sandbox.scrollChatToBottom(false);
  assert.equal(scrollShell.scrollTop, 760);

  scrollShell.dispatch("touchend", { touches: [] });
  advanceTime(40);
  // Momentum continues scrolling higher up.
  scrollShell.scrollTop = 520;
  scrollShell.dispatch("scroll");

  assert.equal(isScrolledUp(), true);
  assert.equal(jumpBtn.hidden, false);

  scrollShell.scrollHeight = 1600;
  sandbox.scrollChatToBottom(false);
  assert.equal(scrollShell.scrollTop, 520);
});

test("collapsing content at bottom does not falsely detach auto-scroll", () => {
  const { sandbox, scrollShell, jumpBtn, isScrolledUp } = buildHarness();
  sandbox.bindChatScrollHandlers();
  sandbox.chatMessages.push({ id: "u1", role: "user", content: "Hi" });

  scrollShell.scrollHeight = 1000;
  sandbox.scrollChatToBottom(true);
  assert.equal(scrollShell.scrollTop, 600);

  // Think block collapses at the bottom: scrollHeight shrinks and browser clamps scrollTop to 400 (distFromBottom = 0).
  scrollShell.scrollHeight = 800;
  scrollShell.scrollTop = 400;
  scrollShell.dispatch("scroll");

  assert.equal(isScrolledUp(), false);
  assert.equal(jumpBtn.hidden, true);

  scrollShell.scrollHeight = 1100;
  sandbox.scrollChatToBottom(false);
  assert.equal(scrollShell.scrollTop, 700);
});

test("scrolling back near bottom or clicking Jump button re-attaches auto-scroll", () => {
  const { sandbox, scrollShell, jumpBtn, advanceTime, isScrolledUp } = buildHarness();
  sandbox.bindChatScrollHandlers();
  sandbox.chatMessages.push({ id: "u1", role: "user", content: "Hi" });

  scrollShell.scrollHeight = 1200;
  sandbox.scrollChatToBottom(true);

  scrollShell.scrollTop = 400;
  scrollShell.dispatch("scroll");
  assert.equal(isScrolledUp(), true);
  assert.equal(jumpBtn.hidden, false);

  // Clicking Jump button snaps to bottom and hides button.
  jumpBtn.dispatch("click");
  assert.equal(scrollShell.scrollTop, 800);
  assert.equal(isScrolledUp(), false);
  assert.equal(jumpBtn.hidden, true);

  // Scroll up again, then scroll back within <=24px of bottom after grace period.
  scrollShell.scrollTop = 300;
  scrollShell.dispatch("scroll");
  assert.equal(isScrolledUp(), true);
  advanceTime(300);
  scrollShell.scrollTop = 785;
  scrollShell.dispatch("scroll");
  assert.equal(isScrolledUp(), false);
  assert.equal(jumpBtn.hidden, true);
});

test("renderChatMessages preserves scrollTop, avoids replacing unchanged articles, and scrollActiveBlocks respects closed think details", () => {
  const { sandbox, scrollShell, messagesHost } = buildHarness();
  sandbox.bindChatScrollHandlers();
  sandbox.chatMessages.push(
    { id: "u1", role: "user", content: "Question" },
    {
      id: "a1",
      role: "assistant",
      content: "Partial answer",
      thinkContent: "Reasoning...",
      thinkOpen: false,
      streaming: true,
      researchProgress: { goal_id: 1, phase: "researching", round: 1, steps_done: 1, steps_total: 4 },
    }
  );

  sandbox.renderChatMessages();
  scrollShell.scrollHeight = 1000;
  sandbox.scrollChatToBottom(true);

  // User scrolls up to top half.
  scrollShell.scrollTop = 210;
  scrollShell.dispatch("scroll");

  const firstArticle = messagesHost.querySelectorAll(":scope > article.chat-msg")[1];
  const replacesBefore = messagesHost.replaceCount;
  const thinkEl = firstArticle.querySelector("details.chat-think");
  assert.equal(thinkEl.open, false);

  // Only researchProgress changes -> message HTML is identical, article must not be replaced, scrollTop stays 210.
  sandbox.chatMessages[1].researchProgress = { goal_id: 1, phase: "researching", round: 2, steps_done: 2, steps_total: 4 };
  sandbox.renderChatMessages();
  assert.equal(messagesHost.replaceCount, replacesBefore);
  assert.equal(scrollShell.scrollTop, 210);

  // New streamed content changes article HTML -> scrollTop stays preserved and closed <details> stays closed.
  sandbox.chatMessages[1].content = "More answer text";
  sandbox.renderChatMessages();
  sandbox.scrollActiveBlocks();
  assert.equal(scrollShell.scrollTop, 210);
  const updatedArticle = messagesHost.querySelectorAll(":scope > article.chat-msg")[1];
  assert.equal(updatedArticle.querySelector("details.chat-think").open, false);
});

test("research dock lives outside #chat-messages, defaults compact on mobile, preserves manual toggle and live timer attrs", () => {
  const sampleRP = {
    goal_id: 2,
    phase: "researching",
    depth: "exhaustive",
    round: 3,
    round_elapsed_ms: 12000,
    elapsed_ms: 45000,
    steps_done: 2,
    steps_total: 5,
    sources_count: 14,
    activity: "Reading primary documentation",
    steps: [
      { id: "s1", title: "Gather papers", status: "done", elapsed_ms: 10000 },
      { id: "s2", title: "Analyze benchmarks", status: "in_progress" },
    ],
    _receivedAt: 10000,
  };

  // Mobile (390px): collapsed by default while running.
  const mobile = buildHarness({ innerWidth: 390 });
  mobile.sandbox.chatMessages.push({ id: "a1", role: "assistant", content: "Working", streaming: true, researchProgress: sampleRP });
  mobile.sandbox.renderChatMessages();

  assert.equal(mobile.messagesHost.querySelector(":scope > #chat-research-dock"), null);
  assert.equal(mobile.dock.hidden, false);
  assert.ok(mobile.dock.querySelector(".chat-research-card.is-collapsed"));
  assert.equal(mobile.dock.querySelector(".chat-research-body"), null);
  assert.ok(mobile.dock.querySelector("[data-research-total-base]"));
  assert.ok(mobile.dock.querySelector("[data-research-round-base]"));

  // Manual toggle opens body on mobile and persists across updates.
  const summaryBtn = mobile.dock.querySelector(".chat-research-summary-btn");
  mobile.dock.dispatch("click", { target: summaryBtn });
  assert.ok(mobile.dock.querySelector(".chat-research-card.is-open"));
  assert.ok(mobile.dock.querySelector(".chat-research-body"));
  mobile.sandbox.chatMessages[0].researchProgress = { ...sampleRP, round: 4, steps_done: 3 };
  mobile.sandbox.renderChatMessages();
  assert.ok(mobile.dock.querySelector(".chat-research-card.is-open"));

  // Desktop (1280px): open by default while running, collapsed when completed, hidden when chat empty.
  const desktop = buildHarness({ innerWidth: 1280 });
  desktop.sandbox.chatMessages.push({ id: "a1", role: "assistant", content: "Working", streaming: true, researchProgress: sampleRP });
  desktop.sandbox.renderChatMessages();
  assert.ok(desktop.dock.querySelector(".chat-research-card.is-open"));

  desktop.sandbox.chatMessages[0].researchProgress = { ...sampleRP, phase: "completed", steps_done: 5 };
  desktop.sandbox.renderChatMessages();
  assert.ok(desktop.dock.querySelector(".chat-research-card.is-collapsed"));

  desktop.sandbox.chatMessages.length = 0;
  desktop.sandbox.renderChatMessages();
  assert.equal(desktop.dock.hidden, true);
});

test("renderSingleChatMessageHTML always renders actual error banner separately from partial content", () => {
  const errSandbox = {
    Math,
    String,
    Boolean,
    Array,
    Number,
    chatEditingMessageId: "",
    chatEditingDraft: "",
    chatEditingAttachments: [],
    chatStreamLock: false,
    chatMessages: [],
    speakingMsgId: "",
    escapeHtml: (s) =>
      String(s ?? "")
        .replace(/&/g, "&amp;")
        .replace(/</g, "&lt;")
        .replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;")
        .replace(/'/g, "&#39;"),
    t: (key, vars = {}) => {
      if (key === "chat.error_reply") return `Error: ${vars.msg ?? ""}`;
      return key;
    },
    formatMetaElapsedSecondsTitle: () => "",
    thinkLabel: () => "Thinking",
    modelCaps: () => new Set(),
    isImageGenerationOnlyCaps: () => false,
    modelByName: () => null,
    fmtCtx: (n) => String(n),
    splitThink: (s) => ({ think: "", inThink: false, answer: String(s || "") }),
    renderMarkdownSafe: (s) => `<p>${String(s ?? "").replace(/</g, "&lt;").replace(/>/g, "&gt;")}</p>`,
    renderAssistantToolLog: () => "",
    renderAssistantTimeline: () => `<div class="chat-timeline"><div class="chat-md"><p>Timeline item</p></div></div>`,
    renderMessageSpeechHTML: () => "",
    renderEditAttachmentsHTML: () => "",
    attachmentImageSrc: () => "",
    attachmentAudioSrc: () => "",
    attachmentTextPreview: () => "",
    assistantMetricHTML: () => "",
  };
  vm.createContext(errSandbox);
  vm.runInContext(extractFunction(svgSrc, "renderSingleChatMessageHTML"), errSandbox);

  // Simple mode with partial leaked model text + explicit error string:
  const simpleErrHtml = errSandbox.renderSingleChatMessageHTML({
    id: "m1",
    role: "assistant",
    content: "<parameter=example_parameter_1>\nvalue_1\n</parameter>",
    isError: true,
    error: "deep research stopped: model stopped calling tools",
    streaming: false,
  }, 0, -1);
  assert.ok(simpleErrHtml.includes('<div class="chat-msg-error">'));
  assert.ok(simpleErrHtml.includes("Error: deep research stopped: model stopped calling tools"));
  const errBoxStart = simpleErrHtml.indexOf('<div class="chat-msg-error">');
  const errBoxText = simpleErrHtml.slice(errBoxStart);
  assert.ok(!errBoxText.includes("example_parameter_1"));

  // Timeline mode with error:
  const tlErrHtml = errSandbox.renderSingleChatMessageHTML({
    id: "m2",
    role: "assistant",
    timeline: [{ type: "md", content: "Working notes" }],
    content: "",
    isError: true,
    error: "model stream stalled",
    streaming: false,
  }, 0, -1);
  assert.ok(tlErrHtml.includes('<div class="chat-msg-error">'));
  assert.ok(tlErrHtml.includes("Error: model stream stalled"));
});
