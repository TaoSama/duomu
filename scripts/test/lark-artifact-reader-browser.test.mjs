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

const SCRIPTS = ["icons.js", "lark-doc-icons.js", "app-sheet-grid.js", "app-lark-artifact-core.js", "app-lark-artifact-doc.js",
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

browserTest("a phone keeps the owner row out of the page and group names on one line", async (t) => {
  const { page, release } = await setup(t, { width: 390, height: 844 });
  release();
  await open(page, "s");
  await page.waitForFunction(() => document.querySelectorAll(".lk-meta-person").length === 2);
  const phone = await page.evaluate(() => {
    const name = document.querySelector('[data-lk-chat="oc_out"] .lk-chat-head strong');
    return {
      meta: getComputedStyle(document.querySelector(".lk-doc-meta")).display,
      titleGap: getComputedStyle(document.querySelector(".lk-doc-title")).marginBottom,
      nameHeight: name.offsetHeight, cut: name.scrollWidth > name.clientWidth, title: name.title,
    };
  });
  assert.equal(phone.meta, "none");
  assert.equal(phone.titleGap, "28px");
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
