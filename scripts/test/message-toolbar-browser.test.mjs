import assert from "node:assert/strict";
import { readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, describe, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const evidence = process.env.DUOMU_MESSAGE_TOOLBAR_EVIDENCE;
let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium, or set COLLIE_TEST_PLAYWRIGHT");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

function fixture(snapshot, { shortcuts, rich }, at) {
  const finished = new Date(Date.parse(at) + 60_000).toISOString();
  const entries = [
    { id: "e1", at, topic: "发布检查", role: "user", text: "看一下上游恢复了吗？把报告重新上传一下。", receipt: { state: "delivered", finished } },
    { id: "e2", at, topic: "发布检查", role: "collie", text: "已确认上游恢复。\n\n[查看检查清单](https://example.invalid/checklist)\n\n<details>\n<summary>展开检查结果</summary>\n\n复测通过。\n</details>" },
    { id: "e3", at, topic: "补充核对", role: "user", text: "好，再核对一遍。" },
    { id: "e4", at, topic: "补充核对", role: "collie", text: "核对完成。", options: ["现在查看", "稍后查看"] },
  ];
  const options = entries.at(-1);
  const topics = [{ name: "发布检查", color: 2 }, { name: "补充核对", color: 1 }];
  if (rich) {
    const topic = "投递状态";
    topics.push({ name: topic, color: 3 });
    const re = { entry: "e5", who: "你", text: "补传附件，用同一个会话核对。".repeat(12) };
    entries.unshift(
      { id: "e5", at, topic, role: "user", text: "补传附件。 [image:/uploads/fixture.png]", receipt: { state: "failed", reason: "连接超时，未收到当前窗口确认。".repeat(6), retry: true } },
      { id: "e6", at, topic, role: "user", text: "核对投递状态。", re: { ...re, entry: "" }, receipt: { state: "sending" } },
      { id: "e7", at, topic, role: "collie", text: "已生成报告。\n\n```sh\nprintf '已核对'\n```", re, files: [{ name: "报告.txt", path: "/example/report.txt" }] },
      { id: "e8", at, topic, role: "event", text: "定时检查已触发", pane_id: "w4:p1", receipt: { state: "delivered", finished } },
    );
  }
  return {
    ...snapshot, entries, pending: [{ ...options, summary: options.text }], topics,
    earlier: false, pinned: rich ? [{ id: "e7", text: "已生成报告。", at }] : [], prompt_buttons: shortcuts,
  };
}

async function installFixture(context, scenario) {
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  await context.route("http://collie-test.local/img/hero-dark.webp", async route => {
    const bytes = await readFile(join(demoDir, "icon.svg"));
    await route.fulfill({ contentType: "image/svg+xml", body: bytes });
  });
  await context.route("http://collie-test.local/demo.js", route => route.fulfill({
    contentType: "application/javascript",
    body: demo + `
;(() => {
  const at = new Date().toISOString();
  const fixture = snapshot => (${fixture})(snapshot, ${JSON.stringify(scenario)}, at);
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const response = await fetchDemo(input, init);
    return new URL(input, location.href).pathname === "/api/super"
      ? Response.json(fixture(await response.json())) : response;
  };
  const emit = EventSource.prototype.emit;
  EventSource.prototype.emit = function (type, data) {
    return emit.call(this, type, type === "super" ? fixture(data) : data);
  };
})();
`,
  }));
}

const center = b => ({ x: b.x + b.width / 2, y: b.y + b.height / 2 });
const bottom = b => b.y + b.height;

// Scrolls the chat as dragging its scrollbar does. The page puts the chat back
// where it was after a tap unless a gesture says that the reader is moving it,
// so a bare scrollIntoView can be undone before its scroll event arrives.
const reveal = target => target.evaluate(async node => {
  const scroller = node.closest("#super-thread, #run-thread").parentElement;
  const press = type => scroller.dispatchEvent(new PointerEvent(type, { bubbles: true, isPrimary: true, pointerType: "mouse" }));
  press("pointerdown");
  const top = scroller.scrollTop;
  const scrolled = new Promise(resolve => scroller.addEventListener("scroll", resolve, { once: true }));
  node.scrollIntoView({ block: "center" });
  if (scroller.scrollTop !== top) await scrolled;
  press("pointerup");
});

async function trace(page, message, from, to, stride = 1) {
  // Sweep one CSS pixel per vertical step across the gap (horizontal paths
  // sweep by x). Record actual Chromium mousemove targets, including ancestry.
  const distance = Math.abs(to.y - from.y) || Math.abs(to.x - from.x);
  const steps = Math.max(1, Math.ceil(distance / stride));
  await message.evaluate(node => {
    const row = node.closest(".say, .mine");
    const button = row.querySelector(".msg-acts button");
    const samples = [];
    const sample = event => {
      samples.push({
        x: event.clientX, y: event.clientY,
        active: row.matches(":hover") && getComputedStyle(button).pointerEvents === "auto",
      });
    };
    document.addEventListener("mousemove", sample, true);
    window.readToolbarTrace = () => {
      document.removeEventListener("mousemove", sample, true);
      return samples;
    };
  });
  await page.mouse.move(from.x, from.y);
  await page.mouse.move(to.x, to.y, { steps });
  const samples = await page.evaluate(() => window.readToolbarTrace());
  assert.equal(samples.length, steps + 1);
  return { samples: samples.length, lost: samples.filter(point => !point.active) };
}

async function hit(page, button, point, mobile) {
  await button.evaluate(node => {
    window.messageToolbarHit = false;
    window.addEventListener("click", event => {
      window.messageToolbarHit = node.contains(event.target);
      event.preventDefault();
      event.stopImmediatePropagation();
    }, { capture: true, once: true });
  });
  if (mobile) await page.touchscreen.tap(point.x, point.y);
  else await page.mouse.click(point.x, point.y);
  return page.evaluate(() => window.messageToolbarHit);
}

async function measure(page, id, mobile, thread = "#super-thread") {
  const message = page.locator(`${thread} .msg[data-id="${id}"]`);
  const row = message.locator("..");
  const body = {
    e2: message.locator(".chat-quote-body"),
    e4: message.locator(".reply-opts"),
    e7: message.locator(".reply-files"),
  }[id] || message;
  await reveal(body);
  if (mobile) {
    const text = { e2: "已确认上游恢复。", e4: "核对完成。", e7: "已生成报告。" }[id];
    const tap = text ? message.getByText(text, { exact: true }).first() : message;
    await tap.tap(id === "e5" ? { position: { x: 18, y: 15 } } : {});
    await row.locator(".msg-acts").waitFor();
    if (id === "e5" || id === "e7") {
      await reveal(row.locator(".msg-acts"));
    }
  }

  const acts = row.locator(".msg-acts");
  const buttons = acts.locator("button");
  const b = await body.boundingBox();
  const toolbar = await acts.boundingBox();
  assert.ok(toolbar, `${id} toolbar missing`);
  const copy = acts.locator("[data-copy]").first();
  const target = center(await copy.boundingBox());
  const results = {
    bodyToToolbar: toolbar.y - bottom(b),
    rowToToolbarBottom: bottom(toolbar) - bottom(await row.boundingBox()),
    paths: {},
    controls: [],
  };
  const receipt = ["e1", "e5", "e6"].includes(id) ? await row.locator(".delivery-receipt").boundingBox() : null;
  if (receipt) {
    results.receiptGap = receipt.y - bottom(b);
    results.receiptToToolbar = toolbar.y - bottom(receipt);
    results.receiptControls = [];
    for (const button of await row.locator(".delivery-receipt button").all()) {
      const rect = await button.boundingBox();
      const hitH = await button.evaluate(node => {
        const r = node.getBoundingClientRect();
        const af = getComputedStyle(node, "::after");
        const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
        return Math.max(r.height, ah);
      });
      results.receiptControls.push({ size: [rect.width, rect.height], hitH, click: await hit(page, button, center(rect), mobile) });
    }
  }
  if (!mobile) {
    for (const ratio of [0.05, 0.5, 0.95]) {
      results.paths[`diagonal-${ratio}`] = await trace(page, message,
        { x: b.x + b.width * ratio, y: bottom(b) - 2 }, target);
    }
    results.paths.vertical = await trace(page, message,
      { x: Math.max(b.x + 1, Math.min(target.x, b.x + b.width - 1)), y: bottom(b) - 2 }, target);
    const last = center(await acts.locator("button:visible").last().boundingBox());
    results.paths.between = await trace(page, message, target, last);
  }
  for (const button of await buttons.all()) {
    if (!await button.isVisible()) continue;
    const rect = await button.boundingBox();
    const point = center(rect);
    const name = await button.getAttribute("aria-label");
    if (!mobile && (point.x !== target.x || point.y !== target.y)) {
      for (const [approach, x] of [
        ["left", b.x + b.width * .05],
        ["middle", b.x + b.width * .5],
        ["right", b.x + b.width * .95],
        ["above", Math.max(b.x + 1, Math.min(point.x, b.x + b.width - 1))],
      ]) {
        results.paths[`${name}-${approach}`] = await trace(page, message,
          { x, y: bottom(b) - 2 }, point, 4);
      }
    }
    const click = await hit(page, button, point, mobile);
    const { edgeHits, hitH } = await button.evaluate(node => {
      const r = node.getBoundingClientRect();
      let hh = r.height;
      for (const p of ["::before", "::after"]) {
        const ps = getComputedStyle(node, p);
        if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
          hh = Math.max(hh, parseFloat(ps.height) || 0);
        }
      }
      const x = r.left + r.width / 2, y = r.top + r.height / 2;
      return {
        hitH: hh,
        edgeHits: [[r.left + 2, y], [r.right - 2, y], [x, r.top + 2], [x, r.bottom - 2]]
          .map(([x, y]) => node.contains(document.elementFromPoint(x, y))),
      };
    });
    results.controls.push({ name, size: [rect.width, rect.height], hitH, click, edgeHits });
  }
  return results;
}

