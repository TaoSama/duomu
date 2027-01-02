// End-to-end browser verification for main chat text-only focus-read mode across
// phone portrait, phone landscape, unfolded foldable (sidebar closed & open) and desktop.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { isPageError, openDemoPage } from "./activity-log-browser-harness.mjs";

const VIEWPORTS = [
  { name: "phone 390x844", width: 390, height: 844, mobile: true, expectGain: 150 },
  { name: "landscape 844x390", width: 844, height: 390, mobile: true, expectGain: 60 },
  { name: "fold 710x735", width: 710, height: 735, mobile: true, expectGain: 150 },
  { name: "desktop 1440x900", width: 1440, height: 900, mobile: false, expectGain: 140 },
];

let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

const back = (page) => page.evaluate(() => new Promise((done) => {
  addEventListener("popstate", () => setTimeout(done, 80), { once: true });
  history.back();
}));

async function openChat(shape, { fromChangelog = false } = {}) {
  const errors = [];
  const { context, page } = await openDemoPage(browser, {
    ...shape,
    hash: fromChangelog ? "#/changelog" : "#/duomu",
  });
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => { if (isPageError(m)) errors.push(m.text()); });
  page.setDefaultTimeout(8000);
  if (fromChangelog) {
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => location.hash === "#/duomu" && !document.querySelector("#v-duomu")?.hidden);
  }
  await page.waitForSelector("#focus-composer-btn", { state: "visible" });
  return { context, page, errors };
}

