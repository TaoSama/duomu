// Workbench extension views and Duomu settings while they load: nothing that is
// already on the page moves when a refresh, a retry or the settings come back.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-test.local";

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

function makePatch({ holdPattern = "", failPattern = "", view = null, settings = null } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  window.__lsHoldPattern = ${JSON.stringify(holdPattern)};
  window.__lsFailPattern = ${JSON.stringify(failPattern)};
  window.__lsSettled = false;
  let releaseFn = null;
  let gate = null;
  function resetGate() {
    window.__lsSettled = false;
    gate = new Promise((r) => { releaseFn = r; });
  }
  resetGate();
  window.__lsArm = (holdPat, failPat = "") => {
    window.__lsHoldPattern = holdPat || "";
    window.__lsFailPattern = failPat || "";
    resetGate();
  };
  window.__lsRelease = () => { if (releaseFn) releaseFn(); };
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const held = window.__lsHoldPattern && key.includes(window.__lsHoldPattern);
    if (held) await gate;
    try {
      if (window.__lsFailPattern && key.includes(window.__lsFailPattern)) {
        return _json({ error: "unavailable" }, 500);
      }
      const view = ${JSON.stringify(view)}, settings = ${JSON.stringify(settings)};
      const res = await _origFetch.call(this, input, init);
      if (view && u.pathname.endsWith("/render")) {
        const data = await res.json();
        return _json({ ...data, view: { ...data.view, ...view } });
      }
      if (settings && u.pathname === "/api/super/settings") return _json(settings);
      return res;
    } finally {
      if (held) window.__lsSettled = true;
    }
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

async function openPage({
  width = 390,
  height = 844,
  mobile = width <= 600,
  hash = "#/more",
  holdPattern = "",
  failPattern = "",
  locale = "zh-CN",
  view = null,
  settings = null,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    hasTouch: mobile,
    isMobile: mobile,
    locale,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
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
      body = Buffer.concat([body, Buffer.from(makePatch({ holdPattern, failPattern, view, settings }), "utf8")]);
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body,
    });
  });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" });
  return {
    page,
    close: async () => {
      await context.close();
      assert.deepEqual(errors, [], `unexpected page errors on ${hash} (${width}px)`);
    },
  };
}

const EXT = "#/wb/ext-11a0b2c3d4e5f60718293a4b5c6d";
const SIZES = [390, 710, 960, 1440].map((width) => ({ width, height: width === 390 ? 844 : 900 }));
const frames = (page) => page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
const inEveryWidth = (run) => Promise.all(SIZES.map(run));

