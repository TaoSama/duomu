// Headless Chromium regression for unfolded foldable bottom-left popover (#ha-pop >= 600px):
// - 600/673/720/760 render as non-modal bottom-left popover (no handle, no mobile head, no dark scrim, no swipe pull)
// - 599/390 and short coarse landscape (740x360, 844x390, 932x430) stay modal bottom sheet
// - Crossing 599.98px (fold/unfold) and rotating (portrait <-> short landscape) keeps #ha-pop open cleanly and Back-closable
// - Collapsed sidebar, narrowest/widest sidebar, long list body scroll with sticky footer, ZH/EN, light/dark,
//   offline, updating, single-hub, and Primary Hub failed-upgrade vertical alignment.
import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";
import { test, before, after } from "node:test";
import { appStarted } from "./activity-log-browser-harness.mjs";
import { pageWithScripts } from "./inline-scripts.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");
const DEMO = process.env.COLLIE_DEMO_DIR ? path.resolve(process.env.COLLIE_DEMO_DIR) : path.join(ROOT, "docs", "demo");

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".webp": "image/webp",
  ".json": "application/json",
};

let server;
let baseUrl;
let browser;

before(async () => {
  const pwPath = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(pwPath, "COLLIE_TEST_PLAYWRIGHT must be set");
  const require = createRequire(import.meta.url);
  const { chromium } = require(pwPath);

  server = http.createServer((req, res) => {
    const clean = (req.url || "/").split("?")[0];
    let fp = path.join(DEMO, clean === "/" ? "index.html" : clean);
    if (!fs.existsSync(fp) || fs.statSync(fp).isDirectory()) fp = path.join(DEMO, "index.html");
    res.writeHead(200, { "Content-Type": MIME[path.extname(fp)] || "application/octet-stream" });
    if (path.basename(fp) === "index.html") res.end(pageWithScripts(DEMO));
    else fs.createReadStream(fp).pipe(res);
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  baseUrl = `http://127.0.0.1:${server.address().port}`;
  browser = await chromium.launch({ headless: true });
});

after(async () => {
  if (browser) await browser.close();
  if (server) server.close();
});

async function openPage(t, { width, height, mobile = true, lang = "zh", theme = "light", query = "?ha=update&clean#/duomu", customHA = null, initFn = null }) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
  });
  t.after(() => context.close());
  const page = await context.newPage();
  await page.addInitScript(({ lang: l, theme: th }) => {
    localStorage.setItem("duomu.lang", l);
    localStorage.setItem("duomu.theme", th);
  }, { lang, theme });
  if (initFn) await page.addInitScript(initFn);
  await page.goto(`${baseUrl}/${query}`, { waitUntil: "networkidle" });
  await appStarted(page);
  if (customHA) {
    await page.evaluate((patch) => {
      const origFetch = window.fetch;
      window.fetch = async function (input, init) {
        const res = await origFetch.apply(this, arguments);
        const url = typeof input === "string" ? input : input?.url || "";
        if (url.includes("/api/ha/status")) {
          const data = await res.clone().json();
          const merged = { ...data, ...patch };
          if (patch.primary) merged.primary = { ...(data.primary || {}), ...patch.primary };
          if (patch.warm) merged.warm = patch.warm;
          if (patch.machines) merged.machines = patch.machines;
          return new Response(JSON.stringify(merged), { status: 200, headers: { "Content-Type": "application/json" } });
        }
        return res;
      };
    }, customHA);
  }
  await page.waitForTimeout(220);
  return { context, page };
}

// The bottom sheet slides up 24px as it opens. On a busy runner that ends late, so a
// fixed wait can look at it halfway.
async function popAtRest(page) {
  await page.waitForFunction(() => new Promise((resolve) => {
    const pop = document.getElementById("ha-pop");
    const place = () => { const r = pop.getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom].join(); };
    let last = "", still = 0;
    const look = () => {
      const now = place();
      still = now === last && !pop.getAnimations().length ? still + 1 : 0;
      last = now;
      if (still >= 5) resolve(true);
      else requestAnimationFrame(look);
    };
    look();
  }));
}

