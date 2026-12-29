import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createServer, request } from "node:http";
import { createRequire } from "node:module";

const { chromium } = createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT);
const upstream = new URL(process.env.FIXTURE_HUB_ORIGIN);
const recording = readFileSync(process.env.FIXTURE_HUB_RECORDING, "utf8").trimEnd()
  .split("\n").map(line => JSON.parse(line));
const snapshots = new Map(recording.filter(row => row.path).map(row => [row.path, row.payload]));
const events = recording.filter(row => row.event);
const last = events.at(-1);
assert.equal(last.event, "super");
const frame = ({ event, payload }) => `event: ${event}\ndata: ${JSON.stringify(payload)}\n\n`;
const subscribers = new Set();

async function checkDecisionLayout(page, mobile) {
  const layout = await page.evaluate(() => {
    const fixture = document.createElement("section");
    const longToken = "long_option_without_breaks_".repeat(12);
    fixture.style.cssText = "position:fixed;inset:0 auto auto 0;width:min(100vw,600px)";
    fixture.innerHTML = `<section class="ask"><div class="ask-q">
      <div class="q">${longToken}</div>
      <section class="approval-context expanded">
        <div class="approval-context-text">${longToken}</div>
        <div class="approval-context-actions"><a class="btn small ghost approval-context-source" href="#/collie">View source message</a></div>
      </section></div>
      <div class="choices"><button class="choice"><span class="n">1</span><span class="l">${longToken}</span></button></div>
    </section>`;
    document.body.append(fixture);
    try {
      const source = fixture.querySelector(".approval-context-source");
      const text = fixture.querySelector(".approval-context-text");
      source.scrollIntoView({ block: "center", behavior: "instant" });
      const range = document.createRange();
      range.selectNodeContents(source);
      const after = getComputedStyle(source, "::after");
      const hitHeight = after.content && after.content !== "none" && after.position === "absolute"
        ? Math.max(source.offsetHeight, parseFloat(after.height) || 0)
        : source.offsetHeight;
      const r = source.getBoundingClientRect();
      const midX = r.left + r.width / 2;
      const edgeHit = source.contains(document.elementFromPoint(midX, r.top - 5))
        && source.contains(document.elementFromPoint(midX, r.bottom + 5));
      return {
        indent: range.getBoundingClientRect().x - text.getBoundingClientRect().x,
        height: source.offsetHeight,
        hitHeight,
        edgeHit,
        overflow: [...fixture.querySelectorAll(".q, .approval-context-text, .choice .l")]
          .map(node => node.scrollWidth - node.clientWidth),
      };
    } finally {
      fixture.remove();
    }
  });
  assert.deepEqual(
    { indent: layout.indent, height: layout.height, overflow: layout.overflow },
    { indent: 0, height: 32, overflow: [0, 0, 0] },
  );
  if (mobile) {
    assert.ok(layout.hitHeight >= 43.9, `mobile source button touch hit >= 44px, got ${layout.hitHeight}`);
    assert.equal(layout.edgeHit, true, "mobile source button outer vertical touch band hits control");
  }
}

async function checkThreadQuestionLayout(page, mobile) {
  const layout = await page.evaluate(() => {
    const thread = document.createElement("div");
    const longToken = "long_option_without_breaks_".repeat(12);
    const longLabel = "Review the source and keep the existing configuration. ".repeat(8);
    thread.className = "thread";
    thread.style.cssText = "position:fixed;inset:0 auto auto 0;width:min(100vw,760px);max-height:100vh;overflow:auto";
    thread.innerHTML = `<div class="ask-card open">
      <div class="recap">${longToken}</div>
      <div class="q"><span class="dot blocked"></span>${longToken}</div>
      <div class="opts"><button class="btn small">${longLabel}</button><button class="btn small">${longToken}</button></div>
    </div><div class="ask-card">
      <div class="opts"><span class="opt">${longToken}</span></div>
      <div class="answer">${longToken}</div>
    </div><div class="ask-card open"><div class="opts"><button class="btn small">A</button></div></div>`;
    document.body.append(thread);
    try {
      const buttons = [...thread.querySelectorAll(".opts .btn")];
      const shortBtn = buttons.at(-1);
      shortBtn.scrollIntoView({ block: "center", behavior: "instant" });
      const after = getComputedStyle(shortBtn, "::after");
      const shortOptionHitHeight = after.content && after.content !== "none" && after.position === "absolute"
        ? Math.max(shortBtn.offsetHeight, parseFloat(after.height) || 0)
        : shortBtn.offsetHeight;
      const r = shortBtn.getBoundingClientRect();
      const midX = r.left + r.width / 2;
      const shortOptionEdgeHit = shortBtn.contains(document.elementFromPoint(midX, r.top - 5))
        && shortBtn.contains(document.elementFromPoint(midX, r.bottom + 5));
      return {
        overflow: Math.max(...[thread, ...thread.querySelectorAll(".ask-card, .opts, .opt, .btn")]
          .map(node => node.scrollWidth - node.clientWidth)),
        shortOptionHeight: shortBtn.offsetHeight,
        shortOptionHitHeight,
        shortOptionEdgeHit,
        longOptionsWrap: buttons.slice(0, -1).every(button => button.offsetHeight > shortBtn.offsetHeight),
      };
    } finally {
      thread.remove();
    }
  });
  assert.equal(layout.overflow, 0);
  assert.equal(layout.shortOptionHeight, 32);
  if (mobile) {
    assert.ok(layout.shortOptionHitHeight >= 43.9, `mobile option touch hit >= 44px, got ${layout.shortOptionHitHeight}`);
    assert.equal(layout.shortOptionEdgeHit, true, "mobile option outer vertical touch band hits control");
  }
  assert.equal(layout.longOptionsWrap, true);
}

