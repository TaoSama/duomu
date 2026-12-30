import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";
import { pageWithScripts } from "./inline-scripts.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component browser or set COLLIE_TEST_PLAYWRIGHT.");

const ORIGIN = "http://duomu-draft-flush.local";
const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({ headless: true });
});
after(async () => { await browser?.close(); });

function makeServerState({ principal = "acct-default", sessionDelayMs = 0 } = {}) {
  return {
    principal,
    sessionDelayMs,
    sessionStatus: 200,
    uploadMode: "ok", // "ok" | "hang"
    sayMode: "ok", // "ok" | "hang"
    sessionCalls: 0,
    sayCalls: 0,
  };
}

async function mountDemo(context, server = makeServerState()) {
  const demoJs = await readFile(path.join(demoDir, "demo.js"), "utf8");
  let instrumented = demoJs.replace(
    "  const pinnedIds = [entries[1].id];",
    `  entries.push(
    entry("user", "回复串草稿首条问题", { at: ago(0.9), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
    entry("collie", "收到，正在处理回复串草稿问题。", { at: ago(0.8), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
  );
  const pinnedIds = [entries[1].id];`,
  );
  assert.notEqual(instrumented, demoJs, "demo.js should expose pinnedIds anchor");

  const sessionAnchor = '    if (p === "/api/session")';
  assert.ok(instrumented.includes(sessionAnchor), "demo.js should expose /api/session anchor");
  instrumented = instrumented.replace(
    sessionAnchor,
    `    if (p === "/api/session") {
      const cfg = await (await realFetch("/__test/session")).json();
      if (cfg.delayMs > 0) await wait(cfg.delayMs);
      if (cfg.status !== 200) return json({ error: "down" }, cfg.status);
      return json({ ok: true, principal: cfg.principal, account: cfg.principal });
    }
${sessionAnchor}`,
  );

  const uploadAnchor = '    if (p === "/api/uploads" && method === "POST") {';
  assert.ok(instrumented.includes(uploadAnchor), "demo.js should expose /api/uploads anchor");
  instrumented = instrumented.replace(
    uploadAnchor,
    `    if (p === "/api/uploads" && method === "POST") {
      const ctl = await (await realFetch("/__test/upload", { method: "POST" })).json();
      if (ctl.mode === "hang") return new Promise(() => {});
      if (ctl.mode === "fail") return json({ error: "disk full" }, 507);`,
  );

  const sayAnchor = '    if (p === "/api/super/say") {';
  assert.ok(instrumented.includes(sayAnchor), "demo.js should expose /api/super/say anchor");
  instrumented = instrumented.replace(
    sayAnchor,
    `    if (p === "/api/super/say") {
      const text = demoExpandMentions(body.text || "", body.mentions);
      const ctl = await (await realFetch("/__test/say", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text, client_id: body.client_id || "" }),
      })).json();
      window.__sentSays = window.__sentSays || [];
      window.__sentSays.push({ text, client_id: body.client_id || "", mode: ctl.mode });
      if (ctl.mode === "hang") return new Promise(() => {});
      return json({ ok: true, entry: duomuSay(text, body.re, body.client_id, !!body.answer), trigger: "t-demo-say", text });
    }
    if (false) {`,
  );

  await context.route(`${ORIGIN}/**`, async (route) => {
    const url = new URL(route.request().url());
    if (url.pathname === "/__test/session") {
      server.sessionCalls++;
      return route.fulfill({
        status: 200,
        contentType: MIME[".json"],
        body: JSON.stringify({ principal: server.principal, delayMs: server.sessionDelayMs, status: server.sessionStatus }),
      });
    }
    if (url.pathname === "/__test/upload") {
      return route.fulfill({
        status: 200,
        contentType: MIME[".json"],
        body: JSON.stringify({ mode: server.uploadMode }),
      });
    }
    if (url.pathname === "/__test/say") {
      server.sayCalls++;
      return route.fulfill({
        status: 200,
        contentType: MIME[".json"],
        body: JSON.stringify({ mode: server.sayMode }),
      });
    }
    const rel = url.pathname === "/" ? "index.html" : url.pathname.slice(1);
    if (rel === "demo.js") return route.fulfill({ status: 200, contentType: MIME[".js"], body: instrumented });
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir)) return route.fulfill({ status: 404 });
    try {
      const body = rel === "index.html" ? pageWithScripts(demoDir) : await readFile(full);
      return route.fulfill({ status: 200, contentType: MIME[path.extname(full)] || "application/octet-stream", body });
    } catch {
      return route.fulfill({ status: 404 });
    }
  });
  return server;
}

