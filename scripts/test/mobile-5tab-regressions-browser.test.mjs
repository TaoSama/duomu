// Headless Chromium E2E regressions for Web Mobile 5-Tab R1/R2 review findings:
// - R1 P1-1: browser Back closes open session drawer and releases main.inert
// - R1 P1-2: Inbox Read-All delayed commit sends click-time if_current_by_id & preserves new messages
// - R1 P1-3: Mobile >=44px touch targets on Inbox detail & Timers while Desktop stays 32px
// - R1 P1-4: 4 skins x light/dark WCAG AA >=4.5:1 badge contrast
// - Tasks tab blank when entered from the chat, and the desktop panel beside it
// - R1 P1-5 & R2 P1: Cold-start More counts, local pause, and cross-device timers-version SSE refresh
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const openDemo = (t, opts, hash) => openMobile5TabDemo(browser, t, opts, hash);

test("R1 P1-1: browser Back closes open session drawer and releases main.inert while Quickview/Launcher close preserves drawer", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, quickview: true }, "#/more");
  await page.locator("#v-more").waitFor({ state: "visible" });

  await page.locator('#mob-tabbar [data-mob-tab="chat"]').click();
  await page.locator("#v-duomu").waitFor({ state: "visible" });
  await page.locator("#v-duomu > .d-head > .back").click();
  await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => document.querySelector("main.main").inert), true);

  await page.locator("#quickview-btn").click();
  await page.locator("#quickview-dialog[open]").waitFor();
  await page.goBack();
  await page.locator("#quickview-dialog").waitFor({ state: "hidden" });
  assert.equal(await page.evaluate(() => document.body.classList.contains("mob-drawer-open")), true, "closing Quickview keeps drawer open");
  assert.equal(await page.evaluate(() => document.activeElement?.id), "quickview-btn", "closing Quickview returns focus to #quickview-btn");

  await page.goBack();
  await page.waitForFunction(() => location.hash === "#/more");
  await page.waitForFunction(() => !document.body.classList.contains("mob-drawer-open"));
  const state = await page.evaluate(() => ({
    inert: document.querySelector("main.main").inert,
    scrimHidden: document.getElementById("mob-drawer-scrim").hidden,
    moreVisible: !document.getElementById("v-more").hidden,
  }));
  assert.equal(state.inert, false, "main.inert must be released after browser Back");
  assert.equal(state.scrimHidden, true, "drawer scrim hidden after browser Back");
  assert.equal(state.moreVisible, true, "More view visible and interactive");
  await page.locator('#v-more [data-entry="timers"]').click();
  await page.waitForFunction(() => location.hash === "#/auto/timers");
});

test("R1 P1-2: Inbox Read-All delayed commit sends click-time if_current_by_id and preserves messages arriving during Undo window", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/auto/inbox");
  await page.locator("#inbox-rows .inbox-unread").first().waitFor({ state: "visible" });

  await page.evaluate(() => {
    const orig = window.fetch.bind(window);
    window.fetch = async (input, init = {}) => {
      const url = new URL(String(input?.url || input), location.href);
      if (url.pathname === "/api/inbox/read-all") {
        const body = JSON.parse(init.body || "{}");
        window.__capturedReadAllBody = body;
        window.__serverMutatedId = body.ids?.[0] || "";
        const nextIds = (body.ids || []).slice(1);
        return orig(input, { ...init, body: JSON.stringify({ ...body, ids: nextIds }) });
      }
      return orig(input, init);
    };
  });

  await page.locator("[data-inbox-read-all]").click();
  const confirmOk = page.locator("#ask[open] button[value='ok']");
  if (await confirmOk.isVisible().catch(() => false)) await confirmOk.click();
  await page.waitForFunction(() => document.querySelectorAll("#inbox-rows .inbox-unread").length === 0);
  assert.equal(await page.evaluate(() => window.__testReadAllCalls), 0);

  await page.waitForFunction(() => window.__testReadAllCalls === 1, { timeout: 8000 });
  const payload = await page.evaluate(() => window.__capturedReadAllBody);
  assert.ok(Array.isArray(payload?.ids) && payload.ids.length > 0, "delayed commit sends ids");
  assert.ok(payload?.if_current_by_id && typeof payload.if_current_by_id === "object", "delayed commit includes if_current_by_id");
  for (const id of payload.ids) {
    const pos = payload.if_current_by_id[id];
    assert.ok(pos && typeof pos.last_at === "string" && typeof pos.unread === "number", `click-time cursor present for ${id}`);
  }
  await page.waitForFunction((id) => {
    const row = document.querySelector(`#inbox-rows [data-conv="${CSS.escape(id)}"]`);
    return !!row && !!row.querySelector(".inbox-unread");
  }, await page.evaluate(() => window.__serverMutatedId));
});

