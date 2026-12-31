import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function createCrewHarness({ workers = [], agents = [], lang = "zh" } = {}) {
  const dict = {};
  const i18nCtx = { globalThis: {} };
  i18nCtx.globalThis.DuomuI18n = {
    add(entries) { Object.assign(dict, entries); },
    t(key, vars, fallback) {
      const pair = dict[key];
      let out = pair ? pair[lang === "en" ? 1 : 0] : (fallback ?? key);
      if (vars) out = String(out).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? ""));
      return out;
    },
    isEn: () => lang === "en",
  };
  vm.runInNewContext(readWeb("i18n-core.js"), i18nCtx);
  vm.runInNewContext(readWeb("i18n-chat.js"), i18nCtx);
  const i18n = i18nCtx.globalThis.DuomuI18n;
  const shared = {
    esc,
    ico: (name) => `<svg data-icon="${name}"></svg>`,
    ROUTER: "collie",
    sup: { workers },
    state: { agents, shells: [] },
    KIND_LABEL: { claude: "claude", codex: "codex" },
    STATUS_LABEL: {
      idle: i18n.t("status.idle", null, "空闲"), working: i18n.t("status.working", null, "工作中"),
      blocked: i18n.t("status.blocked", null, "等你确认"), done: i18n.t("status.done", null, "已完成"),
      retrying: i18n.t("status.retrying", null, "重试中"), error: i18n.t("status.error", null, "运行出错"),
    },
    isLocalRouter: (a) => !!a.is_router && !a.hub,
    tilde: (p) => String(p || ""),
  };
  const ctx = {
    window: null, globalThis: null, DuomuI18n: i18n,
    document: { hidden: false, addEventListener() {} },
    navigator: {},
    location: { hash: "#/duomu", origin: "https://crew.test" },
    addEventListener() {},
    setInterval: () => 0,
    duomuIcons: { svg: (name) => `<svg data-icon="${name}"></svg>` },
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
        g.next();
      },
    },
    Date, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, encodeURIComponent, console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-notifications-presence.js"), ctx, { filename: "app-notifications-presence.js" });
  return { shared, workers };
}

function chips(html) {
  return [...html.matchAll(/<(a|button)\b([^>]*)>([\s\S]*?)<\/\1>/g)].map((m) => ({
    tag: m[1], attrs: m[2], text: m[3].replace(/<[^>]+>/g, ""), html: m[0],
  }));
}

const mainWorker = { name: "main-task", kind: "codex", status: "working", thread: "chat:main", pane_id: "main:p1", created_at: "2026-12-09T10:03:00Z" };
const larkWorker = { name: "lark-helper", kind: "claude", status: "idle", thread: "ext:larkx:group", pane_id: "ext-lark:p1", created_at: "2026-12-09T10:02:00Z" };
const wechatWorker = { name: "wechat-helper", kind: "codex", status: "done", thread: "ext:wechat:chat", pane_id: "ext-wechat:p1", created_at: "2026-12-09T10:01:00Z" };
const paneFor = (w, topic) => ({ name: w.name, pane_id: w.pane_id, status: w.status, topic, kind: w.kind });

test("pure main chat and legacy workers without thread never render an external counter", () => {
  const legacy = { ...mainWorker, name: "legacy-task", pane_id: "legacy:p1", thread: undefined };
  const h = createCrewHarness({ workers: [mainWorker, legacy] });
  const html = h.shared.crewStripHTML([mainWorker, legacy]);
  assert.equal(chips(html).length, 2);
  assert.doesNotMatch(html, /data-crew-external-toggle|外部助手|External agents/);
  assert.match(html, />main-task</);
  assert.match(html, />legacy-task</);
});