async function openContext(t, { width = 1280, height = 800, mobile = false, server = makeServerState() } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: mobile,
    hasTouch: mobile,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(() => {
    document.addEventListener("DOMContentLoaded", () => {
      const style = document.createElement("style");
      style.textContent = ".demo-badge { display: none !important; }";
      document.head.appendChild(style);
    });
  });
  await mountDemo(context, server);
  return { context, server };
}

async function dispatchPasteText(page, selector, text) {
  await page.evaluate(({ selector, text }) => {
    const el = document.querySelector(selector);
    el.focus();
    const dt = new DataTransfer();
    dt.setData("text/plain", text);
    el.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
  }, { selector, text });
}

async function attachFile(page, selector, name, content = "hello") {
  await page.evaluate(({ selector, name, content }) => {
    const el = document.querySelector(selector);
    el.focus();
    const dt = new DataTransfer();
    dt.items.add(new File([content], name, { type: "text/plain" }));
    el.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
  }, { selector, name, content });
}

const MAIN = "#super-input", CARDS = "#super-composer .paste-card", FILES = "#super-composer .files .file";
const LONG = Array.from({ length: 12 }, (_, i) => `card line ${i}`).join("\n");
const staged = (page) => page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("duomu.draft-staged.")).length);
const submit = (page) => page.evaluate(() => document.querySelector("#super-composer").requestSubmit());

async function openPage(context, server, hash = "#/duomu", input = MAIN) {
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await answered(server, () => page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" }));
  await page.locator(input).waitFor({ state: "visible" });
  return page;
}
// Loads a page and waits until the hub has said, or failed to say, whose it is.
async function answered(server, load) {
  const calls = server.sessionCalls;
  await load();
  for (let i = 0; server.sessionCalls === calls && i < 200; i++) await new Promise((resolve) => setTimeout(resolve, 25));
  assert.ok(server.sessionCalls > calls, "the page should ask for the session");
  await new Promise((resolve) => setTimeout(resolve, server.sessionDelayMs + 250));
}
async function reload(page, server, input = MAIN) {
  await answered(server, () => page.reload({ waitUntil: "domcontentloaded" }));
  await page.locator(input).waitFor({ state: "visible" });
}
// The first page of another account clears up and then loads again by itself.
const settled = (page, account) => page.waitForFunction((id) => localStorage.getItem("duomu.kept-account") === JSON.stringify(id), account);
const hide = (page) => page.evaluate(() => {
  Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
  document.dispatchEvent(new Event("visibilitychange"));
});
// The page saves 250 ms after the last key. A slow machine can take longer than
// that to reload, and then nothing is left to stage.
const delaySaves = (page, delay) => page.evaluate((delay) => {
  const later = window.setTimeout;
  window.setTimeout = (run, ms, ...args) => later(run, ms === 250 ? delay : ms, ...args);
}, delay);
const NEVER = 2 ** 31 - 1; // the longest a timer can wait
// The snapshot is what lets a page open without an answer about the account.
const saveSnapshot = (page) => page.waitForFunction(() => localStorage.getItem("duomu.snap"));
const shows = (page, text, input = MAIN) => page.waitForFunction(([input, text]) => document.querySelector(input).value === text, [input, text])
  .catch(async () => assert.equal(await page.locator(input).inputValue(), text));

for (const [name, hash, input] of [["main chat", "#/duomu", MAIN], ["session", `#/p/${encodeURIComponent("w3:p1")}`, "#input"]]) {
  test(`${name}: text typed just before a reload or a close is kept once`, async (t) => {
    const { context, server } = await openContext(t);
    let page = await openPage(context, server, hash, input), text = "draft";
    for (const ms of [0, 100, 250, 260]) {
      text += ` ${ms}`;
      await page.locator(input).fill(text);
      await page.waitForTimeout(ms);
      await reload(page, server, input);
      await shows(page, text, input);
    }
    await page.locator(input).fill("closed at once");
    const next = await context.newPage();
    await page.close({ runBeforeUnload: true });
    page = next;
    page.setDefaultTimeout(10000);
    await answered(server, () => page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" }));
    await page.locator(input).waitFor({ state: "visible" });
    await shows(page, "closed at once", input);
    assert.equal(await staged(page), 0);
  });
}

test("text of a hidden page that another tab took over is not added twice", async (t) => {
  const { context, server } = await openContext(t);
  const hidden = await openPage(context, server);
  await delaySaves(hidden, 2500);
  await hidden.locator(MAIN).fill("first");
  await hide(hidden);
  const other = await openPage(context, server);
  await shows(other, "first");
  await other.locator(MAIN).fill("first and more");
  await other.waitForTimeout(2800);
  await reload(other, server);
  await shows(other, "first and more");
});

test("what is typed before the hub confirms the account comes back with the same account", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context, server);
  await saveSnapshot(page);
  server.sessionStatus = 503;
  await reload(page, server);
  await page.locator(MAIN).fill("typed during the outage");
  server.sessionStatus = 200;
  await reload(page, server);
  await shows(page, "typed during the outage");
  assert.equal(await staged(page), 0);
});

