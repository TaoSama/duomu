import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { assertTappable } from "./touch-hit-assert.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshots = process.env.DUOMU_SETTINGS_SCREENSHOTS;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";
const screen = (width, mobile = false) => ({ width, height: mobile ? 844 : 900, mobile });
const cases = [screen(1440), screen(1080), screen(960), screen(390, true)];

async function open(t, { width, height, mobile }, path = "#/duomu", init) {
  const { chromium } = require(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  const context = await browser.newContext({
    viewport: { width, height }, deviceScaleFactor: 2, hasTouch: mobile, isMobile: mobile,
    locale: "zh-CN", serviceWorkers: "block", reducedMotion: "reduce",
  });
  const errors = [];
  const external = [];
  await context.route("**/*", (request) => {
    external.push(request.request().url());
    return request.abort();
  });
  await installDemoRoute(context);
  if (init) await context.addInitScript(init);
  const page = await context.newPage();
  page.setDefaultTimeout(3500);
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(demo + path);
  t.after(() => {
    assert.deepEqual(errors, [], "page errors");
    assert.deepEqual(external, [], "external requests");
  });
  return page;
}

async function active(page, name) {
  await page.locator(`#settings-tabs [data-settings-tab="${name}"][aria-current="page"]`).waitFor();
  assert.equal(new URL(page.url()).hash, "#/settings/" + name);
}

async function shot(page, name) {
  if (!screenshots) return;
  mkdirSync(screenshots, { recursive: true });
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({ path: join(screenshots, name + ".png") });
}

test("settings entrances, canonical URLs, history, and all general controls", { skip: !playwright }, async (t) => {
  const page = await open(t, cases[0]);
  await page.locator("#nav-prefs").click();
  await active(page, "general");
  await page.locator("#nav-prefs.active").waitFor();
  assert.equal(await page.locator("#nav-prefs.active").evaluate((el) => getComputedStyle(el).backgroundColor !== "rgba(0, 0, 0, 0)"), true);
  assert.deepEqual(await page.locator("#prefs-body .card").evaluateAll((cards) =>
    cards.map((card) => [...card.querySelectorAll(".pref [data-pref]")].map((item) => item.dataset.pref))),
  [["lang", "theme", "skin", "text"], ["mode2", "sendKey", "fold", "leaderAutoPin"], ["showReadOnly"], ["notify", "dockBadge"]]);
  assert.equal(await page.locator("#prefs-body .pref").count(), 12);
  await page.locator('#prefs-body [data-pref="sendKey"] [data-v="mod"]').click();
  await page.locator("#foot-more").click();
  await page.locator("#foot-menu a[href='#/settings/shortcuts']").click();
  await active(page, "shortcuts");
  await page.locator('#settings-tabs [data-settings-tab="general"]').click();
  await active(page, "general");
  assert.equal(await page.locator('#prefs-body [data-pref="sendKey"] .on').getAttribute("data-v"), "mod");
  await page.locator('#prefs-body [data-pref="lang"] [data-v="en"]').click();
  await page.getByRole("navigation", { name: "Settings" }).getByText("Shortcuts").waitFor();
  await page.locator("#nav-auto").click();
  await page.locator("#auto-tabs [data-tab='settings']").click();
  await active(page, "duomu");
  await page.goBack();
  await page.locator("#v-auto:not([hidden])").waitFor();
  await page.goto(demo + "#/prefs");
  await active(page, "general");
  await page.goto(demo + "#/auto/settings");
  await active(page, "duomu");
});

test("question mark opens one modal and respects editing, modifiers, and confirmation", { skip: !playwright }, async (t) => {
  const page = await open(t, cases[0], "#/auto/settings");
  await active(page, "duomu");
  const dialog = page.locator("#shortcuts-dialog");
  const args = page.locator('[name="router_args"]');
  await page.locator(".set-adv summary").click();
  await args.press("?");
  assert.equal(await args.inputValue(), "?");
  assert.equal(await dialog.isVisible(), false);
  await args.fill("");
  await page.locator("#settings-tabs [aria-current]").focus();
  for (const key of ["Control+?", "Meta+?", "Alt+?"]) {
    await page.keyboard.press(key);
    assert.equal(await dialog.isVisible(), false, key);
  }
  await page.locator(".set-actions button").first().click();
  const confirmation = page.locator("#ask[open]");
  await confirmation.waitFor();
  await page.keyboard.press("?");
  assert.equal(await dialog.isVisible(), false);
  assert.equal(await confirmation.count(), 1);
  await page.keyboard.press("Escape");
  await confirmation.waitFor({ state: "hidden" });
  await page.keyboard.press("Shift+Slash");
  await dialog.waitFor();
  assert.equal(await dialog.locator(".shortcut-row").count(), 28);
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "hidden" });
  await active(page, "duomu");
  await page.keyboard.press("?");
  await dialog.waitFor();
  await page.mouse.click(4, 4);
  await dialog.waitFor({ state: "hidden" });
});

