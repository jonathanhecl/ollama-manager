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

	stateCopy := *state
	stateCopy.Concepts = dedupeResearchConcepts(state.Concepts)
	rawJSON, err := json.Marshal(&stateCopy)
	if err != nil {
		rawJSON = []byte(`{"portal_title":"Deep Research Report","goals":[],"articles":[],"sources":[],"concepts":[]}`)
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
  --bg: #080d14;
  --surface: #101723;
  --surface-2: #162030;
  --surface-3: #1c293d;
  --border: #233248;
  --border-strong: #314664;
  --text: #e7eef8;
  --text-dim: #b8c7dc;
  --muted: #8a9db7;
  --accent: #6aa4ff;
  --accent-2: #38bdf8;
  --accent-soft: rgba(106, 164, 255, 0.14);
  --good: #4ade80;
  --good-soft: rgba(74, 222, 128, 0.14);
  --warn: #fbbf24;
  --warn-soft: rgba(251, 191, 36, 0.14);
  --bad: #f87171;
  --bad-soft: rgba(248, 113, 113, 0.14);
  --purple: #a78bfa;
  --purple-soft: rgba(167, 139, 250, 0.14);
  --code-bg: #070b11;
  --shadow: 0 14px 36px rgba(0, 0, 0, 0.42);
  --radius: 12px;
  --hero-glow: radial-gradient(700px circle at 92% -10%, rgba(106, 164, 255, 0.28), transparent 55%), radial-gradient(600px circle at 0% 110%, rgba(167, 139, 250, 0.18), transparent 55%);
  --grad-accent: linear-gradient(90deg, var(--accent), var(--accent-2));
  --pop: #ff6b4a;
  --pop-2: #ff8a5c;
  --pop-soft: rgba(255, 107, 74, 0.14);
}
html[data-theme="light"] {
  --bg: #f4f7fb;
  --surface: #ffffff;
  --surface-2: #eef2f8;
  --surface-3: #e3eaf4;
  --border: #d4deec;
  --border-strong: #b7c6db;
  --text: #141e30;
  --text-dim: #314158;
  --muted: #5b6d85;
  --accent: #2563eb;
  --accent-2: #0284c7;
  --accent-soft: rgba(37, 99, 235, 0.1);
  --good: #15803d;
  --good-soft: rgba(21, 128, 61, 0.1);
  --warn: #b45309;
  --warn-soft: rgba(180, 83, 9, 0.1);
  --bad: #b91c1c;
  --bad-soft: rgba(185, 28, 28, 0.1);
  --purple: #6d28d9;
  --purple-soft: rgba(109, 40, 217, 0.1);
  --code-bg: #f1f5f9;
  --shadow: 0 10px 28px rgba(15, 23, 42, 0.08);
  --hero-glow: radial-gradient(700px circle at 92% -10%, rgba(37, 99, 235, 0.16), transparent 55%), radial-gradient(600px circle at 0% 110%, rgba(109, 40, 217, 0.12), transparent 55%);
  --pop: #e8481f;
  --pop-2: #f26a3d;
  --pop-soft: rgba(232, 72, 31, 0.1);
}
* { box-sizing: border-box; }
html, body {
  margin: 0;
  padding: 0;
  min-height: 100%;
  background: radial-gradient(1200px circle at 50% -200px, var(--accent-soft), transparent 60%), var(--bg);
  color: var(--text);
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Inter, sans-serif;
  line-height: 1.68;
  font-variant-numeric: tabular-nums;
}
a { color: var(--accent); text-decoration: none; }
a:hover { text-decoration: underline; }
button { font-family: inherit; }

.read-progress {
  position: fixed;
  top: 0;
  left: 0;
  height: 2.5px;
  width: 0%;
  background: linear-gradient(90deg, var(--accent), var(--accent-2));
  z-index: 60;
  transition: width 0.08s linear;
  pointer-events: none;
}

.app-shell {
  display: grid;
  grid-template-columns: 276px minmax(0, 1fr);
  min-height: 100vh;
}
.app-shell.sidebar-collapsed {
  grid-template-columns: 0 minmax(0, 1fr);
}
.app-shell.sidebar-collapsed .sidebar {
  width: 0;
  padding: 0;
  border-right: none;
  overflow: hidden;
  opacity: 0;
  pointer-events: none;
}

.sidebar {
  background: var(--surface);
  border-right: 1px solid var(--border);
  padding: 18px 15px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  position: sticky;
  top: 0;
  height: 100vh;
  overflow-y: auto;
  z-index: 45;
  transition: opacity 0.15s ease;
}
.sidebar-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}
.brand-title {
  font-size: 1.04rem;
  font-weight: 750;
  margin: 0 0 4px;
  letter-spacing: -0.015em;
  line-height: 1.28;
}
.brand-sub {
  font-size: 0.8rem;
  color: var(--muted);
  margin: 0;
  line-height: 1.45;
}
.sidebar-close-btn {
  display: none;
  flex: 0 0 auto;
  width: 30px;
  height: 30px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface-2);
  color: var(--text);
  font-size: 1.05rem;
  line-height: 1;
  cursor: pointer;
}
.sidebar-backdrop {
  display: none;
  position: fixed;
  inset: 0;
  background: rgba(4, 8, 14, 0.62);
  backdrop-filter: blur(2px);
  z-index: 40;
}
.sidebar-backdrop.open { display: block; }

.stats-row { display: flex; flex-wrap: wrap; gap: 6px; }
.stat-pill {
  font-size: 0.72rem;
  font-weight: 600;
  padding: 2px 8px;
  border-radius: 999px;
  background: var(--surface-2);
  border: 1px solid var(--border);
  color: var(--muted);
}
.search-wrap { position: relative; }
.search-input {
  width: 100%;
  padding: 8px 30px 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--bg);
  color: var(--text);
  font-size: 0.84rem;
  outline: none;
  transition: border-color 0.15s, box-shadow 0.15s;
}
.search-input:focus {
  border-color: var(--accent);
  box-shadow: 0 0 0 2px var(--accent-soft);
}
.search-count {
  position: absolute;
  right: 8px;
  top: 50%;
  transform: translateY(-50%);
  font-size: 0.7rem;
  color: var(--muted);
  pointer-events: none;
}

.nav-section-label {
  font-size: 0.69rem;
  text-transform: uppercase;
  letter-spacing: 0.08em;
  color: var(--muted);
  margin: 12px 4px 5px;
  font-weight: 700;
}
.nav-list { display: flex; flex-direction: column; gap: 4px; }
.nav-btn {
  width: 100%;
  text-align: left;
  background: transparent;
  border: 1px solid transparent;
  color: var(--text);
  padding: 8px 10px;
  border-radius: 9px;
  cursor: pointer;
  font-size: 0.84rem;
  display: flex;
  flex-direction: column;
  gap: 2px;
  transition: background 0.15s, border-color 0.15s, transform 0.1s;
}
.nav-btn:hover { background: var(--surface-2); }
.nav-btn.active {
  background: var(--accent-soft);
  border-color: color-mix(in srgb, var(--accent) 45%, transparent);
  box-shadow: inset 3px 0 0 var(--accent);
}
.nav-btn-top {
  display: flex;
  align-items: baseline;
  gap: 7px;
  font-weight: 600;
  line-height: 1.32;
}
.nav-num {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.72rem;
  color: var(--accent);
  flex: 0 0 auto;
}
.nav-cat {
  font-size: 0.71rem;
  color: var(--muted);
  display: flex;
  justify-content: space-between;
  gap: 6px;
}
.nav-tools {
  margin-top: auto;
  padding-top: 12px;
  border-top: 1px solid var(--border);
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 6px;
}
.tool-btn {
  padding: 7px 6px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface-2);
  color: var(--text);
  font-size: 0.76rem;
  font-weight: 600;
  cursor: pointer;
  text-align: center;
  white-space: nowrap;
  transition: border-color 0.15s, background 0.15s;
}
.tool-btn:hover { border-color: var(--accent); background: var(--surface-3); }
.tool-btn--primary {
  background: var(--accent-soft);
  border-color: color-mix(in srgb, var(--accent) 45%, transparent);
  color: var(--accent);
}

.main-wrap { display: flex; flex-direction: column; min-width: 0; }
.desktop-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 24px;
  border-bottom: 1px solid var(--border);
  background: color-mix(in srgb, var(--surface) 85%, transparent);
  backdrop-filter: blur(8px);
  position: sticky;
  top: 0;
  z-index: 25;
}
.desktop-bar-left {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.bar-icon-btn {
  padding: 5px 10px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface-2);
  color: var(--text);
  font-size: 0.78rem;
  font-weight: 600;
  cursor: pointer;
  flex: 0 0 auto;
}
.bar-icon-btn:hover { border-color: var(--accent); }
.topbar-mobile {
  display: none;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--border);
  background: var(--surface);
  position: sticky;
  top: 0;
  z-index: 25;
}
.mobile-title {
  font-size: 0.92rem;
  font-weight: 700;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  flex: 1;
}

.main-content {
  width: 100%;
  max-width: 1120px;
  margin: 0 auto;
  padding: 26px 30px 72px;
}

.breadcrumbs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: 0.78rem;
  color: var(--muted);
  margin-bottom: 12px;
}
.crumb-link {
  background: none;
  border: none;
  padding: 0;
  color: var(--accent);
  font-size: inherit;
  cursor: pointer;
}
.crumb-link:hover { text-decoration: underline; }

/* Overview Dashboard */
.hero-card {
  position: relative;
  overflow: hidden;
  border: 1px solid var(--border-strong);
  border-radius: 16px;
  padding: 30px 32px;
  background:
    var(--hero-glow),
    linear-gradient(180deg, var(--surface), color-mix(in srgb, var(--surface) 80%, var(--bg)));
  box-shadow: var(--shadow);
  margin-bottom: 20px;
}
.hero-title {
  font-size: clamp(1.7rem, 3vw, 2.5rem);
  line-height: 1.18;
  margin: 8px 0 10px;
  letter-spacing: -0.025em;
  text-wrap: balance;
}
.hero-sub {
  color: var(--text-dim);
  font-size: 1rem;
  max-width: 72ch;
  margin: 0 0 18px;
}
.hero-actions { display: flex; flex-wrap: wrap; gap: 10px; }
.cta-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 9px 16px;
  border-radius: 9px;
  border: 1px solid var(--accent);
  background: linear-gradient(135deg, var(--accent), var(--accent-2));
  box-shadow: 0 6px 18px color-mix(in srgb, var(--accent) 45%, transparent);
  color: #fff;
  font-size: 0.86rem;
  font-weight: 650;
  cursor: pointer;
  transition: filter 0.15s, transform 0.1s;
}
.cta-btn:hover { filter: brightness(1.08); }
.cta-btn--ghost {
  background: var(--surface-2);
  border-color: var(--border-strong);
  color: var(--text);
}
.cta-btn--ghost:hover { border-color: var(--accent); }

.kpi-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(175px, 1fr));
  gap: 12px;
  margin-bottom: 22px;
}
.kpi-card {
  position: relative;
  overflow: hidden;
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 16px 16px 14px;
  transition: transform 0.14s, box-shadow 0.14s;
}
.kpi-card::before {
  content: "";
  position: absolute;
  inset: 0 0 auto 0;
  height: 3px;
  background: var(--grad-accent);
}
.kpi-card:nth-child(2)::before { background: linear-gradient(90deg, var(--purple), var(--accent-2)); }
.kpi-card:nth-child(3)::before { background: linear-gradient(90deg, var(--good), var(--accent-2)); }
.kpi-card:nth-child(4)::before { background: linear-gradient(90deg, var(--warn), var(--accent)); }
.kpi-card:hover { transform: translateY(-2px); box-shadow: var(--shadow); }
.kpi-label {
  font-size: 0.72rem;
  text-transform: uppercase;
  letter-spacing: 0.06em;
  color: var(--muted);
  font-weight: 700;
  min-height: 2.5em;
  line-height: 1.35;
}
.kpi-val {
  font-size: 1.7rem;
  font-weight: 750;
  letter-spacing: -0.02em;
  margin: 3px 0 2px;
  color: var(--text);
}
.kpi-sub { font-size: 0.77rem; color: var(--muted); }
.mini-bar {
  height: 5px;
  border-radius: 999px;
  background: var(--surface-2);
  overflow: hidden;
  margin-top: 8px;
}
.mini-bar-fill {
  height: 100%;
  border-radius: 999px;
  background: linear-gradient(90deg, var(--accent), var(--good));
}

.coverage-card {
  margin-top: 28px;
  border-top: 1px solid var(--border);
}
.coverage-heading { margin-top: 16px; }
.coverage-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 12px 30px;
}
.coverage-item { min-width: 104px; }
.coverage-value {
  font-size: 0.99rem;
  font-weight: 690;
  letter-spacing: -0.01em;
  color: var(--text);
}
.coverage-label {
  font-size: 0.72rem;
  text-transform: uppercase;
  letter-spacing: 0.06em;
  color: var(--muted);
  font-weight: 700;
}

