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
  vm.runInContext(readFileSync(new URL("../../web/workbench-text.js", import.meta.url), "utf8"), ctx);
  vm.runInContext(readFileSync(new URL("../../web/workbench-today-brief.js", import.meta.url), "utf8"), ctx);
  return {
    ctx,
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

  // writing without prev -> single state-row (no height-jumping skeleton); writing with prev -> keeps prev body + updating footer
  const writingEmpty = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "writing", summary: null, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(writingEmpty, /wb-brief-state-row/);
  assert.match(writingEmpty, /正在更新…/);
  assert.doesNotMatch(writingEmpty, /wb-brief-skel/);
  const writingPrev = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "writing", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(writingPrev, /上午收尾修复，下午压测。/);
  assert.match(writingPrev, /正在更新…/);
  assert.doesNotMatch(writingPrev, /wb-brief-state-row/);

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

  // 3. code = off / no_key -> concise status + links to small-model page
  stored = { provider_id: "", model: "", state: "unset", code: "no_key", providers: [] };
  const dom3 = makeCardDOM();
  const handle3 = brief.mountModelCard(dom3.root, {
    esc,
    api: async () => stored,
  });
  await new Promise(setImmediate);
  assert.match(dom3.status.innerHTML, /尚未填写小模型密钥/);
  assert.match(dom3.status.innerHTML, /href="#\/auto\/hooks\/ext\/small-model"/);
  handle3.destroy();
});

test("R1 P1-1: per-date seq prevents late GET/POST responses from clobbering dismiss, refresh, or newer ready brief", async () => {
  const { brief } = loadBriefEnv("zh");
  const unconfPayload = {
    date: "2026-12-30", state: "unconfigured", summary: null, finalized_at: null,
    notice: { kind: "unconfigured", code: "no_model", text: "选一个小模型", href: "#/wb/_/settings" },
    can_refresh: false,
  };
  const readyOld = { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
  const readyNew = { date: "2026-12-30", state: "ready", summary: { ...sampleSummary, text: "最新简报内容。" }, finalized_at: null, notice: null, can_refresh: true };

  // 1a. raceDismiss: slow GET resolves after dismissHint -> notice must stay null
  let resolveSlowGet;
  const ctrl1 = brief.createController({
    api: (path, opts) => {
      if (path.startsWith("/api/wb/day-summary?")) {
        return new Promise((resolve) => { resolveSlowGet = () => resolve(unconfPayload); });
      }
      if (path === "/api/wb/day-summary/dismiss") {
        return Promise.resolve({ ...unconfPayload, notice: null });
      }
      throw new Error("unexpected " + path);
    },
  });
  const pGet1 = ctrl1.load("2026-12-30", 0);
  await ctrl1.dismissHint("2026-12-30", 0, "unconfigured");
  resolveSlowGet();
  await pGet1;
  assert.equal(ctrl1.getView("2026-12-30", 0)?.notice, null, "late GET must not resurrect dismissed notice");

  // 1b. raceRefresh: slow GET resolves after user clicks refresh -> writing must not revert to old ready
  let resolveSlowGet2;
  let resolveRefresh2;
  const ctrl2 = brief.createController({
    api: (path) => {
      if (path.startsWith("/api/wb/day-summary?")) {
        return new Promise((resolve) => { resolveSlowGet2 = () => resolve(readyOld); });
      }
      if (path === "/api/wb/day-summary/refresh") {
        return new Promise((resolve) => { resolveRefresh2 = () => resolve({ ...readyOld, state: "writing" }); });
      }
      throw new Error("unexpected " + path);
    },
  });
  const pGet2 = ctrl2.load("2026-12-30", 0);
  const pRef2 = ctrl2.refresh("2026-12-30", 0);
  resolveSlowGet2();
  await pGet2;
  assert.equal(ctrl2.getView("2026-12-30", 0)?.state, "writing", "late GET must not revert optimistic writing state");
  resolveRefresh2();
  await pRef2;
  assert.equal(ctrl2.getView("2026-12-30", 0)?.state, "writing");

  // 1c. raceLateWriting: refresh POST resolves late AFTER SSE load already delivered newer ready brief
  let resolveLatePost;
  const ctrl3 = brief.createController({
    api: (path) => {
      if (path === "/api/wb/day-summary/refresh") {
        return new Promise((resolve) => { resolveLatePost = () => resolve({ ...readyOld, state: "writing" }); });
      }
      if (path.startsWith("/api/wb/day-summary?")) {
        return Promise.resolve(readyNew);
      }
      throw new Error("unexpected " + path);
    },
  });
  const pRef3 = ctrl3.refresh("2026-12-30", 0);
  await ctrl3.load("2026-12-30", 0, { force: true });
  assert.equal(ctrl3.getView("2026-12-30", 0)?.summary?.text, "最新简报内容。");
  resolveLatePost();
  await pRef3;
  assert.equal(ctrl3.getView("2026-12-30", 0)?.state, "ready", "late POST writing must not clobber newer ready brief");
  assert.equal(ctrl3.getView("2026-12-30", 0)?.summary?.text, "最新简报内容。");
});

test("R1 P1-3: point links only allow the 3 api.md routes; notice href uses its own whitelist", () => {
  const { brief } = loadBriefEnv("zh");
  const html = brief.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30",
      state: "ready",
      summary: {
        lang: "zh",
        at: "2026-12-30T14:15:00+08:00",
        text: "测试链接白名单。",
        points: [
          { kind: "done", title: "允许任务", href: "#/auto/memory?file=tasks%2Fdone%2Fa.md", text: "" },
          { kind: "doing", title: "允许对话", href: "#/collie?entry=e12", text: "" },
          { kind: "decide", title: "允许拍板", href: "#/d/e15", text: "" },
          { kind: "blocked", title: "拦截设置", href: "#/settings", text: "" },
        ],
      },
      finalized_at: null,
      notice: null,
      can_refresh: true,
    },
  });
  assert.match(html, /<a href="#\/auto\/memory\?file=tasks%2Fdone%2Fa\.md">允许任务<\/a>/);
  assert.match(html, /<a href="#\/collie\?entry=e12">允许对话<\/a>/);
  assert.match(html, /<a href="#\/d\/e15">允许拍板<\/a>/);
  assert.doesNotMatch(html, /href="#\/settings"/);
  assert.match(html, /卡住：拦截设置<\/li>/);

  // Bare #/collie and #/auto/hooks/ext/small-model must NOT be allowed inside points
  const html2 = brief.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30",
      state: "ready",
      summary: {
        lang: "zh",
        at: "2026-12-30T14:15:00+08:00",
        text: "测试。",
        points: [
          { kind: "done", title: "裸对话", href: "#/collie", text: "" },
          { kind: "doing", title: "小模型页", href: "#/auto/hooks/ext/small-model", text: "" },
        ],
      },
      finalized_at: null,
      notice: null,
      can_refresh: true,
    },
  });
  assert.doesNotMatch(html2, /<a href=/);

  // Notice href rejects arbitrary routes like #/settings and falls back safely
  const noticeHtml = brief.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30",
      state: "unconfigured",
      summary: null,
      finalized_at: null,
      notice: { kind: "unconfigured", code: "off", text: "配置小模型", href: "#/settings" },
      can_refresh: false,
    },
  });
  assert.doesNotMatch(noticeHtml, /href="#\/settings"/);
  assert.match(noticeHtml, /href="#\/auto\/hooks\/ext\/small-model"/);
});

