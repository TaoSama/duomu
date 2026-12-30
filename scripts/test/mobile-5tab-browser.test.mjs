// Headless Chromium E2E regressions for Web Mobile 5-Tab core layout & flows:
// - 5-Tab fixed order (Today · Tasks · Chat · Inbox · More) on 344/360/390/412px
// - 0 bottom bar & 0 regressions on foldable unfolded (720/768px) and desktop (1440px)
// - All 5 tabs real flows (Today single bottom bar, Tasks 5 sub-tabs, Chat session drawer
//   with search/+ launcher/quickview, Inbox mark-all-read + working Undo, More single Timers entry)
// - Mobile quickview 4-form compatibility + 768->1440 history cleanup (0 stale Back entry)
// - Soft keyboard editing-aware kb-open, SafeArea insets, >=44px hit targets, >=16px inputs, zh/en live switching
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const openDemo = (t, opts, hash) => openMobile5TabDemo(browser, t, opts, hash);

test("5-Tab bottom bar: exact order, 44px hit targets, SafeArea, >=16px inputs, and zero overflow across 344/360/390/412px", async (t) => {
  for (const vp of [
    { name: "344-cover-zh-light", width: 344, height: 748, lang: "zh", theme: "light", safeBottom: 20 },
    { name: "360-android-zh-dark", width: 360, height: 780, lang: "zh", theme: "dark", safeBottom: 0 },
    { platform: "ios", name: "390-ios-zh-light", width: 390, height: 844, lang: "zh", theme: "light", safeBottom: 34 },
    { platform: "ios", name: "390-ios-en-dark", width: 390, height: 844, lang: "en", theme: "dark", safeBottom: 34 },
    { platform: "ios", name: "344-ios-en-dark", width: 344, height: 748, lang: "en", theme: "dark", safeBottom: 0 },
    { name: "412-android-en-light", width: 412, height: 915, lang: "en", theme: "light", safeBottom: 16 },
  ]) {
    const { page } = await openDemo(t, vp, "#/collie");
    await page.locator("#mob-tabbar").waitFor({ state: "visible" });
    const ios = vp.platform === "ios";
    const metrics = await page.evaluate((platform) => {
      document.documentElement.dataset.mobilePlatform = platform;
      const bar = document.getElementById("mob-tabbar");
      const tabs = [...bar.querySelectorAll(".mob-tab")];
      const input = document.getElementById("super-input");
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        order: tabs.map((el) => el.dataset.mobTab),
        labels: tabs.map((el) => el.getAttribute("aria-label")),
        active: tabs.find((el) => el.getAttribute("aria-current") === "page")?.dataset.mobTab || "",
        boxes: tabs.map((el) => {
          const r = el.getBoundingClientRect();
          return { w: r.width, h: r.height };
        }),
        bottomPadding: parseFloat(getComputedStyle(bar).paddingBottom),
        barBottom: Math.round(bar.getBoundingClientRect().bottom),
        barHeight: Math.round(bar.getBoundingClientRect().height),
        inputFontSize: input ? parseFloat(getComputedStyle(input).fontSize) : 0,
      };
    }, vp.platform || "android");
    assert.equal(metrics.overflowX, false, `${vp.name}: zero horizontal overflow`);
    assert.deepEqual(metrics.order, ["today", "tasks", "chat", "inbox", "more"], `${vp.name}: exact 5-Tab order`);
    assert.deepEqual(
      metrics.labels,
      vp.lang === "en" ? ["Today", "Tasks", "Chat", "Inbox", "More"] : ["今日", "任务", "对话", "收件箱", "更多"],
      `${vp.name}: exact tab labels`,
    );
    assert.equal(metrics.active, "chat", `${vp.name}: Chat tab active on #/collie`);
    for (const box of metrics.boxes) {
      assert.ok(box.w >= 44 && box.h >= 44, `${vp.name}: tab hit target >= 44x44 (got ${box.w}x${box.h})`);
    }
    const inset = ios ? 0 : vp.safeBottom;
    assert.equal(metrics.barBottom, vp.height - (ios ? Math.max(6, vp.safeBottom) : 0), vp.name);
    assert.equal(metrics.bottomPadding, 1 + inset, vp.name);
    assert.equal(metrics.barHeight - inset, 48, vp.name);
    assert.ok(metrics.inputFontSize >= 16, `${vp.name}: composer textarea >= 16px (got ${metrics.inputFontSize})`);
    if (vp.lang === "en") {
      assert.equal(/[\u4e00-\u9fff]/.test(metrics.labels.join(" ")), false, `${vp.name}: 0 Han in EN tab labels`);
    }
  }
});

