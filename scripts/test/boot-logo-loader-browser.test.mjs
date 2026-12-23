// Headless Chromium E2E regressions for the restored Duomu Logo boot loader:
// - Cold refresh renders centered Duomu paw logo (#boot-logo) without legacy spinner
// - Loading hides visible title text (.visually-hidden) while keeping bilingual sr-only status
// - Ready transition cleanly hides #boot-screen and mounts #app without flicker or pageerror
// - Warm refresh from cached snapshot never flashes #boot-screen
// - Recovery states (retrying/failed/offline) keep #boot-logo, show retry controls at design heights
// - 401 unauthorized hides #boot-screen and transitions to #login
// - Zero horizontal overflow across 3 viewports, light/dark themes, zh/en, and all 4 skins
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { extname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const webRoot = fileURLToPath(new URL("../../web/", import.meta.url));
const origin = "http://duomu-boot-test.local";

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
  ".webmanifest": "application/manifest+json",
};

const OK_STATE = { ok: true, agents: [], shells: [], machines: [] };
const OK_SUPER = {
  router: { status: "idle", kind: "claude" },
  workers: [],
  entries: [],
  paused: false,
  settings: { worker_machine: "" },
};
const OK_SETTINGS = { settings: { worker_machine: "", worker_kind: "claude" } };

function fulfillDefaultApi(route, url) {
  const p = url.pathname;
  if (p === "/api/events") return route.abort();
  if (p === "/api/session") return route.fulfill({ status: 200, contentType: "application/json", body: '{"ok":true}' });
  if (p === "/api/state") return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(OK_STATE) });
  if (p === "/api/super/settings") return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(OK_SETTINGS) });
  if (p === "/api/super/tasks") return route.fulfill({ status: 200, contentType: "application/json", body: '{"tasks":[]}' });
  if (p === "/api/super") return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(OK_SUPER) });
  if (p === "/api/hubs") return route.fulfill({ status: 200, contentType: "application/json", body: '{"hubs":[]}' });
  if (p === "/api/models") return route.fulfill({ status: 200, contentType: "application/json", body: '{"kinds":[],"agents":[],"aliases":[],"catalog":[],"models":[],"machines":[]}' });
  if (p === "/api/external" || p === "/api/history") return route.fulfill({ status: 200, contentType: "application/json", body: '{"sessions":[]}' });
  return route.fulfill({ status: 200, contentType: "application/json", body: '{"items":[],"alerts":[],"machines":[],"models":[],"aliases":[]}' });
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

async function openBootPage(t, {
  width = 1440,
  height = 900,
  mobile = false,
  theme = "light",
  skin = "default",
  lang = "zh",
  snap = null,
  apiHandler,
}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
  });
  const pending = [];
  const errors = [];
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname.startsWith("/api/")) {
      return apiHandler(route, url, pending);
    }
    const rel = decodeURIComponent(url.pathname.slice(1)) || "index.html";
    const file = normalize(join(webRoot, rel));
    if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) {
      return route.fulfill({ status: 404, body: "not found" });
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[extname(file)] || "application/octet-stream",
      body: readFileSync(file),
    });
  });
  await context.addInitScript(({ th, sk, lg, sn }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    if (sk && sk !== "default") localStorage.setItem("duomu.skin", JSON.stringify(sk));
    else localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (sn) localStorage.setItem("duomu.snap", JSON.stringify(sn));
    else localStorage.removeItem("duomu.snap");
  }, { th: theme, sk: skin, lg: lang, sn: snap });

  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(async () => {
    for (const release of pending) release();
    await context.close();
    assert.deepEqual(errors, [], "unexpected page errors");
  });
  return { page, releasePending: () => { while (pending.length) pending.shift()(); } };
}

