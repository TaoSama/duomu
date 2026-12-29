// A press on a conversation counts for what was pressed: redraws wait until it
// is over, and nothing that arrived meanwhile is lost.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { DESKTOP, PHONE, closeChatPages, goto, launchChatPages, openChat, pane, skip } from "./chat-rendering-harness.mjs";

before(launchChatPages);
after(closeChatPages);
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Marks a button of the last answer; returns its middle.
const aim = (page, thread, selector) => page.evaluate(async ([thread, selector]) => {
  const msg = [...document.querySelectorAll(thread + " .msg.assistant")].at(-1);
  msg.classList.add("show-time"); // a phone shows the buttons of a tapped message
  const el = (msg.closest(".ext-msg-wrap") || msg.closest(".say")).querySelector(selector);
  el.scrollIntoView({ block: "center" });
  await new Promise((r) => setTimeout(r, 300));
  window.pressed = el;
  window.clicks = 0;
  addEventListener("click", (e) => { if (el.contains(e.target)) window.clicks++; }, true);
  const box = el.getBoundingClientRect();
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
}, [thread, selector]);
async function finger(page, touch) {
  const cdp = await page.context().newCDPSession(page);
  const send = (type, at) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints: at ? [at] : [] });
  return touch
    ? { down: (at) => send("touchStart", at), move: (at) => send("touchMove", at), up: () => send("touchEnd") }
    : { down: async (at) => { await page.mouse.move(at.x, at.y); await page.mouse.down(); }, move: (at) => page.mouse.move(at.x, at.y, { steps: 4 }), up: () => page.mouse.up() };
}
// What the hub would bring: new objects, drawn the way a snapshot is.
const update = (page, side, word) => page.evaluate(([side, word]) => {
  const s = testShared;
  if (!side) {
    s.sup.entries = s.sup.entries.map((e, i, all) => i === all.length - 1 ? { ...e, text: e.text + "\n\n" + word } : e);
    s.renderSuper();
    return;
  }
  const thread = document.querySelector("#thread"), last = thread._msgs.findLastIndex((m) => m.kind === "assistant");
  thread._msgs = thread._msgs.map((m, i) => i === last ? { ...m, text: m.text + "\n\n" + word } : m);
  thread._redraw();
}, [side, word]);
const shows = (page, side, word) => page.evaluate(([sel, word]) => document.querySelector(sel).textContent.includes(word), [side ? "#thread" : "#super-thread", word]);
const state = (page) => page.evaluate(() => ({ clicks: window.clicks, same: window.pressed.isConnected }));

const TARGETS = [["quote", ".re-btn", false], ["option", ".reply-opt", false], ["copy", "[data-copy]", false],
  ["session quote", ".re-btn", true], ["session copy", ".msg-acts button:first-child", true]];