test("R1 P1-4: empty writing keeps single-row layout without skeleton, refreshError renders in footer without red box, cold load reserves height", () => {
  const { brief } = loadBriefEnv("zh");

  // Empty writing -> single state-row, no skeleton
  const writingEmpty = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "writing", summary: null, finalized_at: null, notice: null, can_refresh: true },
  });
  assert.match(writingEmpty, /wb-brief-state-row/);
  assert.match(writingEmpty, /正在更新…/);
  assert.doesNotMatch(writingEmpty, /wb-brief-skel/);

  // Transient refresh error -> bottom row, no top red .wb-brief-err box
  const errWithSummary = brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true, _refreshError: "网络出错" },
  });
  assert.doesNotMatch(errWithSummary, /wb-brief-err/);
  assert.match(errWithSummary, /wb-brief-foot[\s\S]*网络出错[\s\S]*data-wb-brief-refresh/);

  // Cold load when hub supports daily summary -> does NOT flash fallback template sentences
  const coldLoading = brief.renderCard({
    ...baseOpts,
    view: null,
    supported: true,
    loading: true,
  });
  assert.doesNotMatch(coldLoading, /拼句内容/);
  assert.match(coldLoading, /wb-brief-loading/);
});

test("R1 P2-1 & P2-2: mountModelCard preserves unsaved draft across language redraw and offers retry on load error", async () => {
  const { brief } = loadBriefEnv("zh");
  const makeDOM = () => {
    const mk = (id) => {
      const ls = new Map();
      return { id, value: "", disabled: false, hidden: false, innerHTML: "", addEventListener: (t, fn) => ls.set(t, fn), dispatch: (t) => ls.get(t)?.() };
    };
    const provider = mk("wb-brief-provider"), model = mk("wb-brief-model"), save = mk("wb-brief-model-save"), retry = mk("wb-brief-model-retry");
    retry.hidden = true;
    const classes = new Set();
    const status = { innerHTML: "", _html: "", classList: { toggle: (c, on) => on ? classes.add(c) : classes.delete(c), has: (c) => classes.has(c) } };
    const card = {
      isConnected: true, hidden: false,
      querySelector: (s) => ({ "#wb-brief-provider": provider, "#wb-brief-model": model, "#wb-brief-model-save": save, "#wb-brief-model-retry": retry, ".kb-model-status": status }[s] || null),
    };
    return { root: { querySelector: (s) => s === "#wb-brief-model-card" ? card : null }, provider, model, save, retry, status };
  };

  // P2-2: load error shows retry button, clicking retry succeeds
  let failOnce = true;
  const payload = { provider_id: "", model: "", state: "unset", code: "no_model", providers: [{ id: "p1", name: "G1", models: ["M1"] }] };
  const d1 = makeDOM();
  const h1 = brief.mountModelCard(d1.root, {
    esc,
    api: async () => {
      if (failOnce) { failOnce = false; throw new Error("网络断开"); }
      return payload;
    },
  });
  await new Promise(setImmediate);
  assert.equal(d1.retry.hidden, false, "retry button should appear on load failure");
  assert.match(d1.status.innerHTML, /网络断开/);
  d1.retry.dispatch("click");
  await new Promise(setImmediate);
  assert.equal(d1.retry.hidden, true);
  assert.equal(d1.status.innerHTML, "未选择小模型");

  // P2-1: unsaved draft captured & restored across language redraw
  d1.provider.value = "p1"; d1.provider.dispatch("change");
  d1.model.value = "M1"; d1.model.dispatch("change");
  const draft = h1.captureDraft();
  assert.deepEqual(plain(draft), { edited: true, provider_id: "p1", model: "M1" });
  h1.destroy();

  const d2 = makeDOM();
  const h2 = brief.mountModelCard(d2.root, { esc, api: async () => payload, initialDraft: draft });
  await new Promise(setImmediate);
  assert.equal(d2.provider.value, "p1");
  assert.equal(d2.model.value, "M1");
  assert.equal(d2.save.disabled, false);
  h2.destroy();
});