test("Duomu omits section shortcuts and keeps settings and launch edits working", { skip: !playwright }, async (t) => {
  const page = await open(t, cases[0], "#/auto/settings");
  await active(page, "duomu");
  const form = page.locator("#settings-form");
  await form.waitFor();
  assert.deepEqual(await form.locator(".set-sec :is(h4, .fb-head label span)").allTextContents(), [
    "Duomu 自己", "额度耗尽备用", "派活默认", "派活备用通道", "记忆与会话", "通知", "其他", "实验性功能", "启动 alias",
  ]);
  for (const field of [
    "router_kind", "router_args", "router_machine", "router_model", "router_effort", "router_alias",
    "failover_enabled", "failover_primary_mode", "failover_primary_retry", "failover_base_cooldown",
    "failover_auto_restore", "worker_kind", "worker_cwd", "worker_machine", "worker_alias", "worker_model",
    "worker_effort", "reply_chars", "quiet_chat", "notify_stash", "mobile_quickview", "stall_minutes",
    "rotate_pct", "dream_at", "auto_memory_recall", "notify_webhook", "notify_lark", "notify_level", "paused", "bypass",
    "auto_approve_command", "worker_title", "auto_archive", "auto_archive_hours", "auto_pick_seconds",
  ]) assert.equal(await form.locator(`[name="${field}"]`).count(), 1, field);
  assert.equal(await form.locator('[name="auto_memory_recall"]').isChecked(), false);
  assert.equal(await form.locator('[name="auto_pick_seconds"] option').count(), 12);
  assert.equal(await form.locator("#leader-mode-switch, #leader-max-children, #alias-list, [data-act='alias-refresh']").count(), 4);
  await form.locator("#alias-list .alias-row").first().waitFor();
  await form.locator("[data-act='alias-refresh']").click();
  await page.waitForFunction(() => !document.querySelector("[data-act='alias-refresh']").disabled);
  assert.ok(await form.locator("#alias-list .alias-row").count());
  const args = form.locator('[name="router_args"]');
  const actions = form.locator(".set-actions button");
  assert.deepEqual(await actions.allTextContents(), ["重启 Duomu", "保存"]);
  await form.locator(".set-adv summary").click();
  await args.fill("--example");
  await args.press("Home");
  await args.press("ArrowRight");
  await args.press("X");
  assert.deepEqual(await actions.allTextContents(), ["仅保存", "保存并重启"]);
  assert.deepEqual(await args.evaluate((el) => [document.activeElement === el, el.selectionStart]), [true, 2]);
  await args.fill("");
  assert.deepEqual(await actions.allTextContents(), ["重启 Duomu", "保存"]);
  await args.fill("--example");
  await form.locator("#leader-mode-switch").click();
  await form.locator("#leader-max-children").fill("12");
  await actions.first().click();
  await page.waitForFunction(() => document.querySelector(".set-actions button").textContent === "重启 Duomu");
  await page.locator('#settings-tabs [data-settings-tab="general"]').click();
  await page.goto(demo + "#/auto/settings");
  await args.waitFor();
  assert.equal(await args.inputValue(), "--example");
  assert.equal(await form.locator("#leader-mode-switch").getAttribute("aria-checked"), "true");
  assert.equal(await form.locator("#leader-max-children").inputValue(), "12");
  assert.equal(await page.locator("#duomu-settings-body nav").count(), 0, "Duomu has no section shortcut bar");
});