for (const [name, viewport] of [["mouse", DESKTOP], ["touch", PHONE]]) {
  const touch = viewport === PHONE;
  for (const [button, selector, side] of TARGETS) {
    test(`${name}: a press on ${button} counts although the message changes before it is released`, { skip, timeout: 60000 }, async (t) => {
      const page = await openChat(t, viewport);
      if (side) await goto(page, pane(1), "#thread");
      const at = await aim(page, side ? "#thread" : "#super-thread", selector), hand = await finger(page, touch);
      await hand.down(at);
      // Several, as while an answer is being written.
      for (const word of ["新内容一", "新内容二", "新内容三"]) { await update(page, side, word); await wait(40); }
      assert.deepEqual(await state(page), { clicks: 0, same: true }, "held");
      assert.equal(await shows(page, side, "新内容一"), false);
      await hand.up();
      await wait(300);
      assert.equal((await state(page)).clicks, 1);
      // Answering brings the demo hub's own copy of the messages, without the
      // words added here; the page then has to show that one.
      const inData = (word) => page.evaluate(([side, word]) => (side ? testShared.threadMsgs(document.querySelector("#thread")) : testShared.sup.entries)
        .some((m) => m.text?.includes(word)), [side, word]);
      for (const word of ["新内容一", "新内容二", "新内容三"]) {
        const expected = await inData(word);
        if (button !== "option") assert.ok(expected);
        assert.equal(await shows(page, side, word), expected, word);
      }
    });
  }

  for (const side of [false, true]) {
    test(`${name}: a ${side ? "session" : "main chat"} press held for long, or turned into a drag, lets updates through`, { skip, timeout: 60000 }, async (t) => {
      const page = await openChat(t, viewport);
      if (side) await goto(page, pane(1), "#thread");
      const at = await aim(page, side ? "#thread" : "#super-thread", ".re-btn"), hand = await finger(page, touch);
      const scroll = await page.evaluate((sel) => { const el = testShared.scroller(document.querySelector(sel)); return el.scrollTop; }, side ? "#thread" : "#super-thread");
      await hand.down(at);
      await update(page, side, "等一等");
      await wait(500);
      assert.equal(await shows(page, side, "等一等"), false);
      // A finger resting on the main chat may be about to select text: that
      // hold is older and ends with the finger or after five seconds.
      if (touch && !side) { await hand.up(); await wait(200); } else await wait(700);
      assert.equal(await shows(page, side, "等一等"), true);
      if (!(touch && !side)) { await hand.up(); await wait(200); }

      const again = await aim(page, side ? "#thread" : "#super-thread", ".re-btn");
      await hand.down(again);
      await update(page, side, "拖一拖");
      for (let i = 1; i <= 6; i++) { await hand.move({ x: again.x, y: again.y + i * 12 }); await wait(16); }
      await wait(200);
      assert.equal(await shows(page, side, "拖一拖"), true, "shown while still dragging");
      await hand.up();
      if (touch) assert.notEqual(await page.evaluate((sel) => testShared.scroller(document.querySelector(sel)).scrollTop, side ? "#thread" : "#super-thread"), scroll, "it scrolled");
    });
  }
}

for (const side of [false, true]) {
  test(`a long touch in the ${side ? "session" : "main chat"} presses the button it came down on, or none`, { skip, timeout: 60000 }, async (t) => {
    const page = await openChat(t, PHONE), hand = await finger(page, true);
    if (side) await goto(page, pane(1), "#thread");
    const thread = side ? "#thread" : "#super-thread";
    // Puts another element in place of the pressed one: the same button, or that of another message.
    const replace = (other) => page.evaluate((other) => {
      const next = window.pressed.cloneNode(true);
      if (other) for (const name of Object.keys(next.dataset)) next.dataset[name] += "-other";
      window.pressed.replaceWith(next);
      window.pressed = next;
      window.clicks = 0;
      next.addEventListener("click", () => window.clicks++);
    }, other);
    for (const [other, clicks] of [[false, 1], [true, 0]]) {
      const at = await aim(page, thread, "[data-copy]");
      await hand.down(at);
      await wait(1100); // longer than a press holds redraws
      await replace(other);
      await hand.up();
      await wait(300);
      assert.equal(await page.evaluate(() => window.clicks) > 0, clicks > 0, other ? "another button" : "the same button");
      await page.touchscreen.tap(at.x, at.y);
      await wait(100);
      assert.ok(await page.evaluate(() => window.clicks) > clicks, "the next tap counts");
    }
  });
}

test("a second finger ends the hold at once", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, PHONE);
  await goto(page, pane(1), "#thread");
  const at = await aim(page, "#thread", ".re-btn"), cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ ...at, id: 0 }] });
  await update(page, true, "两指");
  assert.equal(await shows(page, true, "两指"), false);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ ...at, id: 0 }, { x: at.x, y: at.y - 120, id: 1 }] });
  await wait(50);
  assert.equal(await shows(page, true, "两指"), true);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
});

