// A row that changes keeps the elements that did not. Otherwise a press whose
// row is redrawn before the finger lifts is no click at all, and focus and
// opened trays go with the old elements.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { DESKTOP, PHONE, closeChatPages, goto, launchChatPages, openChat, pane, skip } from "./chat-rendering-harness.mjs";

before(launchChatPages);
after(closeChatPages);

// Presses with real input, updates the row, then releases.
async function press(page, touch, selector, update) {
  const at = await page.evaluate(async (sel) => {
    const el = document.querySelector(sel);
    el.scrollIntoView({ block: "center" });
    await new Promise((r) => setTimeout(r, 300));
    const box = el.getBoundingClientRect();
    window.pressed = el;
    window.clicks = 0;
    // Only whether the click arrives matters here, not what it starts.
    window.addEventListener("click", (e) => { if (e.target.closest(sel)) window.clicks++; e.stopImmediatePropagation(); e.preventDefault(); }, { capture: true, once: true });
    return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  }, selector);
  const cdp = await page.context().newCDPSession(page);
  if (touch) await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [at] });
  else { await page.mouse.move(at.x, at.y); await page.mouse.down(); }
  const changed = await page.evaluate(update);
  await page.waitForTimeout(60);
  if (touch) await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  else await page.mouse.up();
  await page.waitForTimeout(100);
  await cdp.detach();
  return page.evaluate((changed) => ({ changed, clicks: window.clicks, same: window.pressed.isConnected }), changed);
}
// The last message of the main chat, then of an open session, says something else.
const editMain = () => {
  const entry = testShared.sup.entries.at(-1), row = document.querySelector(`#super-thread .msg[data-id="${entry.id}"]`);
  entry.text = entry.text.replace("继续", "接着");
  testShared.renderSuper({ force: true });
  return row.textContent.includes("接着");
};
const editPane = () => {
  const thread = document.querySelector("#thread"), msgs = thread._renderedMsgs, last = msgs.findLastIndex((m) => m.kind === "assistant");
  testShared.drawThread(msgs.map((m, i) => i === last ? { ...m, text: m.text + "\n\n样例" } : m), thread);
  return [...thread.querySelectorAll(".msg.assistant")].at(-1).textContent.includes("样例");
};
const TARGETS = [
  ["quote", '[data-id="LAST"] .re-btn', editMain], ["option", '[data-id="LAST"] .reply-opt', editMain], ["copy", '[data-id="LAST"] [data-copy]', editMain],
  ["session quote", ".re-btn", editPane], ["session copy", "[data-copy], [data-x-copy], .msg-acts button:first-child", editPane],
];
for (const [name, viewport] of [["mouse", DESKTOP], ["touch", PHONE]]) {
  for (const [button, selector, update] of TARGETS) {
    test(`${name}: a press on ${button} counts although the row changes before it is released`, { skip, timeout: 60000 }, async (t) => {
      const page = await openChat(t, viewport), side = update === editPane, thread = side ? "#thread" : "#super-thread";
      if (side) await goto(page, pane(1), thread);
      const exact = await page.evaluate(([thread, selector]) => {
        const msg = [...document.querySelectorAll(thread + " .msg.assistant")].at(-1);
        // A phone shows the buttons of a tapped message.
        msg.classList.add("show-time");
        const el = (msg.closest(".ext-msg-wrap") || msg.closest(".say")).querySelector(selector.replace("LAST", msg.dataset.id));
        el.id = "press-target";
        return !!el;
      }, [thread, selector]);
      assert.ok(exact);
      assert.deepEqual(await press(page, viewport === PHONE, "#press-target", update), { changed: true, clicks: 1, same: true });
    });
  }
}

test("a message that took the place of another does not get its buttons", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  await goto(page, pane(1), "#thread");
  const got = await page.evaluate(() => {
    const thread = document.querySelector("#thread"), msgs = thread._renderedMsgs, last = msgs.findLastIndex((m) => m.kind === "assistant");
    const button = () => [...thread.querySelectorAll(".msg.assistant")].at(-1).closest(".ext-msg-wrap").querySelector(".re-btn");
    const before = button();
    testShared.drawThread(msgs.map((m, i) => i === last ? { ...m, text: "另一条消息" } : m), thread);
    return { replaced: button() !== before, gone: !before.isConnected };
  });
  assert.deepEqual(got, { replaced: true, gone: true });
});

