package server

import (
	"encoding/json"
	"html"
	"strings"
)

func renderResearchPortalHTML(state *researchState) string {
	if state == nil {
		state = &researchState{PortalTitle: "Deep Research Report"}
	}
	title := strings.TrimSpace(state.PortalTitle)
	if title == "" {
		title = "Deep Research Report"
	}

	rawJSON, err := json.Marshal(state)
	if err != nil {
		rawJSON = []byte(`{"portal_title":"Deep Research Report","goals":[],"articles":[],"sources":[]}`)
	}
	// Go's json.Marshal escapes <, >, & as \u003c, \u003e, \u0026; guard "</" defensively too.
	safeJSON := strings.ReplaceAll(string(rawJSON), "</", "<\\/")

	tpl := researchPortalTemplate
	tpl = strings.ReplaceAll(tpl, "__PORTAL_TITLE__", html.EscapeString(title))
	tpl = strings.Replace(tpl, "__RESEARCH_STATE_JSON__", safeJSON, 1)
	return tpl
}

const researchPortalTemplate = `<!doctype html>
<html lang="en" data-theme="dark">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>__PORTAL_TITLE__</title>
<style>
:root {
  --bg: #0b1018;
  --surface: #111824;
  --surface-2: #172131;
  --border: #243247;
  --text: #e6edf7;
  --muted: #8ea0b8;
  --accent: #6aa2ff;
  --accent-soft: rgba(106, 162, 255, 0.14);
  --good: #4ade80;
  --warn: #fbbf24;
  --bad: #f87171;
  --code-bg: #090d14;
  --shadow: 0 10px 30px rgba(0, 0, 0, 0.35);
}
html[data-theme="light"] {
  --bg: #f5f7fb;
  --surface: #ffffff;
  --surface-2: #eef2f8;
  --border: #d7e0ec;
  --text: #162032;
  --muted: #5a6b82;
  --accent: #2563eb;
  --accent-soft: rgba(37, 99, 235, 0.1);
  --good: #16a34a;
  --warn: #d97706;
  --bad: #dc2626;
  --code-bg: #f1f5f9;
  --shadow: 0 8px 24px rgba(15, 23, 42, 0.08);
}
* { box-sizing: border-box; }
html, body { margin: 0; padding: 0; height: 100%; background: var(--bg); color: var(--text); font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Inter, sans-serif; line-height: 1.65; }
a { color: var(--accent); text-decoration: none; }
a:hover { text-decoration: underline; }

.app-shell { display: grid; grid-template-columns: 290px minmax(0, 1fr); min-height: 100vh; }
.sidebar { background: var(--surface); border-right: 1px solid var(--border); padding: 18px 16px; display: flex; flex-direction: column; gap: 14px; position: sticky; top: 0; height: 100vh; overflow-y: auto; }
.brand-title { font-size: 1.08rem; font-weight: 700; margin: 0 0 4px; letter-spacing: -0.01em; }
.brand-sub { font-size: 0.82rem; color: var(--muted); margin: 0; }
.stats-row { display: flex; flex-wrap: wrap; gap: 6px; }
.stat-pill { font-size: 0.74rem; padding: 3px 8px; border-radius: 999px; background: var(--surface-2); border: 1px solid var(--border); color: var(--muted); }
.search-input { width: 100%; padding: 8px 10px; border-radius: 8px; border: 1px solid var(--border); background: var(--bg); color: var(--text); font-size: 0.86rem; outline: none; }
.search-input:focus { border-color: var(--accent); }

.nav-section-label { font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0.06em; color: var(--muted); margin: 10px 4px 6px; font-weight: 700; }
.nav-list { display: flex; flex-direction: column; gap: 4px; }
.nav-btn { width: 100%; text-align: left; background: transparent; border: 1px solid transparent; color: var(--text); padding: 8px 10px; border-radius: 8px; cursor: pointer; font-size: 0.86rem; display: flex; flex-direction: column; gap: 2px; transition: background 0.15s, border-color 0.15s; }
.nav-btn:hover { background: var(--surface-2); }
.nav-btn.active { background: var(--accent-soft); border-color: color-mix(in srgb, var(--accent) 45%, transparent); }
.nav-btn-top { display: flex; align-items: center; justify-content: space-between; gap: 6px; font-weight: 600; }
.nav-cat { font-size: 0.71rem; color: var(--muted); }
.nav-tools { margin-top: auto; padding-top: 12px; border-top: 1px solid var(--border); display: flex; gap: 8px; flex-wrap: wrap; }
.tool-btn { flex: 1; min-width: 90px; padding: 7px 10px; border-radius: 8px; border: 1px solid var(--border); background: var(--surface-2); color: var(--text); font-size: 0.8rem; cursor: pointer; }
.tool-btn:hover { border-color: var(--accent); }

.main-wrap { display: flex; flex-direction: column; min-width: 0; }
.topbar-mobile { display: none; align-items: center; justify-content: space-between; gap: 10px; padding: 12px 16px; border-bottom: 1px solid var(--border); background: var(--surface); position: sticky; top: 0; z-index: 20; }
.main-content { width: 100%; max-width: 960px; margin: 0 auto; padding: 28px 32px 64px; }

.article-header { border-bottom: 1px solid var(--border); padding-bottom: 18px; margin-bottom: 22px; }
.article-meta { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-bottom: 10px; font-size: 0.78rem; color: var(--muted); }
.badge { display: inline-flex; align-items: center; padding: 2px 9px; border-radius: 999px; font-size: 0.74rem; font-weight: 600; background: var(--accent-soft); color: var(--accent); }
.badge-muted { background: var(--surface-2); color: var(--muted); border: 1px solid var(--border); }
.badge-good { background: rgba(74, 222, 128, 0.14); color: var(--good); }
.badge-warn { background: rgba(251, 191, 36, 0.14); color: var(--warn); }
.article-title { font-size: 1.85rem; line-height: 1.22; margin: 0 0 10px; letter-spacing: -0.02em; }
.article-summary { background: var(--surface); border-left: 3px solid var(--accent); padding: 12px 16px; border-radius: 0 8px 8px 0; color: var(--text); font-size: 0.96rem; margin-top: 12px; }

.toc-box { background: var(--surface); border: 1px solid var(--border); border-radius: 10px; padding: 12px 16px; margin-bottom: 22px; }
.toc-title { font-size: 0.78rem; text-transform: uppercase; letter-spacing: 0.06em; color: var(--muted); margin: 0 0 8px; font-weight: 700; }
.toc-list { list-style: none; margin: 0; padding: 0; display: flex; flex-wrap: wrap; gap: 6px 14px; }
.toc-list a { font-size: 0.85rem; }
.toc-h3 { opacity: 0.88; font-size: 0.81rem; }

.md-body h1, .md-body h2, .md-body h3, .md-body h4 { margin: 1.5em 0 0.55em; line-height: 1.3; scroll-margin-top: 20px; }
.md-body h2 { border-bottom: 1px solid var(--border); padding-bottom: 6px; font-size: 1.35rem; }
.md-body p { margin: 0 0 1em; }
.md-body ul, .md-body ol { margin: 0 0 1em; padding-left: 1.45em; }
.md-body li { margin-bottom: 0.35em; }
.md-body blockquote { margin: 1em 0; padding: 10px 16px; border-left: 3px solid var(--border); background: var(--surface); border-radius: 0 8px 8px 0; color: var(--muted); }
.md-body code { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 0.88em; background: var(--surface-2); padding: 2px 5px; border-radius: 5px; }
.md-body pre { background: var(--code-bg); border: 1px solid var(--border); border-radius: 10px; overflow: hidden; margin: 1.1em 0; }
.code-head { display: flex; align-items: center; justify-content: space-between; padding: 6px 12px; background: var(--surface-2); border-bottom: 1px solid var(--border); font-size: 0.76rem; color: var(--muted); }
.copy-btn { border: 1px solid var(--border); background: var(--surface); color: var(--text); border-radius: 6px; padding: 2px 8px; font-size: 0.74rem; cursor: pointer; }
.copy-btn:hover { border-color: var(--accent); }
.md-body pre code { display: block; background: transparent; padding: 12px 14px; overflow-x: auto; line-height: 1.5; }
.md-body table { width: 100%; border-collapse: collapse; margin: 1.2em 0; font-size: 0.9rem; background: var(--surface); border: 1px solid var(--border); border-radius: 8px; overflow: hidden; }
.md-body th, .md-body td { padding: 9px 12px; border-bottom: 1px solid var(--border); text-align: left; }
.md-body th { background: var(--surface-2); font-weight: 600; }
.md-body img { max-width: 100%; border-radius: 8px; border: 1px solid var(--border); }
.md-body hr { border: none; border-top: 1px solid var(--border); margin: 1.8em 0; }

.cite-pill { display: inline-flex; align-items: center; padding: 0 5px; margin: 0 1px; border-radius: 5px; font-size: 0.76rem; font-weight: 600; background: var(--accent-soft); color: var(--accent); border: 1px solid color-mix(in srgb, var(--accent) 30%, transparent); cursor: pointer; vertical-align: super; line-height: 1.3; }
.cite-pill:hover { background: var(--accent); color: #fff; text-decoration: none; }

.bench-section { margin-top: 28px; display: flex; flex-direction: column; gap: 18px; }
.bench-card { background: var(--surface); border: 1px solid var(--border); border-radius: 12px; padding: 16px 18px; box-shadow: var(--shadow); }
.bench-head { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 14px; }
.bench-title { font-size: 1.02rem; font-weight: 700; margin: 0; }
.bench-bars { display: flex; flex-direction: column; gap: 10px; margin-bottom: 14px; }
.bench-row { display: grid; grid-template-columns: minmax(120px, 210px) minmax(0, 1fr) auto; align-items: center; gap: 10px; }
.bench-label { font-size: 0.86rem; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.bench-track { height: 14px; background: var(--surface-2); border-radius: 999px; overflow: hidden; border: 1px solid var(--border); }
.bench-fill { height: 100%; border-radius: 999px; background: linear-gradient(90deg, var(--accent), #8b5cf6); transition: width 0.35s ease; }
.bench-row.best .bench-fill { background: linear-gradient(90deg, var(--good), #22d3ee); }
.bench-val { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 0.84rem; font-weight: 600; }
.bench-notes { font-size: 0.8rem; color: var(--muted); }

.refs-section { margin-top: 32px; padding-top: 20px; border-top: 1px solid var(--border); }
.ref-item { display: flex; gap: 10px; padding: 10px 12px; border: 1px solid var(--border); background: var(--surface); border-radius: 10px; margin-bottom: 8px; transition: border-color 0.25s, box-shadow 0.25s; }
.ref-item.highlight { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
.ref-id { font-weight: 700; color: var(--accent); min-width: 34px; }
.ref-meta { font-size: 0.78rem; color: var(--muted); margin-top: 2px; word-break: break-all; }

.pager { display: flex; justify-content: space-between; gap: 12px; margin-top: 32px; padding-top: 18px; border-top: 1px solid var(--border); }
.pager-btn { background: var(--surface); border: 1px solid var(--border); color: var(--text); padding: 10px 14px; border-radius: 10px; cursor: pointer; font-size: 0.88rem; max-width: 48%; text-align: left; }
.pager-btn:hover { border-color: var(--accent); }

.goal-card { background: var(--surface); border: 1px solid var(--border); border-radius: 12px; padding: 16px 18px; margin-bottom: 16px; }
.step-row { display: flex; align-items: flex-start; gap: 10px; padding: 7px 0; border-bottom: 1px solid var(--border); font-size: 0.88rem; }
.step-row:last-child { border-bottom: none; }

@media (max-width: 860px) {
  .app-shell { grid-template-columns: 1fr; }
  .sidebar { position: fixed; left: 0; top: 0; bottom: 0; width: 290px; z-index: 40; transform: translateX(-105%); transition: transform 0.2s ease; }
  .sidebar.open { transform: translateX(0); box-shadow: var(--shadow); }
  .topbar-mobile { display: flex; }
  .main-content { padding: 20px 16px 48px; }
  .bench-row { grid-template-columns: 1fr; gap: 4px; }
}
@media print {
  .sidebar, .topbar-mobile, .pager, .copy-btn { display: none !important; }
  .app-shell { display: block; }
  html, body { background: #fff; color: #000; }
}
</style>
</head>
<body>
<div class="app-shell">
  <aside id="sidebar" class="sidebar">
    <div>
      <h1 id="portal-title" class="brand-title">__PORTAL_TITLE__</h1>
      <p id="portal-sub" class="brand-sub"></p>
    </div>
    <div id="portal-stats" class="stats-row"></div>
    <input id="search-input" class="search-input" type="search" placeholder="Search articles &amp; sources...">
    <div id="nav-container"></div>
    <div class="nav-tools">
      <button id="theme-btn" type="button" class="tool-btn">Theme</button>
      <button id="print-btn" type="button" class="tool-btn">Print / PDF</button>
    </div>
  </aside>
  <div class="main-wrap">
    <div class="topbar-mobile">
      <button id="menu-btn" type="button" class="tool-btn" style="flex:0 0 auto;">Menu</button>
      <strong id="mobile-title" style="font-size:0.95rem;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">__PORTAL_TITLE__</strong>
    </div>
    <main id="main" class="main-content"></main>
  </div>
</div>

<script id="research-state" type="application/json">__RESEARCH_STATE_JSON__</script>
<script>
(function () {
  "use strict";
  const rawEl = document.getElementById("research-state");
  let state = { portal_title: "Deep Research Report", goals: [], articles: [], sources: [] };
  try {
    state = JSON.parse(rawEl ? rawEl.textContent : "{}") || state;
  } catch (e) {}

  const articles = Array.isArray(state.articles) ? state.articles : [];
  const sources = Array.isArray(state.sources) ? state.sources : [];
  const goals = Array.isArray(state.goals) ? state.goals : [];
  const sourceById = new Map(sources.map((s) => [Number(s.id), s]));

  let activeView = articles.length ? { type: "article", slug: articles[0].slug } : { type: "plan" };
  let searchQuery = "";

  const htmlEl = document.documentElement;
  try {
    const savedTheme = localStorage.getItem("deep_research_theme");
    if (savedTheme === "light" || savedTheme === "dark") htmlEl.setAttribute("data-theme", savedTheme);
  } catch (e) {}

  function esc(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function safeUrl(raw, allowRelative) {
    const s = String(raw || "").trim();
    if (!s) return "";
    if (allowRelative && (s.startsWith("./") || s.startsWith("../") || (!s.includes(":") && !s.startsWith("//")))) {
      return s;
    }
    try {
      const u = new URL(s);
      if (u.protocol === "http:" || u.protocol === "https:") return u.href;
    } catch (e) {}
    return "";
  }

  function slugifyHeading(text) {
    return String(text || "").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "") || "sec";
  }

  function renderInline(raw, headingsOut) {
    let out = esc(raw);
    const codeTokens = [];
    out = out.replace(/\x60([^\x60]+)\x60/g, function (_, code) {
      const idx = codeTokens.length;
      codeTokens.push("<code>" + code + "</code>");
      return "\u0000CODE" + idx + "\u0000";
    });
    out = out.replace(/!\[([^\]]*)\]\(([^)]+)\)/g, function (_, alt, href) {
      const u = safeUrl(href, true);
      if (!u) return esc(alt);
      return '<img src="' + esc(u) + '" alt="' + alt + '" loading="lazy">';
    });
    out = out.replace(/\[([^\]]+)\]\(([^)]+)\)/g, function (_, label, href) {
      const u = safeUrl(href, true);
      if (!u) return label;
      return '<a href="' + esc(u) + '" target="_blank" rel="noopener noreferrer">' + label + "</a>";
    });
    out = out.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
    out = out.replace(/\*([^*]+)\*/g, "<em>$1</em>");
    out = out.replace(/\[(\d+(?:\s*,\s*\d+)*)\]/g, function (_, grp) {
      const nums = grp.split(",").map((x) => parseInt(x.trim(), 10));
      if (!nums.length || nums.some((n) => !Number.isFinite(n) || n <= 0 || !sourceById.has(n))) {
        return "[" + grp + "]";
      }
      return nums.map((n) => {
        const src = sourceById.get(n);
        const title = esc(src.title + " — " + src.url);
        return '<a class="cite-pill" href="#src-' + n + '" data-cite="' + n + '" title="' + title + '">[' + n + "]</a>";
      }).join("");
    });
    out = out.replace(/\u0000CODE(\d+)\u0000/g, function (_, idx) {
      return codeTokens[Number(idx)] || "";
    });
    return out;
  }

  function renderMarkdown(md) {
    const lines = String(md || "").replace(/\r\n/g, "\n").split("\n");
    const headings = [];
    const blocks = [];
    let i = 0;

    while (i < lines.length) {
      const line = lines[i];
      if (!line.trim()) { i++; continue; }

      const fenceMatch = line.match(new RegExp("^\\x60\\x60\\x60([a-zA-Z0-9_+-]*)\\s*$"));
      if (fenceMatch) {
        const lang = fenceMatch[1] || "text";
        const codeLines = [];
        i++;
        const fenceEndRe = new RegExp("^\\x60\\x60\\x60\\s*$");
        while (i < lines.length && !fenceEndRe.test(lines[i])) {
          codeLines.push(lines[i]);
          i++;
        }
        i++;
        const codeStr = codeLines.join("\n");
        blocks.push(
          '<pre><div class="code-head"><span>' + esc(lang) + '</span><button type="button" class="copy-btn" data-copy="1">Copy</button></div><code>' +
          esc(codeStr) + "</code></pre>"
        );
        continue;
      }

      const hMatch = line.match(/^(#{1,4})\s+(.+)$/);
      if (hMatch) {
        const level = hMatch[1].length;
        const rawText = hMatch[2].trim();
        const hid = slugifyHeading(rawText) + "-" + headings.length;
        if (level >= 2 && level <= 3) headings.push({ level, id: hid, text: rawText });
        blocks.push("<h" + level + ' id="' + esc(hid) + '">' + renderInline(rawText) + "</h" + level + ">");
        i++;
        continue;
      }

      if (/^---+\s*$/.test(line.trim())) {
        blocks.push("<hr>");
        i++;
        continue;
      }

      if (line.trim().startsWith(">")) {
        const qLines = [];
        while (i < lines.length && lines[i].trim().startsWith(">")) {
          qLines.push(lines[i].trim().replace(/^>\s?/, ""));
          i++;
        }
        blocks.push("<blockquote>" + renderInline(qLines.join(" ")) + "</blockquote>");
        continue;
      }

      if (line.includes("|") && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1])) {
        const parseRow = (r) => r.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
        const headers = parseRow(line);
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].includes("|") && lines[i].trim() !== "") {
          rows.push(parseRow(lines[i]));
          i++;
        }
        let tbl = "<table><thead><tr>" + headers.map((h) => "<th>" + renderInline(h) + "</th>").join("") + "</tr></thead><tbody>";
        for (const r of rows) {
          tbl += "<tr>" + headers.map((_, ci) => "<td>" + renderInline(r[ci] || "") + "</td>").join("") + "</tr>";
        }
        tbl += "</tbody></table>";
        blocks.push(tbl);
        continue;
      }

      if (/^\s*[-*]\s+/.test(line)) {
        const items = [];
        while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) {
          items.push("<li>" + renderInline(lines[i].replace(/^\s*[-*]\s+/, "")) + "</li>");
          i++;
        }
        blocks.push("<ul>" + items.join("") + "</ul>");
        continue;
      }

      if (/^\s*\d+\.\s+/.test(line)) {
        const items = [];
        while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
          items.push("<li>" + renderInline(lines[i].replace(/^\s*\d+\.\s+/, "")) + "</li>");
          i++;
        }
        blocks.push("<ol>" + items.join("") + "</ol>");
        continue;
      }

      const pLines = [];
      const pBreakRe = new RegExp("^(#{1,4}\\s|\\x60\\x60\\x60|>|\\s*[-*]\\s|\\s*\\d+\\.\\s|---+\\s*$)");
      while (i < lines.length && lines[i].trim() && !pBreakRe.test(lines[i])) {
        if (lines[i].includes("|") && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1])) break;
        pLines.push(lines[i].trim());
        i++;
      }
      if (pLines.length) blocks.push("<p>" + renderInline(pLines.join(" ")) + "</p>");
    }

    return { html: blocks.join("\n"), headings };
  }

  function renderBenchmarks(benchmarks) {
    if (!Array.isArray(benchmarks) || !benchmarks.length) return "";
    return '<section class="bench-section">' + benchmarks.map((b) => {
      const series = Array.isArray(b.series) ? b.series : [];
      if (!series.length) return "";
      const lowerBetter = String(b.better || "lower").toLowerCase() === "lower";
      const vals = series.map((p) => Number(p.value) || 0);
      const maxVal = Math.max(0.0001, ...vals);
      const bestVal = lowerBetter ? Math.min(...vals) : Math.max(...vals);
      const unit = b.unit ? " " + b.unit : "";

      const bars = series.map((p) => {
        const val = Number(p.value) || 0;
        const pct = Math.max(3, Math.round((val / maxVal) * 100));
        const isBest = val === bestVal;
        return '<div class="bench-row' + (isBest ? " best" : "") + '">' +
          '<div class="bench-label" title="' + esc(p.label) + '">' + esc(p.label) + (isBest ? " ★" : "") + "</div>" +
          '<div class="bench-track"><div class="bench-fill" style="width:' + pct + '%"></div></div>' +
          '<div class="bench-val">' + esc(val) + esc(unit) + "</div>" +
        "</div>" +
        (p.notes ? '<div class="bench-notes" style="margin:-6px 0 4px 2px;">' + esc(p.notes) + "</div>" : "");
      }).join("");

      return '<div class="bench-card">' +
        '<div class="bench-head"><h3 class="bench-title">' + esc(b.title) + '</h3>' +
        '<span class="badge ' + (lowerBetter ? "badge-good" : "badge") + '">' + esc(b.metric || "Metric") + " · " + (lowerBetter ? "Lower is better" : "Higher is better") + "</span></div>" +
        '<div class="bench-bars">' + bars + "</div>" +
      "</div>";
    }).join("") + "</section>";
  }

  function renderSourceItem(src) {
    const u = safeUrl(src.url, false);
    const link = u ? '<a href="' + esc(u) + '" target="_blank" rel="noopener noreferrer">' + esc(src.title || src.url) + "</a>" : esc(src.title || src.url);
    return '<div class="ref-item" id="src-' + Number(src.id) + '">' +
      '<div class="ref-id">[' + Number(src.id) + "]</div>" +
      '<div><div>' + link + (src.fetched ? ' <span class="badge badge-good">fetched</span>' : "") + "</div>" +
      '<div class="ref-meta">' + esc(src.url) + "</div>" +
      (src.snippet ? '<div class="ref-meta">' + esc(src.snippet) + "</div>" : "") +
      "</div></div>";
  }

  function renderSidebar() {
    document.getElementById("portal-title").textContent = state.portal_title || "Deep Research Report";
    document.getElementById("mobile-title").textContent = state.portal_title || "Deep Research Report";
    document.getElementById("portal-sub").textContent = state.portal_subtitle || "";
    document.getElementById("portal-stats").innerHTML =
      '<span class="stat-pill">' + articles.length + " articles</span>" +
      '<span class="stat-pill">' + sources.length + " sources</span>" +
      '<span class="stat-pill">' + goals.length + " goal(s)</span>";

    const q = searchQuery.trim().toLowerCase();
    const filtered = !q ? articles : articles.filter((a) =>
      (a.title || "").toLowerCase().includes(q) ||
      (a.category || "").toLowerCase().includes(q) ||
      (a.summary || "").toLowerCase().includes(q) ||
      (a.markdown || "").toLowerCase().includes(q)
    );

    const byGoal = new Map();
    for (const a of filtered) {
      const gid = Number(a.goal_id) || 1;
      if (!byGoal.has(gid)) byGoal.set(gid, []);
      byGoal.get(gid).push(a);
    }

    let html = "";
    for (const [gid, list] of [...byGoal.entries()].sort((x, y) => x[0] - y[0])) {
      html += '<div class="nav-section-label">Goal #' + gid + "</div><div class=\"nav-list\">";
      for (const a of list) {
        const isActive = activeView.type === "article" && activeView.slug === a.slug;
        html += '<button type="button" class="nav-btn' + (isActive ? " active" : "") + '" data-nav-article="' + esc(a.slug) + '">' +
          '<span class="nav-btn-top"><span>' + esc(a.title) + "</span></span>" +
          '<span class="nav-cat">' + esc(a.category || "Research") + "</span>" +
        "</button>";
      }
      html += "</div>";
    }

    html += '<div class="nav-section-label">Appendix</div><div class="nav-list">' +
      '<button type="button" class="nav-btn' + (activeView.type === "sources" ? " active" : "") + '" data-nav-view="sources"><span class="nav-btn-top">All References (' + sources.length + ")</span></button>" +
      '<button type="button" class="nav-btn' + (activeView.type === "plan" ? " active" : "") + '" data-nav-view="plan"><span class="nav-btn-top">Research Plan &amp; Goals (' + goals.length + ")</span></button>" +
    "</div>";

    const nav = document.getElementById("nav-container");
    nav.innerHTML = html;
    nav.querySelectorAll("[data-nav-article]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeView = { type: "article", slug: btn.getAttribute("data-nav-article") };
        document.getElementById("sidebar").classList.remove("open");
        render();
        window.scrollTo({ top: 0, behavior: "smooth" });
      });
    });
    nav.querySelectorAll("[data-nav-view]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeView = { type: btn.getAttribute("data-nav-view") };
        document.getElementById("sidebar").classList.remove("open");
        render();
        window.scrollTo({ top: 0, behavior: "smooth" });
      });
    });
  }

  function renderMain() {
    const main = document.getElementById("main");
    if (activeView.type === "sources") {
      main.innerHTML = '<header class="article-header"><h1 class="article-title">All Verified References</h1>' +
        '<p class="brand-sub">Automatically captured from web_search and web_fetch during research.</p></header>' +
        (sources.length ? sources.map(renderSourceItem).join("") : '<p class="brand-sub">No external URLs recorded (pure local experiment / computation).</p>');
      return;
    }
    if (activeView.type === "plan") {
      main.innerHTML = '<header class="article-header"><h1 class="article-title">Research Goals &amp; Methodology</h1></header>' +
        goals.map((g) => {
          const stepsHtml = (g.steps || []).map((st) =>
            '<div class="step-row"><span class="badge ' + (st.status === "done" ? "badge-good" : st.status === "blocked" ? "badge-warn" : "badge-muted") + '">' + esc(st.status) + "</span>" +
            '<div><strong>' + esc(st.title) + "</strong>" + (st.notes ? '<div class="ref-meta">' + esc(st.notes) + "</div>" : "") + "</div></div>"
          ).join("");
          const exps = (g.experiments || []).length ? '<div class="ref-meta" style="margin-top:10px;"><strong>Executed commands:</strong> ' + esc(g.experiments.join(" · ")) + "</div>" : "";
          return '<section class="goal-card"><div class="article-meta"><span class="badge">Goal #' + g.id + '</span>' + (g.depth ? '<span class="badge badge-muted">' + esc(g.depth) + '</span>' : '') + '<span class="badge badge-muted">' + esc(g.status) + "</span></div>" +
            '<p style="margin-top:4px;"><strong>' + esc(g.prompt) + "</strong></p>" + stepsHtml + exps + "</section>";
        }).join("");
      return;
    }

    const idx = articles.findIndex((a) => a.slug === activeView.slug);
    const art = idx >= 0 ? articles[idx] : articles[0];
    if (!art) {
      main.innerHTML = '<div class="goal-card"><h2>Preparing Research Report…</h2><p class="brand-sub">Articles will appear here as the researcher publishes them.</p></div>';
      return;
    }

    const rendered = renderMarkdown(art.markdown || "");
    const tocHtml = rendered.headings.length >= 2
      ? '<nav class="toc-box"><div class="toc-title">On This Page</div><ul class="toc-list">' +
        rendered.headings.map((h) => '<li class="' + (h.level === 3 ? "toc-h3" : "") + '"><a href="#' + esc(h.id) + '">' + esc(h.text) + "</a></li>").join("") +
        "</ul></nav>"
      : "";

    const citedIds = Array.isArray(art.citations) ? art.citations.map(Number) : [];
    const artSources = citedIds.map((id) => sourceById.get(id)).filter(Boolean);
    const refsHtml = artSources.length
      ? '<section class="refs-section"><h2>References</h2>' + artSources.map(renderSourceItem).join("") + "</section>"
      : "";

    const prevArt = idx > 0 ? articles[idx - 1] : null;
    const nextArt = idx >= 0 && idx + 1 < articles.length ? articles[idx + 1] : null;
    const pagerHtml = (prevArt || nextArt)
      ? '<div class="pager">' +
        (prevArt ? '<button type="button" class="pager-btn" data-go="' + esc(prevArt.slug) + '">← ' + esc(prevArt.title) + "</button>" : "<span></span>") +
        (nextArt ? '<button type="button" class="pager-btn" data-go="' + esc(nextArt.slug) + '" style="text-align:right;">' + esc(nextArt.title) + " →</button>" : "<span></span>") +
        "</div>"
      : "";

    const wordCount = String(art.markdown || "").trim().split(/\s+/).filter(Boolean).length;
    main.innerHTML =
      '<header class="article-header">' +
        '<div class="article-meta"><span class="badge">' + esc(art.category || "Research") + '</span><span class="badge badge-muted">Goal #' + (art.goal_id || 1) + '</span><span class="badge badge-muted">~' + wordCount + " words</span></div>" +
        '<h1 class="article-title">' + esc(art.title) + "</h1>" +
        (art.summary ? '<div class="article-summary">' + renderInline(art.summary) + "</div>" : "") +
      "</header>" +
      tocHtml +
      '<div class="md-body">' + rendered.html + "</div>" +
      renderBenchmarks(art.benchmarks) +
      refsHtml +
      pagerHtml;

    main.querySelectorAll("[data-copy]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const code = btn.closest("pre")?.querySelector("code")?.textContent || "";
        if (navigator.clipboard) navigator.clipboard.writeText(code).catch(() => {});
        btn.textContent = "Copied";
        setTimeout(() => { btn.textContent = "Copy"; }, 1200);
      });
    });
    main.querySelectorAll("[data-go]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeView = { type: "article", slug: btn.getAttribute("data-go") };
        render();
        window.scrollTo({ top: 0, behavior: "smooth" });
      });
    });
    main.querySelectorAll("[data-cite]").forEach((a) => {
      a.addEventListener("click", (e) => {
        const id = a.getAttribute("data-cite");
        let target = document.getElementById("src-" + id);
        if (!target) {
          e.preventDefault();
          activeView = { type: "sources" };
          render();
          target = document.getElementById("src-" + id);
        }
        if (target) {
          target.classList.remove("highlight");
          void target.offsetWidth;
          target.classList.add("highlight");
          target.scrollIntoView({ behavior: "smooth", block: "center" });
        }
      });
    });
  }

  function render() {
    renderSidebar();
    renderMain();
  }

  document.getElementById("search-input").addEventListener("input", (e) => {
    searchQuery = e.target.value || "";
    renderSidebar();
  });
  document.getElementById("theme-btn").addEventListener("click", () => {
    const next = htmlEl.getAttribute("data-theme") === "light" ? "dark" : "light";
    htmlEl.setAttribute("data-theme", next);
    try { localStorage.setItem("deep_research_theme", next); } catch (e) {}
  });
  document.getElementById("print-btn").addEventListener("click", () => window.print());
  document.getElementById("menu-btn").addEventListener("click", () => {
    document.getElementById("sidebar").classList.toggle("open");
  });

  render();
})();
</script>
</body>
</html>
`
