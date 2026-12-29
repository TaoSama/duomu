// The conversations do little work per change, and what they show stays the
// same as a full redraw. Checks count nodes and compare geometry and markup;
// none depends on how fast the machine is (scripts/bench/chat-latency.mjs does).
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";
import { demoScript } from "../bench/chat-fixture.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const skip = !playwright;
const ORIGIN = "http://chat-rendering.local";
const MIME = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2" };
const PHONE = { width: 390, height: 844 }, DESKTOP = { width: 1440, height: 900 };
let browser;
before(async () => {
  if (!skip) browser = await createRequire(import.meta.url)(playwright).chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function open(t, viewport, hash = "#/collie") {
  const mobile = viewport.width <= 760;
  const context = await browser.newContext({ viewport, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN" });
  t.after(() => context.close());
  const script = demoScript(demoDir, 10);
  await context.route("**/*", (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== ORIGIN) return route.abort();
    const file = path.resolve(demoDir, "." + (url.pathname === "/" ? "/index.html" : url.pathname));
    if (!file.startsWith(demoDir + path.sep) || !existsSync(file) || statSync(file).isDirectory()) return route.fulfill({ status: 404, body: "" });
    let body = url.pathname === "/demo.js" ? script : readFileSync(file);
    if (url.pathname === "/app-thread-keep.js") body += "\nduomuApp.register(function* (shared) { yield {}; window.testShared = shared; });";
    return route.fulfill({ contentType: MIME[path.extname(file)] || "application/octet-stream", body });
  });
  const page = await context.newPage(), errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(ORIGIN + "/" + hash);
  await page.waitForSelector("#super-thread .msg", { state: "attached" });
  await settle(page);
  return page;
}
// Two observer rounds and an idle moment: rows are measured, then marked.
const settle = (page) => page.evaluate(async () => {
  for (let i = 0; i < 10; i++) await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 40)));
  await new Promise((r) => requestIdleCallback(r, { timeout: 1000 }));
});
async function goto(page, hash, sel) {
  await page.evaluate((h) => { location.hash = h; }, hash);
  await page.waitForFunction((s) => document.querySelector(s)?.clientHeight && document.querySelector(s + " .msg"), sel);
  await settle(page);
}
const pane = (k) => `#/p/${encodeURIComponent(`b${k}:p1`)}`;

for (const [name, viewport] of [["phone", PHONE], ["desktop", DESKTOP]]) {
  for (const [sel, hash] of [["#super-thread", "#/collie"], ["#thread", pane(1)]]) {
    test(`${name} ${sel}: rows skipped off screen keep the exact layout`, { skip, timeout: 60000 }, async (t) => {
      const page = await open(t, viewport);
      if (sel === "#thread") await goto(page, hash, sel);
      const got = await page.evaluate((sel) => {
        const thread = document.querySelector(sel), view = thread.closest(".viewer.chatbg") || thread;
        const rows = [...thread.children], box = view.getBoundingClientRect();
        const marked = rows.filter((r) => r.hasAttribute("data-offscreen"));
        const measure = () => ({ height: view.scrollHeight, top: view.scrollTop, rows: rows.map((r) => { const b = r.getBoundingClientRect(); return [b.top, b.height]; }) });
        const skipped = measure();
        const style = document.createElement("style");
        style.textContent = ".thread > * { content-visibility: visible !important; }";
        document.head.append(style);
        const full = measure();
        style.remove();
        return { rows: rows.length, marked: marked.length, skipped, full,
          onScreen: marked.filter((r) => { const b = r.getBoundingClientRect(); return b.bottom > box.top && b.top < box.bottom; }).length };
      }, sel);
      assert.ok(got.marked > got.rows * 0.6, `${got.marked} of ${got.rows} rows skipped`);
      assert.equal(got.onScreen, 0, "a row on screen is never contained");
      assert.ok(Math.abs(got.skipped.height - got.full.height) <= 1, `height ${got.skipped.height} vs ${got.full.height}`);
      assert.equal(got.skipped.top, got.full.top);
      const off = got.skipped.rows.findIndex(([top, height], i) => Math.abs(top - got.full.rows[i][0]) > 1 || Math.abs(height - got.full.rows[i][1]) > 1);
      assert.equal(off, -1, `row ${off}: ${got.skipped.rows[off]} vs ${got.full.rows[off]}`);
    });
  }
}

