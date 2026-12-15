import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { mainChatScrollStub } from "./main-chat-stubs.mjs";

const app = readAppSource();
const unread = readFileSync(new URL("../../web/chat-unread.js", import.meta.url), "utf8");
const snapshot = { id: "e8", first_unread: "e15", latest: "e42", unread: 3 };

function section(first, last) {
  const start = app.indexOf(first);
  const end = app.indexOf(last, start + first.length);
  assert.ok(start >= 0 && end > start);
  return app.slice(start, end);
}
function runUnread(ctx, code) {
  vm.runInContext(unread, ctx);
  return vm.runInContext(code, ctx);
}
function context(values = {}) {
  const ctx = vm.createContext({
    window: {}, crypto: globalThis.crypto, AbortSignal,
    mainChatScroll: mainChatScrollStub(), renderResourceAlerts() {},
    ...values,
  });
  vm.runInContext(unread, ctx);
  ctx.readingHistory ??= false;
  ctx.entryScrolling ??= false;
  ctx.readPlacement ??= 0;
  ctx.jumpPinned ??= false;
  ctx.jumpPinId ??= "";
  return ctx;
}

test("read-position receipts cannot rewind the shared watermark", () => {
  const read = context().window.duomuChatUnread.create();
  assert.equal(read.receive(snapshot), true);
  read.jump();
  assert.equal(read.receive({ ...snapshot, latest: "e50", unread: 4 }), true);
  assert.equal(read.stage(), "bottom");

  assert.equal(read.receive({ id: "e15", first_unread: "e21", latest: "e50", unread: 3 }), true);
  assert.equal(read.stage(), "unread");
  assert.equal(read.receive(snapshot), false);
  assert.equal(read.read.id, "e15");
  read.jump();
  read.reopen();
  assert.equal(read.stage(), "unread");
});


test("main chat rejects stale returns and keeps the arrow direction until the animation finishes", () => {
  let anchor = {}, top = -36, unreadCount = 0, divider;
  const sc = { scrollTop: 0, scrollHeight: 500, clientHeight: 500 };
  const classes = new Set();
  const button = { hidden: false, dataset: {}, classList: { toggle(name, on) { on ? classes.add(name) : classes.delete(name); } }, setAttribute() {} };
  const badge = {};
  const ctx = context({
    $: (selector) => ({ "#super-jump": button, "#super-thread": { parentElement: sc },
      "#super-unread-count": badge, "#super-unread-separator": divider })[selector],
    view: "collie", pendingOpen: false, SUPER_JUMP_DIST: 160, document: {},
    superRead: { stage: () => unreadCount ? "unread" : "bottom", get unread() { return unreadCount; },
      waterline: () => ({ firstUnread: "", unread: unreadCount }) },
    chatEntries: () => [],
    duomuAnchorElement: () => anchor, duomuAnchorTop: () => top,
    superJumpBack: { anchorId: "e15", scrollTop: 200 }, superJumping: null,
  });
  const update = vm.runInContext(`
    ${section("  function rememberSuperJumpBack(", "  function markSuperRead(")}
    updateSuperJump;
  `, ctx);

  update();
  assert.equal(button.hidden, true);
  sc.scrollHeight = 1000;
  sc.scrollTop = 500;
  update();
  assert.equal(button.dataset.stage, "return"); // The negative target clamps to the top.
  ctx.superJumping = { stage: "return", pointsUp: true };
  sc.scrollTop = 250;
  update();
  assert.equal(classes.has("points-up"), true);
  ctx.superJumping = null;
  update();
  assert.equal(classes.has("points-up"), false);

  top = 200;
  anchor = null;
  sc.scrollTop = 495;
  update();
  assert.equal(ctx.superJumpBack, null);
  assert.equal(button.hidden, true);
  sc.scrollTop = 420;
  update();
  assert.equal(button.hidden, true); // A stale anchor cannot keep the 4px threshold.

  unreadCount = 3;
  sc.scrollTop = 0;
  update();
  assert.equal(button.dataset.stage, "unread");
  assert.equal(classes.has("points-up"), true);
});


test("a local progressive-read echo advances the cursor without resetting jumped", () => {
  const ctx = context();
  const r = runUnread(ctx, `
    const r = window.duomuChatUnread.create();
    r.receive({ id: "e10", first_unread: "e11", latest: "e14", unread: 4 });
    r.jump();
    r;
  `);
  assert.equal(r.stage(), "bottom"); // jumped flips the arrow toward latest
  // The server echoes the cursor after the user's own /api/super/read POST.
  r.receive({ id: "e12", first_unread: "e13", latest: "e14", unread: 2 }, { localProgress: true });
  assert.equal(r.stage(), "bottom", "jumped survives a local read echo");
  assert.equal(r.unread, 2);

  // A genuinely new external unread boundary still resets jumped.
  r.receive({ id: "e12", first_unread: "e99", latest: "e14", unread: 3 });
  assert.equal(r.stage(), "unread");
});

test("saveSuperRead passes localProgress and never rebuilds the thread", () => {
  const src = readFileSync(new URL("../../web/app-main-chat-history.js", import.meta.url), "utf8");
  const save = src.slice(src.indexOf("async function saveSuperRead"), src.indexOf("function superMessage"));
  assert.match(save, /receive\(next,\s*\{\s*localProgress:\s*true\s*\}\)/);
  assert.doesNotMatch(save, /renderSuper/);
});
