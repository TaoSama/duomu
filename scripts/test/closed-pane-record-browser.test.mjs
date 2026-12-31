import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFile } from "node:fs/promises";
import { after, before, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const demoDir = process.env.DUOMU_TEST_DEMO_DIR;
const require = createRequire(import.meta.url);
const origin = "https://duomu-closed-pane-test.example";
const assets = demoDir ? new URL(`file://${demoDir.replace(/\/?$/, "/")}`) : new URL("../../docs/demo/", import.meta.url);
const types = {
  html: "text/html; charset=utf-8", js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8",
  svg: "image/svg+xml", png: "image/png", woff2: "font/woff2",
};
const PANE = "w-closed:p1", CREATED = "2026-12-30T10:00:00Z", RECORD_TEXT = "The last thing it said";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

function replaceOnce(source, from, to) {
  assert.equal(source.split(from).length, 2, `demo.js no longer has one "${from}"`);
  return source.replace(from, () => to);
}

// The demo with one worker whose pane has closed; __closed drives what the hub knows.
async function openPage(t, { width, height, mobile, lang, worker = {}, http }) {
  let demo = await readFile(new URL("demo.js", assets), "utf8");
  const w = {
    name: "closed-task", kind: "claude", machine: "", status: "working", thread: "chat:main",
    pane_id: PANE, session: "s-closed", created_at: CREATED, ...worker,
  };
  demo = replaceOnce(demo, "  const pinnedIds", `
    workers.unshift(${JSON.stringify(w)});
    window.__closed = {
      seen: [], transcript: "ok", live: false,
      saveOther() { history.unshift({ id: "h-before", kind: "claude", cwd: "/tmp/demo", name: "closed-task", session: "s-before-clear", ended: new Date().toISOString() }); },
      save() { history.unshift({ id: "h-closed", kind: "claude", cwd: "/tmp/demo", name: "closed-task", session: "s-closed", ended: new Date().toISOString() }); },
      die() { Object.assign(workers.find((x) => x.name === "closed-task"), { status: "gone", ended: true, died_mid_turn: true, ended_at: new Date().toISOString() }); pushAll(); },
      close() { for (const s of streams) if (s.path.includes(${JSON.stringify(encodeURIComponent(PANE))})) s.emit("gone", {}); },
    };
    const pinnedIds`);
  demo = replaceOnce(demo, "      const id = decodeURIComponent(m[2]);\n      const prior", `      const id = decodeURIComponent(m[2]);
      if (id === ${JSON.stringify(PANE)}) {
        if (!window.__closed.live) this.emit("gone", {});
        else if (m[3] === "chat") { this.emit("patch", { base: 0, from: 0, msgs: [{ kind: "assistant", text: "Still here" }] }); this.emit("live", { status: "working" }); }
        return;
      }
      const prior`);
  demo = replaceOnce(demo, `    if (p === "/api/seen" && method === "POST") {`, `    if (p === "/api/seen" && method === "POST") {
      window.__closed.seen.push(body);
      const dead = workers.find((x) => x.name === body.worker && x.created_at === body.created_at);
      if (dead) dead.died_mid_turn = false;`);
  demo = replaceOnce(demo, `    if (p === "/api/history") return`, `    if (p === "/api/transcript" && q.get("session") === "s-closed") {
      if (window.__closed.transcript === "http") return realFetch("/transcript-over-http");
      if (window.__closed.transcript !== "ok") return json({ error: "offline" }, 502);
      return json({ messages: [{ kind: "assistant", text: ${JSON.stringify(RECORD_TEXT)} }], earlier: 0 });
    }
    if (p === "/api/history") return`);

  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: mobile, isMobile: mobile, locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const rel = url.pathname.slice(1) || "index.html";
    if (rel === "transcript-over-http") return http(route);
    if (rel === "demo.js") return route.fulfill({ contentType: types.js, body: demo });
    const contentType = types[rel.split(".").pop()];
    if (!contentType || !/^[-\w./]+$/.test(rel) || rel.includes("..")) return route.fulfill({ status: 404 });
    try {
      return await route.fulfill({ contentType, body: await readFile(new URL(rel, assets)) });
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return route.fulfill({ status: 404 });
    }
  });
  await context.addInitScript(([lg, strip]) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (strip) localStorage.setItem("duomu.crewStrip.mobile", "true");
  }, [lang, mobile]);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  return page;
}
const chip = (page) => page.locator("#crew a.chip", { hasText: "closed-task" });
const workerSeen = (page) => page.evaluate(() => window.__closed.seen.filter((b) => b.worker));
const hash = (page) => page.evaluate(() => location.hash);