test("scrolling, jumping, finding and copying reach skipped rows", { skip, timeout: 60000 }, async (t) => {
  const page = await open(t, PHONE);
  await goto(page, pane(2), "#thread");
  const got = await page.evaluate(async () => {
    const thread = document.querySelector("#thread");
    const frame = () => new Promise((r) => requestAnimationFrame(() => setTimeout(r, 0)));
    const rows = [...thread.children], box = thread.getBoundingClientRect(), out = { jumps: 0 };
    // A row on screen moves by exactly what was scrolled, all the way up.
    while (thread.scrollTop > 60) {
      const row = rows.find((r) => { const b = r.getBoundingClientRect(); return b.bottom > box.top + 200; });
      const y = row.getBoundingClientRect().top, from = thread.scrollTop;
      thread.scrollTop -= Math.min(700, from - 50);
      await frame(); await frame();
      if (Math.abs(row.getBoundingClientRect().top - y - (from - thread.scrollTop)) > 1) out.jumps++;
      if (thread.scrollTop <= 51) break;
    }
    thread.scrollTop = thread.scrollHeight; await frame(); await frame();
    out.bottom = thread.scrollHeight - thread.scrollTop - thread.clientHeight;
    await new Promise((r) => setTimeout(r, 400)); // rows are marked once the scrolling rests
    const far = rows.filter((r) => r.hasAttribute("data-offscreen"));
    const target = far[Math.floor(far.length / 2)];
    target.scrollIntoView({ block: "center" }); await frame(); await frame();
    const b = target.getBoundingClientRect();
    out.jump = Math.abs((b.top + b.bottom) / 2 - (box.top + box.bottom) / 2) < Math.max(2, b.height / 2);
    thread.scrollTop = thread.scrollHeight;
    await new Promise((r) => setTimeout(r, 400));
    const first = [...thread.querySelectorAll(".msg.user")][1], words = first.textContent.trim().slice(0, 14);
    out.wasFar = !!first.closest("[data-offscreen]");
    getSelection().removeAllRanges();
    out.found = window.find(words, false, true, true);
    for (let i = 0; i < 6; i++) await frame();
    out.foundIn = first.contains(getSelection().anchorNode);
    getSelection().removeAllRanges();
    thread.scrollTop = thread.scrollHeight;
    for (let i = 0; i < 6; i++) await frame();
    const texts = [...thread.querySelectorAll(".msg.user")];
    getSelection().setBaseAndExtent(texts[0], 0, texts.at(-1), texts.at(-1).childNodes.length);
    const copied = getSelection().toString();
    out.missing = texts.slice(0, -1).filter((n) => !copied.includes(n.textContent.trim())).length;
    getSelection().removeAllRanges();
    return out;
  });
  assert.deepEqual(got, { jumps: 0, bottom: 0, jump: true, wasFar: true, found: true, foundIn: true, missing: 0 });
});

test("a skipped row that changes, and a new width, are measured again", { skip, timeout: 60000 }, async (t) => {
  const page = await open(t, DESKTOP);
  await goto(page, pane(3), "#thread");
  await page.evaluate(() => {
    const row = document.querySelector("#thread > [data-offscreen] .msg.assistant").closest("#thread > *");
    row.id = "grown"; window.wasHeight = row.offsetHeight;
    const img = new Image(); img.src = "data:image/svg+xml," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="80" height="130"/>');
    row.querySelector(".msg").append(img);
  });
  await settle(page);
  assert.ok(await page.evaluate(() => document.querySelector("#grown").offsetHeight - window.wasHeight >= 100), "the late image counts");
  await page.setViewportSize({ width: 1100, height: 900 });
  await settle(page);
  const [skipped, full] = await page.evaluate(() => {
    const thread = document.querySelector("#thread"), before = thread.scrollHeight;
    const style = document.createElement("style");
    style.textContent = ".thread > * { content-visibility: visible !important; }";
    document.head.append(style);
    return [before, thread.scrollHeight];
  });
  assert.ok(Math.abs(skipped - full) <= 1, `${skipped} vs ${full}`);
});

