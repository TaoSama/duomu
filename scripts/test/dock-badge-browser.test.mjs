// Standalone Headless Chromium E2E regressions for PWA Dock Badge:
// 3-mode selector (off / pending / pending_alerts) in Preferences -> Notifications,
// real-time Badging API calls on load, mode switch, SSE pending/alert updates,
// strict exclusion of warn/info alerts and unread messages, zero-count clear,
// foreground visibility/focus sync, unsupported Badging API silent degradation,
// zh/en live language switch, light/dark themes, and 3-viewport design-system sizing.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, {
  width = 1440,
  height = 900,
  mobile = false,
  lang = "zh",
  theme = "light",
  skin = null,
  supported = true,
  initialMode = null,
  keepStorage = false,
} = {}, path = "?failover=active&resource-alert=all#/settings/general") {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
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
  await context.addInitScript(({ th, lg, sk, sup, mode, keep }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    if (sk) localStorage.setItem("duomu.skin", JSON.stringify(sk));
    else localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (!keep) {
      localStorage.removeItem("duomu.topAlerts.snoozed.v1");
      if (mode === null) localStorage.removeItem("duomu.dockBadge");
      else localStorage.setItem("duomu.dockBadge", JSON.stringify(mode));
    }
    window.__badgeCalls = [];
    if (sup) {
      Object.defineProperty(navigator, "setAppBadge", {
        configurable: true,
        value(n) {
          window.__badgeCalls.push({ op: "set", count: n });
          return Promise.resolve();
        },
      });
      Object.defineProperty(navigator, "clearAppBadge", {
        configurable: true,
        value() {
          window.__badgeCalls.push({ op: "clear", count: 0 });
          return Promise.resolve();
        },
      });
    } else {
      Object.defineProperty(navigator, "setAppBadge", { configurable: true, value: undefined });
      Object.defineProperty(navigator, "clearAppBadge", { configurable: true, value: undefined });
    }
  }, { th: theme, lg: lang, sk: skin, sup: supported, mode: initialMode, keep: keepStorage });

  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push(`console.error: ${msg.text()}`);
  });
  await page.goto(demo + path, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "page/console errors"));
  return page;
}

