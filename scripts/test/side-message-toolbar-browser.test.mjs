import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, describe, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const evidence = process.env.DUOMU_MESSAGE_TOOLBAR_EVIDENCE;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend to provision Chromium");
let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

const messages = [
  { kind: "user", text: "核对分页和筛选条件是否都已覆盖。", at: "2026-12-22T08:08:00Z" },
  { kind: "assistant", text: "初步核查完成。\n\n[检查清单](https://example.invalid/checklist)\n\n```go\nfunc checkPagination() {}\n```" },
  { kind: "user", text: "好。", at: "2026-12-22T08:09:00Z" },
  { kind: "assistant", text: "补齐最后一页的回归用例。" },
  { kind: "tool", name: "Read", input: "orders/list.go", output: "已读取分页实现" },
  { kind: "retry", text: "从失败处继续核对。" },
  { kind: "assistant", text: "核查通过，结果已记入检查清单。", at: "2026-12-22T08:10:00Z" },
  { kind: "ask", name: "wrap_up", text: "下一步做什么？", options: ["继续检查", "结束"] },
];

function fixture(messages, shortcuts) {
  const emit = EventSource.prototype.emit;
  EventSource.prototype.emit = function (type, data) {
    if (type === "patch" && ["/api/panes/w4:p1/chat", "/api/external/x1/chat"].includes(decodeURIComponent(this.path))) {
      data = { ...data, msgs: messages, earlier: 0 };
    }
    if (type === "super") data = { ...data, prompt_buttons: shortcuts };
    return emit.call(this, type, data);
  };
  const fetch = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/transcript" && url.searchParams.get("session") === "s3") {
      return Response.json({ messages, earlier: 0 });
    }
    const response = await fetch(input, init);
    if (url.pathname === "/api/super") return Response.json({ ...await response.json(), prompt_buttons: shortcuts });
    return response;
  };
}

async function installSideFixture(context, shortcuts) {
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  await context.route("http://collie-test.local/demo.js", route => route.fulfill({
    contentType: "application/javascript",
    body: demo + `\n;(${fixture})(${JSON.stringify(messages)}, ${shortcuts});\n`,
  }));
}

const mid = b => ({ x: b.x + b.width / 2, y: b.y + b.height / 2 });

async function trace(page, row, from, to, xStride = 1) {
  await page.mouse.move(from.x, from.y);
  await row.evaluate(node => {
    window.sideToolbarTrace = [];
    const seen = window.sideToolbarTrace;
    const onMove = event => {
      const acts = node.querySelector(".msg-acts");
      seen.push({
        x: event.clientX, y: event.clientY,
        active: node.matches(":hover") && getComputedStyle(acts).pointerEvents === "auto",
      });
    };
    onMove({ clientX: null, clientY: null });
    document.addEventListener("mousemove", onMove, { signal: (window.sideToolbarTrack = new AbortController()).signal });
  });
  const steps = Math.max(1, Math.ceil(Math.abs(to.x - from.x) / xStride), Math.ceil(Math.abs(to.y - from.y)));
  await page.mouse.move(to.x, to.y, { steps });
  return page.evaluate(() => {
    window.sideToolbarTrack.abort();
    const points = window.sideToolbarTrace;
    return { samples: points.length, lost: points.filter(point => !point.active) };
  });
}

async function clickHits(page, button, point, touch) {
  await button.evaluate(node => {
    window.sideToolbarClick = false;
    window.addEventListener("click", event => {
      window.sideToolbarClick = node.contains(event.target);
      event.preventDefault();
      event.stopImmediatePropagation();
    }, { capture: true, once: true });
  });
  if (touch) await page.touchscreen.tap(point.x, point.y);
  else await page.mouse.click(point.x, point.y);
  return page.evaluate(() => window.sideToolbarClick);
}

