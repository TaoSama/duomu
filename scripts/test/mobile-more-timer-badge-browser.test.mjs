// Headless Chromium E2E test for mobile More Timers count badge styling,
// zh/en screen-reader name, and live updates across pause/resume/add/delete.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const openDemo = (t, opts, hash) => openMobile5TabDemo(browser, t, opts, hash);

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

test("Router queue count stays aligned across top bar, paw badge, and sidebar (3 router + 2 worker, worker-only 0, topic switch, SSE reconnect, standby)", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "#/collie");
  await page.waitForFunction(() => window.__testEventsES?.readyState === 1);
  await page.locator("#mob-tabbar").waitFor({ state: "visible" });

  await page.evaluate(async () => {
    const state = await fetch("/api/state").then((r) => r.json());
    const sup = await fetch("/api/super").then((r) => r.json());
    const quietAgents = (state.agents || []).map((a) => (a.status === "blocked" ? { ...a, ask_muted: true } : a));
    window.__emitQueueScope = (queuedRouter, queuedTotal) => {
      window.__testEventsES.emit("state", { ...state, agents: quietAgents });
      window.__testEventsES.emit("super", {
        ...sup,
        pending: [],
        other_pending: [],
        paused: false,
        queued: queuedTotal,
        queued_router: queuedRouter,
        router: { ...sup.router, status: "working" },
      });
    };
  });

  const readCounts = () => page.evaluate(() => {
    const paw = document.getElementById("mob-badge-chat");
    const side = document.getElementById("nav-queue");
    return {
      header: document.getElementById("router-queue")?.textContent?.trim() || "",
      pawText: paw?.hidden ? "" : (paw?.textContent?.trim() || ""),
      pawBlue: !!paw && !paw.hidden && paw.classList.contains("is-info"),
      sideText: side?.hidden ? "" : (side?.textContent?.trim() || ""),
    };
  });

  const emitAndCheck = async (queuedRouter, queuedTotal, label) => {
    await page.evaluate(([qr, qt]) => window.__emitQueueScope(qr, qt), [queuedRouter, queuedTotal]);
    await page.waitForTimeout(80);
    const got = await readCounts();
    if (queuedRouter > 0) {
      assert.equal(got.header, `${queuedRouter} 条事件排队中`, `${label}: header`);
      assert.equal(got.pawText, String(queuedRouter), `${label}: paw badge`);
      assert.equal(got.pawBlue, true, `${label}: paw stays blue`);
      assert.equal(got.sideText, String(queuedRouter), `${label}: sidebar #nav-queue`);
    } else {
      assert.doesNotMatch(got.header, /条事件排队中/, `${label}: header has no queued text`);
      assert.equal(got.pawText, "", `${label}: paw hidden when only worker events queued`);
      assert.equal(got.sideText, "", `${label}: sidebar #nav-queue hidden`);
    }
  };

  // 1. 3 waiting for Duomu + 2 waiting for other agents -> all show 3.
  await emitAndCheck(3, 5, "3 router + 2 worker");

  // 2. Only worker events queued (0 router, 2 worker) -> paw & sidebar hide badge.
  await emitAndCheck(0, 2, "worker-only 2");

  // 3. queued_router changes while total queued stays 5 (verifies supSideSig dirty-check).
  await emitAndCheck(3, 5, "back to 3 router + 2 worker");
  await emitAndCheck(1, 5, "1 router + 4 worker (same total 5)");
  await emitAndCheck(3, 5, "restore 3 router + 2 worker");

  // 4. Switch topic and return -> counts stay consistent at 3.
  const topicChip = page.locator("#ptx-bar [data-ptx-filter]").first();
  if (await topicChip.count()) {
    await topicChip.click();
    await page.waitForTimeout(80);
    const afterTopic = await readCounts();
    assert.deepEqual(afterTopic, { header: "3 条事件排队中", pawText: "3", pawBlue: true, sideText: "3" }, "topic switch keeps 3");
    await topicChip.click();
    await page.waitForTimeout(80);
  }

  // 5. SSE disconnect & reconnect -> new snapshot counts stay aligned.
  await page.evaluate(() => {
    window.__testEventsES.dispatchEvent?.(new Event("error"));
    window.__testEventsES.onerror?.(new Event("error"));
  });
  await page.waitForTimeout(60);
  await emitAndCheck(2, 6, "post-reconnect 2 router + 4 worker");
  await emitAndCheck(0, 4, "post-reconnect worker-only 4");

  // 6. Standby page (warm standby role via /api/ha/status) -> stays aligned.
  const standby = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "#/collie");
  await standby.page.evaluate(() => {
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(String(input?.url || input), location.href);
      if (url.pathname === "/api/ha/status") {
        return new Response(JSON.stringify({
          mode: "warm", sys: "standby", role: "standby", grace_min: 10,
          primary: { name: "hub", url: "https://primary.example", online: false },
          active_warm_id: "w1",
          warm_standbys: [{ id: "w1", name: "standby-1", url: "https://standby.example", reachable: true, sync_lag_sec: 1, latency_ms: 12 }],
          lease: { epoch: 2, holder: "standby-1", holder_id: "w1" },
          failover: { state: "idle" },
        }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return origFetch(input, init);
    };
  });
  await standby.page.waitForFunction(() => window.__testEventsES?.readyState === 1);
  await standby.page.evaluate(async () => {
    const state = await fetch("/api/state").then((r) => r.json());
    const sup = await fetch("/api/super").then((r) => r.json());
    const quietAgents = (state.agents || []).map((a) => (a.status === "blocked" ? { ...a, ask_muted: true } : a));
    window.__testEventsES.emit("state", { ...state, agents: quietAgents });
    window.__testEventsES.emit("super", {
      ...sup, pending: [], other_pending: [], paused: false,
      queued: 5, queued_router: 3, router: { ...sup.router, status: "working" },
    });
  });
  await standby.page.waitForTimeout(100);
  const sbGot = await standby.page.evaluate(() => {
    const paw = document.getElementById("mob-badge-chat");
    const side = document.getElementById("nav-queue");
    return {
      header: document.getElementById("router-queue")?.textContent?.trim() || "",
      pawText: paw?.hidden ? "" : (paw?.textContent?.trim() || ""),
      sideText: side?.hidden ? "" : (side?.textContent?.trim() || ""),
    };
  });
  assert.deepEqual(sbGot, { header: "3 条事件排队中", pawText: "3", sideText: "3" }, "standby page matches 3");
});
