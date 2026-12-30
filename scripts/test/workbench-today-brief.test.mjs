import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

function loadBriefEnv(lang = "zh") {
  const ctx = vm.createContext({
    window: {},
    URLSearchParams,
    AbortController,
    console,
  });
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInContext(readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8"), ctx);
  vm.runInContext(readFileSync(new URL("../../web/i18n-workbench.js", import.meta.url), "utf8"), ctx);
  ctx.DuomuI18n.setLang(lang, { persist: false, notify: false });
  vm.runInContext(readFileSync(new URL("../../web/workbench-today-brief.js", import.meta.url), "utf8"), ctx);
  return {
    brief: ctx.window.duomuWorkbenchTodayBrief,
    setLang: (next) => ctx.DuomuI18n.setLang(next, { persist: false, notify: false }),
  };
}
const plain = (v) => JSON.parse(JSON.stringify(v));

const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const ico = (name) => `<svg data-ico="${name}"></svg>`;
const baseOpts = {
  day: 0,
  briefPaw: '<svg class="wb-paw"></svg>',
  title: "Duomu · 今日简报",
  fallbackHTML: "<p>拼句内容</p><button type=\"button\" data-wb-agenda-brief hidden>更多</button>",
  briefOpen: false,
  esc,
  ico,
  formatTime: () => "14:15",
  formatFinalized: () => "12月30日 04:00",
};

const sampleSummary = {
  lang: "zh",
  at: "2026-12-30T14:15:00+08:00",
  text: "上午收尾修复，下午压测。",
  points: [
    { kind: "done", title: "PDF 字体修复", href: "#/auto/memory?file=tasks%2Fdone%2Fpdf.md", text: "已验证通过。" },
    { kind: "doing", title: "网关重连", href: "#/collie?entry=e12", text: "正在压测。" },
    { kind: "blocked", title: "证书续期", href: "#/collie?entry=e14", text: "等待审批。" },
    { kind: "decide", title: "发布窗口", href: "#/d/e15", text: "" },
  ],
};

test("renderCard keeps exact legacy title row across all states and renders narrative points with kind prefixes", () => {
  const { brief } = loadBriefEnv("zh");
  const html = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(html, /<div class="wb-agenda-brief-label"><svg class="wb-paw"><\/svg><span>Duomu · 今日简报<\/span><\/div>/);
  assert.match(html, /已结案：<a href="#\/auto\/memory\?file=tasks%2Fdone%2Fpdf\.md">PDF 字体修复<\/a> 已验证通过。/);
  assert.match(html, /推进中：<a href="#\/collie\?entry=e12">网关重连<\/a> 正在压测。/);
  assert.match(html, /卡住：<a href="#\/collie\?entry=e14">证书续期<\/a> 等待审批。/);
  assert.match(html, /待拍板：<a href="#\/d\/e15">发布窗口<\/a><\/li>/);
  assert.match(html, /截至 14:15/);
  assert.match(html, /data-wb-brief-refresh[^>]*><svg data-ico="refresh-cw"><\/svg><span>更新<\/span>/);
  assert.doesNotMatch(html, /今日总结|昨日总结|现在总结/);

  // Cap rendered points at 4 even if more are supplied.
  const sixPoints = Array.from({ length: 6 }, (_, i) => ({
    kind: "done", title: `事项 ${i + 1}`, href: `#/collie?entry=e${i}`, text: "完成。",
  }));
  const capped = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "ready", summary: { ...sampleSummary, points: sixPoints }, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.equal((capped.match(/<li>/g) || []).length, 4);
  assert.doesNotMatch(capped, /事项 5/);
});

test("renderCard renders finalized yesterday without refresh button and keeps none on yesterday as fallback", () => {
  const { brief } = loadBriefEnv("zh");
  const finalHTML = brief.renderCard({
    ...baseOpts,
    day: -1,
    title: "Duomu · 昨日简报",
    view: { date: "2026-12-29", state: "final", summary: sampleSummary, finalized_at: "2026-12-30T04:00:00+08:00", notice: null, can_refresh: false },
  });
  assert.match(finalHTML, /<span>Duomu · 昨日简报<\/span>/);
  assert.match(finalHTML, /定稿于 12月30日 04:00/);
  assert.doesNotMatch(finalHTML, /data-wb-brief-refresh/);

  const yestNone = brief.renderCard({
    ...baseOpts,
    day: -1,
    title: "Duomu · 昨日简报",
    view: { date: "2026-12-29", state: "none", summary: null, finalized_at: null, notice: null, can_refresh: false },
  });
  assert.match(yestNone, /<p>拼句内容<\/p>/);
  assert.doesNotMatch(yestNone, /data-wb-brief-refresh/);

  // 00:00-04:00 window: yesterday not finalized yet -> show "截至" stamp, never show refresh button
  const yestPreFinal = brief.renderCard({
    ...baseOpts,
    day: -1,
    title: "Duomu · 昨日简报",
    view: { date: "2026-12-29", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(yestPreFinal, /<span>Duomu · 昨日简报<\/span>/);
  assert.match(yestPreFinal, /截至 14:15/);
  assert.doesNotMatch(yestPreFinal, /data-wb-brief-refresh/);
});

test("renderCard handles none, writing (with and without prev), quiet, unconfigured, and failed states per api.md", () => {
  const { brief } = loadBriefEnv("zh");

  // none on today with can_refresh=true vs false (00:00-04:00 window)
  const emptyCan = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "none", summary: null, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(emptyCan, /今天还没有生成简报/);
  assert.match(emptyCan, /data-wb-brief-refresh/);
  const emptyNo = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "none", summary: null, finalized_at: null, notice: null, can_refresh: false },
  });
  assert.match(emptyNo, /今天还没有生成简报/);
  assert.doesNotMatch(emptyNo, /data-wb-brief-refresh/);

  // writing without prev -> skeleton; writing with prev -> keeps prev body + updating footer
  const writingEmpty = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "writing", summary: null, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(writingEmpty, /wb-brief-skel/);
  assert.match(writingEmpty, /正在更新…/);
  const writingPrev = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "writing", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(writingPrev, /上午收尾修复，下午压测。/);
  assert.match(writingPrev, /正在更新…/);
  assert.doesNotMatch(writingPrev, /wb-brief-skel/);

  // quiet
  const quiet = brief.renderCard({
    ...baseOpts,
    day: -1,
    view: { date: "2026-12-29", state: "quiet", summary: null, finalized_at: "2026-12-30T04:00:00+08:00", notice: null, can_refresh: false },
  });
  assert.match(quiet, /这天没有新进展。/);
  assert.match(quiet, /定稿于 12月30日 04:00/);

  // unconfigured without prev -> keeps fallback template + dismissible hint linking to small-model
  const unconf = brief.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30",
      state: "unconfigured",
      summary: null,
      finalized_at: null,
      notice: { kind: "unconfigured", code: "off", text: "配置小模型后，可自动写简报", href: "#/auto/hooks/ext/small-model" },
      can_refresh: false,
    },
  });
  assert.match(unconf, /<p>拼句内容<\/p>/);
  assert.match(unconf, /配置小模型后，可自动写简报/);
  assert.match(unconf, /href="#\/auto\/hooks\/ext\/small-model"[^>]*>去配置<\/a>/);
  assert.match(unconf, /data-wb-brief-dismiss="unconfigured"/);

  // failed with prev -> preserves previous summary + single-line reason & 去处理
  const failed = brief.renderCard({
    ...baseOpts,
    formatTime: () => "11:00",
    view: {
      date: "2026-12-30",
      state: "failed",
      summary: sampleSummary,
      finalized_at: null,
      notice: { kind: "failed", code: "balance", text: "小模型余额不足", href: "#/auto/hooks/ext/small-model" },
      can_refresh: true,
    },
  });
  assert.match(failed, /上午收尾修复，下午压测。/);
  assert.match(failed, /截至 11:00 · 小模型余额不足/);
  assert.match(failed, /href="#\/auto\/hooks\/ext\/small-model"[^>]*>去处理<\/a>/);
});