async function measure(page, row, touch) {
  const bubble = row.locator(":scope > .msg");
  const toolbar = row.locator(":scope > .msg-acts");
  const user = await row.evaluate(node => node.classList.contains("is-user"));
  await bubble.evaluate(node => node.scrollIntoView({ block: "center", behavior: "instant" }));
  if (touch && user) {
    assert.equal(await toolbar.isVisible(), false);
    await bubble.tap();
  }
  const body = await bubble.boundingBox();
  const bar = await toolbar.boundingBox();
  const controls = [];
  const paths = [];
  const buttons = await toolbar.locator("button:visible").all();
  const start = { x: mid(body).x, y: body.y + body.height - 2 };
  const copy = mid(await buttons[0].boundingBox());
  if (!touch) {
    for (const ratio of [0.05, 0.5, 0.95]) {
      paths.push(await trace(page, row, { ...start, x: body.x + body.width * ratio }, copy, 6));
    }
    const aligned = Math.min(body.x + body.width - 1, Math.max(body.x + 1, copy.x));
    paths.push(await trace(page, row, { ...start, x: aligned }, copy));
    for (let i = 1; i < buttons.length; i++) {
      const prev = mid(await buttons[i - 1].boundingBox());
      const next = mid(await buttons[i].boundingBox());
      // Compare along the same button row. Wrapped rows also get a diagonal path.
      paths.push(await trace(page, row, prev, next));
    }
  }
  for (const button of buttons) {
    const bounds = await button.boundingBox();
    if (!touch) {
      await page.mouse.move(start.x, start.y);
      await page.mouse.move(mid(bounds).x, mid(bounds).y);
    }
    const edgeHits = await button.evaluate(node => {
      const r = node.getBoundingClientRect();
      let hh = r.height;
      for (const p of ["::before", "::after"]) {
        const ps = getComputedStyle(node, p);
        if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
          hh = Math.max(hh, parseFloat(ps.height) || 0);
        }
      }
      const x = r.left + r.width / 2;
      const y = r.top + r.height / 2;
      const inside = [[r.left + 1, y], [r.right - 1, y], [x, r.top + 1], [x, r.bottom - 1]];
      const outside = [[r.left - 1, y], [r.right + 1, y], [x, r.top - 1], [x, r.bottom + 1]];
      const outsideHorizSafe = [[r.left - 2, y], [r.right + 2, y]];
      const hit = ([dx, dy]) => document.elementFromPoint(dx, dy);
      return {
        hitH: hh,
        inside: inside.map(point => node.contains(hit(point))),
        outside: outside.map(point => node.contains(hit(point))),
        outsideHorizSafe: outsideHorizSafe.map(point => node.contains(hit(point))),
        misses: inside.filter(point => !node.contains(hit(point))).map(point => ({
          point, hit: hit(point)?.outerHTML.slice(0, 160), message: node.closest(".ext-msg-wrap").querySelector(".msg").textContent.slice(0, 60),
        })),
      };
    });
    controls.push({
      label: await button.getAttribute("aria-label"),
      width: bounds.width, height: bounds.height, edgeHits,
      click: await clickHits(page, button, mid(bounds), touch),
    });
  }
  const geometry = await row.evaluate(node => {
    const r = node.getBoundingClientRect();
    const next = node.nextElementSibling;
    const bar = node.querySelector(".msg-acts");
    const b = bar.getBoundingClientRect();
    const bottom = Math.max(b.bottom, ...Array.from(bar.querySelectorAll("button"), n => n.getBoundingClientRect().bottom));
    return { outside: Math.max(0, bottom - r.bottom), nextGap: next ? next.getBoundingClientRect().top - bottom : null };
  });
  if (touch && user) await bubble.tap();
  return { paths, controls, ...geometry, barHeight: bar.height };
}

const scenarios = [
  { name: "external-desktop", width: 1440, hash: "#/x/x1", thread: "#x-thread", shortcuts: true },
  { name: "terminal-compact-dark", width: 960, hash: "#/p/w4:p1", thread: "#thread", shortcuts: false, dark: true },
  { name: "history-compact", width: 960, hash: "#/h/h1", thread: "#x-thread", shortcuts: true },
  { name: "external-phone", width: 390, hash: "#/x/x1", thread: "#x-thread", shortcuts: true, touch: true },
  { name: "terminal-tablet-dark", width: 900, hash: "#/p/w4:p1", thread: "#thread", shortcuts: true, touch: true, dark: true },
];