test("saving primary settings and Leader settings keeps the Leader revision after a language change", { skip: !playwright }, async (t) => {
  const page = await open(t, cases[0], "#/settings/duomu");
  const form = page.locator("#settings-form");
  await form.waitFor();
  await page.evaluate(() => {
    const fetch = window.fetch.bind(window);
    window.settingsRequests = [];
    window.fetch = async (input, init) => {
      const response = await fetch(input, init);
      const path = new URL(typeof input === "string" ? input : input.url, location.href).pathname;
      if (["/api/super/settings", "/api/super/leader-mode"].includes(path)) {
        window.settingsRequests.push({ path, method: init?.method || "GET", status: response.status });
      }
      return response;
    };
  });
  const save = form.locator(".set-actions .primary");
  await form.locator('[name="quiet_chat"]').check();
  await save.click();
  await page.waitForFunction(() => {
    const requests = window.settingsRequests.filter(({ path }) => path === "/api/super/settings");
    const post = requests.findIndex(({ method, status }) => method === "POST" && status === 200);
    return post >= 0 && requests.slice(post + 1).some(({ method, status }) => method === "GET" && status === 200);
  });

  const leader = form.locator("#leader-mode-switch");
  const limit = form.locator("#leader-max-children");
  await leader.click();
  await limit.fill("10");
  await save.click();
  await form.locator('#leader-mode-switch[data-version="1"][data-saved="true"]').waitFor();

  await page.locator('#settings-tabs [data-settings-tab="general"]').click();
  await page.locator('#prefs-body [data-pref="lang"] [data-v="en"]').click();
  await page.locator('#settings-tabs [data-settings-tab="duomu"]').click();
  await active(page, "duomu");
  const revision = await leader.getAttribute("data-version");
  const saved = await leader.getAttribute("data-saved");
  const defaultLimit = await limit.evaluate((input) => input.defaultValue);
  await limit.fill("11");
  await save.click();
  await page.waitForFunction(() => window.settingsRequests.filter(({ path }) => path === "/api/super/leader-mode").length === 2);
  const statuses = await page.evaluate(() => window.settingsRequests
    .filter(({ path }) => path === "/api/super/leader-mode").map(({ status }) => status));
  assert.deepEqual({ revision, saved, defaultLimit, statuses }, {
    revision: "1", saved: "true", defaultLimit: "10", statuses: [200, 200],
  });
  await form.locator('#leader-mode-switch[data-version="2"]').waitFor();
  assert.equal(await limit.inputValue(), "11");
});

test("push retry renders failure, connecting, and subscribed states in General", { skip: !playwright }, async (t) => {
  const page = await open(t, cases[0], "#/prefs", () => {
    let requests = 0;
    Object.defineProperty(window, "isSecureContext", { value: true });
    Object.defineProperty(window, "PushManager", { value: class PushManager {} });
    Object.defineProperty(Notification, "permission", { configurable: false, get: () => "granted" });
    const subscription = {
      endpoint: "https://example.invalid/push",
      options: {},
      toJSON() { return { endpoint: this.endpoint }; },
    };
    Object.defineProperty(navigator, "serviceWorker", { value: {
      addEventListener() {},
      ready: Promise.resolve({ pushManager: {
        async getSubscription() {
          if (++requests === 1) throw new Error("fixture push failed");
          await new Promise((resolve) => { window.finishSettingsPush = resolve; });
          return subscription;
        },
      } }),
    } });
  });
  await active(page, "general");
  const retry = page.locator("#prefs-body [data-act='push-retry']");
  await retry.waitFor();
  await page.getByText(/fixture push failed/).waitFor();
  await retry.click();
  await page.getByText("正在连接…", { exact: true }).waitFor();
  await page.evaluate(() => window.finishSettingsPush());
  await page.locator("#prefs-body [data-act='push-test']").waitFor();
});