async function resize(page, viewport) {
  await page.setViewportSize(viewport);
  await popAtRest(page);
}

async function openNavDevicesPop(page) {
  const nav = page.locator("#nav-devices");
  if (!(await nav.isVisible())) {
    const toggle = page.locator(".sidebar-toggle:visible, .back:visible").first();
    if (await toggle.count()) {
      await toggle.click();
      await page.waitForTimeout(160);
    }
  }
  if (await nav.isVisible()) await nav.click();
  else await page.evaluate(() => document.querySelector("#nav-devices")?.click());
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  await page.locator("#ha-pop .ha-pop-sec").first().waitFor({ state: "visible" });
  await popAtRest(page);
}

async function inspectPop(page) {
  return page.evaluate(() => {
    const pop = document.getElementById("ha-pop");
    const scrim = document.getElementById("ha-pop-scrim");
    const handle = pop.querySelector(".ha-pop-handle");
    const head = pop.querySelector(".ha-pop-mobile-head");
    const body = document.getElementById("ha-pop-body");
    const foot = document.getElementById("ha-pop-foot");
    const pr = pop.getBoundingClientRect();
    const fr = foot.getBoundingClientRect();
    const scs = getComputedStyle(scrim);
    const pcs = getComputedStyle(pop);
    const vh = window.innerHeight;
    const vw = window.innerWidth;
    const hitOf = (el) => {
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
      const topInset = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.top) || 0) : 0;
      const botInset = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.bottom) || 0) : 0;
      const hitTop = Math.max(0, r.top + topInset);
      const hitBot = Math.min(vh, r.bottom - botInset);
      return { visH: Math.round(r.height), hitH: Math.round(Math.max(r.height, ah)), unclippedHitH: Math.round(hitBot - hitTop) };
    };
    const buttons = [...pop.querySelectorAll("button.btn, .ha-pop-link")].filter((el) => el.getClientRects().length).map((el) => ({
      text: el.textContent.trim(),
      ...hitOf(el),
    }));
    return {
      open: pop.open,
      hidden: pop.hidden,
      isModal: pop.matches(":modal"),
      handleVisible: Boolean(handle && handle.offsetHeight > 0),
      headVisible: Boolean(head && head.offsetHeight > 0),
      scrimHidden: scrim.hidden,
      scrimBg: scs.backgroundColor,
      scrimBlur: scs.backdropFilter,
      rect: { left: Math.round(pr.left), right: Math.round(pr.right), top: Math.round(pr.top), bottom: Math.round(pr.bottom), width: Math.round(pr.width), height: Math.round(pr.height) },
      footRect: { top: Math.round(fr.top), bottom: Math.round(fr.bottom), height: Math.round(fr.height) },
      inViewport: pr.left >= -1 && pr.right <= vw + 1 && pr.top >= -1 && pr.bottom <= vh + 1,
      footVisible: fr.height > 0 && fr.top >= pr.top && fr.bottom <= vh + 1,
      bottomAnchored: Math.abs(vh - pr.bottom) <= 2 && pr.width >= vw - 2,
      bodyScrollable: body.scrollHeight > body.clientHeight,
      bodyOverflowY: getComputedStyle(body).overflowY,
      popOverflowX: pop.scrollWidth > pop.clientWidth + 1,
      docOverflowX: document.documentElement.scrollWidth > vw + 1,
      borderRadius: pcs.borderRadius,
      buttons,
    };
  });
}

async function touchSwipeDown(page, { x, fromY, toY }) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y: fromY, id: 1 }] });
  for (let i = 1; i <= 8; i++) {
    const y = fromY + ((toY - fromY) * i) / 8;
    await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x, y, id: 1 }] });
    await page.waitForTimeout(14);
  }
  await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  await cdp.detach();
}

