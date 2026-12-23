import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import vm from "node:vm";

const portalGoPath = join(dirname(fileURLToPath(import.meta.url)), "..", "internal", "server", "chat_deep_research_portal.go");
const portalGoSrc = readFileSync(portalGoPath, "utf8");

function extractPortalTemplate(src) {
  const marker = "const researchPortalTemplate = `";
  const start = src.indexOf(marker);
  assert.notEqual(start, -1, "researchPortalTemplate start not found");
  const bodyStart = start + marker.length;
  const end = src.lastIndexOf("`");
  assert.ok(end > bodyStart, "researchPortalTemplate closing backtick not found");
  return src.slice(bodyStart, end);
}

function extractPortalScript(tpl) {
  const marker = '<script id="research-state" type="application/json">__RESEARCH_STATE_JSON__</script>';
  const idx = tpl.indexOf(marker);
  assert.notEqual(idx, -1, "research-state tag not found");
  const scriptOpen = tpl.indexOf("<script>", idx);
  assert.notEqual(scriptOpen, -1, "inline <script> not found");
  const scriptClose = tpl.lastIndexOf("</script>");
  assert.ok(scriptClose > scriptOpen, "closing </script> not found");
  return tpl.slice(scriptOpen + "<script>".length, scriptClose);
}

function parseAttrs(str) {
  const attrs = new Map();
  const re = /([a-zA-Z0-9_:-]+)(?:\s*=\s*"([^"]*)")?/g;
  let m;
  while ((m = re.exec(str)) !== null) {
    attrs.set(m[1].toLowerCase(), m[2] ?? "");
  }
  return attrs;
}

class MockClassList {
  constructor() {
    this.set = new Set();
  }
  _sync(str) {
    this.set = new Set(String(str || "").split(/\s+/).filter(Boolean));
  }
  contains(c) { return this.set.has(c); }
  add(...cs) { for (const c of cs) this.set.add(c); }
  remove(...cs) { for (const c of cs) this.set.delete(c); }
  toggle(c, force) {
    const on = force !== undefined ? !!force : !this.set.has(c);
    if (on) this.set.add(c); else this.set.delete(c);
    return on;
  }
}