test("mixed chat folds ordinary external workers by default and expands or collapses in place", () => {
  const workers = [mainWorker, larkWorker, wechatWorker];
  const agents = [paneFor(mainWorker, "主任务"), paneFor(larkWorker, "飞书助手"), paneFor(wechatWorker, "微信助手")];
  const h = createCrewHarness({ workers, agents });
  const folded = chips(h.shared.crewStripHTML(workers));
  assert.deepEqual(folded.filter((c) => c.tag === "a").map((c) => c.text), ["主任务codex"]);
  const toggle = folded.find((c) => c.tag === "button");
  assert.equal(toggle.text, "外部助手2");
  assert.match(toggle.attrs, /aria-expanded="false"/);
  assert.match(toggle.attrs, /aria-label="展开 2 个外部助手"/);
  assert.doesNotMatch(folded.map((c) => c.text).join(""), /飞书助手|微信助手/);

  h.shared.toggleCrewExternal();
  const expanded = chips(h.shared.crewStripHTML(workers));
  assert.equal(expanded.find((c) => c.tag === "button").text, "外部助手2");
  assert.match(expanded.find((c) => c.tag === "button").attrs, /aria-expanded="true"/);
  assert.ok(expanded.some((c) => c.text === "飞书助手claude" && c.attrs.includes('href="#/p/ext-lark%3Ap1"')));
  assert.ok(expanded.some((c) => c.text === "微信助手codex"));

  h.shared.toggleCrewExternal();
  assert.doesNotMatch(h.shared.crewStripHTML(workers), /飞书助手|微信助手/);
  h.shared.toggleCrewExternal();
  h.shared.crewStripHTML([]);
  assert.match(chips(h.shared.crewStripHTML(workers)).find((c) => c.tag === "button").attrs, /aria-expanded="false"/,
    "an empty external set resets the next appearance to folded");
});

test("blocked and error external workers stay visible while ordinary ones remain folded", () => {
  const blocked = { ...larkWorker, status: "blocked" };
  const failed = { ...wechatWorker, status: "idle", recovery: "error" };
  const ordinary = { ...wechatWorker, name: "ordinary-helper", pane_id: "ordinary:p1", recovery: "" };
  const workers = [mainWorker, blocked, failed, ordinary];
  const h = createCrewHarness({ workers });
  const html = h.shared.crewStripHTML(workers);
  assert.match(html, />lark-helper</);
  assert.match(html, />wechat-helper</);
  assert.doesNotMatch(html, />ordinary-helper</);
  assert.match(html, /class="chip crew-external[^"]*"[^>]*aria-expanded="false"/);
  assert.match(html, /<span class="k">1<\/span>/);
  assert.match(html, /class="chip tier-attn"/);
  assert.match(html, /class="chip tier-error"/);
});

test("ordinary-only external set renders one compact counter and urgent-only set renders no counter", () => {
  const h = createCrewHarness({ workers: [larkWorker, wechatWorker] });
  const ordinary = chips(h.shared.crewStripHTML([larkWorker, wechatWorker]));
  assert.equal(ordinary.length, 1);
  assert.equal(ordinary[0].tag, "button");
  assert.equal(ordinary[0].text, "外部助手2");

  const blocked = { ...larkWorker, status: "blocked" };
  const urgent = chips(h.shared.crewStripHTML([blocked]));
  assert.equal(urgent.length, 1);
  assert.equal(urgent[0].tag, "a");
  assert.doesNotMatch(urgent[0].html, /data-crew-external-toggle/);
  assert.equal(h.shared.crewStripHTML([]), "");
});

test("external counter uses the embedded bilingual dictionary", () => {
  for (const [lang, label, aria] of [["zh", "外部助手2", "展开 2 个外部助手"], ["en", "External agents2", "Show 2 external agents"]]) {
    const h = createCrewHarness({ workers: [larkWorker, wechatWorker], lang });
    const toggle = chips(h.shared.crewStripHTML([larkWorker, wechatWorker]))[0];
    assert.equal(toggle.text, label);
    assert.match(toggle.attrs, new RegExp(`aria-label="${aria}"`));
  }
});

const endpoint = process.env.COLLIE_TEST_CDP;
const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshotDir = process.env.COLLIE_TEST_SCREENSHOTS || "";
const canRunBrowser = !!(endpoint || playwrightPath);
const origin = "https://collie-crew-external-test.example";
const assets = new URL("../../docs/demo/", import.meta.url);
const types = { html: "text/html; charset=utf-8", js: "text/javascript", css: "text/css", svg: "image/svg+xml", png: "image/png", woff2: "font/woff2" };

async function openBrowser() {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwrightPath || "playwright");
  if (endpoint) {
    const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
    return { browser, close: () => browser.close() };
  }
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  return { browser, close: () => browser.close() };
}

