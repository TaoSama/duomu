import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const artwork = `<rect width="720" height="320" fill="var(--bg-2)"/>
<rect x="80" width="100" height="20" fill="var(--info)"/>
<rect x="180" width="90" height="20" fill="var(--attn, var(--ok, #287a47))"/>
<rect x="270" width="70" height="20" fill="var(--danger)"/>
<line x1="260" y2="260" stroke="var(--line)" stroke-dasharray="4 3" marker-end="url(#arrow)"/>
<defs><marker id="arrow"><path fill="currentColor"/></marker>
<linearGradient id="gradient"><stop stop-color="var(--ok)"/></linearGradient></defs>
<text fill="currentColor">首轮规划 · 4.8s</text>`;

function loadCapture(svg, style, theme) {
  const mounted = { closest: () => null, querySelector: () => svg };
  const msg = { dataset: { id: "reply" }, querySelectorAll: () => [mounted] };
  const ctx = vm.createContext({
    document: {
      currentScript: { src: "http://localhost/rich-text.js" },
      documentElement: { dataset: { theme } },
      body: {},
      addEventListener() {},
      querySelector: () => null,
      createElement: () => ({ getContext: () => ({ drawImage() {} }), toDataURL: () => "data:image/png;base64,ok" }),
    },
    getComputedStyle(element) {
      assert.equal(element, svg);
      return { getPropertyValue: (name) => style[name] || "" };
    },
    duomuMarkdown: {},
    duomuIcons: {},
    URL,
    Node: { ELEMENT_NODE: 1 },
    IntersectionObserver: class {},
    ResizeObserver: class {},
    MutationObserver: class { observe() {} },
    addEventListener() {},
    matchMedia: () => ({}),
    XMLSerializer: class {
      serializeToString(node) {
        const attrs = [...node.attrs].map(([k, v]) => `${k}="${v}"`).join(" ");
        const css = [...node.style.values].map(([k, v]) => `${k}:${v}`).join(";");
        return `<svg xmlns="http://www.w3.org/2000/svg" ${attrs} style="${css}">${artwork}</svg>`;
      }
    },
    SVGLength: { SVG_LENGTHTYPE_NUMBER: 1, SVG_LENGTHTYPE_PX: 5 },
    Image: class {
      set src(src) {
        assert.ok(src.startsWith("data:image/svg+xml;"));
        const root = decodeURIComponent(src.split(",")[1]).split(">")[0];
        this.naturalWidth = Number(root.match(/ width="(\d+)"/)?.[1]);
        this.naturalHeight = Number(root.match(/ height="(\d+)"/)?.[1]);
        this.onload();
      }
    },
    CSS: { escape: (id) => id },
    setTimeout,
    clearTimeout,
  });
  ctx.window = ctx;
  for (const file of ["rich-text.js", "rich-viewer.js", "share-card.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx, { filename: file });
  }
  const share = ctx.duomuShareCard._test;
  share.state.bundle = { msgEl: msg };
  return share;
}

test("sharing a themed SVG preserves its palette, inherited text styles, and vector markup", async () => {
  for (const [theme, bg, fg, info, danger, ok, line] of [
    ["light", "#f8f8f8", "#202020", "#1d4ed8", "#b42318", "#13773a", "#dddddd"],
    ["dark", "#171717", "#ededed", "#8aafff", "#ff7468", "#57d58a", "#383838"],
  ]) {
    const original = new Map([["width", "360"], ["viewBox", "0 0 720 320"]]);
    const svg = {
      cloneNode(deep) {
        assert.equal(deep, true);
        const attrs = new Map(original);
        const values = new Map();
        return { attrs, style: { values, setProperty: (key, value) => values.set(key, value) },
          setAttribute: (key, value) => attrs.set(key, value) };
      },
      hasAttribute: (key) => original.has(key),
      viewBox: { baseVal: { width: 720, height: 320 } },
      width: { baseVal: { unitType: 1, value: 360 } },
      height: { baseVal: { unitType: 2, value: 100 } },
      classList: { contains: () => false },
    };
    const style = {
      "--bg-2": bg, "--fg": fg, "--info": info, "--danger": danger, "--ok": ok, "--line": line,
      color: fg, "font-family": "system-ui, sans-serif", "font-size": "14px",
    };
    const share = loadCapture(svg, style, theme);
    const palette = share.resolvePalette(share.getActiveAppearance(), {
      layout: "page", pageSurface: "cream", pageFont: "serif",
    });
    await share.captureMediaForModel({
      sanitize: true,
      messages: [{ id: "reply", blocks: [{ type: "media", mediaKey: "reply:svg:0", mediaIndex: 0, mediaKind: "svg" }] }],
    }, palette);
    const captured = share.state.mediaCache.get("reply:svg:0:san=1");
    assert.ok(captured);
    const xml = decodeURIComponent(captured.src.split(",")[1]);
    const expected = {
      "--bg-2": palette.bg2, "--fg": palette.fg, "--info": palette.info,
      "--danger": palette.danger, "--ok": palette.ok, "--line": palette.line,
      color: palette.fg, "font-family": palette.sans, "font-size": style["font-size"],
    };
    for (const [name, value] of Object.entries(expected)) assert.ok(xml.includes(`${name}:${value}`));
    assert.match(xml, /width="360" viewBox="0 0 720 320" height="160"/);
    assert.match(xml, /fill="var\(--attn, var\(--ok, #287a47\)\)"/);
    assert.match(xml, /stroke-dasharray="4 3" marker-end="url\(#arrow\)"/);
    assert.match(xml, /stop-color="var\(--ok\)"/);
    assert.match(xml, /<text fill="currentColor">首轮规划 · 4\.8s<\/text>/);
    assert.equal(original.has("height"), false);
  }
});