async function checkHeatmapLayout(page, mobile) {
  await page.evaluate(() => document.fonts.ready);
  const layout = await page.evaluate(mobile => {
    const fixture = document.createElement("div");
    fixture.style.cssText = "position:fixed;inset:0 auto auto 0;width:min(100vw,760px)";
    fixture.innerHTML = window.duomuStats.renderPage({
      today: { now_hour: 12 },
      summary: { heatmap_7d: ["2026-12-10", "2026-12-11", "2026-12-12"].map(date => ({ date })) },
    }, {}, { coarse: mobile });
    document.body.append(fixture);
    try {
      const days = [...fixture.querySelectorAll(".tu-hm-day")];
      const x = selector => fixture.querySelector(selector).getBoundingClientRect().left;
      return { dayCount: days.length, overflow: Math.max(...days.map(day => day.scrollWidth - day.clientWidth)),
        axisOffset: x(".tu-hm-ticks") - x(".tu-hm-cells") };
    } finally {
      fixture.remove();
    }
  }, mobile);
  assert.deepEqual(layout, { dayCount: 3, overflow: 0, axisOffset: 0 });
}

async function checkOutboundPreviewLayout(page, mobile) {
  const layout = await page.evaluate(() => {
    const fixture = document.createElement("section");
    const longToken = "long_option_without_breaks_".repeat(12);
    const longBody = "第一行内容，把外发消息的正文完整展示出来。\n".repeat(40);
    fixture.style.cssText = "position:fixed;inset:0 auto auto 0;width:min(100vw,600px)";
    // Mirrors the .ask markup emitted by superAskHTML/askHTML with message_preview.
    fixture.innerHTML = `<section class="ask" data-pane="w1:p1">
      <div class="ask-head"><span class="dot blocked"></span><span class="who">worker-1</span><span>需要你确认</span></div>
      <div class="ask-q"><div class="q">Run this command?</div>
        <div class="ctx"><pre class="ctx-code">lark-cli im +messages-send --chat-id oc_1 --text "..."</pre></div></div>
      <p class="approval-command-boundary">这是外发操作，每次都需要确认，不会保存授权。</p>
      <section class="approval-preview" data-message-preview="">
        <p class="approval-preview-target" data-message-preview-target="group"><span class="k">发给</span><span class="v">${longToken}</span></p>
        <p class="approval-preview-mentions"><span class="k">提及</span>
          <span class="approval-preview-mention">@张三</span><span class="approval-preview-mention">@${longToken}</span></p>
        <div class="approval-preview-body" role="group" aria-label="消息正文">${longBody}</div>
        <p class="approval-preview-truncated">内容已截断，仅显示前面部分</p>
      </section>
      <div class="choices"><button class="choice"><span class="n">1</span><span class="l">允许</span></button>
        <button class="choice"><span class="n">2</span><span class="l">不允许</span></button></div>
    </section>`;
    document.body.append(fixture);
    try {
      const preview = fixture.querySelector(".approval-preview");
      const body = fixture.querySelector(".approval-preview-body");
      const overflow = [...fixture.querySelectorAll(".ask, .approval-preview, .approval-preview-target, .approval-preview-mentions, .approval-preview-body, .choice .l")]
        .map(node => node.scrollWidth - node.clientWidth);
      return {
        rendered: !!preview && getComputedStyle(preview).display === "flex",
        overflow: Math.max(...overflow),
        viewportOverflow: fixture.scrollWidth - fixture.clientWidth,
        bodyScrolls: body.scrollHeight > body.clientHeight,
        truncatedVisible: !!fixture.querySelector(".approval-preview-truncated")?.offsetParent,
        mentionCount: fixture.querySelectorAll(".approval-preview-mention").length,
      };
    } finally {
      fixture.remove();
    }
  });
  assert.equal(layout.rendered, true);
  assert.equal(layout.overflow, 0);
  assert.equal(layout.viewportOverflow, 0);
  assert.equal(layout.bodyScrolls, true);
  assert.equal(layout.truncatedVisible, true);
  assert.equal(layout.mentionCount, 2);
  console.log(`outbound preview layout passed (${mobile ? "mobile" : "desktop"})`);
}