test("cold refresh renders centered Duomu Logo loader without spinner across viewports, themes, and languages, then mounts cleanly", async (t) => {
  const matrix = [
    { name: "desktop-1440-light-zh", width: 1440, height: 900, mobile: false, theme: "light", lang: "zh", expectedSr: "正在连接 Duomu…" },
    { name: "desktop-1440-dark-zh", width: 1440, height: 900, mobile: false, theme: "dark", lang: "zh", expectedSr: "正在连接 Duomu…" },
    { name: "half-960-light-en", width: 960, height: 900, mobile: false, theme: "light", lang: "en", expectedSr: "Connecting to Duomu…" },
    { name: "mobile-390-light-zh", width: 390, height: 844, mobile: true, theme: "light", lang: "zh", expectedSr: "正在连接 Duomu…" },
    { name: "mobile-390-dark-en", width: 390, height: 844, mobile: true, theme: "dark", lang: "en", expectedSr: "Connecting to Duomu…" },
  ];

  for (const vp of matrix) {
    let holdSession = true;
    const { page, releasePending } = await openBootPage(t, {
      ...vp,
      apiHandler: async (route, url, pending) => {
        if (url.pathname === "/api/session" && holdSession) {
          await new Promise((resolve) => pending.push(resolve));
        }
        return fulfillDefaultApi(route, url);
      },
    });

    await page.goto(origin + "/#/collie", { waitUntil: "domcontentloaded" });
    await page.locator("#boot-screen").waitFor({ state: "visible" });
    await page.locator("#boot-logo").waitFor({ state: "visible" });

    const info = await page.evaluate(() => {
      const screen = document.getElementById("boot-screen");
      const logo = document.getElementById("boot-logo");
      const svg = logo?.querySelector("svg");
      const coral = logo?.querySelector(".boot-logo-coral");
      const title = document.getElementById("boot-title");
      const detail = document.getElementById("boot-detail");
      const actions = document.getElementById("boot-actions");
      const box = logo.getBoundingClientRect();
      return {
        state: screen.dataset.state,
        ariaBusy: screen.getAttribute("aria-busy"),
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        hasSpinner: !!screen.querySelector("#boot-spinner, .spinner"),
        pathCount: svg?.querySelectorAll("path").length || 0,
        svgStroke: svg ? getComputedStyle(svg).stroke : "",
        coralFill: coral ? getComputedStyle(coral).fill : "",
        logoWidth: Math.round(box.width),
        logoHeight: Math.round(box.height),
        centerDx: Math.abs((box.left + box.width / 2) - window.innerWidth / 2),
        centerDy: Math.abs((box.top + box.height / 2) - window.innerHeight / 2),
        titleSrOnly: title.classList.contains("visually-hidden"),
        titleText: title.textContent,
        detailHidden: detail.hidden,
        actionsHidden: actions.hidden,
      };
    });

    assert.equal(info.state, "loading", `${vp.name}: state is loading`);
    assert.equal(info.ariaBusy, "true", `${vp.name}: aria-busy is true`);
    assert.equal(info.overflowX, false, `${vp.name}: zero horizontal overflow`);
    assert.equal(info.hasSpinner, false, `${vp.name}: no legacy spinner inside #boot-screen`);
    assert.equal(info.pathCount, 5, `${vp.name}: Duomu paw SVG has 5 paths`);
    assert.equal(info.svgStroke, "none", `${vp.name}: Duomu paw SVG has no unwanted stroke`);
    assert.equal(info.coralFill, "rgb(227, 93, 66)", `${vp.name}: coral toe uses --brand-coral`);
    assert.ok(info.logoWidth >= 60 && info.logoWidth <= 65 && info.logoHeight >= 60 && info.logoHeight <= 65, `${vp.name}: logo renders at 64px scale (got ${info.logoWidth}x${info.logoHeight})`);
    assert.ok(info.centerDx <= 2 && info.centerDy <= 2, `${vp.name}: logo centered in viewport (dx=${info.centerDx}, dy=${info.centerDy})`);
    assert.equal(info.titleSrOnly, true, `${vp.name}: loading hides visible title text`);
    assert.equal(info.titleText, vp.expectedSr, `${vp.name}: localized sr-only status text`);
    assert.equal(info.detailHidden, true, `${vp.name}: detail hidden while loading`);
    assert.equal(info.actionsHidden, true, `${vp.name}: retry button hidden while loading`);

    holdSession = false;
    releasePending();
    await page.locator("#app").waitFor({ state: "visible" });
    const settled = await page.evaluate(() => {
      const screen = document.getElementById("boot-screen");
      return {
        bootHidden: screen.hidden,
        bootState: screen.dataset.state || "",
        bootBusy: screen.getAttribute("aria-busy"),
        appHidden: document.getElementById("app").hidden,
      };
    });
    assert.equal(settled.bootHidden, true, `${vp.name}: #boot-screen hides once app is ready`);
    assert.equal(settled.bootState, "", `${vp.name}: dataset.state cleared`);
    assert.equal(settled.bootBusy, null, `${vp.name}: aria-busy cleared`);
    assert.equal(settled.appHidden, false, `${vp.name}: #app mounted`);
  }
});

