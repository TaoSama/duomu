// Real-browser checks for the Feishu reader: the real reader scripts and CSS
// in Chromium against a local stand-in for the hub's read, lookup, avatar and
// media routes. All data is made up.
//
//   COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright \
//   COLLIE_TEST_CHROMIUM=/path/to/chrome \
//     node --test scripts/test/lark-artifact-reader-browser.test.mjs
//
// Without COLLIE_TEST_PLAYWRIGHT every case is skipped.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import { deflateSync } from "node:zlib";
import { test } from "node:test";

const pwPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const browserTest = pwPath ? test : test.skip;
const web = (name) => readFileSync(new URL("../../web/" + name, import.meta.url));

const SCRIPTS = ["markdown.js", "icons.js", "lark-doc-icons.js", "app-sheet-grid.js", "app-lark-artifact-core.js", "app-lark-artifact-doc.js",
  "app-lark-artifact-sheet.js", "app-lark-artifact-store.js", "app-lark-artifact-lookup.js",
  "app-lark-artifact-view.js", "app-lark-artifact-launch.js", "app-lark-artifact-reader.js"];
const STYLES = ["app.css", "app-lark-artifact.css", "app-lark-artifact-doc.css"];

// A solid-color PNG of the given size.
function png(width, height, [r, g, b]) {
  const crc = (buf) => {
    let c = ~0;
    for (const byte of buf) {
      c ^= byte;
      for (let k = 0; k < 8; k++) c = (c >>> 1) ^ (0xedb88320 & -(c & 1));
    }
    return ~c >>> 0;
  };
  const chunk = (type, data) => {
    const out = Buffer.alloc(12 + data.length);
    out.writeUInt32BE(data.length, 0);
    out.write(type, 4, "ascii");
    data.copy(out, 8);
    out.writeUInt32BE(crc(Buffer.concat([Buffer.from(type, "ascii"), data])), 8 + data.length);
    return out;
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header[8] = 8;
  header[9] = 2;
  const row = Buffer.concat([Buffer.from([0]), Buffer.from(Array.from({ length: width }, () => [r, g, b]).flat())]);
  const raw = Buffer.concat(Array.from({ length: height }, () => row));
  return Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), chunk("IHDR", header),
    chunk("IDAT", deflateSync(raw)), chunk("IEND", Buffer.alloc(0))]);
}

const DOC_XML = '<title id="D1">Reader fixture</title>' +
  '<p id="p1">Owner <cite type="user" user-id="ou_one" user-name="甲一"></cite> and <cite type="user" user-id="ou_two" user-name="乙二"></cite> agree.</p>' +
  '<p id="p2">' + Array.from({ length: 24 }, () => '<cite type="user" user-id="ou_long" user-name="丙"></cite>').join(" ") + '</p>' +
  '<chat_card id="c1" name="Joined group" chat-id="oc_in"></chat_card><chat_card id="c2" name="Other group whose name is far too long for a phone" chat-id="oc_out"></chat_card>' +
  '<html5-block id="h5" alt="A long summary of a timeline that Feishu draws as a picture and the reader can only describe in words."></html5-block>' +
  '<whiteboard id="wb" token="WB1" width="820" height="713"></whiteboard>' +
  Array.from({ length: 30 }, (_, i) => `<p id="f${i}">Filler paragraph ${i} keeps the page long enough to scroll.</p>`).join("");

const DOC = { artifact: "a", share: "s", kind: "docx", format: "xml", url: "https://team.feishu.cn/docx/DOC1",
  browser_url: "https://team.feishu.cn/docx/DOC1", document_id: "DOC1", title: "Reader fixture", content: DOC_XML };

const SHEET = {
  artifact: "a2", share: "s2", kind: "sheet", format: "csv", url: "https://team.feishu.cn/sheets/S1?sheet=t",
  title: "Plan", content: "[row=1] Name,Area,Note\n[row=2] a,b,c\n[row=3] d,e,f",
  row_indices: [1, 2, 3], col_indices: ["A", "B", "C"],
  location: { sheet_id: "t", sheet_title: "Plan", actual_range: "A1:C3" },
  sheet_style: {
    layout: { column_widths: [{ cols: "A:C", width: 120 }] },
    cells: { ranges: [{ row_indices: [1, 2, 3], col_indices: ["A", "B", "C"], cells: [[{ b: 1 }, { b: 1 }, { b: 1 }], [{}, {}, { nt: 1 }], [{}, {}, {}]] }] },
    filter: "B1:C3",
  },
};

const readJSON = (req) => new Promise((resolve) => {
  let body = "";
  req.on("data", (d) => { body += d; });
  req.on("end", () => resolve(JSON.parse(body)));
});