test("unfolded foldable widths (600/673/720/760) use bottom-left popover; 599 and short mobile landscape stay bottom sheet", async (t) => {
  // 1. Foldable unfolded widths -> bottom-left floating popover
  for (const vp of [
    { width: 600, height: 650 },
    { width: 673, height: 729 },
    { width: 720, height: 780 },
    { width: 760, height: 823 },
  ]) {
    const { page } = await openPage(t, { ...vp, mobile: true, query: "?ha=update&clean#/changelog" });
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => location.hash === "#/duomu");
    await page.waitForTimeout(120);

    await openNavDevicesPop(page);
    const info = await inspectPop(page);
    assert.equal(info.open, true, `${vp.width}px: popover opens`);
    assert.equal(info.isModal, false, `${vp.width}px: must be non-modal popover, not :modal sheet`);
    assert.equal(info.handleVisible, false, `${vp.width}px: must not show bottom-sheet drag handle`);
    assert.equal(info.headVisible, false, `${vp.width}px: must not show mobile sheet header`);
    assert.equal(info.bottomAnchored, false, `${vp.width}px: must not be full-width bottom-anchored drawer`);
    assert.equal(info.scrimHidden, false, `${vp.width}px: transparent click-catcher scrim active`);
    assert.equal(info.scrimBg, "rgba(0, 0, 0, 0)", `${vp.width}px: scrim must stay transparent (no dark overlay)`);
    assert.equal(info.scrimBlur, "none", `${vp.width}px: scrim must not blur background`);
    assert.equal(info.inViewport, true, `${vp.width}px: popover stays fully inside viewport (${JSON.stringify(info.rect)})`);
    assert.ok(info.rect.left >= 8 && info.rect.left <= 14, `${vp.width}px: anchored near bottom-left (left=${info.rect.left})`);
    assert.ok(info.rect.width <= 326, `${vp.width}px: compact popover width (${info.rect.width})`);
    assert.equal(info.footVisible, true, `${vp.width}px: footer stays visible`);
    assert.equal(info.popOverflowX, false, `${vp.width}px: zero popover overflow`);
    assert.equal(info.docOverflowX, false, `${vp.width}px: zero doc overflow`);
    for (const b of info.buttons) {
      assert.ok(b.visH >= 30 && b.visH <= 34, `${vp.width}px: button "${b.text}" stays compact (${b.visH}px)`);
      assert.ok(b.unclippedHitH >= 43, `${vp.width}px: button "${b.text}" unclipped touch hit >=44px (${b.unclippedHitH}px)`);
    }

    // Touch swipe-down on popover does NOT trigger bottom-sheet pull-to-dismiss
    await touchSwipeDown(page, {
      x: info.rect.left + info.rect.width / 2,
      fromY: info.rect.top + 16,
      toY: info.rect.top + 190,
    });
    await page.waitForTimeout(160);
    assert.equal(await page.evaluate(() => document.getElementById("ha-pop").open), true, `${vp.width}px: swipe-down must not dismiss floating popover`);

    // Outside click closes popover
    await page.mouse.click(vp.width - 20, 40);
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);

    // Escape closes popover
    await openNavDevicesPop(page);
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);

    // Back closes popover and stays on #/duomu
    await openNavDevicesPop(page);
    await page.evaluate(() => new Promise((done) => {
      addEventListener("popstate", () => setTimeout(done, 80), { once: true });
      history.back();
    }));
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);
    assert.equal(await page.evaluate(() => location.hash), "#/duomu", `${vp.width}px: Back closes popover without leaving page`);
  }

  // 2. 599px still uses bottom-anchored modal sheet
  {
    const { page } = await openPage(t, { width: 599, height: 844, mobile: true });
    await openNavDevicesPop(page);
    const info = await inspectPop(page);
    assert.equal(info.isModal, true, "599px: stays modal bottom sheet");
    assert.equal(info.handleVisible, true, "599px: shows drag handle");
    assert.equal(info.headVisible, true, "599px: shows mobile sheet head");
    assert.equal(info.bottomAnchored, true, "599px: anchored full-width to bottom");
    assert.equal(info.scrimHidden, true, "599px: modal uses ::backdrop, not #ha-pop-scrim");
  }

  // 3. Short coarse mobile landscape (740x360, 844x390, 932x430) stays bottom sheet (not clipped by height)
  for (const vp of [
    { width: 740, height: 360 },
    { width: 844, height: 390 },
    { width: 932, height: 430 },
  ]) {
    const { page } = await openPage(t, { ...vp, mobile: true });
    await openNavDevicesPop(page);
    const info = await inspectPop(page);
    assert.equal(info.isModal, true, `landscape ${vp.width}x${vp.height}: stays modal bottom sheet`);
    assert.equal(info.bottomAnchored, true, `landscape ${vp.width}x${vp.height}: anchored to bottom`);
    assert.equal(info.inViewport, true, `landscape ${vp.width}x${vp.height}: fits inside viewport`);
    assert.equal(info.footVisible, true, `landscape ${vp.width}x${vp.height}: footer visible`);
  }
});