async function mountDemoRoutes(context, workerFixture, agentFixture) {
  const demo = await readFile(new URL("demo.js", assets), "utf8");
  let fixture = demo.replace("  const pinnedIds", `
    agents.splice(1, agents.length - 1, ...${JSON.stringify(agentFixture)}.map(agent));
    workers.splice(0, workers.length, ...${JSON.stringify(workerFixture)});
    const pinnedIds`);
  fixture = fixture.replace("  const wait = (ms) => new Promise((r) => setTimeout(r, ms));", `
    const wait = (ms) => new Promise((r) => setTimeout(r, ms));
    window.__testSSE = {
      mutateWorker(paneId, nextStatus) {
        setStatus(paneId, nextStatus);
        for (const s of streams) {
          if (s.path === "/api/events" && s.readyState === 1) {
            s.emit("state", state());
            s.emit("super", sup());
          }
        }
      },
    };`);
  assert.notEqual(fixture, demo);
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const rel = url.pathname.slice(1) || "index.html";
    if (rel === "demo.js") return route.fulfill({ contentType: types.js, body: fixture });
    const contentType = types[rel.split(".").pop()];
    if (!contentType || !/^[-\w./]+$/.test(rel) || rel.includes("..")) return route.fulfill({ status: 404 });
    try {
      return route.fulfill({ contentType, body: await readFile(new URL(rel, assets)) });
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return route.fulfill({ status: 404 });
    }
  });
}

test("headless Chromium: fold, expand, urgent promotion, whole-strip switch, themes and viewports", { skip: !canRunBrowser }, async (t) => {
  const { browser, close } = await openBrowser();
  t.after(close);
  if (screenshotDir) await mkdir(screenshotDir, { recursive: true });
  const workerFixture = [mainWorker, larkWorker, wechatWorker];
  const agentFixture = [
    { ...paneFor(mainWorker, "主任务"), workspace_id: "main", is_agent: true, cwd: "/tmp/demo" },
    { ...paneFor(larkWorker, "飞书"), workspace_id: "ext-lark", is_agent: true, cwd: "/tmp/demo" },
    { ...paneFor(wechatWorker, "微信"), workspace_id: "ext-wechat", is_agent: true, cwd: "/tmp/demo" },
  ];
  const combinations = [
    { name: "desktop", width: 1360, height: 900, mobile: false },
    { name: "mobile", width: 390, height: 844, mobile: true },
  ];
  for (const viewport of combinations) {
    for (const theme of ["light", "dark"]) {
      const context = await browser.newContext({
        viewport: { width: viewport.width, height: viewport.height },
        isMobile: viewport.mobile, hasTouch: viewport.mobile, serviceWorkers: "block",
        userAgent: viewport.mobile
          ? "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
          : "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
      });
      try {
        await context.addInitScript((selectedTheme) => {
          localStorage.setItem("collie.theme", JSON.stringify(selectedTheme));
          localStorage.setItem("collie.lang", JSON.stringify("zh"));
        }, theme);
        await mountDemoRoutes(context, workerFixture, agentFixture);
        const page = await context.newPage();
        const errors = [];
        page.on("pageerror", (e) => errors.push(e.message));
        if (viewport.mobile) await context.addInitScript(() => localStorage.setItem("duomu.crewStrip.mobile", "true"));
        await page.goto(origin + "/#/duomu");
        const toggle = page.locator("[data-crew-external-toggle]");
        await toggle.waitFor();
        const capture = async (state) => {
          const geometry = await page.evaluate(() => ({
            theme: document.documentElement.dataset.theme,
            rootWidth: document.documentElement.scrollWidth,
            bodyWidth: document.body.scrollWidth,
            viewport: window.innerWidth,
            stripRight: document.querySelector(".crew-strip").getBoundingClientRect().right,
          }));
          assert.equal(geometry.theme, theme);
          assert.ok(geometry.rootWidth <= geometry.viewport && geometry.bodyWidth <= geometry.viewport, `${viewport.name}/${theme}/${state}: page horizontal overflow: ${JSON.stringify(geometry)}`);
          assert.ok(geometry.stripRight <= geometry.viewport + 1, `${viewport.name}/${theme}/${state}: strip exceeds viewport`);
          if (screenshotDir) await page.screenshot({ path: path.join(screenshotDir, `${viewport.name}-${theme}-${state}.png`), fullPage: true, animations: "disabled" });
        };

        assert.equal(await toggle.getAttribute("aria-expanded"), "false");
        assert.equal(await page.locator("#crew a.chip").count(), 1);
        assert.equal(await page.locator("#crew a.chip").first().textContent(), "主任务codex");
        await capture("collapsed");

        await toggle.click();
        assert.equal(await toggle.getAttribute("aria-expanded"), "true");
        assert.equal(await page.locator("#crew a.chip").count(), 3);
        assert.ok(await page.locator('#crew a.chip[href="#/p/ext-lark%3Ap1"]').isVisible());
        assert.ok(await page.locator('#crew a.chip[href="#/p/ext-wechat%3Ap1"]').isVisible());
        await capture("expanded");

        await toggle.click();
        await page.evaluate(() => window.__testSSE.mutateWorker("ext-lark:p1", "blocked"));
        const urgent = page.locator('#crew a.chip[href="#/p/ext-lark%3Ap1"]');
        await urgent.waitFor();
        assert.match(await urgent.getAttribute("class"), /tier-attn/);
        assert.equal(await page.locator("#crew a.chip").count(), 2);
        assert.equal(await page.locator('#crew a.chip[href="#/p/ext-wechat%3Ap1"]').count(), 0);
        assert.equal(await toggle.textContent(), "外部助手1");
        await capture("blocked");

        await page.locator('[data-menu="duomu-menu"]').click();
        await page.locator('#duomu-menu [data-act="crew-strip"]').click();
        assert.equal(await page.locator(".crew-strip").isHidden(), true);
        const crewStorage = await page.evaluate(() => Object.fromEntries(Object.keys(localStorage).filter((k) => k.startsWith("duomu.crewStrip.")).map((k) => [k, localStorage.getItem(k)])));
        assert.equal(crewStorage[`duomu.crewStrip.${viewport.mobile ? "mobile" : "desktop"}`], "false", `${viewport.name}/${theme}: ${JSON.stringify(crewStorage)}`);
        assert.deepEqual(errors, [], `${viewport.name}/${theme}: page errors`);
      } finally {
        await context.close();
      }
    }
  }
});