for (const vp of [
  { name: "desktop-1440/zh", width: 1440, height: 900, mobile: false, lang: "zh", failed: "运行出错" },
  { name: "mobile-390/en", width: 390, height: 844, mobile: true, lang: "en", failed: "Error" },
]) {
  test(`a chip clicked right after its pane closed ends up on the record (${vp.name})`, async (t) => {
    const page = await openPage(t, vp);
    await page.goto(origin + "/#/duomu");
    await chip(page).click();
    await page.locator("#gone").waitFor({ state: "visible" });
    // The record of the session it had before a /clear is not the one.
    await page.evaluate(() => window.__closed.saveOther());
    await page.waitForTimeout(1500);
    assert.equal(await hash(page), "#/p/" + encodeURIComponent(PANE));
    assert.deepEqual(await workerSeen(page), [], "a page with nothing to read is not a look at the record");

    await page.evaluate(() => { window.__closed.save(); window.__closed.die(); });
    await page.waitForFunction(() => location.hash === "#/h/h-closed");
    await page.locator("#x-thread", { hasText: RECORD_TEXT }).waitFor({ state: "visible" });
    await page.waitForFunction(() => window.__closed.seen.some((b) => b.worker));
    assert.deepEqual((await workerSeen(page))[0], { worker: "closed-task", created_at: CREATED });
    await page.goBack(); // the dead pane page is not left behind in the history
    await chip(page).waitFor({ state: "detached" });
    assert.equal(await hash(page), "#/duomu");
  });

  test(`a record that cannot be read stays marked, and its exit may come after it was opened (${vp.name})`, async (t) => {
    const page = await openPage(t, vp);
    await page.goto(origin + "/#/duomu");
    await page.evaluate(() => { window.__closed.save(); window.__closed.transcript = "down"; });
    await page.goto(origin + "/#/p/" + encodeURIComponent(PANE));
    await page.waitForFunction(() => location.hash === "#/h/h-closed");
    await page.locator("#x-thread .thread-empty button").waitFor({ state: "visible" });
    await page.evaluate(() => window.__closed.die());
    await page.waitForTimeout(300);
    assert.deepEqual(await workerSeen(page), []);
    await page.goto(origin + "/#/duomu");
    await chip(page).waitFor({ state: "visible" });
    assert.match(await chip(page).textContent(), new RegExp(vp.failed));

    await page.evaluate(() => { window.__closed.transcript = "ok"; });
    await chip(page).click();
    await page.waitForFunction(() => window.__closed.seen.some((b) => b.worker));
  });
}

const desktop = { width: 1440, height: 900, mobile: false, lang: "zh" };

test("someone reading a pane that closes keeps the page", async (t) => {
  const page = await openPage(t, desktop);
  await page.goto(origin + "/#/duomu");
  await page.evaluate(() => { window.__closed.live = true; });
  await chip(page).click();
  await page.locator("#thread", { hasText: "Still here" }).waitFor({ state: "visible" });
  await page.evaluate(() => { window.__closed.save(); window.__closed.close(); });
  await page.locator("#gone").waitFor({ state: "visible" });
  await page.waitForTimeout(2500);
  assert.equal(await hash(page), "#/p/" + encodeURIComponent(PANE));
});

const failed = (status) => (route) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify({ error: "nope" }) });
for (const [name, http, seen] of [
  ["is gone (404) counts as read", failed(404), true],
  ["fails to load (500) stays marked", failed(500), false],
  ["cannot be fetched offline stays marked", (route) => route.abort("internetdisconnected"), false],
  ["times out stays marked", (route) => route.abort("timedout"), false],
]) {
  test(`a record whose conversation ${name}`, async (t) => {
    const page = await openPage(t, { ...desktop, http });
    await page.goto(origin + "/#/duomu");
    await page.evaluate(() => { Object.assign(window.__closed, { transcript: "http" }).save(); window.__closed.die(); });
    await page.goto(origin + "/#/h/h-closed");
    await page.locator("#x-thread .thread-empty button").waitFor({ state: "visible" }); // still says so, with a retry
    if (seen) await page.waitForFunction(() => window.__closed.seen.some((b) => b.worker));
    else {
      await page.evaluate(() => window.__closed.die()); // a new snapshot changes nothing
      await page.waitForTimeout(500);
      assert.deepEqual(await workerSeen(page), []);
    }
    await page.goto(origin + "/#/duomu");
    await chip(page).waitFor({ state: seen ? "detached" : "visible" });
  });
}

test("a session whose record never comes is seen on its pane page after a minute", async (t) => {
  const page = await openPage(t, desktop);
  await page.clock.install();
  await page.goto(origin + "/#/duomu");
  await page.clock.runFor(2000);
  await page.evaluate(() => window.__closed.die());
  await chip(page).click();
  await page.clock.runFor(30_000);
  await page.locator("#gone").waitFor({ state: "visible" });
  assert.deepEqual(await workerSeen(page), []);
  await page.clock.runFor(45_000);
  await page.waitForFunction(() => window.__closed.seen.some((b) => b.worker));
});

test("a record read before the exit is confirmed is reported as read", async (t) => {
  const page = await openPage(t, desktop);
  await page.goto(origin + "/#/duomu");
  await page.evaluate(() => window.__closed.save());
  await page.goto(origin + "/#/p/" + encodeURIComponent(PANE));
  await page.locator("#x-thread", { hasText: RECORD_TEXT }).waitFor({ state: "visible" });
  await page.waitForFunction(() => window.__closed.seen.some((b) => b.worker));
});

test("a session that left no record is seen on its pane page", async (t) => {
  const page = await openPage(t, { ...desktop, worker: { session: "" } });
  await page.goto(origin + "/#/duomu");
  await page.evaluate(() => window.__closed.die());
  await chip(page).click();
  await page.waitForFunction(() => window.__closed.seen.some((b) => b.worker));
  assert.equal(await hash(page), "#/p/" + encodeURIComponent(PANE));
});