test("Phone tabs show only icons, with accessible names and room for counts and dots", async (t) => {
  const { page } = await openDemo(t, { width: 360, lang: "en" });
  for (const width of [344, 360, 390, 430]) for (const platform of ["android", "ios"]) {
    await page.setViewportSize({ width, height: 844 });
    const tabs = await page.evaluate((platform) => {
      document.documentElement.dataset.mobilePlatform = platform;
      const bar = document.getElementById("mob-tabbar").getBoundingClientRect();
      return [...document.querySelectorAll(".mob-tab")].map((link) => {
        const hit = link.getBoundingClientRect();
        const badge = link.querySelector(".mob-tab-badge");
        const dot = link.dataset.mobTab === "more";
        badge.hidden = false;
        badge.classList.toggle("is-dot", dot);
        badge.textContent = dot ? "" : "99+";
        const icon = link.querySelector("svg").getBoundingClientRect();
        const mark = badge.getBoundingClientRect();
        badge.hidden = true;
        return {
          text: link.innerText.trim(), name: link.getAttribute("aria-label"),
          current: link.getAttribute("aria-current"), height: hit.height,
          size: [icon.width, icon.height],
          clear: mark.left > icon.right && mark.top >= bar.top + 6 && mark.bottom <= hit.bottom &&
            mark.right <= hit.right - 1.5,
          menu: link.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true })),
        };
      });
    }, platform);
    assert.deepEqual(tabs.map(tab => tab.text), ["", "", "", "", ""]);
    assert.deepEqual(tabs.map(tab => tab.name), ["Today", "Tasks", "Chat", "Inbox", "More"]);
    assert.deepEqual(tabs.map(tab => tab.current), [null, null, "page", null, null]);
    for (const tab of tabs) {
      assert.deepEqual(tab.size, [19, 19]);
      assert.ok(tab.height >= 44 && tab.clear && !tab.menu, `${width} ${platform}: ${JSON.stringify(tab)}`);
    }
  }
});