test("R1 P1-3: Mobile 390px Inbox detail & Timers interactive controls meet >=44px while Desktop 1440px stays compact", async (t) => {
  {
    const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/auto/inbox");
    await page.locator("#inbox-rows .inbox-row").first().click();
    await page.locator("#v-auto.inbox-detail-open .conv-mode").first().waitFor({ state: "visible" });
    const inboxMetrics = await page.evaluate(() => {
      const modes = [...document.querySelectorAll(".conv-mode")].map((el) => {
        const r = el.getBoundingClientRect();
        return { text: el.textContent.trim(), w: Math.round(r.width), h: Math.round(r.height) };
      });
      const icons = [...document.querySelectorAll(".conv-cbar .icon-btn")].filter((el) => !el.hidden && el.offsetParent !== null).map((el) => {
        const r = el.getBoundingClientRect();
        return { label: el.getAttribute("aria-label") || "", w: Math.round(r.width), h: Math.round(r.height) };
      });
      return { modes, icons, tabbarVisible: getComputedStyle(document.getElementById("mob-tabbar")).display !== "none" };
    });
    assert.equal(inboxMetrics.tabbarVisible, false, "tabbar hidden inside inbox detail");
    assert.ok(inboxMetrics.modes.length >= 2);
    for (const m of inboxMetrics.modes) {
      assert.ok(m.h >= 44, `mobile inbox reply mode '${m.text}' height >= 44px (got ${m.w}x${m.h})`);
    }
    assert.ok(inboxMetrics.icons.length >= 1);
    for (const ic of inboxMetrics.icons) {
      assert.ok(ic.w >= 44 && ic.h >= 44, `mobile inbox toolbar icon '${ic.label}' >= 44x44 (got ${ic.w}x${ic.h})`);
    }
  }
  {
    const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/auto/timers");
    await page.locator("#timer-form .tm-mode button").first().waitFor({ state: "visible" });
    const tmMetrics = await page.evaluate(() => {
      const modes = [...document.querySelectorAll("#timer-form .tm-mode button")].map((el) => {
        const r = el.getBoundingClientRect();
        return { text: el.textContent.trim(), w: Math.round(r.width), h: Math.round(r.height) };
      });
      const submit = document.querySelector("#timer-form button[type='submit']")?.getBoundingClientRect();
      return {
        modes,
        submit: submit ? { w: Math.round(submit.width), h: Math.round(submit.height) } : null,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.equal(tmMetrics.overflowX, false, "Timers page 0 horizontal overflow on 390px");
    assert.equal(tmMetrics.modes.length, 6);
    for (const m of tmMetrics.modes) {
      assert.ok(m.w >= 44 && m.h >= 44, `mobile timer mode '${m.text}' >= 44x44 (got ${m.w}x${m.h})`);
    }
    assert.ok(tmMetrics.submit && tmMetrics.submit.h >= 44 && tmMetrics.submit.w >= 44, `mobile timer submit >= 44x44 (got ${JSON.stringify(tmMetrics.submit)})`);
  }
  {
    const { page } = await openDemo(t, { width: 1440, height: 900, mobile: false }, "#/auto/timers");
    await page.locator("#timer-form button[type='submit']").waitFor({ state: "visible" });
    const submitH = await page.evaluate(() => Math.round(document.querySelector("#timer-form button[type='submit']").getBoundingClientRect().height));
    assert.ok(submitH >= 30 && submitH <= 36, `desktop timer submit stays 32-34px (got ${submitH})`);
  }
});

test("R1 P1-4: 5-Tab badges achieve WCAG AA >= 4.5:1 contrast across all 4 skins in both light and dark themes", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, theme: "dark" }, "#/collie");
  await page.locator("#mob-tabbar").waitFor({ state: "visible" });

  const results = await page.evaluate(() => {
    const parseRGB = (str) => {
      const m = str.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)/);
      return m ? [+m[1], +m[2], +m[3]] : [0, 0, 0];
    };
    const lum = ([r, g, b]) => {
      const ch = [r, g, b].map((v) => {
        const s = v / 255;
        return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * ch[0] + 0.7152 * ch[1] + 0.0722 * ch[2];
    };
    const contrast = (fg, bg) => {
      const l1 = lum(parseRGB(fg)), l2 = lum(parseRGB(bg));
      return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    };
    const attnBadge = document.getElementById("mob-badge-tasks");
    const infoBadge = document.getElementById("mob-badge-chat");
    attnBadge.hidden = false; attnBadge.classList.remove("is-dot", "is-info"); attnBadge.textContent = "3";
    infoBadge.hidden = false; infoBadge.classList.remove("is-dot"); infoBadge.classList.add("is-info"); infoBadge.textContent = "2";
    const out = [];
    for (const skin of ["", "codex", "linear", "kami"]) {
      if (skin) document.documentElement.dataset.skin = skin;
      else delete document.documentElement.dataset.skin;
      for (const theme of ["light", "dark"]) {
        document.documentElement.dataset.theme = theme;
        const aCS = getComputedStyle(attnBadge);
        const iCS = getComputedStyle(infoBadge);
        out.push({
          skin: skin || "default",
          theme,
          attn: Number(contrast(aCS.color, aCS.backgroundColor).toFixed(2)),
          info: Number(contrast(iCS.color, iCS.backgroundColor).toFixed(2)),
        });
      }
    }
    return out;
  });
  for (const row of results) {
    assert.ok(row.attn >= 4.5, `${row.skin}/${row.theme} attn badge contrast >= 4.5:1 (got ${row.attn})`);
    assert.ok(row.info >= 4.5, `${row.skin}/${row.theme} info badge contrast >= 4.5:1 (got ${row.info})`);
  }
});

