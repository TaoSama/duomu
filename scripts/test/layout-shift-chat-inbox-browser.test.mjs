// Headless Chromium regression test preventing layout shifts across Chat,
// Inbox list/detail, prompt library sheet, and unsized media/doc images.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-test.local";
const DELAY_MS = 450;

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

function makeDelayPatch(delayMatches, delayMs) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const matches = ${JSON.stringify(delayMatches)};
  const ms = ${Number(delayMs)};
  window.__lsCalls = [];
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const delayed = ms > 0 && matches.some((m) => key.includes(m));
    window.__lsCalls.push({ key, delayed });
    if (delayed) await new Promise((r) => setTimeout(r, ms));
    return await _origFetch.call(this, input, init);
  };
})();
`;
}

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openDelayedPage(t, {
  width = 390,
  height = 844,
  mobile = width <= 600,
  hash = "#/collie",
  delayMatches = [],
  delayMs = DELAY_MS,
  storage = null,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    hasTouch: mobile,
    isMobile: mobile,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await context.route(`${ORIGIN}/**`, (route) => {
    const url = new URL(route.request().url());
    const rel = url.pathname === "/" ? "/index.html" : url.pathname;
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) {
      return route.fulfill({ status: 404, body: "not found" });
    }
    let body = readFileSync(full);
    if (rel === "/demo.js") {
      body = Buffer.concat([body, Buffer.from(makeDelayPatch(delayMatches, delayMs), "utf8")]);
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body,
    });
  });
  if (storage) {
    await context.addInitScript((entries) => {
      for (const [k, v] of entries) {
        try { localStorage.setItem(k, v); } catch {}
      }
    }, storage);
  }
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], `unexpected page errors on ${hash} (${width}px)`));
  await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" });
  return page;
}

test("Chat & Inbox unsized media, doc figures, and prompt library sheet reserve layout space before load", async (t) => {
  const page = await openDelayedPage(t, { width: 390, height: 844, hash: "#/collie", delayMatches: [] });
  await page.waitForSelector("#v-duomu", { timeout: 6000 });
  const metrics = await page.evaluate(() => {
    const probe = document.createElement("div");
    probe.style.width = "320px";
    probe.innerHTML = `
      <figure class="im-figure"><img class="im-image" alt=""></figure>
      <figure class="im-figure"><img class="im-image im-sticker" alt=""></figure>
      <button class="md-img-btn"><img class="md-img" alt=""></button>
      <div class="rv-img"><img alt=""></div>
      <figure class="lk-figure"><span class="lk-figure-box"><img alt=""></span></figure>
      <div class="prompt-library"><div class="sheet-body"></div></div>
    `;
    document.body.appendChild(probe);
    const out = {
      imH: Math.round(probe.querySelector(".im-image:not(.im-sticker)").getBoundingClientRect().height),
      stH: Math.round(probe.querySelector(".im-image.im-sticker").getBoundingClientRect().height),
      mdH: Math.round(probe.querySelector(".md-img").getBoundingClientRect().height),
      rvH: Math.round(probe.querySelector(".rv-img img").getBoundingClientRect().height),
      lkH: Math.round(probe.querySelector(".lk-figure img").getBoundingClientRect().height),
      plH: Math.round(probe.querySelector(".prompt-library .sheet-body").getBoundingClientRect().height),
    };
    probe.remove();
    return out;
  });
  assert.ok(metrics.imH >= 150, `.im-image height ${metrics.imH}px must reserve 4/3 box >= 150px`);
  assert.ok(metrics.stH >= 100, `.im-sticker height ${metrics.stH}px must reserve square box >= 100px`);
  assert.ok(metrics.mdH >= 120, `.md-img height ${metrics.mdH}px must reserve 16/10 box >= 120px`);
  assert.ok(metrics.rvH >= 180, `.rv-img img height ${metrics.rvH}px must reserve >= 180px`);
  assert.ok(metrics.lkH >= 150, `.lk-figure img height ${metrics.lkH}px must reserve 16/10 box >= 150px`);
  assert.ok(metrics.plH >= 240, `.prompt-library .sheet-body height ${metrics.plH}px must reserve >= 240px`);
});

test("Inbox (#/auto/inbox) cold load renders multi-row skeleton instead of collapsing to 40px status bar", async (t) => {
  const page = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/auto/inbox",
    delayMatches: ["/api/inbox"],
  });
  await page.waitForSelector("#auto-body .card", { timeout: 6000 });
  await page.waitForTimeout(120);
  const loading = await page.evaluate(() => ({
    cardH: Math.round(document.querySelector("#auto-body .card")?.getBoundingClientRect().height || 0),
    skelRows: document.querySelectorAll("#auto-body .skel-row").length,
  }));
  assert.ok(loading.skelRows >= 6, `inbox loading must render >= 6 skeleton rows (got ${loading.skelRows})`);
  assert.ok(loading.cardH >= 360, `inbox loading card height ${loading.cardH}px must reserve >= 360px (was 40px)`);
  await page.waitForTimeout(DELAY_MS + 250);
  const settled = await page.evaluate(() => ({
    skelRows: document.querySelectorAll("#auto-body .skel-row").length,
    calls: window.__lsCalls.filter((c) => c.delayed).length,
  }));
  assert.equal(settled.skelRows, 0, "inbox skeleton rows must settle once /api/inbox resolves");
  assert.ok(settled.calls >= 1, "delayed /api/inbox must have fired");
});

test("Chat header status hydrates cached slots on first paint before /api/super/history and /api/ext/header-status settle", async (t) => {
  const now = Date.now();
  const storage = [
    ["duomu.header-status-auth-gen", JSON.stringify("g1")],
    ["duomu.header-status-cache", JSON.stringify({
      v: 2, authGen: "g1", savedAt: now,
      slot: {
        id: "usage", name: "订阅用量", label: "用量", state: "ok",
        status: {
          title: "订阅用量",
          compact: "Claude · 5H 72%",
          subline: "5H 72%",
          items: [{ label: "Claude", value: "" }, { label: "5H", value: "72%", percent: 72 }],
          sections: [{
            title: "订阅额度",
            rows: [{ label: "Claude", meters: [{ label: "5H", value: "剩 72%", percent: 72 }] }],
          }],
        },
      },
    })],
  ];

  // Reopen with /api/super/history and /api/ext/header-status delayed: cached slot
  // must already be hydrated inside showApp()->route() on frame 0 instead of popping
  // in after history loads and pushing #thread down.
  const page = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/collie",
    delayMatches: ["/api/super/history", "/api/ext/header-status"],
    storage,
  });
  await page.waitForSelector("#app:not([hidden])", { timeout: 6000 });
  await page.waitForTimeout(120);
  const preHistory = await page.evaluate(() => {
    const slotEl = document.querySelector("#v-duomu [data-hdr-slots]");
    const chatTop = document.querySelector("#thread")?.getBoundingClientRect().top || 0;
    return {
      hasSlot: !!slotEl && !slotEl.hidden && (slotEl.textContent || "").includes("72%"),
      chatTop: Math.round(chatTop * 10) / 10,
    };
  });
  await page.waitForTimeout(DELAY_MS + 250);
  const postHistory = await page.evaluate(() => ({
    chatTop: Math.round((document.querySelector("#thread")?.getBoundingClientRect().top || 0) * 10) / 10,
    calls: window.__lsCalls.filter((c) => c.delayed).length,
  }));
  assert.ok(postHistory.calls >= 1, "delayed history/header-status calls must have fired");
  assert.ok(preHistory.hasSlot, "cached header status slot must hydrate during route() before history resolves");
  assert.ok(Math.abs(postHistory.chatTop - preHistory.chatTop) <= 4, `chat top shifted ${postHistory.chatTop - preHistory.chatTop}px when history/header-status settled`);
});