test("going back or forward without a new hash ends the hold", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  await goto(page, pane(1), "#thread");
  await page.evaluate(() => history.pushState(history.state, ""));
  const at = await aim(page, "#thread", ".re-btn");
  await page.mouse.move(at.x, at.y);
  await page.mouse.down();
  await update(page, true, "后退");
  assert.equal(await shows(page, true, "后退"), false);
  await page.evaluate(() => new Promise((r) => { addEventListener("popstate", () => setTimeout(r), { once: true }); history.back(); }));
  assert.equal(await shows(page, true, "后退"), true);
  await page.mouse.up();
});

test("the space key counts like a press, and Enter is not held", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  await goto(page, pane(1), "#thread");
  await aim(page, "#thread", ".msg-acts button:first-child");
  await page.evaluate(() => window.pressed.focus());
  await page.keyboard.down(" ");
  await update(page, true, "空格");
  assert.equal(await shows(page, true, "空格"), false);
  await page.keyboard.up(" ");
  await wait(200);
  assert.equal((await state(page)).clicks, 1);
  assert.equal(await shows(page, true, "空格"), true);
  await aim(page, "#thread", ".msg-acts button:first-child");
  await page.evaluate(() => window.pressed.focus());
  await page.keyboard.down("Enter");
  await update(page, true, "回车");
  await wait(50);
  assert.equal((await state(page)).clicks, 1);
  assert.equal(await shows(page, true, "回车"), true);
  await page.keyboard.up("Enter");
});

test("text selected with the mouse stays selected while updates arrive, and they show afterwards", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  await goto(page, pane(1), "#thread");
  const box = await page.evaluate(() => {
    const p = [...document.querySelectorAll("#thread .msg.assistant p")].at(-1);
    p.scrollIntoView({ block: "center" });
    const range = document.createRange(); range.selectNodeContents(p);
    const r = range.getClientRects()[0];
    return { x: r.x + 2, y: r.y + r.height / 2, w: r.width };
  });
  await page.mouse.move(box.x, box.y);
  await page.mouse.down();
  await page.mouse.move(box.x + Math.min(120, box.w - 4), box.y, { steps: 8 });
  await update(page, true, "选区");
  await wait(1200);
  await page.mouse.up();
  assert.ok((await page.evaluate(() => String(getSelection()))).length > 2);
  assert.equal(await shows(page, true, "选区"), false);
  await page.evaluate(() => getSelection().removeAllRanges());
  await wait(300);
  assert.equal(await shows(page, true, "选区"), true);
});

test("leaving the page mid-press holds nothing back", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  await goto(page, pane(1), "#thread");
  await page.mouse.move(...Object.values(await aim(page, "#thread", ".re-btn")));
  await page.mouse.down();
  await goto(page, pane(2), "#thread");
  const got = await page.evaluate(() => {
    const thread = document.querySelector("#thread");
    return { held: testShared.pressedOn(thread), deferred: !!thread._deferredThreadDraw, right: thread._renderedMsgs.length === testShared.threadMsgs(thread).length };
  });
  await page.mouse.up();
  assert.deepEqual(got, { held: false, deferred: false, right: true });
});