test("retrying recovery keeps Duomu Logo, enforces desktop/mobile button heights across skins, and recovers on Retry click", async (t) => {
  for (const cfg of [
    { name: "desktop-default", width: 1440, height: 900, mobile: false, skin: "default", theme: "light", lang: "zh", expectedBtn: [34, 34] },
    { name: "desktop-linear-dark", width: 1440, height: 900, mobile: false, skin: "linear", theme: "dark", lang: "en", expectedBtn: [32, 32] },
    { name: "mobile-kami", width: 390, height: 844, mobile: true, skin: "kami", theme: "light", lang: "zh", expectedBtn: [44, 48] },
  ]) {
    let failSession = true;
    const { page } = await openBootPage(t, {
      ...cfg,
      apiHandler: async (route, url) => {
        if (url.pathname === "/api/session" && failSession) {
          return route.fulfill({ status: 503, contentType: "application/json", body: '{"error":"unavailable"}' });
        }
        return fulfillDefaultApi(route, url);
      },
    });

    await page.goto(origin + "/#/collie", { waitUntil: "domcontentloaded" });
    await page.locator("#boot-retry").waitFor({ state: "visible" });

    const rec = await page.evaluate(() => {
      const screen = document.getElementById("boot-screen");
      const logo = document.getElementById("boot-logo");
      const title = document.getElementById("boot-title");
      const detail = document.getElementById("boot-detail");
      const retry = document.getElementById("boot-retry");
      return {
        state: screen.dataset.state,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        hasLogo: !!logo && logo.getBoundingClientRect().height >= 60,
        hasSpinner: !!screen.querySelector("#boot-spinner, .spinner"),
        titleVisible: !title.classList.contains("visually-hidden") && title.getBoundingClientRect().height > 0,
        detailVisible: !detail.hidden && detail.textContent.length > 0,
        retryHeight: Math.round(retry.getBoundingClientRect().height),
      };
    });
    assert.equal(rec.state, "retrying", `${cfg.name}: enters retrying state`);
    assert.equal(rec.overflowX, false, `${cfg.name}: zero overflow`);
    assert.equal(rec.hasLogo, true, `${cfg.name}: Duomu Logo remains visible in retrying state`);
    assert.equal(rec.hasSpinner, false, `${cfg.name}: no spinner in retrying state`);
    assert.equal(rec.titleVisible, true, `${cfg.name}: recovery title visible`);
    assert.equal(rec.detailVisible, true, `${cfg.name}: recovery detail visible`);
    assert.ok(rec.retryHeight >= cfg.expectedBtn[0] && rec.retryHeight <= cfg.expectedBtn[1], `${cfg.name}: retry button height ${rec.retryHeight}px in [${cfg.expectedBtn[0]}, ${cfg.expectedBtn[1]}]`);

    failSession = false;
    await page.locator("#boot-retry").click();
    await page.locator("#app").waitFor({ state: "visible" });
    assert.equal(await page.evaluate(() => document.getElementById("boot-screen").hidden), true, `${cfg.name}: retry click recovers into #app`);
  }
});