test("3-mode switching, error+ alert summation, warn/info/unread exclusion, SSE updates, zero clear, and focus sync", async (t) => {
  const page = await open(t, { keepStorage: true }, "?resource-alert=all#/settings/general");
  await page.evaluate(() => {
    localStorage.removeItem("duomu.dockBadge");
    localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  });
  await page.reload({ waitUntil: "networkidle" });

  const seg = page.locator('#prefs-body .seg[data-pref="dockBadge"]');
  await seg.waitFor({ state: "visible" });

  // Exactly 3 modes in zh: 关闭 / 待确认 / 待确认 + 报警, default = pending
  const btns = await seg.locator('button[role="radio"]').evaluateAll((els) =>
    els.map((e) => ({ v: e.dataset.v, text: e.textContent.trim(), checked: e.getAttribute("aria-checked") }))
  );
  assert.deepEqual(btns, [
    { v: "off", text: "关闭", checked: "false" },
    { v: "pending", text: "待确认", checked: "true" },
    { v: "pending_alerts", text: "待确认 + 报警", checked: "false" },
  ]);

  // Verify default mode ("pending") counts ONLY pending confirmations (chat pending + blocked panes),
  // strictly excluding error alerts, main chat unread, and unread inbox conversations.
  const initial = await page.evaluate(async () => {
    const [supRes, stateRes, inboxRes] = await Promise.all([
      fetch("/api/super").then((r) => r.json()),
      fetch("/api/state").then((r) => r.json()),
      fetch("/api/inbox").then((r) => r.json()),
    ]);
    const chatPending = (supRes.pending || []).length;
    const blockedPanes = (stateRes.agents || []).filter((a) => a.status === "blocked" && !a.quiet_ask && !a.ask_muted).length;
    const inboxUnreadConvs = (inboxRes.convs || []).filter((c) => c.unread > 0).length;
    const chatUnread = Number(supRes.read?.unread) || 0;
    return {
      chatPending,
      blockedPanes,
      inboxUnreadConvs,
      chatUnread,
      last: window.__badgeCalls.at(-1),
    };
  });
  assert.ok(initial.chatPending > 0, `expected demo chat pending > 0, got ${initial.chatPending}`);
  assert.ok(initial.blockedPanes > 0, `expected demo blocked panes > 0, got ${initial.blockedPanes}`);
  assert.ok(initial.inboxUnreadConvs > 0, `expected demo unread inbox convs > 0 to prove exclusion, got ${initial.inboxUnreadConvs}`);
  const basePending = initial.chatPending + initial.blockedPanes;
  assert.deepEqual(initial.last, { op: "set", count: basePending }, "pending mode excludes alerts and unread");

  // Switch to "待确认 + 报警": resource-alert=all has 1 fatal (resource_critical), 1 error (small_model_fail),
  // 1 warn (cache_low) => exactly +2 error+ alerts (warn & unread excluded!)
  await seg.locator('button[data-v="pending_alerts"]').click();
  const afterAlertsMode = await page.evaluate(() => ({
    stored: JSON.parse(localStorage.getItem("duomu.dockBadge")),
    last: window.__badgeCalls.at(-1),
  }));
  assert.equal(afterAlertsMode.stored, "pending_alerts");
  assert.deepEqual(afterAlertsMode.last, { op: "set", count: basePending + 2 });

  // Live SSE update adding node_offline (error) increments by +1 immediately
  await page.evaluate(() => {
    window.demoResourceAlerts([
      { id: "r1", dismiss_id: "r1", machine_id: "hub", kind: "resource_critical", severity: "danger", summary: "mem critical" },
      { id: "s1", dismiss_id: "s1", machine_id: "hub", kind: "small_model_fail", severity: "danger", summary: "model fail" },
      { id: "n1", dismiss_id: "n1", machine_id: "node-a", kind: "node_offline", severity: "danger", summary: "node offline" },
      { id: "w1", dismiss_id: "w1", machine_id: "hub", kind: "cache_low", severity: "warn", summary: "warn ignored" },
    ]);
  });
  await page.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, basePending + 3);

  // Live SSE update replacing alerts with warn/warning/info/dismissed only -> back to basePending (0 error+ alerts)
  await page.evaluate(() => {
    window.demoResourceAlerts([
      { id: "w1", dismiss_id: "w1", machine_id: "hub", kind: "cache_low", severity: "warn", summary: "warn only" },
      { id: "w2", dismiss_id: "w2", machine_id: "hub", kind: "small_model_tunnel", severity: "warning", summary: "warning only" },
      { id: "i1", dismiss_id: "i1", machine_id: "hub", kind: "notice", severity: "info", summary: "info only" },
      { id: "d1", dismiss_id: "d1", machine_id: "hub", kind: "node_offline", severity: "danger", summary: "dismissed", dismissed: true },
    ]);
  });
  await page.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, basePending);

  // Adding a critical-severity alert increments by +1; dismissing it drops back by -1
  await page.evaluate(() => {
    window.demoResourceAlerts([
      { id: "crit1", dismiss_id: "crit1", machine_id: "hub", kind: "custom", severity: "critical", summary: "critical alert" },
      { id: "w1", dismiss_id: "w1", machine_id: "hub", kind: "cache_low", severity: "warn", summary: "warn ignored" },
    ]);
  });
  await page.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, basePending + 1);

  // Reload persists pending_alerts mode
  await page.reload({ waitUntil: "networkidle" });
  await seg.waitFor({ state: "visible" });
  assert.equal(await seg.locator('button[data-v="pending_alerts"]').getAttribute("aria-checked"), "true");

  // Foreground focus event force-syncs badge
  const callsBeforeFocus = await page.evaluate(() => window.__badgeCalls.length);
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await page.waitForFunction((n) => window.__badgeCalls.length > n, callsBeforeFocus);

  // Switch to "关闭" -> calls clearAppBadge()
  await seg.locator('button[data-v="off"]').click();
  const afterOff = await page.evaluate(() => ({
    stored: JSON.parse(localStorage.getItem("duomu.dockBadge")),
    last: window.__badgeCalls.at(-1),
  }));
  assert.equal(afterOff.stored, "off");
  assert.deepEqual(afterOff.last, { op: "clear", count: 0 });

  // Keyboard ArrowRight switches from off -> pending
  await seg.locator('button[data-v="off"]').focus();
  await page.keyboard.press("ArrowRight");
  assert.equal(await seg.locator('button[data-v="pending"]').getAttribute("aria-checked"), "true");
  const afterArrow = await page.evaluate(() => window.__badgeCalls.at(-1));
  assert.deepEqual(afterArrow, { op: "set", count: basePending });
});