test("what another account typed before the hub confirmed it never reaches the last one", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context, server);
  await saveSnapshot(page);
  server.principal = "bob";
  server.sessionDelayMs = 1500;
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.locator(MAIN).waitFor({ state: "visible" });
  await page.locator(MAIN).fill("bob only");
  server.sessionDelayMs = 0;
  await reload(page, server);
  await settled(page, "bob");
  await shows(page, "");
  assert.equal(await staged(page), 0);
  server.principal = "alice";
  await reload(page, server);
  await shows(page, "");
});

test("a page still waiting for its account does not hand its text to one who signed in from another tab", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context, server);
  await saveSnapshot(page);
  server.sessionStatus = 503;
  // As a tab the browser has frozen: it hears nothing from the other one, and no
  // timer looks, which would hide the page and start over. Stopped here because
  // headless, "frozen" from Page.setWebLifecycleState stops neither.
  await page.addInitScript(() => {
    addEventListener("storage", (e) => e.stopImmediatePropagation(), true);
    window.setInterval = () => 0;
  });
  await reload(page, server);
  await page.route("**/__test/session", (route) => route.abort());
  server.sessionStatus = 200;
  server.principal = "bob";
  const other = await openPage(context, server);
  // It clears up after alice and loads again.
  await settled(other, "bob");
  await other.locator(MAIN).waitFor({ state: "visible" });
  await page.locator(MAIN).fill("alice only");
  await page.close({ runBeforeUnload: true });
  await reload(other, server);
  await shows(other, "");
  assert.equal(await other.evaluate(() => Object.values(localStorage).some((v) => v.includes("alice only"))), false);
});

test("one failed session answer at the start does not leave the page unprotected", async (t) => {
  const { context, server } = await openContext(t);
  const page = await openPage(context, server);
  await saveSnapshot(page);
  await delaySaves(page, NEVER);
  await page.locator(MAIN).fill("before");
  server.sessionStatus = 503;
  await reload(page, server);
  await shows(page, "");
  server.sessionStatus = 200;
  await shows(page, "before"); // same page, no reload
  await delaySaves(page, NEVER);
  await page.locator(MAIN).fill("before and after");
  await reload(page, server);
  await shows(page, "before and after");
});

test("another account neither sees nor keeps what the last one typed on leaving", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context, server);
  await page.locator(MAIN).fill("alice only");
  server.principal = "bob";
  await reload(page, server);
  await settled(page, "bob");
  await shows(page, "");
  assert.equal(await page.evaluate(() => Object.values(localStorage).some((v) => v.includes("alice only"))), false);
});

