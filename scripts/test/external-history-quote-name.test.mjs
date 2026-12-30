import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "./page-vm.mjs";

const source = readFileSync(new URL("../../web/app-external-session-actions.js", import.meta.url), "utf8");

function fixture({ historyEntry, histName } = {}) {
  const location = { hash: "#/x/h:h1" };
  let reply = null;
  const shared = {
    ext: [], extCur: "h:h1", view: "ext",
    $: () => null,
    historyEntry: historyEntry ?? (() => undefined),
    histName,
    // extName would degrade to cwd basename / agent kind, which histName must beat.
    extName: (row) => row.title || row.cwd?.split("/").pop() || row.kind,
    markKey: () => "k", plainLine: (v) => String(v || "").replace(/\n/g, " ").trim(),
    esc: (v) => String(v), ico: () => "", toast() {}, copyText: async () => true,
    setReply: (value) => { reply = value; }, replayClass() {},
    route() { if (location.hash === "#/duomu") { shared.view = "collie"; shared.extCur = null; } },
  };
  const context = vm.createContext({
    document: { addEventListener() {} }, window: { addEventListener() {} }, location,
    setTimeout: (fn) => { fn(); return 1; }, clearTimeout() {},
    duomuApp: { register(fn) {
      const module = fn(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
  });
  vm.runInContext(source, context);
  return { shared, location, reply: () => reply };
}

test("a missing history record names a generic source without leaking the h: route id", () => {
  const f = fixture({ historyEntry: () => undefined });
  f.shared.quoteSelectionToDuomu("边界用例");
  const who = f.reply().who;
  assert.match(who, /外部会话/);
  assert.doesNotMatch(who, /h1|h:|h h1/);
  assert.match(who, /已结束的会话/);
  assert.equal(f.reply().text, "边界用例");
});

test("a present history record prefers the canonical histName over the ext name", () => {
  const record = { id: "h1", kind: "codex", title: "", name: "人工命名的会话", cwd: "/srv/shop-api" };
  const f = fixture({
    historyEntry: (id) => (id === "h1" ? record : undefined),
    histName: (h) => h.name, // manual name wins while title is empty
  });
  f.shared.quoteSelectionToDuomu("片段");
  const who = f.reply().who;
  assert.match(who, /人工命名的会话/);
  assert.doesNotMatch(who, /shop-api|codex|h1/);
});

test("a titled history record quotes under its real title", () => {
  const record = { id: "h1", kind: "claude", title: "补齐订单分页回归用例", name: "auto-123", cwd: "/a/b" };
  const f = fixture({
    historyEntry: (id) => (id === "h1" ? record : undefined),
    histName: (h) => h.title,
  });
  f.shared.quoteSelectionToDuomu("补齐");
  assert.match(f.reply().who, /补齐订单分页回归用例/);
  assert.doesNotMatch(f.reply().who, /h1|h:/);
});