test("failover fatal escalation vs info exclusion and zero-count clearAppBadge", async (t) => {
  const page = await open(t, { initialMode: "pending_alerts" }, "?failover=active&resource-alert=all#/duomu");
  await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });

  // Wait until initial badge count > 0 is set (failover=active is info -> excluded; 2 error+ resource alerts counted)
  await page.waitForFunction(() => window.__badgeCalls.at(-1)?.op === "set" && window.__badgeCalls.at(-1).count > 0);
  const beforeFailover = await page.evaluate(() => window.__badgeCalls.at(-1).count);

  // Escalate failover active (info) -> exhausted (fatal): must add +1
  await page.evaluate(() => window.demoFailoverPhase("exhausted"));
  await page.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, beforeFailover + 1);

  // Back to active (info): must drop back by -1
  await page.evaluate(() => window.demoFailoverPhase("active"));
  await page.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, beforeFailover);

  // Clear all resource alerts, failover, pending chat items, and blocked pane asks via real demo APIs
  await page.evaluate(async () => {
    window.demoFailoverPhase("");
    window.demoResourceAlerts([]);
    const [supRes, stateRes] = await Promise.all([
      fetch("/api/super").then((r) => r.json()),
      fetch("/api/state").then((r) => r.json()),
    ]);
    const pendingIds = (supRes.pending || []).map((p) => p.id).filter(Boolean);
    const muteAsks = (stateRes.agents || [])
      .filter((a) => a.status === "blocked" && !a.quiet_ask && !a.ask_muted)
      .map((a) => ({ pane: a.pane_id, sig: a.ask_sig || "" }));
    await fetch("/api/super/clear-pending", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ pending_ids: pendingIds, mute_asks: muteAsks }),
    });
  });

  // Live SSE update brings pending + error+ alerts to 0 -> clearAppBadge() fires automatically
  await page.waitForFunction(() => window.__badgeCalls.at(-1)?.op === "clear");
  const last = await page.evaluate(() => window.__badgeCalls.at(-1));
  assert.deepEqual(last, { op: "clear", count: 0 });
});

test("graceful silent degradation when Badging API is unsupported", async (t) => {
  const page = await open(t, { supported: false, lang: "zh" }, "#/settings/general");
  const row = page.locator('#prefs-body .pref:has(.seg[data-pref="dockBadge"])');
  await row.waitFor({ state: "visible" });
  const descZh = (await row.locator(".set-row-desc").innerText()).trim();
  assert.equal(descZh, "当前浏览器不支持应用图标角标");

  // Switching all 3 modes throws zero errors and persists choice
  await row.locator('button[data-v="pending_alerts"]').click();
  await row.locator('button[data-v="off"]').click();
  await row.locator('button[data-v="pending"]').click();
  assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem("duomu.dockBadge"))), "pending");

  // Switch to English -> unsupported notice updates live with zero CJK
  await page.locator('#prefs-body .seg[data-pref="lang"] button[data-v="en"]').click();
  const rowTextEn = (await row.innerText()).trim();
  assert.equal(/[\u4e00-\u9fff]/.test(rowTextEn), false, `EN row must contain zero CJK: ${rowTextEn}`);
  assert.ok(rowTextEn.includes("This browser does not support app icon badges"));
});