test("R1 P1-5: Cold start on #/more loads real active Timers (enabled && !paused) and Extensions counts and updates on pause", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/more");
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === "3");
  await page.waitForFunction(() => {
    const extPill = document.querySelector('#v-more [data-entry="hooks"] .mob-row-pill')?.textContent.trim();
    return !!extPill && Number(extPill) >= 1;
  });

  await page.locator('#v-more [data-entry="timers"]').click();
  await page.locator('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').first().click();
  await page.waitForFunction(() => document.querySelectorAll('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').length === 2);
  await page.locator("#v-auto > .d-head > .back").click();
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === "2");
});

test("R2 P1: timers-version SSE refreshes #/more count both in-place and after leaving and returning", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/more");
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === "3");
  await page.waitForFunction(() => window.__testEventsES?.readyState === 1);
  assert.equal(await page.evaluate(() => window.__testTimerGets), 1, "cold start issues single timers GET");

  // Discover two active demo timer IDs via live API without mutating state
  const activeIds = await page.evaluate(async () => {
    const res = await fetch("/api/super/timers");
    const data = await res.json();
    // Subtract our probe GET from the test counter
    window.__testTimerGets--;
    return (data.timers || []).filter((item) => item && item.enabled === true && !item.paused).map((item) => item.id);
  });
  assert.equal(activeIds.length, 3, "demo starts with 3 active timers");

  // 1. Prime baseline timers-version "1", then simulate another device pausing activeIds[0] + SSE "2" WHILE ON #/more
  await page.evaluate((id) => {
    window.__testEventsES.emit("timers-version", "1");
    window.__testRemotePausedTimers.add(id);
    window.__testEventsES.emit("timers-version", "2");
  }, activeIds[0]);
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === "2");
  assert.equal(await page.evaluate(() => window.__testTimerGets), 2, "in-place timers-version on #/more refetches exactly once");

  // 2. Navigate away to #/collie, simulate another device pausing activeIds[1] + SSE "3" while away
  await page.locator('#mob-tabbar [data-mob-tab="chat"]').click();
  await page.locator("#v-duomu").waitFor({ state: "visible" });
  await page.evaluate((id) => {
    window.__testRemotePausedTimers.add(id);
    window.__testEventsES.emit("timers-version", "3");
  }, activeIds[1]);
  await page.waitForTimeout(100);
  assert.equal(await page.evaluate(() => window.__testTimerGets), 2, "no wasted timers GET while off #/more");

  // 3. Return to #/more -> invalidated cache refetches and displays updated pill "1" (never disappears)
  await page.locator('#mob-tabbar [data-mob-tab="more"]').click();
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === "1");
  assert.equal(await page.evaluate(() => window.__testTimerGets), 3, "re-entering #/more after invalidation refetches exactly once");
});

