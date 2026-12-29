// Root tabs on the phone stay drawn when left: coming back must not rebuild
// them, move their scroll position or disturb the tab on screen.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const tap = async (page, tab, wait = 400) => {
  await page.locator(`[data-mob-tab="${tab}"]`).tap();
  await page.waitForTimeout(wait);
};
const parked = (page) => page.evaluate(() => [...document.querySelectorAll("[data-parked]")].map((view) => view.id).sort());
const visible = (page) => page.evaluate(() => [...document.querySelectorAll(".main > .view:not([hidden])")].map((view) => view.id));
const box = (page, sel) => page.evaluate((s) => {
  const r = document.querySelector(s).getBoundingClientRect();
  return { top: Math.round(r.top), height: Math.round(r.height) };
}, sel);
// Counts nodes added under a view, and whole-list rewrites, while fn runs.
async function mutationsDuring(page, sel, fn) {
  await page.evaluate((s) => {
    window.__added = 0;
    window.__mo = new MutationObserver((list) => { for (const m of list) window.__added += m.addedNodes.length; });
    window.__mo.observe(document.querySelector(s), { childList: true, subtree: true });
  }, sel);
  await fn();
  return page.evaluate(() => { window.__mo.disconnect(); return window.__added; });
}

test("tabs are drawn while idle after the start, without touching the page title or the visible tab", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelectorAll("[data-parked]").length >= 4);
  assert.deepEqual(await visible(page), ["v-duomu"]);
  assert.ok((await parked(page)).includes("v-more"));
  assert.equal(await page.evaluate(() => document.querySelectorAll("#v-more .mob-row").length > 8), true);
  assert.equal(await page.evaluate(() => /工作台|今天/.test(document.title)), false);
});

test("a parked tab takes no room, no taps and no focus", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  const chat = await box(page, "#v-duomu");
  for (const tab of ["more", "today", "tasks", "inbox"]) {
    await tap(page, tab);
    const [id] = await visible(page);
    assert.deepEqual(await box(page, "#" + id), chat, `${tab} fills the same area as the chat did`);
  }
  await tap(page, "more");
  const hit = await page.evaluate(() => {
    const out = [];
    for (let y = 80; y < innerHeight - 100; y += 40) out.push(document.elementFromPoint(195, y)?.closest(".view")?.id);
    return [...new Set(out)];
  });
  assert.deepEqual(hit, ["v-more"]);
  const focused = await page.evaluate(() => {
    document.querySelector("#super-input").focus();
    return document.activeElement?.id;
  });
  assert.notEqual(focused, "super-input");
});

test("coming back to a tab adds no nodes and keeps its scroll position", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  for (const tab of ["today", "more", "chat"]) await tap(page, tab);
  await page.evaluate(() => { document.querySelector("#super-thread").parentElement.scrollTop -= 300; });
  await page.waitForTimeout(200);
  const top = () => page.evaluate(() => Math.round(document.querySelector("#super-thread").parentElement.scrollTop));
  const before = await top();
  await tap(page, "more");
  assert.equal(await mutationsDuring(page, "#more-body", async () => { await tap(page, "chat"); await tap(page, "more"); }), 0);
  assert.equal(await mutationsDuring(page, "#super-thread", () => tap(page, "chat")), 0);
  assert.equal(await top(), before);
  await tap(page, "more");
  assert.equal(await mutationsDuring(page, "#wb-main, #today-body", () => tap(page, "today")), 0);
});

test("pages that share a view with a parked tab take it over", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await tap(page, "today");
  await tap(page, "more");
  const go = async (hash) => { await page.evaluate((h) => { location.hash = h; }, hash); await page.waitForTimeout(500); };
  await go("#/wb/_/modules");
  assert.deepEqual(await visible(page), ["v-wb"]);
  assert.equal(await page.evaluate(() => !!document.querySelector("#wb-main .wb-agenda")), false);
  await tap(page, "today");
  assert.equal(await page.evaluate(() => !!document.querySelector("#wb-main .wb-agenda, #today-body .mob-card")), true);
  assert.equal(await page.evaluate(() => document.querySelectorAll(".main > .view[data-parked]:not([hidden])").length), 0);
});