async function checkReportSourceLayout(page, widths) {
  await page.evaluate(() => document.fonts.ready);
  for (const width of widths) {
    const sizes = await page.evaluate(width => {
      const fixture = document.createElement("div");
      fixture.style.cssText = `position:fixed;inset:0 auto auto 0;width:${width}px`;
      const titles = ["发布计划", "LongSessionTitleWithoutSpaces".repeat(4)];
      fixture.innerHTML = titles.map(title => window.duomuReportSource.originHTML({
        title, agent: "Claude Code", machine: "Sample-Review-Computer",
      }, text => text)).join("");
      document.body.append(fixture);
      try {
        return [...fixture.children].map(row => {
          const title = row.querySelector(".report-source-title");
          const meta = row.querySelector(".report-source-meta");
          const range = document.createRange();
          range.selectNodeContents(meta);
          const bounds = row.getBoundingClientRect();
          return {
            titleOverflow: title.scrollWidth - title.clientWidth,
            titleEllipsis: getComputedStyle(title).textOverflow,
            rowOverflow: row.scrollWidth - row.clientWidth,
            metaFits: meta.scrollWidth === meta.clientWidth && [...range.getClientRects()].every(rect =>
              rect.left >= bounds.left - 1 && rect.right <= bounds.right + 1
              && rect.top >= bounds.top - 1 && rect.bottom <= bounds.bottom + 1),
          };
        });
      } finally {
        fixture.remove();
      }
    }, width);
    const [short, long] = sizes;
    assert.equal(short.titleOverflow, 0, `short title fits in a ${width}px source row`);
    assert.ok(long.titleOverflow > 0, `long title exceeds its own width in a ${width}px source row`);
    assert.equal(long.titleEllipsis, "ellipsis");
    assert.ok(sizes.every(size => size.metaFits && size.rowOverflow === 0),
      `metadata and separators fit in a ${width}px source row`);
  }
}

const server = createServer((req, res) => {
  if (req.method === "GET" && req.url.startsWith("/api/events?workers=summary")) {
    res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-store" });
    for (const event of events.slice(0, -1)) res.write(frame(event));
    subscribers.add(res);
    res.on("close", () => subscribers.delete(res));
    return;
  }
  if (req.method === "GET" && snapshots.has(req.url)) {
    res.writeHead(200, { "content-type": "application/json", "cache-control": "no-store" });
    res.end(JSON.stringify(snapshots.get(req.url)));
    return;
  }
  const proxy = request({
    hostname: upstream.hostname, port: upstream.port,
    path: req.url, method: req.method, headers: req.headers,
  }, reply => {
    res.writeHead(reply.statusCode, reply.headers);
    reply.pipe(res);
  });
  proxy.on("error", () => {
    if (!res.headersSent) res.writeHead(502);
    res.end();
  });
  res.on("close", () => proxy.destroy());
  req.pipe(proxy);
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const origin = `http://127.0.0.1:${server.address().port}`;
try {
  const browser = await chromium.launch();
  try {
    for (const [label, viewport] of [
      ["desktop", { width: 1280, height: 900 }],
      ["mobile", { width: 390, height: 844 }],
    ]) {
      const context = await browser.newContext({ viewport, isMobile: label === "mobile", hasTouch: label === "mobile" });
      try {
        const [name, value] = process.env.FIXTURE_HUB_COOKIE.split("=");
        await context.addCookies([{ name, value, url: origin }]);
        const page = await context.newPage();
        const errors = [];
        page.on("pageerror", error => errors.push(error.message));
        const connected = page.waitForResponse(response => response.url().includes("/api/events?"));
        await page.goto(origin + "/#/collie", { waitUntil: "domcontentloaded", timeout: 15000 });
        await page.locator("#super-thread").getByText("Fixture: snapshot is ready", { exact: true })
          .waitFor({ timeout: 15000 });
        await connected;
        const updated = page.locator("#super-thread").getByText("Fixture: update arrived over SSE", { exact: true });
        assert.equal(await updated.count(), 0);
        assert.ok(subscribers.size > 0);
        for (const stream of subscribers) stream.write(frame(last));
        await updated.waitFor({ timeout: 10000 });
        const mobile = label === "mobile";
        await checkDecisionLayout(page, mobile);
        await checkThreadQuestionLayout(page, mobile);
        await checkHeatmapLayout(page, mobile);
        await checkOutboundPreviewLayout(page, mobile);
        await checkReportSourceLayout(page, mobile ? [200, 270] : [484]);
        assert.deepEqual(errors, []);
        console.log(`${label}: REST/SSE replay, decision cards, heatmap, outbound preview, and report-source layout passed`);
      } finally {
        for (const stream of subscribers) stream.end();
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
} finally {
  server.closeAllConnections();
  server.close();
}