test("a message with a card or a file survives a reload until it is out, and so does the next one", async (t) => {
  for (const [mode, card] of [["uploadMode", true], ["uploadMode", false], ["sayMode", true], ["sayMode", false]]) {
    const { context, server } = await openContext(t);
    server[mode] = "hang";
    const page = await openPage(context, server);
    if (card) await dispatchPasteText(page, MAIN, LONG);
    await attachFile(page, MAIN, "a.txt");
    await page.locator(MAIN).fill("first");
    await page.waitForTimeout(500);
    await submit(page);
    await page.waitForTimeout(200);
    await page.locator(MAIN).fill("second");
    await page.waitForTimeout(card ? 0 : 500);
    await reload(page, server);
    await shows(page, "first\n\nsecond");
    assert.equal(await page.locator(CARDS).count(), card ? 1 : 0, mode);
    assert.equal(await page.locator(FILES).count(), 1, mode);
  }
});

test("a delivered message does not come back as a draft, and what was typed meanwhile stays", async (t) => {
  const { context, server } = await openContext(t);
  const page = await openPage(context, server);
  await dispatchPasteText(page, MAIN, LONG);
  await attachFile(page, MAIN, "a.txt");
  await page.locator(MAIN).fill("sent");
  await page.waitForTimeout(500);
  await submit(page);
  await page.locator(MAIN).fill("next");
  await page.waitForTimeout(600);
  assert.equal(server.sayCalls, 1);
  await reload(page, server);
  await shows(page, "next");
  assert.equal(await page.locator(CARDS).count() + await page.locator(FILES).count(), 0);
});

test("a second message sent meanwhile does not drop the draft of one still uploading", async (t) => {
  const { context, server } = await openContext(t);
  server.uploadMode = "hang";
  const page = await openPage(context, server);
  await attachFile(page, MAIN, "a.txt");
  await page.locator(MAIN).fill("first");
  await page.waitForTimeout(500);
  await submit(page);
  await page.locator(MAIN).fill("second");
  await submit(page);
  await page.waitForTimeout(500);
  await reload(page, server);
  await shows(page, "first");
  assert.equal(await page.locator(FILES).count(), 1);
});

test("an edit undone after the page was hidden does not come back", async (t) => {
  const { context, server } = await openContext(t);
  const page = await openPage(context, server);
  await page.locator(MAIN).fill("kept");
  await page.waitForTimeout(500);
  await page.locator(MAIN).fill("kept, then not");
  await hide(page);
  assert.equal(await staged(page), 1);
  await page.locator(MAIN).fill("kept");
  await page.waitForTimeout(500);
  assert.equal(await staged(page), 0);
  await reload(page, server);
  await shows(page, "kept");
});

test("text not saved yet when another tab signs out is there after the same account signs in", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context, server);
  await page.locator(MAIN).fill("almost saved");
  await page.evaluate(() => new BroadcastChannel("duomu-drafts").postMessage({ key: null }));
  await page.locator("#login").waitFor({ state: "visible" });
  await page.locator("#login-token").fill("demo-token");
  await answered(server, () => page.evaluate(() => document.querySelector("#login-form").requestSubmit()));
  await page.locator(MAIN).waitFor({ state: "visible" });
  await shows(page, "almost saved");
});

for (const next of ["alice", "bob"]) {
  test(`text typed in one tab just before another signs out ${next === "alice" ? "is there for the same account" : "is gone for another account"}`, async (t) => {
    const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
    const page = await openPage(context, server);
    const other = await openPage(context, server);
    await page.locator(MAIN).fill("almost saved");
    // Signing out loads both tabs again.
    await Promise.all([page.waitForEvent("load"), other.waitForEvent("load"), other.evaluate(() => document.querySelector("#logout").click())]);
    server.principal = next;
    await reload(page, server);
    await settled(page, next);
    await reload(page, server);
    await shows(page, next === "alice" ? "almost saved" : "");
    if (next === "bob") assert.equal(await page.evaluate(() => Object.values(localStorage).some((v) => v.includes("almost saved"))), false);
  });
}

test("a caption typed and sent at once stays with its file while that uploads", async (t) => {
  const { context, server } = await openContext(t);
  server.uploadMode = "hang";
  const page = await openPage(context, server);
  await attachFile(page, MAIN, "a.txt");
  await page.waitForTimeout(400);
  await page.locator(MAIN).fill("caption");
  await submit(page);
  await reload(page, server);
  await shows(page, "caption");
  assert.equal(await page.locator(FILES).count(), 1);
});