for (const vp of VIEWPORTS) {
  test(`${vp.name}: collapse/restore geometry, last message clearance, scroll keep, zero overflow`, async () => {
    const { context, page, errors } = await openChat(vp);
    try {
      const normal = await page.evaluate(() => {
        const viewer = document.querySelector("#v-duomu > .viewer");
        const cbtn = document.querySelector("#focus-composer-btn");
        const composer = document.querySelector("#super-composer");
        const cr = cbtn.getBoundingClientRect();
        return {
          viewerH: viewer.getBoundingClientRect().height,
          btnW: Math.round(cr.width),
          btnH: Math.round(cr.height),
          composerZ: getComputedStyle(composer).zIndex,
          overflowX: document.documentElement.scrollWidth - window.innerWidth,
        };
      });
      assert.equal(normal.btnW, 32, `${vp.name} collapse btn width`);
      assert.equal(normal.btnH, 32, `${vp.name} collapse btn height`);
      assert.equal(normal.composerZ, "auto", `${vp.name} #super-composer stays z-index auto so #collie-rail and composer popups stack cleanly`);
      assert.ok(normal.overflowX <= 1, `${vp.name} normal overflowX=${normal.overflowX}`);

      // Scroll up mid-thread to verify scroll anchor stays put across enter + exit
      await page.evaluate(() => {
        const v = document.querySelector("#v-duomu > .viewer");
        v.scrollTop = Math.max(0, Math.round((v.scrollHeight - v.clientHeight) * 0.4));
      });
      await page.waitForTimeout(260);
      const anchorBefore = await page.evaluate(() => {
        const v = document.querySelector("#v-duomu > .viewer");
        const vr = v.getBoundingClientRect();
        const msgs = [...document.querySelectorAll("#super-thread .msg[data-id]")];
        const first = msgs.find((m) => m.getBoundingClientRect().bottom > vr.top + 4);
        return first ? { id: first.dataset.id, relTop: first.getBoundingClientRect().top - vr.top } : null;
      });

      await page.locator("#focus-composer-btn").click();
      await page.waitForSelector("#focus-restore-btn", { state: "visible" });

      const hidden = await page.evaluate(() => {
        const viewer = document.querySelector("#v-duomu > .viewer");
        const rbtn = document.querySelector("#focus-restore-btn");
        const rr = rbtn.getBoundingClientRect();
        const composer = document.querySelector("#super-composer");
        const cbox = composer.querySelector(".cbox");
        const slots = document.querySelector("#duomu-hdr-slots");
        const ptx = document.querySelector("#ptx-bar");
        const pend = document.querySelector("#pending-wrap");
        const vr = viewer.getBoundingClientRect();
        const msgs = [...document.querySelectorAll("#super-thread .msg[data-id]")];
        const first = msgs.find((m) => m.getBoundingClientRect().bottom > vr.top + 4);
        return {
          viewerH: vr.height,
          btnW: Math.round(rr.width),
          btnH: Math.round(rr.height),
          composerH: Math.round(composer.getBoundingClientRect().height),
          cboxHidden: getComputedStyle(cbox).display === "none",
          slotsHidden: !slots || getComputedStyle(slots).display === "none",
          ptxHidden: !ptx || getComputedStyle(ptx).display === "none",
          pendHidden: !pend || getComputedStyle(pend).display === "none",
          overflowX: document.documentElement.scrollWidth - window.innerWidth,
          anchor: first ? { id: first.dataset.id, relTop: first.getBoundingClientRect().top - vr.top } : null,
        };
      });
      assert.equal(hidden.btnW, 32, `${vp.name} restore btn width`);
      assert.equal(hidden.btnH, 32, `${vp.name} restore btn height`);
      assert.equal(hidden.composerH, 0, `${vp.name} composer takes 0px`);
      assert.equal(hidden.cboxHidden, true);
      assert.equal(hidden.slotsHidden, true);
      assert.equal(hidden.ptxHidden, true);
      assert.equal(hidden.pendHidden, true);
      assert.ok(hidden.viewerH - normal.viewerH >= vp.expectGain,
        `${vp.name} expected gain >= ${vp.expectGain}px, got ${hidden.viewerH - normal.viewerH}`);
      assert.ok(hidden.overflowX <= 1, `${vp.name} hidden overflowX=${hidden.overflowX}`);
      if (anchorBefore && hidden.anchor) {
        assert.equal(hidden.anchor.id, anchorBefore.id, `${vp.name} scroll anchor kept on enter`);
        assert.ok(Math.abs(hidden.anchor.relTop - anchorBefore.relTop) <= 8,
          `${vp.name} scroll offset drift=${Math.abs(hidden.anchor.relTop - anchorBefore.relTop)}`);
      }

      // Scroll to very bottom: last message must not be covered by #focus-restore-btn
      const bottomCheck = await page.evaluate(() => {
        const v = document.querySelector("#v-duomu > .viewer");
        v.scrollTop = v.scrollHeight;
        const rbtn = document.querySelector("#focus-restore-btn").getBoundingClientRect();
        const rows = [...document.querySelectorAll("#super-thread > .say, #super-thread > .mine")];
        const last = rows.at(-1)?.getBoundingClientRect();
        if (!last) return { ok: true };
        const overlapX = last.right > rbtn.left && last.left < rbtn.right;
        const overlapY = last.bottom > rbtn.top && last.top < rbtn.bottom;
        return { ok: !(overlapX && overlapY), lastBottom: last.bottom, btnTop: rbtn.top };
      });
      assert.equal(bottomCheck.ok, true, `${vp.name} last message overlapped restore button: ${JSON.stringify(bottomCheck)}`);

      await page.locator("#focus-restore-btn").click();
      await page.waitForSelector("#focus-composer-btn", { state: "visible" });
      if (vp.name === "fold 710x735") {
        // Also verify unfolded foldable with sidebar expanded
        await page.locator("#v-duomu .sidebar-toggle").click();
        await page.waitForFunction(() => !document.querySelector("#app").classList.contains("sidebar-collapsed"));
        await page.locator("#focus-composer-btn").click();
        await page.waitForSelector("#focus-restore-btn", { state: "visible" });
        const foldOpen = await page.evaluate(() => ({
          overflowX: document.documentElement.scrollWidth - window.innerWidth,
          btnW: Math.round(document.querySelector("#focus-restore-btn").getBoundingClientRect().width),
        }));
        assert.equal(foldOpen.btnW, 32, "fold open restore btn width");
        assert.ok(foldOpen.overflowX <= 1, `fold open overflowX=${foldOpen.overflowX}`);
        await page.locator("#focus-restore-btn").click();
        await page.waitForSelector("#focus-composer-btn", { state: "visible" });
      }
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });
}

test("draft stays, quote restores composer, Esc/Back exit first, leave & reload reset, zh/en updates while hidden", async () => {
  const { context, page, errors } = await openChat(
    { name: "phone 390x844", width: 390, height: 844, mobile: true },
    { fromChangelog: true },
  );
  try {
    // 1. Draft is kept across enter/exit and marks the restore button when no higher alert
    await page.locator("#super-input").fill("keep this unsent draft");
    await page.locator("#focus-composer-btn").click();
    await page.waitForSelector("#focus-restore-btn", { state: "visible" });
    const focusedOutside = await page.evaluate(() => !document.querySelector("#super-composer")?.contains(document.activeElement));
    assert.equal(focusedOutside, true, "entering focus-read blurs composer input");

    // 2. Language switch while hidden updates button accessible label without popping open composer
    const zhLabel = await page.locator("#focus-restore-btn").getAttribute("aria-label");
    assert.match(zhLabel || "", /展开输入区/);
    await page.evaluate(() => { globalThis.DuomuI18n?.setLang("en"); });
    const enLabel = await page.locator("#focus-restore-btn").getAttribute("aria-label");
    assert.match(enLabel || "", /Expand composer/);
    assert.equal(await page.evaluate(() => document.querySelector("#v-duomu").classList.contains("is-focus-read")), true);
    await page.evaluate(() => { globalThis.DuomuI18n?.setLang("zh"); });

    // 3. Hardware Back exits focus-read first and stays on #/duomu
    await back(page);
    await page.waitForSelector("#focus-composer-btn", { state: "visible" });
    assert.equal(await page.evaluate(() => location.hash), "#/duomu");
    assert.equal(await page.locator("#super-input").inputValue(), "keep this unsent draft");

    // 4. Quoting a message while hidden brings composer back with draft kept (enter button stays hidden while quote is attached)
    await page.locator("#focus-composer-btn").click();
    await page.waitForSelector("#focus-restore-btn", { state: "visible" });
    await page.evaluate(() => {
      const btn = document.querySelector("#super-thread .re-btn[data-re]");
      if (!btn) throw new Error("reply button missing");
      btn.click();
    });
    await page.waitForFunction(() => !document.querySelector("#v-duomu").classList.contains("is-focus-read"));
    assert.equal(await page.evaluate(() => !document.querySelector("#re-draft").hidden), true);
    assert.equal(await page.locator("#focus-composer-btn").isVisible(), false, "enter button hidden while quote attached");
    assert.equal(await page.locator("#super-input").inputValue(), "keep this unsent draft");
    // Clearing quote brings enter button back
    await page.locator("#re-draft button").click();
    await page.waitForSelector("#focus-composer-btn", { state: "visible" });

    // 5. Escape exits focus-read first
    await page.locator("#focus-composer-btn").click();
    await page.waitForSelector("#focus-restore-btn", { state: "visible" });
    await page.keyboard.press("Escape");
    await page.waitForSelector("#focus-composer-btn", { state: "visible" });

    // 6. Leaving the chat resets focus-read to normal
    await page.locator("#focus-composer-btn").click();
    await page.waitForSelector("#focus-restore-btn", { state: "visible" });
    await page.evaluate(() => { location.hash = "#/changelog"; });
    await page.waitForFunction(() => location.hash === "#/changelog");
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => location.hash === "#/duomu" && !document.querySelector("#v-duomu").hidden);
    assert.equal(await page.evaluate(() => document.querySelector("#v-duomu").classList.contains("is-focus-read")), false);

    // 7. Reloading returns to normal
    await page.locator("#focus-composer-btn").click();
    await page.waitForSelector("#focus-restore-btn", { state: "visible" });
    await page.reload({ waitUntil: "networkidle" });
    await page.waitForFunction(() => !document.querySelector("#app").hidden);
    assert.equal(await page.evaluate(() => document.querySelector("#v-duomu").classList.contains("is-focus-read")), false);

    assert.deepEqual(errors, []);
  } finally { await context.close(); }
});