const tasksPage = (page) => page.evaluate(() => {
  const panel = document.getElementById("task-panel");
  return {
    hash: location.hash,
    page: !document.getElementById("v-tasks").hidden,
    hosted: panel.parentElement?.id === "v-tasks-host",
    hidden: panel.hidden,
    height: Math.round(panel.getBoundingClientRect().height),
    tabs: panel.querySelectorAll("[data-task-tab]").length,
  };
});
const assertTasksShown = async (page, from) => {
  await page.waitForFunction(() => location.hash === "#/tasks" && !document.getElementById("v-tasks").hidden);
  // Let the route finish: the page used to be blanked after it was mounted.
  await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
  const state = await tasksPage(page);
  assert.equal(state.hosted, true, `${from}: panel mounted in the Tasks page`);
  assert.equal(state.hidden, false, `${from}: Tasks page must not be blank`);
  assert.ok(state.height > 200 && state.tabs >= 4, `${from}: Tasks page shows its content, got ${JSON.stringify(state)}`);
};
// A rejected session (401) signs the page out in place, without a reload.
const assertSignedOut = async (page) => {
  await page.evaluate(() => {
    const real = window.fetch.bind(window);
    window.fetch = async (input, init) => new URL(String(input?.url || input), location.href).pathname.startsWith("/api/")
      ? new Response('{"error":"unauthorized"}', { status: 401, headers: { "Content-Type": "application/json" } }) : real(input, init);
    location.hash = "#/auto/events";
  });
  await page.locator("#login").waitFor({ state: "visible" });
  const left = await page.evaluate(() => { const p = document.getElementById("task-panel"); return { hidden: p.hidden, html: p.innerHTML }; });
  assert.deepEqual(left, { hidden: true, html: "" }, "signing out closes and empties the task panel");
};
const tapTab = (page, id) => page.locator(`#mob-tabbar [data-mob-tab="${id}"]`).tap();

test("Tasks tab shows its content from every tab, after repeated switches, and on browser Back", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/collie");

  await tapTab(page, "tasks");
  await assertTasksShown(page, "chat -> tasks");
  await tapTab(page, "chat");
  await page.locator("#v-duomu").waitFor({ state: "visible" });
  assert.equal((await tasksPage(page)).hidden, true, "leaving Tasks does not open the chat's task popover");
  await tapTab(page, "tasks");
  await assertTasksShown(page, "tasks -> chat -> tasks");

  await tapTab(page, "inbox");
  await page.locator("#v-auto").waitFor({ state: "visible" });
  await tapTab(page, "tasks");
  await assertTasksShown(page, "inbox -> tasks");

  await tapTab(page, "chat");
  await page.locator("#v-duomu").waitFor({ state: "visible" });
  await page.goBack();
  await assertTasksShown(page, "browser Back from chat");
  await assertSignedOut(page);
});

test("Tasks tab opens as a page after the chat's own task popover was open", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/collie");
  await page.evaluate(() => document.getElementById("task-btn").click());
  await page.waitForFunction(() => !document.getElementById("task-panel").hidden);
  await page.evaluate(() => { location.hash = "#/tasks"; });
  await assertTasksShown(page, "chat popover -> tasks");
});

test("Desktop task panel: open, close, pin, visiting another project's session, and signing out", async (t) => {
  const { page } = await openDemo(t, { width: 1440, height: 900, mobile: false }, "#/collie");
  const panel = page.locator("#task-panel");
  const goto = async (hash, view) => {
    await page.evaluate((h) => { location.hash = h; }, hash);
    await page.locator(view).waitFor({ state: "visible" });
  };

  await page.locator("#task-btn").click();
  await panel.waitFor({ state: "visible" });
  await page.locator("#task-btn").click();
  await panel.waitFor({ state: "hidden" });

  // An unpinned panel closes with the chat and stays closed on return.
  await page.locator("#task-btn").click();
  await panel.waitFor({ state: "visible" });
  await goto("#/auto/timers", "#v-auto");
  assert.equal((await tasksPage(page)).hidden, true, "unpinned panel closes with the chat");
  await goto("#/collie", "#v-duomu");
  assert.equal((await tasksPage(page)).hidden, true, "unpinned panel stays closed on return");

  // A pinned panel is hidden on other pages and restored with the chat.
  await page.locator("#task-btn").click();
  await panel.locator('[data-task-control="pin"]').click();
  await page.waitForFunction(() => document.getElementById("task-panel").hasAttribute("data-pinned"));
  const sessions = await page.locator('#side-groups a[href^="#/p/"]').evaluateAll((els) => [...new Set(els.map((el) => el.getAttribute("href")))]);
  assert.ok(sessions.length >= 2, "demo lists sessions of more than one project");
  for (const href of [sessions[0], sessions.at(-1)]) {
    await goto(href, "#detail");
    assert.equal((await tasksPage(page)).hidden, true, "pinned panel is hidden in a session");
    await goto("#/collie", "#v-duomu");
    await page.waitForFunction(() => !document.getElementById("task-panel").hidden && document.getElementById("task-panel").hasAttribute("data-pinned"));
  }
  await panel.locator('[data-task-control="close"]').click();
  await panel.waitFor({ state: "hidden" });

  // #/tasks has no page on a wide window: it opens the panel beside the chat.
  await page.evaluate(() => { location.hash = "#/tasks"; });
  await panel.waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => location.hash), "#/collie");
  await assertSignedOut(page);
});