test("renderCard escapes untrusted text, blocks non-hash hrefs, and supports English i18n", () => {
  const { brief } = loadBriefEnv("en");
  const html = brief.renderCard({
    ...baseOpts,
    title: "Duomu · Today's brief",
    view: {
      date: "2026-12-30",
      state: "ready",
      summary: {
        lang: "en",
        at: "2026-12-30T14:15:00Z",
        text: "<script>alert(1)</script>",
        points: [{ kind: "done", title: "<b>Fix</b>", href: "javascript:alert(1)", text: "ok" }],
      },
      finalized_at: null,
      notice: null,
      can_refresh: true,
    },
  });
  assert.doesNotMatch(html, /<script>|javascript:|<b>/);
  assert.match(html, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);
  assert.match(html, /Done: &lt;b&gt;Fix&lt;\/b&gt; ok/);
  assert.match(html, /As of 14:15/);
  assert.match(html, /<span>Refresh<\/span>/);
});

test("createController loads, refreshes (including 429 cooldown toast), and dismisses notices via api.md endpoints", async () => {
  const { brief, setLang } = loadBriefEnv("zh");
  const calls = [];
  const toasts = [];
  let changes = 0;

  const readyPayload = { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
  const unconfPayload = {
    date: "2026-12-30",
    state: "unconfigured",
    summary: null,
    finalized_at: null,
    notice: { kind: "unconfigured", code: "off", text: "配置小模型后，可自动写简报", href: "#/auto/hooks/ext/small-model" },
    can_refresh: false,
  };

  let mode = "ready";
  const ctrl = brief.createController({
    api: async (path, opts) => {
      calls.push({ path, opts });
      if (path.startsWith("/api/wb/day-summary?")) {
        return mode === "unconf" ? unconfPayload : readyPayload;
      }
      if (path === "/api/wb/day-summary/refresh") {
        if (mode === "cooldown") {
          throw Object.assign(new Error("距离上次更新不到 2 分钟"), { status: 429, code: "too_soon", data: { error: "距离上次更新不到 2 分钟" } });
        }
        return { ...readyPayload, state: "writing" };
      }
      if (path === "/api/wb/day-summary/dismiss") {
        return { ...unconfPayload, notice: null };
      }
      throw Object.assign(new Error("not found"), { status: 404 });
    },
    onChange: () => { changes++; },
    toast: (msg, tone) => { toasts.push({ msg, tone }); },
  });

  await ctrl.load("2026-12-30", 0);
  assert.equal(calls[0].path, "/api/wb/day-summary?date=2026-12-30&lang=zh");
  assert.equal(ctrl.getView("2026-12-30", 0)?.state, "ready");
  assert.ok(changes >= 1);

  // Refresh -> 202 writing
  await ctrl.refresh("2026-12-30", 0);
  assert.equal(calls[1].path, "/api/wb/day-summary/refresh");
  assert.deepEqual(plain(calls[1].opts.body), { date: "2026-12-30", lang: "zh" });
  assert.equal(ctrl.getView("2026-12-30", 0)?.state, "writing");

  // Reload ready, then hit 429 cooldown -> restores ready & calls toast
  await ctrl.load("2026-12-30", 0, { force: true });
  mode = "cooldown";
  await ctrl.refresh("2026-12-30", 0);
  assert.equal(ctrl.getView("2026-12-30", 0)?.state, "ready");
  assert.deepEqual(plain(toasts), [{ msg: "距离上次更新不到 2 分钟", tone: "attn" }]);

  // Switch language to English and dismiss unconfigured notice
  setLang("en");
  mode = "unconf";
  await ctrl.load("2026-12-30", 0, { force: true });
  assert.match(calls.at(-1).path, /lang=en/);
  assert.equal(ctrl.getView("2026-12-30", 0)?.notice?.kind, "unconfigured");
  await ctrl.dismissHint("2026-12-30", 0, "unconfigured");
  assert.equal(calls.at(-1).path, "/api/wb/day-summary/dismiss");
  assert.deepEqual(plain(calls.at(-1).opts.body), { date: "2026-12-30", lang: "en", kind: "unconfigured" });
  assert.equal(ctrl.getView("2026-12-30", 0)?.notice, null);

  // Tomorrow is never fetched
  const beforeCalls = calls.length;
  await ctrl.load("2026-12-31", 1);
  assert.equal(calls.length, beforeCalls);

  // invalidate() clears cached views so returning to Today re-fetches cleanly
  ctrl.invalidate();
  assert.equal(ctrl.getView("2026-12-30", 0), null);
});

test("renderCard routes no_model to workbench settings with 去选择 while keeping off/no_key on small-model page", () => {
  const { brief } = loadBriefEnv("zh");
  const noModelHTML = brief.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30",
      state: "unconfigured",
      summary: null,
      finalized_at: null,
      notice: { kind: "unconfigured", code: "no_model", text: "选好小模型后，可自动写简报", href: "#/wb/_/settings#wb-brief-model-card" },
      can_refresh: false,
    },
  });
  assert.match(noModelHTML, /选好小模型后，可自动写简报/);
  assert.match(noModelHTML, /href="#\/wb\/_\/settings#wb-brief-model-card"[^>]*>去选择<\/a>/);

  const offHTML = brief.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30",
      state: "unconfigured",
      summary: null,
      finalized_at: null,
      notice: { kind: "unconfigured", code: "no_key", text: "请先填写小模型密钥", href: "#/auto/hooks/ext/small-model" },
      can_refresh: false,
    },
  });
  assert.match(offHTML, /href="#\/auto\/hooks\/ext\/small-model"[^>]*>去配置<\/a>/);
});