test("breakpoint crossing (fold/unfold & rotate), sidebar widths/collapse, long list scroll, and Primary Hub failure alignment", async (t) => {
  // 1. Live fold/unfold (599 <-> 673) + rotate to short landscape (740x360) and back while open
  {
    const { page } = await openPage(t, { width: 599, height: 844, mobile: true, query: "?ha=update&clean#/changelog" });
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => location.hash === "#/duomu");
    await openNavDevicesPop(page);
    assert.equal((await inspectPop(page)).isModal, true, "starts modal at 599px");

    // Unfold 599 -> 673
    await resize(page, { width: 673, height: 729 });
    const unfolded = await inspectPop(page);
    assert.equal(unfolded.open, true, "599->673 keeps #ha-pop open");
    assert.equal(unfolded.isModal, false, "599->673 switches to non-modal popover");
    assert.equal(unfolded.handleVisible, false, "599->673 hides drag handle");
    assert.equal(unfolded.scrimBg, "rgba(0, 0, 0, 0)", "599->673 leaves no dark scrim");
    assert.equal(unfolded.inViewport, true, "599->673 stays in viewport");

    // Rotate 673x729 -> 740x360 (short landscape)
    await resize(page, { width: 740, height: 360 });
    const land = await inspectPop(page);
    assert.equal(land.open, true, "673x729->740x360 keeps #ha-pop open");
    assert.equal(land.isModal, true, "740x360 switches to modal sheet");
    assert.equal(land.inViewport, true, "740x360 fits viewport");

    // Rotate back 740x360 -> 673x729
    await resize(page, { width: 673, height: 729 });
    const backPop = await inspectPop(page);
    assert.equal(backPop.open, true, "740x360->673x729 keeps #ha-pop open");
    assert.equal(backPop.isModal, false, "740x360->673x729 switches back to popover");

    // Fold 673 -> 599 and back to 673, then verify Back still closes #ha-pop without leaving page
    await resize(page, { width: 599, height: 844 });
    assert.equal((await inspectPop(page)).isModal, true, "673->599 switches back to modal sheet");
    await resize(page, { width: 673, height: 729 });
    assert.equal((await inspectPop(page)).isModal, false, "599->673 switches to popover again");

    await page.evaluate(() => new Promise((done) => {
      addEventListener("popstate", () => setTimeout(done, 80), { once: true });
      history.back();
    }));
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);
    assert.equal(await page.evaluate(() => location.hash), "#/duomu", "Back after multiple crossings closes popover and stays on page");
  }

  // 2. Long machine list scrolls inside #ha-pop-body with sticky footer + narrowest/widest sidebar + collapsed sidebar
  {
    const manyMachines = Array.from({ length: 14 }, (_, i) => ({
      id: `node-${i + 1}`,
      name: `worker-node-${String(i + 1).padStart(2, "0")}`,
      os: i % 2 ? "darwin/arm64" : "linux/amd64",
      online: i !== 3,
      latency_ms: i === 3 ? 0 : 20 + i * 17,
      is_router: i === 1,
      version: "v0.2.41",
    }));
    const { page } = await openPage(t, { width: 673, height: 729, mobile: true, customHA: { machines: manyMachines } });

    // Narrowest & widest sidebar
    for (const sideW of ["222px", "360px"]) {
      await page.evaluate((w) => document.documentElement.style.setProperty("--compact-side-w", w), sideW);
      await page.waitForTimeout(100);
      await openNavDevicesPop(page);
      const info = await inspectPop(page);
      assert.equal(info.isModal, false, `sidebar ${sideW}: popover non-modal`);
      assert.equal(info.inViewport, true, `sidebar ${sideW}: popover in viewport`);
      assert.equal(info.bodyScrollable, true, `sidebar ${sideW}: long list scrolls inside #ha-pop-body`);
      assert.equal(info.footVisible, true, `sidebar ${sideW}: footer (version/Connect/Update All) stays visible`);
      assert.equal(await page.locator('#ha-pop-foot [data-ha-act="update-all"]').isVisible(), true, `sidebar ${sideW}: Update All visible in footer`);
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => !document.getElementById("ha-pop").open);
    }

    // Collapsed sidebar: open via #dev-top-alert [data-ha-act="open-pop"] in switching state on #/devices/connect
    const { page: pCol } = await openPage(t, {
      width: 673,
      height: 729,
      mobile: true,
      query: "?ha=update&clean#/devices/connect",
      customHA: { sys: "switching", failover: { action: "drill", step: 2, to_name: "standby-east" } },
    });
    await pCol.evaluate(() => {
      const btn = document.querySelector('#ha-connect-card [data-ha-act="health-check"]');
      if (btn) btn.click();
    });
    const alreadyCollapsed = await pCol.evaluate(() => document.getElementById("app").classList.contains("sidebar-collapsed"));
    if (!alreadyCollapsed) {
      await pCol.locator(".sidebar-toggle:visible").first().click();
      await pCol.waitForFunction(() => document.getElementById("app").classList.contains("sidebar-collapsed"));
    }
    const openBtn = pCol.locator('#dev-top-alert [data-ha-act="open-pop"]:visible').first();
    await openBtn.waitFor({ state: "visible", timeout: 5000 });
    await openBtn.click();
    await pCol.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    const colInfo = await inspectPop(pCol);
    assert.equal(colInfo.isModal, false, "collapsed sidebar: popover non-modal");
    assert.equal(colInfo.inViewport, true, "collapsed sidebar: popover in viewport");
    await pCol.mouse.click(640, 60);
    await pCol.waitForFunction(() => !document.getElementById("ha-pop").open);
  }

  // 3. Primary Hub upgrade failure state: right-side "失败 / 重试" aligns vertically with Primary Hub name
  for (const vp of [{ width: 390, height: 844 }, { width: 673, height: 729 }]) {
    const { page } = await openPage(t, {
      ...vp,
      mobile: true,
      lang: "zh",
      theme: "dark",
      query: "?ha=update&clean#/duomu",
    });
    await page.evaluate(() => { window.__duomuDemoUpdateFail = new Set([""]); });
    await openNavDevicesPop(page);
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.locator('#ha-pop [data-pop-primary] [data-ha-act="retry-one"]').waitFor({ state: "visible", timeout: 7000 });
    await page.waitForTimeout(150);
    const align = await page.evaluate(() => {
      const row = document.querySelector("#ha-pop [data-pop-primary]");
      const name = row.querySelector(".ha-pop-hub-title b").getBoundingClientRect();
      const right = row.querySelector(".ha-pop-hub-r").getBoundingClientRect();
      const status = row.querySelector(".ha-pop-hub-r .ha-upd-st").getBoundingClientRect();
      const retry = row.querySelector(".ha-pop-hub-r button.btn").getBoundingClientRect();
      const secHead = document.querySelector("#ha-pop-sec-primary .ha-pop-sec-head").getBoundingClientRect();
      return {
        nameMidY: +(name.top + name.height / 2).toFixed(2),
        statusMidY: +(status.top + status.height / 2).toFixed(2),
        retryMidY: +(retry.top + retry.height / 2).toFixed(2),
        rightTop: +right.top.toFixed(2),
        secHeadBottom: +secHead.bottom.toFixed(2),
        popOverflowX: document.getElementById("ha-pop").scrollWidth > document.getElementById("ha-pop").clientWidth + 1,
      };
    });
    assert.equal(align.popOverflowX, false, `failed Hub ${vp.width}px: zero overflow`);
    assert.ok(
      Math.abs(align.statusMidY - align.nameMidY) <= 1.5,
      `failed Hub ${vp.width}px: status midY (${align.statusMidY}) aligns with primary name midY (${align.nameMidY})`
    );
    assert.ok(
      Math.abs(align.retryMidY - align.nameMidY) <= 1.5,
      `failed Hub ${vp.width}px: retry btn midY (${align.retryMidY}) aligns with primary name midY (${align.nameMidY})`
    );
    assert.ok(
      align.rightTop >= align.secHeadBottom - 1,
      `failed Hub ${vp.width}px: retry button (${align.rightTop}) must not collide with section header (${align.secHeadBottom})`
    );
  }
});

