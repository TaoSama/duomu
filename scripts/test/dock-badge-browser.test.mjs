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
  await context.addInitScript(({ th, lg, sup, mode, keep }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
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
  }, { th: theme, lg: lang, sup: supported, mode: initialMode, keep: keepStorage });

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
  const page = await open(t, { initialMode: "pending_alerts" }, "?failover=active&resource-alert=all#/collie");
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
  const descZh = (await row.locator(".pl small").innerText()).trim();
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

test("zh/en live switch, light/dark themes, and 3-viewport layout sizing (desktop 32px, mobile 44px, zero overflow)", async (t) => {
  for (const vp of [
    { name: "desktop-1440-light-zh", width: 1440, height: 900, mobile: false, theme: "light", lang: "zh" },
    { name: "desktop-1440-dark-en", width: 1440, height: 900, mobile: false, theme: "dark", lang: "en" },
    { name: "half-960-light-zh", width: 960, height: 900, mobile: false, theme: "light", lang: "zh" },
    { name: "mobile-390-light-zh", width: 390, height: 844, mobile: true, theme: "light", lang: "zh" },
    { name: "mobile-390-dark-en", width: 390, height: 844, mobile: true, theme: "dark", lang: "en" },
  ]) {
    const page = await open(t, vp, "#/settings/general");
    const row = page.locator('#prefs-body .pref:has(.seg[data-pref="dockBadge"])');
    await row.waitFor({ state: "visible" });
    await row.scrollIntoViewIfNeeded();

    const metrics = await row.evaluate((el) => {
      const seg = el.querySelector('.seg[data-pref="dockBadge"]');
      const btns = [...seg.querySelectorAll("button")];
      const title = el.querySelector(".pl b");
      const desc = el.querySelector(".pl small");
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        segHeight: Math.round(seg.getBoundingClientRect().height),
        segOverflow: seg.scrollWidth > seg.clientWidth + 1,
        btnHeights: btns.map((b) => Math.round(b.getBoundingClientRect().height)),
        btnClipped: btns.some((b) => b.scrollWidth > b.clientWidth + 1),
        titleText: title.textContent.trim(),
        descText: desc.textContent.trim(),
        btnTexts: btns.map((b) => b.textContent.trim()),
        titleFs: getComputedStyle(title).fontSize,
        descFs: getComputedStyle(desc).fontSize,
        btnFs: getComputedStyle(btns[0]).fontSize,
        rowText: el.innerText,
      };
    });

    assert.equal(metrics.overflowX, false, `${vp.name}: zero horizontal page overflow`);
    assert.equal(metrics.segOverflow, false, `${vp.name}: segmented control has zero horizontal overflow`);
    assert.equal(metrics.btnClipped, false, `${vp.name}: no button text clipping`);
    assert.equal(metrics.btnFs, "13px", `${vp.name}: segmented button uses --fs-meta (13px)`);
    if (!vp.mobile) {
      assert.equal(metrics.segHeight, 32, `${vp.name}: desktop segmented control height is 32px`);
    } else {
      assert.ok(metrics.btnHeights.every((h) => h >= 44), `${vp.name}: mobile touch buttons >= 44px (${metrics.btnHeights})`);
    }
    if (vp.lang === "en") {
      assert.equal(/[\u4e00-\u9fff]/.test(metrics.rowText), false, `${vp.name}: zero CJK in EN row`);
      assert.deepEqual(metrics.btnTexts, ["Off", "Pending", "Pending + Alerts"]);
    } else {
      assert.deepEqual(metrics.btnTexts, ["关闭", "待确认", "待确认 + 报警"]);
    }
  }
});