// Two answers in the same second, then what the hub changes under the press.
// A click may only ever act on the message that was under the finger.
const AT = "2026-01-02T03:04:05Z";
const CASES = {
  "a message with the same beginning is put before it": (a, b) => [{ ...a, text: "甲" }, { ...a }, { ...b }],
  "it is deleted and the next one goes on": (a, b) => [{ ...b, text: b.text + "，后续" }],
  "another message takes its place": (a, b) => [{ ...a, text: "丙：完全无关" }, { ...b }],
};
for (const [what, next] of Object.entries(CASES)) {
  for (const action of ["quote", "prompt"]) {
    test(`${action}: the pressed message is the one used when ${what}`, { skip, timeout: 60000 }, async (t) => {
      const page = await openChat(t, DESKTOP);
      await goto(page, pane(1), "#thread");
      const at = await page.evaluate(async ([AT, action]) => {
        const thread = document.querySelector("#thread");
        window.a = { kind: "assistant", at: AT, text: "甲：第一条", turn_done: true };
        window.b = { kind: "assistant", at: AT, text: "乙：第二条", turn_done: true };
        window.base = [...thread._msgs, { kind: "user", at: AT, text: "问" }];
        thread._msgs = [...window.base, window.a, window.b];
        thread._redraw();
        const wrap = [...thread.querySelectorAll(".ext-msg-wrap")].find((el) => el.querySelector(".msg").textContent.includes("甲：第一条"));
        const el = wrap.querySelector(action === "quote" ? ".re-btn" : ".msg-acts [data-prompt-button]");
        el.scrollIntoView({ block: "center" });
        // The text a prompt would run with.
        const model = window.duomuPromptButtonModel || window.duomuPromptButtons, strip = model?.stripAllMarkers;
        window.used = [];
        if (strip) model.stripAllMarkers = (text) => { window.used.push(text); return strip(text); };
        await new Promise((r) => setTimeout(r, 200));
        const r = el.getBoundingClientRect();
        return { x: r.x + r.width / 2, y: r.y + r.height / 2 };
      }, [AT, action]);
      await page.mouse.move(at.x, at.y);
      await page.mouse.down();
      await page.evaluate((src) => {
        const thread = document.querySelector("#thread");
        window.used.length = 0;
        thread._msgs = [...window.base, ...(0, eval)(src)(window.a, window.b)];
        thread._redraw();
      }, String(next));
      await wait(60);
      await page.mouse.up();
      await wait(250);
      const got = await page.evaluate((action) => action === "quote"
        ? [document.querySelector("#re-draft")?.textContent || "", testShared.superDraft().reply?.text || ""].join("|") : window.used[0], action);
      assert.match(got, /甲：第一条/);
      assert.doesNotMatch(got, /乙|丙/);
      // At rest again every button names the message it stands under.
      const wrong = await page.evaluate(() => [...document.querySelectorAll("#thread .ext-msg-wrap")].filter((wrap) => {
        const msg = wrap.querySelector(".msg"), found = testShared.nonMainShare.messageFor(msg.dataset.id, msg);
        const ids = [...wrap.querySelectorAll("[data-quote-main]")].map((b) => b.dataset.quoteMain);
        return !found || !msg.textContent.replace(/\s/g, "").includes(found.msg.text.replace(/\s/g, "").slice(0, 6).replace(/[#*`|>-].*/, "")) || ids.some((id) => id !== msg.dataset.id);
      }).length);
      assert.equal(wrong, 0);
      assert.equal(await page.evaluate(() => new Set([...document.querySelectorAll("#thread .msg[data-id]")].map((m) => m.dataset.id)).size === document.querySelectorAll("#thread .msg[data-id]").length), true, "no two messages share an id");
    });
  }
}

test("an older page that arrives together with a longer last message leaves every row numbered right", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(() => {
    const el = document.querySelector("#x-thread"), s = testShared;
    const make = (n) => ({ kind: n % 2 ? "assistant" : "user", at: `2026-01-02T03:0${n}:00Z`, text: `第 ${n} 条` });
    const msgs = [3, 4, 5, 6, 7].map(make);
    s.drawThread(msgs, el);
    s.drawThread([make(1), make(2), ...msgs.slice(0, -1), { ...msgs.at(-1), text: "第 7 条，更长" }], el);
    return [...el.querySelectorAll(".msg[data-x-msg]")].map((m) => [Number(m.dataset.xMsg), m.textContent.trim()]);
  });
  assert.deepEqual(got, [1, 2, 3, 4, 5, 6, 7].map((n, i) => [i, `第 ${n} 条` + (n === 7 ? "，更长" : "")]));
});
