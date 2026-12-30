import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

test("workbench view renders a plain-text summary before sections and displays validated tones", async () => {
  const context = vm.createContext({
    window: {},
    document: { querySelector: () => ({}), addEventListener() {} },
    AbortController,
    setInterval: () => 0,
    clearInterval() {},
  });
  for (const file of ["markdown.js", "rich-content.js", "time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
  }
  const main = { innerHTML: "", contains: () => false };
  const section = { title: "设备", rows: [{ kind: "metric", label: "在线", value: "4", tone: "ok" },
    { kind: "text", label: "低电量", tone: "warn" },
    { kind: "text", label: "传感器", value: "离线", tone: "bad" },
    { kind: "text", label: "旧扩展", value: "就绪" }] };
  let payload = { version: 1, summary: "<b>今日概况</b>", updated_at: "2026-11-30T12:41:00+08:00", sections: [section] };
  const wb = context.window.duomuWorkbenchViews.mount({
    esc: context.window.duomuMarkdown.esc,
    async api() { return { state: "ready", view: payload }; },
  });
  const render = async () => {
    wb.showExtension({ id: "fixture", title: "家庭", ext_view: { name: "Home Assistant", machine: "sample-mini" } }, main);
    await new Promise(setImmediate);
    wb.hideExtension();
    return main.innerHTML;
  };

  const content = await render();
  assert.match(content, /<h1 class="wb-ext-title">家庭<\/h1>[\s\S]*<time datetime="2026-11-30T12:41:00\+08:00"[^>]*>\d+ 天前<\/time>更新/);
  assert.doesNotMatch(content, /Home Assistant|sample-mini/);
  assert.match(content, /<\/time>[\s\S]*<p class="wb-ext-summary">&lt;b&gt;今日概况&lt;\/b&gt;<\/p>[\s\S]*<h2>设备<\/h2>/);
  assert.match(content, /<dt><span>在线<\/span><\/dt>\s*<dd data-tone="ok"><b>4<\/b>/);
  assert.match(content, /class="wb-ext-label" data-tone="warn">低电量/);
  assert.match(content, /class="wb-ext-reading" data-tone="bad">离线/);
  assert.match(content, /class="wb-ext-reading">就绪/);

  payload = { version: 1, sections: [{ title: "旧视图", rows: [{ kind: "text", label: "仍可读取" }] }] };
  const legacy = await render();
  assert.doesNotMatch(legacy, /wb-ext-summary|data-tone/);
  assert.match(legacy, /<h2>旧视图<\/h2>[\s\S]*仍可读取/);
});