// Records every place the first section is drawn at, from now on.
const trackSection = (page) => page.evaluate(() => {
  window.__tops = [];
  const frame = () => {
    const box = document.querySelector(".wb-ext-section")?.getBoundingClientRect();
    if (box?.height) window.__tops.push(box.top);
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
});
const moved = async (page) => {
  await frames(page);
  const tops = await page.evaluate(() => window.__tops);
  assert.ok(tops.length > 1, "the section stays on the page");
  return Math.max(...tops) - Math.min(...tops);
};

// Opens the view, leaves it and comes back to its cached content with the next reply held.
async function reopenCached(options, fail = "") {
  const opened = await openPage({ ...options, hash: EXT });
  const { page } = opened;
  await page.waitForSelector(".wb-ext-section");
  await page.evaluate(() => { location.hash = "#/wb/_/modules"; });
  await page.waitForSelector(".wb-tile.is-hero");
  await page.evaluate((pattern) => window.__lsArm("/render", pattern), fail);
  await page.evaluate((hash) => { location.hash = hash; }, EXT);
  await page.waitForSelector('.wb-ext[data-state="loading"] .wb-ext-section');
  return opened;
}

for (const [name, options] of Object.entries({
  "a time": {},
  "neither time nor status": { view: { updated_at: "", status: "" } },
  "only a status": { view: { updated_at: "", status: "Synced" } },
  "an older date in English": { locale: "en-US", view: { updated_at: "2026-01-27T21:14:05+08:00" } },
})) {
  test(`refreshing cached extension content with ${name} moves nothing`, async () => {
    await inEveryWidth(async (size) => {
      const { page, close } = await reopenCached({ ...options, ...size });
      try {
        await trackSection(page);
        await frames(page);
        const spinner = await page.locator(".wb-ext-refreshing .spinner").evaluate((el) => [el.offsetWidth, el.offsetHeight]);
        assert.ok(spinner[0] > 0 && spinner[0] === spinner[1], `${size.width}px: the spinner is round: ${spinner}`);
        await page.evaluate(() => window.__lsRelease());
        await page.waitForSelector('.wb-ext[data-state="ready"]');
        assert.equal(await page.locator(".wb-ext-refreshing").count(), 0);
        assert.ok(await moved(page) <= 0.5, `${size.width}px: content moved ${await moved(page)}px`);
      } finally {
        await close();
      }
    });
  });
}

test("a retry that fails again moves nothing and keeps the focus on its button", async () => {
  await inEveryWidth(async (size) => {
    const { page, close } = await reopenCached(size, "/render");
    try {
      await page.evaluate(() => window.__lsRelease());
      await page.waitForSelector('.wb-ext[data-state="error"]');
      await trackSection(page);
      await page.evaluate(() => window.__lsArm("/render", "/render"));
      const retry = page.locator(".wb-ext-status [data-wb-reload]");
      await retry.focus();
      await page.keyboard.press("Enter");
      await page.waitForSelector('.wb-ext[data-state="loading"]');
      await frames(page);
      const focused = () => page.evaluate(() => !!document.activeElement.closest(".wb-ext-status [data-wb-reload]"));
      const during = { focused: await focused(), spinner: await page.locator(".wb-ext-status .spinner").isVisible() };
      await page.evaluate(() => window.__lsRelease());
      await page.waitForSelector('.wb-ext[data-state="error"]');
      assert.ok(await moved(page) <= 0.5, `${size.width}px: content moved ${await moved(page)}px`);
      assert.deepEqual(during, { focused: true, spinner: true }, `${size.width}px: while retrying`);
      assert.equal(await focused(), true, `${size.width}px: focus after it failed`);

      await page.evaluate(() => window.__lsArm("/render"));
      await retry.click();
      await page.evaluate(() => window.__lsRelease());
      await page.waitForSelector('.wb-ext[data-state="ready"]');
      assert.equal(await page.locator(".wb-ext-status").count(), 0, "a retry that works puts the notice away");
    } finally {
      await close();
    }
  });
});

const FIELDS = "#duomu-settings-body .card:first-child .set-grid.four > *";
const fieldPlaces = (page) => page.locator(FIELDS).evaluateAll((fields) => fields.map((field) => {
  const box = field.getBoundingClientRect(), control = field.querySelector(".pick, .skel-box").getBoundingClientRect();
  return [box.x, box.y, box.width, control.y, control.height].map(Math.round);
}));

for (const [mode, options] of Object.entries({ normal: {}, empty: { settings: { settings: {} } }, fail: { failPattern: "/api/super/settings" } })) {
  test(`Duomu settings (${mode}) load behind bars that hold the places of the real fields`, async () => {
    await inEveryWidth(async (size) => {
      const { page, close } = await openPage({ ...size, ...options, hash: "#/settings/duomu", holdPattern: "/api/super/settings" });
      try {
        await page.waitForSelector('#duomu-settings-body .card[aria-busy="true"]');
        const heights = await page.evaluate(() => new Promise((resolve) => {
          const seen = [];
          const frame = () => {
            seen.push(document.querySelector("#duomu-settings-body .card").getBoundingClientRect().height);
            if (seen.length < 10) requestAnimationFrame(frame); else resolve(seen);
          };
          frame();
        }));
        assert.equal(new Set(heights).size, 1, `${size.width}px: placeholder height changes: ${heights}`);
        const bars = await page.locator("#duomu-settings-body .skel-line").evaluateAll((all) => all.map((el) => el.getBoundingClientRect().width));
        assert.ok(bars.length && bars.every((width) => width > 0), `${size.width}px: bar widths ${bars}`);
        const held = await fieldPlaces(page);
        await page.evaluate(() => window.__lsRelease());
        await page.waitForSelector(mode === "fail" ? "#duomu-settings-body .skel-err" : "#settings-form .set-grid.four .pick");
        assert.equal(await page.locator("#duomu-settings-body :is([aria-busy=true], .skel-field)").count(), 0);
        if (mode !== "fail") assert.deepEqual(held, await fieldPlaces(page), `${size.width}px: places of the fields`);
      } finally {
        await close();
      }
    });
  });
}

test("Mobile More (#/more) writes zero localStorage snapshot cache", async () => {
  const { page, close } = await openPage({ width: 390, height: 844, hash: "#/more" });
  try {
    await page.waitForSelector("#more-body .mob-row", { timeout: 10000 });
    await page.waitForTimeout(150);
    const moreKeys = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("moreSnap")));
    assert.deepEqual(moreKeys, [], `Mobile More must not persist localStorage snapshot (found ${JSON.stringify(moreKeys)})`);
  } finally {
    await close();
  }
});