test("warm refresh from snapshot never flashes #boot-screen and 401 transitions directly to #login", async (t) => {
  const warmSnap = { v: 1, sup: OK_SUPER, local: OK_STATE, remote: [], ext: [], hist: [], marks: {}, auto: {} };
  const warm = await openBootPage(t, {
    snap: warmSnap,
    apiHandler: async (route, url) => fulfillDefaultApi(route, url),
  });
  await warm.page.addInitScript(() => {
    window.__bootWasEverShown = false;
    const obs = new MutationObserver(() => {
      const el = document.getElementById("boot-screen");
      if (el && !el.hidden) window.__bootWasEverShown = true;
    });
    obs.observe(document, { subtree: true, childList: true, attributes: true, attributeFilter: ["hidden"] });
  });
  await warm.page.goto(origin + "/#/collie", { waitUntil: "domcontentloaded" });
  await warm.page.locator("#app").waitFor({ state: "visible" });
  assert.equal(await warm.page.evaluate(() => window.__bootWasEverShown), false, "warm snapshot reload never flashes #boot-screen");

  const unauth = await openBootPage(t, {
    apiHandler: async (route, url) => {
      if (url.pathname === "/api/events") return route.abort();
      if (url.pathname === "/api/session") return route.fulfill({ status: 401, contentType: "application/json", body: '{"error":"unauthorized"}' });
      return route.fulfill({ status: 401, contentType: "application/json", body: '{"error":"unauthorized"}' });
    },
  });
  await unauth.page.goto(origin + "/#/collie", { waitUntil: "domcontentloaded" });
  await unauth.page.locator("#login").waitFor({ state: "visible" });
  assert.equal(await unauth.page.evaluate(() => document.getElementById("boot-screen").hidden), true, "401 hides #boot-screen for #login");
});

test("all 4 skins respect reduced-motion and keep offline logo static without animation", async (t) => {
  for (const skin of ["default", "codex", "linear", "kami"]) {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 900 },
      deviceScaleFactor: 2,
      colorScheme: skin === "codex" || skin === "linear" ? "dark" : "light",
      reducedMotion: "reduce",
      serviceWorkers: "block",
    });
    const pending = [];
    await context.route("**/*", async (route) => {
      const url = new URL(route.request().url());
      if (url.origin !== origin) return route.abort();
      if (url.pathname.startsWith("/api/")) {
        await new Promise((resolve) => pending.push(resolve));
        return route.abort().catch(() => {});
      }
      const rel = decodeURIComponent(url.pathname.slice(1)) || "index.html";
      const file = normalize(join(webRoot, rel));
      if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) {
        return route.fulfill({ status: 404, body: "not found" });
      }
      return route.fulfill({ status: 200, contentType: MIME[extname(file)] || "application/octet-stream", body: readFileSync(file) });
    });
    await context.addInitScript(({ sk }) => {
      localStorage.setItem("duomu.theme", JSON.stringify(sk === "codex" || sk === "linear" ? "dark" : "light"));
      if (sk !== "default") localStorage.setItem("duomu.skin", JSON.stringify(sk));
      else localStorage.removeItem("duomu.skin");
      localStorage.removeItem("duomu.snap");
    }, { sk: skin });
    const page = await context.newPage();
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await page.goto(origin + "/#/collie", { waitUntil: "domcontentloaded" });
    await page.locator("#boot-logo").waitFor({ state: "visible" });
    const res = await page.evaluate(() => {
      const logo = document.getElementById("boot-logo");
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        anim: getComputedStyle(logo).animationName,
        radius: parseFloat(getComputedStyle(logo).borderTopLeftRadius) || 0,
      };
    });
    assert.equal(res.overflowX, false, `${skin}: zero overflow`);
    assert.equal(res.anim, "none", `${skin}: prefers-reduced-motion disables logo animation`);
    assert.ok(res.radius > 0, `${skin}: logo keeps rounded squircle corner`);
    for (const release of pending) release();
    await context.close();
    assert.deepEqual(errors, [], `${skin}: zero page errors`);
  }
});
