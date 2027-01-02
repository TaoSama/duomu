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