.section-heading {
  position: relative;
  font-size: 1.28rem;
  font-weight: 720;
  margin: 26px 0 14px;
  letter-spacing: -0.01em;
  padding-bottom: 9px;
  border-bottom: 2px solid var(--border);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.section-heading::after {
  content: "";
  position: absolute;
  left: 0;
  bottom: -2px;
  width: 64px;
  height: 2px;
  background: var(--grad-accent);
}
.synthesis-card {
  background: linear-gradient(120deg, color-mix(in srgb, var(--accent-soft) 55%, var(--surface)), var(--surface) 70%);
  border: 1px solid var(--border);
  border-left: 4px solid var(--accent);
  border-radius: var(--radius);
  padding: 18px 22px;
  margin-bottom: 22px;
}
.synthesis-card p { margin: 0 0 8px; color: var(--text-dim); font-size: 0.95rem; }
.synthesis-card p:last-child { margin-bottom: 0; }

.chapter-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(290px, 1fr));
  gap: 14px;
}
.chapter-card {
  text-align: left;
  width: 100%;
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 16px 18px;
  color: var(--text);
  cursor: pointer;
  display: flex;
  flex-direction: column;
  gap: 8px;
  transition: border-color 0.16s, transform 0.12s, box-shadow 0.16s;
}
.chapter-card:hover {
  border-color: var(--accent);
  transform: translateY(-2px);
  box-shadow: var(--shadow);
}
.chapter-card-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
}
.chapter-num {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.76rem;
  font-weight: 700;
  color: var(--accent);
  background: var(--accent-soft);
  padding: 3px 9px;
  border-radius: 999px;
}
.chapter-card-title {
  font-size: 1.03rem;
  font-weight: 700;
  line-height: 1.3;
  margin: 0;
}
.chapter-card-sum {
  font-size: 0.86rem;
  color: var(--muted);
  margin: 0;
  line-height: 1.5;
  display: -webkit-box;
  -webkit-line-clamp: 3;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.chapter-card-foot {
  margin-top: auto;
  padding-top: 8px;
  border-top: 1px solid var(--border);
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  font-size: 0.75rem;
  color: var(--muted);
  width: 100%;
}

/* Article Layout + Right Rail TOC */
.article-layout {
  display: block;
  max-width: 820px;
  margin: 0 auto;
}
.toc-rail { display: none; }
.toc-box {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 10px 15px;
  margin-bottom: 22px;
}
.toc-box summary {
  cursor: pointer;
  font-size: 0.78rem;
  text-transform: uppercase;
  letter-spacing: 0.06em;
  color: var(--muted);
  font-weight: 700;
}
.toc-list {
  list-style: none;
  margin: 10px 0 2px;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 5px;
}
.toc-list a {
  display: block;
  font-size: 0.83rem;
  color: var(--text-dim);
  padding: 2px 6px;
  border-left: 2px solid transparent;
  border-radius: 0 5px 5px 0;
}
.toc-list a:hover { color: var(--accent); text-decoration: none; }
.toc-list a.active {
  color: var(--accent);
  border-left-color: var(--accent);
  background: var(--accent-soft);
  font-weight: 600;
}
.toc-h3 { padding-left: 12px; opacity: 0.88; font-size: 0.8rem; }

@media (min-width: 1280px) {
  .article-layout.has-toc {
    display: grid;
    grid-template-columns: minmax(0, 820px) 220px;
    gap: 30px;
    max-width: 1070px;
    align-items: start;
  }
  .article-layout.has-toc .toc-box { display: none; }
  .article-layout.has-toc .toc-rail {
    display: block;
    position: sticky;
    top: 64px;
    max-height: calc(100vh - 88px);
    overflow-y: auto;
    padding: 12px 14px;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: var(--radius);
  }
  .toc-rail-title {
    font-size: 0.72rem;
    text-transform: uppercase;
    letter-spacing: 0.07em;
    color: var(--muted);
    font-weight: 700;
    margin: 0 0 8px;
  }
}

.article-header {
  border-bottom: 1px solid var(--border);
  padding-bottom: 18px;
  margin-bottom: 22px;
}
.article-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 7px;
  margin-bottom: 10px;
  font-size: 0.78rem;
  color: var(--muted);
}
.badge {
  display: inline-flex;
  align-items: center;
  padding: 2px 9px;
  border-radius: 999px;
  font-size: 0.73rem;
  font-weight: 650;
  background: var(--accent-soft);
  color: var(--accent);
}
.badge-muted { background: var(--surface-2); color: var(--muted); border: 1px solid var(--border); }
.badge-good { background: var(--good-soft); color: var(--good); }
.badge-warn { background: var(--warn-soft); color: var(--warn); }
.badge-bad { background: var(--bad-soft); color: var(--bad); }
.article-title {
  font-size: clamp(1.65rem, 2.8vw, 2.25rem);
  line-height: 1.22;
  margin: 0 0 10px;
  letter-spacing: -0.02em;
  text-wrap: balance;
}
.article-summary {
  background: linear-gradient(120deg, color-mix(in srgb, var(--accent-soft) 55%, var(--surface)), var(--surface) 72%);
  border: 1px solid var(--border);
  border-left: 4px solid var(--accent);
  padding: 13px 16px;
  border-radius: 0 10px 10px 0;
  color: var(--text-dim);
  font-size: 0.96rem;
  margin-top: 12px;
}
.article-summary-label {
  display: block;
  font-size: 0.7rem;
  text-transform: uppercase;
  letter-spacing: 0.07em;
  color: var(--accent);
  font-weight: 700;
  margin-bottom: 4px;
}

/* Markdown Body & Editorial Blocks */
.md-body { font-size: 1rem; color: var(--text); }
.md-body h1, .md-body h2, .md-body h3, .md-body h4 {
  margin: 1.65em 0 0.6em;
  line-height: 1.3;
  scroll-margin-top: 72px;
  letter-spacing: -0.015em;
}
.md-body h2 {
  display: flex;
  align-items: baseline;
  gap: 10px;
  border-bottom: 2px solid var(--border);
  padding-bottom: 7px;
  font-size: 1.42rem;
}
.h2-num {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.85rem;
  color: #fff;
  background: linear-gradient(135deg, var(--accent), var(--accent-2));
  padding: 2px 8px;
  border-radius: 7px;
  flex: 0 0 auto;
}
.h-anchor {
  margin-left: auto;
  font-size: 0.88rem;
  color: var(--muted);
  opacity: 0;
  transition: opacity 0.15s;
}
.md-body h2:hover .h-anchor, .md-body h3:hover .h-anchor { opacity: 0.9; }
.md-body h3 { font-size: 1.12rem; color: var(--text); }
.md-body p { margin: 0 0 1.05em; max-width: 74ch; }
.md-body ul, .md-body ol { margin: 0 0 1.05em; padding-left: 1.45em; max-width: 74ch; }
.md-body ul ul, .md-body ol ol, .md-body ul ol, .md-body ol ul { margin: 0.35em 0 0.35em; }
.md-body li { margin-bottom: 0.38em; }
.md-body ul.task-list { list-style: none; padding-left: 0.4em; }
.md-body li.task-item { display: flex; align-items: flex-start; gap: 8px; }
.task-box {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 17px;
  height: 17px;
  margin-top: 4px;
  border-radius: 5px;
  border: 1px solid var(--border-strong);
  background: var(--surface-2);
  font-size: 0.72rem;
  flex: 0 0 auto;
}
.task-box.checked { background: var(--good-soft); border-color: var(--good); color: var(--good); font-weight: 700; }

.md-body blockquote {
  margin: 1.15em 0;
  padding: 11px 16px;
  border-left: 3px solid var(--border-strong);
  background: var(--surface);
  border-radius: 0 10px 10px 0;
  color: var(--text-dim);
}
.callout {
  margin: 1.2em 0;
  padding: 12px 16px;
  border: 1px solid var(--border);
  border-left: 4.5px solid var(--accent);
  border-radius: 10px;
  background: var(--surface);
}
.callout--note { border-left-color: var(--accent); background: color-mix(in srgb, var(--accent-soft) 65%, var(--surface)); }
.callout--tip { border-left-color: var(--good); background: color-mix(in srgb, var(--good-soft) 65%, var(--surface)); }
.callout--important { border-left-color: var(--purple); background: color-mix(in srgb, var(--purple-soft) 65%, var(--surface)); }
.callout--warning { border-left-color: var(--warn); background: color-mix(in srgb, var(--warn-soft) 65%, var(--surface)); }
.callout--caution { border-left-color: var(--bad); background: color-mix(in srgb, var(--bad-soft) 65%, var(--surface)); }
.callout-head {
  display: flex;
  align-items: center;
  gap: 7px;
  font-size: 0.78rem;
  font-weight: 750;
  text-transform: uppercase;
  letter-spacing: 0.06em;
  margin-bottom: 5px;
}
.callout--note .callout-head { color: var(--accent); }
.callout--tip .callout-head { color: var(--good); }
.callout--important .callout-head { color: var(--purple); }
.callout--warning .callout-head { color: var(--warn); }
.callout--caution .callout-head { color: var(--bad); }
.callout-body { font-size: 0.94rem; color: var(--text-dim); }
.callout-body p:last-child { margin-bottom: 0; }

.md-body code {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.87em;
  background: var(--surface-2);
  padding: 2px 5px;
  border-radius: 5px;
}
.md-body pre {
  background: var(--code-bg);
  border: 1px solid var(--border);
  border-radius: 10px;
  overflow: hidden;
  margin: 1.2em 0;
}
.code-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 12px;
  background: var(--surface-2);
  border-bottom: 1px solid var(--border);
  font-size: 0.75rem;
  color: var(--muted);
}
.code-meta { display: inline-flex; align-items: center; gap: 8px; font-weight: 600; }
.code-lines { font-size: 0.7rem; opacity: 0.8; }
.copy-btn {
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--text);
  border-radius: 6px;
  padding: 2px 9px;
  font-size: 0.73rem;
  font-weight: 600;
  cursor: pointer;
}
.copy-btn:hover { border-color: var(--accent); }
.md-body pre code {
  display: block;
  background: transparent;
  padding: 13px 15px;
  overflow-x: auto;
  line-height: 1.52;
}

.table-wrap {
  width: 100%;
  overflow-x: auto;
  -webkit-overflow-scrolling: touch;
  margin: 1.25em 0;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--surface);
}
.md-body table {
  width: 100%;
  border-collapse: collapse;
  font-size: 0.89rem;
  min-width: 440px;
}
.md-body th, .md-body td {
  padding: 9px 12px;
  border-bottom: 1px solid var(--border);
  text-align: left;
  vertical-align: top;
}
.md-body th {
  background: var(--surface-2);
  font-weight: 680;
  white-space: nowrap;
}
.md-body tbody tr:nth-child(even) { background: color-mix(in srgb, var(--surface-2) 38%, transparent); }
.md-body tbody tr:last-child td { border-bottom: none; }
.md-body img { max-width: 100%; border-radius: 8px; border: 1px solid var(--border); }
.md-body hr { border: none; border-top: 1px solid var(--border); margin: 1.9em 0; }

.cite-pill {
  display: inline-flex;
  align-items: center;
  padding: 0 5px;
  margin: 0 1px;
  border-radius: 5px;
  font-size: 0.74rem;
  font-weight: 650;
  background: var(--accent-soft);
  color: var(--accent);
  border: 1px solid color-mix(in srgb, var(--accent) 32%, transparent);
  cursor: pointer;
  vertical-align: super;
  line-height: 1.3;
}
.cite-pill:hover { background: var(--accent); color: #fff; text-decoration: none; }

.cite-popover {
  position: fixed;
  z-index: 70;
  max-width: 340px;
  background: var(--surface);
  border: 1px solid var(--border-strong);
  border-radius: 10px;
  padding: 10px 12px;
  box-shadow: var(--shadow);
  pointer-events: none;
  font-size: 0.8rem;
}
.cite-popover[hidden] { display: none !important; }
.cite-pop-head { display: flex; align-items: center; gap: 6px; margin-bottom: 4px; }
.cite-pop-title { font-weight: 700; color: var(--text); line-height: 1.3; margin-bottom: 4px; }
.cite-pop-snip { color: var(--muted); font-size: 0.76rem; line-height: 1.4; }

/* Benchmarks */
.bench-section { margin-top: 30px; display: flex; flex-direction: column; gap: 16px; }
.bench-card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 16px 18px;
  box-shadow: var(--shadow);
}
.bench-head { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 14px; }
.bench-title { font-size: 1.02rem; font-weight: 720; margin: 0; }
.bench-bars { display: flex; flex-direction: column; gap: 10px; }
.bench-row { display: grid; grid-template-columns: minmax(120px, 210px) minmax(0, 1fr) auto; align-items: center; gap: 10px; }
.bench-label { font-size: 0.85rem; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.bench-track { height: 14px; background: var(--surface-2); border-radius: 999px; overflow: hidden; border: 1px solid var(--border); }
.bench-fill { height: 100%; border-radius: 999px; background: linear-gradient(90deg, var(--accent), var(--purple)); transition: width 0.35s ease; }
.bench-row.best .bench-fill { background: linear-gradient(90deg, var(--good), #22d3ee); }
.bench-val { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 0.83rem; font-weight: 650; }
.bench-notes { font-size: 0.78rem; color: var(--muted); margin: -5px 0 4px 2px; }

/* References & Appendix */
.timeline-section { margin-top: 30px; }
.timeline-heading {
  font-size: 0.78rem;
  font-weight: 750;
  text-transform: uppercase;
  letter-spacing: 0.09em;
  color: var(--muted);
  margin: 0 0 14px;
}
.timeline-list {
  list-style: none;
  margin: 0;
  padding: 0 0 0 22px;
  position: relative;
}
.timeline-list::before {
  content: "";
  position: absolute;
  left: 7px;
  top: 8px;
  bottom: 8px;
  width: 2px;
  border-radius: 2px;
  background: linear-gradient(var(--accent), var(--border));
}
.timeline-item { position: relative; padding: 0 0 20px 6px; }
.timeline-item:last-child { padding-bottom: 4px; }
.timeline-dot {
  position: absolute;
  left: -20px;
  top: 5px;
  width: 12px;
  height: 12px;
  border-radius: 50%;
  background: var(--surface);
  border: 2.5px solid var(--accent);
}
.timeline-date {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.74rem;
  font-weight: 700;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--accent);
}
.timeline-title { font-size: 0.98rem; font-weight: 650; color: var(--text); margin-top: 2px; }
.timeline-desc { font-size: 0.9rem; color: var(--text-dim); line-height: 1.55; margin-top: 3px; }
.timeline-refs { margin-top: 5px; display: flex; gap: 5px; flex-wrap: wrap; }

.refs-section { margin-top: 34px; padding-top: 22px; border-top: 1px solid var(--border); }
.filter-tabs { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 16px; }
.filter-tab {
  padding: 6px 12px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--muted);
  font-size: 0.8rem;
  font-weight: 600;
  cursor: pointer;
}
.filter-tab.active {
  background: var(--accent-soft);
  border-color: color-mix(in srgb, var(--accent) 45%, transparent);
  color: var(--accent);
}
.ref-item {
  display: flex;
  gap: 12px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  background: var(--surface);
  border-radius: 10px;
  margin-bottom: 9px;
  transition: border-color 0.25s, box-shadow 0.25s;
}
.ref-item.highlight { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
.ref-id {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-weight: 700;
  color: var(--accent);
  min-width: 36px;
}
.ref-title-row { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; font-weight: 600; }
.ref-meta { font-size: 0.78rem; color: var(--muted); margin-top: 3px; word-break: break-word; }
.ref-backlinks { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 6px; }
.backlink-btn {
  padding: 2px 8px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--surface-2);
  color: var(--text-dim);
  font-size: 0.72rem;
  cursor: pointer;
}
.backlink-btn:hover { border-color: var(--accent); color: var(--accent); }

.pager {
  display: grid;
  grid-template-columns: 1fr auto 1fr;
  align-items: stretch;
  gap: 10px;
  margin-top: 36px;
  padding-top: 20px;
  border-top: 1px solid var(--border);
}
.pager-btn {
  background: var(--surface);
  border: 1px solid var(--border);
  color: var(--text);
  padding: 10px 14px;
  border-radius: 10px;
  cursor: pointer;
  font-size: 0.85rem;
  display: flex;
  flex-direction: column;
  gap: 2px;
  text-align: left;
}
.pager-btn:hover { border-color: var(--accent); }
.pager-btn--next { text-align: right; align-items: flex-end; }
.pager-btn--home { text-align: center; justify-content: center; align-items: center; font-weight: 650; }
.pager-dir { font-size: 0.71rem; color: var(--muted); text-transform: uppercase; letter-spacing: 0.05em; }

.goal-card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 18px 20px;
  margin-bottom: 16px;
}
.brief-objective {
  margin: 6px 0 12px;
  font-size: 0.96rem;
  line-height: 1.55;
  color: var(--text);
}
.brief-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  gap: 10px;
  margin: 10px 0 14px;
}
.brief-box {
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: 10px;
  padding: 10px 12px;
}
.brief-section-label {
  font-size: 0.72rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.05em;
  color: var(--muted);
  margin-bottom: 6px;
}
.brief-list {
  margin: 0;
  padding-left: 16px;
  font-size: 0.84rem;
  line-height: 1.45;
  color: var(--text-dim);
}
.brief-list li + li { margin-top: 4px; }
.brief-history {
  margin: 8px 0 12px;
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: 10px;
  padding: 8px 12px;
  font-size: 0.84rem;
}
.brief-history summary {
  cursor: pointer;
  font-weight: 600;
  color: var(--text-dim);
}
.brief-history-body {
  margin-top: 8px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  color: var(--text-dim);
}
.step-row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 9px 0;
  border-bottom: 1px solid var(--border);
  font-size: 0.88rem;
}
.step-row:last-child { border-bottom: none; }
.step-phase { font-size: 0.72rem; font-weight: 700; letter-spacing: 0.12em; text-transform: uppercase; color: var(--accent); margin: 14px 0 6px; }
.exp-list { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 10px; }
.exp-chip {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.74rem;
  padding: 3px 8px;
  border-radius: 6px;
  background: var(--surface-2);
  border: 1px solid var(--border);
  color: var(--text-dim);
}