test("the end of the just-answered highlight only drops its class", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(async () => {
    const s = testShared, id = s.sup.entries.at(-1).id, msg = () => document.querySelector(`#super-thread .msg[data-id="${id}"]`);
    msg().querySelector(".reply-opt").click();
    for (let i = 0; i < 100 && !msg().querySelector(".just-settled"); i++) await new Promise((r) => setTimeout(r, 10));
    const before = msg(), pill = before.querySelector(".settled-pill"), highlighted = pill?.classList.contains("just-settled");
    before.querySelector(".settled-opts-toggle").click(); // opens the tray
    before.querySelector(".re-btn").focus();
    const focused = document.activeElement;
    await new Promise((r) => setTimeout(r, 700));
    s.renderSuper({ force: true });
    return { highlighted, same: msg() === before && before.contains(pill), highlight: pill.classList.contains("just-settled"),
      open: !!before.querySelector(".settled-block.is-open"), focus: document.activeElement === focused && focused.matches(".re-btn") };
  });
  assert.deepEqual(got, { highlighted: true, same: true, highlight: false, open: true, focus: true });
});

test("main chat rows updated in place equal rows drawn anew", { skip, timeout: 120000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(() => {
    const s = testShared, box = document.querySelector("#super-thread");
    let seed = 11, n = 0;
    const rnd = (k) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % k; };
    const PARTS = ["改了。", "\n\n- 一\n- 二", "\n\n```js\nconst a = 1;\n```", "\n\n| a | b |\n| - | - |\n| 1 | 2 |", " [文档](https://example.com/a)", "\n\n**粗体**"];
    const html = () => {
      const copy = box.cloneNode(true);
      copy.querySelectorAll("*").forEach((node) => { for (const a of ["style", "data-scrollable"]) node.removeAttribute(a); });
      // The order of class names means nothing.
      copy.querySelectorAll("[class]").forEach((node) => { node.className = [...node.classList].sort().join(" "); });
      return [...copy.children].map((row) => row.outerHTML);
    };
    const bad = [], kept = [];
    for (let step = 0; step < 150; step++) {
      const entries = s.sup.entries, e = entries[entries.length - 1 - rnd(8)], pins = s.sup.pinned ||= [], op = rnd(7);
      if (op < 2) e.text += PARTS[rnd(PARTS.length)];
      else if (op === 2) { const at = pins.findIndex((p) => p.id === e.id); at < 0 ? pins.push({ id: e.id, text: e.text }) : pins.splice(at, 1); }
      else if (op === 3 && e.role !== "user") e.options = [["甲", "乙"], ["乙"], ["甲", "乙", "丙"], undefined][rnd(4)];
      else if (op === 4) entries.push({ id: "z" + ++n, role: rnd(2) ? "collie" : "user", thread: "chat:main", at: new Date().toISOString(), text: `新消息 ${n}`, ...(rnd(2) ? { options: ["甲", "乙"] } : {}) });
      else if (op === 5 && e.role !== "user") e.files = rnd(2) ? [{ name: "a.go", path: "/tmp/a.go" }] : undefined;
      else e.receipt = e.role === "user" ? [{ state: "sending" }, { state: "failed" }, { state: "queued" }, undefined][rnd(4)] : undefined;
      const rows = new Set(box.children);
      s.renderSuper({ force: true });
      const inPlace = html();
      kept.push([...box.children].filter((r) => rows.has(r)).length / box.children.length);
      box.replaceChildren();
      s.renderSuper({ force: true });
      const anew = html(), at = anew.findIndex((row, i) => row !== inPlace[i]);
      if (at >= 0 || anew.length !== inPlace.length) bad.push([step, op, inPlace[at], anew[at]]);
    }
    return { bad: bad.slice(0, 2), wrong: bad.length, kept: Math.min(...kept) };
  });
  assert.deepEqual(got.bad, []);
  assert.ok(got.kept > 0.9, `kept ${got.kept}`);
});