test("reopening a session keeps its rows and shows what arrived meanwhile", { skip, timeout: 60000 }, async (t) => {
  const page = await open(t, PHONE);
  await goto(page, pane(1), "#thread");
  const rows = await page.evaluate(() => { const list = [...document.querySelector("#thread").children]; list.forEach((r) => { r.kept = true; }); return list.length; });
  await goto(page, pane(2), "#thread");
  assert.equal(await page.evaluate(() => [...document.querySelector("#thread").children].filter((r) => r.kept).length), 0, "no rows of the other session");
  await page.evaluate(() => window.benchAppend("b1:p1", { kind: "assistant", text: "离开期间到的新消息", at: new Date().toISOString(), turn_done: true }));
  await goto(page, pane(1), "#thread");
  const got = await page.evaluate(() => {
    const thread = document.querySelector("#thread");
    return { kept: [...thread.children].filter((r) => r.kept).length, last: thread.lastElementChild.textContent, below: thread.scrollHeight - thread.scrollTop - thread.clientHeight };
  });
  assert.ok(got.kept >= rows - 3, `${got.kept} of ${rows} rows reused`);
  assert.match(got.last, /离开期间到的新消息/);
  assert.ok(got.below <= 1, "opens at the newest message");
});

test("kept sessions are bounded and forgotten with the session or the login", { skip, timeout: 90000 }, async (t) => {
  const page = await open(t, PHONE);
  for (let k = 0; k < 12; k++) await goto(page, pane(k), "#thread");
  const stats = () => page.evaluate(() => testShared.parkedThreadStats);
  const full = await stats();
  assert.ok(full.threads >= 2 && full.threads <= 8 && full.elements <= 32000, JSON.stringify(full));
  await page.evaluate(() => testShared.forgetClosedThreads({ ...testShared.state, agents: testShared.state.agents.filter((a) => a.pane_id !== "b10:p1") }));
  assert.equal((await stats()).threads, full.threads - 1, "a closed session goes");
  await page.evaluate(() => testShared.forgetClosedThreads({ ok: true, agents: [], shells: [], machines: [{ id: "", online: false }] }));
  assert.equal((await stats()).threads, full.threads - 1, "an unreachable computer's sessions stay");
  for (const type of ["onerror", "onopen"]) {
    await page.evaluate((t) => window.benchEvents(t), type);
    assert.deepEqual(await stats(), { threads: 0, elements: 0 }, type + ": another hub may answer next");
    await goto(page, pane(1), "#thread");
    await goto(page, pane(2), "#thread");
    assert.ok((await stats()).threads > 0);
  }
  await page.evaluate(() => testShared.showLogin());
  assert.deepEqual(await stats(), { threads: 0, elements: 0 });
});