test("leaving the phone width drops parked pages, and coming back draws them again", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelectorAll("[data-parked]").length >= 2);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.waitForTimeout(300);
  assert.deepEqual(await parked(page), []);
  assert.equal((await visible(page)).length, 1);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => document.querySelectorAll("[data-parked]").length >= 2);
  await tap(page, "more");
  assert.deepEqual(await visible(page), ["v-more"]);
});

test("a language change reaches parked pages", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  for (const tab of ["today", "more", "chat"]) await tap(page, tab);
  await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  await tap(page, "more");
  assert.match(await page.locator("#more-body").innerText(), /Settings/);
  await tap(page, "today");
  assert.equal(await page.evaluate(() => /今日|待处理/.test(document.querySelector(".main > .view:not([hidden]) > .d-head")?.innerText || "")), false);
});

test("drawing tabs ahead of time loads no message pictures until the tab is opened", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, {}, "#/more");
  await page.waitForFunction(() => document.querySelector("#v-duomu").hasAttribute("data-parked") && document.querySelectorAll("#super-thread .msg").length > 3);
  const loaded = () => page.evaluate(() => document.querySelectorAll("#super-thread .thumb img[data-asked]").length);
  assert.equal(await loaded(), 0);
  await tap(page, "chat");
  assert.ok(await loaded() > 0);
});

test("leaving the chat drops its selection and quote bar; text picked on the new page stays", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  const pick = (sel) => page.evaluate((s) => {
    const nodes = [...document.querySelectorAll(s)].filter((el) => el.textContent.trim() && el.getBoundingClientRect().height);
    getSelection().selectAllChildren(nodes.at(-1));
  }, sel);
  const picked = () => page.evaluate(() => getSelection().toString().trim().length);
  const bar = () => page.evaluate(() => [...document.querySelectorAll(".chat-quote-bar")].some((el) => !el.hidden));
  const body = "#super-thread .msg.assistant .chat-quote-body p";
  // Before the quote bar has reacted, and after.
  for (const wait of [0, 300]) {
    await pick(body);
    await page.waitForTimeout(wait);
    assert.ok(await picked() > 0);
    await tap(page, "more");
    assert.equal(await picked(), 0);
    assert.equal(await bar(), false);
    await tap(page, "chat");
    assert.equal(await picked(), 0);
    assert.equal(await bar(), false);
  }
  // There and back before the check has run: the old selection still goes.
  await pick(body);
  await page.evaluate(async () => { location.hash = "#/more"; await null; location.hash = "#/collie"; });
  await page.waitForTimeout(400);
  assert.equal(await picked(), 0);
  // Picked on the new page before the check has run.
  await page.evaluate(() => {
    addEventListener("hashchange", () => getSelection().selectAllChildren(document.querySelector("#v-more .mob-row-title")), { once: true });
    location.hash = "#/more";
  });
  await page.waitForTimeout(400);
  assert.ok(await picked() > 0);
});

// Delivers the demo's own snapshot again with more messages from Duomu in it.
const receive = (page, texts, { unread = false, asks = false } = {}) => page.evaluate(async ([list, late, asking]) => {
  const sup = await (await fetch("/api/super")).json();
  const known = window.__extra ||= [];
  const added = list.map((text, i) => ({ id: `e9${known.length + i}00`, role: "collie", thread: "chat:main", text, at: new Date().toISOString() }));
  const last = known.at(-1) || sup.entries.filter((e) => e.role === "collie" && !e.removed).at(-1);
  known.push(...added);
  const latest = (known.at(-1) || last).id;
  window.__testEventsES.emit("super", { ...sup, pending: [...(sup.pending || []), ...(asking ? [{ id: latest, summary: "Go ahead?" }] : [])], chat_revision: (sup.chat_revision || 0) + known.length, entries: [...sup.entries, ...known],
    read: late ? { id: last.id, latest, unread: added.length, first_unread: added[0].id } : { id: latest, latest, unread: 0, first_unread: "" } });
}, [texts, unread, asks]);