// Every scenario owns its browser context, and most of its time is pointer delays.
describe("scenarios", { concurrency: 2 }, () => {
for (const scenario of scenarios) {
  test(`side message toolbar: ${scenario.name}`, async t => {
    const { name, width, hash, thread, shortcuts, touch = false, dark = false } = scenario;
    const context = await browser.newContext({
      viewport: { width, height: touch ? 844 : 900 }, deviceScaleFactor: 2,
      isMobile: touch, hasTouch: touch, locale: "zh-CN", serviceWorkers: "block",
    });
    t.after(() => context.close());
    await installSideFixture(context, shortcuts);
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    page.on("console", msg => { if (msg.type() === "error") errors.push(msg.text()); });
    await page.addInitScript(theme => localStorage.setItem("duomu.theme", JSON.stringify(theme)), dark ? "dark" : "light");
    await page.goto("http://collie-test.local/" + hash);
    await page.locator(thread).getByText("核对分页和筛选条件是否都已覆盖。", { exact: true }).waitFor();
    await page.evaluate(() => document.fonts.ready);
    const rows = page.locator(`${thread} > .ext-msg-wrap`);
    const allRows = await rows.all();
    assert.equal(allRows.length, 5);
    const actionableRows = [];
    const intermediateRows = [];
    for (const row of allRows) {
      if (await row.locator(":scope > .msg-acts").count()) actionableRows.push(row);
      else intermediateRows.push(row);
    }
    assert.equal(intermediateRows.length, 1, "interleaved assistant commentary before tool call must omit .msg-acts");
    assert.match(await intermediateRows[0].locator(":scope > .msg").textContent(), /补齐最后一页的回归用例/);
    const results = [];
    for (const row of actionableRows) results.push(await measure(page, row, touch));

    // A tap on a nearby summary must still operate the tool disclosure.
    const neighbor = page.locator(`${thread} :is(.msg a[href], .tools summary, .ask-card [data-act="ask-reply"])`);
    const neighborHits = [];
    for (const control of await neighbor.all()) {
      await control.evaluate(node => node.scrollIntoView({ block: "center", behavior: "instant" }));
      neighborHits.push(await control.evaluate(node => {
        const r = node.getBoundingClientRect();
        return node.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
      }));
    }
    const rail = page.locator(`${thread === "#thread" ? "#pane-rail" : "#ext-rail"} .tr-dot:visible`);
    const railHits = await rail.evaluateAll(dots => dots.map(dot => {
      const r = dot.getBoundingClientRect();
      return dot.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    }));
    const overflow = await page.locator(thread).evaluate(node =>
      Math.max(node.scrollWidth - node.clientWidth, document.documentElement.scrollWidth - innerWidth));
    if (evidence) {
      await mkdir(evidence, { recursive: true });
      const example = rows.nth(1).locator(".msg");
      await example.evaluate(node => node.scrollIntoView({ block: "center", behavior: "instant" }));
      if (!touch) {
        await example.hover();
        const toolbar = rows.nth(1).locator(".msg-acts");
        await page.waitForFunction(node => getComputedStyle(node).opacity === "1", await toolbar.elementHandle());
      }
      await page.screenshot({ path: join(evidence, name + ".png") });
      await writeFile(join(evidence, name + ".json"), JSON.stringify({ results, neighborHits, railHits, overflow, errors }, null, 2) + "\n");
    }

    assert.deepEqual(errors, []);
    assert.equal(overflow, 0);
    assert.ok(neighborHits.length >= 4 && neighborHits.every(Boolean), JSON.stringify(neighborHits));
    assert.equal(railHits.length, width > 760 ? 2 : 0);
    assert.ok(railHits.every(Boolean), JSON.stringify(railHits));
    assert.equal(results.length, 4);
    for (const { paths, controls, outside, nextGap } of results) {
      assert.equal(outside, 0, "the toolbar and all its controls fit inside the message row");
      assert.ok(nextGap === null || nextGap >= 0, `toolbar overlaps its next row by ${-nextGap}px`);
      assert.ok(controls.length >= 2);
      for (const path of paths) {
        assert.equal(path.lost.length, 0, JSON.stringify(path.lost.slice(0, 5)));
      }
      for (const control of controls) {
        assert.ok(control.width >= 31 && control.height >= 31 && control.height <= 34, JSON.stringify(control));
        assert.ok(control.click && control.edgeHits.inside.every(Boolean), JSON.stringify(control));
        if (touch) {
          assert.ok(control.edgeHits.hitH >= 43.9, `touch msg-acts vertical hit >= 44px: ${JSON.stringify(control)}`);
          assert.ok(control.edgeHits.outsideHorizSafe.every(hit => !hit), `touch msg-acts must not steal horizontal neighbor: ${JSON.stringify(control)}`);
        } else {
          assert.ok(control.edgeHits.outside.every(hit => !hit), JSON.stringify(control));
        }
      }
    }
    if (touch) {
      const quoteStyle = await actionableRows[1].locator(".re-to-main").evaluate((node) => {
        const st = getComputedStyle(node);
        return { border: st.borderTopWidth, borderStyle: st.borderTopStyle, bg: st.backgroundColor };
      });
      assert.equal(quoteStyle.border, "0px", JSON.stringify(quoteStyle));
      assert.equal(quoteStyle.bg, "rgba(0, 0, 0, 0)", JSON.stringify(quoteStyle));
    }

    const tool = page.locator(`${thread} .tools details.tool`).first();
    await tool.locator("summary").click();
    assert.equal(await tool.getAttribute("open"), "");
    const user = rows.first().locator(".msg");
    if (touch) await user.tap();
    else await user.hover();
    const quote = rows.first().locator(".re-to-main");
    if (touch) await quote.tap();
    else await quote.click();
    assert.match(await quote.getAttribute("class"), /\bdone\b/);
    assert.deepEqual(errors, []);
  });
}
});

