import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";
import { findDesktopTouchSizes } from "../check-design-system.mjs";

const readWeb = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

function loadTooltipModule() {
  const window = { addEventListener() {} };
  vm.runInNewContext(readWeb("app-icon-tooltip.js"), { window });
  return window.duomuIconTooltip;
}

test("icon tooltip positions above by default and clamps to viewport edges", () => {
  const { computePosition } = loadTooltipModule();
  const vp = { width: 960, height: 800 };

  // Centered above in normal space.
  const mid = computePosition({ left: 400, top: 300, right: 432, bottom: 332, width: 32, height: 32 }, { width: 80, height: 28 }, vp);
  assert.deepEqual({ ...mid }, { left: 376, top: 264, placement: "top" });

  // Left-edge dock button clamps to 8px margin.
  const leftEdge = computePosition({ left: 8, top: 720, right: 40, bottom: 752, width: 32, height: 32 }, { width: 96, height: 28 }, vp);
  assert.deepEqual({ ...leftEdge }, { left: 8, top: 684, placement: "top" });

  // Right-edge button clamps to vw - tipW - 8.
  const rightEdge = computePosition({ left: 924, top: 400, right: 956, bottom: 432, width: 32, height: 32 }, { width: 120, height: 28 }, vp);
  assert.deepEqual({ ...rightEdge }, { left: 832, top: 364, placement: "top" });

  // Top-edge button flips below.
  const topEdge = computePosition({ left: 300, top: 10, right: 332, bottom: 42, width: 32, height: 32 }, { width: 80, height: 28 }, vp);
  assert.deepEqual({ ...topEdge }, { left: 276, top: 50, placement: "bottom" });
});

test("tipText resolves data-tip or aria-label and suppresses disabled, busy, or done buttons", () => {
  const { tipText } = loadTooltipModule();
  assert.equal(tipText({ dataset: { tip: "复制" }, getAttribute: () => "Copy" }), "复制");
  assert.equal(tipText({ dataset: { tip: "" }, getAttribute: (k) => (k === "aria-label" ? "生成分享图" : null) }), "生成分享图");
  assert.equal(tipText({ disabled: true, dataset: { tip: "复制" } }), "");
  assert.equal(tipText({ dataset: { tip: "生成分享图" }, getAttribute: (k) => (k === "aria-busy" ? "true" : null) }), "");
  assert.equal(tipText({ dataset: { tip: "引用到主会话" }, classList: { contains: (c) => c === "done" } }), "");
});

test("all pure-icon message and prompt buttons use data-tip without native title and suppress ancestor title", () => {
  const promptWin = { duomuIcons: { svg: (name) => `<svg data-icon="${name}"></svg>` } };
  vm.runInNewContext(readWeb("prompt-buttons.js"), { window: promptWin });
  const promptHtml = promptWin.duomuPromptButtons.buttons(Object.keys(promptWin.duomuPromptButtons.presets), "message");
  assert.match(promptHtml, /^<span class="prompt-buttons prompt-buttons-message" title="">/);
  const promptBtns = [...promptHtml.matchAll(/<button\b[^>]*>/g)].map((m) => m[0]);
  assert.equal(promptBtns.length, 15);
  for (const tag of promptBtns) {
    assert.match(tag, /\bdata-tip="[^"]+"/);
    assert.match(tag, /\baria-label="[^"]+"/);
    assert.doesNotMatch(tag, /\btitle="/);
  }

  const app = readAppSource();
  const start = app.indexOf("  const ICON_COPY");
  const end = app.indexOf("  // What a message answers", start);
  const context = {
    esc: String,
    sepTime: () => "17:30",
    ico: (name) => `[${name}]`,
    ICON_PIN: "[pin]",
    bookmarkActBtn: (id) => `<button type="button" class="bm-btn" data-bm-entry="${id}" data-tip="存为书签" aria-label="存为书签">[bm]</button>`,
    window: { duomuPromptButtons: promptWin.duomuPromptButtons },
    DuomuI18n: { t: (_k, _v, fb) => fb || _k },
  };
  const { main, mine, sideAsst, sideUser } = vm.runInNewContext(
    app.slice(start, end) + `\n({
      main: msgActs({ id: "e1", text: "正文\\n<!-- duomu:plan.ready -->" }, 1765809480000, false),
      mine: mineActs({ id: "e2", text: "问" }, 1765809480000, true, true),
      sideAsst: sideMsgActs("nm:1", { user: false, at: 1765809480000, done: false, text: "答" }),
      sideUser: sideMsgActs("nm:2", { user: true, at: 1765809480000, done: false }),
    })`,
    context,
  );
  for (const html of [main, mine, sideAsst, sideUser]) {
    assert.match(html, /^<div class="msg-acts" title="">/);
    const buttons = [...html.matchAll(/<button\b[^>]*>/g)].map((m) => m[0]);
    assert.ok(buttons.length >= 2, html);
    for (const tag of buttons) {
      assert.match(tag, /\bdata-tip="[^"]+"/, tag);
      assert.match(tag, /\baria-label="[^"]+"/, tag);
      assert.doesNotMatch(tag, /\btitle="/, tag);
      assert.doesNotMatch(tag, /\bdata-i18n-title="/, tag);
    }
  }
  assert.match(main, /data-i18n-tip="shareCard\.btnTitle"/);
});

test("app-icon-tooltip assets follow design-system rules and are wired for bundling", () => {
  const css = readWeb("app-icon-tooltip.css");
  assert.deepEqual(findDesktopTouchSizes(css, "web/app-icon-tooltip.css"), []);
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(|\bhsla?\s*\(/);
  assert.match(css, /pointer-events:\s*none;/);
  assert.match(css, /@media \(hover: none\) and \(pointer: coarse\)[\s\S]*?display:\s*none !important;/);

  const html = readWeb("index.html");
  assert.match(html, /<link rel="stylesheet" href="\/app-icon-tooltip\.css">/);
  assert.match(html, /<script src="\/app-icon-tooltip\.js"><\/script>/);

  const js = readWeb("app-icon-tooltip.js");
  assert.match(js.trimStart(), /^\(\(\) => \{/);
});

test("i18n applyDOM updates data-i18n-tip without setting native title", () => {
  const window = { localStorage: { getItem: () => null, setItem() {}, removeItem() {} } };
  const ctx = { window, navigator: { language: "en-US" } };
  vm.runInNewContext(readWeb("i18n.js"), ctx);
  ctx.window.DuomuI18n.add({ "shareCard.btnTitle": ["生成分享图", "Export image"] });
  const el = {
    dataset: { tip: "生成分享图" },
    attrs: new Map([["data-i18n-tip", "shareCard.btnTitle"], ["data-i18n-aria", "shareCard.btnTitle"]]),
    getAttribute(k) { return this.attrs.get(k) ?? null; },
    setAttribute(k, v) { this.attrs.set(k, v); },
  };
  const doc = {
    querySelectorAll(sel) {
      if (sel === "[data-i18n-tip]" || sel === "[data-i18n-aria]") return [el];
      return [];
    },
    querySelector() { return null; },
  };
  ctx.window.DuomuI18n.applyDOM(doc);
  assert.equal(el.dataset.tip, "Export image");
  assert.equal(el.attrs.get("aria-label"), "Export image");
  assert.equal(el.title, undefined);
});
