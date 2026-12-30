// The page checks themselves: each kind of defect turns them red, and layouts
// that only look suspicious leave them quiet. See ui-invariants/probes.js.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { PROBES, SCREENS, launch, openApp, visit } from "./ui-invariants/crawl.mjs";
import { EVERY_PAGE, KNOWN_ISSUES } from "./ui-invariants/known-issues.mjs";
import { inspect, judge } from "./ui-invariants/pages.mjs";

const PROSE = "订单接口的分页测试偶尔会挂，帮我查一下原因，顺便把发布说明写了。";
const repeat = (n, item) => Array.from({ length: n }, (_, i) => item(i + 1)).join("");
const rows = (n) => repeat(n, (i) => `<li style="height:44px"><button style="height:40px">会话 ${i}</button></li>`);
const BAR = '<nav style="position:fixed;inset:auto 0 0;height:60px;background:#fff"><button>主页</button></nav>';
const list = (n, bottom) => `<ul style="position:fixed;inset:0;margin:0;overflow-y:auto;padding:0 0 ${bottom}px">${rows(n)}</ul>${BAR}`;
const filters = (style, wrap = (b) => b) => `<div style="display:flex;flex-wrap:wrap;gap:4px;width:320px;${style}">${repeat(9, (i) => wrap(`<button style="width:100px;height:32px">电脑 ${i}</button>`))}</div>`;
const over = (style, inner = "×", text = PROSE) => `<ul><li style="position:relative;width:340px;font-size:15px"><span>${text}</span><button style="position:absolute;padding:0;${style}">${inner}</button></li></ul>`;
const ICON = '<svg width="20" height="20"><rect width="20" height="20"/></svg>';
const segments = (width, n) => `<div style="display:flex;flex-wrap:wrap;width:${width}px">${repeat(n, (i) => `<button class="${i === 1 ? "on" : ""}" style="width:${60 + i * 6}px;height:32px">第${i}项</button>`)}</div>`;

const GROWN = (id, inset, more = "") => `<style>#${id}{position:relative;flex:none;width:32px;height:32px}#${id}::after{content:"";position:absolute;inset:${inset};${more}}</style>`;
const pins = (more) => `<ul style="padding:0">${repeat(2, (i) => `<li style="display:flex;align-items:center;height:44px"><button style="flex:1;height:44px">钉住的消息 ${i}</button>${GROWN(`pin-${i}`, "-6px 0", more)}<button id="pin-${i}" aria-label="恢复提醒 ${i}"></button></li>`)}</ul>`;

const BROKEN = {
  "the end of a long list stays under the bottom bar": ["occlusion", list(40, 0)],
  "the end of a short list stays under the bottom bar": ["occlusion", list(19, 0)],
  "a wrapped row of filters is cut off": ["option-hidden", filters("max-height:70px;overflow:hidden")],
  "a wrapped row of filters scrolls without a scrollbar": ["option-hidden", filters("max-height:70px;overflow-y:auto;scrollbar-width:none")],
  "a cut row of filters sits in list items": ["option-hidden", filters("max-height:70px;overflow:hidden", (b) => `<li>${b}</li>`)],
  "a row of filters is cut in half": ["clipped-y", filters("max-height:88px;overflow:hidden")],
  "a solid button covers text": ["occlusion", over("left:100px;top:0;width:80px;height:20px;background:#222")],
  "a see-through icon button covers text": ["occlusion", over("left:100px;top:0;width:20px;height:20px;border:0;background:none", ICON)],
  "a button covers the start of a line": ["occlusion", over("left:0;top:0;width:48px;height:20px;background:#222")],
  "a button covers the sixth line of a paragraph": ["occlusion", over("left:60px;bottom:0;width:80px;height:18px;background:#222", "×", PROSE.repeat(4))],
  "text is cut without an ellipsis": ["clipped-x", `<p style="width:80px;overflow:hidden;white-space:nowrap">${PROSE}</p>`],
  "text runs past the side of the screen": ["clipped-x", `<style>html,body{overflow:hidden}</style><p style="width:600px">${PROSE.repeat(3)}</p>`],
  "a button is squeezed into a column of letters": ["label-wrapped", '<button style="width:36px;font-size:15px">重新连接</button>'],
  "a name is squeezed to nothing": ["label-crushed", `<p style="width:14px;overflow:hidden;white-space:nowrap;text-overflow:ellipsis">${PROSE}</p>`],
  "a selector breaks into uneven rows": ["row-wrapped", segments(230, 5)],
  "the touch area of a button reaches down into the field below it": ["tap-stolen", `${GROWN("send", "-7px 0")}<button id="send" aria-label="继续" style="display:block"></button><textarea style="display:block;width:300px;height:44px"></textarea>`],
  "the touch area of each row's button sits too high": ["tap-stolen", pins("transform:translateY(-22px)")],
  "a selector breaks into even rows": ["row-wrapped", segments(160, 4)],
};