for (const how of ["another tab signs out", "another tab signs out while offline", "the hub answers 401 after an outage"]) {
  test(`no session survives when ${how}`, { skip, timeout: 60000 }, async (t) => {
    const page = await open(t, PHONE);
    await goto(page, pane(1), "#thread");
    await goto(page, pane(2), "#thread");
    if (how.endsWith("offline")) await page.evaluate(() => window.benchEvents("onerror"));
    if (how.startsWith("another")) {
      const other = await page.context().newPage();
      await other.goto(ORIGIN + "/#/collie");
      await other.waitForFunction(() => window.testShared?.notifyDraftChange);
      await other.evaluate(() => testShared.notifyDraftChange(null));
    } else {
      await page.evaluate(() => {
        const fetchDemo = window.fetchBefore = window.fetch;
        window.fetch = (input, init) => new URL(input, location.href).pathname === "/api/session"
          ? Promise.resolve(new Response("{}", { status: 401 })) : fetchDemo(input, init);
        window.benchEvents("onerror");
      });
    }
    await page.waitForFunction(() => document.querySelector("#app").hidden && !document.querySelector("#login").hidden);
    const left = () => page.evaluate(() => ({ ...testShared.parkedThreadStats, shown: document.querySelectorAll("#thread .msg, #x-thread .msg").length }));
    assert.deepEqual(await left(), { threads: 0, elements: 0, shown: 0 });
    // A stream that was still open must not bring the session back.
    await page.evaluate(() => window.benchPatch("b2:p1", { base: 0, from: 0, msgs: [{ kind: "user", text: "旧账号的消息" }], generation: "late" }));
    assert.deepEqual(await left(), { threads: 0, elements: 0, shown: 0 });
    // The next login finds nothing to show until the hub has answered.
    const first = await page.evaluate(() => new Promise((done) => {
      if (window.fetchBefore) window.fetch = window.fetchBefore;
      const app = document.querySelector("#app");
      new MutationObserver((_, watch) => {
        if (app.hidden) return;
        watch.disconnect();
        done({ view: testShared.view, shown: document.querySelectorAll("#thread .msg").length, skeleton: !!document.querySelector("#thread .thread-skel") });
      }).observe(app, { attributeFilter: ["hidden"] });
      void testShared.boot();
    }));
    assert.deepEqual(first, { view: "pane", shown: 0, skeleton: true });
    await page.waitForSelector("#thread .msg");
    await page.evaluate(() => { location.hash = "#/p/b1%3Ap1"; });
    await page.waitForFunction(() => testShared.current === "b1:p1");
  });
}

test("an incremental session redraw equals a full one", { skip, timeout: 120000 }, async (t) => {
  const page = await open(t, DESKTOP);
  await goto(page, pane(4), "#thread");
  const got = await page.evaluate(() => {
    const s = testShared, el = document.querySelector("#thread");
    s.closeStream();
    let seed = 7;
    const rnd = (n) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % n; };
    const PARTS = ["一段说明。", "\n\n```js\nconst a = 1;", "\nconst b = 2;", "\n```\n", "\n\n| a | b |\n| - | - |", "\n| 1 | 2 |", "\n\n- 一\n- 二", "\n  - 三", "\n\n1. 甲\n2. 乙", "**粗", "体**", "\n\n> 引用", "\n\n## 标题\n"];
    let n = 0;
    const make = () => {
      const k = rnd(10); n++;
      if (k < 3) return { kind: "user", text: k ? `问题 ${n}` : "重复的问题" };
      if (k < 6) return { kind: "tool", name: "Bash", input: `step ${n}`, output: k === 3 ? "" : "ok", tool_done: k !== 3 };
      return { kind: "assistant", text: `回答 ${n}` + PARTS[rnd(PARTS.length)], ...(k === 9 ? { turn_ms: 5000 } : {}) };
    };
    let msgs = Array.from({ length: 30 }, make);
    // Enhancements added after drawing (sizes, file links' states) are not the drawing's.
    const html = () => {
      const copy = el.cloneNode(true);
      copy.querySelectorAll("*").forEach((node) => { for (const a of ["data-offscreen", "style", "data-scrollable"]) node.removeAttribute(a); });
      return copy.innerHTML;
    };
    const bad = [], reused = [];
    for (let step = 0; step < 240; step++) {
      const op = rnd(8);
      if (op < 3 && msgs.at(-1).kind === "assistant") msgs = [...msgs.slice(0, -1), { ...msgs.at(-1), text: msgs.at(-1).text + PARTS[rnd(PARTS.length)] }];
      else if (op < 5) msgs = [...msgs, make()];
      else if (op === 5) msgs = [...Array.from({ length: 1 + rnd(6) }, make), ...msgs];
      else if (op === 6) msgs = s.sameMessages(msgs, structuredClone(msgs).slice(rnd(3)).concat(rnd(2) ? [make()] : []));
      else msgs = msgs.map((m, i) => i === msgs.length - 1 - rnd(5) ? { ...m, text: (m.text || "") + "改" } : m);
      if (new Set(msgs).size !== msgs.length) bad.push([step, "duplicate message object"]);
      if (msgs.length > 70) msgs = msgs.slice(20);
      const before = new Set(el.children);
      if (rnd(4) === 0) { const d = el.querySelectorAll("details[data-i]"); if (d.length) d[rnd(d.length)].open ^= true; }
      s.drawThread(msgs, el);
      const inc = html();
      reused.push([...el.children].filter((r) => before.has(r)).length / el.children.length);
      el._blocks = null; el._sig = "";
      s.drawThread(msgs, el);
      if (html() !== inc) bad.push([step, op]);
    }
    return { bad, reused: reused.reduce((a, b) => a + b) / reused.length };
  });
  assert.deepEqual(got.bad, []);
  assert.ok(got.reused > 0.3, `reused ${got.reused}`);
});