test("files added and messages sent while one uploads do not replace it", async (t) => {
  for (const send of [false, true]) {
    const { context, server } = await openContext(t);
    server.uploadMode = "hang";
    const page = await openPage(context, server);
    await attachFile(page, MAIN, "a.txt");
    await page.locator(MAIN).fill("first");
    await page.waitForTimeout(400);
    await submit(page);
    await attachFile(page, MAIN, "b.txt");
    await page.locator(MAIN).fill("second");
    if (send) await submit(page);
    await page.waitForTimeout(500);
    await reload(page, server);
    await shows(page, "first\n\nsecond");
    assert.deepEqual(await page.locator(`${FILES} .fn`).allTextContents(), ["a.txt", "b.txt"]);
  }
});

const composer = async (context, page) => {
  const cdp = await context.newCDPSession(page);
  await page.locator(MAIN).press("End");
  return {
    async compose(word) {
      for (let i = 1; i <= word.length; i++) await cdp.send("Input.imeSetComposition", { text: word.slice(0, i), selectionStart: i, selectionEnd: i });
    },
    confirm: (text) => cdp.send("Input.insertText", { text }),
    crash: async () => {
      cdp.send("Page.crash").catch(() => {}); // never answers
      await page.waitForEvent("crash");
      await page.close();
    },
  };
};

// Android keyboards compose every word until the space after it.
test("a word still being composed is there after a reload and after the hidden page is killed", async (t) => {
  for (const [before, word] of [["", "tomorrow"], ["hello ", "world"]]) {
    for (const killed of [false, true]) {
      const { context, server } = await openContext(t);
      let page = await openPage(context, server);
      const ime = await composer(context, page);
      if (before) {
        await ime.compose(before.trim());
        await ime.confirm(before);
      }
      await ime.compose(word);
      await page.waitForTimeout(500);
      if (killed) {
        await hide(page);
        await ime.crash();
        page = await openPage(context, server);
      } else await reload(page, server);
      await shows(page, before + word);
    }
  }
});

test("a page left in the middle of a word does not stage it, the confirmed text it does", async (t) => {
  const { context, server } = await openContext(t);
  const page = await openPage(context, server);
  await page.locator(MAIN).fill("before ");
  await page.waitForTimeout(500);
  const ime = await composer(context, page);
  await ime.compose("nihao");
  await hide(page);
  assert.equal(await staged(page), 0);
  await ime.confirm("你好");
  await hide(page);
  assert.equal(await staged(page), 1);
  await reload(page, server);
  await shows(page, "before 你好");
});

test("sending in the middle of a word does not leave the page waiting for the word to end", async (t) => {
  const { context, server } = await openContext(t);
  server.uploadMode = "fail";
  const page = await openPage(context, server);
  await attachFile(page, MAIN, "a.txt");
  const ime = await composer(context, page);
  await ime.compose("sent");
  await submit(page);
  await shows(page, "sent");
  await page.locator(MAIN).fill("");
  await page.locator(MAIN).pressSequentially("next");
  await hide(page);
  assert.equal(await staged(page), 1);
  await reload(page, server);
  await shows(page, "next");
});

for (const reloaded of [false, true]) {
  test(`a failed upload gives its message back only after the word being composed${reloaded ? ", or after a reload" : ""}`, async (t) => {
    const { context, server } = await openContext(t);
    server.uploadMode = "hang";
    const page = await openPage(context, server);
    let fail;
    const composed = new Promise((resolve) => { fail = resolve; });
    await page.route("**/__test/upload", async (route) => {
      await composed;
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ mode: "fail" }) });
    });
    await attachFile(page, MAIN, "a.txt");
    await page.locator(MAIN).fill("sent");
    await submit(page);
    await page.locator(MAIN).focus();
    const cdp = await context.newCDPSession(page);
    await cdp.send("Input.imeSetComposition", { text: "nihao", selectionStart: 5, selectionEnd: 5 });
    fail();
    await page.locator(".toast").first().waitFor();
    await page.waitForTimeout(600);
    assert.equal(await page.locator(MAIN).inputValue(), "nihao");
    if (reloaded) {
      await reload(page, server);
      await shows(page, "sent\n\nnihao");
    } else {
      await cdp.send("Input.insertText", { text: "你好" });
      await shows(page, "sent\n你好");
    }
    assert.equal(await page.locator(FILES).count(), 1);
  });
}