test("cross-tab snooze and restore keep Dock badge consistent across tabs on storage and focus", async (t) => {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    locale: "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(() => {
    window.__badgeCalls = [];
    Object.defineProperty(navigator, "setAppBadge", {
      configurable: true,
      value(n) {
        window.__badgeCalls.push({ op: "set", count: n });
        return Promise.resolve();
      },
    });
    Object.defineProperty(navigator, "clearAppBadge", {
      configurable: true,
      value() {
        window.__badgeCalls.push({ op: "clear", count: 0 });
        return Promise.resolve();
      },
    });
  });

  const attachErrorListeners = (p, label) => {
    p.setDefaultTimeout(5000);
    p.on("pageerror", (err) => errors.push(`${label}: ${err.message}`));
    p.on("console", (msg) => {
      if (msg.type() === "error") errors.push(`${label} console.error: ${msg.text()}`);
    });
  };

  const pageA = await context.newPage();
  attachErrorListeners(pageA, "tabA");
  await pageA.goto(demo + "?failover=active&resource-alert=all#/duomu", { waitUntil: "networkidle" });
  await pageA.evaluate(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    localStorage.setItem("duomu.dockBadge", JSON.stringify("pending_alerts"));
    localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  });
  await pageA.reload({ waitUntil: "networkidle" });
  await pageA.locator('#resource-alert-bar .ta-row[data-sev="fatal"]').first().waitFor({ state: "visible" });
  await pageA.waitForFunction(() => window.__badgeCalls.at(-1)?.op === "set" && window.__badgeCalls.at(-1).count > 0);
  const initialCount = await pageA.evaluate(() => window.__badgeCalls.at(-1).count);

  // Open same-origin tab B with the same pending_alerts mode
  const pageB = await context.newPage();
  attachErrorListeners(pageB, "tabB");
  await pageB.goto(demo + "?failover=active&resource-alert=all#/duomu", { waitUntil: "networkidle" });
  await pageB.locator('#resource-alert-bar .ta-row[data-sev="fatal"]').first().waitFor({ state: "visible" });
  await pageB.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, initialCount);

  // Tab A snoozes the fatal alert for 1h using the real alert bar controls
  const fatalRowA = pageA.locator('#resource-alert-bar .ta-row[data-sev="fatal"]').first();
  await fatalRowA.locator("[data-ta-snooze-open]").click();
  await pageA.locator('#resource-alert-bar .ta-inline-snooze [data-ta-pick="1h"]').click();
  await pageA.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, initialCount - 1);

  // Tab B immediately reconciles via storage event and hides the snoozed fatal alert
  await pageB.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, initialCount - 1);
  assert.equal(await pageB.locator('#resource-alert-bar .ta-row[data-sev="fatal"]').count(), 0);

  // Focusing tab B or returning visibility MUST write initialCount - 1, NEVER reverting to initialCount
  const lenBeforeFocus = await pageB.evaluate(() => window.__badgeCalls.length);
  await pageB.evaluate(() => {
    window.dispatchEvent(new Event("focus"));
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await pageB.waitForFunction((n) => window.__badgeCalls.length > n, lenBeforeFocus);
  const bAfterFocus = await pageB.evaluate((start) => window.__badgeCalls.slice(start), lenBeforeFocus);
  assert.ok(bAfterFocus.length >= 1);
  assert.ok(
    bAfterFocus.every((c) => c.op === "set" && c.count === initialCount - 1),
    `tab B focus must keep ${initialCount - 1}, got ${JSON.stringify(bAfterFocus)}`
  );

  // Even if storage event were missed/same-tab mutated, focus alone reconciles fresh snooze state
  await pageB.evaluate(async () => {
    const M = window.duomuTopAlerts;
    const raw = M.readSnoozed();
    const sup = await fetch("/api/super").then((r) => r.json());
    const built = M.buildItems({ resourceAlerts: sup.resource_alerts || [] });
    const errItem = built.find((item) => item.sev === "error");
    if (!errItem) throw new Error("expected error resource alert in /api/super");
    const next = M.snoozeItem(raw, errItem, "1h", Date.now());
    // Direct localStorage write on the same tab does NOT emit a storage event on tab B
    M.writeSnoozed(next);
  });
  const lenBeforeDirectFocus = await pageB.evaluate(() => window.__badgeCalls.length);
  await pageB.evaluate(() => window.dispatchEvent(new Event("focus")));
  await pageB.waitForFunction((n) => window.__badgeCalls.length > n, lenBeforeDirectFocus);
  const expectedAfterSecondSnooze = initialCount - 2 > 0
    ? { op: "set", count: initialCount - 2 }
    : { op: "clear", count: 0 };
  assert.deepEqual(await pageB.evaluate(() => window.__badgeCalls.at(-1)), expectedAfterSecondSnooze);

  // Tab A restores all snoozed alerts via the real recall menu -> both tabs return to initialCount
  await pageA.locator("#top-alert-recall-btn").click();
  await pageA.locator('.ta-pop [data-ta-act="restore-all"]').click();
  await pageA.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, initialCount);
  await pageB.waitForFunction((want) => window.__badgeCalls.at(-1)?.count === want, initialCount);

  // Focus tab B again -> stays at initialCount
  const lenAfterRestore = await pageB.evaluate(() => window.__badgeCalls.length);
  await pageB.evaluate(() => window.dispatchEvent(new Event("focus")));
  await pageB.waitForFunction((n) => window.__badgeCalls.length > n, lenAfterRestore);
  assert.deepEqual(await pageB.evaluate(() => window.__badgeCalls.at(-1)), { op: "set", count: initialCount });
  assert.deepEqual(errors, [], "page/console errors across tabs");
});

