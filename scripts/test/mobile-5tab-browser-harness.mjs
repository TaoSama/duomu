// Shared Playwright harness for Mobile 5-Tab browser E2E suites.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
export const DEMO_URL = "http://collie-test.local/";

export async function launchChromium() {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  return chromium.launch(options);
}

export async function openMobile5TabDemo(browser, t, {
  width = 390,
  height = 844,
  mobile = true,
  lang = "zh",
  theme = "light",
  quickview = false,
  safeBottom = 0,
} = {}, hash = "#/collie") {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.route("**/demo.js*", async (route) => {
    const res = await route.fetch().catch(() => null);
    let body;
    if (res) {
      body = await res.text();
    } else {
      const demoDir = process.env.DUOMU_TEST_DEMO_DIR || new URL("../../docs/demo", import.meta.url).pathname;
      body = await readFile(`${demoDir}/demo.js`, "utf8");
    }
    body = body.replace(
      "  const aliases = ",
      `  settings.settings.mobile_quickview = ${JSON.stringify(Boolean(quickview))};\n  const aliases = `,
    );
    body += `
;(() => {
  window.__testReadAllPayloads = [];
  window.__testReadAllCalls = 0;
  window.__testTimerGets = 0;
  window.__testRemotePausedTimers = new Set();
  window.__testEventsES = null;
  const OrigES = window.EventSource;
  if (OrigES) {
    class TrackedES extends OrigES {
      constructor(url) {
        super(url);
        if (String(url).includes("/api/events")) window.__testEventsES = this;
      }
    }
    TrackedES.CONNECTING = OrigES.CONNECTING;
    TrackedES.OPEN = OrigES.OPEN;
    TrackedES.CLOSED = OrigES.CLOSED;
    window.EventSource = TrackedES;
  }
  const demoFetch = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const url = new URL(String(input?.url || input), location.href);
    const method = String(init?.method || "GET").toUpperCase();
    if (url.pathname === "/api/inbox/read-all") {
      window.__testReadAllCalls++;
      try { window.__testReadAllPayloads.push(JSON.parse(init.body || "{}")); } catch {}
    }
    if (url.pathname === "/api/super/timers" && method === "GET") {
      window.__testTimerGets++;
      const res = await demoFetch(input, init);
      if (window.__testRemotePausedTimers.size === 0) return res;
      const data = await res.json();
      const timers = (data.timers || []).map((item) => (
        window.__testRemotePausedTimers.has(item.id)
          ? { ...item, paused: true }
          : item
      ));
      return new Response(JSON.stringify({ ...data, timers }), {
        status: res.status,
        headers: { "Content-Type": "application/json; charset=utf-8" },
      });
    }
    return demoFetch(input, init);
  };
})();`;
    await route.fulfill({ contentType: "text/javascript; charset=utf-8", body });
  });
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  if (safeBottom > 0) {
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setSafeAreaInsetsOverride", {
      insets: { top: 44, topMax: 44, bottom: safeBottom, bottomMax: safeBottom },
    });
  }
  await page.goto(DEMO_URL + "?clean" + hash, { waitUntil: "networkidle" });
  await page.locator("#app").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero pageerror"));
  return { context, page };
}