test("Foldable unfolded (720px / 768px) and desktop (1440px): 0 bottom bar and untouched layout", async (t) => {
  for (const vp of [
    { name: "720-foldable-portrait", width: 720, height: 800, mobile: true, expectSide: false },
    { name: "768-foldable-landscape", width: 768, height: 670, mobile: true, expectSide: false },
    { name: "1440-desktop", width: 1440, height: 900, mobile: false, expectSide: true },
  ]) {
    const { page } = await openDemo(t, vp, "#/collie");
    await page.locator("#v-duomu").waitFor({ state: "visible" });
    const state = await page.evaluate(() => {
      const bar = document.getElementById("mob-tabbar");
      const side = document.getElementById("session-sidebar");
      const taskBtn = document.getElementById("task-btn");
      return {
        hasClass: document.body.classList.contains("mob-5tab"),
        barVisible: !!bar && getComputedStyle(bar).display !== "none",
        sideWidth: side ? Math.round(side.getBoundingClientRect().width) : 0,
        taskBtnW: taskBtn ? Math.round(taskBtn.getBoundingClientRect().width) : 0,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.equal(state.hasClass, false, `${vp.name}: mob-5tab inactive`);
    assert.equal(state.barVisible, false, `${vp.name}: 0 bottom bar`);
    assert.equal(state.overflowX, false, `${vp.name}: 0 overflow`);
    if (vp.expectSide) {
      assert.ok(state.sideWidth >= 200, `${vp.name}: sidebar intact (w=${state.sideWidth})`);
    } else {
      assert.equal(state.sideWidth, 0, `${vp.name}: foldable sidebar hidden by default (w=${state.sideWidth})`);
      await page.locator("#v-duomu .sidebar-toggle").tap();
      await page.locator("#session-sidebar").waitFor({ state: "visible" });
      const openW = await page.locator("#session-sidebar").evaluate((el) => Math.round(el.getBoundingClientRect().width));
      assert.ok(openW >= 200, `${vp.name}: sidebar opens to >=200px (w=${openW})`);
    }
    if (!vp.mobile) {
      assert.ok(state.taskBtnW >= 30 && state.taskBtnW <= 36, `${vp.name}: desktop icon button stays 32-34px (got ${state.taskBtnW})`);
    }
    await page.evaluate(() => { location.hash = "#/more"; });
    await page.waitForFunction(() => location.hash === "#/collie");
  }
});

test("All 5 Tabs real flows: Today single bar, Tasks 5 sub-tabs, Chat drawer + launcher, Inbox Read-All Undo, More single Timers entry", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh", quickview: true }, "#/collie");

  // 1. Tab 1: Today (#/wb) — single bottom bar (#wb-tabs hidden!)
  await page.locator('#mob-tabbar [data-mob-tab="today"]').click();
  await page.locator("#v-wb").waitFor({ state: "visible" });
  assert.equal(await page.locator("#wb-tabs").isVisible(), false, "old #wb-tabs hidden under 5-Tab so there is never a double bottom bar");
  assert.equal(await page.locator('#mob-tabbar [data-mob-tab="today"]').getAttribute("aria-current"), "page");

  // 2. Tab 2: Tasks (#/tasks) — hosts real #task-panel with all 5 sub-tabs
  await page.locator('#mob-tabbar [data-mob-tab="tasks"]').click();
  await page.locator("#v-tasks").waitFor({ state: "visible" });
  await page.locator("#v-tasks #task-panel [data-task-tab]").first().waitFor({ state: "visible" });
  const taskTabs = await page.locator("#v-tasks #task-panel [data-task-tab]").evaluateAll((els) => els.map((e) => e.dataset.taskTab));
  assert.deepEqual(taskTabs, ["goals", "topics", "active", "done", "bookmarks"], "all 5 real task sub-tabs present");
  await page.locator("#v-tasks #tp-tab-active").click();
  await page.locator("#v-tasks #tp-tab-bookmarks").click();
  assert.equal(await page.locator("#v-tasks #tp-tab-bookmarks").getAttribute("aria-selected"), "true");

  // 3. Tab 3: Chat (#/collie) — session drawer with search, + launcher (focus return), quickview
  await page.locator('#mob-tabbar [data-mob-tab="chat"]').click();
  await page.locator("#v-duomu").waitFor({ state: "visible" });
  await page.locator("#v-duomu > .d-head > .back").click();
  await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
  assert.equal(await page.locator("#quickview-btn").isVisible(), true, "quickview entry visible inside drawer when setting ON");
  await page.locator("#new-btn").click();
  await page.locator("#launch[open]").waitFor();
  await page.keyboard.press("Escape");
  await page.locator("#launch").waitFor({ state: "hidden" });
  assert.equal(await page.evaluate(() => document.activeElement?.id), "new-btn", "Esc from launcher returns focus to #new-btn");
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.body.classList.contains("mob-drawer-open"));

  // 4. Tab 4: Inbox (#/auto/inbox) — #auto-tabs hidden, Mark All Read + Undo restores exact unread state
  await page.locator('#mob-tabbar [data-mob-tab="inbox"]').click();
  await page.locator("#v-auto").waitFor({ state: "visible" });
  assert.equal(await page.locator("#auto-tabs").isVisible(), false, "#auto-tabs hidden under 5-Tab");
  await page.locator("[data-inbox-read-all]").waitFor({ state: "visible" });
  const unreadBefore = await page.locator("#inbox-rows .inbox-unread").count();
  assert.ok(unreadBefore > 0, "demo inbox has unread conversations");
  await page.locator("[data-inbox-read-all]").click();
  const confirmOk = page.locator("#ask[open] button[value='ok']");
  if (await confirmOk.isVisible().catch(() => false)) await confirmOk.click();
  await page.waitForFunction(() => document.querySelectorAll("#inbox-rows .inbox-unread").length === 0);
  const undoBtn = page.locator("#toasts .toast-act");
  await undoBtn.waitFor({ state: "visible" });
  const toastAboveBar = await page.evaluate(() => {
    const toast = document.querySelector("#toasts .toast")?.getBoundingClientRect();
    const bar = document.getElementById("mob-tabbar")?.getBoundingClientRect();
    return toast && bar && toast.bottom <= bar.top + 1;
  });
  assert.equal(toastAboveBar, true, "Undo toast floats cleanly above 5-Tab bottom bar");
  await undoBtn.click();
  await page.waitForFunction((n) => document.querySelectorAll("#inbox-rows .inbox-unread").length === n, unreadBefore);
  assert.equal(await page.evaluate(() => window.__testReadAllCalls), 0, "Undo prevented /api/inbox/read-all call");

  // 5. Tab 5: More (#/more) — single [data-entry="timers"] entry & working sub-view back navigation
  await page.locator('#mob-tabbar [data-mob-tab="more"]').click();
  await page.locator("#v-more").waitFor({ state: "visible" });
  assert.equal(await page.locator('#v-more [data-entry="timers"]').count(), 1, "single Timers entry on More root");
  assert.equal(await page.locator('[data-entry="timers"]').count(), 1, "zero duplicate Timers entries elsewhere");
  assert.equal(await page.locator("#v-more .mob-row.danger").count(), 1, "danger red Sign Out preserved");
  await page.locator('#v-more [data-entry="timers"]').click();
  await page.locator("#v-auto").waitFor({ state: "visible" });
  assert.equal(await page.locator("#v-auto > .d-head > .back").isVisible(), true, "sub-view shows back button");
  await page.locator("#v-auto > .d-head > .back").click();
  await page.locator("#v-more").waitFor({ state: "visible" });
});

test("Mobile quickview 4-form compatibility + 768->1440 resize closes quickview without empty history step", async (t) => {
  {
    const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, quickview: false }, "#/collie");
    await page.locator("#v-duomu > .d-head > .back").click();
    await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
    assert.equal(await page.locator("#quickview-btn").isHidden(), true, "quickview hidden when setting OFF");
  }
  {
    const { page } = await openDemo(t, { width: 768, height: 670, mobile: true, quickview: true }, "#/collie");
    await page.locator("#v-duomu .sidebar-toggle").tap();
    await page.locator("#quickview-btn").waitFor({ state: "visible" });
    await page.locator("#quickview-btn").click();
    await page.locator("#quickview-dialog[open]").waitFor();
    assert.equal(await page.evaluate(() => !!history.state?.quickView && history.state?.duomuIdx === 1), true);
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.locator("#quickview-dialog").waitFor({ state: "hidden" });
    await page.waitForFunction(() => !history.state?.quickView && history.state?.duomuIdx === 0);
    assert.equal(await page.locator("#quickview-btn").isHidden(), true, "quickview entry hidden at 1440px");
    await page.evaluate(() => history.forward());
    await page.waitForTimeout(300);
    assert.equal(await page.locator("#quickview-dialog").evaluate((d) => d.open), false, "Forward cannot reopen invalid quickview");
  }
});