test("an exited session's chip opens its record, and only one that died at work is shown failing", () => {
  for (const [lang, label] of [["zh", "运行出错"], ["en", "Error"]]) {
    // Its pane is gone, but the hub has yet to confirm the exit.
    const closing = { ...mainWorker, name: "closing", status: "idle", recovery: "error", pane_id: "w1:p1", created_at: "2026-12-09T10:00:00Z" };
    const died = { ...mainWorker, name: "died", status: "gone", ended: true, died_mid_turn: true, pane_id: "w2:p1" };
    const h = createCrewHarness({ workers: [closing, died], lang });
    const hrefs = () => chips(h.shared.crewStripHTML([closing, died])).map((c) => /href="([^"]*)"/.exec(c.attrs)?.[1]).sort();
    assert.deepEqual(hrefs(), ["#/p/w1%3Ap1", "#/p/w2%3Ap1"], "pane page until the record is saved");
    const chip = chips(h.shared.crewStripHTML([died]))[0];
    assert.ok(chip.text.includes(label) && !/data-conv-retry-menu/.test(chip.html));
    assert.equal(h.shared.workerStatus(died), "gone", "elsewhere it keeps its own status");

    h.shared.workerHref = (w, pane) => (pane ? "#/p/" + pane : "#/h/" + w.name);
    assert.deepEqual(hrefs(), ["#/h/closing", "#/h/died"]);
  }
  const filter = /const crewWorkers = shared\.sup\.workers\.filter\(([^;]*)\);/.exec(readWeb("app-main-chat-render.js"))[1];
  const keep = vm.runInNewContext("(" + filter + ")");
  assert.equal(!!keep({ ended: true, status: "gone" }), false, "an idle session that exits leaves the strip");
  assert.equal(!!keep({ ended: true, status: "gone", died_mid_turn: true }), true);
  assert.equal(!!keep({ ended: true, status: "gone", conv: "larkx:1" }), false, "an overtaken failure leaves the strip");
});
