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
        const cr = cbtn.getBoundingClientRect();
        return {
          viewerH: viewer.getBoundingClientRect().height,
          btnW: Math.round(cr.width),
          btnH: Math.round(cr.height),
          overflowX: document.documentElement.scrollWidth - window.innerWidth,
        };
      });
      assert.equal(normal.btnW, 32, `${vp.name} collapse btn width`);
      assert.equal(normal.btnH, 32, `${vp.name} collapse btn height`);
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

    // 4. Quoting a message while hidden brings composer back with draft kept
    await page.locator("#focus-composer-btn").click();
    await page.waitForSelector("#focus-restore-btn", { state: "visible" });
    await page.evaluate(() => {
      const btn = document.querySelector("#super-thread .re-btn[data-re]");
      if (!btn) throw new Error("reply button missing");
      btn.click();
    });
    await page.waitForSelector("#focus-composer-btn", { state: "visible" });
    assert.equal(await page.evaluate(() => !document.querySelector("#re-draft").hidden), true);
    assert.equal(await page.locator("#super-input").inputValue(), "keep this unsent draft");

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