const cases = [
  { name: "desktop-light", width: 1440, theme: "light", washes: true, shortcuts: true },
  { name: "desktop-no-wash", width: 1440, theme: "light", washes: false, shortcuts: false },
  { name: "compact-dark", width: 960, theme: "dark", washes: false, shortcuts: true, rich: true },
  { name: "mobile-light", width: 390, theme: "light", mobile: true, washes: true, shortcuts: true },
  { name: "tablet-dark", width: 960, theme: "dark", coarse: true, washes: true, shortcuts: true },
  { name: "mobile-dark", width: 390, theme: "dark", mobile: true, washes: true, shortcuts: false, rich: true },
];

// Every scenario owns its browser context, and most of its time is pointer delays.
describe("scenarios", { concurrency: 2 }, () => {
for (const scenario of cases) {
  test(`message toolbar: ${scenario.name}`, async t => {
    const { width, theme, washes, rich, shortcuts, mobile = false, coarse = mobile } = scenario;
    const context = await browser.newContext({
      viewport: { width, height: mobile ? 844 : 900 }, deviceScaleFactor: 2,
      isMobile: mobile, hasTouch: coarse, locale: "zh-CN", serviceWorkers: "block",
    });
    t.after(() => context.close());
    await installFixture(context, scenario);
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    page.on("console", msg => { if (msg.type() === "error") errors.push(msg.text()); });
    await page.addInitScript(({ theme, washes }) => {
      localStorage.setItem("duomu.theme", JSON.stringify(theme));
      localStorage.setItem("duomu.topicWashes", JSON.stringify(washes));
    }, { theme, washes });
    await page.goto("http://collie-test.local/#/collie");
    await page.locator('#super-thread [data-id="e4"] .reply-opt').first().waitFor();
    await page.evaluate(() => document.fonts.ready);
    const data = {};
    const ids = rich ? ["e1", "e2", "e3", "e4", "e5", "e6", "e7"] : ["e1", "e2", "e3", "e4"];
    for (const id of ids) data[id] = await measure(page, id, coarse);
    const cards = page.locator(".pt-washes > .pt-wash");
    if (washes) await cards.nth(1).waitFor();
    data.cardGaps = await cards.evaluateAll(nodes => nodes.slice(1).map((node, i) =>
      node.getBoundingClientRect().top - nodes[i].getBoundingClientRect().bottom));
    data.overlap = await page.locator("#super-thread > :is(.say, .mine, .event):visible").evaluateAll(nodes =>
      Math.max(0, ...nodes.slice(0, -1).map((node, i) => {
        const acts = node.querySelector(".msg-acts");
        const rowBottom = node.getBoundingClientRect().bottom;
        const actsBottom = acts?.getClientRects().length ? acts.getBoundingClientRect().bottom : rowBottom;
        return Math.max(rowBottom, actsBottom) - nodes[i + 1].getBoundingClientRect().top;
      })));
    const neighbors = page.locator([
      '#super-thread [data-id="e2"] .chat-quote-body a',
      '#super-thread [data-id="e2"] summary',
      '#super-thread [data-id="e3"]',
      '#super-thread [data-id="e4"] .reply-opt',
      '#super-thread :is(.thumb, a.re[data-goto], .reply-file, .md-code button, .event .event-link, .event button.receipt-time):visible',
    ].join(","));
    data.neighbors = [];
    for (const node of await neighbors.all()) {
      await reveal(node);
      data.neighbors.push(await hit(page, node, center(await node.boundingBox()), coarse));
    }
    data.overflow = await page.locator("#super-thread").evaluate(node =>
      Math.max(node.scrollWidth - node.clientWidth, document.documentElement.scrollWidth - innerWidth));
    data.railGap = await page.locator("#super-thread").evaluate(node => {
      const view = node.closest("#v-duomu");
      const rail = [...view.querySelectorAll("#collie-rail, #mobile-topic-scrub")]
        .find(rail => rail.getClientRects().length);
      if (!rail) return null;
      const contentRight = node.getBoundingClientRect().right - parseFloat(getComputedStyle(node).paddingRight);
      return rail.getBoundingClientRect().left - contentRight;
    });
    data.errors = errors;
    if (evidence) {
      const mine = page.locator('#super-thread [data-id="e1"]');
      await mine.evaluate(node => {
        document.activeElement.blur();
        node.scrollIntoView({ block: "center" });
      });
      if (coarse) await mine.tap();
      else await mine.hover();
      await page.waitForFunction(() => getComputedStyle(document.querySelector('#super-thread [data-id="e1"]').parentElement.querySelector(".msg-acts")).opacity === "1");
      await page.screenshot({ path: join(evidence, scenario.name + ".png") });
      await writeFile(join(evidence, scenario.name + ".json"), JSON.stringify(data, null, 2) + "\n");
    }

    if (scenario.name === "mobile-light" || scenario.name === "desktop-light") {
      await page.locator('#super-thread [data-pt-open="发布检查"]').click();
      const reader = page.locator("#run-view.is-topic");
      await reader.locator('#run-thread [data-id="e2"]').waitFor();
      const readerData = await measure(page, "e2", coarse, "#run-thread");
      if (evidence) {
        await page.screenshot({ path: join(evidence, scenario.name + "-topic-reader.png") });
        await writeFile(join(evidence, scenario.name + "-topic-reader.json"), JSON.stringify(readerData, null, 2) + "\n");
      }
      assert.ok(readerData.rowToToolbarBottom <= 0);
      assert.ok(Object.values(readerData.paths).every(path => !path.lost.length));
      assert.ok(readerData.controls.every(control => control.click && control.edgeHits.every(Boolean)));
      await reader.locator("[data-run-close]:visible").click();
    }

    assert.deepEqual(errors, []);
    assert.equal(data.overflow, 0);
    assert.equal(data.overlap, 0);
    assert.ok(data.railGap === null || data.railGap >= 0, `Rail overlap: ${data.railGap}px`);
    assert.ok(data.neighbors.length >= 5 && data.neighbors.every(Boolean), JSON.stringify(data.neighbors));
    assert.deepEqual(data.cardGaps, washes ? (rich ? [8, 8] : [8]) : []);
    for (const id of ids) {
      const receiptControls = data[id].receiptControls || [];
      assert.equal(receiptControls.length, { e1: 1, e5: 3, e6: 1 }[id] || 0);
      for (const receipt of receiptControls) {
        assert.ok(receipt.click);
        assert.ok(receipt.size[1] >= 31 && (coarse ? receipt.hitH >= 43.9 : true), JSON.stringify(receipt));
      }
      const { controls, paths, rowToToolbarBottom } = data[id];
      assert.ok(rowToToolbarBottom <= 0, `${id} extends past its message`);
      for (const [name, { lost }] of Object.entries(paths)) {
        assert.equal(lost.length, 0, `${id} ${name} lost hover at ${JSON.stringify(lost.slice(0, 4))}`);
      }
      const assistant = ["e2", "e4", "e7"].includes(id);
      assert.equal(controls.length, assistant ? (shortcuts ? 10 : 6) : 4);
      for (const control of controls) {
        assert.ok(control.size.every(value => value >= 31 && value <= 34), JSON.stringify(control));
        if (coarse) assert.ok(control.hitH >= 43.9, `coarse msg-acts hitH >= 44: ${JSON.stringify(control)}`);
        assert.ok(control.click && control.edgeHits.every(Boolean), JSON.stringify(control));
      }
    }

    const mine = page.locator('#super-thread [data-id="e1"]');
    await reveal(mine);
    if (coarse) {
      if (!await mine.evaluate(node => node.classList.contains("show-time"))) await mine.tap();
    } else {
      await mine.hover();
    }
    await mine.locator("..").locator("button.re-btn").click();
    assert.match(await page.locator("#re-draft").innerText(), /把报告重新上传一下/);
  });
}
});