test("external session gone restores trailing message action bar in Chromium", async t => {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2,
    locale: "zh-CN", serviceWorkers: "block",
  });
  t.after(() => context.close());
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  const goneFixture = () => {
    window.__extGoneState = { status: "working", live: true };
    window.__extGoneStreams = [];
    const origEmit = EventSource.prototype.emit;
    EventSource.prototype.emit = function (type, data) {
      if (decodeURIComponent(this.path) === "/api/external/x3/chat") {
        if (!window.__extGoneStreams.includes(this)) window.__extGoneStreams.push(this);
        if (type === "patch") {
          data = {
            ...data,
            earlier: 0,
            msgs: [
              { kind: "user", text: "检查退出恢复逻辑。" },
              { kind: "assistant", text: "先收集日志。", phase: "commentary" },
              { kind: "tool", name: "Read", input: "app.log", output: "ok", tool_done: true },
              { kind: "assistant", text: "没有 turn_done 的尾条结论。" },
            ],
          };
        }
      }
      return origEmit.call(this, type, data);
    };
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(input, location.href);
      const res = await origFetch(input, init);
      if (url.pathname === "/api/external") {
        const body = await res.json();
        const sessions = (body.sessions || []).map((s) => (
          s.id === "x3" ? { ...s, status: window.__extGoneState.status, live: window.__extGoneState.live } : s
        ));
        return Response.json({ ...body, sessions });
      }
      return res;
    };
  };
  await context.route("http://collie-test.local/demo.js", route => route.fulfill({
    contentType: "application/javascript",
    body: demo + `\n;(${goneFixture})();\n`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("console", msg => { if (msg.type() === "error") errors.push(msg.text()); });

  await page.goto("http://collie-test.local/#/x/x3");
  await page.locator("#x-thread").getByText("没有 turn_done 的尾条结论。", { exact: true }).waitFor();
  const tailWrap = page.locator("#x-thread > .ext-msg-wrap").last();
  assert.equal(await tailWrap.locator(":scope > .msg-acts").count(), 0, "hidden while external session is working");

  await page.evaluate(() => {
    const stream = window.__extGoneStreams.at(-1);
    stream.emit("gone", {});
  });
  await page.locator("#x-status").getByText("已退出").waitFor();
  assert.equal(await tailWrap.locator(":scope > .msg-acts").count(), 1, "restored immediately when external session emits gone");

  await page.evaluate(() => { window.__extGoneState.status = "idle"; });
  await page.evaluate(() => window.duomuApp && document.dispatchEvent(new Event("visibilitychange")));
  assert.equal(await tailWrap.locator(":scope > .msg-acts").count(), 1, "remains visible after status settles to idle");
  assert.equal(await page.locator("#x-thread > .ext-msg-wrap").nth(1).locator(":scope > .msg-acts").count(), 0, "pre-tool commentary remains without action bar");
  assert.deepEqual(errors, []);
});

test("history session preserves finalized replies before standalone compaction and keeps code block actions on intermediate messages", async t => {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2,
    locale: "zh-CN", serviceWorkers: "block",
  });
  t.after(() => context.close());
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  const histMsgs = [
    { kind: "user", text: "第一轮核对。" },
    { kind: "assistant", text: "第一轮明确最终结论。", phase: "final_answer" },
    { kind: "compaction", text: "独立压缩摘要一" },
    { kind: "user", text: "第二轮核对。" },
    { kind: "assistant", text: "第二轮旧格式最终结论。" },
    { kind: "compaction", text: "独立压缩摘要二" },
    { kind: "user", text: "第三轮核对。" },
    { kind: "assistant", text: "第三轮过程说明含代码块：\n\n```js\nconst ok = true;\n```" },
    { kind: "tool", name: "Read", input: "a.js", output: "ok", tool_done: true },
    { kind: "assistant", text: "第三轮最终结论。", turn_done: true },
  ];
  const histFixture = (msgs) => {
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(input, location.href);
      if (url.pathname === "/api/transcript" && url.searchParams.get("session") === "s3") {
        return Response.json({ messages: msgs, earlier: 0 });
      }
      const res = await origFetch(input, init);
      if (url.pathname === "/api/super") return Response.json({ ...await res.json(), prompt_buttons: true });
      return res;
    };
  };
  await context.route("http://collie-test.local/demo.js", route => route.fulfill({
    contentType: "application/javascript",
    body: demo + `\n;(${histFixture})(${JSON.stringify(histMsgs)});\n`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("console", msg => { if (msg.type() === "error") errors.push(msg.text()); });

  await page.goto("http://collie-test.local/#/h/h1");
  await page.locator("#x-thread").getByText("第三轮最终结论。", { exact: true }).waitFor();
  const actsFor = async (text) => page.locator("#x-thread > .ext-msg-wrap", { hasText: text }).locator(":scope > .msg-acts").count();
  assert.equal(await actsFor("第一轮明确最终结论。"), 1, "explicit final_answer before compaction keeps action bar");
  assert.equal(await actsFor("第二轮旧格式最终结论。"), 1, "legacy final reply before standalone compaction keeps action bar");
  assert.equal(await actsFor("第三轮过程说明含代码块"), 0, "pre-tool intermediate message hides bottom action bar");
  assert.equal(await actsFor("第三轮最终结论。"), 1, "turn_done final reply keeps action bar");

  const intermediateCode = page.locator("#x-thread > .ext-msg-wrap", { hasText: "第三轮过程说明含代码块" }).locator(".md-code");
  assert.equal(await intermediateCode.locator("[data-prompt-button=code]").count(), 1, "in-body code prompt button stays intact");
  assert.equal(await intermediateCode.locator("[data-share-block=code]").count(), 1, "in-body code share button stays intact");
  assert.deepEqual(errors, []);
});