test("a parked chat waits for a quiet moment to redraw, and is current in the first frame when opened before that", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => window.__testEventsES?.readyState === 1 && document.querySelectorAll("[data-parked]").length >= 2);
  await tap(page, "more", 1500);
  const has = (text) => page.evaluate((s) => document.querySelector("#super-thread").textContent.includes(s), text);

  // Taps keep coming: nothing is redrawn behind them.
  await page.evaluate(() => { const busy = () => dispatchEvent(new Event("scroll")); busy(); window.__busy = setInterval(busy, 100); });
  await receive(page, ["first late message"]);
  await page.waitForTimeout(1500);
  assert.equal(await has("first late message"), false);
  // Badges come from the data, not from the parked page.
  const badge = await page.evaluate(() => Number(document.querySelector("#mob-badge-chat").textContent));
  await receive(page, ["late with a question"], { asks: true });
  await page.waitForFunction((n) => { const el = document.querySelector("#mob-badge-chat"); return !el.hidden && el.textContent === String(n); }, badge + 1);
  assert.equal(await has("late with a question"), false);

  // Opened now, the message is there before any frame shows the tab.
  const seen = await page.evaluate(() => new Promise((resolve) => {
    clearInterval(window.__busy);
    document.querySelector('[data-mob-tab="chat"]').click();
    requestAnimationFrame(() => resolve([!document.querySelector("#v-duomu").hidden, document.querySelector("#super-thread").textContent.includes("first late message")]));
  }));
  assert.deepEqual(seen, [true, true]);

  // Left alone, the parked chat catches up by itself.
  await tap(page, "more");
  await receive(page, ["second late message"]);
  await page.waitForFunction(() => document.querySelector("#super-thread").textContent.includes("second late message"));
  assert.deepEqual(await visible(page), ["v-more"]);
});

// Opens the page on More with a long chat behind it; touchAt: slice after which a finger comes down.
async function warmLongChat(t, touchAt) {
  const { context, page } = await openMobile5TabDemo(browser, t);
  const demo = await readFile(new URL("demo.js", process.env.DUOMU_TEST_DEMO_DIR ? `file://${process.env.DUOMU_TEST_DEMO_DIR}/` : new URL("../../docs/demo/", import.meta.url)), "utf8");
  const long = 'Array.from({ length: 150 }, (_, i) => ({ id: "e9" + (1000 + i), role: "collie", thread: "chat:main", text: "long chat " + i, at: new Date().toISOString() }))';
  const body = demo.replace("    entries, read: readPosition(),", `    entries: [...entries, ...${long}], read: { id: "e91149", latest: "e91149", unread: 0, first_unread: "" },`);
  assert.notEqual(body, demo);
  await context.route("**/demo.js*", (route) => route.fulfill({ contentType: "text/javascript; charset=utf-8", body }));
  await context.addInitScript((at) => {
    window.__rows = [];
    addEventListener("DOMContentLoaded", () => {
      const thread = document.querySelector("#super-thread");
      new MutationObserver(() => {
        window.__rows.push(thread.querySelectorAll(".msg").length);
        if (window.__rows.length !== at) return;
        const touch = () => dispatchEvent(new Event("pointerdown"));
        touch();
        setInterval(touch, 100);
      }).observe(thread, { childList: true });
    });
  }, touchAt);
  await page.goto(page.url().replace(/#.*/, "&long#/more"));
  return page;
}
const lastRow = (page) => page.evaluate(() => document.querySelector("#super-thread").textContent.includes("long chat 149"));

test("a long chat is drawn ahead of time in slices", async (t) => {
  const page = await warmLongChat(t, 0);
  await page.waitForFunction(() => document.querySelector("#super-thread").textContent.includes("long chat 149"));
  const rows = await page.evaluate(() => window.__rows), steps = rows.map((n, i) => n - (rows[i - 1] || 0));
  assert.ok(Math.max(...steps) <= 45, `rows per slice: ${steps}`);
  assert.deepEqual(await visible(page), ["v-more"]);
});

test("a finger on the page holds the next slice back, and the chat is whole when opened then", async (t) => {
  const page = await warmLongChat(t, 2);
  await page.waitForFunction(() => window.__rows.length >= 2);
  await page.waitForTimeout(1500);
  assert.equal(await page.evaluate(() => window.__rows.length), 2);
  assert.equal(await lastRow(page), false);
  await tap(page, "chat");
  assert.deepEqual([await visible(page), await lastRow(page)], [["v-duomu"], true]);
  const end = await page.evaluate(() => { const list = document.querySelector("#super-thread").parentElement; return list.scrollHeight - list.scrollTop - list.clientHeight; });
  assert.ok(end < 40, `opened ${end}px above the newest message`);
});

for (const unread of [false, true]) {
  test(`a finger on the button draws ${unread ? "unread messages" : "what changed"} out of sight; sliding off switches, sends, reads and loses nothing`, async (t) => {
    const { context, page } = await openMobile5TabDemo(browser, t);
    await page.waitForFunction(() => window.__testEventsES?.readyState === 1 && document.querySelectorAll("[data-parked]").length >= 4);
    await page.locator("#super-input").fill("half-written note");
    await tap(page, "more", 1500);
    await page.evaluate(() => { const busy = () => dispatchEvent(new Event("scroll")); busy(); setInterval(busy, 100); }); // no quiet moment
    await receive(page, ["came while parked"], { unread });
    await page.waitForTimeout(300);
    const has = () => page.evaluate(() => document.querySelector("#super-thread").textContent.includes("came while parked"));
    assert.equal(await has(), false);
    await page.evaluate(() => {
      const f = window.fetch;
      window.__calls = [];
      window.fetch = (input, init) => { window.__calls.push((init?.method || "GET") + " " + new URL(String(input?.url || input), location.href).pathname); return f(input, init); };
    });
    const cdp = await context.newCDPSession(page), at = await page.locator('[data-mob-tab="chat"]').boundingBox();
    const touch = (type, y) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints: type === "touchEnd" ? [] : [{ x: at.x + at.width / 2, y }] });
    const y = at.y + at.height / 2, steps = await page.evaluate(() => history.length);
    await touch("touchStart", y);
    await page.waitForTimeout(80);
    assert.deepEqual([await has(), await visible(page)], [true, ["v-more"]]);
    for (let up = 20; up <= 120; up += 20) await touch("touchMove", y - up);
    await touch("touchEnd");
    await page.waitForTimeout(400);
    assert.deepEqual([await visible(page), await page.evaluate(() => history.length)], [["v-more"], steps]);
    // The page asks for sessions every three seconds on its own.
    assert.deepEqual((await page.evaluate(() => window.__calls)).filter((call) => !/^GET \/api\/(external|history)$/.test(call)), []);
    await tap(page, "chat");
    assert.deepEqual([await has(), await visible(page)], [true, ["v-duomu"]]);
    assert.equal(await page.locator("#super-input").inputValue(), "half-written note");
  });
}