test("cross-tab staggered alert frames: lagging tab storage/focus never wipes new snooze, hides on arrival, and restores cleanly", async (t) => {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    locale: "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(() => {
    window.__badgeCalls = [];
    Object.defineProperty(navigator, "setAppBadge", {
      configurable: true,
      value(n) {
        window.__badgeCalls.push({ op: "set", count: n });
        return Promise.resolve();
      },
    });
    Object.defineProperty(navigator, "clearAppBadge", {
      configurable: true,
      value() {
        window.__badgeCalls.push({ op: "clear", count: 0 });
        return Promise.resolve();
      },
    });
  });

  const attachErrorListeners = (p, label) => {
    p.setDefaultTimeout(5000);
    p.on("pageerror", (err) => errors.push(`${label}: ${err.message}`));
    p.on("console", (msg) => {
      if (msg.type() === "error") errors.push(`${label} console.error: ${msg.text()}`);
    });
  };

  // Both tabs start with failover=active (zero pending, zero resource alerts, zero 404s)
  const pageA = await context.newPage();
  attachErrorListeners(pageA, "tabA");
  await pageA.goto(demo + "?failover=active#/duomu", { waitUntil: "networkidle" });
  await pageA.evaluate(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    localStorage.setItem("duomu.dockBadge", JSON.stringify("pending_alerts"));
    localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  });
  await pageA.reload({ waitUntil: "networkidle" });
  await pageA.waitForFunction(() => window.__badgeCalls.at(-1)?.op === "clear");

  const pageB = await context.newPage();
  attachErrorListeners(pageB, "tabB");
  // Tab B runs slowly until it has worked through a frame older than tab A's snooze.
  const cpuB = await context.newCDPSession(pageB);
  await cpuB.send("Emulation.setCPUThrottlingRate", { rate: 4 });
  await pageB.goto(demo + "?failover=active#/duomu", { waitUntil: "networkidle" });
  await pageB.waitForFunction(() => window.__badgeCalls.at(-1)?.op === "clear");

  // Only Tab A receives a new authoritative frame with fatal (new1) + error (second); Tab B lags with []
  const staggeredAlerts = [
    { id: "new1", dismiss_id: "new1", machine_id: "hub", kind: "resource_critical", severity: "danger", summary: "mem critical" },
    { id: "second", dismiss_id: "second", machine_id: "hub", kind: "small_model_fail", severity: "danger", summary: "small model fail" },
  ];
  await pageA.evaluate((list) => window.demoResourceAlerts(list), staggeredAlerts);
  await pageA.locator('#resource-alert-bar .ta-row[data-alert-id="new1"]').waitFor({ state: "visible" });
  await pageA.waitForFunction(() => window.__badgeCalls.at(-1)?.count === 2);

  // Tab A snoozes fatal "new1" for 1h -> Tab B receives storage event while still holding stale []
  await pageA.locator('#resource-alert-bar .ta-row[data-alert-id="new1"] [data-ta-snooze-open]').click();
  await pageA.locator('#resource-alert-bar .ta-inline-snooze [data-ta-pick="1h"]').click();
  await pageA.waitForFunction(() => window.__badgeCalls.at(-1)?.count === 1);

  // Lagging Tab B now handles an authoritative frame from before "new1" existed; its warning row proves it did
  await pageB.waitForFunction(() => document.querySelector("#conn")?.classList.contains("on"));
  await pageB.evaluate(() => window.demoResourceAlerts([
    { id: "older", dismiss_id: "older", machine_id: "hub", kind: "cache_low", severity: "warn", summary: "older warning" },
  ]));
  await pageB.locator('#resource-alert-bar .ta-row[data-alert-id="older"]').waitFor({ state: "visible" });
  await cpuB.send("Emulation.setCPUThrottlingRate", { rate: 1 });

  // Also trigger foreground focus & visibilitychange on lagging Tab B. Storage changes reach Tab A in the
  // order Tab B made them, so once this last one arrives, any boomerang wipe has arrived too
  await pageA.evaluate(() => {
    window.addEventListener("storage", (e) => { if (e.key === "test.tabBDone") window.__tabBDone = true; });
  });
  await pageB.evaluate(() => {
    window.dispatchEvent(new Event("focus"));
    document.dispatchEvent(new Event("visibilitychange"));
    localStorage.setItem("test.tabBDone", "1");
  });
  await pageA.waitForFunction(() => window.__tabBDone);

  // Tab A must NOT bounce back to 2, fatal row stays hidden, and localStorage keeps "new1"
  assert.deepEqual(await pageA.evaluate(() => window.__badgeCalls.at(-1)), { op: "set", count: 1 });
  assert.equal(await pageA.locator('#resource-alert-bar .ta-row[data-alert-id="new1"]').count(), 0);
  const snoozedKeys = await pageA.evaluate(() => Object.keys(window.duomuTopAlerts.readSnoozed()));
  assert.deepEqual(snoozedKeys, ["new1"]);

  // Now lagging Tab B receives the same alert frame -> "new1" stays snoozed (hidden), badge is 1
  await pageB.evaluate((list) => window.demoResourceAlerts(list), staggeredAlerts);
  await pageB.locator('#resource-alert-bar .ta-row[data-alert-id="second"]').waitFor({ state: "visible" });
  await pageB.waitForFunction(() => window.__badgeCalls.at(-1)?.count === 1);
  assert.equal(await pageB.locator('#resource-alert-bar .ta-row[data-alert-id="new1"]').count(), 0);

  // Focusing Tab B keeps badge at 1
  const lenBeforeFocusB = await pageB.evaluate(() => window.__badgeCalls.length);
  await pageB.evaluate(() => window.dispatchEvent(new Event("focus")));
  await pageB.waitForFunction((n) => window.__badgeCalls.length > n, lenBeforeFocusB);
  assert.deepEqual(await pageB.evaluate(() => window.__badgeCalls.at(-1)), { op: "set", count: 1 });

  // Tab A restores "new1" via the real recall menu -> both tabs show fatal again and badge returns to 2
  await pageA.locator("#top-alert-recall-btn").click();
  await pageA.locator('.ta-pop [data-ta-act="restore"][data-item-id="new1"]').click();
  await pageA.waitForFunction(() => window.__badgeCalls.at(-1)?.count === 2);
  await pageB.waitForFunction(() => window.__badgeCalls.at(-1)?.count === 2);
  assert.equal(await pageA.locator('#resource-alert-bar .ta-row[data-alert-id="new1"]').count(), 1);
  assert.equal(await pageB.locator('#resource-alert-bar .ta-row[data-alert-id="new1"]').count(), 1);
  assert.deepEqual(await pageA.evaluate(() => Object.keys(window.duomuTopAlerts.readSnoozed())), []);
  assert.deepEqual(errors, [], "page/console errors across staggered tabs");
});

