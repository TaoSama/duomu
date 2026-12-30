// Deterministic regression tests + opt-in CDP geometry/hit-test checks for the 9 UI overlap fixes.
// node --test scripts/test/topic-card-ui-overlaps.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, existsSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";
import { readAppSource } from "./app-source.cjs";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const demoDir = fileURLToPath(new URL("../../docs/demo", import.meta.url));
const app = readAppSource();
const cdpEndpoint = process.env.COLLIE_TEST_CDP;

function appSection(start, end) {
  const from = app.indexOf(start), to = app.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to > from, `missing section: ${start}`);
  return app.slice(from, to);
}

test("#1 & #2: topic wash CSS clears #super-working, aligns narrow avatar, and spaces untagged siblings", () => {
  const topicsCSS = readWeb("app-topics.css");
  const compactCSS = readWeb("app-compact-layout.css");
  assert.match(
    topicsCSS,
    /\.topics-on:not\(\.ptx-nowash\)\s+#super-working\[data-after-topic\]\s*\{[^}]*margin-top:\s*4px/,
  );
  assert.match(
    topicsCSS,
    /\.topics-on:not\(\.ptx-nowash\)\s+#super-thread\s*>\s*\[data-pt-end\]\s*\+\s*:is\(\.event,\s*\.needs,\s*\.say\.cont,\s*\.super-unread-separator\)\s*\{[^}]*margin-top:\s*22px/,
  );
  assert.match(compactCSS, /#v-duomu\s+:is\(\.crew,\s*#super-thread,\s*#super-working\)\s*\{[^}]*padding-inline:\s*var\(--chat-gutter\)/);
});

test("#3: settings sticky .set-actions keeps #auto-body bottom padding at 0 while preserving card spacing", () => {
  const taskPanelCSS = readWeb("app-task-panel.css");
  const settingsCSS = readWeb("app-settings.css");
  assert.doesNotMatch(taskPanelCSS, /#auto-body:has\(#leader-mode-settings\)\s*\{/);
  assert.match(taskPanelCSS, /#auto-body:has\(#leader-mode-settings\):not\(:has\(\.set-actions\)\)\s*\{/);
  assert.match(settingsCSS, /\.auto-body:has\(\.set-actions\)\s*\{\s*padding-bottom:\s*0;\s*\}/);
  assert.match(settingsCSS, /\.auto-body\s*>\s*\.settings:has\(\.set-actions\)\s*\{[^}]*padding-bottom:\s*max\(14px,\s*env\(safe-area-inset-bottom\)\)/);
});

test("#4, #5, #6, #9: task dock computes popover bounds, --duomu-head-h, --update-bar-h, and landscape overlay caps", () => {
  function element(rect = {}) {
    const attrs = new Map(), style = new Map();
    return {
      attrs, style, hidden: false, classList: { toggle() {} },
      getBoundingClientRect: () => rect,
      setAttribute: (k, v) => attrs.set(k, String(v)),
      removeAttribute: (k) => attrs.delete(k),
      toggleAttribute(k, on) { if (on) attrs.set(k, ""); else attrs.delete(k); },
      addEventListener() {}, focus() {},
    };
  }
  let headRect = { height: 61, bottom: 61 }, chatTop = 100, composerTop = 740, inputBoxTop = 820;
  let ptxBar = { hidden: false, getBoundingClientRect: () => ({ top: 746, height: 28 }) };
  let pendingWrap = { hidden: false, getBoundingClientRect: () => ({ top: 782, height: 32 }) };
  let updateBar = null, decH = 0, resizeCb = null;
  const decidedEl = { hidden: true, getBoundingClientRect: () => ({ height: decH }) };
  const mutationCbs = [];
  const rootProps = new Map(), observed = new Set();
  const panel = element();
  panel.offsetTop = 40;
  panel.offsetParent = { clientTop: 0, getBoundingClientRect: () => ({ top: 40 }) };
  const nodes = {
    "#v-duomu": element({ width: 1140, right: 1440, bottom: 960 }),
    "#v-duomu > .chatbg": { getBoundingClientRect: () => ({ top: chatTop }) },
    ".d-head": { getBoundingClientRect: () => headRect },
    "#task-panel": panel, "#task-dock-handle": element(), "#task-btn": element(),
    "#task-dock-restore": element(),
    "#super-composer": { ...element(), getBoundingClientRect: () => ({ top: composerTop }) },
    ".cbox": { getBoundingClientRect: () => ({ top: inputBoxTop }) },
  };
  const layout = nodes["#v-duomu"].style, form = nodes["#super-composer"].style;
  for (const style of [layout, form]) style.setProperty = (k, v) => style.set(k, v);
  const shared = {
    ...withMainChatStubs(),
    $: (s) => s === "#ptx-bar" ? ptxBar : s === "#pending-wrap" ? pendingWrap : nodes[s],
    ico: () => "", narrow: () => false, narrowMQ: { addEventListener() {} },
    view: "collie", taskAuthenticated: true,
    store: { get: (_, fallback) => fallback, set() {} },
    dismissTaskPanel() { panel.hidden = true; },
  };
  const bodyClasses = new Set();
  const mod = vm.runInNewContext(readWeb("app-task-dock.js"), {
    duomuApp: { register: (fn) => fn(shared) },
    innerWidth: 1440,
    document: {
      body: { classList: { toggle: (c, on) => (on ? bodyClasses.add(c) : bodyClasses.delete(c)) } },
      getElementById: (id) => id === "update-bar" ? updateBar : id === "decided" ? decidedEl : null,
      documentElement: { style: { setProperty: (k, v) => rootProps.set(k, v), removeProperty: (k) => rootProps.delete(k) } },
    },
    ResizeObserver: class {
      constructor(cb) { resizeCb = cb; }
      observe(el) { observed.add(el); }
      unobserve(el) { observed.delete(el); }
    },
    MutationObserver: class { constructor(cb) { mutationCbs.push(cb); } observe() {} },
  });
  const { value } = mod.next();
  mod.next();
  const dock = value.taskDock;

  // Initial metrics & popover vs pinned height.
  assert.equal(rootProps.get("--duomu-head-h"), "61px");
  dock.syncPanel();
  assert.equal(layout.get("--task-panel-height"), "648px");
  dock.activate("pin");
  assert.equal(layout.get("--task-panel-height"), "696px");

  // Landscape 844x390 normal: 104.5px header, ptxTop=208, pendingTop=244 -> avail 91px, lift 36px.
  headRect = { height: 104.5, bottom: 104.5 }; chatTop = 104.5;
  ptxBar = { hidden: false, getBoundingClientRect: () => ({ top: 208, height: 28 }) };
  pendingWrap = { hidden: false, getBoundingClientRect: () => ({ top: 244, height: 36 }) };
  resizeCb();
  assert.equal(rootProps.get("--duomu-head-h"), "105px");
  assert.equal(form.get("--composer-overlay-max"), "91px");
  assert.equal(form.get("--pending-list-lift"), "36px");
  assert.ok((208 - 6) - 91 >= headRect.bottom + 6);

  // Behind another page nothing in the chat is read; coming back measures it again.
  nodes["#v-duomu"].hidden = true;
  const chatHead = headRect;
  headRect = null;
  nodes[".d-head"].getBoundingClientRect = () => { if (!headRect) throw new Error("read a box in the parked chat"); return headRect; };
  resizeCb();
  assert.equal(rootProps.get("--duomu-head-h"), "105px");
  nodes["#v-duomu"].hidden = false;
  headRect = { height: 70, bottom: 70 };
  mutationCbs.at(-1)();
  assert.equal(rootProps.get("--duomu-head-h"), "70px");
  headRect = chatHead;
  resizeCb();
  assert.equal(rootProps.get("--duomu-head-h"), "105px");

  // In-flow .ptx-bar-panel expands #ptx-bar upward, but metrics stay anchored to .ptx-bar-row (no collapse loop).
  const anchorRow = { getBoundingClientRect: () => ({ top: 208, height: 28 }) };
  ptxBar = { hidden: false, getBoundingClientRect: () => ({ top: 109, height: 127 }), querySelector: (s) => s.includes(".ptx-bar-row") ? anchorRow : null };
  resizeCb();
  assert.equal(form.get("--composer-overlay-max"), "91px");
  assert.equal(form.get("--pending-list-lift"), "36px");

  // Landscape 844x390 filtered (.ptx-bar-note adds 24px): ptxTop=184 -> avail 67px, lift 60px.
  ptxBar = { hidden: false, getBoundingClientRect: () => ({ top: 184, height: 52 }) };
  resizeCb();
  assert.equal(form.get("--composer-overlay-max"), "67px");
  assert.equal(form.get("--pending-list-lift"), "60px");
  assert.ok((184 - 6) - 67 >= headRect.bottom + 6);

  // Hidden #ptx-bar resets pending-list lift to 0px and anchors overlay cap to #pending-wrap.
  ptxBar.hidden = true;
  resizeCb();
  assert.equal(form.get("--pending-list-lift"), "0px");
  assert.equal(form.get("--composer-overlay-max"), "127px");

  // Dynamic #update-bar insertion, wrap growth, removal, and #decided visibility sync.
  let ubH = 36;
  updateBar = { hidden: false, getBoundingClientRect: () => ({ height: ubH }) };
  mutationCbs[0]();
  assert.equal(rootProps.get("--update-bar-h"), "36px");
  assert.equal(observed.has(updateBar), true);
  ubH = 55.2;
  resizeCb();
  assert.equal(rootProps.get("--update-bar-h"), "56px");
  // The chat is corrected in the same task, once the new margin is in place.
  const heightAtReconcile = [];
  shared.mainChatScroll.reconcileNow = () => heightAtReconcile.push(rootProps.get("--decided-h"));
  decidedEl.hidden = false;
  decH = 43.4;
  mutationCbs[1]();
  assert.deepEqual(heightAtReconcile, ["44px"]);
  assert.equal(rootProps.get("--decided-h"), "44px");
  assert.equal(bodyClasses.has("has-decided"), true);
  assert.equal(observed.has(decidedEl), true);
  decidedEl.hidden = true;
  decH = 0;
  mutationCbs[1]();
  assert.equal(rootProps.has("--decided-h"), false);
  assert.equal(bodyClasses.has("has-decided"), false);
  const prevUb = updateBar;
  updateBar = null;
  mutationCbs[0]();
  assert.equal(rootProps.has("--update-bar-h"), false);
  assert.equal(observed.has(prevUb), false);
});

test("#5, #6, #7, #9 CSS contracts: foldable update-bar, dual-banner stagger, dynamic overlay bounds, and wrapping d-meta", () => {
  const decCSS = readWeb("app-decisions-search.css");
  const devCSS = readWeb("app-devices.css");
  const topicsCSS = readWeb("app-topics.css");
  const compactCSS = readWeb("app-compact-layout.css");
  const composerCSS = readWeb("app-composer.css");

  // #5 foldable 761-1000px #update-bar + dual-banner stagger + header margin reservation above .crew-strip.
  const foldableBlock = devCSS.slice(devCSS.indexOf("@media (min-width: 761px) and (max-width: 1000px)"));
  assert.match(foldableBlock, /body\.view-duomu\s*>\s*#update-bar\s*\{[^}]*var\(--duomu-head-h,\s*64px\)\s*\+\s*8px/);
  assert.match(decCSS, /body\.has-update\.view-duomu\s+\.main\s*>\s*\.decided\s*\{[^}]*var\(--update-bar-h,\s*48px\)\s*\+\s*16px/);
  assert.match(decCSS, /body\.has-update\s+#v-duomu\s*>\s*\.d-head\s*\{[^}]*margin-bottom:\s*calc\(var\(--update-bar-h,\s*48px\)\s*\+\s*16px\)/);
  assert.match(decCSS, /body\.has-decided\s+#v-duomu\s*>\s*\.d-head\s*\{[^}]*margin-bottom:\s*calc\(var\(--decided-h,\s*48px\)\s*\+\s*16px\)/);
  assert.match(decCSS, /body\.has-update\.has-decided\s+#v-duomu\s*>\s*\.d-head\s*\{[^}]*margin-bottom:\s*calc\(var\(--update-bar-h,\s*48px\)\s*\+\s*var\(--decided-h,\s*48px\)\s*\+\s*24px\)/);
  // Never use a page-shell :has(#decided) selector; state lives in body.has-decided.
  assert.doesNotMatch(decCSS, /#decided:not\(\[hidden\]\)[^]*?\.d-head\s*\{[^}]*--decided-h/);

  // #6 & #9 topic panel expands in-flow with dynamic --composer-overlay-max; pending-list lifts over #ptx-bar.
  assert.match(topicsCSS, /\.ptx-bar\s*\{[^}]*position:\s*relative/);
  assert.match(topicsCSS, /\.ptx-bar-panel\s*\{[^}]*margin-bottom:\s*8px;[^}]*max-height:\s*min\(300px,\s*calc\(var\(--vh,\s*100vh\)\s*\*\s*\.46\),\s*var\(--composer-overlay-max,\s*46vh\)\)/);
  assert.doesNotMatch(topicsCSS, /\.ptx-bar-panel\s*\{[^}]*position:\s*absolute/);
  assert.match(composerCSS, /\.pending-list\s*\{[^}]*max-height:\s*min\(172px,\s*36vh,\s*var\(--composer-overlay-max,\s*36vh\)\)/);
  assert.match(composerCSS, /#super-composer:has\(#ptx-bar:not\(\[hidden\]\)\)\s+#pending-list\s*\{[^}]*var\(--pending-list-lift,\s*36px\)\s*\+\s*6px/);

  // #7 foldable #v-duomu .d-meta wraps without truncation; phone <=760px hides redundant model and wraps safely.
  const foldableMetaBlock = compactCSS.slice(0, compactCSS.indexOf("@media (max-width: 760px)"));
  assert.match(foldableMetaBlock, /#v-duomu\s+\.d-meta\s*\{[^}]*flex-wrap:\s*wrap;[^}]*gap:\s*0 8px/);
  const mobileTopbarCSS = readWeb("app-mobile-topbar.css");
  assert.match(mobileTopbarCSS, /#v-duomu\s+\.d-meta\s*\{[^}]*flex-wrap:\s*wrap/);
});

test("#8: renderPendingBar marks .multi-bucket only when all 3 states coexist and CSS compresses only the bar on <=440px", () => {
  const classes = new Set();
  const makeEl = () => ({
    hidden: false, innerHTML: "",
    classList: {
      toggle(c, on) { if (on) classes.add(c); else classes.delete(c); },
      remove(...cs) { for (const c of cs) classes.delete(c); },
    },
    querySelector: () => null,
  });
  const wrap = makeEl(), bar = makeEl(), list = makeEl();
  const els = new Map([["#pending-wrap", wrap], ["#pending-bar", bar], ["#pending-list", list]]);
  let pending = [], pinned = [], agents = [];
  const ctx = vm.createContext({
    $: (id) => els.get(id),
    activePending: () => pending, activePinned: () => pinned,
    state: { get agents() { return agents; } },
    pendingOpen: false, pendingBarSig: "", pendingListSig: "",
    title: (a) => a.name, machineName: (n) => n, KIND_LABEL: { claude: "Claude" },
    esc: String, sepTime: String, pinDisplaySummary: (p) => p.summary,
    ICON_PIN: "", ICON_X: "", updateSuperJump() {},
    trackOverlay() {}, untrackOverlay() {},
  });
  vm.runInContext(appSection("  function panePrompts(", "  async function dismissPending("), ctx);

  pending = [{ id: "e1", summary: "Confirm scope", at: "12:00" }];
  pinned = [{ id: "e2", summary: "Pinned note", at: "12:01" }];
  ctx.renderPendingBar();
  assert.equal(classes.has("multi-bucket"), false);

  agents = [{ pane_id: "w1:p1", name: "fix-flaky", kind: "claude", machine: "hub", status: "blocked" }];
  ctx.renderPendingBar();
  assert.equal(classes.has("multi-bucket"), true);

  pending = []; pinned = []; agents = [];
  ctx.renderPendingBar();
  assert.equal(classes.has("multi-bucket"), false);

  const composerCSS = readWeb("app-composer.css");
  assert.match(composerCSS, /@media\s*\(max-width:\s*440px\)\s*\{[\s\S]*\.pending-wrap\.multi-bucket\s+\.pending-main\s+:is\(\.pending-sep,\s*\.pending-sum\)\s*\{\s*display:\s*none;\s*\}/);
  assert.match(composerCSS, /\.pending-wrap\.multi-bucket\s+\.pending-label\s*\{\s*flex:\s*1 1 auto;\s*\}/);
});

test("CDP browser check: 820px/390px dual banners and 844x390 overlays never occlude header or usage trigger", { skip: !cdpEndpoint }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(cdpEndpoint, { noDefaults: true });
  t.after(() => browser.close());
  const origDemoJs = readFileSync(path.join(demoDir, "demo.js"), "utf8");
  const patch = `;(() => {
    const f = window.fetch.bind(window), iso = (m) => new Date(Date.now() - m * 60e3).toISOString();
    const entries = [
      { id: "e1", role: "user", at: iso(12), topic: "Topic A", text: "Check overlap" },
      { id: "e2", role: "collie", at: iso(10), topic: "Topic A", text: "Pick one", options: ["Yes", "No"] },
      { id: "e3", role: "event", at: iso(2), topic: "Topic B", tone: "done", text: "worker done" },
    ];
    const topics = [
      { name: "Topic A", color: 2, state: "pending", count: 2, latest: iso(10) },
      { name: "Topic B", color: 1, state: "doing", count: 1, latest: iso(2) },
    ];
    const slots = [{ id: "u", label: "Usage", state: "ready", status: { items: [{ id: "g", brand: "gemini", label: "Gemini", value: "96%", tone: "ok" }], mobile: "Gemini 96%" }, detail: { title: "Usage", sections: [] } }];
    const p = (d) => ({ ...d, topics, entries, router: { ...(d.router || {}), status: "working", human_turn: true, effort: "medium", context: 26 }, pending: [{ id: "e2", at: iso(10), summary: "Pick one", options: ["Yes", "No"] }], pinned: [{ id: "e1", at: iso(12), summary: "Check overlap" }] });
    const oe = window.EventSource?.prototype?.emit;
    if (oe) window.EventSource.prototype.emit = function(tp, d) { return oe.call(this, tp, tp === "super" && d ? p(d) : d); };
    window.fetch = async (u, i) => {
      const url = (typeof u === "string" ? u : u?.url || "").replace(/^https?:\\/\\/[^/]+/, "").split("?")[0];
      if (url === "/api/ext/header-status") return new Response(JSON.stringify({ slots }), { status: 200, headers: { "Content-Type": "application/json" } });
      const r = await f(u, i);
      return url === "/api/super" ? new Response(JSON.stringify(p(await r.json())), { status: 200, headers: { "Content-Type": "application/json" } }) : r;
    };
  })();`;
  const MIME = { ".html": "text/html; charset=utf-8", ".js": "application/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".json": "application/json" };
  async function open(w, h) {
    const ctx = await browser.newContext({ viewport: { width: w, height: h }, isMobile: true, hasTouch: true, deviceScaleFactor: 2, serviceWorkers: "block", reducedMotion: "reduce" });
    await ctx.addInitScript(() => {
      if (window === window.top && location.origin !== "null") localStorage.setItem("duomu.crewStrip.mobile", "true");
    });
    await ctx.route("http://collie-test.local/**", (route) => {
      const rel = new URL(route.request().url()).pathname === "/" ? "/index.html" : new URL(route.request().url()).pathname;
      if (rel === "/demo.js") return route.fulfill({ status: 200, contentType: MIME[".js"], body: origDemoJs + patch });
      const full = path.join(demoDir, rel);
      if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) return route.fulfill({ status: 404 });
      return route.fulfill({ status: 200, contentType: MIME[path.extname(full)] || "application/octet-stream", body: readFileSync(full) });
    });
    const page = await ctx.newPage();
    await page.goto("http://collie-test.local/#/duomu", { waitUntil: "networkidle" });
    await page.waitForSelector("#duomu-hdr-slots:not([hidden])");
    return { ctx, page };
  }
  await t.test("820px/710px/390px single, dual, and triple-wrapped banners never occlude header, alert bar or crew-strip", async () => {
    for (const [w, h] of [[820, 900], [710, 844], [390, 844]]) {
    const { ctx, page } = await open(w, h);
    try {
      const checkBanners = () => page.evaluate(() => {
        const mob5 = document.body.classList.contains("mob-5tab");
        const hd = document.querySelector("#v-duomu > .d-head").getBoundingClientRect();
        const ubEl = document.querySelector("#update-bar");
        const dcEl = document.querySelector("#decided");
        const raEl = document.querySelector("#resource-alert-bar");
        const ub = ubEl && !ubEl.hidden ? ubEl.getBoundingClientRect() : null;
        const dc = dcEl && !dcEl.hidden ? dcEl.getBoundingClientRect() : null;
        const ra = raEl && !raEl.hidden ? raEl.getBoundingClientRect() : null;
        const crewStrip = document.querySelector("#v-duomu .crew-strip").getBoundingClientRect();
        const links = [...document.querySelectorAll("#v-duomu .crew a.chip")].filter((el) => {
          const r = el.getBoundingClientRect();
          return r.width > 0 && r.height > 0 && r.right > 0 && r.left < innerWidth;
        });
        const hits = links.map((el) => {
          const r = el.getBoundingClientRect();
          const cx = Math.min(Math.max(r.left + r.width / 2, 1), innerWidth - 1);
          const hit = document.elementFromPoint(cx, r.top + r.height / 2);
          return !!hit && (hit === el || el.contains(hit));
        });
        const alertHit = ra ? (() => {
          const hit = document.elementFromPoint(Math.min(ra.left + ra.width / 2, innerWidth - 1), ra.top + ra.height / 2);
          return !!hit && (hit === raEl || raEl.contains(hit));
        })() : null;
        const lowestBanner = Math.max(mob5 ? 0 : (ub?.bottom ?? 0), dc?.bottom ?? 0);
        const firstFlow = ra ? ra.top : crewStrip.top;
        return {
          mob5,
          ubTop: ub ? ub.top : null,
          hdBelowUb: ub ? hd.top - ub.bottom : null,
          ubGap: ub ? ub.top - hd.bottom : null,
          dcHeadGap: dc ? dc.top - hd.bottom : null,
          dcUbGap: ub && dc ? dc.top - ub.bottom : null,
          crewGap: crewStrip.top - lowestBanner,
          flowGap: lowestBanner ? firstFlow - lowestBanner : firstFlow - hd.bottom,
          crewBelowRa: ra ? crewStrip.top - ra.bottom : null,
          alertHit,
          linkCount: links.length,
          allCrewLinksHit: links.length > 0 && hits.every(Boolean),
        };
      });
      const settle = async () => {
        await page.waitForTimeout(60);
        await page.evaluate(() => Promise.all(
          [...document.querySelectorAll("#update-bar, #decided")].flatMap((el) => el.getAnimations().map((a) => a.finished.catch(() => {}))),
        ));
        await page.waitForTimeout(40);
      };
      await page.evaluate(() => {
        const ub = document.createElement("button");
        ub.id = "update-bar"; ub.type = "button"; ub.textContent = "A new version of Duomu is available. Click to reload";
        document.body.append(ub);
        document.body.classList.add("has-update");
      });
      await settle();
      const rUb = await checkBanners();
      if (rUb.mob5) {
        assert.ok(rUb.ubTop === 0 && rUb.hdBelowUb >= -1 && rUb.hdBelowUb <= 1 && rUb.flowGap >= 0 && rUb.allCrewLinksHit, `${w}x${h} update-only: ${JSON.stringify(rUb)}`);
      } else {
        assert.ok(rUb.ubGap >= 6 && rUb.crewGap >= 4 && rUb.allCrewLinksHit, `${w}x${h} update-only: ${JSON.stringify(rUb)}`);
      }
      await page.evaluate(() => {
        const d = document.querySelector("#decided");
        d.querySelector(".t").textContent = "Decision handled on another device";
        d.hidden = false;
      });
      await settle();
      const rBoth = await checkBanners();
      if (rBoth.mob5) {
        assert.ok(rBoth.ubTop === 0 && rBoth.hdBelowUb >= -1 && rBoth.hdBelowUb <= 1 && rBoth.dcHeadGap >= 6 && rBoth.crewGap >= 4 && rBoth.allCrewLinksHit, `${w}x${h} dual: ${JSON.stringify(rBoth)}`);
      } else {
        assert.ok(rBoth.ubGap >= 6 && rBoth.dcUbGap >= 6 && rBoth.crewGap >= 4 && rBoth.allCrewLinksHit, `${w}x${h} dual: ${JSON.stringify(rBoth)}`);
      }
      // Three banners (#update-bar + #decided + #resource-alert-bar) with wrapped multi-line copy.
      await page.evaluate(() => {
        const ub = document.querySelector("#update-bar");
        ub.textContent = "A new version of Duomu is available. Click to reload now to get the latest fixes and improvements across all devices";
        const d = document.querySelector("#decided");
        d.querySelector(".t").textContent = "Decision handled on another device · Very long task title that wraps across multiple lines cleanly";
        const ra = document.querySelector("#resource-alert-bar");
        ra.innerHTML = `<div class="ta-row" data-sev="warn"><div class="ta-main"><div class="ta-text"><span class="ta-title">mac-studio memory 92%</span></div></div></div>`;
        ra.hidden = false;
      });
      await settle();
      const rTriple = await checkBanners();
      if (rTriple.mob5) {
        assert.ok(rTriple.ubTop === 0 && rTriple.dcHeadGap >= 6 && rTriple.flowGap >= 4 && rTriple.crewBelowRa >= -0.5 && rTriple.alertHit && rTriple.allCrewLinksHit, `${w}x${h} triple-wrap: ${JSON.stringify(rTriple)}`);
      } else {
        assert.ok(rTriple.ubGap >= 6 && rTriple.dcUbGap >= 6 && rTriple.flowGap >= 4 && rTriple.crewBelowRa >= -0.5 && rTriple.alertHit && rTriple.allCrewLinksHit, `${w}x${h} triple-wrap: ${JSON.stringify(rTriple)}`);
      }
      await page.evaluate(() => {
        const ra = document.querySelector("#resource-alert-bar");
        ra.hidden = true; ra.innerHTML = "";
        document.querySelector("#update-bar")?.remove();
        document.body.classList.remove("has-update");
        document.querySelector("#decided .t").textContent = "Decision handled on another device";
      });
      await settle();
      const rDc = await checkBanners();
      assert.ok(rDc.dcHeadGap >= 6 && rDc.crewGap >= 4 && rDc.allCrewLinksHit, `${w}x${h} decided-only: ${JSON.stringify(rDc)}`);
    } finally { await ctx.close(); }
    }
  });
  await t.test("844x390 landscape overlays never occlude header or usage trigger", async () => {
    const { ctx, page } = await open(844, 390);
  try {
    const viewerH = () => page.evaluate(() => document.querySelector("#v-duomu .viewer").getBoundingClientRect().height);
    const checkOverlay = async (sel) => page.evaluate((s) => {
      const hd = document.querySelector("#v-duomu > .d-head").getBoundingClientRect();
      const hs = document.querySelector("#duomu-hdr-slots .hs-trigger").getBoundingClientRect();
      const ptx = (s === ".ptx-bar-panel"
        ? document.querySelector("#ptx-bar .ptx-bar-note, #ptx-bar .ptx-bar-row")
        : document.querySelector("#ptx-bar")).getBoundingClientRect();
      const ov = document.querySelector(s).getBoundingClientRect();
      const hit = document.elementFromPoint(hs.left + hs.width / 2, hs.top + hs.height / 2);
      return {
        headGap: ov.top - hd.bottom,
        ptxGap: ptx.top - ov.bottom,
        height: ov.height,
        hitsTrigger: !!hit?.closest?.(".hs-trigger"),
      };
    }, sel);
    // An overlay squeezed to less than one row shows nothing.
    // The panel lies over the conversation there: opening it must not push the messages around.
    const vhBefore = await viewerH();
    await page.click("[data-ptx-bar-toggle]");
    await page.waitForSelector(".ptx-bar-panel");
    const tp1 = await checkOverlay(".ptx-bar-panel");
    const vhAfterTp1 = await viewerH();
    assert.ok(tp1.headGap >= 4 && tp1.ptxGap >= 4 && tp1.hitsTrigger && vhAfterTp1 === vhBefore, JSON.stringify({ tp1, vhBefore, vhAfterTp1 }));
    await page.click("[data-ptx-bar-toggle]");
    await page.click("[data-toggle-pending]");
    await page.waitForSelector("#pending-list:not([hidden])");
    const pl1 = await checkOverlay("#pending-list");
    assert.ok(pl1.headGap >= 4 && pl1.ptxGap >= 4 && pl1.height >= 44 && pl1.hitsTrigger, JSON.stringify(pl1));
    await page.click("[data-toggle-pending]");
    await page.click(".ptx-chip[data-ptx-filter='Topic A']");
    await page.waitForSelector(".ptx-bar-note");
    const vhFilteredBefore = await viewerH();
    await page.click("[data-ptx-bar-toggle]");
    await page.waitForSelector(".ptx-bar-panel");
    const tp2 = await checkOverlay(".ptx-bar-panel");
    const vhFilteredAfter = await viewerH();
    assert.ok(tp2.headGap >= 4 && tp2.ptxGap >= 4 && tp2.hitsTrigger && vhFilteredAfter === vhFilteredBefore, JSON.stringify({ tp2, vhFilteredBefore, vhFilteredAfter }));
    await page.click("[data-ptx-bar-toggle]");
    await page.click("[data-toggle-pending]");
    await page.waitForSelector("#pending-list:not([hidden])");
    const pl2 = await checkOverlay("#pending-list");
    assert.ok(pl2.headGap >= 4 && pl2.ptxGap >= 4 && pl2.height >= 44 && pl2.hitsTrigger, JSON.stringify(pl2));
  } finally { await ctx.close(); }
  });
});