test("an unchanged session state does not redraw the parked chat", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => window.__testEventsES?.readyState === 1);
  await tap(page, "more");
  const state = await page.evaluate(async () => (await fetch("/api/state")).json());
  const send = () => page.evaluate((s) => window.__testEventsES.emit("state", s), state);
  // Longer than the quiet spell and the gap between two rounds together.
  await send();
  await page.waitForTimeout(3500);
  assert.equal(await mutationsDuring(page, "#v-duomu", async () => { await send(); await page.waitForTimeout(3500); }), 0);
});

test("messages that arrived while the chat was parked open at the first unread one and are not marked read unseen", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => window.__testEventsES?.readyState === 1);
  await page.evaluate(() => {
    const f = window.fetch;
    window.__reads = [];
    window.fetch = (input, init) => { if (/\/api\/super\/read/.test(String(input?.url || input)) && init?.method !== "GET") window.__reads.push(String(init?.body || "")); return f(input, init); };
  });
  await page.evaluate(() => { document.querySelector("#super-input").value = "half-written note"; document.querySelector("#super-input").dispatchEvent(new Event("input", { bubbles: true })); });
  await tap(page, "more");
  const long = "Line of a long unread message. ".repeat(60);
  await receive(page, ["unread one " + long, "unread two " + long, "unread three " + long], { unread: true });
  await page.waitForFunction(() => document.querySelector("#super-thread").textContent.includes("unread three")); // drawn while parked
  assert.deepEqual(await page.evaluate(() => window.__reads), [], "nothing is read behind another tab");
  await tap(page, "chat", 900);
  const place = await page.evaluate(() => {
    const sc = document.querySelector("#super-thread").parentElement, r = sc.getBoundingClientRect();
    const row = [...sc.querySelectorAll(".msg")].find((el) => el.textContent.startsWith("unread one"));
    return { first: Math.round(row.getBoundingClientRect().top - r.top), height: Math.round(r.height), rest: Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight) };
  });
  assert.ok(place.first >= 0 && place.first < place.height, `first unread message in view: ${JSON.stringify(place)}`);
  assert.ok(place.rest > 200, `the last message is still below: ${JSON.stringify(place)}`);
  assert.equal(await page.evaluate(() => window.__reads.some((body) => /e9200/.test(body))), false);
  assert.equal(await page.evaluate(() => document.querySelector("#super-input").value), "half-written note");
});