const FINE = {
  "a long list ends above the bottom bar": list(40, 70),
  "text ends in an ellipsis after three lines": `<p style="width:200px;display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:3;overflow:hidden">${PROSE.repeat(4)}</p>`,
  "a single line is as tall as its letters": `<p style="width:200px;font-size:12px;line-height:12px;overflow:hidden;white-space:nowrap;text-overflow:ellipsis">${PROSE}</p>`,
  "text is there for screen readers only": `<p style="position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap">${PROSE}</p>`,
  "a strip of filters scrolls sideways": filters("flex-wrap:nowrap;overflow-x:auto;scrollbar-width:none", (b) => `<span style="flex:none">${b}</span>`),
  "a grid of equal cells has even rows": `<div style="display:grid;grid-template-columns:repeat(2,120px)">${repeat(4, (i) => `<button class="${i === 1 ? "on" : ""}" style="height:32px">第${i}项</button>`)}</div>`,
  "a dialog covers the page": `<p>${PROSE}</p><div role="dialog" style="position:fixed;inset:0;background:#fff"><button>关闭</button></div>`,
  "a round button floats over a long text that scrolls": `<div style="position:relative;width:340px;height:300px;overflow-y:auto"><a href="#a">${PROSE.repeat(30)}</a></div><button aria-label="跳到最新" style="position:absolute;left:100px;top:100px;width:44px;height:44px;border-radius:50%;background:#fff"></button>`,
  "the touch areas of rows meet without overlapping": pins(""),
  "a button inside a row takes taps around it": `<div style="position:relative;width:340px"><button style="display:block;width:340px;height:60px;text-align:left">会话一</button>${GROWN("more", "-6px")}<button id="more" aria-label="更多" style="position:absolute;right:14px;top:14px"></button></div>`,
  "a touch area reaches over a field that an opened panel hides": `<textarea style="position:absolute;left:20px;top:40px;width:300px;height:44px"></textarea><div role="dialog" style="position:fixed;left:0;top:0;width:100%;height:200px;background:#fff">${GROWN("shut", "-7px 0")}<button id="shut" aria-label="关闭" style="margin:20px"></button></div>`,
  "a row that scrolls passes under a pinned bar": `<div id="list" style="width:340px;height:300px;overflow-y:auto"><div style="position:sticky;top:0;height:40px;margin-bottom:10px;z-index:1">${GROWN("all", "-8px 0")}<button id="all" aria-label="全部" style="margin:4px"></button></div>${repeat(20, (i) => `<button style="display:block;width:300px;height:44px">会话 ${i}</button>`)}</div><script>document.getElementById("list").scrollTop = 20</script>`,
  "the touch area of a button reaches into the field beside it": '<div style="position:relative;display:flex"><textarea style="width:200px;height:44px;resize:none"></textarea><button style="position:relative;width:32px;height:32px"><i style="position:absolute;inset:-6px"></i></button></div>',
};

let app, blank;
before(async () => {
  app = await launch();
  const { width, height } = SCREENS.phone;
  blank = await app.browser.newContext({ viewport: { width, height }, locale: "zh-CN" });
  await blank.addInitScript(PROBES);
});
after(async () => { await app?.close(); });

async function audit(t, html) {
  const page = await blank.newPage();
  t.after(() => page.close());
  await page.setContent(`<!doctype html><html lang="zh-CN"><body>${html}</body></html>`);
  return page.evaluate(() => __ui.audit());
}