test("cooldown follows the active backup ID as rows change", { skip: !playwright }, async (t) => {
  const page = await open(t, cases[0], "?failover=active#/auto/settings");
  const bar = page.locator("[data-fallback-cooldown]");
  const row = page.locator(".fb-row").first();
  await bar.getByText(/备用 #1/).waitFor();
  const id = await row.getAttribute("data-slot-id");
  await row.locator('[data-slot-action="down"]').click();
  await bar.getByText(/备用 #2/).waitFor();
  const moved = page.locator(`[data-slot-id="${id}"]`);
  assert.equal(await moved.locator(".fb-idx span").textContent(), "#2");
  await moved.locator(".fb-idx").click();
  await bar.getByText("当前备用通道已从配置中停用或移除", { exact: false }).waitFor();
});

for (const viewport of cases) {
  test(`settings and shortcuts fit at ${viewport.width}px`, { skip: !playwright }, async (t) => {
    const page = await open(t, viewport, "?failover=active#/settings/general");
    await active(page, "general");
    const tag = viewport.mobile ? "mobile-390" : `desktop-${viewport.width}`;
    const capture = (name) => (viewport.width === 1440 || viewport.mobile) && shot(page, `${tag}-${name}`);
    const fit = async (selector) => {
      const excess = await page.locator(selector).evaluate((el) => el.scrollWidth - el.clientWidth);
      assert.equal(excess, 0, selector);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0);
    };
    await fit("#prefs-body");
    const sized = async (control, label) => {
      if (viewport.mobile) await assertTappable(control, label);
      else assert.equal((await control.boundingBox()).height, 32, label);
    };
    await sized(page.locator("#settings-tabs [aria-current]"), "current tab");
    await capture("general");
    await page.locator('#settings-tabs [data-settings-tab="duomu"]').click();
    await active(page, "duomu");
    const ops = page.locator(".fb-ops button");
    await ops.first().waitFor({ state: "attached" });
    for (const op of await ops.all()) {
      await op.scrollIntoViewIfNeeded();
      const box = await op.boundingBox();
      assert.equal(box.width, box.height, JSON.stringify(box));
      if (await op.isEnabled()) await sized(op, "order button"); // nothing takes taps for a disabled one
    }
    await fit("#duomu-settings-body");
    const bar = await page.locator(".set-actions").boundingBox();
    // On phones the scrollport ends at the bottom navigation.
    const nav = viewport.mobile ? await page.locator("#mob-tabbar").boundingBox() : null;
    if (nav) assert.ok(nav.height > 0 && Math.abs(nav.y + nav.height - viewport.height) <= 1, "bottom navigation sits on the screen edge");
    assert.ok(Math.abs(bar.y + bar.height - (nav ? nav.y : viewport.height)) <= 1, "save actions stay at the scrollport bottom");
    await sized(page.locator(".set-actions .primary"), "save");
    await capture("duomu");
    if (viewport.mobile) {
      await page.locator("#router-failover-settings").evaluate((el) => el.scrollIntoView({ block: "start" }));
      await capture("cooldown");
    }
    await page.locator('#settings-tabs [data-settings-tab="shortcuts"]').click();
    await active(page, "shortcuts");
    const list = page.locator("#shortcuts-body");
    assert.equal(await list.locator(".shortcut-row").count(), 28);
    assert.equal(await list.locator(".shortcut-grid").evaluate((el) =>
      getComputedStyle(el).gridTemplateColumns.split(" ").length), viewport.width === 1440 ? 2 : 1);
    await list.getByRole("button", { name: /Mac/ }).click();
    assert.equal(await list.locator("kbd").first().textContent(), "⌘");
    await list.getByRole("button", { name: /Win/ }).click();
    assert.equal(await list.locator("kbd").first().textContent(), "Ctrl");
    await fit("#shortcuts-body");
    await capture("shortcuts");
    await page.keyboard.press("?");
    const dialog = page.locator("#shortcuts-dialog[open]");
    await dialog.waitFor();
    const bounds = await dialog.boundingBox();
    assert.ok(bounds.x >= 0 && bounds.x + bounds.width <= viewport.width + 1);
    assert.ok(bounds.y >= 0 && bounds.y + bounds.height <= viewport.height + 1);
    assert.equal(await dialog.locator(".shortcut-row").count(), 28);
    await fit("#shortcuts-dialog .sheet-body");
    await capture("quick-reference");
    const last = dialog.locator(".shortcut-row").last();
    await last.scrollIntoViewIfNeeded();
    const [item, scroller] = await Promise.all([last.boundingBox(), dialog.locator(".sheet-body").boundingBox()]);
    assert.ok(item.y >= scroller.y && item.y + item.height <= scroller.y + scroller.height + 1);
    await page.keyboard.press("Escape");
    await dialog.waitFor({ state: "hidden" });
  });
}