test("a tap that closes an open menu does not also switch tabs", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  // The menu closes between the touch and the lift, before any click.
  const tap = (tracked) => page.evaluate((own) => {
    const menu = own ? document.querySelector("#duomu-menu") : Object.assign(document.createElement("div"), { className: "menu" });
    if (own) document.querySelector('[data-menu="duomu-menu"]').click();
    else document.body.append(menu);
    const open = !menu.hidden;
    const link = document.querySelector('[data-mob-tab="more"]'), r = link.getBoundingClientRect();
    const at = new Touch({ identifier: 1, target: link, clientX: r.left + 20, clientY: r.top + 20 });
    const fire = (type, touches) => link.dispatchEvent(new TouchEvent(type, { bubbles: true, touches, changedTouches: [at] }));
    fire("touchstart", [at]);
    if (own) document.querySelector('[data-menu="duomu-menu"]').click();
    else menu.remove();
    const closed = own ? menu.hidden : !menu.isConnected;
    fire("touchend", []);
    return { open, closed, hash: location.hash };
  }, tracked);
  for (const tracked of [true, false]) {
    assert.deepEqual(await tap(tracked), { open: true, closed: true, hash: "#/collie" }, tracked ? "menu with a history step" : "menu without one");
    await page.waitForFunction(() => !history.state?.overlays?.length);
  }
});

test("real taps: the first closes the menu and stays, the second switches", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  const state = () => page.evaluate(() => ({ menu: !document.querySelector("#duomu-menu").hidden, hash: location.hash }));
  await page.locator('[data-menu="duomu-menu"]').tap();
  assert.deepEqual(await state(), { menu: true, hash: "#/collie" });
  await tap(page, "more", 800); // past the click that follows and the step back
  assert.deepEqual(await state(), { menu: false, hash: "#/collie" });
  assert.deepEqual(await visible(page), ["v-duomu"]);
  await tap(page, "more");
  assert.deepEqual(await state(), { menu: false, hash: "#/more" });
  assert.deepEqual(await visible(page), ["v-more"]);
});

test("a press without a touch switches too: mouse, keyboard, screen reader", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  await page.evaluate(() => document.querySelector('[data-mob-tab="more"]').click());
  assert.deepEqual(await visible(page), ["v-more"]);
  await page.locator('[data-mob-tab="chat"]').focus();
  await page.keyboard.press("Enter");
  await page.waitForFunction(() => location.hash === "#/collie");
  assert.deepEqual(await visible(page), ["v-duomu"]);
});

test("a tap switches once as the finger lifts, but not a slide off and back, a long press or a second finger anywhere", async (t) => {
  const { page, context } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  const cdp = await context.newCDPSession(page);
  const box = await page.locator('[data-mob-tab="more"]').boundingBox();
  const x = box.x + box.width / 2, y = box.y + box.height / 2;
  const send = (type, ...points) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints: points.map(([px, py, id = 1]) => ({ x: px, y: py, id })) });
  const hash = async () => { await page.waitForTimeout(350); return page.evaluate(() => location.hash); };

  await send("touchStart", [x, y]);
  for (const d of [30, 70, 110, 70, 30, 0]) await send("touchMove", [x - d, y]);
  await send("touchEnd");
  assert.equal(await hash(), "#/collie", "slid 110px along the bar and back");

  await send("touchStart", [x, y]);
  for (const d of [30, 70, 110, 70, 30, 0]) await send("touchMove", [x, y - d]);
  await send("touchEnd");
  assert.equal(await hash(), "#/collie", "slid 110px off the bar and back");

  for (const first of ["bar", "page"]) {
    const tab = [x, y, 1], other = [150, 300, 2];
    await send("touchStart", first === "bar" ? tab : other);
    await send("touchStart", tab, other);
    await send("touchEnd", tab); // the finger on the page lifts first
    await send("touchEnd");
    assert.equal(await hash(), "#/collie", `second finger outside the bar, ${first} touched first`);
  }

  await page.evaluate(() => {
    window.__clicks = 0;
    document.querySelector("#mob-tabbar").addEventListener("click", () => window.__clicks++);
    addEventListener("touchend", () => { window.__atLift = location.hash; });
  });
  await send("touchStart", [x, y]);
  await page.waitForTimeout(700);
  await send("touchEnd");
  await hash();
  assert.equal(await page.evaluate(() => window.__atLift), "#/collie", "a long press is left to the browser");
  await page.evaluate(() => { location.hash = "#/collie"; });
  assert.equal(await hash(), "#/collie");

  const before = await page.evaluate(() => { window.__clicks = 0; return history.length; });
  await send("touchStart", [x, y]);
  await send("touchMove", [x + 3, y - 2]);
  await send("touchEnd");
  assert.equal(await hash(), "#/more", "a plain tap");
  assert.deepEqual(await page.evaluate(() => [window.__atLift, window.__clicks]), ["#/more", 1], "at the lift, and the click that followed changed nothing");
  assert.equal(await page.evaluate(() => history.length), before + 1);
  assert.deepEqual(await visible(page), ["v-more"]);
});