for (const [name, [rule, html]] of Object.entries(BROKEN)) {
  test(`found: ${name}`, async (t) => {
    const found = await audit(t, html);
    assert.ok(found.some((v) => v.rule === rule), `expected ${rule}, found ${JSON.stringify(found)}`);
  });
}
for (const [name, html] of Object.entries(FINE)) {
  test(`fine: ${name}`, async (t) => { assert.deepEqual(await audit(t, html), []); });
}

const BLANK = {
  "only its header is left": (view) => { for (const el of [...view.children]) if (!el.matches(".d-head")) el.remove(); },
  "it has no height": (view) => { view.style.cssText = "height:0;min-height:0;flex:none;overflow:hidden"; },
};
for (const [name, damage] of Object.entries(BLANK)) {
  test(`found: a page is blank because ${name}`, async (t) => {
    const { context, page } = await openApp(app, SCREENS.phone);
    t.after(() => context.close());
    await visit(page, "#/devices");
    assert.deepEqual((await inspect(page, "#/devices", "phone")).found.filter((v) => v.rule === "blank"), []);
    await page.locator("#v-devices").evaluate(damage);
    assert.ok((await inspect(page, "#/devices", "phone")).found.some((v) => v.rule === "blank"));
  });
}

for (const screen of ["phone", "desktop"]) {
  test(`found: ${screen}: an address opens no page`, async (t) => {
    const { context, page } = await openApp(app, SCREENS[screen]);
    t.after(() => context.close());
    await visit(page, "#/not-connected");
    assert.ok((await inspect(page, "#/not-connected", screen)).found.some((v) => v.rule === "not-opened"));
  });
}

test("found: a page only logs its error", async (t) => {
  const { context, page, errors } = await openApp(app, SCREENS.phone);
  t.after(() => context.close());
  assert.deepEqual(errors, []);
  await page.evaluate(() => console.error("render failed"));
  assert.deepEqual(errors, ["render failed"]);
});

test("Latin text is drawn with the fonts that come with the checks", async (t) => {
  const { context, page } = await openApp(app, SCREENS.phone);
  t.after(() => context.close());
  const loaded = await page.evaluate(() => [...document.fonts].filter((f) => f.status === "loaded").map((f) => f.family.replaceAll('"', "")));
  for (const family of ["Inter", "JetBrains Mono"]) assert.ok(loaded.includes(family), `${family} is loaded`);
  const installed = await page.evaluate(() => ["--sans", "--mono"].map((name) => getComputedStyle(document.documentElement).getPropertyValue(name)));
  assert.match(installed[0], /"Inter"/);
  assert.match(installed[1], /^\s*"JetBrains Mono"/);
});

test("an exemption covers one element on one page and expires with its defect", () => {
  const known = [{ screen: "phone", rule: "blank", el: "#v-a", where: ["#/a"], fix: "fix/a" }];
  const defect = { rule: "blank", el: "#v-a", detail: "", where: "#/a" };
  judge("phone", [defect], "pages", known);
  assert.throws(() => judge("phone", [defect, { ...defect, where: "#/b" }], "pages", known), /on #\/b/);
  assert.throws(() => judge("phone", [], "pages", known), /delete these lines/);
  judge("desktop", [], "pages", known);
  judge("phone", [defect, { ...defect, where: "#/b" }], "pages", [{ ...known[0], where: EVERY_PAGE }]);
  for (const k of KNOWN_ISSUES) assert.ok(k.where?.length && k.fix, `${k.el} names its pages and the branch that repairs it`);
});

test("a browser that cannot start fails at once and leaves nothing running", async () => {
  const listening = () => process.getActiveResourcesInfo().filter((name) => name.startsWith("TCP") && name.includes("Server")).length;
  const saved = process.env.COLLIE_TEST_CHROMIUM, servers = listening();
  assert.ok(servers, "the demo of the other tests is being served");
  process.env.COLLIE_TEST_CHROMIUM = "/nonexistent/chromium";
  try { await assert.rejects(launch(), /nonexistent/); }
  finally { if (saved === undefined) delete process.env.COLLIE_TEST_CHROMIUM; else process.env.COLLIE_TEST_CHROMIUM = saved; }
  assert.equal(listening(), servers);
});