test("secondary modal dialog above #ha-pop stays on top across fold/unfold/rotate and Back closes strictly top-down", async (t) => {
  const hitTopDialogId = (page, sel) => page.evaluate((s) => {
    const el = document.querySelector(s);
    if (!el) return { visible: false, hitId: "" };
    const r = el.getBoundingClientRect();
    const cx = Math.round(r.left + r.width / 2);
    const cy = Math.round(r.top + r.height / 2);
    const hit = document.elementFromPoint(cx, cy);
    const hitDlg = hit?.closest("dialog");
    return {
      visible: r.width > 0 && r.height > 0,
      hitId: hitDlg?.id || hit?.id || "",
      askOpen: Boolean(el.open),
      popOpen: Boolean(document.getElementById("ha-pop")?.open),
      popModal: Boolean(document.getElementById("ha-pop")?.matches(":modal")),
    };
  }, sel);

  const goBack = (page) => page.evaluate(() => new Promise((done) => {
    addEventListener("popstate", () => setTimeout(done, 100), { once: true });
    history.back();
  }));

  // 1. Fold (673 -> 599) while #ask (from "演练切主") is open on top of floating #ha-pop
  {
    const { page } = await openPage(t, { width: 673, height: 729, mobile: true, query: "?ha=update&clean#/changelog" });
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => location.hash === "#/duomu");
    await openNavDevicesPop(page);
    assert.equal((await inspectPop(page)).isModal, false, "starts as floating popover at 673px");

    await page.locator("#ha-pop-more").click();
    await page.locator('#ha-pop-menu [data-ha-act="ask-drill"]').click();
    await page.locator("#ask[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(120);
    assert.equal((await hitTopDialogId(page, "#ask")).hitId, "ask", "#ask sits on top before folding");

    // Fold 673 -> 599 while #ask is open
    await resize(page, { width: 599, height: 844 });
    const foldedWithAsk = await hitTopDialogId(page, "#ask");
    assert.equal(foldedWithAsk.askOpen, true, "fold 673->599: #ask stays open");
    assert.equal(foldedWithAsk.hitId, "ask", `fold 673->599: #ask must stay visually above #ha-pop (got hitId=${foldedWithAsk.hitId})`);
    assert.equal(foldedWithAsk.popModal, false, "fold 673->599: #ha-pop defers modal switch while #ask is open");

    // Back #1 closes #ask and promotes #ha-pop to modal bottom sheet
    await goBack(page);
    await page.waitForFunction(() => !document.getElementById("ask")?.open);
    await page.waitForTimeout(160);
    const afterBack1 = await inspectPop(page);
    assert.equal(afterBack1.open, true, "fold Back #1: #ha-pop stays open");
    assert.equal(afterBack1.isModal, true, "fold Back #1: #ha-pop promotes to modal bottom sheet once #ask closes");
    assert.equal(afterBack1.scrimHidden, true, "fold Back #1: modal bottom sheet hides #ha-pop-scrim");
    assert.equal(await page.evaluate(() => location.hash), "#/duomu", "fold Back #1: stays on #/duomu");

    // Back #2 closes #ha-pop and stays on #/duomu
    await goBack(page);
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);
    assert.equal(await page.evaluate(() => location.hash), "#/duomu", "fold Back #2: closes #ha-pop and stays on #/duomu");
  }

  // 2. Unfold (599 -> 673) while #ask (from "演练切主") is open on top of modal #ha-pop
  {
    const { page } = await openPage(t, { width: 599, height: 844, mobile: true, query: "?ha=update&clean#/changelog" });
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => location.hash === "#/duomu");
    await openNavDevicesPop(page);
    assert.equal((await inspectPop(page)).isModal, true, "starts as modal sheet at 599px");

    await page.locator("#ha-pop-more").click();
    await page.locator('#ha-pop-menu [data-ha-act="ask-drill"]').click();
    await page.locator("#ask[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(120);

    // Unfold 599 -> 673 while #ask is open
    await resize(page, { width: 673, height: 729 });
    const unfoldedWithAsk = await hitTopDialogId(page, "#ask");
    assert.equal(unfoldedWithAsk.askOpen, true, "unfold 599->673: #ask stays open");
    assert.equal(unfoldedWithAsk.hitId, "ask", `unfold 599->673: #ask must stay visually on top (got hitId=${unfoldedWithAsk.hitId})`);
    assert.equal(unfoldedWithAsk.popModal, true, "unfold 599->673: #ha-pop defers switch while #ask is open");

    // Back #1 closes #ask and transitions #ha-pop to non-modal floating popover
    await goBack(page);
    await page.waitForFunction(() => !document.getElementById("ask")?.open);
    await page.waitForTimeout(160);
    const afterBack1 = await inspectPop(page);
    assert.equal(afterBack1.open, true, "unfold Back #1: #ha-pop stays open");
    assert.equal(afterBack1.isModal, false, "unfold Back #1: #ha-pop switches to non-modal popover once #ask closes");
    assert.equal(afterBack1.scrimHidden, false, "unfold Back #1: transparent scrim restored");

    // Back #2 closes #ha-pop and stays on #/duomu
    await goBack(page);
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);
    assert.equal(await page.evaluate(() => location.hash), "#/duomu", "unfold Back #2: closes #ha-pop and stays on #/duomu");
  }

  // 3. Rotate (673x729 -> 740x360 and 740x360 -> 673x729) with ANY secondary modal <dialog> (not hardcoded to #ask)
  {
    const { page } = await openPage(t, { width: 673, height: 729, mobile: true, query: "?ha=update&clean#/duomu" });
    await openNavDevicesPop(page);
    await page.evaluate(() => {
      const d = document.createElement("dialog");
      d.id = "test-secondary-modal";
      d.style.cssText = "width:240px;height:140px;padding:16px;";
      d.textContent = "Secondary confirm";
      document.body.appendChild(d);
      d.showModal();
    });
    await page.waitForTimeout(100);

    // Rotate 673x729 -> 740x360 (short landscape) while secondary dialog is open
    await resize(page, { width: 740, height: 360 });
    const rot1 = await hitTopDialogId(page, "#test-secondary-modal");
    assert.equal(rot1.hitId, "test-secondary-modal", `rotate to landscape: secondary dialog stays on top (got ${rot1.hitId})`);
    assert.equal(rot1.popModal, false, "rotate to landscape: #ha-pop defers modal switch while secondary dialog is open");

    // Closing secondary dialog flushes #ha-pop to landscape modal bottom sheet
    await page.evaluate(() => document.getElementById("test-secondary-modal").close());
    await page.waitForTimeout(160);
    assert.equal((await inspectPop(page)).isModal, true, "after secondary closes in landscape: #ha-pop becomes modal sheet");

    // Reopen secondary dialog in landscape, rotate back to 673x729, close -> flushes back to popover
    await page.evaluate(() => document.getElementById("test-secondary-modal").showModal());
    await resize(page, { width: 673, height: 729 });
    const rot2 = await hitTopDialogId(page, "#test-secondary-modal");
    assert.equal(rot2.hitId, "test-secondary-modal", `rotate back to portrait: secondary dialog stays on top (got ${rot2.hitId})`);
    assert.equal(rot2.popModal, true, "rotate back to portrait: #ha-pop defers switch while secondary dialog is open");

    await page.evaluate(() => document.getElementById("test-secondary-modal").close());
    await page.waitForTimeout(160);
    const finalPop = await inspectPop(page);
    assert.equal(finalPop.open, true, "after secondary closes in portrait: #ha-pop stays open");
    assert.equal(finalPop.isModal, false, "after secondary closes in portrait: #ha-pop switches back to floating popover");
  }
});