test("mountModelCard never auto-selects single option, saves/clears via api.md, and flags deleted provider/model", async () => {
  const { brief } = loadBriefEnv("zh");
  const makeSelect = (id) => {
    const listeners = new Map();
    return {
      id, value: "", disabled: false, innerHTML: "",
      addEventListener(type, fn) { listeners.set(type, fn); },
      dispatch(type) { listeners.get(type)?.(); },
    };
  };
  const makeCardDOM = () => {
    const provider = makeSelect("wb-brief-provider");
    const model = makeSelect("wb-brief-model");
    const saveListeners = new Map();
    const save = {
      id: "wb-brief-model-save", disabled: true,
      addEventListener(type, fn) { saveListeners.set(type, fn); },
      click() { saveListeners.get("click")?.(); },
    };
    const classes = new Set();
    const status = {
      innerHTML: "",
      _html: "",
      classList: {
        toggle(cls, on) { if (on) classes.add(cls); else classes.delete(cls); },
        has(cls) { return classes.has(cls); },
      },
    };
    const card = {
      isConnected: true, hidden: false,
      querySelector(sel) {
        if (sel === "#wb-brief-provider") return provider;
        if (sel === "#wb-brief-model") return model;
        if (sel === "#wb-brief-model-save") return save;
        if (sel === ".kb-model-status") return status;
        return null;
      },
    };
    const root = { querySelector: (sel) => (sel === "#wb-brief-model-card" ? card : null) };
    return { root, card, provider, model, save, status };
  };

  // 1. Single provider & single model: single GET /api/wb/day-summary/model, MUST NOT auto-select
  let providers = [{ id: "p1", name: "唯一网关", models: ["GPT-6 Luna"] }];
  let stored = { provider_id: "", model: "", state: "unset", code: "no_model", providers };
  const calls = [];
  const posts = [];
  const toasts = [];
  let savedEvents = 0;
  const dom1 = makeCardDOM();
  const handle1 = brief.mountModelCard(dom1.root, {
    esc,
    toast: (m) => toasts.push(m),
    onSaved: () => { savedEvents++; },
    api: async (path, opts) => {
      calls.push(path);
      if (path === "/api/wb/day-summary/model" && opts?.method === "POST") {
        posts.push(plain(opts.body));
        const hasBoth = Boolean(opts.body.provider_id && opts.body.model);
        stored = { ...opts.body, state: hasBoth ? "ready" : "unset", code: hasBoth ? "" : "no_model", providers };
        return stored;
      }
      if (path === "/api/wb/day-summary/model") return stored;
      throw Object.assign(new Error("unexpected " + path), { status: 404 });
    },
  });
  await new Promise(setImmediate);
  assert.deepEqual(calls, ["/api/wb/day-summary/model"]);
  assert.equal(dom1.provider.value, "");
  assert.equal(dom1.model.value, "");
  assert.equal(dom1.save.disabled, true);
  assert.equal(dom1.status.innerHTML, "未选择小模型");

  // Select provider -> model stays empty, save stays disabled
  dom1.provider.value = "p1";
  dom1.provider.dispatch("change");
  assert.equal(dom1.model.value, "");
  assert.equal(dom1.save.disabled, true);

  // Select model -> save enables -> click save persists and fires onSaved
  dom1.model.value = "GPT-6 Luna";
  dom1.model.dispatch("change");
  assert.equal(dom1.save.disabled, false);
  dom1.save.click();
  await new Promise(setImmediate);
  assert.deepEqual(posts[0], { provider_id: "p1", model: "GPT-6 Luna" });
  assert.equal(savedEvents, 1);
  assert.deepEqual(toasts, ["已保存"]);
  assert.equal(dom1.status.innerHTML, "已就绪");
  assert.equal(dom1.save.disabled, true);

  // Clearing provider back to "" enables save to clear selection
  dom1.provider.value = "";
  dom1.provider.dispatch("change");
  assert.equal(dom1.save.disabled, false);
  dom1.save.click();
  await new Promise(setImmediate);
  assert.deepEqual(posts[1], { provider_id: "", model: "" });
  handle1.destroy();

  // 2. Deleted provider / unchecked model -> marks 已失效 without leaking raw provider ID
  stored = { provider_id: "p_gone", model: "old-lite", state: "unavailable", code: "no_model", providers };
  const dom2 = makeCardDOM();
  const handle2 = brief.mountModelCard(dom2.root, {
    esc,
    api: async (path) => {
      if (path === "/api/wb/day-summary/model") return stored;
      throw Object.assign(new Error("404"), { status: 404 });
    },
  });
  await new Promise(setImmediate);
  assert.equal(dom2.provider.value, "p_gone");
  assert.match(dom2.provider.innerHTML, /原提供方（已失效）/);
  assert.equal(dom2.model.value, "old-lite");
  assert.match(dom2.model.innerHTML, /old-lite（已失效）/);
  assert.equal(dom2.status.innerHTML, "已选模型已失效，请重新选择");
  assert.equal(dom2.status.classList.has("kb-set-err"), true);
  assert.equal(dom2.save.disabled, true);
  handle2.destroy();

  // 3. code = off / no_key -> links to small-model page
  stored = { provider_id: "", model: "", state: "unset", code: "no_key", providers: [] };
  const dom3 = makeCardDOM();
  const handle3 = brief.mountModelCard(dom3.root, {
    esc,
    api: async () => stored,
  });
  await new Promise(setImmediate);
  assert.match(dom3.status.innerHTML, /尚未填写密钥/);
  assert.match(dom3.status.innerHTML, /href="#\/auto\/hooks\/ext\/small-model"/);
  handle3.destroy();
});