const hookEventSource = () => {
  const sockets = [];
  window.__demoSockets = sockets;
  let realES;
  Object.defineProperty(window, "EventSource", {
    configurable: true,
    get() { return realES; },
    set(Ctor) {
      realES = function WrappedES(url) {
        const inst = new Ctor(url);
        sockets.push({ url, inst });
        return inst;
      };
      realES.prototype = Ctor.prototype;
    },
  });
};

test("review regressions: failed vs offline receipt, older page load, quote bar Esc & focus, repeat opt-write, landscape 44x44 hit", async (t) => {
  await t.test("P1-1: live failed send marks fail & expands to retry; offline waiting does not mark fail", async () => {
    const { context, page, errors } = await openChat({ name: "phone 390x844", width: 390, height: 844, mobile: true });
    try {
      await context.addInitScript(hookEventSource);
      await page.reload({ waitUntil: "networkidle" });
      await page.waitForSelector("#focus-composer-btn", { state: "visible" });
      await page.evaluate(async () => {
        window.__lastSup = await fetch("/api/super").then((r) => r.json());
        const st = await fetch("/api/state").then((r) => r.json());
        st.sessions = [];
        st.agents = [];
        const sock = window.__demoSockets?.find((s) => String(s.url).includes("/api/events"));
        sock?.inst.emit("state", st);
      });
      const emitSuper = (fnSrc) => page.evaluate((src) => {
        const sock = window.__demoSockets?.find((s) => String(s.url).includes("/api/events"));
        if (!sock) throw new Error("missing demo EventSource");
        const next = JSON.parse(JSON.stringify(window.__lastSup));
        (new Function("s", src))(next);
        window.__lastSup = next;
        sock.inst.emit("super", next);
      }, fnSrc);

      await emitSuper("s.pending = []; s.other_pending = []; s.inbox_pending = []; s.offline_receipts = [];");
      await page.locator("#focus-composer-btn").click();
      await page.waitForSelector("#focus-restore-btn", { state: "visible" });
      assert.equal(await page.locator("#focus-restore-btn").getAttribute("data-alert"), null);

      await emitSuper(`
        const u = s.entries.find((e) => e.role === "user");
        u.trigger_id = "t901";
        u.receipt = { state: "failed", retry: true, trigger_id: "t901", reason: "network" };
      `);
      await page.waitForFunction(() => document.querySelector("#focus-restore-btn")?.getAttribute("data-alert") === "fail");
      assert.equal(await page.locator("#focus-restore-btn").getAttribute("data-alert"), "fail", "real failed send must mark fail");
      await page.locator("#focus-restore-btn").click();
      await page.waitForSelector("#focus-composer-btn", { state: "visible" });
      const retryCount = await page.locator('#super-thread button[data-receipt-action="retry"]').count();
      assert.ok(retryCount >= 1, "failed send retry button must be visible after expanding");

      await emitSuper(`
        const u = s.entries.find((e) => e.role === "user");
        u.receipt = { state: "offline", trigger_id: "t901", machine_name: "macbook" };
        s.offline_receipts = [{ entry_id: u.id, trigger_id: "t901", machine_name: "macbook" }];
      `);
      await page.waitForTimeout(80);
      await page.locator("#focus-composer-btn").click();
      await page.waitForSelector("#focus-restore-btn", { state: "visible" });
      assert.equal(await page.locator("#focus-restore-btn").getAttribute("data-alert"), null, "offline waiting must not mark fail");
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  await t.test("P1-2: loading older history pages while hidden does not report new messages", async () => {
    const { context, page, errors } = await openChat({ name: "phone 390x844", width: 390, height: 844, mobile: true });
    try {
      await context.addInitScript(hookEventSource);
      await page.reload({ waitUntil: "networkidle" });
      await page.waitForSelector("#focus-composer-btn", { state: "visible" });
      await page.evaluate(async () => {
        const st = await fetch("/api/state").then((r) => r.json());
        st.sessions = []; st.agents = [];
        const sock = window.__demoSockets.find((s) => String(s.url).includes("/api/events"));
        sock.inst.emit("state", st);
        const snap = await fetch("/api/super").then((r) => r.json());
        snap.pending = []; snap.other_pending = []; snap.inbox_pending = []; snap.offline_receipts = [];
        sock.inst.emit("super", snap);
      });
      await page.locator("#focus-composer-btn").click();
      await page.waitForSelector("#focus-restore-btn", { state: "visible" });
      const beforeCount = await page.locator("#super-thread .msg[data-id]").count();
      await page.evaluate(() => {
        const v = document.querySelector("#v-duomu > .viewer");
        v.scrollTop = 0;
        document.querySelector("#super-thread")?._loadMore?.();
      });
      await page.waitForFunction((n) => document.querySelectorAll("#super-thread .msg[data-id]").length > n, beforeCount);
      assert.equal(await page.locator("#focus-restore-btn").getAttribute("data-alert"), null, "loading older pages must not mark new");
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  await t.test("P1-3 & P1-4: quote bar takes first Esc, and selection quote focuses #super-input on phone & desktop", async () => {
    for (const shape of [
      { name: "phone 390x844", width: 390, height: 844, mobile: true },
      { name: "desktop 1440x900", width: 1440, height: 900, mobile: false },
    ]) {
      const { context, page, errors } = await openChat(shape);
      try {
        await page.locator("#focus-composer-btn").click();
        await page.waitForSelector("#focus-restore-btn", { state: "visible" });
        const selectSample = () => page.evaluate(() => {
          const bodies = [...document.querySelectorAll("#super-thread .chat-quote-body")].reverse();
          for (const body of bodies) {
            const w = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
            let node;
            while ((node = w.nextNode())) {
              if (node.textContent.trim().length >= 8) {
                node.parentElement?.scrollIntoView({ block: "center" });
                const r = document.createRange();
                r.setStart(node, 0);
                r.setEnd(node, Math.min(node.textContent.length, 16));
                const sel = getSelection();
                sel.removeAllRanges();
                sel.addRange(r);
                document.dispatchEvent(new Event("selectionchange"));
                return;
              }
            }
          }
          throw new Error("no selectable text node found");
        });
        await selectSample();
        await page.waitForSelector(".chat-quote-bar:not([hidden])", { state: "visible" });
        await page.keyboard.press("Escape");
        await page.waitForSelector(".chat-quote-bar", { state: "hidden" });
        assert.equal(await page.evaluate(() => document.querySelector("#v-duomu").classList.contains("is-focus-read")), true, `${shape.name}: first Esc closes quote bar before focus-read`);

        await selectSample();
        await page.waitForSelector(".chat-quote-bar:not([hidden])", { state: "visible" });
        await page.locator(".chat-quote-bar button.q-main").click();
        await page.waitForFunction(() => !document.querySelector("#v-duomu").classList.contains("is-focus-read"));
        assert.equal(await page.locator("#focus-composer-btn").isVisible(), false, `${shape.name}: enter button hidden while selection quote attached`);
        const activeId = await page.evaluate(() => document.activeElement?.id || "");
        assert.equal(activeId, "super-input", `${shape.name}: selection quote from focus-read must focus #super-input`);
        assert.deepEqual(errors, []);
      } finally { await context.close(); }
    }
  });

  await t.test("P1-5: second tap on same card opt-write while hidden restores composer, keeps draft & focuses #super-input", async () => {
    const { context, page, errors } = await openChat({ name: "phone 390x844", width: 390, height: 844, mobile: true });
    try {
      const optWriteBtn = page.locator("#super-thread [data-opt-write]").first();
      await optWriteBtn.scrollIntoViewIfNeeded();
      await optWriteBtn.click();
      await page.locator("#opt-link-bar").waitFor({ state: "visible" });
      assert.equal(await page.locator("#focus-composer-btn").isVisible(), false, "enter button hidden while opt-link-bar is shown");
      await page.locator("#super-input").fill("same card draft");
      await page.evaluate(() => document.querySelector("#focus-composer-btn")?.click());
      await page.waitForSelector("#focus-restore-btn", { state: "visible" });
      await optWriteBtn.click();
      await page.waitForFunction(() => !document.querySelector("#v-duomu").classList.contains("is-focus-read"));
      assert.equal(await page.evaluate(() => !document.querySelector("#opt-link-bar").hidden), true, "repeat opt-write must keep opt-link-bar");
      assert.equal(await page.locator("#super-input").inputValue(), "same card draft");
      assert.equal(await page.evaluate(() => document.activeElement?.id || ""), "super-input", "repeat opt-write must focus #super-input");
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  await t.test("P1-6: landscape 844x390 resting collapse button has 44x44 touch hit without stealing neighbor taps", async () => {
    const { context, page, errors } = await openChat({ name: "landscape 844x390", width: 844, height: 390, mobile: true });
    try {
      const hit = await page.evaluate(() => {
        const btn = document.querySelector("#focus-composer-btn");
        const attach = document.querySelector("#super-composer .cbar .icon-btn");
        const r = btn.getBoundingClientRect();
        const ar = attach.getBoundingClientRect();
        const cx = r.left + r.width / 2;
        const cy = r.top + r.height / 2;
        const hits = (x, y) => {
          const el = document.elementFromPoint(x, y);
          return el === btn || btn.contains(el);
        };
        const attachHits = (x, y) => {
          const el = document.elementFromPoint(x, y);
          return el === attach || attach.contains(el);
        };
        return {
          w: Math.round(r.width),
          h: Math.round(r.height),
          leftOuter: hits(r.left - 5, cy),
          rightOuter: hits(r.right + 5, cy),
          topOuter: hits(cx, r.top - 5),
          bottomOuter: hits(cx, r.bottom + 5),
          attachLeft: attachHits(ar.left + 1, ar.top + ar.height / 2),
          attachCenter: attachHits(ar.left + ar.width / 2, ar.top + ar.height / 2),
          gapToAttach: Math.round(ar.left - r.right),
        };
      });
      assert.equal(hit.w, 32);
      assert.equal(hit.h, 32);
      assert.equal(hit.leftOuter, true, `landscape left -5px must hit collapse btn: ${JSON.stringify(hit)}`);
      assert.equal(hit.rightOuter, true, `landscape right +5px must hit collapse btn: ${JSON.stringify(hit)}`);
      assert.equal(hit.topOuter, true, `landscape top -5px must hit collapse btn: ${JSON.stringify(hit)}`);
      assert.equal(hit.bottomOuter, true, `landscape bottom +5px must hit collapse btn: ${JSON.stringify(hit)}`);
      assert.equal(hit.attachLeft, true, `attach left edge must still hit attach btn: ${JSON.stringify(hit)}`);
      assert.equal(hit.attachCenter, true, `attach center must still hit attach btn: ${JSON.stringify(hit)}`);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });
});

test("overlap fix: enter button & reserved space hide for topic/quote/top bars and return when cleared", async () => {
  const { context, page, errors } = await openChat({ name: "fold 710x735", width: 710, height: 735, mobile: true });
  try {
    const state = () => page.evaluate(() => {
      const btn = document.querySelector("#focus-composer-btn");
      const dock = document.querySelector("#super-composer > .cbox > .prompt-buttons-dock");
      const strip = document.querySelector("#super-topic-draft");
      const re = document.querySelector("#re-draft");
      return {
        btnVisible: getComputedStyle(btn).display !== "none" && btn.getBoundingClientRect().width > 0,
        dockPadEnd: dock ? Math.round(parseFloat(getComputedStyle(dock).paddingInlineEnd)) : null,
        stripPadEnd: strip && !strip.hidden ? Math.round(parseFloat(getComputedStyle(strip).paddingInlineEnd)) : null,
        rePadEnd: re && !re.hidden ? Math.round(parseFloat(getComputedStyle(re).paddingInlineEnd)) : null,
      };
    });
    assert.equal((await state()).btnVisible, true);
    assert.equal((await state()).dockPadEnd, 44);
    // Topic chosen only
    await page.locator("#ptx-bar .ptx-chip[data-ptx-filter]").first().click();
    await page.locator("#super-topic-draft").waitFor({ state: "visible" });
    let s = await state();
    assert.equal(s.btnVisible, false, "topic chosen: enter button must hide");
    assert.ok(s.stripPadEnd <= 16 && s.dockPadEnd <= 16, `topic pad gone: ${JSON.stringify(s)}`);
    // Both topic + quote
    await page.evaluate(() => document.querySelector("#super-thread .re-btn[data-re]")?.click());
    await page.locator("#re-draft").waitFor({ state: "visible" });
    s = await state();
    assert.equal(s.btnVisible, false, "topic + quote: enter button must hide");
    assert.ok(s.stripPadEnd <= 16 && s.rePadEnd <= 16, `both pad gone: ${JSON.stringify(s)}`);
    // Clear quote, keep topic -> still hidden; clear topic -> button & dock clearance return
    await page.locator("#re-draft button").click();
    await page.locator("#re-draft").waitFor({ state: "hidden" });
    assert.equal((await state()).btnVisible, false, "still hidden while topic stays chosen");
    await page.locator("#ptx-bar .ptx-chip.on").first().click();
    await page.locator("#super-topic-draft").waitFor({ state: "hidden" });
    s = await state();
    assert.equal(s.btnVisible, true, "neither: enter button returns");
    assert.equal(s.dockPadEnd, 44, "neither: dock clearance restored");
    // Empty container keeps button visible; non-empty hides it; hidden restores it
    for (const sel of [".files", ".pastes", ".prompt-placeholder-bar"]) {
      const res = await page.evaluate((selector) => {
        const cbox = document.querySelector("#super-composer > .cbox"), btn = document.querySelector("#focus-composer-btn");
        let el = cbox.querySelector(`:scope > ${selector}`), created = !el;
        if (!el) { el = Object.assign(document.createElement("div"), { className: selector.slice(1) }); cbox.prepend(el); }
        el.replaceChildren(); el.hidden = false;
        const emptyVisible = getComputedStyle(btn).display !== "none";
        el.append(Object.assign(document.createElement("span"), { textContent: "item" }));
        const nonEmptyHidden = getComputedStyle(btn).display === "none";
        el.replaceChildren(); el.hidden = true; if (created) el.remove();
        return { emptyVisible, nonEmptyHidden, back: getComputedStyle(btn).display !== "none" };
      }, sel);
      assert.deepEqual(res, { emptyVisible: true, nonEmptyHidden: true, back: true }, `${sel} empty/non-empty/hidden`);
    }
    assert.deepEqual(errors, []);
  } finally { await context.close(); }
});
