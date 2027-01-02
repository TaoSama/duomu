import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const root = path.resolve(import.meta.dirname, "../..");

function loadI18n(lang) {
  const ctx = {
    console,
    Date,
    Intl,
    Math,
    Number,
    String,
    RegExp,
    Object,
    Array,
    Map,
    Set,
    JSON,
    localStorage: { getItem: () => lang, setItem() {} },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN" },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.createContext(ctx);
  for (const rel of ["web/i18n.js", "web/i18n-server.js"]) {
    vm.runInContext(fs.readFileSync(path.join(root, rel), "utf8"), ctx, { filename: rel });
  }
  return ctx.DuomuI18n;
}

const hasChinese = (s) => /[\u4e00-\u9fff]/.test(s);

test("small-model truncation errors localize cleanly in Chinese and English", () => {
  const zh = loadI18n("zh");
  const en = loadI18n("en");

  const serverSamples = [
    "输出达到长度上限被截断",
    "输出触发安全策略被截断",
    "输出未完成被截断",
    "生成未完成（达到长度上限被截断），请重试或缩短输入后继续",
    "生成未完成（内容触发安全策略被截断）",
    "生成未完成（模型异常中止：incomplete）",
    "生成未完成（模型异常中止）",
    "主通道及 2 个备用通道均失败（输出达到长度上限被截断）",
  ];

  for (const sample of serverSamples) {
    assert.equal(zh.localizeServerText(sample), sample);
    const out = en.localizeServerText(sample);
    assert.notEqual(out, sample, `expected English translation for: ${sample}`);
    assert.equal(hasChinese(out), false, `English localizeServerText leaked Chinese: ${sample} -> ${out}`);
    assert.match(out, /cut off/i);
  }

  const alertSamples = [
    "连续失败 3 次（10:00–10:05）；使用方：飞书规则「Alerts」；最近报错：输出达到长度上限被截断；建议：到「自动化 → 接入 → 小模型」检查配置或切换模型",
    "主通道及 1 个备用通道均失败（输出达到长度上限被截断）",
    "主通道及 1 个备用通道均失败（上游返回 HTTP 429（请求限流或额度不足））",
  ];

  for (const sample of alertSamples) {
    assert.equal(zh.localizeAlertText(sample), sample);
    const out = en.localizeAlertText(sample);
    assert.notEqual(out, sample, `expected English alert translation for: ${sample}`);
    assert.equal(hasChinese(out), false, `English localizeAlertText leaked Chinese: ${sample} -> ${out}`);
  }
});

test("connection-test result message follows UI language switch without retesting", async () => {
  let storedLang = "zh";
  const listeners = {};
  const host = {
    isConnected: true,
    innerHTML: "",
    addEventListener(ev, fn) { listeners[ev] = fn; },
    querySelector: () => null,
  };
  const ctx = {
    console,
    Date,
    Intl,
    Math,
    Number,
    String,
    RegExp,
    Object,
    Array,
    Map,
    Set,
    JSON,
    localStorage: {
      getItem: () => storedLang,
      setItem: (_k, v) => { storedLang = v; },
    },
    navigator: { language: "zh-CN" },
    document: { documentElement: { lang: "zh-CN", dataset: {} } },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.createContext(ctx);
  for (const rel of ["web/i18n.js", "web/i18n-server.js", "web/i18n-triggers.js", "web/ext-small-model.js"]) {
    vm.runInContext(fs.readFileSync(path.join(root, rel), "utf8"), ctx, { filename: rel });
  }

  let testResponse = {
    ok: false,
    error: "生成未完成（达到长度上限被截断），请重试或缩短输入后继续",
  };
  const ctrl = ctx.duomuSmallModel.createController({
    api: async (url) => {
      if (url === "/api/ext/small-model/providers") {
        return {
          providers: [{
            id: "sm_1",
            name: "ProviderA",
            protocol: "openai_chat",
            base_url: "https://api.example.invalid/v1",
            models: ["think-mini"],
            default_model: "think-mini",
            has_api_key: true,
          }],
          ref_counts: {},
          machines: [{ id: "", name: "hub", local: true, online: true }],
          default_machine: "",
        };
      }
      if (url === "/api/ext/small-model/test") return testResponse;
      return {};
    },
    toast() {},
    busy() {},
    ask: async () => true,
  });

  ctrl.bind(host, { skipFetch: true });
  await ctrl.refresh(true);

  const testBtn = { hasAttribute: (a) => a === "data-sm-test", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? testBtn : null) } });

  assert.ok(host.innerHTML.includes("连通失败：生成未完成（达到长度上限被截断），请重试或缩短输入后继续"));

  ctx.DuomuI18n.setLang("en");
  ctrl.draw();
  assert.ok(host.innerHTML.includes("Connection failed: Response cut off at output token limit — try again or shorten the input"),
    `expected English connection-test error after language switch, got: ${host.innerHTML}`);

  ctx.DuomuI18n.setLang("zh");
  ctrl.draw();
  assert.ok(host.innerHTML.includes("连通失败：生成未完成（达到长度上限被截断），请重试或缩短输入后继续"),
    `expected Chinese connection-test error after switching back, got: ${host.innerHTML}`);

  // Success message also follows language switch.
  testResponse = { ok: true, latency_ms: 42, reply: "OK" };
  await listeners.click({ target: { closest: (s) => (s === "button" ? testBtn : null) } });
  assert.ok(host.innerHTML.includes("连通成功 · 42ms · OK"));

  ctx.DuomuI18n.setLang("en");
  ctrl.draw();
  assert.ok(host.innerHTML.includes("Connected · 42ms · OK"),
    `expected English connection-test success after language switch, got: ${host.innerHTML}`);
});