test("Soft keyboard detection distinguishes editing shrink from non-editing short viewport and restores layout", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/collie");
  await page.locator("#mob-tabbar").waitFor({ state: "visible" });

  await page.setViewportSize({ width: 390, height: 420 });
  await page.waitForTimeout(120);
  assert.equal(await page.evaluate(() => document.documentElement.classList.contains("kb-open")), false, "non-editing short viewport is not kb-open");
  assert.equal(await page.locator("#mob-tabbar").isVisible(), true, "non-editing short viewport keeps 5-Tab bar visible");

  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForTimeout(100);
  await page.locator("#super-input").focus();
  await page.setViewportSize({ width: 390, height: 420 });
  await page.waitForFunction(() => document.documentElement.classList.contains("kb-open"));
  assert.equal(await page.locator("#mob-tabbar").isVisible(), false, "editing + shrink hides 5-Tab bar");

  await page.evaluate(() => document.activeElement?.blur());
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => !document.documentElement.classList.contains("kb-open"));
  await page.locator("#mob-tabbar").waitFor({ state: "visible" });
  const inputInView = await page.evaluate(() => {
    const r = document.getElementById("super-input").getBoundingClientRect();
    const bar = document.getElementById("mob-tabbar").getBoundingClientRect();
    return r.top >= 0 && r.bottom <= bar.top + 1;
  });
  assert.equal(inputInView, true, "composer input stays cleanly positioned above 5-Tab bar after keyboard dismiss");
});