async function setup(t, { width = 900, height = 900, lang = "en", owner = "ou_owner", modifier = "ou_one",
  modifiedAt = Math.floor(Date.now() / 1000), timezoneId, now, docResult = DOC } = {}) {
  const { chromium } = createRequire(import.meta.url)(pwPath);
  const avatar = png(8, 8, [51, 112, 255]);
  const board = png(410, 356, [200, 220, 250]);
  const lookups = [];
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://x");
    const send = (code, type, body) => { res.writeHead(code, { "Content-Type": type }); res.end(body); };
    if (url.pathname === "/") return send(200, "text/html; charset=utf-8",
      `<!doctype html><html lang="en" data-theme="light"><head><meta name="viewport" content="width=device-width">` +
      // Safari has no scroll anchoring; switch Chromium's off so the reader keeps the place itself.
      // The file viewer gives the reader a fixed pane; its own scroller scrolls.
      `<style>* { overflow-anchor: none; } #lark-artifact-reader { position: fixed; inset: 0; }</style>${STYLES.map((s) => `<link rel="stylesheet" href="/${s}">`).join("")}</head><body>` +
      `<script>globalThis.DuomuI18n={getLang:()=>${JSON.stringify(lang)},t:(k,v,zh)=>({"larkReader.groupCardJoined":"Group card (Joined)","larkReader.groupCard":"Group card","larkReader.modified":"Modified {when}","common.today":"Today","common.yesterday":"Yesterday"}[k]||zh||k).replace(/\\{(\\w+)\\}/g,(_,m)=>v?.[m]??"")}</script>` +
      `${SCRIPTS.map((s) => `<script src="/${s}"></script>`).join("")}</body></html>`);
    if (url.pathname === "/api/super/lark-artifact/read") {
      readJSON(req).then((q) => send(200, "application/json", JSON.stringify(q.share === "s2" ? SHEET : docResult)));
      return;
    }
    if (url.pathname === "/api/super/lark-artifact/lookup") {
      readJSON(req).then(async (q) => {
        lookups.push(q);
        await gate; // the test decides when answers arrive
        // Like the hub, a document lookup also names its owner and last editor.
        const doc = q.doc ? { owner, modifier, modified_at: modifiedAt } : undefined;
        const users = {};
        for (const id of new Set([...q.users, ...(doc ? [doc.owner, doc.modifier] : [])])) {
          users[id] = { name: { ou_one: "Member One", ou_two: "Member Two", ou_owner: "Owner Three", ou_long: "Member With A Considerably Longer English Name",
            ou_wide: "Owner With An Exceptionally Long Display Name" }[id] };
          if (q.pictures) users[id].avatar = `/api/super/lark-artifact/avatar?u=${id}`;
        }
        const chats = {};
        for (const id of q.chats || []) chats[id] = { name: id, joined: id === "oc_in", avatar: "/api/super/lark-artifact/avatar?u=" + id };
        send(200, "application/json", JSON.stringify({ users, chats, doc }));
      });
      return;
    }
    if (url.pathname === "/api/super/lark-artifact/avatar") return send(200, "image/png", avatar);
    if (url.pathname === "/api/super/lark-artifact/media") return send(200, "image/png", board);
    const name = url.pathname.slice(1);
    if ([...SCRIPTS, ...STYLES].includes(name)) return send(200, name.endsWith(".css") ? "text/css" : "text/javascript", web(name));
    send(404, "text/plain", "");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  t.after(async () => {
    release();
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
  const page = await browser.newPage({ viewport: { width, height }, timezoneId });
  if (now) await page.clock.setFixedTime(now);
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  await page.goto(`http://127.0.0.1:${server.address().port}/`);
  return { page, errors, lookups, release };
}

const open = (page, share) => page.evaluate(async (share) => {
  await globalThis.duomuLarkReader.openTask({ task: "t.md", artifact: "a", share });
}, share);

browserTest("names, group cards and the owner land without moving the page; pictures fill avatars in place", async (t) => {
  const { page, errors, lookups, release } = await setup(t);
  await open(page, "s");
  await page.waitForSelector(".lk-doc [data-lk-user]");
  // Read from further down: names landing above must not move what is being read.
  await page.evaluate(() => document.querySelector('[data-lk-block="f20"]').scrollIntoView());
  const place = () => page.evaluate(() => ({
    doc: document.querySelector(".lk-doc").offsetTop,
    p2: document.querySelector('[data-lk-block="p2"]').offsetHeight,
    reading: document.querySelector('[data-lk-block="f20"]').getBoundingClientRect().top,
    names: [...document.querySelectorAll("[data-lk-block=p1] .lk-mention-name")].map((e) => e.textContent),
  }));
  const before = await place();
  assert.deepEqual(before.names, ["甲一", "乙二"], "the document's own names show first");
  release();
  await page.waitForFunction(() => document.querySelectorAll(".lk-meta-person").length === 2 && [...document.querySelectorAll("[data-lk-user] .lk-avatar")].every((a) => a.querySelector("img")));
  await page.waitForFunction(() => document.querySelectorAll(".lk-chat-avatar img").length === 2);
  const after = { ...await place(), ...await page.evaluate(() => ({
    owners: [...document.querySelectorAll(".lk-meta-person .lk-mention-name")].map((e) => e.textContent),
    time: document.querySelector(".lk-meta-time")?.textContent,
    labels: [...document.querySelectorAll("[data-lk-chat-label]")].map((e) => e.textContent),
    avatarSize: [...document.querySelectorAll("[data-lk-block=p1] .lk-avatar")].map((e) => [e.offsetWidth, e.offsetHeight]),
    filled: [...document.querySelectorAll("[data-lk-user] .lk-avatar")].every((a) => {
      const img = a.querySelector("img");
      return img && img.offsetWidth === a.clientWidth && img.offsetHeight === a.clientHeight;
    }),
    pictured: [...document.querySelectorAll("[data-lk-user] .lk-avatar img, .lk-chat-avatar img")].every((i) => i.naturalWidth > 0),
  })) };
  assert.deepEqual(after.names, ["Member One", "Member Two"]);
  assert.deepEqual(after.owners, ["Owner Three", "Member One"]);
  assert.equal(after.time, "Modified Today");
  assert.deepEqual(after.labels, ["Group card (Joined)", "Group card"]);
  assert.equal(after.doc, before.doc, "the owner row has its room before it fills");
  assert.ok(after.p2 > before.p2, "the longer names reflowed the text above");
  assert.ok(Math.abs(after.reading - before.reading) <= 1, `reading position moved ${before.reading} -> ${after.reading}`);
  assert.ok(after.filled, "pictures fill the avatar circles");
  assert.deepEqual(after.avatarSize, [[16, 16], [16, 16]], "pictures keep the avatar's size");
  assert.ok(after.pictured);
  // Names (with groups and the owner) first, then pictures.
  assert.equal(lookups[0].pictures, undefined);
  assert.deepEqual([...lookups[0].users].sort(), ["ou_long", "ou_one", "ou_two"]);
  assert.equal(lookups[0].doc, "DOC1");
  assert.ok(lookups.slice(1).every((q) => q.pictures === true));
  assert.deepEqual(errors, []);
});

browserTest("someone contact search cannot find gets no empty chip in the owner row", async (t) => {
  const { page, release } = await setup(t, { modifier: "ou_gone" });
  release();
  await open(page, "s");
  await page.waitForSelector(".lk-meta-time");
  const meta = await page.evaluate(() => [...document.querySelectorAll(".lk-meta-person")].map((e) => e.dataset.lkUser));
  assert.deepEqual(meta, ["ou_owner"]);
});

browserTest("the last change counts days in the reader's time zone and names another year", async (t) => {
  const at = (iso) => Math.floor(Date.parse(iso) / 1000);
  // 07:00 in Shanghai is still the previous day in UTC.
  const now = "2026-12-15T07:00:00+08:00";
  for (const [modified, want] of [["2026-12-14T20:00:00+08:00", "Modified Yesterday"], ["2026-12-15T06:00:00+08:00", "Modified Today"],
    ["2025-12-30T10:00:00+08:00", "Modified December 30, 2025"]]) {
    const { page, release } = await setup(t, { timezoneId: "Asia/Shanghai", now, modifiedAt: at(modified) });
    release();
    await open(page, "s");
    await page.waitForSelector(".lk-meta-time");
    assert.equal(await page.textContent(".lk-meta-time"), want, modified);
    await page.close();
  }
});

browserTest("opening at the top keeps the title in view when the owner row wraps", async (t) => {
  const { page, release } = await setup(t, { width: 800, height: 900, owner: "ou_long", modifier: "ou_wide" });
  release();
  await open(page, "s");
  await page.waitForFunction(() => document.querySelectorAll(".lk-meta-person").length === 2);
  const state = await page.evaluate(() => ({
    top: document.querySelector("[data-lk-scroll]").scrollTop,
    meta: document.querySelector(".lk-doc-meta").offsetHeight,
  }));
  assert.ok(state.meta > 22, `the owner row wrapped (${state.meta}px)`);
  assert.equal(state.top, 0, "the page stays at its top");
});

browserTest("a phone shows the owner row on one compact line and keeps group names on one line", async (t) => {
  const { page, release } = await setup(t, { width: 390, height: 844 });
  release();
  await open(page, "s");
  await page.waitForFunction(() => document.querySelectorAll(".lk-meta-person").length === 2);
  const phone = await page.evaluate(() => {
    const name = document.querySelector('[data-lk-chat="oc_out"] .lk-chat-head strong');
    const metaEl = document.querySelector(".lk-doc-meta");
    const sc = document.querySelector(".lk-scroll");
    return {
      meta: getComputedStyle(metaEl).display,
      metaFs: getComputedStyle(metaEl).fontSize,
      metaH: Math.round(metaEl.getBoundingClientRect().height),
      overflow: sc.scrollWidth - sc.clientWidth,
      nameHeight: name.offsetHeight, cut: name.scrollWidth > name.clientWidth, title: name.title,
    };
  });
  assert.equal(phone.meta, "flex");
  assert.equal(phone.metaFs, "13px");
  assert.ok(phone.metaH > 0 && phone.metaH <= 24, `expected compact single-line meta, got ${phone.metaH}px`);
  assert.equal(phone.overflow, 0);
  assert.equal(phone.nameHeight, 24, "one line");
  assert.ok(phone.cut, "the long name is cut with an ellipsis");
  assert.equal(phone.title, "Other group whose name is far too long for a phone");
});

browserTest("a web block's summary keeps its width on a phone", async (t) => {
  const { page, errors } = await setup(t, { width: 390, height: 844 });
  await open(page, "s");
  await page.waitForSelector(".lk-ph");
  const box = await page.evaluate(() => {
    const ph = document.querySelector(".lk-ph");
    const main = ph.querySelector(".lk-ph-main").getBoundingClientRect();
    const btn = ph.querySelector(".lk-open").getBoundingClientRect();
    return { main: main.width, inner: ph.clientWidth, buttonBelow: btn.top >= main.bottom };
  });
  assert.ok(box.buttonBelow, "the open button drops below the summary");
  assert.ok(box.main > box.inner * 0.7, `summary width ${box.main} of ${box.inner}`);
  assert.deepEqual(errors, []);
});

browserTest("a whiteboard fills its board's box at Feishu's size", async (t) => {
  const { page } = await setup(t);
  await open(page, "s");
  await page.waitForFunction(() => document.querySelector(".lk-figure-whiteboard img")?.naturalWidth > 0);
  const wb = await page.evaluate(() => {
    const img = document.querySelector(".lk-figure-whiteboard img");
    const r = img.getBoundingClientRect();
    return { fit: getComputedStyle(img).objectFit, ratio: r.width / r.height, width: r.width };
  });
  assert.equal(wb.fit, "contain");
  assert.ok(Math.abs(wb.ratio - 820 / 713) < 0.02, `box ratio ${wb.ratio}`);
  assert.ok(wb.width <= 820);
});

browserTest("a sheet shows filter buttons on its filter's header row and note corners", async (t) => {
  const { page, errors } = await setup(t);
  await open(page, "s2");
  await page.waitForSelector(".lk-grid");
  const marks = await page.evaluate(() => ({
    filters: [...document.querySelectorAll("td.lk-filtered")].map((td) => td.querySelector("[data-lk-cell]").dataset.lkCell),
    buttons: [...document.querySelectorAll(".lk-filter-btn")].map((b) => getComputedStyle(b).position),
    noted: [...document.querySelectorAll("td.lk-noted")].map((td) => td.querySelector("[data-lk-cell]").dataset.lkCell),
    corner: getComputedStyle(document.querySelector("td.lk-noted"), "::after").width,
  }));
  assert.deepEqual(marks.filters, ["B1", "C1"]);
  assert.deepEqual(marks.buttons, ["absolute", "absolute"]);
  assert.deepEqual(marks.noted, ["C2"]);
  assert.equal(marks.corner, "6.5px");
  assert.deepEqual(errors, []);
});

browserTest("anchored callouts and independently scrollable embeds fit the phone reader", async (t) => {
  const child = {
    ...SHEET,
    title: "",
    sheets: [{ id: "t", title: "t" }, { id: "named", title: "Schedule" }],
    content: Array.from({ length: 40 }, (_, i) => `[row=${i+1}] Name,Area,Note`).join("\n"),
    row_indices: Array.from({ length: 40 }, (_, i) => i + 1),
    location: { ...SHEET.location, actual_range: "A1:C40", block_id: "sheet1", sheet_title: "t" },
    parent: { artifact: DOC.artifact, share: DOC.share, block_id: "sheet1", url: DOC.url },
    sheet_style: {
      layout: { column_widths: [{ cols: "A:C", width: 200 }], merged_cells: [{ range: "A1:B1" }] },
      cells: { ranges: [{ row_indices: [1], col_indices: ["A"], cells: [[{
        bg: "#ffdddd", rt: [["link", "Name", "https://example.com/name"]],
      }]] }] },
    },
  };
  const { page, errors, release } = await setup(t, {
    width: 390, height: 844,
    docResult: {
      ...DOC,
      location: { block_id: "anchor" },
      content: '<callout id="call"><p>Opening text</p><p id="anchor">Anchored text</p></callout>' +
        '<html5-block data-ref="timeline" alt="Timeline"></html5-block>' +
        '<sheet id="sheet1" sheet-id="t" token="S1"></sheet><p id="blank1"></p><p id="blank2"></p><p>After the grid</p>',
      html_blocks: { timeline: '<script>window.bad=true</script><svg width="240" height="77"><text x="0" y="21">Rendered timeline</text></svg>' },
      embedded_sheets: [child],
    },
  });
  release();
  await open(page, "s");
  await page.waitForSelector('[data-lk-highlight="true"]');
  const frame = page.frameLocator(".lk-html-frame");
  await frame.getByText("Rendered timeline").waitFor();
  assert.equal(await frame.locator("script").count(), 0);
  await page.waitForFunction(() => document.querySelector(".lk-html-frame").offsetHeight < 150);
  const layout = await page.evaluate(() => {
    const tabs = document.querySelector(".lk-tabs").getBoundingClientRect();
    const callout = document.querySelector(".lk-callout").getBoundingClientRect();
    const grid = document.querySelector(".lk-embed .lk-grid-scroll");
    const scroller = document.querySelector(".lk-scroll");
    return {
      offset: callout.top - tabs.bottom,
      outerOverflow: scroller.scrollWidth - scroller.clientWidth,
      horizontal: grid.scrollWidth > grid.clientWidth,
      vertical: grid.scrollHeight > grid.clientHeight,
      blankHeight: document.querySelector('[data-lk-block="blank1"]').offsetHeight,
    };
  });
  assert.ok(layout.offset >= 0);
  assert.equal(layout.outerOverflow, 0);
  assert.equal(layout.blankHeight, 0);
  assert.ok(layout.horizontal && layout.vertical);
  assert.equal(await page.locator(".lk-embed td.lk-tint").getAttribute("colspan"), "2");
  assert.equal(await page.locator(".lk-embed td.lk-tint a").getAttribute("href"), "https://example.com/name");
  await page.locator('.lk-embed [data-lk-cell="C2"]').press("Enter");
  assert.equal(await page.locator(".lk-embed [data-lk-current-cell]").textContent(), "C2");
  await page.locator("[data-lk-embed-open]").click();
  await page.waitForSelector(".lk-inner > .lk-sheet");
  assert.equal(await page.locator(".lk-tab.active .lk-tab-label").textContent(), "工作表");
  assert.deepEqual(await page.locator(".lk-sheet-tab").allTextContents(), ["工作表", "Schedule"]);
  assert.equal(await page.evaluate(() => duomuLarkView.createLarkView({ tx: (_, zh) => zh }).tabSubtitle({
    kind: "sheet", response: { location: { sheet_title: "t", sheet_id: "t" } },
  })), "飞书电子表格");
  await page.keyboard.press("Escape");
  await page.waitForSelector(".lk-embed .lk-grid");
  assert.deepEqual(errors, []);
});

browserTest("a desktop HTML block expands beyond the viewport cap and reveals its final SVG node", async (t) => {
  const { page, errors, release } = await setup(t, {
    width: 1280, height: 960,
    docResult: {
      ...DOC,
      content: '<html5-block id="tall" data-ref="timeline"></html5-block><p id="next">After the timeline</p>',
      html_blocks: {
        timeline: '<svg style="display:block" width="800" height="780" viewBox="0 0 800 780">' +
          '<text x="20" y="760">Final milestone</text></svg>',
      },
    },
  });
  release();
  await open(page, "s");
  const frame = page.locator(".lk-html-frame");
  await page.waitForFunction(() => Number(document.querySelector(".lk-html-frame")?.height) === 780);
  const fit = await frame.evaluate((el) => ({
    visible: el.clientHeight,
    content: el.contentDocument.body.scrollHeight,
  }));
  assert.ok(fit.visible >= fit.content, `iframe clips ${fit.content - fit.visible}px of authored content`);
  await page.locator('[data-lk-block="next"]').scrollIntoViewIfNeeded();
  const milestone = await page.frameLocator(".lk-html-frame").getByText("Final milestone").boundingBox();
  const scroller = await page.locator(".lk-scroll").boundingBox();
  assert.ok(milestone.y >= scroller.y && milestone.y + milestone.height <= scroller.y + scroller.height);
  assert.deepEqual(errors, []);
});

browserTest("a folded HTML block sizes after opening and keeps a paper background in dark mode", async (t) => {
  const { page, errors, release } = await setup(t, {
    docResult: {
      ...DOC,
      content: '<ul><li folded="true">Show chart<html5-block data-ref="chart"></html5-block></li></ul>',
      html_blocks: {
        chart: '<svg style="display:block" width="240" height="180"><text x="10" y="30">Chart</text></svg>' +
          '<map name="map"><area href="https://example.com/" shape="rect" coords="0,0,10,10"></map>',
      },
    },
  });
  release();
  await page.evaluate(() => { document.documentElement.dataset.theme = "dark"; });
  await open(page, "s");
  await page.waitForFunction(() => document.querySelector(".lk-html-frame")?.contentDocument?.URL === "about:srcdoc");
  await page.getByText("Show chart").click();
  const frame = page.locator(".lk-html-frame");
  await page.waitForFunction(() => document.querySelector(".lk-html-frame")?.clientHeight === 180);
  const paper = await frame.evaluate((el) => {
    const reference = document.createElement("span");
    reference.style.backgroundColor = "var(--lark-board)";
    el.after(reference);
    return { frame: getComputedStyle(el).backgroundColor, token: getComputedStyle(reference).backgroundColor };
  });
  assert.equal(paper.frame, paper.token);
  assert.equal(await page.frameLocator(".lk-html-frame").locator("area[href]").count(), 0);
  assert.deepEqual(errors, []);
});


browserTest("an exceptionally tall HTML block keeps its own bounded scroller", async (t) => {
  const { page, errors, release } = await setup(t, {
    docResult: {
      ...DOC,
      content: '<html5-block data-ref="oversize"></html5-block>',
      html_blocks: { oversize: '<div style="height:5000px">Tall block</div>' },
    },
  });
  release();
  await open(page, "s");
  await page.waitForSelector(".lk-html-overflow");
  const heights = await page.locator(".lk-html-frame").evaluate((frame) => ({
    frame: frame.clientHeight, content: frame.contentDocument.documentElement.scrollHeight,
  }));
  assert.deepEqual(heights, { frame: 4000, content: 5000 });
  assert.deepEqual(errors, []);
});

browserTest("embedded and expanded sheets preserve alignment, mentions and links beyond row 200", async (t) => {
  const totalRows = 1200;
  const csvLines = [];
  const rowIndices = [];
  for (let r = 1; r <= totalRows; r++) {
    csvLines.push(`[row=${r}] @Member${r},Max,handle${r},site${r}.example.com`);
    rowIndices.push(r);
  }
  const ranges = [];
  for (let start = 1; start <= totalRows; start += 200) {
    const end = Math.min(totalRows, start + 199);
    const rIdx = [];
    const cells = [];
    for (let r = start; r <= end; r++) {
      rIdx.push(r);
      cells.push([
        { ha: "center", va: "middle", rt: [["mention", `@Member${r}`, null]] },
        { ha: "center", va: "middle" },
        { ha: "center", va: "middle" },
        { ha: "center", va: "middle", rt: [["link", `site${r}.example.com`, `https://site${r}.example.com`]] },
      ]);
    }
    ranges.push({ actual_range: `A${start}:D${end}`, row_indices: rIdx, col_indices: ["A", "B", "C", "D"], cells });
  }
  const child = {
    ...SHEET,
    title: "Registry",
    content: csvLines.join("\n"),
    row_indices: rowIndices,
    col_indices: ["A", "B", "C", "D"],
    location: { sheet_id: "t", sheet_title: "Sheet1", actual_range: `A1:D${totalRows}`, block_id: "tall-sheet" },
    parent: { artifact: DOC.artifact, share: DOC.share, block_id: "tall-sheet", url: DOC.url },
    sheet_style: {
      layout: { frozen_rows: 1, column_widths: [{ cols: "A:D", width: 160 }] },
      cells: { has_more: false, ranges },
    },
  };
  const { page, errors, release } = await setup(t, {
    width: 1024, height: 900,
    docResult: {
      ...DOC,
      content: '<title id="D1">Tall registry</title><sheet id="tall-sheet" sheet-id="t" token="S1"></sheet>',
      embedded_sheets: [child],
    },
  });
  release();
  await open(page, "s");
  await page.waitForSelector(".lk-embed .lk-grid");

  const inspectBoundary = (scopeSel) => page.evaluate((sel) => {
    const scope = document.querySelector(sel);
    const sample = (key) => {
      const cell = scope.querySelector(`[data-lk-cell="${key}"]`);
      const td = cell.closest("td");
      const at = cell.querySelector(".lk-at");
      const link = cell.querySelector("a[href]");
      return {
        align: getComputedStyle(td).textAlign,
        atText: at?.textContent || "",
        atColor: at ? getComputedStyle(at).color : "",
        href: link?.getAttribute("href") || "",
        linkColor: link ? getComputedStyle(link).color : "",
      };
    };
    const r201 = scope.querySelector('[data-lk-cell="A201"]');
    r201.scrollIntoView({ block: "center" });
    return {
      a200: sample("A200"),
      a201: sample("A201"),
      b201: sample("B201"),
      d201: sample("D201"),
      a1200: sample("A1200"),
      d1200: sample("D1200"),
    };
  }, scopeSel);

  const embedded = await inspectBoundary(".lk-embed");
  assert.equal(embedded.a200.align, "center");
  assert.equal(embedded.a201.align, "center");
  assert.equal(embedded.b201.align, "center");
  assert.equal(embedded.a201.atText, "@Member201");
  assert.equal(embedded.a201.atColor, embedded.a200.atColor);
  assert.equal(embedded.d201.href, "https://site201.example.com/");
  assert.equal(embedded.a1200.align, "center");
  assert.equal(embedded.a1200.atText, "@Member1200");
  assert.equal(embedded.d1200.href, "https://site1200.example.com/");

  // Expanding into its own sheet tab keeps identical formatting beyond row 200.
  await page.locator('[data-lk-embed-open="tall-sheet"]').click();
  await page.waitForSelector(".lk-inner > .lk-sheet .lk-grid");
  const expanded = await inspectBoundary(".lk-inner > .lk-sheet");
  assert.equal(expanded.a201.align, "center");
  assert.equal(expanded.a201.atText, "@Member201");
  assert.equal(expanded.a201.atColor, expanded.a200.atColor);
  assert.equal(expanded.d201.href, "https://site201.example.com/");
  assert.equal(expanded.a1200.align, "center");
  assert.equal(expanded.a1200.atText, "@Member1200");
  assert.deepEqual(errors, []);
});

browserTest("doc title, preview-only lightbox boundary, captioned images, retry, lazy load and concurrency work cleanly", async (t) => {
  const { chromium } = createRequire(import.meta.url)(pwPath);
  const portrait = png(234, 506, [51, 112, 255]);
  const wide = png(360, 200, [46, 161, 33]);
  const xml =
    '<title id="D2">虚构功能设计文档</title>' +
    '<callout id="co" background-color="rgb(245,246,247)" border-color="rgb(239,240,241)" emoji="📋">' +
      '<h5 id="ch"><span text-color="rgb(143,149,158)">完整参考文档</span></h5>' +
      '<ol>' +
        '<li id="li1" seq="1" seq-marker="1. "><span text-color="rgb(143,149,158)">一期说明 </span><cite doc-id="REF1" file-type="wiki" title="关联文档" type="doc"></cite></li>' +
        '<li id="li2" seq-marker="2. "><span text-color="rgb(143,149,158)">二期补充</span></li>' +
      '</ol>' +
    '</callout>' +
    '<grid id="g1">' +
      '<column id="col1" width-ratio="0.333"><img id="im1" src="PV1" width="1170" height="2532"/></column>' +
      '<column id="col2" width-ratio="0.333"><img id="im2" src="PV2" width="1170" height="2532" caption="独立页截图&#xA;"/></column>' +
      '<column id="col3" width-ratio="0.334"><img id="im3" src="NORM3" width="1170" height="2532" caption="字幕展开"/></column>' +
    '</grid>' +
    '<callout id="co2" background-color="rgb(240,244,255)" border-color="rgb(186,206,253)" emoji="💡">' +
      '<p id="cp">块内附图</p>' +
      '<img id="im4" src="PV4" width="720" height="400" caption="高亮块附图"/>' +
    '</callout>' +
    '<img id="im5" src="DENIED" width="800" height="600" caption="无权限示意图"/>' +
    '<img id="im6" src="FLAKY" width="720" height="400" caption="重试恢复图"/>';

  let flakyFails = true;
  const EXTRA_SCRIPTS = ["image-zoom.js", "app-image-lightbox.js"];
  const lightboxHTML = `
    <dialog class="lightbox" id="lightbox" closedby="any">
      <div class="lb-bar">
        <span class="lb-name" id="lb-name"></span>
        <span class="lb-count" id="lb-count" hidden></span>
        <span class="lb-meta" id="lb-meta"></span>
        <button type="button" class="lb-btn" id="lb-edit" hidden disabled></button>
        <button type="button" class="lb-btn" id="lb-zoom" disabled><span id="lb-zoom-pct">100%</span></button>
        <a class="lb-btn" id="lb-open" href="#" target="_blank" rel="noopener" aria-disabled="true">Open</a>
        <a class="lb-btn" id="lb-dl" href="#" download aria-disabled="true">Download</a>
        <button type="button" class="lb-btn" id="lb-close">Close</button>
      </div>
      <div class="lb-stage" id="lb-stage">
        <button type="button" id="lb-prev" hidden></button>
        <img id="lb-img" alt="" hidden>
        <div class="lb-status" id="lb-status" hidden></div>
        <button type="button" id="lb-next" hidden></button>
      </div>
    </dialog>`;
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const send = (code, type, body, extra = {}) => { res.writeHead(code, { "Content-Type": type, ...extra }); res.end(body); };
    if (url.pathname === "/") {
      return send(200, "text/html; charset=utf-8",
        `<!doctype html><html lang="zh-CN" data-theme="light"><head><meta name="viewport" content="width=device-width">` +
        `<style>* { overflow-anchor: none; } #lark-artifact-reader { position: fixed; inset: 0; }</style>` +
        `${STYLES.map((s) => `<link rel="stylesheet" href="/${s}">`).join("")}</head><body>${lightboxHTML}` +
        `<script>
          globalThis.DuomuI18n={getLang:()=>"zh",t:(k,v,zh)=>zh||k};
          window.__rendered=[];
          window.duomuApp={_fns:[],register(fn){this._fns.push(fn);}};
        </script>` +
        `${[...SCRIPTS, ...EXTRA_SCRIPTS].map((s) => `<script src="/${s}"></script>`).join("")}` +
        `<script>
          const shared={
            $: (s) => document.querySelector(s),
            state: { machines: [] },
            thumbs: new Map(),
            thumbMeta: new Map(),
            narrow: () => window.innerWidth < 760,
            view: "super",
            viewScroller: () => document.querySelector("[data-lk-scroll]"),
            trackOverlay(){}, untrackOverlay(){}, markProgrammaticScroll(){},
            fmtSize: (n) => String(n), machineName: () => "",
          };
          for (const fn of window.duomuApp._fns) {
            const g = fn(shared);
            const first = g.next();
            if (first.value) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(first.value));
            g.next();
          }
          duomuLarkReader.configure({
            onRender:(x)=>window.__rendered.push(x.title),
            onMediaOpen:(items,index)=>shared.openLightbox(items,index),
          });
        </script>` +
        `</body></html>`);
    }
    if (url.pathname === "/api/super/lark-artifact/read") {
      return send(200, "application/json", JSON.stringify({
        artifact: "a", share: "s", kind: "docx", format: "xml",
        url: "https://team.feishu.cn/wiki/W1", browser_url: "https://team.feishu.cn/wiki/W1",
        document_id: "D2", content: xml, // intentionally omit title to verify XML title fallback
      }));
    }
    if (url.pathname === "/api/super/lark-artifact/lookup") return send(200, "application/json", JSON.stringify({ users: {}, chats: {} }));
    if (url.pathname === "/api/super/lark-artifact/media") {
      const tok = url.searchParams.get("token");
      if (tok === "DENIED") {
        return send(403, "application/json", JSON.stringify({ error: "当前飞书用户无权查看此图片" }));
      }
      if (tok === "FLAKY" && flakyFails) {
        return send(503, "application/json", JSON.stringify({ error: "飞书读取请求较多，请稍后重试" }));
      }
      const isPreviewOnly = tok.startsWith("PV");
      const extra = isPreviewOnly ? { "X-Duomu-Lark-Preview-Only": "1", "Cache-Control": "private, no-store" } : {};
      return send(200, "image/png", tok === "PV4" || tok === "FLAKY" ? wide : portrait, extra);
    }
    const name = url.pathname.slice(1);
    if ([...SCRIPTS, ...EXTRA_SCRIPTS, ...STYLES].includes(name)) {
      return send(200, name.endsWith(".css") ? "text/css" : "text/javascript", web(name));
    }
    send(404, "text/plain", "");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  t.after(async () => {
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
  for (const width of [390, 673, 1440]) {
    flakyFails = true;
    const page = await browser.newPage({ viewport: { width, height: 844 } });
    const errors = [];
    page.on("pageerror", (e) => errors.push(String(e)));
    await page.goto(`http://127.0.0.1:${server.address().port}/`);
    await page.evaluate(async () => {
      await globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/wiki/W1" });
    });
    // Scroll progressively through the doc so each viewport's lazy images load cleanly.
    await page.evaluate(async () => {
      const sc = document.querySelector("[data-lk-scroll]");
      for (let y = 0; y <= sc.scrollHeight; y += 500) {
        sc.scrollTop = y;
        await new Promise((r) => setTimeout(r, 120));
      }
      sc.scrollTop = sc.scrollHeight;
    });
    await page.waitForFunction(() =>
      document.querySelectorAll(".lk-figure img[data-lk-media]").length === 4 &&
      [...document.querySelectorAll(".lk-figure img[data-lk-media]")].every((i) => i.naturalWidth > 0) &&
      document.querySelector('[data-lk-block="im5"] [data-lk-ph-reason]')?.textContent?.includes("无权查看") &&
      document.querySelector('[data-lk-block="im6"] [data-lk-ph-reason]')?.textContent?.includes("请求较多")
    );
    const info = await page.evaluate(() => {
      const im2 = document.querySelector('[data-lk-block="im2"] img');
      const cap2 = document.querySelector('[data-lk-block="im2"] figcaption');
      const scroller = document.querySelector(".lk-scroll");
      const im2R = im2.getBoundingClientRect();
      const cap2R = cap2.getBoundingClientRect();
      return {
        renderedTitle: window.__rendered.at(-1),
        tabTitle: document.querySelector(".lk-tab-label")?.textContent,
        overflow: scroller.scrollWidth - scroller.clientWidth,
        im2Ratio: im2R.width / im2R.height,
        im2Within: im2R.right <= scroller.getBoundingClientRect().right + 1,
        capBelow: cap2R.top >= im2R.bottom,
        capText: cap2.textContent,
        im2PreviewOnly: im2.dataset.lkPreviewOnly,
        im3PreviewOnly: document.querySelector('[data-lk-block="im3"] img')?.dataset.lkPreviewOnly,
        reason: document.querySelector('[data-lk-block="im5"] [data-lk-ph-reason]')?.textContent,
      };
    });
    assert.equal(info.renderedTitle, "虚构功能设计文档", `width=${width}`);
    assert.equal(info.tabTitle, "虚构功能设计文档", `width=${width}`);
    assert.equal(info.overflow, 0, `width=${width} horizontal overflow ${info.overflow}`);
    assert.ok(Math.abs(info.im2Ratio - 1170 / 2532) < 0.03, `width=${width} ratio=${info.im2Ratio}`);
    assert.ok(info.im2Within, `width=${width} image clipped`);
    assert.ok(info.capBelow && info.capText === "独立页截图", `width=${width} caption=${info.capText}`);
    assert.equal(info.im2PreviewOnly, "1");
    assert.equal(info.im3PreviewOnly, undefined);
    assert.match(info.reason, /无权查看/);

    // Preview-only image opens in lightbox with NO download/open-in-new-tab controls.
    await page.locator('[data-lk-block="im2"] img[data-lk-media]').click();
    await page.waitForFunction(() => document.querySelector("#lightbox")?.open && document.querySelector("#lb-img")?.naturalWidth > 0);
    const pvLb = await page.evaluate(() => ({
      dlHidden: document.querySelector("#lb-dl").hidden,
      dlHref: document.querySelector("#lb-dl").getAttribute("href"),
      dlAttr: document.querySelector("#lb-dl").hasAttribute("download"),
      openHidden: document.querySelector("#lb-open").hidden,
      openHref: document.querySelector("#lb-open").getAttribute("href"),
      draggable: document.querySelector("#lb-img").draggable,
      previewOnly: document.querySelector("#lb-img").dataset.lkPreviewOnly,
    }));
    assert.equal(pvLb.dlHidden, true, `width=${width} preview-only must hide download`);
    assert.equal(pvLb.dlHref, "#");
    assert.equal(pvLb.dlAttr, false);
    assert.equal(pvLb.openHidden, true, `width=${width} preview-only must hide open-in-new-tab`);
    assert.equal(pvLb.openHref, "#");
    assert.equal(pvLb.draggable, false);
    assert.equal(pvLb.previewOnly, "1");

    // Moving to normal downloadable image (im3) restores lightbox download/open controls.
    await page.locator("#lb-next").click();
    await page.waitForFunction(() => document.querySelector("#lb-dl").hidden === false && document.querySelector("#lb-dl").getAttribute("aria-disabled") === null);
    const normLb = await page.evaluate(() => ({
      dlHidden: document.querySelector("#lb-dl").hidden,
      openHidden: document.querySelector("#lb-open").hidden,
      dlAttr: document.querySelector("#lb-dl").hasAttribute("download"),
    }));
    assert.equal(normLb.dlHidden, false);
    assert.equal(normLb.openHidden, false);
    assert.equal(normLb.dlAttr, true);
    await page.locator("#lb-close").click();

    // Retry button on failed image recovers once server returns 200.
    flakyFails = false;
    await page.locator('[data-lk-block="im6"] [data-lk-media-retry]').click();
    await page.waitForFunction(() => document.querySelector('[data-lk-block="im6"] img[data-lk-media]')?.naturalWidth > 0);
    assert.deepEqual(errors, []);
    await page.close();
  }
});

browserTest("many images lazy-load on scroll and cap concurrent fetches at 4", async (t) => {
  const { chromium } = createRequire(import.meta.url)(pwPath);
  const imgBytes = png(240, 180, [51, 112, 255]);
  const xml = '<title id="D3">长图集文档</title>' +
    Array.from({ length: 10 }, (_, i) => `<img id="top${i}" src="TOP${i}" width="240" height="180"/>`).join("") +
    Array.from({ length: 50 }, (_, i) => `<p id="pad${i}">Spacer paragraph ${i} pushing tail image well below the fold.</p>`).join("") +
    '<img id="tail" src="TAIL" width="240" height="180" caption="底部懒加载图"/>';

  let inFlight = 0, maxInFlight = 0, tailRequested = false;
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const send = (code, type, body) => { res.writeHead(code, { "Content-Type": type }); res.end(body); };
    if (url.pathname === "/") {
      return send(200, "text/html; charset=utf-8",
        `<!doctype html><html lang="zh-CN" data-theme="light"><head><meta name="viewport" content="width=device-width">` +
        `<style>* { overflow-anchor: none; } #lark-artifact-reader { position: fixed; inset: 0; }</style>` +
        `${STYLES.map((s) => `<link rel="stylesheet" href="/${s}">`).join("")}</head><body>` +
        `<script>globalThis.DuomuI18n={getLang:()=>"zh",t:(k,v,zh)=>zh||k};</script>` +
        `${SCRIPTS.map((s) => `<script src="/${s}"></script>`).join("")}</body></html>`);
    }
    if (url.pathname === "/api/super/lark-artifact/read") {
      return send(200, "application/json", JSON.stringify({
        artifact: "a", share: "s", kind: "docx", format: "xml",
        url: "https://team.feishu.cn/docx/D3", browser_url: "https://team.feishu.cn/docx/D3",
        document_id: "D3", title: "长图集文档", content: xml,
      }));
    }
    if (url.pathname === "/api/super/lark-artifact/lookup") return send(200, "application/json", JSON.stringify({ users: {}, chats: {} }));
    if (url.pathname === "/api/super/lark-artifact/media") {
      const tok = url.searchParams.get("token");
      if (tok === "TAIL") tailRequested = true;
      inFlight++;
      if (inFlight > maxInFlight) maxInFlight = inFlight;
      setTimeout(() => {
        inFlight--;
        res.writeHead(200, { "Content-Type": "image/png", "X-Duomu-Lark-Preview-Only": "1", "Cache-Control": "private, no-store" });
        res.end(imgBytes);
      }, 40);
      return;
    }
    const name = url.pathname.slice(1);
    if ([...SCRIPTS, ...STYLES].includes(name)) return send(200, name.endsWith(".css") ? "text/css" : "text/javascript", web(name));
    send(404, "text/plain", "");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  t.after(async () => {
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
  const page = await browser.newPage({ viewport: { width: 390, height: 700 } });
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  await page.goto(`http://127.0.0.1:${server.address().port}/`);
  await page.evaluate(async () => {
    await globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/D3" });
  });
  await page.waitForFunction(() => document.querySelector('[data-lk-block="top0"] img')?.naturalWidth > 0);
  await new Promise((r) => setTimeout(r, 150));
  assert.equal(tailRequested, false, "below-the-fold image must not load before scrolling");
  assert.ok(maxInFlight >= 1 && maxInFlight <= 4, `maxInFlight=${maxInFlight} should be within 1..4`);

  // Scroll to bottom: tail image now loads lazily.
  await page.evaluate(() => {
    const sc = document.querySelector("[data-lk-scroll]");
    sc.scrollTop = sc.scrollHeight;
  });
  await page.waitForFunction(() => document.querySelector('[data-lk-block="tail"] img')?.naturalWidth > 0);
  assert.equal(tailRequested, true);
  assert.ok(maxInFlight <= 4, `maxInFlight=${maxInFlight} exceeded cap 4`);
  assert.deepEqual(errors, []);
});

browserTest("downloadable docs reuse browser cache across tab switch/reopen (3/3/3) and preview-only blobs reuse in memory until reader closes", async (t) => {
  const { chromium } = createRequire(import.meta.url)(pwPath);
  const imgBytes = png(200, 140, [46, 108, 246]);
  const dlDoc = '<title id="DL">可下载文档</title>' +
    '<img id="d1" name="diagram-one.png" src="DL1" width="200" height="140"/>' +
    '<img id="d2" name="diagram-two.png" src="DL2" width="200" height="140"/>' +
    '<img id="d3" name="diagram-three.png" src="DL3" width="200" height="140"/>';
  const otherDoc = '<title id="OT">对照文档</title><p id="p1">纯文本标签页</p>';
  const pvDoc = '<title id="PV">仅预览文档</title>' +
    '<img id="v1" name="screen-one.png" src="PV1" width="200" height="140"/>' +
    '<img id="v2" name="screen-two.png" src="PV2" width="200" height="140"/>' +
    '<img id="v3" name="screen-three.png" src="PV3" width="200" height="140"/>';

  const counts = { dl: 0, pv: 0 };
  const EXTRA_SCRIPTS = ["image-zoom.js", "app-image-lightbox.js"];
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const send = (code, type, body, extra = {}) => { res.writeHead(code, { "Content-Type": type, ...extra }); res.end(body); };
    if (url.pathname === "/") {
      return send(200, "text/html; charset=utf-8",
        `<!doctype html><html lang="zh-CN" data-theme="light"><head><meta name="viewport" content="width=device-width">` +
        `<style>* { overflow-anchor: none; } #lark-artifact-reader { position: fixed; inset: 0; }</style>` +
        `${STYLES.map((s) => `<link rel="stylesheet" href="/${s}">`).join("")}</head><body>` +
        `<dialog id="lightbox"><div id="lb-stage"><img id="lb-img" alt=""></div><div id="lb-status"></div>` +
        `<span id="lb-name"></span><span id="lb-meta"></span><span id="lb-count"></span>` +
        `<button id="lb-prev" type="button"></button><button id="lb-next" type="button"></button>` +
        `<button id="lb-zoom" type="button"><span id="lb-zoom-pct">100%</span></button>` +
        `<button id="lb-edit" type="button"></button><a id="lb-open" href="#"></a><a id="lb-dl" href="#"></a>` +
        `<button id="lb-close" type="button"></button></dialog>` +
        `<script>
          globalThis.DuomuI18n={getLang:()=>"zh",t:(k,v,zh)=>zh||k};
          window.duomuApp={_fns:[],register(fn){this._fns.push(fn);}};
        </script>` +
        `${[...SCRIPTS, ...EXTRA_SCRIPTS].map((s) => `<script src="/${s}"></script>`).join("")}` +
        `<script>
          const shared={
            $: (s) => document.querySelector(s),
            state: { machines: [] },
            thumbs: new Map(), thumbMeta: new Map(),
            narrow: () => false, view: "super",
            viewScroller: () => document.querySelector("[data-lk-scroll]"),
            trackOverlay(){}, untrackOverlay(){}, markProgrammaticScroll(){},
            fmtSize: (n) => String(n), machineName: () => "",
          };
          for (const fn of window.duomuApp._fns) {
            const g = fn(shared);
            const first = g.next();
            if (first.value) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(first.value));
            g.next();
          }
          globalThis.duomuLarkReader.configure({onMediaOpen:(items,i)=>shared.openLightbox(items,i)});
        </script></body></html>`);
    }
    if (url.pathname === "/api/super/lark-artifact/read") {
      let raw = "";
      req.on("data", (c) => (raw += c));
      req.on("end", () => {
        const body = JSON.parse(raw || "{}");
        const pick = body.url.endsWith("/DL") ? ["DL", dlDoc] : body.url.endsWith("/PV") ? ["PV", pvDoc] : ["OT", otherDoc];
        send(200, "application/json", JSON.stringify({
          artifact: "a", share: "s", kind: "docx", format: "xml",
          url: body.url, browser_url: body.url, document_id: pick[0], content: pick[1],
        }));
      });
      return;
    }
    if (url.pathname === "/api/super/lark-artifact/lookup") return send(200, "application/json", JSON.stringify({ users: {}, chats: {} }));
    if (url.pathname === "/api/super/lark-artifact/media") {
      const tok = url.searchParams.get("token") || "";
      const baseHeaders = {
        "Content-Disposition": "inline",
        "X-Content-Type-Options": "nosniff",
        "Content-Security-Policy": "default-src 'none'; sandbox",
      };
      if (tok.startsWith("DL")) {
        counts.dl++;
        return send(200, "image/png", imgBytes, { ...baseHeaders, "Cache-Control": "private, max-age=3600" });
      }
      const mode = String(req.headers["sec-fetch-mode"] || "").toLowerCase();
      const dest = String(req.headers["sec-fetch-dest"] || "").toLowerCase();
      if (mode === "navigate" || (dest && dest !== "empty" && dest !== "image")) {
        return send(403, "application/json", JSON.stringify({ error: "此图片仅支持在阅读器中预览，不支持直接打开" }));
      }
      counts.pv++;
      return send(200, "image/png", imgBytes, {
        ...baseHeaders,
        "X-Duomu-Lark-Preview-Only": "1",
        "Cache-Control": "private, no-store",
        "Pragma": "no-cache",
      });
    }
    const name = url.pathname.slice(1);
    if ([...SCRIPTS, ...EXTRA_SCRIPTS, ...STYLES].includes(name)) {
      return send(200, name.endsWith(".css") ? "text/css" : "text/javascript", web(name));
    }
    send(404, "text/plain", "");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  t.after(async () => {
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
  const page = await browser.newPage({ viewport: { width: 1000, height: 844 } });
  await page.goto(`http://127.0.0.1:${server.address().port}/`);

  // 1. Downloadable doc: open -> 3, lightbox -> 3, switch tab & back -> 3, close & reopen -> 3.
  await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/DL" }));
  await page.waitForFunction(() => [...document.querySelectorAll(".lk-figure img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length === 3);
  const dlOpen = counts.dl;
  // Verify lightbox loads from browser HTTP cache (no 4th fetch) and carries real file name.
  await page.locator('[data-lk-block="d1"] img[data-lk-media]').click();
  await page.waitForFunction(() => document.querySelector("#lightbox")?.open && document.querySelector("#lb-img")?.naturalWidth > 0 && document.querySelector("#lb-dl").getAttribute("download"));
  const dlLightbox = counts.dl;
  const lbFile = await page.evaluate(() => ({
    dl: document.querySelector("#lb-dl").getAttribute("download"),
    name: document.querySelector("#lb-name").textContent,
    openHref: document.querySelector("#lb-open").getAttribute("href"),
  }));
  assert.equal(lbFile.dl, "diagram-one.png");
  assert.equal(lbFile.name, "diagram-one.png");
  assert.match(lbFile.openHref, /\/api\/super\/lark-artifact\/media\?type=image&token=DL1/);
  await page.locator("#lb-close").click();

  await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m2", url: "https://team.feishu.cn/docx/OT" }));
  await page.waitForFunction(() => document.querySelector('[data-lk-block="p1"]'));
  await page.locator('.lk-tab-name', { hasText: "可下载文档" }).click();
  await page.waitForFunction(() => [...document.querySelectorAll(".lk-figure img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length === 3);
  const dlTabBack = counts.dl;

  await page.evaluate(() => globalThis.duomuLarkReader.close());
  await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/DL" }));
  await page.waitForFunction(() => [...document.querySelectorAll(".lk-figure img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length === 3);
  const dlReopen = counts.dl;
  assert.deepEqual([dlOpen, dlLightbox, dlTabBack, dlReopen], [3, 3, 3, 3], `downloadable counts=${[dlOpen, dlLightbox, dlTabBack, dlReopen]}`);

  // 2. Preview-only doc: open -> 3, switch tab & back while reader stays open -> 3 (in-memory), close & reopen -> 6 (cleared on close, never cached on disk).
  await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m3", url: "https://team.feishu.cn/docx/PV" }));
  await page.waitForFunction(() => [...document.querySelectorAll(".lk-figure img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length === 3);
  const pvOpen = counts.pv;

  // Direct address-bar navigation to preview-only media URL must still be rejected (403).
  const navPage = await browser.newPage();
  const navRes = await navPage.goto(`http://127.0.0.1:${server.address().port}/api/super/lark-artifact/media?type=image&token=PV1`);
  assert.equal(navRes.status(), 403, "direct navigation to preview-only media must return 403");
  await navPage.close();

  await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m2", url: "https://team.feishu.cn/docx/OT" }));
  await page.waitForFunction(() => document.querySelector('[data-lk-block="p1"]'));
  await page.locator('.lk-tab-name', { hasText: "仅预览文档" }).click();
  await page.waitForFunction(() => [...document.querySelectorAll(".lk-figure img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length === 3);
  const pvTabBack = counts.pv;

  await page.evaluate(() => globalThis.duomuLarkReader.close());
  await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m3", url: "https://team.feishu.cn/docx/PV" }));
  await page.waitForFunction(() => [...document.querySelectorAll(".lk-figure img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length === 3);
  const pvReopen = counts.pv;
  assert.deepEqual([pvOpen, pvTabBack, pvReopen], [3, 3, 6], `preview counts=${[pvOpen, pvTabBack, pvReopen]}`);
});

browserTest("step wheel, slow continuous scroll, and fast fling across 116 images behave properly", async (t) => {
  const { chromium } = createRequire(import.meta.url)(pwPath);
  const imgBytes = png(300, 400, [51, 112, 255]);
  const xml = '<title id="LONG116">长图滑动文档</title>' +
    Array.from({ length: 116 }, (_, i) => `<img id="im${i}" src="L${i}" width="600" height="320"/>`).join("");

  let started = 0, aborted = 0, completed = 0;
  let latencyMs = 80;
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const send = (code, type, body) => { res.writeHead(code, { "Content-Type": type }); res.end(body); };
    if (url.pathname === "/") {
      return send(200, "text/html; charset=utf-8",
        `<!doctype html><html lang="zh-CN" data-theme="light"><head><meta name="viewport" content="width=device-width">` +
        `<style>* { overflow-anchor: none; } #lark-artifact-reader { position: fixed; inset: 0; }</style>` +
        `${STYLES.map((s) => `<link rel="stylesheet" href="/${s}">`).join("")}</head><body>` +
        `<script>globalThis.DuomuI18n={getLang:()=>"zh",t:(k,v,zh)=>zh||k};</script>` +
        `${SCRIPTS.map((s) => `<script src="/${s}"></script>`).join("")}</body></html>`);
    }
    if (url.pathname === "/api/super/lark-artifact/read") {
      return send(200, "application/json", JSON.stringify({
        artifact: "a", share: "s", kind: "docx", format: "xml",
        url: "https://team.feishu.cn/docx/LONG116", browser_url: "https://team.feishu.cn/docx/LONG116",
        document_id: "LONG116", title: "长图滑动文档", content: xml,
      }));
    }
    if (url.pathname === "/api/super/lark-artifact/lookup") return send(200, "application/json", JSON.stringify({ users: {}, chats: {} }));
    if (url.pathname === "/api/super/lark-artifact/media") {
      started++;
      let done = false;
      const timer = setTimeout(() => {
        done = true;
        completed++;
        res.writeHead(200, { "Content-Type": "image/png", "X-Duomu-Lark-Preview-Only": "1", "Cache-Control": "private, no-store" });
        res.end(imgBytes);
      }, latencyMs);
      req.on("close", () => {
        if (!done) {
          clearTimeout(timer);
          aborted++;
        }
      });
      return;
    }
    const name = url.pathname.slice(1);
    if ([...SCRIPTS, ...STYLES].includes(name)) return send(200, name.endsWith(".css") ? "text/css" : "text/javascript", web(name));
    send(404, "text/plain", "");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  t.after(async () => {
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });

  // Mode 1: Step-by-step wheel loads visible images as user scrolls notch by notch.
  {
    started = aborted = completed = 0;
    latencyMs = 40;
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    await page.goto(`http://127.0.0.1:${server.address().port}/`);
    await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/LONG116" }));
    await page.waitForFunction(() => document.querySelector('[data-lk-block="im0"] img')?.naturalWidth > 0, { timeout: 3000 });
    await page.mouse.move(195, 420);
    for (let i = 0; i < 8; i++) {
      await page.mouse.wheel(0, 180);
      await new Promise((r) => setTimeout(r, 120));
    }
    const wheelRes = await page.evaluate(() => {
      const sc = document.querySelector("[data-lk-scroll]");
      const vp = sc.getBoundingClientRect();
      const imgs = [...document.querySelectorAll("img[data-lk-media]")];
      const loadedTotal = imgs.filter((i) => i.naturalWidth > 0).length;
      const visibleLoaded = imgs.filter((i) => {
        const r = i.getBoundingClientRect();
        return r.bottom > vp.top && r.top < vp.bottom && i.naturalWidth > 0;
      }).length;
      return { scrollTop: sc.scrollTop, loadedTotal, visibleLoaded };
    });
    assert.ok(wheelRes.scrollTop > 800, `wheel should scroll: ${JSON.stringify(wheelRes)}`);
    assert.ok(wheelRes.visibleLoaded >= 1 && wheelRes.loadedTotal >= 4, `step wheel should load visible images: ${JSON.stringify(wheelRes)}`);
    await page.close();
  }

  // Mode 2: Slow continuous scroll (~150px/s, scroll events every 33ms) MUST keep loading visible images during scroll.
  {
    started = aborted = completed = 0;
    latencyMs = 60;
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    await page.goto(`http://127.0.0.1:${server.address().port}/`);
    await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/LONG116" }));
    await page.waitForFunction(() => [...document.querySelectorAll("img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length >= 5, { timeout: 3000 });
    const slowRes = await page.evaluate(async () => {
      const sc = document.querySelector("[data-lk-scroll]");
      const countLoaded = () => [...document.querySelectorAll("img[data-lk-media]")].filter((i) => i.naturalWidth > 0).length;
      const beforeLoaded = countLoaded();
      let y = 0;
      const samples = [];
      for (let tick = 1; tick <= 120; tick++) { // ~4s at ~150px/s (5px / 33ms -> 600px)
        y += 5;
        sc.scrollTop = y;
        await new Promise((r) => setTimeout(r, 33));
        if (tick % 30 === 0) {
          const vp = sc.getBoundingClientRect();
          const imgs = [...document.querySelectorAll("img[data-lk-media]")];
          samples.push({
            tick,
            loadedTotal: countLoaded(),
            visibleLoaded: imgs.filter((i) => {
              const r = i.getBoundingClientRect();
              return r.bottom > vp.top && r.top < vp.bottom && i.naturalWidth > 0;
            }).length,
          });
        }
      }
      return { beforeLoaded, afterLoaded: countLoaded(), endScrollTop: sc.scrollTop, samples };
    });
    const lastSample = slowRes.samples[slowRes.samples.length - 1];
    assert.ok(lastSample.visibleLoaded >= 3, `slow continuous scroll must load visible images during scroll: ${JSON.stringify(slowRes)}`);
    assert.ok(slowRes.afterLoaded - slowRes.beforeLoaded >= 2, `slow continuous scroll must load newly entering images while moving (${JSON.stringify(slowRes)}, started=${started})`);
    await page.close();
  }

  // Mode 3: Fast fling across 116 images aborts offscreen fetches and loads the bottom image promptly.
  {
    started = aborted = completed = 0;
    latencyMs = 150;
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    await page.goto(`http://127.0.0.1:${server.address().port}/`);
    await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/LONG116" }));
    await new Promise((r) => setTimeout(r, 40));

    const t0 = Date.now();
    await page.evaluate(async () => {
      const sc = document.querySelector("[data-lk-scroll]");
      const maxY = sc.scrollHeight - sc.clientHeight;
      for (let step = 1; step <= 10; step++) {
        sc.scrollTop = Math.round((maxY * step) / 10);
        await new Promise((r) => setTimeout(r, 12));
      }
    });
    await page.waitForFunction(() => document.querySelector('[data-lk-block="im115"] img')?.naturalWidth > 0, { timeout: 5000 });
    const lastImgMs = Date.now() - t0;

    assert.ok(aborted >= 1, `expected offscreen in-flight fetches to abort, got aborted=${aborted} started=${started}`);
    assert.ok(started <= 30, `fast fling should dequeue passed images, got started=${started} completed=${completed}`);
    assert.ok(lastImgMs < 1200, `bottom image should load promptly (${lastImgMs}ms, started=${started}, aborted=${aborted})`);

    // Scrolling back to top recovers previously cancelled top image cleanly.
    await page.evaluate(() => { document.querySelector("[data-lk-scroll]").scrollTop = 0; });
    await page.waitForFunction(() => document.querySelector('[data-lk-block="im0"] img')?.naturalWidth > 0, { timeout: 5000 });
    await page.close();
  }
});

browserTest("attachments, auto-numbered headings, bare prose URLs, and table header columns render cleanly across viewports and themes", async (t) => {
  const { chromium } = createRequire(import.meta.url)(pwPath);
  const xml = '<title id="D4">内容补齐验证文档</title>' +
    '<table id="tblMeta"><colgroup><col width="120"/><col width="280"/></colgroup><tbody>' +
      '<tr><td><p>文档</p></td><td><p>设计说明</p></td></tr>' +
      '<tr><td><p>更新</p></td><td><p>2026.12.30</p></td></tr>' +
    '</tbody></table>' +
    '<h1 id="sec1" seq="auto" seq-marker="1.">录像与附件</h1>' +
    '<p id="pUrl">访问https://example.com/design/abc?node=1&amp;t=2即可，见https://example.com/ell……与https://example.com/dash——完</p>' +
    '<figure id="vidBlk" view-type="Preview"><source id="vidSrc" name="demo-run.mp4" mime="video/mp4" size="46792" token="TOK_V"/></figure>' +
    '<figure id="fileBlk" view-type="Preview"><source id="fileSrc" name="actions.jsonl" mime="application/octet-stream" size="5771" token="TOK_F"/></figure>' +
    '<h1 id="sec2" seq="auto" seq-marker="2.">结构说明</h1>' +
    '<pre id="codeBlk" lang="json"><code>{"url":"https://example.com/in-code"}</code></pre>';

  let mediaHits = 0;
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const send = (code, type, body) => { res.writeHead(code, { "Content-Type": type }); res.end(body); };
    if (url.pathname === "/") {
      const theme = url.searchParams.get("theme") === "dark" ? "dark" : "light";
      return send(200, "text/html; charset=utf-8",
        `<!doctype html><html lang="zh-CN" data-theme="${theme}"><head><meta name="viewport" content="width=device-width">` +
        `<style>* { overflow-anchor: none; } #lark-artifact-reader { position: fixed; inset: 0; }</style>` +
        `${STYLES.map((s) => `<link rel="stylesheet" href="/${s}">`).join("")}</head><body>` +
        `<script>globalThis.DuomuI18n={getLang:()=>"zh",t:(k,v,zh)=>zh||k};</script>` +
        `${SCRIPTS.map((s) => `<script src="/${s}"></script>`).join("")}</body></html>`);
    }
    if (url.pathname === "/api/super/lark-artifact/read") {
      return send(200, "application/json", JSON.stringify({
        artifact: "a", share: "s", kind: "docx", format: "xml",
        url: "https://team.feishu.cn/docx/D4", browser_url: "https://team.feishu.cn/docx/D4",
        document_id: "D4", revision_id: 7, title: "内容补齐验证文档",
        content: xml,
      }));
    }
    if (url.pathname === "/api/super/lark-artifact/lookup") {
      let raw = "";
      req.on("data", (c) => (raw += c));
      req.on("end", () => {
        const b = JSON.parse(raw || "{}");
        if (b.tables_only) {
          const tables = (b.tables || []).includes("tblMeta") ? { tblMeta: { header_column: true } } : undefined;
          setTimeout(() => send(200, "application/json", JSON.stringify({ users: {}, chats: {}, tables })), 60);
          return;
        }
        assert.equal(b.tables, undefined, "initial names/owner lookup must not bundle tables");
        send(200, "application/json", JSON.stringify({
          users: { ou_owner: { name: "示例作者" } },
          chats: {},
          doc: b.doc ? { owner: "ou_owner", modifier: "ou_owner", modified_at: 1767081600 } : undefined,
        }));
      });
      return;
    }
    if (url.pathname === "/api/super/lark-artifact/media") {
      mediaHits++;
      return send(403, "application/json", JSON.stringify({ error: "unexpected" }));
    }
    const name = url.pathname.slice(1);
    if ([...SCRIPTS, ...STYLES].includes(name)) return send(200, name.endsWith(".css") ? "text/css" : "text/javascript", web(name));
    send(404, "text/plain", "");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  t.after(async () => {
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
  for (const [width, theme, expectedColBg] of [
    [390, "light", "rgb(245, 246, 247)"],
    [673, "dark", "rgb(35, 36, 39)"],
    [1440, "light", "rgb(245, 246, 247)"],
  ]) {
    const page = await browser.newPage({ viewport: { width, height: 844 } });
    const errors = [];
    page.on("pageerror", (e) => errors.push(String(e)));
    await page.goto(`http://127.0.0.1:${server.address().port}/?theme=${theme}`);
    await page.evaluate(async () => {
      await globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/D4" });
    });
    // Owner row lands before the delayed tables_only request finishes.
    await page.waitForSelector(".lk-meta-time", { timeout: 3000 });
    const scrollBeforeLookup = await page.evaluate(() => {
      const sc = document.querySelector(".lk-scroll");
      sc.scrollTop = 12;
      return sc.scrollTop;
    });
    await page.waitForSelector('[data-lk-block="tblMeta"] td.lk-th-col', { timeout: 3000 });
    const m = await page.evaluate(() => {
      const sc = document.querySelector(".lk-scroll");
      const h1 = document.querySelector('[data-lk-block="sec1"]');
      const seq = h1.querySelector(".lk-h-seq");
      const tocBtns = [...document.querySelectorAll(".lk-toc-fold button")].map((b) => b.textContent);
      const vid = document.querySelector('[data-lk-block="vidBlk"]');
      const file = document.querySelector('[data-lk-block="fileBlk"]');
      const urlLinks = [...document.querySelectorAll('[data-lk-block="pUrl"] a')].map((a) => a.getAttribute("href"));
      const urlA = document.querySelector('[data-lk-block="pUrl"] a');
      const codeLinks = document.querySelectorAll('[data-lk-block="codeBlk"] a').length;
      const thCol = document.querySelector('[data-lk-block="tblMeta"] td.lk-th-col');
      const valCell = document.querySelector('[data-lk-block="tblMeta"] td:not(.lk-th-col)');
      return {
        overflow: sc.scrollWidth - sc.clientWidth,
        scrollTop: sc.scrollTop,
        h1Text: h1.textContent,
        seqColor: getComputedStyle(seq).color,
        linkColor: getComputedStyle(urlA).color,
        tocBtns,
        vidText: vid?.textContent,
        vidHref: vid?.querySelector("a.lk-open")?.getAttribute("href"),
        fileText: file?.textContent,
        fileHref: file?.querySelector("a.lk-open")?.getAttribute("href"),
        urlLinks,
        pUrlText: document.querySelector('[data-lk-block="pUrl"]').textContent,
        codeLinks,
        thColBg: getComputedStyle(thCol).backgroundColor,
        valBg: getComputedStyle(valCell).backgroundColor,
      };
    });
    assert.equal(m.overflow, 0, `${width}/${theme} overflow=${m.overflow}`);
    assert.equal(m.scrollTop, scrollBeforeLookup, "async table header_column fill must not jump scroll position");
    assert.equal(m.h1Text, "1. 录像与附件");
    assert.equal(m.seqColor, m.linkColor, "heading marker should use Feishu blue link token");
    assert.deepEqual(m.tocBtns, ["1. 录像与附件", "2. 结构说明"]);
    assert.match(m.vidText, /demo-run\.mp4[\s\S]*视频 · MP4 · 45\.7 KB/);
    assert.equal(m.vidHref, "https://team.feishu.cn/docx/D4#vidBlk");
    assert.match(m.fileText, /actions\.jsonl[\s\S]*文件附件 · JSONL · 5\.6 KB/);
    assert.equal(m.fileHref, "https://team.feishu.cn/docx/D4#fileBlk");
    assert.deepEqual(m.urlLinks, [
      "https://example.com/design/abc?node=1&t=2",
      "https://example.com/ell",
      "https://example.com/dash",
    ]);
    assert.equal(m.pUrlText, "访问https://example.com/design/abc?node=1&t=2即可，见https://example.com/ell……与https://example.com/dash——完");
    assert.equal(m.codeLinks, 0);
    assert.equal(m.thColBg, expectedColBg);
    assert.notEqual(m.valBg, expectedColBg);
    assert.deepEqual(errors, []);
    await page.close();
  }
  assert.equal(mediaHits, 0, "attachment cards must not fetch media endpoint");
});

browserTest("callout spacing, gray contrast, H1-H9 scale, wide table edge fades, and wide layout without TOC hold across 390/673/1440 and light/dark", async (t) => {
  const { chromium } = createRequire(import.meta.url)(pwPath);
  const xml = '<title id="D5">样式对齐验证文档</title>' +
    '<callout id="co1" background-color="rgb(245,246,247)" border-color="rgb(239,240,241)" emoji="📋">' +
      '<h5 id="h5in"><span text-color="rgb(143,149,158)">参考资料</span></h5>' +
      '<ol><li id="l1"><span text-color="rgb(143,149,158)">一级</span>' +
        '<ol><li id="l2">二级<ol><li id="l3">三级末项</li></ol></li></ol>' +
      '</li></ol>' +
    '</callout>' +
    '<callout id="coTbl" background-color="rgb(240,244,255)" border-color="rgb(186,206,253)" emoji="💡">' +
      '<table id="calloutWideTbl"><colgroup><col width="300"/><col width="300"/><col width="300"/></colgroup><tbody>' +
        '<tr><td><p>框内一</p></td><td><p>框内二</p></td><td><p>框内三</p></td></tr>' +
      '</tbody></table>' +
    '</callout>' +
    '<p id="hlRow"><span id="hlBlack" text-color="rgb(31,35,41)" background-color="rgb(255,245,157)">黄底黑字高对比</span></p>' +
    '<grid id="gCols"><column id="gc1" width-ratio="0.5"><p id="col1p">第一栏内容</p></column>' +
      '<column id="gc2" width-ratio="0.5"><h2 id="col2h2">第二栏标题</h2><p>第二栏正文</p></column></grid>' +
    '<h1 id="topH1">一级标题</h1>' +
    '<h4 id="topH4">四级标题</h4><h5 id="topH5">五级标题</h5><h7 id="topH7">七级标题</h7>' +
    '<table id="wideTbl"><colgroup><col width="300"/><col width="300"/><col width="300"/></colgroup><tbody>' +
      '<tr><td><p>列一</p></td><td><p>列二</p></td><td><p>列三</p></td></tr>' +
    '</tbody></table>' +
    '<table id="narrowTbl"><colgroup><col width="100"/><col width="100"/></colgroup><tbody>' +
      '<tr><td><p>短一</p></td><td><p>短二</p></td></tr>' +
    '</tbody></table>';

  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const send = (code, type, body) => { res.writeHead(code, { "Content-Type": type }); res.end(body); };
    if (url.pathname === "/") {
      const theme = url.searchParams.get("theme") === "dark" ? "dark" : "light";
      return send(200, "text/html; charset=utf-8",
        `<!doctype html><html lang="zh-CN" data-theme="${theme}"><head><meta name="viewport" content="width=device-width">` +
        `<style>* { overflow-anchor: none; } #lark-artifact-reader { position: fixed; inset: 0; }</style>` +
        `${STYLES.map((s) => `<link rel="stylesheet" href="/${s}">`).join("")}</head><body>` +
        `<script>globalThis.DuomuI18n={getLang:()=>"zh",t:(k,v,zh)=>zh||k};</script>` +
        `${SCRIPTS.map((s) => `<script src="/${s}"></script>`).join("")}</body></html>`);
    }
    if (url.pathname === "/api/super/lark-artifact/read") {
      return send(200, "application/json", JSON.stringify({
        artifact: "a", share: "s", kind: "docx", format: "xml",
        url: "https://team.feishu.cn/docx/D5", browser_url: "https://team.feishu.cn/docx/D5",
        document_id: "D5", title: "样式对齐验证文档", content: xml,
      }));
    }
    if (url.pathname === "/api/super/lark-artifact/lookup") return send(200, "application/json", JSON.stringify({ users: {}, chats: {} }));
    const name = url.pathname.slice(1);
    if ([...SCRIPTS, ...STYLES].includes(name)) return send(200, name.endsWith(".css") ? "text/css" : "text/javascript", web(name));
    send(404, "text/plain", "");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  t.after(async () => {
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
  for (const [width, theme] of [[390, "light"], [552, "light"], [673, "dark"], [1440, "light"]]) {
    const page = await browser.newPage({ viewport: { width, height: 844 } });
    await page.goto(`http://127.0.0.1:${server.address().port}/?theme=${theme}`);
    await page.evaluate(() => globalThis.duomuLarkReader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/D5" }));
    // The edge shadows fade in once the reader has measured each table: let that
    // measurement run (it follows the next layout), then let every fade finish.
    await page.evaluate(async () => {
      const frame = () => new Promise((resolve) => requestAnimationFrame(resolve));
      await frame();
      await frame();
      await Promise.all(document.querySelector(".lk-doc").getAnimations({ subtree: true }).map((a) => a.finished));
    });
    const m = await page.evaluate(() => {
      const co = document.querySelector('[data-lk-block="co1"]');
      const em = co.querySelector(".lk-callout-emoji");
      const h5 = co.querySelector("h5");
      const lastLi = co.querySelector('[data-lk-block="l3"] > .lk-li');
      const muted = h5.querySelector(".lk-ink-muted");
      const coR = co.getBoundingClientRect(), emR = em.getBoundingClientRect(), h5R = h5.getBoundingClientRect(), liR = lastLi.getBoundingClientRect();
      const wideBox = document.querySelector('[data-lk-block="wideTbl"]');
      const wideWrap = wideBox.querySelector(".lk-table-wrap");
      const wideTblW = wideBox.querySelector("table").getBoundingClientRect().width;
      const startLeft = wideBox.classList.contains("more-left");
      const startRight = wideBox.classList.contains("more-right");
      const startMask = getComputedStyle(wideWrap).maskImage || "none";
      const startAfterBg = getComputedStyle(wideBox, "::after").backgroundImage;
      const startAfterOp = getComputedStyle(wideBox, "::after").opacity;
      const startAfterPE = getComputedStyle(wideBox, "::after").pointerEvents;
      wideWrap.scrollLeft = 200;
      wideWrap.dispatchEvent(new Event("scroll"));
      const midLeft = wideBox.classList.contains("more-left");
      const midRight = wideBox.classList.contains("more-right");
      wideWrap.scrollLeft = wideWrap.scrollWidth;
      wideWrap.dispatchEvent(new Event("scroll"));
      const endLeft = wideBox.classList.contains("more-left");
      const endRight = wideBox.classList.contains("more-right");
      const narrowBox = document.querySelector('[data-lk-block="narrowTbl"]');
      const coTblBox = document.querySelector('[data-lk-block="calloutWideTbl"]');
      const coTblWrap = coTblBox.querySelector(".lk-table-wrap");
      const coTblMask = getComputedStyle(coTblWrap).maskImage || "none";
      const coTblAfterBg = getComputedStyle(coTblBox, "::after").backgroundImage;
      const coTblAfterOp = getComputedStyle(coTblBox, "::after").opacity;
      const hlEl = document.querySelector('[data-lk-block="hlRow"] .lk-tint');
      const hlFg = getComputedStyle(hlEl).color;
      const hlBg = getComputedStyle(hlEl).backgroundColor;
      const col1P = document.querySelector('[data-lk-block="col1p"]').getBoundingClientRect();
      const col2H2 = document.querySelector('[data-lk-block="col2h2"]').getBoundingClientRect();
      const inner = document.querySelector(".lk-inner");
      const innerCS = getComputedStyle(inner);
      const innerW = Math.round(inner.clientWidth - parseFloat(innerCS.paddingLeft) - parseFloat(innerCS.paddingRight));
      return {
        innerW,
        titleFs: parseFloat(getComputedStyle(document.querySelector(".lk-doc-title")).fontSize),
        h1Fs: parseFloat(getComputedStyle(document.querySelector('[data-lk-block="topH1"]')).fontSize),
        h4Fs: parseFloat(getComputedStyle(document.querySelector('[data-lk-block="topH4"]')).fontSize),
        h5Fs: parseFloat(getComputedStyle(document.querySelector('[data-lk-block="topH5"]')).fontSize),
        h7Fs: parseFloat(getComputedStyle(document.querySelector('[data-lk-block="topH7"]')).fontSize),
        mutedColor: getComputedStyle(muted).color,
        coBg: getComputedStyle(co).backgroundColor,
        topGap: Math.round(h5R.top - coR.top),
        bottomGap: Math.round(coR.bottom - liR.bottom),
        emojiDelta: Math.round(Math.abs((emR.top + emR.bottom) / 2 - (h5R.top + h5R.bottom) / 2)),
        wideTblW: Math.round(wideTblW),
        startMask,
        startAfterBg,
        startAfterOp,
        startAfterPE,
        coTblMask,
        coTblAfterBg,
        coTblAfterOp,
        hlFg,
        hlBg,
        colGapY: Math.round(col2H2.top - col1P.bottom),
        colTopDelta: Math.round(Math.abs(col2H2.top - col1P.top)),
        fades: { startLeft, startRight, midLeft, midRight, endLeft, endRight },
        narrowFades: [narrowBox.classList.contains("more-left"), narrowBox.classList.contains("more-right")],
      };
    });
    const parseRGB = (str) => {
      const m1 = str.match(/rgb\((\d+),\s*(\d+),\s*(\d+)\)/);
      if (m1) return [+m1[1] / 255, +m1[2] / 255, +m1[3] / 255];
      const m2 = str.match(/color\(srgb\s+([\d.]+)\s+([\d.]+)\s+([\d.]+)\)/);
      if (m2) return [+m2[1], +m2[2], +m2[3]];
      throw new Error(`unparsed color: ${str}`);
    };
    const lum = ([r, g, b]) => [r, g, b].map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4))
      .reduce((acc, v, i) => acc + v * [0.2126, 0.7152, 0.0722][i], 0);
    const contrast = (c1, c2) => {
      const l1 = lum(parseRGB(c1)), l2 = lum(parseRGB(c2));
      return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    };
    assert.equal(m.titleFs, m.innerW <= 600 ? 28 : 34, `${width} (inner=${m.innerW}) titleFs=${m.titleFs}`);
    assert.ok(m.titleFs > m.h1Fs, `${width} title (${m.titleFs}) must be larger than H1 (${m.h1Fs})`);
    assert.equal(m.h4Fs, 18);
    assert.equal(m.h5Fs, 16);
    assert.equal(m.h7Fs, 16);
    assert.equal(m.mutedColor, theme === "dark" ? "rgb(180, 185, 194)" : "rgb(100, 106, 115)");
    assert.equal(m.coBg, theme === "dark" ? "rgb(35, 36, 39)" : "rgb(245, 246, 247)");
    assert.ok(Math.abs(m.topGap - m.bottomGap) <= 2, `${width} 3-level list callout topGap=${m.topGap} bottomGap=${m.bottomGap}`);
    assert.ok(m.emojiDelta <= 3, `${width} emojiDelta=${m.emojiDelta}`);
    assert.ok(m.wideTblW >= 900 && m.wideTblW <= 902, `wide table must not be scaled down (${m.wideTblW})`);
    assert.deepEqual(m.narrowFades, [false, false]);
    const hlCR = contrast(m.hlFg, m.hlBg);
    assert.ok(hlCR >= 4.5, `${width}/${theme} black-on-yellow contrast=${hlCR.toFixed(2)} fg=${m.hlFg} bg=${m.hlBg}`);
    assert.equal(m.startMask, "none", "table fade must not mask content (preserves selection & focus ring)");
    assert.equal(m.coTblMask, "none", "callout table fade must not mask content");
    assert.equal(m.startAfterPE, "none", "edge shadow must not block clicks");
    if (width < 900) {
      assert.match(m.startAfterBg, /linear-gradient\(to left, rgba\(/, `${width} wide table should use translucent shadow`);
      assert.match(m.coTblAfterBg, /linear-gradient\(to left, rgba\(/, `${width} callout wide table should use translucent shadow`);
      assert.equal(m.startAfterOp, "1");
      assert.equal(m.coTblAfterOp, "1");
      assert.equal(m.fades.startLeft, false);
      assert.equal(m.fades.startRight, true, `${width} wide table should show right edge fade`);
      assert.equal(m.fades.midLeft, true);
      assert.equal(m.fades.endLeft, true);
      assert.equal(m.fades.endRight, false, `${width} right edge fade should vanish at scroll end`);
    }
    if (m.innerW <= 520) {
      assert.ok(m.colGapY >= 20, `${width} (inner=${m.innerW}) stacked column heading gap=${m.colGapY}px (must keep heading margin-top)`);
    } else {
      assert.ok(m.colTopDelta <= 2, `${width} (inner=${m.innerW}) side-by-side columns should align tops (delta=${m.colTopDelta}px)`);
    }
    await page.close();
  }
});