test("More Timers badge matches Extensions green style across themes/skins, exposes zh/en aria-label, and updates on pause/resume/add/delete to 0", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "#/more");
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === "3");
  await page.waitForFunction(() => !!document.querySelector('#v-more [data-entry="hooks"] .mob-row-pill'));

  // 1. Style parity with Extensions row across all 4 skins x light/dark + zh/en accessible name.
  const styleChecks = await page.evaluate(() => {
    const tRow = document.querySelector('#v-more [data-entry="timers"]');
    const tPill = tRow.querySelector(".mob-row-pill");
    const hPill = document.querySelector('#v-more [data-entry="hooks"] .mob-row-pill');
    const props = ["color", "backgroundColor", "fontSize", "lineHeight", "padding", "borderRadius", "fontWeight"];
    const out = [];
    for (const skin of ["", "codex", "linear", "kami"]) {
      if (skin) document.documentElement.dataset.skin = skin;
      else delete document.documentElement.dataset.skin;
      for (const theme of ["light", "dark"]) {
        document.documentElement.dataset.theme = theme;
        const tCS = getComputedStyle(tPill), hCS = getComputedStyle(hPill);
        out.push({
          id: `${skin || "default"}/${theme}`,
          sameClass: tPill.className === hPill.className && tPill.classList.contains("is-ok"),
          diffs: props.filter((p) => tCS[p] !== hCS[p]),
        });
      }
    }
    delete document.documentElement.dataset.skin;
    document.documentElement.dataset.theme = "light";
    return { ariaZh: tRow.getAttribute("aria-label"), checks: out };
  });
  assert.equal(styleChecks.ariaZh, "定时，3 个已开启");
  for (const row of styleChecks.checks) {
    assert.equal(row.sameClass, true, `${row.id}: timers pill shares .mob-row-pill.is-ok with hooks`);
    assert.deepEqual(row.diffs, [], `${row.id}: computed styles match hooks pill`);
  }
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"]')?.getAttribute("aria-label") === "Timers, 3 enabled");
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"]')?.getAttribute("aria-label") === "定时，3 个已开启");

  // 2. Pause -> 2, Resume -> 3, Add -> 4, Delete active down to 0 (paused/closed remain) -> pill & aria-label hidden.
  const goTimers = async () => {
    await page.locator('#v-more [data-entry="timers"]').click();
    await page.locator("#tm-list-region").waitFor({ state: "visible" });
  };
  const backMore = async (expected) => {
    await page.locator("#v-auto > .d-head > .back").click();
    await page.locator("#v-more").waitFor({ state: "visible" });
    if (expected === 0) {
      await page.waitForFunction(() => !document.querySelector('#v-more [data-entry="timers"] .mob-row-pill'));
      assert.equal(await page.locator('#v-more [data-entry="timers"]').getAttribute("aria-label"), null);
    } else {
      await page.waitForFunction((n) => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === String(n), expected);
      assert.equal(await page.locator('#v-more [data-entry="timers"]').getAttribute("aria-label"), `定时，${expected} 个已开启`);
    }
  };
  await goTimers();
  await page.locator('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').first().click();
  await page.waitForFunction(() => document.querySelectorAll('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').length === 2);
  await backMore(2);

  await goTimers();
  await page.locator('#tm-list-region button[data-toggle-timer-pause][aria-checked="false"]').first().click();
  await page.waitForFunction(() => document.querySelectorAll('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').length === 3);
  await backMore(3);

  await goTimers();
  await page.fill('#timer-form textarea[name="text"]', "晚间巡检");
  await page.click('#timer-form button[type="submit"]');
  await page.waitForFunction(() => document.querySelectorAll('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').length === 4);
  await backMore(4);

  await goTimers();
  for (let remain = 3; remain >= 0; remain--) {
    await page.locator('#tm-list-region li.tm-card.is-active button[data-del-timer]').first().click();
    await page.locator('#ask[open] button[value="ok"]').click();
    await page.waitForFunction((n) => document.querySelectorAll('#tm-list-region li.tm-card.is-active').length === n, remain);
  }
  assert.ok(await page.locator('#tm-list-region li.tm-card.is-paused').count() >= 1, "paused timer still present");
  await backMore(0);
});