test("R1 P1-2: minute clock ticks do not poll /api/wb/day-summary when date and day_summary_rev are unchanged", async () => {
  let clockCb = null;
  const fetches = [];
  const makeEl = () => ({
    innerHTML: "", textContent: "", hidden: false, classList: { toggle() {} },
    addEventListener() {}, removeEventListener() {},
    querySelector() { return null; }, querySelectorAll() { return []; },
  });
  const ctx = vm.createContext({
    location: { hash: "" }, history: { state: null },
    addEventListener() {}, removeEventListener() {},
    document: { hidden: false, activeElement: null },
    URLSearchParams, AbortController, console, Intl,
    setInterval(fn) { clockCb = fn; return 1; },
    clearInterval() {},
  });
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const f of ["main-route.js", "i18n.js", "i18n-workbench.js", "workbench-text.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today-brief.js", "workbench-today.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${f}`, import.meta.url), "utf8"), ctx);
  }
  const today = ctx.window.duomuWorkbenchToday.mount({
    api: async (path) => {
      fetches.push(path);
      if (path.startsWith("/api/wb/day-summary?")) {
        return { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
      }
      if (path === "/api/super/timers") return { timers: [] };
      if (path.startsWith("/api/super/memory")) return { files: [] };
      return {};
    },
    esc, ico, toast() {},
    snapshot: () => ({ day_summary_rev: 1, pending: [], entries: [], workers: [], inbox: { convs: [] } }),
    arrange: () => [],
  });
  today.show(makeEl(), { groups: [], modules: [] });
  await new Promise(setImmediate);
  const initialBriefCalls = fetches.filter((p) => p.startsWith("/api/wb/day-summary?")).length;
  assert.equal(initialBriefCalls, 1);

  // Simulate 10 minute ticks with unchanged date & day_summary_rev
  for (let i = 0; i < 10; i++) clockCb();
  await new Promise(setImmediate);
  const afterTicksCalls = fetches.filter((p) => p.startsWith("/api/wb/day-summary?")).length;
  assert.equal(afterTicksCalls, 1, "10 minute ticks must not poll /api/wb/day-summary");
  today.hide();
});

test("R2 P1-1: failed reload during refresh exits writing with reason and recovers on online/visibility/snapshot without polling", async () => {
  const { brief } = loadBriefEnv("zh");
  const toasts = [];
  let postReject = null;
  let getMode = "ready";
  let getCalls = 0;
  const ready1 = { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
  const ready2 = { date: "2026-12-30", state: "ready", summary: { text: "恢复后的新简报", at: "2026-12-30T14:30:00+08:00", points: [] }, finalized_at: null, notice: null, can_refresh: true };
  const ctrl = brief.createController({
    onChange() {},
    toast: (msg, kind) => toasts.push({ msg, kind }),
    api: async (path, opts) => {
      if (path.includes("/refresh")) {
        return new Promise((_, reject) => { postReject = reject; });
      }
      getCalls++;
      if (getMode === "offline") throw new TypeError("Failed to fetch");
      return getMode === "ready2" ? ready2 : ready1;
    },
  });

  await ctrl.load("2026-12-30", 0);
  assert.equal(ctrl.getView("2026-12-30", 0).state, "ready");

  // Click refresh (enters writing), then rev-triggered reload fails offline
  const refreshP = ctrl.refresh("2026-12-30", 0);
  assert.equal(ctrl.getView("2026-12-30", 0).state, "writing");
  getMode = "offline";
  await ctrl.load("2026-12-30", 0, { force: true });

  // Must exit writing immediately, restore previous ready view, show toast reason, and mark stale
  const afterFail = ctrl.getView("2026-12-30", 0);
  assert.equal(afterFail.state, "ready", "must exit writing when forced reload fails");
  assert.equal(afterFail.summary.text, sampleSummary.text);
  assert.equal(afterFail._refreshError || "", "", "error should go to toast so footer height does not jump");
  assert.ok(toasts.some((t) => /Failed to fetch/.test(t.msg)), "must report failure reason via toast");
  assert.equal(ctrl.needsRetry?.("2026-12-30", 0), true, "failed date must be marked stale for recovery");

  // Late POST failure from invalidated seq must be ignored
  postReject(new Error("old post failed"));
  await refreshP;
  assert.equal(ctrl.getView("2026-12-30", 0).state, "ready");

  // Network recovers -> retryStale loads fresh brief and clears stale flag
  getMode = "ready2";
  await ctrl.retryStale("2026-12-30", 0);
  assert.equal(ctrl.getView("2026-12-30", 0).summary.text, "恢复后的新简报");
  assert.equal(ctrl.needsRetry("2026-12-30", 0), false);
  const callsAfterRecover = getCalls;
  await ctrl.retryStale("2026-12-30", 0);
  assert.equal(getCalls, callsAfterRecover, "second retryStale after recovery must be a no-op");
});

test("R2 P1-1 & P2-1: Today retries failed first load on online/visibility/snapshot without polling, and old hub yesterday sends 0 brief GETs", async () => {
  let clockCb = null;
  const winListeners = new Map();
  const docListeners = new Map();
  const fetches = [];
  let offline = true;
  let dayClickTarget = null;
  const elListeners = new Map();
  const container = {
    innerHTML: "", textContent: "", hidden: false, classList: { toggle() {} },
    addEventListener(type, fn) { elListeners.set(type, fn); },
    removeEventListener(type) { elListeners.delete(type); },
    querySelector() { return null; }, querySelectorAll() { return []; },
  };
  const doc = {
    hidden: false, activeElement: null,
    addEventListener(type, fn) { docListeners.set(type, fn); },
    removeEventListener(type) { docListeners.delete(type); },
  };
  const ctx = vm.createContext({
    location: { hash: "" }, history: { state: null },
    addEventListener(type, fn) { winListeners.set(type, fn); },
    removeEventListener(type) { winListeners.delete(type); },
    document: doc,
    URLSearchParams, AbortController, console, Intl,
    setInterval(fn) { clockCb = fn; return 1; },
    clearInterval() {},
  });
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const f of ["main-route.js", "i18n.js", "i18n-workbench.js", "workbench-text.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today-brief.js", "workbench-today.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${f}`, import.meta.url), "utf8"), ctx);
  }

  let snap = { day_summary_rev: 1, pending: [], entries: [], workers: [], inbox: { convs: [] } };
  const today = ctx.window.duomuWorkbenchToday.mount({
    api: async (path) => {
      fetches.push(path);
      if (path.startsWith("/api/wb/day-summary?")) {
        if (offline) throw new TypeError("Failed to fetch");
        return { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
      }
      if (path === "/api/super/timers") return { timers: [] };
      if (path.startsWith("/api/super/memory")) return { files: [] };
      return {};
    },
    esc, ico, toast() {},
    snapshot: () => snap,
    arrange: () => [],
  });

  today.show(container, { groups: [], modules: [] });
  await new Promise(setImmediate);
  const briefCount = () => fetches.filter((p) => p.startsWith("/api/wb/day-summary?")).length;
  assert.equal(briefCount(), 1, "first load attempted once");

  // Minute ticks while offline must NOT poll
  for (let i = 0; i < 5; i++) clockCb();
  await new Promise(setImmediate);
  assert.equal(briefCount(), 1, "clock ticks must not retry failed brief");

  // online event recovers even with unchanged day_summary_rev
  offline = false;
  assert.equal(typeof winListeners.get("online"), "function", "must subscribe to window online event");
  winListeners.get("online")();
  await new Promise(setImmediate);
  assert.equal(briefCount(), 2, "online event must retry stale brief once");
  assert.match(container.innerHTML, /网关重连/, "recovered brief must render");

  // Subsequent online / visibilitychange / refresh snapshot with same rev must NOT re-fetch
  winListeners.get("online")();
  assert.equal(typeof docListeners.get("visibilitychange"), "function", "must subscribe to document visibilitychange");
  docListeners.get("visibilitychange")();
  today.refresh();
  await new Promise(setImmediate);
  assert.equal(briefCount(), 2, "no extra GETs after recovery");
  today.hide();

  // P2-1: Old hub (no day_summary_rev) clicking Yesterday must NOT call /api/wb/day-summary
  fetches.length = 0;
  snap = { pending: [], entries: [], workers: [], inbox: { convs: [] } };
  today.show(container, { groups: [], modules: [] });
  await new Promise(setImmediate);
  assert.equal(briefCount(), 0, "old hub Today sends 0 brief GETs");
  dayClickTarget = { dataset: { wbAgendaDay: "-1" } };
  elListeners.get("click")({
    button: 0,
    target: { closest: (sel) => (sel === "[data-wb-agenda-day]" ? dayClickTarget : null) },
  });
  await new Promise(setImmediate);
  assert.equal(briefCount(), 0, "old hub clicking Yesterday must send 0 brief GETs");
  today.hide();
});

test("R2 P1-2: refresh network error uses toast (0px jump), localStorage caches view & saved height placeholder", async () => {
  const store = new Map();
  const localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => { store.set(k, String(v)); },
    removeItem: (k) => { store.delete(k); },
  };
  const makeCtx = (lang = "en", innerWidth = 390) => {
    const ctx = vm.createContext({
      console, URLSearchParams, AbortController, localStorage, innerWidth,
      location: { pathname: "/" },
    });
    ctx.globalThis = ctx;
    ctx.window = ctx;
    for (const f of ["i18n.js", "i18n-workbench.js", "workbench-today-brief.js"]) {
      vm.runInContext(readFileSync(new URL(`../../web/${f}`, import.meta.url), "utf8"), ctx);
    }
    ctx.DuomuI18n.setLang(lang);
    return ctx.window.duomuWorkbenchTodayBrief;
  };

  const b1 = makeCtx("en", 390);
  const toasts = [];
  const ready = { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
  const c1 = b1.createController({
    onChange() {},
    toast: (msg, kind) => toasts.push({ msg, kind }),
    api: async (path) => {
      if (path.includes("/refresh")) throw new Error("TypeError: Failed to fetch because device is offline right now");
      return ready;
    },
  });
  await c1.load("2026-12-30", 0);
  c1.rememberHeight(0, 218.94);

  // Offline refresh error -> toast, NO _refreshError in view (keeps footer height identical!)
  await c1.refresh("2026-12-30", 0);
  assert.equal(c1.getView("2026-12-30", 0).state, "ready");
  assert.equal(c1.getView("2026-12-30", 0)._refreshError || "", "");
  assert.ok(toasts.some((t) => /Failed to fetch/.test(t.msg)));

  // Cold reload (new controller on same localStorage): cached view hydrates immediately!
  const b2 = makeCtx("en", 390);
  const c2 = b2.createController({ onChange() {}, api: async () => new Promise(() => {}) });
  assert.equal(c2.getView("2026-12-30", 0)?.summary?.text, sampleSummary.text, "cached view must hydrate on cold open");
  assert.equal(c2.getSavedHeight(0), 218.94, "saved height must hydrate on cold open");

  // New date with no cached view uses savedHeight placeholder (0px jump)
  const htmlSized = b2.renderCard({
    day: 0, briefPaw: "<svg></svg>", title: "Duomu · Today's brief",
    fallbackHTML: "<p>fallback</p>", briefOpen: false, view: null,
    supported: true, loading: true, savedHeight: 218.94,
    esc, ico, formatTime: () => "14:15", formatFinalized: () => "Dec 30 04:00",
  });
  assert.match(htmlSized, /min-height:\s*218\.94px/);
  assert.match(htmlSized, /is-brief-loading/);

  // Compact savedHeight (72px for `none`) uses 1 skeleton line so it fits within 72px
  const htmlCompact = b2.renderCard({
    day: 0, briefPaw: "<svg></svg>", title: "Duomu · Today's brief",
    fallbackHTML: "<p>fallback</p>", briefOpen: false, view: null,
    supported: true, loading: true, savedHeight: 72,
    esc, ico, formatTime: () => "14:15", formatFinalized: () => "Dec 30 04:00",
  });
  assert.match(htmlCompact, /min-height:\s*72px/);
  assert.equal((htmlCompact.match(/class="skel-line"/g) || []).length, 1);

  // invalidate() clears cached views from localStorage
  c2.invalidate();
  const c3 = makeCtx("en", 390).createController({ onChange() {}, api: async () => new Promise(() => {}) });
  assert.equal(c3.getView("2026-12-30", 0), null, "invalidate must clear persisted views");
});

test("R2 Item 4: point links recognize both #/collie?entry= and #/duomu?entry= and reuse duomuMainRoute when present", () => {
  const mkSummary = (points) => ({ text: "总起", at: "2026-12-30T14:15:00+08:00", points });
  const baseOpts = {
    day: 0, briefPaw: "<svg></svg>", title: "Duomu · 今日简报",
    fallbackHTML: "<p>fallback</p>", briefOpen: false,
    esc, ico, formatTime: () => "14:15", formatFinalized: () => "12月30日 04:00",
  };

  // Without duomuMainRoute (current main): both #/collie?entry= and #/duomu?entry= work; bare routes rejected
  const { brief: bNoRoute } = loadBriefEnv("zh");
  const htmlNoRoute = bNoRoute.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30", state: "ready", finalized_at: null, notice: null, can_refresh: true,
      summary: mkSummary([
        { kind: "doing", title: "旧地址", href: "#/collie?entry=e12", text: "" },
        { kind: "doing", title: "新地址", href: "#/duomu?entry=e34", text: "" },
        { kind: "doing", title: "裸旧地址", href: "#/collie", text: "" },
        { kind: "doing", title: "裸新地址", href: "#/duomu", text: "" },
      ]),
    },
  });
  assert.match(htmlNoRoute, /<a href="#\/collie\?entry=e12">旧地址<\/a>/);
  assert.match(htmlNoRoute, /<a href="#\/duomu\?entry=e34">新地址<\/a>/);
  assert.doesNotMatch(htmlNoRoute, /<a [^>]*>裸旧地址<\/a>/);
  assert.doesNotMatch(htmlNoRoute, /<a [^>]*>裸新地址<\/a>/);

  // With globalThis.duomuMainRoute (main-route.js): reuses canonical + entryLink
  const { brief: bWithRoute, ctx: cWithRoute } = loadBriefEnv("zh");
  cWithRoute.duomuMainRoute = {
    home: "#/duomu",
    entryLink: /^#\/duomu\?entry=(e\d+)$/,
    canonical: (h) => (h === "#/collie" || h.startsWith("#/collie?") ? "#/duomu" + h.slice("#/collie".length) : h),
  };
  const htmlWithRoute = bWithRoute.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30", state: "ready", finalized_at: null, notice: null, can_refresh: true,
      summary: mkSummary([
        { kind: "doing", title: "旧地址转规范", href: "#/collie?entry=e56", text: "" },
        { kind: "doing", title: "新地址直通", href: "#/duomu?entry=e78", text: "" },
        { kind: "doing", title: "裸新地址", href: "#/duomu", text: "" },
      ]),
    },
  });
  assert.match(htmlWithRoute, /<a href="#\/duomu\?entry=e56">旧地址转规范<\/a>/);
  assert.match(htmlWithRoute, /<a href="#\/duomu\?entry=e78">新地址直通<\/a>/);
  assert.doesNotMatch(htmlWithRoute, /<a [^>]*>裸新地址<\/a>/);

  // #t103396: empty href renders plain text without <a>, underline, clickability, or tabindex
  const htmlEmptyHref = bWithRoute.renderCard({
    ...baseOpts,
    view: {
      date: "2026-12-30", state: "ready", finalized_at: null, notice: null, can_refresh: true,
      summary: mkSummary([
        { kind: "done", title: "无卡片的会话进展", href: "", text: "已完成处理。" },
        { kind: "doing", title: "带链接的进展", href: "#/duomu?entry=e99", text: "推进中。" },
      ]),
    },
  });
  assert.match(htmlEmptyHref, /<li>已结案：无卡片的会话进展 已完成处理。<\/li>/);
  assert.doesNotMatch(htmlEmptyHref, /<a [^>]*>无卡片的会话进展<\/a>/);
  assert.doesNotMatch(htmlEmptyHref, /tabindex[^>]*>无卡片的会话进展/);
  assert.match(htmlEmptyHref, /<li>推进中：<a href="#\/duomu\?entry=e99">带链接的进展<\/a> 推进中。<\/li>/);
});