test("an alert snoozed before a reload shows again when it recurs after recovering", async (t) => {
  const page = await open(t, { keepStorage: true }, "?failover=active#/duomu");
  await page.evaluate(() => localStorage.setItem("duomu.dockBadge", JSON.stringify("pending_alerts")));
  // The same id and start time both times: that is how an extension fault recurs within its cooldown
  const raise = () => page.evaluate(() => window.demoResourceAlerts([
    { id: "again", dismiss_id: "again", machine_id: "hub", kind: "small_model_fail", severity: "danger", summary: "model fail", since: "2026-12-23T07:00:00.000Z" },
  ]));
  const connected = () => page.waitForFunction(() => document.querySelector("#conn")?.classList.contains("on"));
  const row = page.locator('#resource-alert-bar .ta-row[data-alert-id="again"]');
  await page.reload({ waitUntil: "networkidle" });
  await connected();
  await raise();
  await page.waitForFunction(() => window.__badgeCalls.at(-1)?.count === 1);
  await row.locator("[data-ta-snooze-open]").click();
  await page.locator('#resource-alert-bar .ta-inline-snooze [data-ta-pick="1h"]').click();
  await page.waitForFunction(() => window.__badgeCalls.at(-1)?.op === "clear");

  // The demo starts without alerts, so the reloaded page sees the recovery first
  await page.reload({ waitUntil: "networkidle" });
  await connected();
  await raise();
  await row.waitFor({ state: "visible" });
  assert.deepEqual(await page.evaluate(() => window.__badgeCalls.at(-1)), { op: "set", count: 1 });
});