/* Verified Concepts (In-Research RAG) */
.concept-export-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  margin-bottom: 16px;
}
.concept-export-status {
  font-size: 0.84rem;
  color: var(--muted);
}
.concept-export-status.is-ok { color: var(--good); font-weight: 600; }
.concept-export-status.is-err { color: var(--bad); font-weight: 600; }
.concept-card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 18px 20px;
  margin-bottom: 14px;
  box-shadow: var(--shadow);
}
.concept-head {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 8px;
}
.concept-title {
  margin: 0;
  font-size: 1.08rem;
  font-weight: 720;
  color: var(--text);
}
.concept-aliases {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 10px;
}
.concept-alias {
  font-size: 0.74rem;
  padding: 2px 8px;
  border-radius: 999px;
  background: var(--surface-2);
  border: 1px solid var(--border);
  color: var(--text-dim);
}
.concept-def {
  margin: 0 0 10px;
  font-size: 0.94rem;
  color: var(--text);
}
.concept-facts {
  margin: 8px 0 10px;
  padding-left: 18px;
  font-size: 0.88rem;
  color: var(--text-dim);
}
.concept-facts li + li { margin-top: 4px; }
.concept-sources {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 10px;
  font-size: 0.8rem;
  color: var(--muted);
}

.concepts-toolbar {
  display: flex;
  gap: 10px;
  align-items: center;
  margin: 18px 0 6px;
}
.concepts-search-input { flex: 1; min-width: 0; font-size: 1rem; }
.concepts-count {
  margin: 12px 0 10px;
  font-size: 0.85rem;
  color: var(--muted);
  font-weight: 650;
}
.concepts-jump {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin: 0 0 18px;
}
.concept-jump-chip {
  min-width: 34px;
  padding: 5px 9px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--text-dim);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.8rem;
  font-weight: 700;
  cursor: pointer;
}
.concept-jump-chip:hover { border-color: var(--accent); color: var(--accent); }
.concepts-group { margin-bottom: 8px; }
.concepts-group-heading {
  display: flex;
  align-items: baseline;
  gap: 10px;
  margin: 26px 0 12px;
  padding-bottom: 8px;
  border-bottom: 1px solid var(--border);
}
.concepts-group-letter {
  font-size: 1.35rem;
  font-weight: 780;
  letter-spacing: -0.02em;
  color: var(--accent);
}
.concepts-group-count {
  font-size: 0.74rem;
  font-weight: 700;
  color: var(--muted);
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: 999px;
  padding: 1px 8px;
}
.concepts-empty {
  border: 1px dashed var(--border-strong);
  border-radius: var(--radius);
  padding: 26px 20px;
  text-align: center;
  color: var(--muted);
}
.concepts-empty p { margin: 0 0 14px; }
.concept-card { transition: border-color 0.15s ease; }
.concept-card:hover { border-color: var(--border-strong); }
.concept-title { letter-spacing: -0.015em; }
.concept-card--highlight { border-color: var(--accent) !important; box-shadow: 0 0 0 2px var(--accent-soft); }