class MockNode {
  constructor(tag, doc) {
    this.tagName = String(tag || "div").toLowerCase();
    this.ownerDocument = doc;
    this.id = "";
    this.children = [];
    this.parentNode = null;
    this.attributes = new Map();
    this.classList = new MockClassList();
    this._className = "";
    this._html = "";
    this.textContent = "";
    this.value = "";
    this.hidden = false;
    this.style = {};
    this.listeners = {};
    this.scrollHeight = 1000;
    this.clientHeight = 500;
  }
  get className() { return this._className; }
  set className(v) {
    this._className = String(v || "");
    this.classList._sync(this._className);
  }
  get innerHTML() { return this._html; }
  set innerHTML(v) {
    this._html = String(v ?? "");
    this.children = [];
    if (this._html) this._parseFragment(this._html);
  }
  _parseFragment(html) {
    const stack = [this];
    const re = /<\/?([a-zA-Z0-9-]+)([^>]*)>|([^<]+)/g;
    let m;
    while ((m = re.exec(html)) !== null) {
      if (m[3] !== undefined) {
        stack[stack.length - 1].textContent += m[3];
        continue;
      }
      const raw = m[0];
      const tag = m[1].toLowerCase();
      const attrStr = m[2] || "";
      const isClose = raw.startsWith("</");
      const isSelf = raw.endsWith("/>") || tag === "input" || tag === "br" || tag === "hr" || tag === "img" || tag === "line" || tag === "path" || tag === "circle" || tag === "polygon";
      if (isClose) {
        for (let i = stack.length - 1; i >= 1; i--) {
          if (stack[i].tagName === tag) { stack.length = i; break; }
        }
        continue;
      }
      const el = new MockNode(tag, this.ownerDocument);
      for (const [k, val] of parseAttrs(attrStr)) {
        el.setAttribute(k, val);
      }
      el.parentNode = stack[stack.length - 1];
      stack[stack.length - 1].children.push(el);
      if (!isSelf) stack.push(el);
    }
  }
  setAttribute(k, v) {
    const kl = k.toLowerCase();
    this.attributes.set(kl, String(v));
    if (kl === "id") {
      this.id = String(v);
      this.ownerDocument.byId.set(this.id, this);
    } else if (kl === "class") {
      this.className = String(v);
    }
  }
  getAttribute(k) {
    return this.attributes.get(k.toLowerCase()) ?? null;
  }
  matches(sel) {
    const s = sel.trim();
    const attrMatch = s.match(/^\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
    if (attrMatch) {
      if (!this.attributes.has(attrMatch[1])) return false;
      if (attrMatch[2] !== undefined) return this.attributes.get(attrMatch[1]) === attrMatch[2];
      return true;
    }
    const idM = s.match(/#([a-zA-Z0-9_-]+)/);
    if (idM && this.id !== idM[1]) return false;
    const classes = [...s.matchAll(/\.([a-zA-Z0-9_-]+)/g)].map((x) => x[1]);
    for (const c of classes) {
      if (!this.classList.contains(c)) return false;
    }
    const tagM = s.match(/^([a-zA-Z0-9-]+)/);
    if (tagM && this.tagName !== tagM[1].toLowerCase()) return false;
    return true;
  }
  closest(sel) {
    let cur = this;
    while (cur) {
      if (cur.matches && cur.matches(sel)) return cur;
      cur = cur.parentNode;
    }
    return null;
  }
  querySelectorAll(selector) {
    const out = [];
    const parts = selector.split(",").map((x) => x.trim()).filter(Boolean);
    const walk = (n) => {
      for (const c of n.children) {
        if (parts.some((p) => c.matches(p))) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
  querySelector(selector) {
    return this.querySelectorAll(selector)[0] || null;
  }
  addEventListener(ev, fn) {
    (this.listeners[ev] ||= []).push(fn);
  }
  dispatch(ev, evObj = {}) {
    const e = { target: this, preventDefault() {}, stopPropagation() {}, ...evObj };
    for (const fn of this.listeners[ev] || []) fn(e);
  }
}

class MockDoc {
  constructor(stateObj) {
    this.byId = new Map();
    this.documentElement = new MockNode("html", this);
    this.body = new MockNode("body", this);
    this.listeners = {};
    const ids = [
      "read-progress", "sidebar-backdrop", "app-shell", "sidebar",
      "portal-title", "portal-sub", "portal-stats", "search-input",
      "search-count", "nav-container", "theme-btn", "print-btn",
      "print-all-btn", "sidebar-close-btn", "desktop-crumb",
      "sidebar-toggle-btn", "desktop-theme-btn", "menu-btn",
      "mobile-title", "mobile-theme-btn", "main", "print-all-container",
      "cite-popover",
    ];
    for (const id of ids) {
      const el = new MockNode("div", this);
      el.setAttribute("id", id);
      this.body.children.push(el);
    }
    const stateNode = new MockNode("script", this);
    stateNode.setAttribute("id", "research-state");
    stateNode.textContent = JSON.stringify(stateObj);
  }
  getElementById(id) { return this.byId.get(id) || null; }
  querySelectorAll(sel) { return this.body.querySelectorAll(sel); }
  addEventListener(ev, fn) { (this.listeners[ev] ||= []).push(fn); }
}

function runPortal(stateObj, opts = {}) {
  const tpl = extractPortalTemplate(portalGoSrc);
  const jsCode = extractPortalScript(tpl);
  // Assert portal JS compiles cleanly without syntax errors (including no literal backtick bugs).
  const script = new vm.Script(jsCode, { filename: "research-portal.js" });

  const doc = new MockDoc(stateObj);
  const winListeners = {};
  let printed = 0;
  const storage = opts.storage || new Map();
  const postedMessages = [];
  const scrollCalls = [];
  const sandbox = {
    document: doc,
    window: {
      innerHeight: 800,
      innerWidth: 1280,
      scrollY: 0,
      location: opts.location || { pathname: "/", origin: "http://127.0.0.1:7860" },
      parent: opts.hasParent ? { postMessage(msg, origin) { postedMessages.push({ msg, origin }); } } : null,
      scrollTo(...args) { scrollCalls.push(args); },
      print() { printed++; },
      addEventListener(ev, fn) { (winListeners[ev] ||= []).push(fn); },
      removeEventListener() {},
    },
    fetch: opts.fetch || (async () => ({ ok: true, status: 200, async json() { return {}; } })),
    navigator: {},
    localStorage: {
      getItem: (k) => storage.get(k) ?? null,
      setItem: (k, v) => storage.set(k, String(v)),
    },
    URL,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Array,
    JSON,
    Math,
    RegExp,
    setTimeout,
  };
  vm.createContext(sandbox);
  script.runInContext(sandbox);
  return {
    doc,
    main: doc.getElementById("main"),
    nav: doc.getElementById("nav-container"),
    printAll: doc.getElementById("print-all-container"),
    getPrinted: () => printed,
    postedMessages,
    scrollCalls,
    storage,
  };
}

const sampleState = {
  portal_title: "Flux vs Krea2 Technical Study",
  portal_subtitle: "Prompt engineering, architectures & edge cases",
  goals: [{
    id: 1,
    depth: "exhaustive",
    prompt: "Compare Flux and Krea2 prompting",
    status: "completed",
    summary: "Flux relies on natural prose over token weighting [1], while Krea2 uses LLM expansion presets [2].",
    elapsed_ms: 95000,
    steps: [
      { id: "s1", title: "Inspect Flux", kind: "research", status: "done", elapsed_ms: 30000 },
      { id: "s2", title: "Publish matrix", kind: "write", status: "done", elapsed_ms: 40000 },
    ],
  }],
  articles: [
    {
      slug: "foundations",
      goal_id: 1,
      order: 1,
      category: "Foundations",
      title: "Architecture & Token Processing",
      summary: "Dual text encoders split structure and style cleanly [1].",
      markdown: [
        "## Text Encoders",
        "",
        "Flux separates CLIP-L and T5-XXL [1], ignoring bogus cite [99].",
        "",
        "> [!WARNING]",
        "> Avoid `(weight:1.4)` syntax in Flux prompts.",
        "",
        "> [!TIP]",
        "> Put the primary subject first [1, 2].",
        "",
        "| Model | Encoder | Notes |",
        "| --- | --- | --- |",
        "| Flux | T5+CLIP | No weights |",
        "| Krea2 | LLM | Presets |",
        "",
        "- Top item",
        "  - Nested detail ~~deprecated~~",
        "- [x] Validated spec",
        "- [ ] Optional test",
        "",
        "Safe [guide](https://example.org/ok) and unsafe [xss](javascript:alert(1)).",
      ].join("\n"),
      citations: [1, 2],
    },
    {
      slug: "caveats",
      goal_id: 1,
      order: 2,
      category: "Pitfalls",
      title: "Failure Modes & Recovery",
      summary: "Prompt bloat degrades spatial coherence [2].",
      markdown: "## Common Mistakes\n\nKeep clauses concrete [2].",
      citations: [2],
    },
  ],
  sources: [
    { id: 1, url: "https://example.org/flux", title: "Flux Docs", domain: "example.org", fetched: true, snippet: "Primary docs" },
    { id: 2, url: "https://example.org/krea2", title: "Krea2 Guide", domain: "example.org", fetched: false, snippet: "Preset reference" },
  ],
};

test("multi-article portal opens Executive Overview, renders KPI & chapter cards, and navigates cleanly", () => {
  const { doc, main, nav } = runPortal(sampleState);

  assert.ok(main.innerHTML.includes("Executive Synthesis"));
  assert.ok(main.innerHTML.includes("Report Chapters"));
  assert.ok(main.innerHTML.includes("CHAPTER 01"));
  assert.ok(main.innerHTML.includes("CHAPTER 02"));
  // Sources KPI: total consulted up front, downloaded-in-full as the subtext
  // (sampleState registers 2 sources, only 1 of them fetched in full).
  assert.ok(main.innerHTML.includes("Sources Consulted"));
  assert.ok(main.innerHTML.includes("1 downloaded in full"));
  // Plan progress is gone; the 4th KPI is content-based and the completed
  // report closes with a coverage strip (no token stat without token data).
  assert.ok(!main.innerHTML.includes("Plan Progress"));
  assert.ok(main.innerHTML.includes("Source Domains"));
  assert.ok(main.innerHTML.includes("Report Coverage"));
  assert.ok(main.innerHTML.includes("Pages downloaded in full"));
  assert.ok(main.innerHTML.includes("section-kicker"));
  assert.ok(main.innerHTML.includes("chapter-card--t1"));
  assert.ok(main.innerHTML.includes("chapter-card--t2"));
  assert.ok(main.innerHTML.includes("chapter-cat"));
  assert.ok(main.innerHTML.includes("closing-card"));
  assert.ok(main.innerHTML.includes("Key Takeaway"));
  assert.ok(!main.innerHTML.includes("Tokens invested"));

  // Navigate to Chapter 1 from sidebar
  const ch1Btn = nav.querySelector('[data-nav-article="foundations"]');
  assert.ok(ch1Btn);
  ch1Btn.dispatch("click");

  assert.ok(main.innerHTML.includes("Chapter 01 of 02"));
  assert.ok(main.innerHTML.includes('<div class="table-wrap"><table>'));
  assert.ok(main.innerHTML.includes('class="callout callout--warning"'));
  assert.ok(main.innerHTML.includes('class="callout callout--tip"'));
  assert.ok(main.innerHTML.includes("<del>deprecated</del>"));
  assert.ok(main.innerHTML.includes('class="task-list"'));
  assert.ok(main.innerHTML.includes('class="task-box checked"'));
  // Valid citations [1], [2] become cite-pills; bogus [99] remains plain text.
  assert.ok(main.innerHTML.includes('data-cite="1"'));
  assert.ok(main.innerHTML.includes('data-cite="2"'));
  assert.ok(!main.innerHTML.includes('data-cite="99"'));
  assert.ok(main.innerHTML.includes("[99]"));
  // Unsafe javascript: link neutralized
  assert.ok(!main.innerHTML.includes("javascript:alert"));
  assert.ok(main.innerHTML.includes('href="https://example.org/ok"'));

  // Navigate to All References and filter by Verified Fetched
  const srcNav = nav.querySelector('[data-nav-view="sources"]');
  srcNav.dispatch("click");
  assert.ok(main.innerHTML.includes("Flux Docs"));
  assert.ok(main.innerHTML.includes("Krea2 Guide"));
  assert.ok(main.innerHTML.includes("Ch. 01"));

  const fetchedTab = main.querySelector('[data-src-filter="fetched"]');
  fetchedTab.dispatch("click");
  assert.ok(main.innerHTML.includes("Flux Docs"));
  assert.ok(!main.innerHTML.includes("Krea2 Guide"));

  // Test Full PDF print preparation
  doc.getElementById("print-all-btn").dispatch("click");
  const printHost = doc.getElementById("print-all-container");
  assert.ok(printHost.innerHTML.includes("Architecture &amp; Token Processing"));
  assert.ok(printHost.innerHTML.includes("Failure Modes &amp; Recovery"));
  // Academic print: cover + abstract + contents, per-chapter references,
  // and no research-process chrome (plan/methodology) in the output.
  assert.ok(printHost.innerHTML.includes("Contents"));
  assert.ok(printHost.innerHTML.includes("Abstract"));
  assert.ok(printHost.innerHTML.includes("Chapter References (2)"));
  assert.ok(!printHost.innerHTML.includes("Plan Progress"));
  assert.ok(!printHost.innerHTML.includes("Methodology"));
});

test("single-article portal lands directly on that chapter and search filters sidebar", () => {
  const oneArticle = {
    ...sampleState,
    articles: [sampleState.articles[0]],
  };
  const { doc, main, nav } = runPortal(oneArticle);
  assert.ok(main.innerHTML.includes("Architecture &amp; Token Processing"));

  const search = doc.getElementById("search-input");
  search.value = "nonexistent-term";
  search.dispatch("input", { target: search });
  assert.equal(nav.querySelector('[data-nav-article="foundations"]'), null);
  assert.equal(doc.getElementById("search-count").textContent, "0/1");
});

test("research plan view renders evolved Brief structure and original prompt history cleanly", () => {
  const evolvedState = {
    ...sampleState,
    goals: [
      {
        id: 1,
        depth: "deep",
        status: "active",
        prompt: "Original flux prompt",
        brief: {
          version: 2,
          objective: "Focus strictly on Krea2 modular presets and Spanish annotated examples.",
          focus_areas: ["Krea2 architecture", "Spanish prompt cookbook"],
          constraints: ["Write everything in Spanish"],
          out_of_scope: ["Flux Dev weight syntax"],
        },
        directives: [
          { id: "d1", source: "live", text: "Drop Flux Dev and switch to Spanish" },
        ],
        steps: [
          { id: "s1", title: "Analyze Krea2", kind: "research", status: "done" },
        ],
      },
    ],
  };

  const { main, nav } = runPortal(evolvedState);
  const planNav = nav.querySelector('[data-nav-view="plan"]');
  assert.ok(planNav);
  planNav.dispatch("click");

  assert.ok(main.innerHTML.includes("Refined v2"));
  assert.ok(main.innerHTML.includes("Focus strictly on Krea2 modular presets and Spanish annotated examples."));
  assert.ok(main.innerHTML.includes("Focus Areas"));
  assert.ok(main.innerHTML.includes("Krea2 architecture"));
  assert.ok(main.innerHTML.includes("Out of Scope / Superseded"));
  assert.ok(main.innerHTML.includes("Flux Dev weight syntax"));
  assert.ok(main.innerHTML.includes("Original prompt &amp; refinements (1)"));
  assert.ok(main.innerHTML.includes("Drop Flux Dev and switch to Spanish"));
});

test("verified concepts glossary view filters cards, includes PDF appendix, and exports to RAG", async () => {
  const fetchCalls = [];
  const stateWithConcepts = {
    ...sampleState,
    concepts: [
      {
        id: "flux-2",
        term: "Flux.2",
        aliases: ["FLUX.2 [dev]", "Flux 2"],
        category: "Architecture",
        definition: "Flow-matching generator documented in primary spec [1].",
        facts: ["Natural prose descriptions outperform weights [1]."],
        distinctions: ["Do NOT confuse with Stable Diffusion weight syntax."],
        corrected_prior: "Parentheses weighting is ignored.",
        source_ids: [1],
        verified_by: "web_fetch",
      },
      {
        id: "krea2-preset",
        term: "Krea2 Preset",
        aliases: ["Modular Preset"],
        category: "Presets",
        definition: "Curated aesthetic expansion layer [2].",
        source_ids: [2],
        verified_by: "web_fetch",
      },
    ],
  };

  const { doc, main, nav, postedMessages } = runPortal(stateWithConcepts, {
    hasParent: true,
    location: { pathname: "/api/artifacts/chat-model/2026-12-11_00-00-00/", origin: "http://127.0.0.1:7860" },
    fetch: async (url, init) => {
      fetchCalls.push({ url, init });
      return {
        ok: true,
        status: 201,
        async json() {
          return { filename: "flux-concepts-abc123.db", name: "Flux vs Krea2 Technical Study — Verified Concepts", entries: 2 };
        },
      };
    },
  });

  // Overview hero and sidebar expose Verified Concepts
  const statsHtml = doc.getElementById("portal-stats").innerHTML;
  assert.ok(statsHtml.includes("2 concepts"));
  const conceptsNav = nav.querySelector('[data-nav-view="concepts"]');
  assert.ok(conceptsNav);
  conceptsNav.dispatch("click");

  assert.ok(main.innerHTML.includes("Verified Concept Glossary (2)"));
  assert.ok(main.innerHTML.includes("Flux.2"));
  assert.ok(main.innerHTML.includes("FLUX.2 [dev]"));
  assert.ok(main.innerHTML.includes("Distinctions &amp; Boundaries"));
  assert.ok(main.innerHTML.includes("Corrected Preconception"));
  assert.ok(main.innerHTML.includes('data-cite="1"'));
  assert.ok(main.innerHTML.includes('id="export-rag-btn"'));

  // Export button sends artifact_ts and notifies parent window
  const exportBtn = doc.getElementById("export-rag-btn");
  exportBtn.dispatch("click");
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].url, "/api/artifacts/export-rag");
  assert.deepEqual(JSON.parse(fetchCalls[0].init.body), { artifact_ts: "chat-model/2026-12-11_00-00-00" });
  assert.ok(doc.getElementById("export-rag-status").textContent.includes("Exported 2 concepts to RAG"));
  assert.equal(postedMessages.length, 1);
  assert.equal(postedMessages[0].msg.type, "research-rag-exported");

  // Search input filters concepts view cleanly
  const search = doc.getElementById("search-input");
  search.value = "krea2";
  search.dispatch("input", { target: search });
  assert.ok(main.innerHTML.includes("Krea2 Preset"));
  assert.ok(!main.innerHTML.includes("Flow-matching generator"));

  // Full PDF print output includes Verified Concept Glossary
  doc.getElementById("print-all-btn").dispatch("click");
  const printHost = doc.getElementById("print-all-container");
  assert.ok(printHost.innerHTML.includes("Verified Concept Glossary (2)"));
  assert.ok(printHost.innerHTML.includes("Flux.2"));
});

test("completed report coverage shows token investment only when token data exists", () => {
  const withTokens = {
    ...sampleState,
    goals: [{ ...sampleState.goals[0], prompt_tokens: 12000, completion_tokens: 3000 }],
  };
  const { main } = runPortal(withTokens);
  assert.ok(main.innerHTML.includes("Tokens invested"));
  assert.ok(main.innerHTML.includes("15,000"));
});

test("reading position persists across reloads and restores view and scroll", () => {
  const location = { pathname: "/api/artifacts/chat-model/2026-12-11_00-00-00/", origin: "http://127.0.0.1:7860" };
  const shared = new Map();
  const first = runPortal(sampleState, { location, storage: shared });
  const ch1 = first.nav.querySelector('[data-nav-article="foundations"]');
  assert.ok(ch1);
  ch1.dispatch("click");
  const saved = JSON.parse(shared.get("deep_research_view:" + location.pathname));
  assert.equal(saved.type, "article");
  assert.equal(saved.slug, "foundations");

  // A reload (e.g. after the researcher publishes a chapter) lands back on
  // the chapter the user was reading instead of the overview index.
  const second = runPortal(sampleState, { location, storage: shared });
  assert.ok(second.main.innerHTML.includes("Chapter 01 of 02"));

  // Scroll position is restored on load.
  const scrolled = new Map();
  scrolled.set("deep_research_view:/", JSON.stringify({ type: "article", slug: "foundations", scrollY: 420 }));
  const third = runPortal(sampleState, { storage: scrolled });
  assert.ok(third.main.innerHTML.includes("Chapter 01 of 02"));
  assert.ok(third.scrollCalls.some((args) => args[0] && args[0].top === 420));
});

test("concepts glossary has local search, A-Z groups and alphabetical order", () => {
  const state = {
    ...sampleState,
    concepts: [
      { id: "zeta", term: "Zeta Engine", aliases: ["ZE"], category: "Inference", definition: "Final letter concept [1].", source_ids: [1], verified_by: "web_fetch" },
      { id: "alpha", term: "alpha waves", category: "Signals", definition: "First letter concept [1].", source_ids: [1], verified_by: "web_fetch" },
      { id: "flux-2", term: "Flux.2", aliases: ["FLUX.2 [dev]"], category: "Architecture", definition: "Flow-matching generator [1].", source_ids: [1], verified_by: "web_fetch" },
    ],
  };
  const { main, nav } = runPortal(state);
  nav.querySelector('[data-nav-view="concepts"]').dispatch("click");

  // Dedicated local search plus live count, A-Z group headings, sorted order.
  assert.ok(main.innerHTML.includes("data-concepts-search"));
  assert.ok(main.innerHTML.includes("Showing 3 of 3 concepts"));
  assert.ok(main.innerHTML.includes('data-concept-group="A"'));
  assert.ok(main.innerHTML.includes('data-concept-group="F"'));
  assert.ok(main.innerHTML.includes('data-concept-group="Z"'));
  const iAlpha = main.innerHTML.indexOf("alpha waves");
  const iFlux = main.innerHTML.indexOf("Flux.2");
  const iZeta = main.innerHTML.indexOf("Zeta Engine");
  assert.ok(iAlpha > -1 && iAlpha < iFlux && iFlux < iZeta, "concepts render in alphabetical order");

  // Typing in the local search filters the results zone in place.
  const input = main.querySelector("[data-concepts-search]");
  assert.ok(input);
  input.value = "flux";
  input.dispatch("input", { target: input });
  let zone = main.querySelector("[data-concepts-results]");
  assert.ok(zone.innerHTML.includes("Flux.2"));
  assert.ok(!zone.innerHTML.includes("Zeta Engine"));
  assert.ok(zone.innerHTML.includes("Showing 1 of 3 concepts"));

  // Clear restores the full grouped glossary.
  const clear = main.querySelector("[data-clear-concepts]");
  assert.ok(clear);
  clear.dispatch("click");
  zone = main.querySelector("[data-concepts-results]");
  assert.ok(zone.innerHTML.includes("Zeta Engine"));
  assert.ok(zone.innerHTML.includes("Showing 3 of 3 concepts"));
});

test("concept map renders nodes and mention edges and jumps to cards", () => {
  const state = {
    ...sampleState,
    concepts: [
      { id: "alpha", term: "Alpha Net", category: "Core", definition: "Alpha Net builds on Beta Protocol for transport [1].", source_ids: [1], verified_by: "web_fetch" },
      { id: "beta", term: "Beta Protocol", category: "Core", definition: "Beta Protocol defines framing [1].", source_ids: [1], verified_by: "web_fetch" },
      { id: "gamma", term: "Gamma Store", category: "Storage", definition: "Gamma Store persists blobs [1].", source_ids: [2], verified_by: "web_fetch" },
    ],
  };
  const { main, nav } = runPortal(state);
  nav.querySelector('[data-nav-view="concepts"]').dispatch("click");

  // Map card with one node per concept; Alpha mentions Beta, so the mention
  // edge wins over the shared-source edge for that pair.
  assert.ok(main.innerHTML.includes("Concept Map"));
  assert.ok(main.innerHTML.includes('data-concept-node="Alpha Net"'));
  assert.ok(main.innerHTML.includes('data-concept-node="Beta Protocol"'));
  assert.ok(main.innerHTML.includes('data-concept-node="Gamma Store"'));
  assert.ok(main.innerHTML.includes("concept-map-edge-mention"));
  assert.ok(!main.innerHTML.includes("concept-map-edge-shared"));
  assert.ok(!main.innerHTML.includes("concept-map-edge-category"));

  // Clicking a node highlights its card and clears the previous highlight.
  const betaNode = main.querySelector('[data-concept-node="Beta Protocol"]');
  assert.ok(betaNode);
  betaNode.dispatch("click");
  const betaCard = main.querySelector('[data-concept-card="Beta Protocol"]');
  assert.ok(betaCard);
  assert.ok(betaCard.classList.contains("concept-card--highlight"));

  const gammaNode = main.querySelector('[data-concept-node="Gamma Store"]');
  assert.ok(gammaNode);
  gammaNode.dispatch("keydown", { key: "Enter" });
  const gammaCard = main.querySelector('[data-concept-card="Gamma Store"]');
  assert.ok(gammaCard);
  assert.ok(gammaCard.classList.contains("concept-card--highlight"));
  assert.ok(!betaCard.classList.contains("concept-card--highlight"));
});

test("concept map ignores substring and ubiquitous source/category noise", () => {
  const state = {
    ...sampleState,
    concepts: [
      { id: "go", term: "Go", aliases: ["Go"], category: "AI", definition: "Go is a compiled language [1].", source_ids: [1], verified_by: "web_fetch" },
      { id: "agent", term: "Agent Loop", category: "AI", definition: "Google results and algorithms explained [1].", source_ids: [1], verified_by: "web_fetch" },
      { id: "other", term: "Other Topic", category: "AI", definition: "Unrelated analysis [1].", source_ids: [1], verified_by: "web_fetch" },
      { id: "fourth", term: "Fourth Topic", category: "AI", definition: "Another unrelated note [1].", source_ids: [1], verified_by: "web_fetch" },
    ],
  };
  const { main, nav } = runPortal(state);
  nav.querySelector('[data-nav-view="concepts"]').dispatch("click");

  // "Go" inside "Google"/"algorithms" is not a mention; all cards share one
  // ubiquitous source and the same broad category, so no weak edges are drawn.
  assert.ok(main.innerHTML.includes("Concept Map"));
  assert.ok(!main.innerHTML.includes("concept-map-edge-mention"));
  assert.ok(!main.innerHTML.includes("concept-map-edge-shared"));
  assert.ok(!main.innerHTML.includes("concept-map-edge-category"));
  assert.ok(!main.innerHTML.includes("concept-map-node--hub"));
});

test("concept map matches mentions with word boundaries and folded accents", () => {
  const state = {
    ...sampleState,
    concepts: [
      { id: "scandal", term: "Escándalo de Anthropic", aliases: ["escándalo"],
        category: "News", definition: "A controversy [2].", source_ids: [2], verified_by: "web_fetch" },
      { id: "coverage", term: "Coverage",
        category: "News", definition: "Covers the escandalo narrative [2].", source_ids: [2], verified_by: "web_fetch" },
    ],
  };
  const { main, nav } = runPortal(state);
  nav.querySelector('[data-nav-view="concepts"]').dispatch("click");
  assert.ok(main.innerHTML.includes("concept-map-edge-mention"));
});

test("article timeline renders dated events in screen and print", () => {
  const state = JSON.parse(JSON.stringify(sampleState));
  state.articles[0].timeline = [
    { date: "2020-03-01", title: "Lockdown begins", description: "Strict measures start [1].", source_ids: [1] },
    { date: "2021-06-15", title: "Vaccines roll out", description: "Mass vaccination campaign." },
  ];
  const { doc, main, nav, printAll } = runPortal(state);

  // Chapter 2 has no timeline: no timeline section there.
  nav.querySelector('[data-nav-article="caveats"]').dispatch("click");
  assert.ok(!main.innerHTML.includes("timeline-section"));

  // Chapter 1: dated events in the order supplied, with cite pill.
  nav.querySelector('[data-nav-article="foundations"]').dispatch("click");
  assert.ok(main.innerHTML.includes("timeline-section"));
  assert.ok(main.innerHTML.includes("2020-03-01"));
  assert.ok(main.innerHTML.includes("Lockdown begins"));
  assert.ok(main.innerHTML.includes("Vaccines roll out"));
  assert.ok(main.innerHTML.includes('data-cite="1"'));
  const i1 = main.innerHTML.indexOf("2020-03-01");
  const i2 = main.innerHTML.indexOf("2021-06-15");
  assert.ok(i1 >= 0 && i2 > i1, "timeline events keep chronological order");

  // Print: the timeline is content and must be included.
  doc.getElementById("print-all-btn").dispatch("click");
  assert.ok(printAll.innerHTML.includes("Timeline"));
  assert.ok(printAll.innerHTML.includes("Lockdown begins"));
});

test("plan view groups steps by phase prefix", () => {
  const state = JSON.parse(JSON.stringify(sampleState));
  state.goals[0].steps = [
    { id: "o1", title: "Outline: report skeleton", kind: "write", status: "done" },
    { id: "e1", title: "Explore: engine internals", kind: "research", status: "in_progress" },
    { id: "e2", title: "Explore: caching behaviour", kind: "research", status: "pending" },
    { id: "r1", title: "Review: gaps and final structure", kind: "verify", status: "pending" },
  ];
  const { main, nav } = runPortal(state);
  nav.querySelector('[data-nav-view="plan"]').dispatch("click");

  // One phase heading per consecutive phase run; titles stay intact.
  assert.ok(main.innerHTML.includes('step-phase">outline'));
  assert.ok(main.innerHTML.includes('step-phase">explore'));
  assert.ok(main.innerHTML.includes('step-phase">review'));
  assert.ok(main.innerHTML.includes("Outline: report skeleton"));
  assert.ok(main.innerHTML.includes("Review: gaps and final structure"));
  const oi = main.innerHTML.indexOf('step-phase">outline');
  const ei = main.innerHTML.indexOf('step-phase">explore');
  const ri = main.innerHTML.indexOf('step-phase">review');
  assert.ok(oi >= 0 && ei > oi && ri > ei, "phase headings keep plan order");
  // Consecutive same-phase steps share a single heading.
  assert.equal(main.innerHTML.split('step-phase">explore').length - 1, 1);
});
