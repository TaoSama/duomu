// Headless Chromium regression tests for Batch 1 (Chat, Inbox, Prompt Sheet, Images):
// 1. Real images of varied aspect ratios (tall, normal, small icon, sticker, badge, banner)
//    keep natural proportions after load via `aspect-ratio: auto ...` (no forced box distortion).
// 2. Mobile landscape (844x390) prompt library "New template" keeps Cancel/Save inside viewport.
// 3. Inbox (#/auto/inbox) matches full top controls + row height across 390/710/1440px with
//    scoped contain-intrinsic-size on .inbox-row (CLS ~0, zero redundant loading header,
//    stable height on error/empty/few).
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

const svgDataURI = (w, h, color = "#64748b") =>
  `data:image/svg+xml;charset=utf-8,${encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}"><rect width="${w}" height="${h}" fill="${color}"/></svg>`)}`;

function makePatch({ delayMatches = [], delayMs = DELAY_MS, inboxMode = "normal" } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  const matches = ${JSON.stringify(delayMatches)};
  const ms = ${Number(delayMs)};
  const inboxMode = ${JSON.stringify(inboxMode)};
  window.__lsCalls = [];
  window.__lsCLS = 0;
  window.__lsSessionDone = false;
  try {
    new PerformanceObserver((list) => {
      for (const e of list.getEntries()) {
        if (!e.hadRecentInput) window.__lsCLS += e.value;
      }
    }).observe({ type: "layout-shift", buffered: true });
  } catch {}
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const delayed = ms > 0 && matches.some((m) => key.includes(m));
    window.__lsCalls.push({ key, delayed });
    if (delayed) await new Promise((r) => setTimeout(r, ms));
    if (u.pathname.endsWith("/api/inbox")) {
      if (inboxMode === "fail") return _json({ error: "inbox unavailable" }, 500);
      if (inboxMode === "empty") return _json({ convs: [], unread: 0, channels: [] });
    }
    const res = await _origFetch.call(this, input, init);
    if (u.pathname.endsWith("/api/session")) window.__lsSessionDone = true;
    return res;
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
  inboxMode = "normal",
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
    if (rel === "/machine-monitor-demo.js") {
      body = Buffer.concat([body, Buffer.from(makePatch({ delayMatches, delayMs, inboxMode }), "utf8")]);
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

test("Real loaded images preserve natural aspect ratios across inbox, chat markdown, file preview, and Lark doc", async (t) => {
  const page = await openDelayedPage(t, { width: 1440, height: 900, mobile: false, hash: "#/collie", delayMatches: [] });
  await page.waitForSelector("#v-duomu", { timeout: 6000 });
  const uris = {
    tall: svgDataURI(608, 3008),
    normal: svgDataURI(1208, 808),
    small: svgDataURI(48, 48),
    sticker: svgDataURI(208, 108),
    badge: svgDataURI(90, 20),
    banner: svgDataURI(1208, 68),
  };
  const dims = await page.evaluate(async (u) => {
    const host = document.createElement("div");
    host.style.cssText = "position:fixed;left:0;top:0;width:366px;z-index:9999;background:#fff;";
    host.innerHTML = `
      <figure class="im-figure"><img id="im-tall" class="im-image" src="${u.tall}"></figure>
      <figure class="im-figure"><img id="im-small" class="im-image" src="${u.small}"></figure>
      <figure class="im-figure"><img id="im-sticker" class="im-image im-sticker" src="${u.sticker}"></figure>
      <button class="md-img-btn"><img id="md-badge" src="${u.badge}"></button>
      <button class="md-img-btn"><img id="md-tall" src="${u.tall}"></button>
      <figure class="lk-figure"><span class="lk-figure-box"><img id="lk-tall" src="${u.tall}"></span></figure>
    `;
    const wide = document.createElement("div");
    wide.style.cssText = "position:fixed;left:0;top:0;width:1400px;z-index:9998;background:#fff;";
    wide.innerHTML = `
      <figure class="im-figure"><img id="im-normal" class="im-image" src="${u.normal}"></figure>
      <div class="rv-img"><img id="rv-banner" src="${u.banner}"></div>
      <div class="rv-img"><img id="rv-small" src="${u.small}"></div>
    `;
    document.body.append(host, wide);
    const imgs = [...host.querySelectorAll("img"), ...wide.querySelectorAll("img")];
    await Promise.all(imgs.map((img) => img.complete ? Promise.resolve() : new Promise((r) => { img.onload = img.onerror = r; })));
    const box = (id) => {
      const el = document.getElementById(id);
      const r = el.getBoundingClientRect();
      return { w: Math.round(r.width), h: Math.round(r.height), ar: getComputedStyle(el).aspectRatio };
    };
    const out = {
      imTall: box("im-tall"),
      imNormal: box("im-normal"),
      imSmall: box("im-small"),
      imSticker: box("im-sticker"),
      mdBadge: box("md-badge"),
      mdTall: box("md-tall"),
      lkTall: box("lk-tall"),
      rvBanner: box("rv-banner"),
      rvSmall: box("rv-small"),
    };
    host.remove();
    wide.remove();
    return out;
  }, uris);

  // Tall inbox image (608x3008, capped at max-height 300) must stay narrow (~61x300), never 260x195
  assert.ok(dims.imTall.w <= 80 && dims.imTall.h >= 280, `imTall distorted: ${JSON.stringify(dims.imTall)}`);
  // Normal inbox image (1208x808 at 1440px) must render full natural width (~448x300), not shrunk to 260x195
  assert.ok(dims.imNormal.w >= 400 && dims.imNormal.h >= 280, `imNormal shrunk: ${JSON.stringify(dims.imNormal)}`);
  // Small 48x48 image must stay small (~48x48), not expanded to 260x195
  assert.ok(dims.imSmall.w <= 64 && dims.imSmall.h <= 64, `imSmall expanded: ${JSON.stringify(dims.imSmall)}`);
  // Sticker 208x108 must preserve landscape ratio (~140x73), not forced into 120x120
  assert.ok(dims.imSticker.w >= 120 && dims.imSticker.h <= 90, `imSticker forced square: ${JSON.stringify(dims.imSticker)}`);
  // Chat markdown 90x20 badge must stay ~90x20, never expanded to 240x150
  assert.ok(dims.mdBadge.w <= 105 && dims.mdBadge.h <= 32, `mdBadge expanded: ${JSON.stringify(dims.mdBadge)}`);
  // Chat markdown tall image must stay narrow (~53x260), not boxed at 364x228
  assert.ok(dims.mdTall.w <= 80 && dims.mdTall.h >= 240, `mdTall distorted: ${JSON.stringify(dims.mdTall)}`);
  // Lark doc tall image (width 366) must display full natural height (~1811), not squished to 229px
  assert.ok(dims.lkTall.h >= 1500, `lkTall squished: ${JSON.stringify(dims.lkTall)}`);
  // File preview banner (1208x68) must stay ~1210x70, never stretched to 200px tall
  assert.ok(dims.rvBanner.h <= 90, `rvBanner stretched: ${JSON.stringify(dims.rvBanner)}`);
  // File preview 48x48 small icon must stay ~50x50, never stretched to 200px
  assert.ok(dims.rvSmall.h <= 70, `rvSmall stretched: ${JSON.stringify(dims.rvSmall)}`);
  // Unsized image rules must use `auto` so intrinsic ratio wins after load
  assert.ok(dims.imTall.ar.includes("auto"), `im-image aspect-ratio must include auto, got ${dims.imTall.ar}`);
  assert.ok(dims.lkTall.ar.includes("auto"), `lk-figure img aspect-ratio must include auto, got ${dims.lkTall.ar}`);
});

test("Mobile landscape (844x390) prompt library New Template keeps Cancel/Save inside viewport", async (t) => {
  const page = await openDelayedPage(t, {
    width: 844, height: 390, mobile: true, hash: "#/collie", delayMatches: [],
  });
  await page.waitForSelector("#v-duomu .attach", { timeout: 6000 });
  await page.click("#v-duomu .attach");
  await page.waitForSelector('[data-act="prompts"], [data-attach="prompts"]', { timeout: 4000 });
  await page.click('[data-act="prompts"], [data-attach="prompts"]');
  await page.waitForSelector(".prompt-new-template", { timeout: 4000 });
  await page.click(".prompt-new-template");
  await page.waitForSelector(".prompt-library .sheet-foot button", { timeout: 4000 });
  const foot = await page.evaluate(() => {
    const btns = [...document.querySelectorAll(".prompt-library .sheet-foot button")].filter((b) => !b.hidden);
    return btns.map((b) => {
      const r = b.getBoundingClientRect();
      return { text: b.textContent.trim(), top: Math.round(r.top), bottom: Math.round(r.bottom) };
    });
  });
  assert.ok(foot.length >= 2, `expected Cancel/Save buttons, got ${JSON.stringify(foot)}`);
  for (const b of foot) {
    assert.ok(b.bottom <= 390, `button "${b.text}" bottom ${b.bottom}px clipped outside 390px landscape viewport`);
  }
});

test("Inbox (#/auto/inbox) matches controls + row layout across 390/710/1440px with near-zero CLS and stable error height", async (t) => {
  for (const vp of [{ width: 390, height: 844 }, { width: 710, height: 900 }, { width: 1440, height: 900 }]) {
    const page = await openDelayedPage(t, {
      ...vp, hash: "#/auto/inbox",
      delayMatches: ["/api/inbox"],
    });
    await page.waitForSelector("#auto-body .inbox-split", { timeout: 6000 });
    await page.waitForTimeout(120);
    const before = await page.evaluate(() => ({
      firstRowTop: Math.round((document.querySelector("#auto-body .inbox-row")?.getBoundingClientRect().top || 0) * 10) / 10,
      hasCardH: !!document.querySelector("#auto-body .card-h"),
      skelRows: document.querySelectorAll("#auto-body .skel-row").length,
    }));
    assert.ok(before.skelRows >= 6, `${vp.width}px inbox must show >=6 skeleton rows`);
    assert.equal(before.hasCardH, false, `${vp.width}px inbox loading must not add redundant card-h header`);
    await page.waitForTimeout(DELAY_MS + 350);
    const after = await page.evaluate(() => ({
      firstRowTop: Math.round((document.querySelector("#auto-body .inbox-row")?.getBoundingClientRect().top || 0) * 10) / 10,
      skelRows: document.querySelectorAll("#auto-body .skel-row").length,
      cls: Math.round((window.__lsCLS || 0) * 1000) / 1000,
    }));
    assert.equal(after.skelRows, 0, `${vp.width}px inbox skeleton must clear after /api/inbox resolves`);
    const dy = Math.abs(after.firstRowTop - before.firstRowTop);
    assert.ok(dy <= 16, `${vp.width}px inbox first row shifted ${dy}px (before=${before.firstRowTop}, after=${after.firstRowTop})`);
    assert.ok(after.cls <= 0.02, `${vp.width}px inbox CLS ${after.cls} must be <= 0.02 (was 0.199 on 390px)`);
  }

  // Failed inbox keeps stable card height instead of collapsing from ~500px to 64px
  const failPage = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/auto/inbox",
    delayMatches: ["/api/inbox"], inboxMode: "fail",
  });
  await failPage.waitForSelector("#auto-body .inbox-split", { timeout: 6000 });
  await failPage.waitForTimeout(DELAY_MS + 350);
  const errH = await failPage.evaluate(() => Math.round(document.querySelector("#auto-body .card.load-err")?.getBoundingClientRect().height || 0));
  assert.ok(errH >= 360, `failed inbox card height ${errH}px must stay >= 360px`);
});
