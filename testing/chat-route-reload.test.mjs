import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");
const chatSrc = fs.readFileSync(path.join(rootDir, "web", "app-chat.js"), "utf8");

function extractFunction(src, name) {
  const sig = `function ${name}(`;
  const start = src.indexOf(sig);
  assert.notEqual(start, -1, `Could not find ${sig}`);
  const braceStart = src.indexOf("{", start);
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

function makeSandbox(pathname) {
  const stored = new Map([
    ["ollama_manager_active_chat_session", JSON.stringify({
      sessionId: "s1",
      messages: [{ id: "m1", role: "assistant", content: "hi" }],
      input: "",
      attachments: [],
    })],
  ]);
  const ctx = {
    window: { location: { pathname } },
    sessionStorage: {
      getItem: (k) => stored.get(k) || null,
      removeItem: (k) => stored.delete(k),
    },
    JSON,
  };
  vm.createContext(ctx);
  vm.runInContext(
    `const CHAT_SESSION_STORAGE_KEY = "ollama_manager_active_chat_session";\nlet pendingChatSessionOpenId = null;\n${extractFunction(chatSrc, "restoreActiveChatSession")}`,
    ctx,
  );
  return ctx;
}

test("restoreActiveChatSession does not restore a chat on /", () => {
  const ctx = makeSandbox("/");
  assert.equal(ctx.restoreActiveChatSession(), false);
  assert.equal(vm.runInContext("pendingChatSessionOpenId", ctx), null);
});

test("restoreActiveChatSession still restores a chat on /chat routes", () => {
  const ctx = makeSandbox("/chat/model-key");
  assert.equal(ctx.restoreActiveChatSession(), true);
  assert.equal(vm.runInContext("pendingChatSessionOpenId", ctx), "s1");
});