test("loading an older page keeps the rows below it", { skip, timeout: 60000 }, async (t) => {
  const page = await open(t, PHONE);
  await goto(page, pane(5), "#thread");
  const got = await page.evaluate(async () => {
    const el = document.querySelector("#thread"), rows = [...el.children];
    rows.forEach((r) => { r.kept = true; });
    const count = () => el.querySelectorAll(".msg.user").length, users = count();
    el.scrollTop = 0;
    while (count() === users) await new Promise((r) => setTimeout(r, 20));
    const tools = [...el.querySelectorAll("details.tool[data-i]")].map((d) => +d.dataset.i);
    return { rows: rows.length, kept: [...el.children].filter((r) => r.kept).length, ordered: tools.every((v, i) => !i || v > tools[i - 1]) };
  });
  assert.ok(got.kept >= got.rows - 2, `${got.kept} of ${got.rows}`);
  assert.ok(got.ordered, "row numbers stay unique and in order");
});

test("a snapshot that changes nothing leaves the main chat alone", { skip, timeout: 60000 }, async (t) => {
  const page = await open(t, PHONE);
  const changes = await page.evaluate(async () => {
    const seen = [];
    const watch = new MutationObserver((list) => seen.push(...list.map((m) => m.type + " " + m.target.className)));
    watch.observe(document.querySelector("#super-thread"), { subtree: true, childList: true, characterData: true });
    window.benchSuper();
    await new Promise((r) => setTimeout(r, 400));
    return seen;
  });
  assert.deepEqual(changes, []);
});

test("quick sends go out once each, in order, with one row apiece", { skip, timeout: 60000 }, async (t) => {
  const page = await open(t, PHONE);
  const got = await page.evaluate(async () => {
    const said = [], fetchDemo = window.fetch;
    window.fetch = (input, init) => {
      if (new URL(input, location.href).pathname === "/api/super/say") said.push(JSON.parse(init.body));
      return fetchDemo(input, init);
    };
    const input = document.querySelector("#super-input"), texts = ["第一条测试", "第二条测试", "第三条测试"];
    const parsed = [], thread = document.querySelector("#super-thread");
    const watch = new MutationObserver((list) => { for (const m of list) for (const n of m.addedNodes) if (n.querySelector?.(".msg.user")) parsed.push(n.querySelector(".msg.user").textContent); });
    watch.observe(thread, { childList: true });
    for (const text of texts) { input.value = text; input.dispatchEvent(new Event("input", { bubbles: true })); document.querySelector("#super-composer").requestSubmit(); }
    await new Promise((r) => setTimeout(r, 0));
    const atOnce = [...thread.querySelectorAll(".msg.user")].slice(-3).map((m) => m.textContent.trim());
    for (let i = 0; i < 200 && said.length < 3; i++) await new Promise((r) => setTimeout(r, 20));
    await new Promise((r) => setTimeout(r, 300));
    const shown = [...thread.querySelectorAll(".msg.user")].map((m) => m.textContent);
    return { texts: said.map((b) => b.text), ids: new Set(said.map((b) => b.client_id)).size, leaked: said.some((b) => "_drawnText" in b),
      atOnce: texts.every((x, i) => atOnce[i]?.includes(x)), rows: texts.map((x) => shown.filter((s) => s.includes(x)).length) };
  });
  assert.deepEqual(got, { texts: ["第一条测试", "第二条测试", "第三条测试"], ids: 3, leaked: false, atOnce: true, rows: [1, 1, 1] });
});