test("R2 #t103349: 409 read_only keeps previous summary, exits writing, sends 0 extra GETs, and shows zh/en read-only message", async () => {
  for (const [lang, expectedRe] of [
    ["zh", /只读.*主站/],
    ["en", /read-only.*primary/i],
  ]) {
    const { brief } = loadBriefEnv(lang);
    const toasts = [];
    let getCalls = 0;
    const ready = { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
    const ctrl = brief.createController({
      onChange() {},
      toast: (msg, kind) => toasts.push({ msg, kind }),
      api: async (path) => {
        if (path.includes("/refresh")) {
          const err = new Error("HTTP 409");
          err.status = 409;
          err.data = { code: "read_only" };
          throw err;
        }
        getCalls++;
        return ready;
      },
    });
    await ctrl.load("2026-12-30", 0);
    assert.equal(getCalls, 1);

    await ctrl.refresh("2026-12-30", 0);
    const view = ctrl.getView("2026-12-30", 0);
    assert.equal(view.state, "ready", `${lang}: must not stay in writing`);
    assert.equal(view.summary.text, sampleSummary.text, `${lang}: must preserve previous summary`);
    assert.equal(view._refreshError || "", "", `${lang}: must not inject footer error row`);
    assert.equal(getCalls, 1, `${lang}: 409 read_only must not trigger extra GET`);
    assert.equal(toasts.length, 1);
    assert.match(toasts[0].msg, expectedRe, `${lang}: must show localized read-only guidance`);
  }
});

test("R3 P1-1 (continuous failure): 20 snapshot pushes during continuous 500s trigger at most 1 retry GET, while online recovers immediately", async () => {
  const winListeners = new Map();
  const docListeners = new Map();
  const fetches = [];
  let failing = true;
  const container = {
    innerHTML: "", textContent: "", hidden: false, classList: { toggle() {} },
    addEventListener() {}, removeEventListener() {},
    querySelector() { return null; }, querySelectorAll() { return []; },
  };
  const doc = {
    hidden: false, activeElement: null,
    addEventListener(type, fn) { docListeners.set(type, fn); },
    removeEventListener(type) { docListeners.delete(type); },
  };
  const ctx = vm.createContext({
    location: { hash: "" }, history: { state: null },
    addEventListener(type, fn) { winListeners.set(type, fn); },
    removeEventListener(type) { winListeners.delete(type); },
    document: doc,
    URLSearchParams, AbortController, console, Intl, Date,
    setInterval() { return 1; },
    clearInterval() {},
  });
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const f of ["main-route.js", "i18n.js", "i18n-workbench.js", "workbench-text.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today-brief.js", "workbench-today.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${f}`, import.meta.url), "utf8"), ctx);
  }
  const snap = { day_summary_rev: 1, pending: [], entries: [], workers: [], inbox: { convs: [] } };
  const today = ctx.window.duomuWorkbenchToday.mount({
    api: async (path) => {
      fetches.push(path);
      if (path.startsWith("/api/wb/day-summary?")) {
        if (failing) { const e = new Error("HTTP 500"); e.status = 500; throw e; }
        return { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
      }
      if (path === "/api/super/timers") return { timers: [] };
      if (path.startsWith("/api/super/memory")) return { files: [] };
      return {};
    },
    esc, ico, toast() {},
    snapshot: () => snap,
    arrange: () => [],
  });
  const briefCount = () => fetches.filter((p) => p.startsWith("/api/wb/day-summary?")).length;

  today.show(container, { groups: [], modules: [] });
  await new Promise(setImmediate);
  assert.equal(briefCount(), 1, "initial GET attempted once");

  // 20 snapshot pushes while API keeps failing 500 -> at most 1 retry GET
  for (let i = 0; i < 20; i++) {
    today.refresh();
    await new Promise(setImmediate);
  }
  assert.ok(briefCount() <= 2, `20 snapshot pushes during continuous 500 must trigger at most 1 retry GET (got ${briefCount() - 1})`);

  // online event is not blocked by snapshot cooldown and recovers immediately
  failing = false;
  winListeners.get("online")();
  await new Promise(setImmediate);
  assert.match(container.innerHTML, /网关重连/, "online event must recover immediately without waiting for snapshot cooldown");
  today.hide();
});

test("R3 P1-1 (slow API): rapid snapshot pushes never abort an in-flight retry GET, and queued online retry runs once after failure", async () => {
  const winListeners = new Map();
  let briefCalls = 0;
  let abortedCount = 0;
  let pendingResolve = null;
  let pendingReject = null;
  let mode = "fail_first";
  const container = {
    innerHTML: "", textContent: "", hidden: false, classList: { toggle() {} },
    addEventListener() {}, removeEventListener() {},
    querySelector() { return null; }, querySelectorAll() { return []; },
  };
  const doc = { hidden: false, activeElement: null, addEventListener() {}, removeEventListener() {} };
  const ctx = vm.createContext({
    location: { hash: "" }, history: { state: null },
    addEventListener(type, fn) { winListeners.set(type, fn); },
    removeEventListener(type) { winListeners.delete(type); },
    document: doc,
    URLSearchParams, AbortController, console, Intl, Date,
    setInterval() { return 1; },
    clearInterval() {},
  });
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const f of ["main-route.js", "i18n.js", "i18n-workbench.js", "workbench-text.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today-brief.js", "workbench-today.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${f}`, import.meta.url), "utf8"), ctx);
  }
  const snap = { day_summary_rev: 1, pending: [], entries: [], workers: [], inbox: { convs: [] } };
  const readyPayload = { date: "2026-12-30", state: "ready", summary: sampleSummary, finalized_at: null, notice: null, can_refresh: true };
  const today = ctx.window.duomuWorkbenchToday.mount({
    api: async (path, opts) => {
      if (path.startsWith("/api/wb/day-summary?")) {
        briefCalls++;
        if (opts?.signal) opts.signal.addEventListener("abort", () => { abortedCount++; });
        if (mode === "fail_first") throw new TypeError("Failed to fetch");
        if (mode === "slow") {
          return new Promise((res, rej) => { pendingResolve = res; pendingReject = rej; });
        }
        return readyPayload;
      }
      if (path === "/api/super/timers") return { timers: [] };
      if (path.startsWith("/api/super/memory")) return { files: [] };
      return {};
    },
    esc, ico, toast() {},
    snapshot: () => snap,
    arrange: () => [],
  });

  today.show(container, { groups: [], modules: [] });
  await new Promise(setImmediate);
  assert.equal(briefCalls, 1);

  // Start slow retry GET, then flood 20 snapshot pushes while it is still in flight
  mode = "slow";
  for (let i = 0; i < 20; i++) {
    today.refresh();
  }
  assert.equal(briefCalls, 2, "must start only 1 retry GET while in flight");
  assert.equal(abortedCount, 0, "snapshot pushes must never abort an in-flight retry GET");

  // If online arrives while slow retry GET is in flight and that GET fails, one follow-up runs right after
  winListeners.get("online")();
  assert.equal(briefCalls, 2, "online must not abort in-flight GET either");
  assert.equal(abortedCount, 0);
  mode = "ok";
  pendingReject(new TypeError("timed out"));
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(briefCalls, 3, "queued online retry must run once right after in-flight GET fails");
  assert.match(container.innerHTML, /网关重连/, "brief must render once follow-up completes");
  today.hide();
});

test("a decision is called what the waiting list calls it and never stops halfway", () => {
  const { ctx, brief } = loadBriefEnv();
  const shown = (title, kind = "decide") => brief.renderCard({
    ...baseOpts,
    view: { date: "2026-12-30", state: "ready", summary: { ...sampleSummary, points: [{ kind, title, href: "#/d/e15", text: "" }] }, finalized_at: null, notice: null, can_refresh: true },
  }).match(/<a href="#\/d\/e15">(.*?)<\/a>/)[1];
  const listed = (title) => ctx.window.duomuWorkbenchText.title(title);
  const long = "这一段很长的说明没有冒号也不分段".repeat(4);

  for (const [raw, want] of [
    ["按团队放行可以做，不用申请新权限：演示团队的人能认出来，外包、外部人员和查不到团队的都不放行", "按团队放行可以做，不用申请新权限"],
    ["灰度窗口选哪个？", "灰度窗口选哪个？"],
    ["Ship tonight or tomorrow: tonight is quieter, tomorrow has more people around", "Ship tonight or tomorrow"],
  ]) {
    assert.equal(shown(raw), want);
    assert.equal(shown(raw), listed(raw));
  }
  assert.equal(shown("导出要不要改成每天一次？" + long), "导出要不要改成每天一次？");
  assert.equal(shown("导出改成每天一次。" + long), "导出改成每天一次");

  // Half an answer must not read as the answer.
  assert.equal(shown("不建议现在做，" + long), "不建议现在做…");
  assert.equal(shown("要不要先上旧方案，还是" + long), "要不要先上旧方案…");
  assert.equal(shown("不建议现在做；" + long), "不建议现在做…");
  // The hub cuts a long summary before the page sees it.
  assert.equal(shown("移动端的输入框可以再矮一点，不影响按钮和字号，图是用演示数据截的真机还没 …"), "移动端的输入框可以再矮一点，不影响按钮和字号…");
  assert.equal(shown("再等等，看看有没有人反对…"), "再等等，看看有没有人反对…"); // it says so itself

  // It is never left out for want of a name.
  for (const empty of ["", "  ", "[image: /tmp/a.png]"]) assert.equal(shown(empty), "等待确认");
  assert.equal(shown("，" + long), listed("，" + long));
  assert.equal(shown("。！" + long), listed("。！" + long));
  assert.equal(shown(long), listed(long)); // nowhere to stop

  // An address or a bracket is not a place to stop.
  assert.equal(shown("看一下 example.com/list?page=2 这一页，" + long), "看一下 example.com/list?page=2 这一页…");
  assert.equal(shown("Ask e.g. the owner first, " + "then wait for everybody else to answer ".repeat(3)), "Ask e.g. the owner first…");
  assert.equal(shown("按团队放行（含外包，不含访客）可以做，" + long), "按团队放行（含外包，不含访客）可以做…");
  assert.equal(shown("按团队放行（含外包，" + long), listed("按团队放行（含外包，" + long));
  assert.equal(shown("重连：弱网压测", "doing"), "重连：弱网压测");
});