.concept-map-card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 18px 20px 14px;
  margin-bottom: 22px;
}
.concept-map-title { font-size: 1.05rem; margin: 0 0 4px; letter-spacing: -0.015em; }
.concept-map-sub { color: var(--muted); font-size: 0.85rem; margin: 0 0 10px; }
.concept-map-svg { width: 100%; height: auto; display: block; }
.concept-map-node { cursor: pointer; outline: none; }
.concept-map-node circle { fill: var(--surface); stroke: var(--accent); stroke-width: 1.6; }
.concept-map-node:hover circle, .concept-map-node:focus circle { stroke-width: 2.6; }
.concept-map-node--hub circle { fill: var(--accent); }
.concept-map-node text { fill: var(--text); font-size: 12.5px; font-weight: 600; pointer-events: none; }
.concept-map-node--hub text { fill: #ffffff; }
.concept-map-edge { stroke-width: 1.6; }
.concept-map-edge-mention { stroke: var(--accent); }
.concept-map-edge-shared { stroke: var(--muted); stroke-dasharray: 5 4; }
.concept-map-edge-category { stroke: var(--border-strong); stroke-dasharray: 2 4; }
.concept-map-legend {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 18px;
  border-top: 1px solid var(--border);
  padding-top: 10px;
  margin-top: 6px;
  font-size: 0.78rem;
  color: var(--muted);
}
.legend-line { display: inline-block; width: 26px; border-top: 2px solid var(--accent); vertical-align: middle; margin-right: 6px; }
.legend-line-shared { border-top-style: dashed; border-top-color: var(--muted); }
.legend-line-category { border-top-style: dotted; border-top-color: var(--border-strong); }

.print-all-container { display: none; }
.print-chapter { margin-bottom: 28px; padding-bottom: 24px; }

@media (max-width: 960px) {
  .app-shell, .app-shell.sidebar-collapsed { grid-template-columns: 1fr; }
  .sidebar, .app-shell.sidebar-collapsed .sidebar {
    position: fixed;
    left: 0;
    top: 0;
    bottom: 0;
    width: 288px;
    padding: 18px 15px;
    border-right: 1px solid var(--border);
    z-index: 50;
    opacity: 1;
    pointer-events: auto;
    transform: translateX(-105%);
    transition: transform 0.2s ease;
  }
  .sidebar.open { transform: translateX(0); box-shadow: var(--shadow); }
  .sidebar-close-btn { display: inline-flex; align-items: center; justify-content: center; }
  .desktop-bar { display: none; }
  .topbar-mobile { display: flex; }
  .main-content { padding: 18px 15px 56px; }
  .hero-card { padding: 20px 18px; }
  .pager { grid-template-columns: 1fr; }
  .pager-btn--next { text-align: left; align-items: flex-start; }
  .bench-row { grid-template-columns: 1fr; gap: 4px; }
}
/* Editorial pass: magazine-style hero, pop-coral accents, restrained stat chips. */
:root { --bg: #070a0f; --surface: #0e1319; --surface-2: #141b24; --surface-3: #1a222d; }
.hero-card { background: radial-gradient(560px circle at 100% -10%, color-mix(in srgb, var(--pop) 20%, transparent), transparent 55%), var(--hero-glow), linear-gradient(180deg, var(--surface), var(--surface-2)); }
.hero-card .badge { border-radius: 999px; padding: 7px 16px; letter-spacing: 0.14em; font-size: 0.7rem; font-weight: 750; text-transform: uppercase; }
.hero-kicker { background: var(--warn-soft) !important; color: var(--warn) !important; border: 1px solid color-mix(in srgb, var(--warn) 45%, transparent); }
.hero-kicker::before { content: ""; display: inline-block; width: 8px; height: 8px; border-radius: 50%; background: var(--warn); margin-right: 8px; vertical-align: 1px; }
.hero-title { font-size: clamp(2.1rem, 4.2vw, 3.3rem); letter-spacing: -0.035em; line-height: 1.06; }
.hero-sub { font-size: 1.08rem; color: var(--text-dim); max-width: 62ch; }
.cta-btn { border-radius: 999px; padding: 12px 22px; font-size: 0.95rem; font-weight: 650; }
.cta-btn:not(.cta-btn--ghost) { background: linear-gradient(135deg, var(--pop), var(--pop-2)); border-color: transparent; box-shadow: 0 12px 30px color-mix(in srgb, var(--pop) 45%, transparent); }
.kpi-card { border-radius: 20px; }
.kpi-card::before { display: none; }
.kpi-val { font-size: 2rem; font-weight: 800; letter-spacing: -0.03em; }
.kpi-label { letter-spacing: 0.14em; }
.section-heading::after { background: linear-gradient(90deg, var(--pop), var(--pop-2)); }
.synthesis-card { border-left-color: var(--pop); }
.chapter-card { overflow: hidden; }
.chapter-card > * { position: relative; z-index: 1; }
.chapter-watermark { position: absolute; z-index: 0; right: 10px; top: 50%; transform: translateY(-50%); font-size: 5.2rem; font-weight: 800; line-height: 1; letter-spacing: -0.04em; color: transparent; -webkit-text-stroke: 1.5px var(--border-strong); opacity: 0.3; pointer-events: none; }
.chapter-num { background: var(--pop-soft); color: var(--pop); }
.md-body .h2-num { background: linear-gradient(135deg, var(--pop), var(--pop-2)); }
.nav-btn.active { box-shadow: inset 3px 0 0 var(--pop); }

/* Editorial pass 2: color-coded chapter cards + closing takeaway block. */
.chapter-card { position: relative; }
.chapter-card::before { content: ""; position: absolute; top: 0; left: 0; right: 0; height: 3px; background: var(--card-accent, var(--pop)); }
.chapter-card--t1 { --card-accent: var(--warn); }
.chapter-card--t2 { --card-accent: var(--pop); }
.chapter-card--t3 { --card-accent: var(--good); }
.chapter-card--t4 { --card-accent: var(--purple); }
.chapter-card .chapter-num { background: color-mix(in srgb, var(--card-accent) 14%, transparent); color: var(--card-accent); }
.chapter-cat { background: transparent !important; border: none !important; color: var(--card-accent); font-size: 0.7rem; font-weight: 750; letter-spacing: 0.14em; text-transform: uppercase; padding: 0; }
.chapter-card-title { font-size: 1.18rem; }
.section-kicker { color: var(--warn); font-size: 0.74rem; font-weight: 800; letter-spacing: 0.18em; text-transform: uppercase; margin-bottom: 2px; }
.closing-card { margin-top: 34px; border-radius: 22px; padding: 30px 34px; background: linear-gradient(120deg, var(--pop), var(--pop-2) 45%, var(--warn)); color: #221106; }
.closing-kicker { font-size: 0.72rem; font-weight: 800; letter-spacing: 0.2em; text-transform: uppercase; color: rgba(34, 17, 6, 0.62); margin-bottom: 10px; }
.closing-statement { font-size: clamp(1.35rem, 2.4vw, 1.9rem); font-weight: 800; line-height: 1.28; letter-spacing: -0.015em; margin: 0 0 12px; text-wrap: balance; }
.closing-statement p { margin: 0 0 10px; }
.closing-body p { margin: 8px 0 0; font-size: 1rem; line-height: 1.6; color: rgba(34, 17, 6, 0.85); }
.closing-body p:first-child { margin-top: 0; }

@media print {
  @page {
    margin: 2.1cm 1.9cm 2.4cm 1.9cm;
    @bottom-left { content: string(doctitle); font-family: Georgia, "Times New Roman", serif; font-size: 9pt; color: #777; }
    @bottom-right { content: "Page " counter(page) " of " counter(pages); font-family: Georgia, "Times New Roman", serif; font-size: 9pt; color: #777; }
  }
  :root, html[data-theme="dark"], html[data-theme="light"] {
    --bg: #ffffff;
    --surface: #ffffff;
    --surface-2: #f4f4f1;
    --surface-3: #eceee9;
    --border: #d9d9d2;
    --border-strong: #b9b9ae;
    --text: #17171a;
    --text-dim: #333338;
    --muted: #6a6a72;
    --accent: #1d4ed8;
    --accent-2: #0369a1;
    --accent-soft: #e8effc;
    --good: #15803d;
    --good-soft: #e5f4ea;
    --warn: #b45309;
    --warn-soft: #fdf3e3;
    --bad: #b91c1c;
    --bad-soft: #fdecec;
    --purple: #6d28d9;
    --purple-soft: #f1eafd;
    --code-bg: #f6f6f3;
    --shadow: none;
  }
  .sidebar, .sidebar-backdrop, .desktop-bar, .topbar-mobile, .pager, .copy-btn, .code-head, .read-progress, .cite-popover, .hero-actions, .filter-tabs, .concept-export-bar, .toc-box, .toc-rail, .breadcrumbs, .kpi-grid, .mini-bar, .backlink-btn, .ref-backlinks, .h-anchor, .concepts-toolbar, .concepts-jump, .concepts-count, .concept-map-card, .chapter-watermark, .closing-card, .section-kicker { display: none !important; }
  .app-shell { display: block !important; }
  .main-content { max-width: 100%; padding: 0; }
  html, body { background: #fff !important; color: #111 !important; }
  body { font-family: Georgia, "Times New Roman", serif; }
  .md-body { font-family: Georgia, "Times New Roman", serif; font-size: 11.5pt; line-height: 1.62; color: #17171a; }
  .md-body h1, .md-body h2, .md-body h3, .md-body h4, .article-title, .bench-title, .print-cover-kicker, .print-abstract h2, .print-toc-title, .print-chapter-kicker { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; }
  .hero-card, .kpi-card, .synthesis-card, .chapter-card, .article-summary, .callout, .bench-card, .ref-item, .goal-card, .concept-card, .table-wrap, pre {
    background: #fff !important;
    color: #111 !important;
    border-color: #cbd5e1 !important;
    box-shadow: none !important;
  }
  .h2-num { background: none !important; color: #1d4ed8 !important; }
  .cite-pill { background: none !important; border: none !important; color: #1d4ed8 !important; font-size: 0.85em; padding: 0; }
  .ref-item .badge { display: none; }
  .md-body pre, .table-wrap, .callout, .bench-card, .ref-item, .concept-card, .timeline-item, .md-body img { break-inside: avoid; }
  .md-body h2, .md-body h3, .md-body h4, .article-title, .print-chapter-title { break-after: avoid; }
  .bench-fill, .bench-track, .callout, .article-summary, .synthesis-card, .timeline-dot { -webkit-print-color-adjust: exact; print-color-adjust: exact; }
  .print-cover { padding-top: 15vh; page-break-after: always; }
  .print-cover-kicker { font-size: 10pt; letter-spacing: 0.22em; text-transform: uppercase; color: #1d4ed8; font-weight: 700; margin-bottom: 14pt; }
  .print-cover-title { font-family: Georgia, "Times New Roman", serif; font-size: 30pt; line-height: 1.22; margin: 0 0 10pt; string-set: doctitle content(text); }
  .print-cover-sub { font-size: 14pt; color: #444; margin: 0 0 18pt; }
  .print-cover-rule { width: 72pt; height: 3pt; background: #1d4ed8; margin: 0 0 22pt; }
  .print-abstract { border-left: 3pt solid #1d4ed8; padding-left: 14pt; max-width: 94%; }
  .print-abstract h2 { font-size: 11pt; text-transform: uppercase; letter-spacing: 0.09em; margin: 0 0 8pt; }
  .print-abstract p { font-family: Georgia, "Times New Roman", serif; font-size: 11pt; line-height: 1.6; margin: 0 0 8pt; }
  .print-toc { page-break-after: always; padding-top: 5vh; }
  .print-toc-title { font-size: 16pt; margin: 0 0 18pt; border-bottom: 1.5pt solid #17171a; padding-bottom: 8pt; }
  .print-toc-list { list-style: none; margin: 0; padding: 0; font-family: Georgia, "Times New Roman", serif; font-size: 12pt; }
  .print-toc-list li { margin: 0 0 9pt; border-bottom: 1pt dotted #bbb; padding-bottom: 9pt; }
  .print-toc-list a { color: #17171a; text-decoration: none; }
  .print-toc-list a::after { content: target-counter(attr(href), page); float: right; color: #666; }
  .print-toc-num { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; color: #1d4ed8; font-weight: 700; margin-right: 6pt; }
  .print-chapter { page-break-before: always; margin-bottom: 0; padding-bottom: 0; }
  .print-chapter-kicker { font-size: 9.5pt; letter-spacing: 0.16em; text-transform: uppercase; color: #1d4ed8; font-weight: 700; margin-bottom: 8pt; }
  .print-chapter-title { font-family: Georgia, "Times New Roman", serif; font-size: 21pt; line-height: 1.28; margin: 0 0 14pt; }
  .print-appendix h1 { font-family: Georgia, "Times New Roman", serif; font-size: 19pt; margin: 0 0 16pt; }
  body.print-full-report #main { display: none !important; }
  body.print-full-report .print-all-container { display: block !important; }
}
</style>
</head>
<body>
<div id="read-progress" class="read-progress" aria-hidden="true"></div>
<div id="sidebar-backdrop" class="sidebar-backdrop" aria-hidden="true"></div>
<div id="app-shell" class="app-shell">
  <aside id="sidebar" class="sidebar">
    <div class="sidebar-head">
      <div style="min-width:0;">
        <h1 id="portal-title" class="brand-title">__PORTAL_TITLE__</h1>
        <p id="portal-sub" class="brand-sub"></p>
      </div>
      <button id="sidebar-close-btn" type="button" class="sidebar-close-btn" aria-label="Close navigation">&times;</button>
    </div>
    <div id="portal-stats" class="stats-row"></div>
    <div class="search-wrap">
      <input id="search-input" class="search-input" type="search" placeholder="Search chapters &amp; sources...">
      <span id="search-count" class="search-count"></span>
    </div>
    <div id="nav-container"></div>
    <div class="nav-tools">
      <button id="theme-btn" type="button" class="tool-btn">Theme</button>
      <button id="print-btn" type="button" class="tool-btn">Print</button>
      <button id="print-all-btn" type="button" class="tool-btn tool-btn--primary">Full PDF</button>
    </div>
  </aside>
  <div class="main-wrap">
    <div class="desktop-bar">
      <div class="desktop-bar-left">
        <button id="sidebar-toggle-btn" type="button" class="bar-icon-btn" aria-label="Toggle sidebar">☰ Contents</button>
        <span id="desktop-crumb" class="brand-sub" style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis;"></span>
      </div>
      <button id="desktop-theme-btn" type="button" class="bar-icon-btn">Theme</button>
    </div>
    <div class="topbar-mobile">
      <button id="menu-btn" type="button" class="bar-icon-btn">☰ Menu</button>
      <strong id="mobile-title" class="mobile-title">__PORTAL_TITLE__</strong>
      <button id="mobile-theme-btn" type="button" class="bar-icon-btn">Theme</button>
    </div>
    <main id="main" class="main-content"></main>
    <section id="print-all-container" class="print-all-container main-content"></section>
  </div>
</div>
<div id="cite-popover" class="cite-popover" hidden></div>

<script id="research-state" type="application/json">__RESEARCH_STATE_JSON__</script>
<script>
(function () {
  "use strict";
  const rawEl = document.getElementById("research-state");
  let state = { portal_title: "Deep Research Report", goals: [], articles: [], sources: [], concepts: [] };
  try {
    state = JSON.parse(rawEl ? rawEl.textContent : "{}") || state;
  } catch (e) {}

  const articles = (Array.isArray(state.articles) ? state.articles : []).slice().sort((a, b) => (Number(a.order) || 0) - (Number(b.order) || 0));
  const sources = Array.isArray(state.sources) ? state.sources : [];
  const concepts = Array.isArray(state.concepts) ? state.concepts : [];
  const goals = Array.isArray(state.goals) ? state.goals : [];
  const sourceById = new Map(sources.map((s) => [Number(s.id), s]));

  let activeView = articles.length >= 2
    ? { type: "overview" }
    : (articles.length === 1 ? { type: "article", slug: articles[0].slug } : { type: "plan" });
  let pendingRestoreScrollY = 0;

  // Persist the reading position per artifact so an iframe reload (e.g. after
  // the researcher publishes or edits a chapter) returns to the same view.
  const VIEW_STORAGE_PREFIX = "deep_research_view:";
  function viewStorageKey() {
    try { return VIEW_STORAGE_PREFIX + ((window.location && window.location.pathname) || "/"); }
    catch (e) { return VIEW_STORAGE_PREFIX + "/"; }
  }
  function saveViewState(scrollYOverride) {
    try {
      const y = typeof scrollYOverride === "number" ? scrollYOverride : Math.round(window.scrollY || 0);
      localStorage.setItem(viewStorageKey(), JSON.stringify({
        type: activeView.type,
        slug: activeView.slug || "",
        scrollY: y,
      }));
    } catch (e) {}
  }
  function loadSavedView() {
    try {
      const raw = localStorage.getItem(viewStorageKey());
      if (!raw) return null;
      const v = JSON.parse(raw);
      if (!v || typeof v.type !== "string") return null;
      return v;
    } catch (e) { return null; }
  }
  function savedViewIsValid(v) {
    if (v.type === "article") return articles.some((a) => a.slug === v.slug);
    if (v.type === "overview") return articles.length >= 1;
    if (v.type === "concepts") return concepts.length > 0;
    return v.type === "sources" || v.type === "plan";
  }
  let viewSaveTimer = null;
  function scheduleViewSave() {
    try {
      if (viewSaveTimer !== null && typeof clearTimeout === "function") clearTimeout(viewSaveTimer);
      viewSaveTimer = setTimeout(() => { viewSaveTimer = null; saveViewState(); }, 250);
    } catch (e) {}
  }
  const savedView = loadSavedView();
  if (savedView && savedViewIsValid(savedView)) {
    activeView = savedView.type === "article"
      ? { type: "article", slug: savedView.slug }
      : { type: savedView.type };
    if (savedView.scrollY > 0) pendingRestoreScrollY = Number(savedView.scrollY) || 0;
  }
  let searchQuery = "";
  let conceptsLocalQuery = "";
  let sourceFilter = "all";
  let tocObserver = null;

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

  function pad2(n) {
    return n < 10 ? "0" + n : String(n);
  }

  function wordCountOf(text) {
    const t = String(text || "").trim();
    return t ? t.split(/\s+/).filter(Boolean).length : 0;
  }

  function readMins(words) {
    return Math.max(1, Math.round((Number(words) || 0) / 220));
  }

  function fmtElapsed(ms) {
    const sec = Math.max(0, Math.round((Number(ms) || 0) / 1000));
    if (sec < 60) return sec + "s";
    const m = Math.floor(sec / 60);
    const s = sec % 60;
    if (m < 60) return m + "m" + (s ? " " + s + "s" : "");
    const h = Math.floor(m / 60);
    return h + "h " + (m % 60) + "m";
  }

  function fmtInt(n) {
    const v = Math.round(Math.abs(Number(n) || 0));
    return String(v).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  }

  function domainOf(src) {
    if (src && src.domain) return src.domain;
    try { return new URL(src.url).hostname; } catch (e) { return ""; }
  }

  function renderInline(raw) {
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
    out = out.replace(/~~([^~]+)~~/g, "<del>$1</del>");
    out = out.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
    out = out.replace(/\*([^*]+)\*/g, "<em>$1</em>");
    out = out.replace(/\[(\d+(?:\s*,\s*\d+)*)\]/g, function (_, grp) {
      const nums = grp.split(",").map((x) => parseInt(x.trim(), 10));
      if (!nums.length || nums.some((n) => !Number.isFinite(n) || n <= 0 || !sourceById.has(n))) {
        return "[" + grp + "]";
      }
      return nums.map((n) => {
        const src = sourceById.get(n);
        const title = esc((src.title || src.url) + " — " + src.url);
        return '<a class="cite-pill" href="#src-' + n + '" data-cite="' + n + '" title="' + title + '">[' + n + "]</a>";
      }).join("");
    });
    out = out.replace(/\u0000CODE(\d+)\u0000/g, function (_, idx) {
      return codeTokens[Number(idx)] || "";
    });
    return out;
  }

  function calloutIconSVG(kind) {
    if (kind === "tip") return '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><path d="M9 18h6M10 22h4M12 2a7 7 0 0 0-4 12.7c.7.5 1 1.3 1 2.3h6c0-1 .3-1.8 1-2.3A7 7 0 0 0 12 2z"/></svg>';
    if (kind === "warning" || kind === "caution") return '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg>';
    if (kind === "important") return '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/></svg>';
    return '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><circle cx="12" cy="12" r="10"/><line x1="12" y1="16" x2="12" y2="12"/><line x1="12" y1="8" x2="12.01" y2="8"/></svg>';
  }

  function parseListBlock(lines, startIdx) {
    let i = startIdx;
    const baseIndent = lines[i].match(/^(\s*)/)[1].length;
    const ordered = /^\s*\d+\.\s+/.test(lines[i]);
    const itemRe = ordered ? /^\s*\d+\.\s+(.*)$/ : /^\s*[-*]\s+(.*)$/;
    const items = [];
    let isTaskList = false;

    while (i < lines.length) {
      if (!lines[i].trim()) break;
      const indent = lines[i].match(/^(\s*)/)[1].length;
      if (indent < baseIndent) break;
      if (indent > baseIndent) {
        if (items.length) {
          const sub = parseListBlock(lines, i);
          if (sub.html) {
            items[items.length - 1] += sub.html;
            i = sub.nextIdx;
            continue;
          }
        }
        break;
      }
      const sameOrd = /^\s*\d+\.\s+/.test(lines[i]);
      if (sameOrd !== ordered) break;
      const m = lines[i].match(itemRe);
      if (!m) break;
      let text = m[1];
      const taskM = !ordered ? text.match(/^\[(x|X| )\]\s+(.*)$/) : null;
      if (taskM) {
        isTaskList = true;
        const checked = taskM[1].toLowerCase() === "x";
        items.push('<li class="task-item"><span class="task-box' + (checked ? " checked" : "") + '">' + (checked ? "✓" : "") + '</span><span>' + renderInline(taskM[2]) + "</span></li>");
      } else {
        items.push("<li>" + renderInline(text) + "</li>");
      }
      i++;
    }
    const tag = ordered ? "ol" : "ul";
    const cls = isTaskList ? ' class="task-list"' : "";
    return { html: items.length ? "<" + tag + cls + ">" + items.join("") + "</" + tag + ">" : "", nextIdx: i };
  }

  function renderMarkdown(md) {
    const lines = String(md || "").replace(/\r\n/g, "\n").split("\n");
    const headings = [];
    const blocks = [];
    let h2Count = 0;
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
          '<pre><div class="code-head"><span class="code-meta"><span>' + esc(lang) + '</span><span class="code-lines">' + codeLines.length + ' lines</span></span><button type="button" class="copy-btn" data-copy="1">Copy</button></div><code>' +
          esc(codeStr) + "</code></pre>"
        );
        continue;
      }

      const hMatch = line.match(/^(#{1,4})\s+(.+)$/);
      if (hMatch) {
        const level = hMatch[1].length;
        const rawText = hMatch[2].trim();
        const hid = slugifyHeading(rawText) + "-" + headings.length;
        if (level === 2) {
          h2Count++;
          headings.push({ level, id: hid, text: rawText, num: pad2(h2Count) });
          blocks.push('<h2 id="' + esc(hid) + '"><span class="h2-num">' + pad2(h2Count) + '</span><span>' + renderInline(rawText) + '</span><a class="h-anchor" href="#' + esc(hid) + '" aria-label="Section link">#</a></h2>');
        } else {
          if (level === 3) headings.push({ level, id: hid, text: rawText });
          blocks.push("<h" + level + ' id="' + esc(hid) + '">' + renderInline(rawText) + (level === 3 ? '<a class="h-anchor" href="#' + esc(hid) + '" aria-label="Section link">#</a>' : "") + "</h" + level + ">");
        }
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
        const firstLine = qLines[0] || "";
        const calloutMatch = firstLine.match(/^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*(.*)$/i);
        if (calloutMatch) {
          const kind = calloutMatch[1].toLowerCase();
          const bodyParts = [];
          if (calloutMatch[2] && calloutMatch[2].trim()) bodyParts.push(calloutMatch[2].trim());
          for (let qi = 1; qi < qLines.length; qi++) {
            if (qLines[qi].trim()) bodyParts.push(qLines[qi].trim());
          }
          const bodyHtml = bodyParts.length ? "<p>" + bodyParts.map(renderInline).join("<br>") + "</p>" : "";
          blocks.push(
            '<aside class="callout callout--' + esc(kind) + '">' +
              '<div class="callout-head">' + calloutIconSVG(kind) + "<span>" + esc(kind.toUpperCase()) + "</span></div>" +
              '<div class="callout-body">' + bodyHtml + "</div>" +
            "</aside>"
          );
        } else {
          blocks.push("<blockquote>" + renderInline(qLines.join(" ")) + "</blockquote>");
        }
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
        let tbl = '<div class="table-wrap"><table><thead><tr>' + headers.map((h) => "<th>" + renderInline(h) + "</th>").join("") + "</tr></thead><tbody>";
        for (const r of rows) {
          tbl += "<tr>" + headers.map((_, ci) => "<td>" + renderInline(r[ci] || "") + "</td>").join("") + "</tr>";
        }
        tbl += "</tbody></table></div>";
        blocks.push(tbl);
        continue;
      }

      if (/^\s*([-*]|\d+\.)\s+/.test(line)) {
        const listRes = parseListBlock(lines, i);
        if (listRes.html) {
          blocks.push(listRes.html);
          i = listRes.nextIdx;
          continue;
        }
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
          '<div class="bench-label" title="' + esc(p.label) + '">' + esc(p.label) + (isBest ? ' <span class="badge badge-good">★ Best</span>' : "") + "</div>" +
          '<div class="bench-track"><div class="bench-fill" style="width:' + pct + '%"></div></div>' +
          '<div class="bench-val">' + esc(val) + esc(unit) + "</div>" +
        "</div>" +
        (p.notes ? '<div class="bench-notes">' + esc(p.notes) + "</div>" : "");
      }).join("");

      return '<div class="bench-card">' +
        '<div class="bench-head"><h3 class="bench-title">' + esc(b.title) + '</h3>' +
        '<span class="badge ' + (lowerBetter ? "badge-good" : "badge") + '">' + esc(b.metric || "Metric") + " · " + (lowerBetter ? "Lower is better" : "Higher is better") + "</span></div>" +
        '<div class="bench-bars">' + bars + "</div>" +
      "</div>";
    }).join("") + "</section>";
  }

  function renderTimeline(events) {
    if (!Array.isArray(events) || !events.length) return "";
    const items = events.map((e) => {
      const date = String((e && e.date) || "").trim();
      const title = String((e && e.title) || "").trim();
      if (!date && !title) return "";
      const ids = (Array.isArray(e.source_ids) ? e.source_ids.map(Number) : []).filter((n) => sourceById.has(n));
      const pills = ids.map((n) => {
        const src = sourceById.get(n);
        return '<a class="cite-pill" href="#src-' + n + '" data-cite="' + n + '" title="' + esc(src.title || "") + '">[' + n + "]</a>";
      }).join(" ");
      return '<li class="timeline-item"><span class="timeline-dot"></span><div class="timeline-body">' +
        (date ? '<div class="timeline-date">' + esc(date) + "</div>" : "") +
        (title ? '<div class="timeline-title">' + esc(title) + "</div>" : "") +
        (e.description ? '<div class="timeline-desc">' + renderInline(e.description) + "</div>" : "") +
        (pills ? '<div class="timeline-refs">' + pills + "</div>" : "") +
        "</div></li>";
    }).join("");
    if (!items) return "";
    return '<section class="timeline-section"><h3 class="timeline-heading">Timeline</h3><ol class="timeline-list">' + items + "</ol></section>";
  }

  function buildSourceBacklinksMap() {
    const map = new Map();
    articles.forEach((a, idx) => {
      const cited = Array.isArray(a.citations) ? a.citations : [];
      for (const rawId of cited) {
        const sid = Number(rawId);
        if (!sid) continue;
        if (!map.has(sid)) map.set(sid, []);
        map.get(sid).push({ slug: a.slug, num: pad2(idx + 1), title: a.title });
      }
    });
    return map;
  }

  function renderSourceItem(src, backlinksMap) {
    const u = safeUrl(src.url, false);
    const link = u ? '<a href="' + esc(u) + '" target="_blank" rel="noopener noreferrer">' + esc(src.title || src.url) + "</a>" : esc(src.title || src.url);
    const dom = domainOf(src);
    const refs = backlinksMap ? (backlinksMap.get(Number(src.id)) || []) : [];
    const backlinkHtml = refs.length
      ? '<div class="ref-backlinks">' + refs.map((r) => '<button type="button" class="backlink-btn" data-go="' + esc(r.slug) + '" title="' + esc(r.title) + '">Ch. ' + esc(r.num) + "</button>").join("") + "</div>"
      : "";
    return '<div class="ref-item" id="src-' + Number(src.id) + '">' +
      '<div class="ref-id">[' + Number(src.id) + "]</div>" +
      '<div style="min-width:0;flex:1;">' +
        '<div class="ref-title-row">' + link +
          (dom ? '<span class="badge badge-muted">' + esc(dom) + "</span>" : "") +
          (src.fetched ? '<span class="badge badge-good">Verified</span>' : '<span class="badge badge-muted">Snippet</span>') +
        "</div>" +
        '<div class="ref-meta">' + esc(src.url) + "</div>" +
        (src.snippet ? '<div class="ref-meta">' + esc(src.snippet) + "</div>" : "") +
        backlinkHtml +
      "</div></div>";
  }

  function filteredArticles() {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return articles;
    return articles.filter((a) =>
      (a.title || "").toLowerCase().includes(q) ||
      (a.category || "").toLowerCase().includes(q) ||
      (a.summary || "").toLowerCase().includes(q) ||
      (a.markdown || "").toLowerCase().includes(q)
    );
  }

  function closeMobileDrawer() {
    const sb = document.getElementById("sidebar");
    const bd = document.getElementById("sidebar-backdrop");
    if (sb) sb.classList.remove("open");
    if (bd) bd.classList.remove("open");
  }

  function renderSidebar() {
    const title = state.portal_title || "Deep Research Report";
    document.getElementById("portal-title").textContent = title;
    document.getElementById("mobile-title").textContent = title;
    document.getElementById("portal-sub").textContent = state.portal_subtitle || "";
    const fetchedCount = sources.filter((s) => s.fetched).length;
    document.getElementById("portal-stats").innerHTML =
      '<span class="stat-pill">' + articles.length + " chapters</span>" +
      '<span class="stat-pill">' + sources.length + " consulted · " + fetchedCount + " downloaded</span>" +
      (concepts.length > 0 ? '<span class="stat-pill">' + concepts.length + " concepts</span>" : "");

    const filtered = filteredArticles();
    const countEl = document.getElementById("search-count");
    if (countEl) countEl.textContent = searchQuery.trim() ? (filtered.length + "/" + articles.length) : "";

    let html = '<div class="nav-list">' +
      '<button type="button" class="nav-btn' + (activeView.type === "overview" ? " active" : "") + '" data-nav-view="overview">' +
        '<span class="nav-btn-top"><span class="nav-num">00</span><span>Executive Overview</span></span>' +
        '<span class="nav-cat"><span>Synthesis &amp; Key Findings</span><span>' + articles.length + " ch</span></span>" +
      "</button></div>";

    const byGoal = new Map();
    for (const a of filtered) {
      const gid = Number(a.goal_id) || 1;
      if (!byGoal.has(gid)) byGoal.set(gid, []);
      byGoal.get(gid).push(a);
    }

    for (const [gid, list] of [...byGoal.entries()].sort((x, y) => x[0] - y[0])) {
      html += '<div class="nav-section-label">Goal #' + gid + '</div><div class="nav-list">';
      for (const a of list) {
        const globalIdx = articles.indexOf(a);
        const chNum = pad2(globalIdx >= 0 ? globalIdx + 1 : 1);
        const mins = readMins(wordCountOf(a.markdown));
        const isActive = activeView.type === "article" && activeView.slug === a.slug;
        html += '<button type="button" class="nav-btn' + (isActive ? " active" : "") + '" data-nav-article="' + esc(a.slug) + '">' +
          '<span class="nav-btn-top"><span class="nav-num">' + chNum + "</span><span>" + esc(a.title) + "</span></span>" +
          '<span class="nav-cat"><span>' + esc(a.category || "Research") + "</span><span>" + mins + "m</span></span>" +
        "</button>";
      }
      html += "</div>";
    }

    html += '<div class="nav-section-label">Appendix</div><div class="nav-list">' +
      (concepts.length > 0
        ? '<button type="button" class="nav-btn' + (activeView.type === "concepts" ? " active" : "") + '" data-nav-view="concepts"><span class="nav-btn-top">Verified Concepts (' + concepts.length + ")</span></button>"
        : "") +
      '<button type="button" class="nav-btn' + (activeView.type === "sources" ? " active" : "") + '" data-nav-view="sources"><span class="nav-btn-top">All References (' + sources.length + ")</span></button>" +
      '<button type="button" class="nav-btn' + (activeView.type === "plan" ? " active" : "") + '" data-nav-view="plan"><span class="nav-btn-top">Research Plan &amp; Goals (' + goals.length + ")</span></button>" +
    "</div>";

    const nav = document.getElementById("nav-container");
    nav.innerHTML = html;
    nav.querySelectorAll("[data-nav-article]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeView = { type: "article", slug: btn.getAttribute("data-nav-article") };
        closeMobileDrawer();
        render();
        if (window.scrollTo) window.scrollTo({ top: 0, behavior: "smooth" });
        saveViewState(0);
      });
    });
    nav.querySelectorAll("[data-nav-view]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeView = { type: btn.getAttribute("data-nav-view") };
        closeMobileDrawer();
        render();
        if (window.scrollTo) window.scrollTo({ top: 0, behavior: "smooth" });
        saveViewState(0);
      });
    });
  }

  function getSynthesisItems() {
    const primaryGoal = goals.length ? goals[goals.length - 1] : null;
    const items = [];
    if (primaryGoal && primaryGoal.summary) items.push(primaryGoal.summary);
    if (!items.length) {
      for (const a of articles.slice(0, 4)) {
        if (a.summary) items.push("**" + a.title + "**: " + a.summary);
      }
    }
    return items;
  }

  function renderOverviewHTML() {
    const totalWords = articles.reduce((sum, a) => sum + wordCountOf(a.markdown), 0);
    const totalSections = articles.reduce((sum, a) => {
      const m = String(a.markdown || "").match(/^#{2,3}\s+/gm);
      return sum + (m ? m.length : 0);
    }, 0);
    const fetchedCount = sources.filter((s) => s.fetched).length;
    const domainSet = new Set();
    for (const s of sources) { const d = domainOf(s); if (d) domainSet.add(d); }
    const primaryGoal = goals.length ? goals[goals.length - 1] : null;
    let tokensInvested = 0;
    let elapsedTotalMs = 0;
    for (const g of goals) {
      tokensInvested += (Number(g.prompt_tokens) || 0) + (Number(g.completion_tokens) || 0);
      elapsedTotalMs += Number(g.elapsed_ms) || 0;
    }
    const isCompleted = !!(primaryGoal && primaryGoal.status === "completed");
    const depthLabel = primaryGoal && primaryGoal.depth ? primaryGoal.depth.toUpperCase() : "RESEARCH";
    const statusLabel = primaryGoal && primaryGoal.status ? primaryGoal.status : "active";
    const statusBadgeCls = statusLabel === "completed" ? "badge-good" : "badge-muted";

    const synthItems = getSynthesisItems();
    const synthHtml = synthItems.length
      ? '<h2 class="section-heading">Executive Synthesis</h2><div class="synthesis-card">' +
          synthItems.map((p) => "<p>" + renderInline(p) + "</p>").join("") +
        "</div>"
      : "";

    const cardsHtml = articles.length
      ? '<div class="section-kicker">Contents</div><h2 class="section-heading"><span>Report Chapters</span><span class="stat-pill">' + articles.length + ' sections total</span></h2><div class="chapter-grid">' +
          articles.map((a, idx) => {
            const wc = wordCountOf(a.markdown);
            const secMatches = String(a.markdown || "").match(/^#{2,3}\s+/gm);
            const sc = secMatches ? secMatches.length : 0;
            const cc = Array.isArray(a.citations) ? a.citations.length : 0;
            return '<button type="button" class="chapter-card chapter-card--t' + ((idx % 4) + 1) + '" data-go="' + esc(a.slug) + '">' +
              '<span class="chapter-watermark" aria-hidden="true">' + pad2(idx + 1) + "</span>" +
              '<div class="chapter-card-top"><span class="chapter-num">CHAPTER ' + pad2(idx + 1) + '</span><span class="badge badge-muted chapter-cat">' + esc(a.category || "Research") + "</span></div>" +
              '<h3 class="chapter-card-title">' + esc(a.title) + "</h3>" +
              (a.summary ? '<p class="chapter-card-sum">' + esc(a.summary) + "</p>" : "") +
              '<div class="chapter-card-foot"><span>~' + wc + " words</span><span>" + readMins(wc) + " min</span><span>" + sc + " sections</span><span>" + cc + " refs</span></div>" +
            "</button>";
          }).join("") +
        "</div>"
      : '<div class="goal-card"><h2>Preparing Research Report…</h2><p class="brand-sub">Chapters will appear here as soon as they are published.</p></div>';

    const coverageItems = [];
    if (isCompleted) {
      coverageItems.push(["Sources consulted", String(sources.length)]);
      coverageItems.push(["Pages downloaded in full", String(fetchedCount)]);
      coverageItems.push(["Domains", String(domainSet.size)]);
      if (concepts.length > 0) coverageItems.push(["Concepts verified", String(concepts.length)]);
      coverageItems.push(["Words", fmtInt(totalWords)]);
      if (tokensInvested > 0) coverageItems.push(["Tokens invested", fmtInt(tokensInvested)]);
      if (elapsedTotalMs > 0) coverageItems.push(["Production time", fmtElapsed(elapsedTotalMs)]);
    }
    const coverageHtml = coverageItems.length
      ? '<section class="coverage-card"><h2 class="section-heading coverage-heading"><span>Report Coverage</span></h2><div class="coverage-grid">' +
          coverageItems.map((it) => '<div class="coverage-item"><div class="coverage-value">' + esc(it[1]) + '</div><div class="coverage-label">' + esc(it[0]) + "</div></div>").join("") +
        "</div></section>"
      : "";

    const closingHtml = (isCompleted && synthItems.length)
      ? '<section class="closing-card"><div class="closing-kicker">Key Takeaway</div><p class="closing-statement">' + renderInline(synthItems[0]) + "</p>" +
          (synthItems.length > 1 ? '<div class="closing-body">' + synthItems.slice(1).map((p) => "<p>" + renderInline(p) + "</p>").join("") + "</div>" : "") +
        "</section>"
      : "";

    return '<section class="hero-card">' +
        '<div class="article-meta"><span class="badge hero-kicker">' + esc(depthLabel) + '</span><span class="badge ' + statusBadgeCls + '">' + esc(statusLabel) + '</span>' + (primaryGoal && primaryGoal.elapsed_ms ? '<span class="badge badge-muted">' + esc(fmtElapsed(primaryGoal.elapsed_ms)) + "</span>" : "") + "</div>" +
        '<h1 class="hero-title">' + esc(state.portal_title || "Deep Research Report") + "</h1>" +
        (state.portal_subtitle ? '<p class="hero-sub">' + esc(state.portal_subtitle) + "</p>" : "") +
        '<div class="hero-actions">' +
          (articles.length ? '<button type="button" class="cta-btn" data-go="' + esc(articles[0].slug) + '">Start Reading →</button>' : "") +
          (concepts.length > 0 ? '<button type="button" class="cta-btn cta-btn--ghost" data-nav-view="concepts">Concept Glossary (' + concepts.length + ")</button>" : "") +
          '<button type="button" class="cta-btn cta-btn--ghost" data-nav-view="plan">Methodology &amp; Plan</button>' +
          '<button type="button" class="cta-btn cta-btn--ghost" data-print-all="1">Full Report PDF</button>' +
        "</div>" +
      "</section>" +
      '<div class="kpi-grid">' +
        '<div class="kpi-card"><div class="kpi-label">Chapters</div><div class="kpi-val">' + articles.length + '</div><div class="kpi-sub">' + totalSections + " structured sections</div></div>" +
        '<div class="kpi-card"><div class="kpi-label">Sources Consulted</div><div class="kpi-val">' + sources.length + '</div><div class="kpi-sub">' + fetchedCount + " downloaded in full" + "</div></div>" +
        '<div class="kpi-card"><div class="kpi-label">Reading Volume</div><div class="kpi-val">' + totalWords + '</div><div class="kpi-sub">~' + readMins(totalWords) + " min total read time</div></div>" +
        '<div class="kpi-card"><div class="kpi-label">' + (concepts.length > 0 ? "Verified Concepts" : "Source Domains") + '</div><div class="kpi-val">' + (concepts.length > 0 ? concepts.length : domainSet.size) + '</div><div class="kpi-sub">' + (concepts.length > 0 ? "ground-truth glossary terms" : "unique domains cited") + "</div></div>" +
      "</div>" +
      synthHtml +
      cardsHtml +
      coverageHtml +
      closingHtml;
  }

  function setupScrollspy(headings) {
    if (tocObserver) {
      tocObserver.disconnect();
      tocObserver = null;
    }
    if (!headings.length || typeof IntersectionObserver === "undefined") return;
    const links = new Map();
    document.querySelectorAll("[data-toc-id]").forEach((a) => {
      const id = a.getAttribute("data-toc-id");
      if (!links.has(id)) links.set(id, []);
      links.get(id).push(a);
    });
    const setActive = (id) => {
      links.forEach((arr, key) => arr.forEach((el) => el.classList.toggle("active", key === id)));
    };
    setActive(headings[0].id);
    tocObserver = new IntersectionObserver((entries) => {
      for (const ent of entries) {
        if (ent.isIntersecting) {
          setActive(ent.target.id);
          break;
        }
      }
    }, { rootMargin: "-12% 0px -72% 0px" });
    headings.forEach((h) => {
      const el = document.getElementById(h.id);
      if (el) tocObserver.observe(el);
    });
  }

  function showCitePopover(anchor) {
    const pop = document.getElementById("cite-popover");
    if (!pop) return;
    const id = Number(anchor.getAttribute("data-cite"));
    const src = sourceById.get(id);
    if (!src) return;
    const dom = domainOf(src);
    pop.innerHTML =
      '<div class="cite-pop-head"><span class="badge">[' + id + ']</span>' +
      (dom ? '<span class="badge badge-muted">' + esc(dom) + "</span>" : "") +
      (src.fetched ? '<span class="badge badge-good">Verified</span>' : "") + "</div>" +
      '<div class="cite-pop-title">' + esc(src.title || src.url) + "</div>" +
      (src.snippet ? '<div class="cite-pop-snip">' + esc(src.snippet) + "</div>" : "");
    pop.hidden = false;
    if (anchor.getBoundingClientRect) {
      const rect = anchor.getBoundingClientRect();
      const top = Math.min(window.innerHeight - 160, rect.bottom + 8);
      const left = Math.max(12, Math.min(window.innerWidth - 356, rect.left));
      pop.style.top = Math.max(12, top) + "px";
      pop.style.left = left + "px";
    }
  }

  function hideCitePopover() {
    const pop = document.getElementById("cite-popover");
    if (pop) pop.hidden = true;
  }

  function bindMainInteractive(main) {
    main.querySelectorAll("[data-copy]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const code = btn.closest("pre")?.querySelector("code")?.textContent || "";
        if (navigator.clipboard) navigator.clipboard.writeText(code).catch(() => {});
        btn.textContent = "Copied ✓";
        setTimeout(() => { btn.textContent = "Copy"; }, 1200);
      });
    });
    main.querySelectorAll("[data-go]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeView = { type: "article", slug: btn.getAttribute("data-go") };
        render();
        if (window.scrollTo) window.scrollTo({ top: 0, behavior: "smooth" });
        saveViewState(0);
      });
    });
    main.querySelectorAll("[data-nav-view]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeView = { type: btn.getAttribute("data-nav-view") };
        render();
        if (window.scrollTo) window.scrollTo({ top: 0, behavior: "smooth" });
        saveViewState(0);
      });
    });
    main.querySelectorAll("[data-print-all]").forEach((btn) => {
      btn.addEventListener("click", printFullReport);
    });
    main.querySelectorAll("[data-src-filter]").forEach((btn) => {
      btn.addEventListener("click", () => {
        sourceFilter = btn.getAttribute("data-src-filter") || "all";
        renderMain();
      });
    });
    main.querySelectorAll("[data-concepts-search]").forEach((input) => {
      input.addEventListener("input", () => {
        conceptsLocalQuery = input.value || "";
        const zone = main.querySelector("[data-concepts-results]");
        if (zone) zone.innerHTML = renderConceptsResults();
        bindConceptsZone(main);
      });
    });
    bindConceptsZone(main);
    main.querySelectorAll("[data-cite]").forEach((a) => {
      a.addEventListener("mouseenter", () => showCitePopover(a));
      a.addEventListener("focus", () => showCitePopover(a));
      a.addEventListener("mouseleave", hideCitePopover);
      a.addEventListener("blur", hideCitePopover);
      a.addEventListener("click", (e) => {
        hideCitePopover();
        const id = a.getAttribute("data-cite");
        let target = document.getElementById("src-" + id);
        if (!target) {
          e.preventDefault();
          activeView = { type: "sources" };
          sourceFilter = "all";
          render();
          saveViewState();
          target = document.getElementById("src-" + id);
        }
        if (target) {
          target.classList.remove("highlight");
          void target.offsetWidth;
          target.classList.add("highlight");
          if (target.scrollIntoView) target.scrollIntoView({ behavior: "smooth", block: "center" });
        }
      });
    });
  }

  function conceptHaystack(c) {
    return [
      c.term || "",
      c.category || "",
      c.definition || "",
      c.corrected_prior || "",
      ...(Array.isArray(c.aliases) ? c.aliases : []),
      ...(Array.isArray(c.facts) ? c.facts : []),
      ...(Array.isArray(c.distinctions) ? c.distinctions : []),
    ].join(" ").toLowerCase();
  }

  function filteredConcepts() {
    const gq = searchQuery.trim().toLowerCase();
    const lq = conceptsLocalQuery.trim().toLowerCase();
    return concepts.filter((c) => {
      if (!gq && !lq) return true;
      const hay = conceptHaystack(c);
      return (!gq || hay.includes(gq)) && (!lq || hay.includes(lq));
    });
  }

  function sortedConcepts(list) {
    return list.slice().sort((a, b) => {
      const x = String(a.term || "").toLowerCase();
      const y = String(b.term || "").toLowerCase();
      return x < y ? -1 : x > y ? 1 : 0;
    });
  }

  function conceptGroupKey(c) {
    const ch = String(c.term || "").trim().charAt(0).toUpperCase();
    return ch >= "A" && ch <= "Z" ? ch : "#";
  }

  function renderConceptsResults() {
    const list = sortedConcepts(filteredConcepts());
    const countHtml = '<p class="concepts-count">Showing ' + list.length + " of " + concepts.length + " concepts</p>";
    if (!list.length) {
      const q = conceptsLocalQuery.trim() || searchQuery.trim();
      return countHtml + '<div class="concepts-empty"><p>No concepts match' + (q ? ' "' + esc(q) + '"' : "") + '.</p><button type="button" class="cta-btn cta-btn--ghost" data-clear-concepts>Clear search</button></div>';
    }
    const groups = [];
    const byKey = {};
    for (const c of list) {
      const k = conceptGroupKey(c);
      if (!byKey[k]) { byKey[k] = []; groups.push(k); }
      byKey[k].push(c);
    }
    const jumpHtml = '<div class="concepts-jump">' + groups.map((k) => '<button type="button" class="concept-jump-chip" data-concept-jump="' + k + '">' + k + "</button>").join("") + "</div>";
    const groupsHtml = groups.map((k) =>
      '<section class="concepts-group" data-concept-group="' + k + '">' +
        '<h2 class="concepts-group-heading"><span class="concepts-group-letter">' + k + '</span><span class="concepts-group-count">' + byKey[k].length + "</span></h2>" +
        byKey[k].map(renderConceptCard).join("") +
      "</section>"
    ).join("");
    return countHtml + jumpHtml + groupsHtml;
  }

  function conceptMapNormalize(s) {
    let str = String(s || "");
    if (str.normalize) {
      try { str = str.normalize("NFD").replace(/[\u0300-\u036f]/g, ""); } catch (e) {}
    }
    return str.toLowerCase().replace(/\s+/g, " ").trim();
  }

  function conceptMapCanonicalName(s) {
    const norm = conceptMapNormalize(s);
    if (!norm) return "";
    let out = "";
    let lastSpace = true;
    for (let i = 0; i < norm.length; i++) {
      const ch = norm.charAt(i);
      if (/[a-z0-9]/.test(ch)) { out += ch; lastSpace = false; }
      else if (!lastSpace) { out += " "; lastSpace = true; }
    }
    return out.trim();
  }

  function conceptMapContainsName(haystack, name) {
    if (!haystack || !name) return false;
    const needle = conceptMapNormalize(name);
    if (needle.length < 2) return false;
    let idx = haystack.indexOf(needle);
    while (idx !== -1) {
      const beforeOk = idx === 0 || !/[a-z0-9]/.test(haystack.charAt(idx - 1));
      const end = idx + needle.length;
      const afterOk = end >= haystack.length || !/[a-z0-9]/.test(haystack.charAt(end));
      if (beforeOk && afterOk) return true;
      idx = haystack.indexOf(needle, idx + 1);
    }
    return false;
  }

  function conceptMapNames(c) {
    const raw = [c.term || ""].concat(Array.isArray(c.aliases) ? c.aliases : []);
    const seen = {};
    const out = [];
    for (let i = 0; i < raw.length; i++) {
      const key = conceptMapCanonicalName(raw[i]);
      if (!key || key.length < 2 || seen[key]) continue;
      seen[key] = true;
      out.push(String(raw[i]));
    }
    return out;
  }

  function conceptMapEdges(list) {
    const n = list.length;
    const edges = [];
    const textNorm = list.map((c) => conceptMapNormalize(
      [c.definition || "", c.corrected_prior || ""]
        .concat(Array.isArray(c.facts) ? c.facts : [])
        .concat(Array.isArray(c.distinctions) ? c.distinctions : [])
        .join(" ")
    ));
    const names = list.map(conceptMapNames);
    const catKeys = list.map((c) => conceptMapCanonicalName(c.category || ""));
    const srcCounts = {};
    const catCounts = {};
    for (let i = 0; i < n; i++) {
      const sids = Array.isArray(list[i].source_ids) ? list[i].source_ids.map(Number) : [];
      const seen = {};
      for (let k = 0; k < sids.length; k++) {
        const sid = sids[k];
        if (!(sid > 0) || seen[sid]) continue;
        seen[sid] = true;
        srcCounts[sid] = (srcCounts[sid] || 0) + 1;
      }
      if (catKeys[i]) catCounts[catKeys[i]] = (catCounts[catKeys[i]] || 0) + 1;
    }
    const weak = [];
    for (let i = 0; i < n; i++) {
      for (let j = i + 1; j < n; j++) {
        const a = list[i];
        const b = list[j];
        let mentions = false;
        for (let x = 0; x < names[i].length && !mentions; x++) {
          if (conceptMapContainsName(textNorm[j], names[i][x])) mentions = true;
        }
        for (let y = 0; y < names[j].length && !mentions; y++) {
          if (conceptMapContainsName(textNorm[i], names[j][y])) mentions = true;
        }
        if (mentions) {
          edges.push({ i: i, j: j, kind: "mention" });
          continue;
        }
        const aSrc = Array.isArray(a.source_ids) ? a.source_ids.map(Number) : [];
        const bSrc = Array.isArray(b.source_ids) ? b.source_ids.map(Number) : [];
        let sharedSpecific = false;
        for (let sa = 0; sa < aSrc.length && !sharedSpecific; sa++) {
          const sid = aSrc[sa];
          if (!(sid > 0) || bSrc.indexOf(sid) === -1) continue;
          const cnt = srcCounts[sid] || 0;
          // Sources cited by a majority of cards are background, not a relationship.
          if (cnt < 3 || cnt * 2 <= n) sharedSpecific = true;
        }
        if (sharedSpecific) {
          weak.push({ i: i, j: j, kind: "shared", weight: 2 });
          continue;
        }
        if (catKeys[i] && catKeys[i] === catKeys[j]) {
          const cnt = catCounts[catKeys[i]] || 0;
          // Broad categories put every card in one clique; only keep narrow ones.
          if (cnt >= 2 && cnt <= 4 && cnt * 2 <= n) {
            weak.push({ i: i, j: j, kind: "category", weight: 1 });
          }
        }
      }
    }
    weak.sort((a, b) => (b.weight - a.weight) || (a.i - b.i) || (a.j - b.j));
    const weakDegree = new Array(n).fill(0);
    for (let w = 0; w < weak.length; w++) {
      const e = weak[w];
      if (weakDegree[e.i] >= 2 || weakDegree[e.j] >= 2) continue;
      weakDegree[e.i]++;
      weakDegree[e.j]++;
      edges.push({ i: e.i, j: e.j, kind: e.kind });
    }
    return edges;
  }

  function renderConceptMap(list) {
    if (!list || list.length < 2) return "";
    const sorted = sortedConcepts(list);
    const edges = conceptMapEdges(sorted);
    const degree = sorted.map(() => 0);
    edges.forEach((e) => { degree[e.i]++; degree[e.j]++; });
    let hub = -1;
    if (edges.length) {
      const ranked = degree.map((d, i) => i).sort((a, b) => degree[b] - degree[a]);
      const best = ranked[0];
      const second = ranked.length > 1 ? degree[ranked[1]] : 0;
      if (degree[best] >= 3 && degree[best] >= second * 2) hub = best;
    }
    const others = hub >= 0 ? sorted.length - 1 : sorted.length;
    const W = 760;
    const H = 500;
    const CX = 380;
    const CY = 250;
    const R = Math.max(158, Math.min(202, Math.round((others * 70) / (2 * Math.PI))));
    const pos = sorted.map((c, i) => {
      if (i === hub) return { x: CX, y: CY, k: -1 };
      const k = hub >= 0 && i > hub ? i - 1 : i;
      const ang = (2 * Math.PI * k) / Math.max(others, 1) - Math.PI / 2;
      return { x: Math.round(CX + R * Math.cos(ang)), y: Math.round(CY + R * Math.sin(ang) * 0.92), k: k };
    });
    const edgeHtml = edges.map((e) => {
      const p = pos[e.i];
      const q = pos[e.j];
      return '<line class="concept-map-edge concept-map-edge-' + e.kind + '" x1="' + p.x + '" y1="' + p.y + '" x2="' + q.x + '" y2="' + q.y + '"/>';
    }).join("");
    const nodeHtml = sorted.map((c, i) => {
      const p = pos[i];
      const isHub = i === hub;
      const r = isHub ? 34 : 24;
      const termStr = String(c.term || "");
      const label = termStr.length > 16 ? termStr.slice(0, 15) + "…" : termStr;
      let ty = p.y + 4;
      if (!isHub) {
        const above = p.k % 2 === 0;
        ty = above ? p.y - r - 9 : p.y + r + 16;
      }
      return '<g class="concept-map-node' + (isHub ? " concept-map-node--hub" : "") + '" data-concept-node="' + esc(termStr) + '" tabindex="0" role="button" aria-label="Jump to ' + esc(termStr) + '">' +
        '<title>' + esc(termStr) + '</title>' +
        '<circle cx="' + p.x + '" cy="' + p.y + '" r="' + r + '"/>' +
        '<text x="' + p.x + '" y="' + ty + '" text-anchor="middle">' + esc(label) + "</text></g>";
    }).join("");
    const legendHtml = '<div class="concept-map-legend">' +
      '<span><span class="legend-line"></span>Mentioned in another concept</span>' +
      '<span><span class="legend-line legend-line-shared"></span>Shared verified source</span>' +
      '<span><span class="legend-line legend-line-category"></span>Same category</span>' +
      "</div>";
    return '<section class="concept-map-card"><h2 class="concept-map-title">Concept Map</h2>' +
      '<p class="concept-map-sub">Connections inferred from specific mentions, shared verified sources and narrow categories. Click a node to jump to its card.</p>' +
      '<svg class="concept-map-svg" viewBox="0 0 ' + W + " " + H + '" role="img" aria-label="Graph of concept connections">' + edgeHtml + nodeHtml + "</svg>" +
      legendHtml + "</section>";
  }

  function jumpToConceptCard(term, main) {
    let target = null;
    main.querySelectorAll("[data-concept-card]").forEach((el) => {
      if (el.classList && el.classList.remove) el.classList.remove("concept-card--highlight");
      if (!target && el.getAttribute("data-concept-card") === term) target = el;
    });
    if (!target) return;
    if (target.classList && target.classList.add) target.classList.add("concept-card--highlight");
    if (typeof target.scrollIntoView === "function") target.scrollIntoView({ behavior: "smooth", block: "center" });
  }

  function bindConceptsZone(main) {
    main.querySelectorAll("[data-clear-concepts]").forEach((btn) => {
      if (btn.getAttribute("data-concepts-bound")) return;
      btn.setAttribute("data-concepts-bound", "1");
      btn.addEventListener("click", () => {
        conceptsLocalQuery = "";
        searchQuery = "";
        const local = main.querySelector("[data-concepts-search]");
        if (local) local.value = "";
        const global = document.getElementById("search-input");
        if (global) global.value = "";
        const zone = main.querySelector("[data-concepts-results]");
        if (zone) zone.innerHTML = renderConceptsResults();
        bindConceptsZone(main);
      });
    });
    main.querySelectorAll("[data-concept-jump]").forEach((btn) => {
      if (btn.getAttribute("data-concepts-bound")) return;
      btn.setAttribute("data-concepts-bound", "1");
      btn.addEventListener("click", () => {
        const key = btn.getAttribute("data-concept-jump");
        let target = null;
        main.querySelectorAll("[data-concept-group]").forEach((el) => {
          if (!target && el.getAttribute("data-concept-group") === key) target = el;
        });
        if (target && target.scrollIntoView) target.scrollIntoView({ behavior: "smooth", block: "start" });
      });
    });
    main.querySelectorAll("[data-concept-node]").forEach((btn) => {
      if (btn.getAttribute("data-concepts-bound")) return;
      btn.setAttribute("data-concepts-bound", "1");
      const go = () => jumpToConceptCard(btn.getAttribute("data-concept-node") || "", main);
      btn.addEventListener("click", go);
      btn.addEventListener("keydown", (ev) => {
        if (ev && (ev.key === "Enter" || ev.key === " ")) {
          if (ev.preventDefault) ev.preventDefault();
          go();
        }
      });
    });
  }

  function renderConceptCard(c) {
    const aliases = Array.isArray(c.aliases) ? c.aliases.filter(Boolean) : [];
    const facts = Array.isArray(c.facts) ? c.facts.filter(Boolean) : [];
    const dists = Array.isArray(c.distinctions) ? c.distinctions.filter(Boolean) : [];
    const sids = Array.isArray(c.source_ids) ? c.source_ids.map(Number).filter((n) => n > 0) : [];
    const aliasHtml = aliases.length
      ? '<div class="concept-aliases">' + aliases.map((a) => '<span class="concept-alias">' + esc(a) + "</span>").join("") + "</div>"
      : "";
    const factsHtml = facts.length
      ? '<ul class="concept-facts">' + facts.map((f) => "<li>" + renderInline(f) + "</li>").join("") + "</ul>"
      : "";
    const distHtml = dists.length
      ? '<aside class="callout callout--warning"><div class="callout-head">' + calloutIconSVG("warning") + '<span>Distinctions &amp; Boundaries</span></div><div class="callout-body"><p>' + dists.map(renderInline).join("<br>") + "</p></div></aside>"
      : "";
    const priorHtml = c.corrected_prior
      ? '<aside class="callout callout--important"><div class="callout-head">' + calloutIconSVG("important") + '<span>Corrected Preconception</span></div><div class="callout-body"><p>' + renderInline(c.corrected_prior) + "</p></div></aside>"
      : "";
    const citeStr = sids.length ? renderInline(sids.map((n) => "[" + n + "]").join(" ")) : "";
    const srcHtml = citeStr
      ? '<div class="concept-sources"><span>Verified by:</span>' + citeStr + "</div>"
      : "";
    return '<article class="concept-card" data-concept-card="' + esc(c.term || "") + '">' +
      '<div class="concept-head"><h2 class="concept-title">' + esc(c.term || "") + "</h2>" +
        '<div style="display:flex;gap:6px;flex-wrap:wrap;">' +
          (c.category ? '<span class="badge">' + esc(c.category) + "</span>" : "") +
          (c.verified_by ? '<span class="badge badge-good">' + esc(c.verified_by) + "</span>" : "") +
        "</div>" +
      "</div>" +
      aliasHtml +
      '<p class="concept-def">' + renderInline(c.definition || "") + "</p>" +
      factsHtml +
      distHtml +
      priorHtml +
      srcHtml +
    "</article>";
  }

  function chapterRefsHtml(a) {
    const citedIds = Array.isArray(a.citations) ? a.citations.map(Number) : [];
    const artSources = citedIds.map((id) => sourceById.get(id)).filter(Boolean);
    return artSources.length
      ? '<section class="refs-section"><h2>Chapter References (' + artSources.length + ")</h2>" + artSources.map((s) => renderSourceItem(s, null)).join("") + "</section>"
      : "";
  }

  function renderMain() {
    const main = document.getElementById("main");
    const crumb = document.getElementById("desktop-crumb");
    hideCitePopover();
    if (tocObserver) { tocObserver.disconnect(); tocObserver = null; }

    if (activeView.type === "overview") {
      if (crumb) crumb.textContent = "Executive Overview";
      main.innerHTML = renderOverviewHTML();
      bindMainInteractive(main);
      return;
    }

    if (activeView.type === "concepts") {
      if (crumb) crumb.textContent = "Appendix / Verified Concepts";
      let artifactTs = "";
      try {
        const p = String((window.location && window.location.pathname) || "");
        const m = p.match(/^\/api\/artifacts\/([^?#]+?)\/(?:index\.html)?$/);
        if (m && m[1]) artifactTs = decodeURIComponent(m[1]);
      } catch (e) {}
      const exportBarHtml = (artifactTs && concepts.length > 0)
        ? '<div class="concept-export-bar">' +
            '<button type="button" id="export-rag-btn" class="cta-btn">Export to RAG Base</button>' +
            '<span id="export-rag-status" class="concept-export-status"></span>' +
          "</div>"
        : "";
      main.innerHTML =
        '<div class="breadcrumbs"><button type="button" class="crumb-link" data-nav-view="overview">Overview</button><span>/</span><span>Verified Concepts</span></div>' +
        '<header class="article-header"><h1 class="article-title">Verified Concept Glossary (' + concepts.length + ')</h1>' +
        '<p class="brand-sub">Ground-truth concepts distilled strictly from fetched primary sources during research.</p></header>' +
        exportBarHtml +
        '<div class="concepts-toolbar">' +
          '<input type="search" class="search-input concepts-search-input" data-concepts-search aria-label="Search concepts" placeholder="Search concepts by term, alias or definition..." value="' + esc(conceptsLocalQuery) + '">' +
          '<button type="button" class="cta-btn cta-btn--ghost" data-clear-concepts>Clear</button>' +
        "</div>" +
        renderConceptMap(filteredConcepts()) +
        '<div data-concepts-results>' + renderConceptsResults() + "</div>";
      bindMainInteractive(main);
      const exportBtn = document.getElementById("export-rag-btn");
      const exportStatus = document.getElementById("export-rag-status");
      if (exportBtn && artifactTs) {
        exportBtn.addEventListener("click", async () => {
          exportBtn.disabled = true;
          if (exportStatus) {
            exportStatus.className = "concept-export-status";
            exportStatus.textContent = "Exporting verified concepts to RAG...";
          }
          try {
            const res = await fetch("/api/artifacts/export-rag", {
              method: "POST",
              credentials: "same-origin",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ artifact_ts: artifactTs }),
            });
            const data = await res.json().catch(() => ({}));
            if (!res.ok) {
              throw new Error(data.error || ("Export failed (" + res.status + ")"));
            }
            if (exportStatus) {
              exportStatus.className = "concept-export-status is-ok";
              exportStatus.textContent = "Exported " + (data.entries || concepts.length) + " concepts to RAG: " + (data.name || data.filename || "saved");
            }
            if (window.parent && window.parent !== window && typeof window.parent.postMessage === "function") {
              const targetOrigin = (window.location && window.location.origin && window.location.origin !== "null") ? window.location.origin : "*";
              window.parent.postMessage({
                type: "research-rag-exported",
                filename: data.filename || "",
                name: data.name || "",
                entries: data.entries || concepts.length,
              }, targetOrigin);
            }
          } catch (err) {
            if (exportStatus) {
              exportStatus.className = "concept-export-status is-err";
              exportStatus.textContent = err && err.message ? err.message : "Export failed";
            }
          } finally {
            exportBtn.disabled = false;
          }
        });
      }
      return;
    }

    if (activeView.type === "sources") {
      if (crumb) crumb.textContent = "Appendix / All References";
      const q = searchQuery.trim().toLowerCase();
      const backlinksMap = buildSourceBacklinksMap();
      const list = sources.filter((s) => {
        if (sourceFilter === "fetched" && !s.fetched) return false;
        if (sourceFilter === "snippet" && s.fetched) return false;
        if (q) {
          const hay = ((s.title || "") + " " + (s.url || "") + " " + (s.snippet || "")).toLowerCase();
          if (!hay.includes(q)) return false;
        }
        return true;
      });
      const fetchedTotal = sources.filter((s) => s.fetched).length;
      const tabsHtml =
        '<div class="filter-tabs">' +
          '<button type="button" class="filter-tab' + (sourceFilter === "all" ? " active" : "") + '" data-src-filter="all">All (' + sources.length + ")</button>" +
          '<button type="button" class="filter-tab' + (sourceFilter === "fetched" ? " active" : "") + '" data-src-filter="fetched">Verified Fetched (' + fetchedTotal + ")</button>" +
          '<button type="button" class="filter-tab' + (sourceFilter === "snippet" ? " active" : "") + '" data-src-filter="snippet">Search Only (' + (sources.length - fetchedTotal) + ")</button>" +
        "</div>";
      main.innerHTML =
        '<div class="breadcrumbs"><button type="button" class="crumb-link" data-nav-view="overview">Overview</button><span>/</span><span>References</span></div>' +
        '<header class="article-header"><h1 class="article-title">All Verified References</h1>' +
        '<p class="brand-sub">Automatically captured from web search and full-page retrieval during research.</p></header>' +
        tabsHtml +
        (list.length ? list.map((s) => renderSourceItem(s, backlinksMap)).join("") : '<p class="brand-sub">No matching sources in this filter.</p>');
      bindMainInteractive(main);
      return;
    }

    if (activeView.type === "plan") {
      if (crumb) crumb.textContent = "Appendix / Research Plan & Goals";
      main.innerHTML =
        '<div class="breadcrumbs"><button type="button" class="crumb-link" data-nav-view="overview">Overview</button><span>/</span><span>Research Plan</span></div>' +
        '<header class="article-header"><h1 class="article-title">Research Goals &amp; Methodology</h1></header>' +
        goals.map((g) => {
          const steps = Array.isArray(g.steps) ? g.steps : [];
          const done = steps.filter((s) => s.status === "done").length;
          const pct = steps.length ? Math.round((done / steps.length) * 100) : 0;
          let stepsHtml = "";
          let lastPhase = "";
          for (const st of steps) {
            const phaseMatch = String(st.title || "").match(/^(outline|explore|draft|review|assemble)\s*:/i);
            const phase = phaseMatch ? phaseMatch[1].toLowerCase() : "";
            if (phase && phase !== lastPhase) {
              stepsHtml += '<div class="step-phase">' + esc(phase) + "</div>";
              lastPhase = phase;
            }
            const ic = st.status === "done" ? "✓" : st.status === "blocked" ? "!" : st.status === "in_progress" ? "◌" : "○";
            const cls = st.status === "done" ? "badge-good" : st.status === "blocked" ? "badge-warn" : "badge-muted";
            stepsHtml += '<div class="step-row"><span class="badge ' + cls + '">' + ic + " " + esc(st.status) + "</span>" +
              '<div style="min-width:0;flex:1;"><div><strong>' + esc(st.title) + "</strong>" +
                (st.kind ? ' <span class="badge badge-muted">' + esc(st.kind) + "</span>" : "") +
                (st.elapsed_ms ? ' <span class="badge badge-muted">' + esc(fmtElapsed(st.elapsed_ms)) + "</span>" : "") +
              "</div>" + (st.notes ? '<div class="ref-meta">' + esc(st.notes) + "</div>" : "") + "</div></div>";
          }
          const exps = (g.experiments || []).length
            ? '<div class="exp-list"><span class="brand-sub" style="align-self:center;font-weight:600;">Executed:</span>' + g.experiments.map((ex) => '<span class="exp-chip">' + esc(ex) + "</span>").join("") + "</div>"
            : "";
          const audit = g.audit_note
            ? '<div class="callout callout--note" style="margin-top:12px;"><div class="callout-head">Audit Note</div><div class="callout-body"><p>' + esc(g.audit_note) + "</p></div></div>"
            : "";
          const brief = g.brief && g.brief.objective ? g.brief : null;
          const directives = Array.isArray(g.directives) ? g.directives : [];
          function renderBriefBox(label, items) {
            if (!Array.isArray(items) || !items.length) return "";
            return '<div class="brief-box"><div class="brief-section-label">' + esc(label) + '</div><ul class="brief-list">' +
              items.map((x) => "<li>" + esc(x) + "</li>").join("") + "</ul></div>";
          }
          let goalBodyHtml = "";
          if (brief) {
            const boxes = [
              renderBriefBox("Focus Areas", brief.focus_areas),
              renderBriefBox("Constraints", brief.constraints),
              renderBriefBox("Out of Scope / Superseded", brief.out_of_scope),
            ].filter(Boolean).join("");
            const dirsHtml = directives.length
              ? directives.map((d) => '<div><span class="badge badge-muted">' + esc(d.source || "refinement") + "</span> " + esc(d.text) + "</div>").join("")
              : "";
            const historyHtml = (g.prompt || directives.length)
              ? '<details class="brief-history"><summary>Original prompt &amp; refinements (' + directives.length + ')</summary><div class="brief-history-body">' +
                  '<div><strong>Original Prompt:</strong> ' + esc(g.prompt || "") + "</div>" + dirsHtml + "</div></details>"
              : "";
            goalBodyHtml = '<p class="brief-objective"><strong>' + esc(brief.objective) + "</strong></p>" +
              (boxes ? '<div class="brief-grid">' + boxes + "</div>" : "") + historyHtml;
          } else {
            const dirsHtml = directives.length
              ? '<ul class="brief-list" style="margin-bottom:10px;">' +
                  directives.map((d) => '<li><span class="badge badge-muted">' + esc(d.source || "refinement") + "</span> " + esc(d.text) + "</li>").join("") + "</ul>"
              : "";
            goalBodyHtml = '<p style="margin:4px 0 8px;"><strong>' + esc(g.prompt) + "</strong></p>" + dirsHtml;
          }
          return '<section class="goal-card">' +
            '<div class="article-meta"><span class="badge">Goal #' + g.id + "</span>" +
              (brief ? '<span class="badge badge-good">Refined v' + esc(brief.version || 1) + "</span>" : "") +
              (g.depth ? '<span class="badge badge-muted">' + esc(g.depth) + "</span>" : "") +
              '<span class="badge ' + (g.status === "completed" ? "badge-good" : "badge-muted") + '">' + esc(g.status) + "</span>" +
              (g.elapsed_ms ? '<span class="badge badge-muted">' + esc(fmtElapsed(g.elapsed_ms)) + "</span>" : "") +
            "</div>" +
            goalBodyHtml +
            '<div class="mini-bar" style="margin-bottom:12px;"><div class="mini-bar-fill" style="width:' + pct + '%"></div></div>' +
            stepsHtml + exps + audit + "</section>";
        }).join("");
      bindMainInteractive(main);
      return;
    }

    const idx = articles.findIndex((a) => a.slug === activeView.slug);
    const art = idx >= 0 ? articles[idx] : articles[0];
    if (!art) {
      if (crumb) crumb.textContent = "Preparing Research Report";
      main.innerHTML = '<div class="goal-card"><h2>Preparing Research Report…</h2><p class="brand-sub">Articles will appear here as the researcher publishes them.</p></div>';
      return;
    }

    const chIdx = idx >= 0 ? idx : 0;
    const chLabel = "Chapter " + pad2(chIdx + 1) + " of " + pad2(articles.length);
    if (crumb) crumb.textContent = (art.category || "Research") + " / " + art.title;

    const rendered = renderMarkdown(art.markdown || "");
    const hasToc = rendered.headings.length >= 2;
    const tocLinksHtml = rendered.headings.map((h) =>
      '<li class="' + (h.level === 3 ? "toc-h3" : "") + '"><a href="#' + esc(h.id) + '" data-toc-id="' + esc(h.id) + '">' + (h.num ? '<span class="nav-num">' + h.num + "</span> " : "") + esc(h.text) + "</a></li>"
    ).join("");
    const tocMobileHtml = hasToc
      ? '<details class="toc-box" open><summary>On This Page (' + rendered.headings.length + ')</summary><ul class="toc-list">' + tocLinksHtml + "</ul></details>"
      : "";
    const tocRailHtml = hasToc
      ? '<aside class="toc-rail"><div class="toc-rail-title">On This Page</div><ul class="toc-list">' + tocLinksHtml + "</ul></aside>"
      : "";

    const refsHtml = chapterRefsHtml(art);
    const artSourcesCount = (Array.isArray(art.citations) ? art.citations.map(Number) : []).map((id) => sourceById.get(id)).filter(Boolean).length;

    const prevArt = chIdx > 0 ? articles[chIdx - 1] : null;
    const nextArt = chIdx + 1 < articles.length ? articles[chIdx + 1] : null;
    const pagerHtml =
      '<div class="pager">' +
        (prevArt ? '<button type="button" class="pager-btn" data-go="' + esc(prevArt.slug) + '"><span class="pager-dir">← Previous Chapter</span><strong>' + esc(prevArt.title) + "</strong></button>" : "<span></span>") +
        '<button type="button" class="pager-btn pager-btn--home" data-nav-view="overview">Overview</button>' +
        (nextArt ? '<button type="button" class="pager-btn pager-btn--next" data-go="' + esc(nextArt.slug) + '"><span class="pager-dir">Next Chapter →</span><strong>' + esc(nextArt.title) + "</strong></button>" : "<span></span>") +
      "</div>";

    const wordCount = wordCountOf(art.markdown);
    main.innerHTML =
      '<div class="article-layout' + (hasToc ? " has-toc" : "") + '">' +
        '<div class="article-main">' +
          '<div class="breadcrumbs"><button type="button" class="crumb-link" data-nav-view="overview">Overview</button><span>/</span><span>' + esc(art.category || "Research") + "</span><span>/</span><span>" + chLabel + "</span></div>" +
          '<header class="article-header">' +
            '<div class="article-meta"><span class="badge">' + esc(art.category || "Research") + '</span><span class="badge badge-muted">Goal #' + (art.goal_id || 1) + '</span><span class="badge badge-muted">~' + wordCount + ' words</span><span class="badge badge-muted">' + readMins(wordCount) + ' min read</span>' + (artSourcesCount ? '<span class="badge badge-muted">' + artSourcesCount + " refs</span>" : "") + "</div>" +
            '<h1 class="article-title">' + esc(art.title) + "</h1>" +
            (art.summary ? '<div class="article-summary"><span class="article-summary-label">Key Takeaway</span>' + renderInline(art.summary) + "</div>" : "") +
          "</header>" +
          tocMobileHtml +
          '<div class="md-body">' + rendered.html + "</div>" +
          renderBenchmarks(art.benchmarks) +
          renderTimeline(art.timeline) +
          refsHtml +
          pagerHtml +
        "</div>" +
        tocRailHtml +
      "</div>";

    bindMainInteractive(main);
    setupScrollspy(rendered.headings);
  }

  function printFullReport() {
    const host = document.getElementById("print-all-container");
    if (!host) { window.print(); return; }
    const title = state.portal_title || "Deep Research Report";
    const subtitle = state.portal_subtitle || "";
    const synthItems = getSynthesisItems();

    let html = '<section class="print-cover">' +
      '<div class="print-cover-kicker">Research Report</div>' +
      '<h1 class="print-cover-title">' + esc(title) + "</h1>" +
      (subtitle ? '<p class="print-cover-sub">' + esc(subtitle) + "</p>" : "") +
      '<div class="print-cover-rule"></div>' +
      (synthItems.length
        ? '<div class="print-abstract"><h2>Abstract</h2>' + synthItems.map((p) => "<p>" + renderInline(p) + "</p>").join("") + "</div>"
        : "") +
    "</section>";

    html += '<section class="print-toc"><h2 class="print-toc-title">Contents</h2><ol class="print-toc-list">' +
      articles.map((a, idx) =>
        '<li><a href="#print-ch-' + esc(a.slug) + '"><span class="print-toc-num">' + pad2(idx + 1) + "</span>" + esc(a.title) + "</a></li>"
      ).join("") +
      (concepts.length ? '<li><a href="#print-glossary">Verified Concept Glossary (' + concepts.length + ")</a></li>" : "") +
      (sources.length ? '<li><a href="#print-references">References (' + sources.length + ")</a></li>" : "") +
    "</ol></section>";

    articles.forEach((a, idx) => {
      const rendered = renderMarkdown(a.markdown || "");
      html += '<article class="print-chapter" id="print-ch-' + esc(a.slug) + '">' +
        '<div class="print-chapter-kicker">Chapter ' + pad2(idx + 1) + (a.category ? " · " + esc(a.category) : "") + "</div>" +
        '<h1 class="print-chapter-title">' + esc(a.title) + "</h1>" +
        (a.summary ? '<div class="article-summary"><span class="article-summary-label">Key Takeaway</span>' + renderInline(a.summary) + "</div>" : "") +
        '<div class="md-body">' + rendered.html + "</div>" +
        renderBenchmarks(a.benchmarks) +
        renderTimeline(a.timeline) +
        chapterRefsHtml(a) +
      "</article>";
    });
    if (concepts.length) {
      html += '<section class="print-chapter print-appendix" id="print-glossary"><div class="print-chapter-kicker">Appendix</div><h1>Verified Concept Glossary (' + concepts.length + ")</h1>" + sortedConcepts(concepts).map(renderConceptCard).join("") + "</section>";
    }
    if (sources.length) {
      html += '<section class="print-chapter print-appendix" id="print-references"><div class="print-chapter-kicker">Appendix</div><h1>References</h1>' + sources.map((s) => renderSourceItem(s, null)).join("") + "</section>";
    }
    host.innerHTML = html;
    document.body.classList.add("print-full-report");
    const cleanup = () => {
      document.body.classList.remove("print-full-report");
      host.innerHTML = "";
      window.removeEventListener("afterprint", cleanup);
    };
    window.addEventListener("afterprint", cleanup);
    setTimeout(cleanup, 3000);
    window.print();
  }

  function toggleTheme() {
    const next = htmlEl.getAttribute("data-theme") === "light" ? "dark" : "light";
    htmlEl.setAttribute("data-theme", next);
    try { localStorage.setItem("deep_research_theme", next); } catch (e) {}
  }

  function updateReadProgress() {
    const bar = document.getElementById("read-progress");
    if (!bar) return;
    const doc = document.documentElement;
    const max = Math.max(0, (doc.scrollHeight || 0) - (window.innerHeight || doc.clientHeight || 0));
    const pct = max > 0 ? Math.min(100, Math.max(0, Math.round((window.scrollY / max) * 100))) : 0;
    bar.style.width = pct + "%";
  }

  function render() {
    renderSidebar();
    renderMain();
    updateReadProgress();
  }

  document.getElementById("search-input").addEventListener("input", (e) => {
    searchQuery = e.target.value || "";
    renderSidebar();
    if (activeView.type === "sources" || activeView.type === "concepts") renderMain();
  });
  document.getElementById("theme-btn").addEventListener("click", toggleTheme);
  document.getElementById("desktop-theme-btn")?.addEventListener("click", toggleTheme);
  document.getElementById("mobile-theme-btn")?.addEventListener("click", toggleTheme);
  document.getElementById("print-btn").addEventListener("click", () => window.print());
  document.getElementById("print-all-btn")?.addEventListener("click", printFullReport);
  document.getElementById("menu-btn").addEventListener("click", () => {
    document.getElementById("sidebar").classList.add("open");
    document.getElementById("sidebar-backdrop")?.classList.add("open");
  });
  document.getElementById("sidebar-close-btn")?.addEventListener("click", closeMobileDrawer);
  document.getElementById("sidebar-backdrop")?.addEventListener("click", closeMobileDrawer);
  document.getElementById("sidebar-toggle-btn")?.addEventListener("click", () => {
    document.getElementById("app-shell")?.classList.toggle("sidebar-collapsed");
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      closeMobileDrawer();
      hideCitePopover();
    }
  });
  window.addEventListener("scroll", () => { updateReadProgress(); scheduleViewSave(); }, { passive: true });
  window.addEventListener("beforeunload", () => saveViewState());

  render();
  if (pendingRestoreScrollY > 0 && window.scrollTo) window.scrollTo({ top: pendingRestoreScrollY });
})();
</script>
</body>
</html>
`