test("a tab tapped while the page is still gliding opens at the first tap", async (t) => {
  const { page, context } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  // Long enough to glide.
  await page.evaluate(() => { const el = document.createElement("div"); el.style.height = "30000px"; document.querySelector("#super-thread").prepend(el); });
  const cdp = await context.newCDPSession(page);
  const send = (type, y) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints: y === undefined ? [] : [{ x: 195, y, id: 1 }] });
  for (let i = 0; i < 3; i++) {
    await send("touchStart", 260);
    for (let k = 1; k <= 6; k++) { await page.waitForTimeout(12); await send("touchMove", 260 + k * 55); }
    await send("touchEnd");
    await page.waitForTimeout(80);
  }
  await page.locator('[data-mob-tab="more"]').tap({ noWaitAfter: true });
  await page.waitForTimeout(300);
  assert.deepEqual(await visible(page), ["v-more"]);
});

// The redraw for this update never runs on the chat: it is left first.
for (const [how, before] of [["in the frame it was left", ""], ["while text was picked in it", "select"]]) {
  test(`a message and a settled decision that reached the chat ${how} are there in the first frame of the return`, async (t) => {
    const { page } = await openMobile5TabDemo(browser, t);
    await page.waitForFunction(() => window.__testEventsES?.readyState === 1);
    await page.waitForTimeout(500);
    const live = () => page.evaluate(() => document.querySelectorAll('#super-thread [data-opt="直接开 PR"]:not(:disabled)').length);
    assert.equal(await live(), 1, "the decision waits for an answer");
    await page.evaluate(async (select) => {
      const sup = await (await fetch("/api/super")).json(), at = new Date().toISOString();
      const f = window.fetch;
      window.__said = 0;
      window.fetch = (input, init) => { if (String(input?.url || input).includes("/api/super/say")) window.__said++; return f(input, init); };
      if (select) getSelection().selectAllChildren([...document.querySelectorAll("#super-thread .msg.assistant .chat-quote-body p")].at(-1));
      await new Promise(requestAnimationFrame);
      window.__testEventsES.emit("super", { ...sup, pending: sup.pending.filter((item) => item.id !== "e109"),
        entries: [...sup.entries, { id: "e99900", role: "user", thread: "chat:main", text: "直接开 PR", reply_to: "e109", at }, { id: "e99901", role: "collie", thread: "chat:main", text: "came while leaving", at }] });
      if (select) await new Promise((done) => setTimeout(done, 100));
      await new Promise((done) => { addEventListener("hashchange", done, { once: true }); location.hash = "#/more"; });
    }, before);
    assert.deepEqual(await visible(page), ["v-more"]);
    await page.waitForTimeout(300);
    const first = await page.evaluate(() => new Promise((done) => {
      addEventListener("hashchange", () => requestAnimationFrame(() => {
        const old = [...document.querySelectorAll('#super-thread [data-opt="直接开 PR"]:not(:disabled)')];
        for (const button of old) button.click();
        done({ message: document.querySelector("#super-thread").textContent.includes("came while leaving"), old: old.length });
      }), { once: true });
      document.querySelector('[data-mob-tab="chat"]').click();
    }));
    assert.deepEqual(first, { message: true, old: 0 });
    await page.waitForTimeout(400);
    assert.equal(await page.evaluate(() => document.querySelector("#super-thread").textContent.includes("came while leaving")), true, "still there after the first frame");
    assert.equal(await live(), 0);
    assert.equal(await page.evaluate(() => window.__said), 0, "nothing was sent for the settled decision");
  });
}