test("Live zh -> en language switch leaves zero Han characters across More and 5-Tab bar", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/more");
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector('#mob-tabbar [data-mob-tab="more"]')?.getAttribute("aria-label") === "More");
  const text = await page.evaluate(() => {
    const more = document.getElementById("v-more")?.innerText || "";
    const bar = document.getElementById("mob-tabbar")?.innerText || "";
    return more + "\n" + bar;
  });
  assert.equal(/[\u4e00-\u9fff]/.test(text), false, `zero Han characters in EN More + 5-Tab bar:\n${text}`);
});

test("Chat uses the Duomu mark in all skins, themes and selection states", async (t) => {
  const { page } = await openDemo(t, { safeBottom: 34 }, "#/collie");
  for (const active of ["chat", "more"]) {
    await page.locator('[data-mob-tab="' + active + '"]').click();
    await page.locator('[data-mob-tab="' + active + '"][aria-current="page"]').waitFor();
    const rows = await page.evaluate(() => {
      const root = document.documentElement;
      const chat = document.querySelector('[data-mob-tab="chat"]');
      const logo = chat.querySelector("svg");
      const paths = (svg) => Array.from(svg.querySelectorAll("path"), p => p.getAttribute("d"));
      const expected = paths(document.querySelector("#boot-logo svg"));
      const result = [];
      for (const skin of ["", "codex", "linear", "kami"]) {
        if (skin) root.dataset.skin = skin;
        else delete root.dataset.skin;
        for (const theme of ["light", "dark"]) {
          root.dataset.theme = theme;
          // Compare settled colors, after the tab and MD3 icon transitions.
          chat.getAnimations({ subtree: true }).forEach(animation => animation.finish());
          const box = logo.getBoundingClientRect();
          const slot = logo.parentElement.getBoundingClientRect();
          result.push({
            skin, theme, viewBox: logo.getAttribute("viewBox"),
            exact: expected.length === 5 && JSON.stringify(paths(logo)) === JSON.stringify(expected),
            size: [box.width, box.height], stroke: getComputedStyle(logo).stroke,
            centered: Math.abs(box.x + box.width / 2 - slot.x - slot.width / 2) < 0.1 &&
              Math.abs(box.y + box.height / 2 - slot.y - slot.height / 2) < 0.1,
            coral: getComputedStyle(logo.querySelector(".boot-logo-coral")).fill,
            ink: getComputedStyle(logo.querySelector("path")).fill,
            tabColor: getComputedStyle(chat).color,
          });
        }
      }
      return result;
    });
    for (const row of rows) {
      const id = [active, row.skin, row.theme].join("/");
      assert.equal(row.viewBox, "0 0 64 64", id);
      assert.ok(row.exact && row.centered, id);
      assert.deepEqual(row.size, [19, 19], id);
      assert.equal(row.stroke, "none", id);
      assert.equal(row.coral, "rgb(227, 93, 66)", id);
      assert.equal(row.ink, row.tabColor, id);
    }
  }
  await page.setViewportSize({ width: 720, height: 844 });
  await page.locator("#mob-tabbar").waitFor({ state: "hidden" });
  assert.equal(await page.locator(".mob-logo:visible").count(), 0);
});

