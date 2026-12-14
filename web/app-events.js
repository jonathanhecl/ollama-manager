"use strict";

// One shared SSE connection per browser tab.
//
// Every live panel used to open its own EventSource. Browsers only allow six
// HTTP/1.1 connections per origin, so two or three tabs of the app filled the
// pool with idle streams and ordinary fetches (opening a chat session, for
// example) queued forever with no error. All feeds now travel over /api/events
// and handlers subscribe by event name.

let appEventsSource = null;
let appEventsRetryMs = 1000;
let appEventsRetryTimer = null;
let appEventsAttached = new Set();
const appEventHandlers = new Map();
// Session id the connection is currently tailing for live stream events.
let appEventsSession = "";

function onAppEvent(name, handler) {
  if (!name || typeof handler !== "function") return;
  let list = appEventHandlers.get(name);
  if (!list) {
    list = [];
    appEventHandlers.set(name, list);
  }
  list.push(handler);
  attachAppEvent(name);
}

function dispatchAppEvent(name, ev) {
  const list = appEventHandlers.get(name);
  if (!list) return;
  for (const handler of list.slice()) {
    try {
      handler(ev);
    } catch (e) {
      console.error(`[events] ${name} handler failed:`, e);
    }
  }
}

function attachAppEvent(name) {
  const es = appEventsSource;
  if (!es || appEventsAttached.has(name)) return;
  appEventsAttached.add(name);
  es.addEventListener(name, (ev) => dispatchAppEvent(name, ev));
}

function ensureAppEvents() {
  if (typeof document !== "undefined" && document.readyState === "loading") return;
  if (appEventsSource || typeof EventSource === "undefined") return;
  if (appEventsRetryTimer) {
    clearTimeout(appEventsRetryTimer);
    appEventsRetryTimer = null;
  }
  const url = appEventsSession
    ? `/api/events?session=${encodeURIComponent(appEventsSession)}`
    : "/api/events";
  let es;
  try {
    es = new EventSource(url, { withCredentials: true });
  } catch {
    scheduleAppEventsReconnect();
    return;
  }
  appEventsSource = es;
  appEventsAttached = new Set();
  for (const name of appEventHandlers.keys()) attachAppEvent(name);
  es.onopen = () => {
    if (appEventsSource !== es) return;
    appEventsRetryMs = 1000;
  };
  es.onerror = () => {
    if (appEventsSource !== es) return;
    es.close();
    appEventsSource = null;
    appEventsAttached = new Set();
    scheduleAppEventsReconnect();
  };
}

function scheduleAppEventsReconnect() {
  if (appEventsRetryTimer) return;
  const delay = appEventsRetryMs;
  appEventsRetryMs = Math.min(appEventsRetryMs * 2, 30000);
  appEventsRetryTimer = setTimeout(() => {
    appEventsRetryTimer = null;
    ensureAppEvents();
  }, delay);
}

// setAppEventsSession switches the connection to tail another session's live
// stream; an empty id keeps only the global feeds.
function setAppEventsSession(id) {
  const next = id ? String(id) : "";
  if (next === appEventsSession) return;
  appEventsSession = next;
  if (appEventsSource) {
    const old = appEventsSource;
    appEventsSource = null;
    appEventsAttached = new Set();
    old.close();
  }
  ensureAppEvents();
}

function startAppEvents() {
  ensureAppEvents();
}

if (typeof document !== "undefined") {
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", startAppEvents);
  } else {
    startAppEvents();
  }
}