test("zh/en live switch, light/dark themes, all 4 skins (incl. Linear 32px), and 3-viewport layout sizing", async (t) => {
  for (const vp of [
    { name: "desktop-1440-default-light-zh", width: 1440, height: 900, mobile: false, theme: "light", lang: "zh", skin: null, expectedBtnFs: "13px" },
    { name: "desktop-1440-default-dark-en", width: 1440, height: 900, mobile: false, theme: "dark", lang: "en", skin: null, expectedBtnFs: "13px" },
    { name: "desktop-1440-linear-light-zh", width: 1440, height: 900, mobile: false, theme: "light", lang: "zh", skin: "linear", expectedBtnFs: "12px" },
    { name: "desktop-1440-linear-dark-en", width: 1440, height: 900, mobile: false, theme: "dark", lang: "en", skin: "linear", expectedBtnFs: "12px" },
    { name: "half-960-linear-light-zh", width: 960, height: 900, mobile: false, theme: "light", lang: "zh", skin: "linear", expectedBtnFs: "12px" },
    { name: "desktop-1440-codex-light-zh", width: 1440, height: 900, mobile: false, theme: "light", lang: "zh", skin: "codex", expectedBtnFs: "13px" },
    { name: "desktop-1440-kami-dark-en", width: 1440, height: 900, mobile: false, theme: "dark", lang: "en", skin: "kami", expectedBtnFs: "12px" },
    { name: "half-960-default-light-zh", width: 960, height: 900, mobile: false, theme: "light", lang: "zh", skin: null, expectedBtnFs: "13px" },
    { name: "mobile-390-default-light-zh", width: 390, height: 844, mobile: true, theme: "light", lang: "zh", skin: null, expectedBtnFs: "13px" },
    { name: "mobile-390-default-dark-en", width: 390, height: 844, mobile: true, theme: "dark", lang: "en", skin: null, expectedBtnFs: "13px" },
    { name: "mobile-390-linear-dark-en", width: 390, height: 844, mobile: true, theme: "dark", lang: "en", skin: "linear", expectedBtnFs: "12px" },
  ]) {
    const page = await open(t, vp, "#/settings/general");
    const row = page.locator('#prefs-body .pref:has(.seg[data-pref="dockBadge"])');
    await row.waitFor({ state: "visible" });
    await row.scrollIntoViewIfNeeded();

    const metrics = await row.evaluate((el, hitFnSrc) => {
      const measureHit = new Function("el", `return (${hitFnSrc})(el);`);
      const seg = el.querySelector('.seg[data-pref="dockBadge"]');
      const btns = [...seg.querySelectorAll("button")];
      const title = el.querySelector(".set-row-title");
      const desc = el.querySelector(".set-row-desc");
      const langSeg = document.querySelector('#prefs-body .seg[data-pref="lang"]');
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        segHeight: Math.round(seg.getBoundingClientRect().height),
        segOverflow: seg.scrollWidth > seg.clientWidth + 1,
        btnHeights: btns.map((b) => Math.round(b.getBoundingClientRect().height)),
        btnHitHeights: btns.map((b) => Math.round(measureHit(b).hitH)),
        btnClipped: btns.some((b) => b.scrollWidth > b.clientWidth + 1),
        langSegHeight: langSeg ? Math.round(langSeg.getBoundingClientRect().height) : null,
        titleText: title.textContent.trim(),
        descText: desc.textContent.trim(),
        btnTexts: btns.map((b) => b.textContent.trim()),
        titleFs: getComputedStyle(title).fontSize,
        descFs: getComputedStyle(desc).fontSize,
        btnFs: getComputedStyle(btns[0]).fontSize,
        rowText: el.innerText,
      };
    }, measureTouchHit.toString());

    assert.equal(metrics.overflowX, false, `${vp.name}: zero horizontal page overflow`);
    assert.equal(metrics.segOverflow, false, `${vp.name}: segmented control has zero horizontal overflow`);
    assert.equal(metrics.btnClipped, false, `${vp.name}: no button text clipping`);
    assert.equal(metrics.btnFs, vp.expectedBtnFs, `${vp.name}: segmented button font-size inherits skin --btn-fs`);
    if (!vp.mobile) {
      assert.equal(metrics.segHeight, 32, `${vp.name}: desktop segmented control height is 32px`);
      assert.ok(metrics.btnHeights.every((h) => h === 28), `${vp.name}: desktop segmented buttons are 28px (${metrics.btnHeights})`);
      if (vp.skin === "linear") {
        assert.equal(metrics.langSegHeight, 30, `${vp.name}: untouched Linear lang seg stays 30px`);
      }
    } else {
      assert.ok(metrics.btnHeights.every((h) => h >= 26 && h <= 30), `${vp.name}: mobile buttons keep ~28px visible box (${metrics.btnHeights})`);
      assert.ok(metrics.btnHitHeights.every((h) => h >= 44), `${vp.name}: mobile touch hit height >= 44px (${metrics.btnHitHeights})`);
    }
    if (vp.lang === "en") {
      assert.equal(/[\u4e00-\u9fff]/.test(metrics.rowText), false, `${vp.name}: zero CJK in EN row`);
      assert.deepEqual(metrics.btnTexts, ["Off", "Pending", "Pending + Alerts"]);
    } else {
      assert.deepEqual(metrics.btnTexts, ["关闭", "待确认", "待确认 + 报警"]);
    }
  }
});