test("drawer keeps project actions under sticky filters and moves the same search trigger on unfold", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, quickview: true });
  await page.locator("#v-duomu .back").tap();
  const search = page.locator("#side-search-fulltext");
  const head = page.locator(".side-head-actions button:visible");
  assert.deepEqual(await head.evaluateAll(nodes => nodes.slice(-3).map(b => b.id)),
    ["new-btn", "side-search-fulltext", "mob-drawer-close"]);
  assert.equal(await page.locator("[data-proj-add]:visible").count(), 0);
  const filtersFit = await page.evaluate(() => {
    const counts = document.querySelectorAll("#side-only .k");
    counts[0].textContent = "16";
    counts[1].textContent = "38";
    return [".side-scroll", ".side-head", ".side-tools", ".side-filter-row"].every(selector => {
      const el = document.querySelector(selector);
      return el.clientWidth > 0 && el.scrollWidth <= el.clientWidth;
    });
  });
  assert.ok(filtersFit, "two-digit counts scroll inside the strips without widening the drawer");
  await page.evaluate(() => {
    const scroller = document.querySelector(".side-scroll");
    const more = document.querySelector("[data-proj-more]");
    const batch = document.querySelector("#side-batch-read");
    scroller.scrollTop += more.getBoundingClientRect().top - batch.getBoundingClientRect().top;
  });
  assert.ok(await page.evaluate(() => {
    const tools = document.querySelector(".side-tools");
    const rect = tools.getBoundingClientRect();
    const buttons = [...document.querySelectorAll("[data-proj-more]")];
    return buttons.some(button => {
      const b = button.getBoundingClientRect();
      const x = b.x + b.width / 2, y = b.y + b.height / 2;
      return y > rect.top && y < rect.bottom && tools.contains(document.elementFromPoint(x, y));
    });
  }), "a project scrolled behind the toolbar cannot intercept a tap");
  for (const lang of ["zh", "en"]) {
    await page.evaluate(lang => window.DuomuI18n.setLang(lang), lang);
    const label = await search.getAttribute("aria-label");
    assert.equal(label, lang === "zh" ? "搜全文" : "Full text");
    assert.equal(await page.locator("#side-search-fulltext-tip strong").textContent(), label);
    await search.tap();
    await page.locator("#super-search[open]").waitFor();
    await page.keyboard.press("Escape");
  }
  let openedOnUnfold = false;
  for (const [width, height] of [[600, 800], [680, 800], [712, 790], [800, 680]]) {
    await page.setViewportSize({ width, height });
    if (!openedOnUnfold) {
      await page.locator("#v-duomu .sidebar-toggle").tap();
      openedOnUnfold = true;
    }
    await page.locator(".side-head-actions #side-search-fulltext").waitFor();
    assert.deepEqual(await head.evaluateAll(nodes => nodes.slice(-2).map(b => b.id)),
      ["new-btn", "side-search-fulltext"]);
    assert.equal(await page.locator("[data-proj-add]:visible").count(), 0);
    assert.ok(await page.locator("[data-proj-more]").first().isVisible());
    assert.equal(await page.locator("#mob-tabbar").isVisible(), false);
    assert.ok(await page.evaluate(() => document.querySelector(".side").offsetWidth >= 220
      && document.querySelector(".main").offsetWidth >= 370 && document.documentElement.scrollWidth === innerWidth));
  }
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.locator(".side-search-row #side-search-fulltext").waitFor();
  await page.setViewportSize({ width: 599, height: 844 });
  await page.locator("#v-duomu .back").tap();
  await page.locator(".side-head-actions #side-search-fulltext").waitFor();
});

for (const mobile of [false, true]) {
  test(`fold boundaries keep search, status and assistant interactive with ${mobile ? "touch" : "mouse"}`, async t => {
    const widths = [599, 600, 680, 712, 760, 761];
    const { page } = await openDemo(t, { width: 680, height: 800, mobile });
    if (mobile) await page.locator("#v-duomu .sidebar-toggle").tap();
    const resize = async width => {
      await page.setViewportSize({ width, height: 800 });
      await page.waitForFunction(phone => document.body.classList.contains("mob-5tab") === phone, width < 600);
    };
    const status = page.locator("#duomu-hdr-slots [data-hs-toggle]").first();
    const panel = page.locator("#duomu-hdr-slots .hs-panel:visible");
    for (const width of widths) {
      await resize(width);
      const phone = width < 600;
      if (phone) await page.locator("#v-duomu .back").click();
      await page.fill("#side-search-input", "a");
      const [clear, field, icon] = await page.evaluate(() => {
        const probeHitH = (el) => {
          const r = el.getBoundingClientRect();
          const cx = Math.round(r.left + r.width / 2);
          const owns = (y) => {
            if (y < 0 || y >= window.innerHeight) return false;
            const h = document.elementFromPoint(cx, y);
            return !!h && (h === el || el.contains(h));
          };
          let top = Math.round(r.top + r.height / 2);
          let bot = top;
          while (top > 0 && owns(top - 1)) top--;
          while (bot < window.innerHeight && owns(bot + 1)) bot++;
          return bot - top + 1;
        };
        return ["#side-search-clear", ".side-search-field", "#v-duomu .d-head .icon-btn:not([hidden])"]
          .map(selector => {
            const el = [...document.querySelectorAll(selector)].find(n => n.offsetHeight);
            if (!el) return null;
            const af = getComputedStyle(el, "::after");
            const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
            const realHitH = probeHitH(el);
            return { h: el.offsetHeight, hitH: Math.max(el.offsetHeight, ah), realHitH };
          });
      });
      assert.ok(clear.h <= field.h, `${width}: clear control fits the input`);
      const foldableTouch = mobile && width >= 600 && width <= 760;
      if (foldableTouch) assert.ok(field.h >= 43.9 && field.h <= 45, `${width}: foldable touch search field visible height ${field.h}`);
      else assert.ok(field.h >= 32 && field.h <= 34, `${width}: search field visible height ${field.h}`);
      if (mobile) assert.ok(field.realHitH >= 44, `${width}: search field real touch hit height ${field.realHitH} >= 44`);
      if (foldableTouch) assert.ok(icon.h >= 43.9 && icon.h <= 45, `${width}: foldable touch header icon visible height ${icon.h}`);
      else assert.ok(icon.h >= 32 && icon.h <= 34, `${width}: icon visible height ${icon.h}`);
      if (mobile) assert.ok(icon.hitH >= 43.9, `${width}: icon touch hit height ${icon.hitH}`);
      await page.click("#side-search-clear");
      if (width === 680) {
        const more = page.locator("#side-groups [data-proj-more]").first();
        await more.click();
        const menu = page.locator("#proj-more-pop");
        await menu.waitFor();
        assert.equal(await menu.evaluate(el => el.classList.contains("sheet")), false);
        await resize(599);
        await menu.waitFor({ state: "hidden" });
        await resize(width);
      }
      if (phone) await page.click("#mob-drawer-close");
      if (mobile || phone) await status.click();
      else await status.hover();
      await panel.waitFor();
      assert.equal(await panel.evaluate(el => getComputedStyle(el).position), phone ? "fixed" : "absolute");
      assert.equal(await page.evaluate(() => !!history.state?.hs), phone);
      const rect = await panel.boundingBox();
      assert.ok(rect.x >= 0 && rect.x + rect.width <= width && (phone || rect.width < width));
      await page.mouse.move(0, 0);
      if (width <= 600) await resize(phone ? 600 : 599);
      else await page.keyboard.press("Escape");
      await panel.waitFor({ state: "hidden" });
      await page.waitForFunction(() => !history.state?.hs);
      await resize(width);
      await page.keyboard.press("Control+Shift+F");
      await page.fill("#super-search-input", "边界用例");
      await page.locator("#super-search-list [role=option]").first().click();
      await page.locator("#tr-body [data-tr-target]").first().waitFor();
      assert.equal(await page.locator(".search-results").isVisible(), !phone);
      if (phone) {
        await resize(600);
        await page.locator(".search-results").waitFor();
        await page.locator("#search-preview").waitFor();
        await resize(599);
        await page.locator("#search-preview").waitFor({ state: "hidden" });
      }
      await page.keyboard.press("Escape");
      await page.locator("#super-search").waitFor({ state: "hidden" });
    }
    await page.goto("http://collie-test.local/?clean#/wb/books");
    await page.click("[data-wb-assist]");
    await page.fill("#wb-assistant-question", "draft");
    for (const width of [...widths, 680, 599, 600]) {
      await resize(width);
      await page.waitForFunction(modal => document.querySelector("#wb-assistant[open]")?.matches(":modal") === modal, width <= 760);
      assert.equal(await page.locator(".wb-sidebar").isVisible(), width >= 600);
      assert.equal(await page.inputValue("#wb-assistant-question"), "draft");
      const box = await page.locator("#wb-assistant").boundingBox();
      assert.ok(width < 600 ? box.width === width : box.x > 0 && box.x + box.width <= width);
    }
    await page.mouse.click(10, 10);
    await page.locator("#wb-assistant").waitFor({ state: "hidden" });
  });
}
