// Real-browser regression tests for Feishu inbox emoji pickers (composer & reaction
// dialog: 5-row scrollable "All emojis" with fixed "Recent" and headings, overscroll
// containment, and viewport clamping) and Feishu doc cards (single-line concise
// metadata with author-first ellipsis, full-time tooltip/SR, clean dots, and aligned
// right-side icons). Runs on Chromium (mandatory) and WebKit (when installed).
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwrightPath) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");

const pw = createRequire(import.meta.url)(playwrightPath);
const forceWebKit = process.env.DUOMU_TEST_WEBKIT === "1";

function webkitLaunchOptions() {
  const execPath = pw.webkit.executablePath();
  if (process.platform === "linux" && process.env.LD_LIBRARY_PATH) {
    const wpeDir = join(execPath, "..", "minibrowser-wpe");
    const bin = join(wpeDir, "bin", "MiniBrowser");
    if (existsSync(bin)) {
      return {
        executablePath: bin,
        env: {
          ...process.env,
          WEBKIT_EXEC_PATH: join(wpeDir, "bin"),
          WEBKIT_INJECTED_BUNDLE_PATH: join(wpeDir, "lib"),
          WEBKIT_INSPECTOR_RESOURCES_PATH: join(wpeDir, "share"),
          WEBKIT_FORCE_COMPLEX_TEXT: "1",
          LD_LIBRARY_PATH: `${join(wpeDir, "lib")}:${join(wpeDir, "sys", "lib")}:${process.env.LD_LIBRARY_PATH}`,
        },
      };
    }
  }
  return {};
}

const hasWebKit = forceWebKit || existsSync(pw.webkit.executablePath());

const engines = [{ name: "chromium", type: pw.chromium }];
if (hasWebKit) engines.push({ name: "webkit", type: pw.webkit });

const browsers = new Map();
before(async () => {
  browsers.set("chromium", await pw.chromium.launch());
  if (hasWebKit) {
    try {
      browsers.set("webkit", await pw.webkit.launch(webkitLaunchOptions()));
    } catch (err) {
      if (forceWebKit) throw err;
    }
  }
});
after(async () => {
  for (const b of browsers.values()) await b?.close();
});

function makeEmojiSVG(i) {
  const palette = ["#F59E0B", "#3B82F6", "#10B981", "#EF4444", "#8B5CF6", "#EC4899"];
  const c = palette[i % palette.length];
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><circle cx="16" cy="16" r="14" fill="${c}"/><circle cx="11.5" cy="13" r="2" fill="#1F2937"/><circle cx="20.5" cy="13" r="2" fill="#1F2937"/><path d="M10.5 19.5c1.5 2.5 9.5 2.5 11 0" fill="none" stroke="#1F2937" stroke-width="2" stroke-linecap="round"/></svg>`;
}

function buildMessages(conv, lang) {
  const en = lang === "en";
  const ts = (min) => `2026-12-29T07:${String(min).padStart(2, "0")}:00Z`;
  const me = { conv: conv.id, sender: "me", sender_name: en ? "You" : "你", mine: true };
  const peer = { conv: conv.id, sender: "u_peer", sender_name: en ? "Alex Chen" : "示例联系人" };
  return [
    ...Array.from({ length: 8 }, (_, i) => ({
      ...peer,
      id: `m_pad_${i}`,
      at: ts(i),
      text: en ? `Context message ${i + 1}` : `上下文铺垫消息 ${i + 1}`,
    })),
    {
      ...me,
      id: "m_wiki",
      at: ts(10),
      text: "Wiki card",
      view: {
        kind: "post",
        nodes: [{
          kind: "link-card",
          tone: "wiki",
          url: "https://example.feishu.cn/wiki/WikiGuide01",
          text: en
            ? "Team Plan Usage Guide | Team Plan User Handbook Extended Edition With Extra Long Title That Must Clamp At Two Lines"
            : "Team Plan 使用指南 | Team Plan User Guide 完整版操作说明与超长标题两行截断验证文案",
          name: en ? "Wiki" : "知识库",
          meta: en ? "Blair Lin" : "王琪",
          updated_at: "2026-12-29T03:44:00Z",
        }],
      },
    },
    {
      ...me,
      id: "m_docx",
      at: ts(15),
      text: "Doc card",
      view: {
        kind: "post",
        nodes: [{
          kind: "link-card",
          tone: "docx",
          url: "https://example.feishu.cn/docx/DocProxy02",
          text: en
            ? "Ark Plan Proxy Setup & Troubleshooting Guide"
            : "Ark Plan Proxy 使用教程与接入配置指南",
          name: en ? "Feishu Docs" : "飞书文档",
          meta: en ? "Casey Wu" : "贺鹏程",
          updated_at: "2026-12-29T07:10:00Z",
        }],
      },
    },
    {
      ...peer,
      id: "m_sheet_long_author",
      at: ts(20),
      text: "Sheet card",
      view: {
        kind: "post",
        nodes: [{
          kind: "link-card",
          tone: "sheet",
          url: "https://example.feishu.cn/sheets/SheetPerf03",
          text: en ? "Q4 Performance Benchmark Summary" : "Q4 性能基准测试汇总表",
          name: en ? "Spreadsheet" : "电子表格",
          meta: en
            ? "Alexander Bartholomew Montgomery III — Platform Performance Engineering Lead"
            : "欧阳长风（基础架构与平台工程性能优化核心方向负责人测试超长署名）",
          updated_at: "2026-12-29T06:20:00Z",
        }],
      },
    },
    {
      ...peer,
      id: "m_bitable_no_author",
      at: ts(25),
      text: "Bitable card",
      view: {
        kind: "post",
        nodes: [{
          kind: "link-card",
          tone: "bitable",
          url: "https://example.feishu.cn/base/BaseBugs04",
          text: en ? "Release Defect Tracker" : "版本缺陷跟踪多维表格",
          name: en ? "Base" : "多维表格",
          updated_at: "2026-12-29T01:05:00Z",
        }],
      },
    },
    {
      ...me,
      id: "m_slides_no_time",
      at: ts(30),
      text: "Slides card",
      view: {
        kind: "post",
        nodes: [{
          kind: "link-card",
          tone: "slides",
          url: "https://example.feishu.cn/slides/SlideArch05",
          text: en ? "Annual Architecture Review Deck" : "年度架构评审幻灯片",
          name: en ? "Slides" : "幻灯片",
          meta: en ? "Dana Xu" : "陈明",
        }],
      },
    },
  ];
}

async function installFixture(context, lang) {
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  const en = lang === "en";
  const emojis = Array.from({ length: 72 }, (_, i) => ({
    key: `EMOJI_${i + 1}`,
    label: en ? `Emoji ${i + 1}` : `表情${i + 1}`,
    url: `/api/inbox/avatar?emoji=${i + 1}`,
  }));
  const recent = emojis.slice(0, 6).map((e) => e.key);

  await context.route("http://collie-test.local/api/inbox/avatar**", (route) => {
    const u = new URL(route.request().url());
    const idx = Number(u.searchParams.get("emoji") || "1");
    return route.fulfill({ status: 200, contentType: "image/svg+xml", body: makeEmojiSVG(idx) });
  });

  await context.route("http://collie-test.local/demo.js", (route) => route.fulfill({
    contentType: "application/javascript",
    body: demo + `
;(() => {
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/inbox/lark-action") {
      window.__larkActions = (window.__larkActions || []);
      try { window.__larkActions.push(JSON.parse(init?.body || "{}")); } catch {}
      return Response.json({});
    }
    if (url.pathname === "/api/super/lark-artifact/read") {
      window.__larkReads = (window.__larkReads || []);
      let body = {};
      try { body = JSON.parse(init?.body || "{}"); window.__larkReads.push(body); } catch {}
      const reqUrl = body.url || "https://example.feishu.cn/docx/DocProxy02";
      const isSheet = reqUrl.includes("/sheets/");
      return Response.json({
        kind: isSheet ? "sheet" : reqUrl.includes("/wiki/") ? "wiki" : "docx",
        format: isSheet ? "csv" : "xml",
        url: reqUrl,
        browser_url: reqUrl + (reqUrl.includes("?") ? "&" : "?") + "lk_jump_to_browser=true",
        document_id: "DocPreview02",
        title: "Preview",
        content: isSheet ? "[row=1] A,B\\n[row=2] 1,2" : '<title id="t1">Preview</title><p id="p1">ok</p>',
      });
    }
    const response = await fetchDemo(input, init);
    if (url.pathname !== "/api/inbox/conv" || url.searchParams.get("id") !== "larkx:oc_5" ||
        url.searchParams.has("preview") || init?.method === "POST") return response;
    const detail = await response.json();
    const conv = { ...detail.conv, kind: "dm", name: ${JSON.stringify(en ? "Alex Chen" : "示例联系人")} };
    return Response.json({
      ...detail,
      conv,
      lark: { topic_mode: false, emoji: ${JSON.stringify(emojis)}, recent_emoji: ${JSON.stringify(recent)} },
      msgs: (${buildMessages})(conv, ${JSON.stringify(lang)}),
    });
  };
})();
`,
  }));
}

async function openInbox(t, engineName, { width, height, theme, lang, touch }) {
  const browser = browsers.get(engineName);
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    hasTouch: touch,
    // WebKit does not support isMobile on all desktop contexts; use viewport + hasTouch there.
    ...(engineName === "chromium" ? { isMobile: touch } : {}),
    locale: lang === "en" ? "en-US" : "zh-CN",
    timezoneId: "Asia/Shanghai",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(({ theme, lang }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(theme));
    localStorage.setItem("duomu.lang", lang);
  }, { theme, lang });
  await installDemoRoute(context);
  await installFixture(context, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("console", (msg) => {
    if (msg.type() !== "error") return;
    const text = msg.text();
    // WebKit emits a console error for Android's interactive-widget viewport meta key.
    if (engineName === "webkit" && text.includes('Viewport argument key "interactive-widget"')) return;
    errors.push(text);
  });
  await page.goto("http://collie-test.local/#/auto/inbox");
  await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await page.locator('[data-msg-id="m_docx"] a.im-link-card').waitFor();
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  return { page, errors };
}

async function assertDocCards(page, { lang, touch, width }) {
  const en = lang === "en";
  const result = await page.evaluate(() => {
    const ids = ["m_wiki", "m_docx", "m_sheet_long_author", "m_bitable_no_author", "m_slides_no_time"];
    const cards = ids.map((id) => {
      const row = document.querySelector(`[data-msg-id="${id}"]`);
      const card = row.querySelector("a.im-link-card");
      const title = row.querySelector(".im-link-title");
      const meta = row.querySelector(".im-link-meta");
      const type = meta.querySelector(".im-link-type");
      const author = meta.querySelector(".im-link-author");
      const time = meta.querySelector(".im-link-time");
      const timeVis = time?.querySelector(".im-link-time-text");
      const timeSr = time?.querySelector(".visually-hidden");
      const seps = [...meta.querySelectorAll(".im-link-sep")];
      const children = [...meta.children];
      const ext = row.querySelector(".im-link-ext");
      const readBtn = row.querySelector(".lk-read-card-button, .lk-read-inline");
      const box = (el) => {
        if (!el) return null;
        const r = el.getBoundingClientRect();
        return { x: r.x, y: r.y, w: r.width, h: r.height, right: r.right, bottom: r.bottom, cy: r.y + r.height / 2 };
      };
      return {
        id,
        card: box(card),
        title: box(title),
        meta: box(meta),
        type: type ? { box: box(type), sw: type.scrollWidth, cw: type.clientWidth, text: type.textContent } : null,
        author: author ? { box: box(author), sw: author.scrollWidth, cw: author.clientWidth, text: author.textContent, title: author.getAttribute("title") } : null,
        time: time ? {
          box: box(time),
          sw: time.scrollWidth,
          cw: time.clientWidth,
          visibleText: timeVis?.textContent || "",
          srText: timeSr?.textContent || "",
          title: time.getAttribute("title") || "",
          ariaLabel: time.getAttribute("aria-label") || "",
          datetime: time.getAttribute("datetime") || "",
        } : null,
        sepCount: seps.length,
        firstIsSep: children[0]?.classList.contains("im-link-sep") || false,
        lastIsSep: children.at(-1)?.classList.contains("im-link-sep") || false,
        adjacentSeps: children.some((el, idx) => el.classList.contains("im-link-sep") && children[idx + 1]?.classList.contains("im-link-sep")),
        ext: box(ext),
        readBtn: box(readBtn),
      };
    });
    const scroller = document.querySelector("#inbox-detail .conv-msgs");
    return {
      cards,
      overflow: Math.max(
        (scroller?.scrollWidth || 0) - (scroller?.clientWidth || 0),
        document.documentElement.scrollWidth - innerWidth,
      ),
    };
  });

  assert.equal(result.overflow, 0, `horizontal overflow at width ${width}: ${result.overflow}`);
  for (const c of result.cards) {
    // 1. Metadata stays strictly on ONE line.
    assert.ok(c.meta.h <= 22, `${c.id}: meta wrapped to multiple lines (h=${c.meta.h})`);
    // 2. Title clamped to max 2 lines.
    assert.ok(c.title.h <= 50, `${c.id}: title exceeded 2 lines (h=${c.title.h})`);
    // 3. No leading, trailing, or adjacent separator dots.
    assert.equal(c.firstIsSep, false, `${c.id}: leading dot`);
    assert.equal(c.lastIsSep, false, `${c.id}: trailing dot`);
    assert.equal(c.adjacentSeps, false, `${c.id}: adjacent dots`);
    const segCount = [c.type, c.author, c.time].filter(Boolean).length;
    assert.equal(c.sepCount, Math.max(0, segCount - 1), `${c.id}: wrong dot count`);
    // 4. Type and time are preserved (never truncated) when author is present.
    assert.ok(c.type.sw <= c.type.cw + 1, `${c.id}: type truncated (${c.type.sw} > ${c.type.cw})`);
    if (c.time) {
      assert.ok(c.time.sw <= c.time.cw + 1, `${c.id}: time truncated (${c.time.sw} > ${c.time.cw})`);
      assert.doesNotMatch(c.time.visibleText, /更新于|Updated/i, `${c.id}: visible time must omit prefix`);
      const prefixRe = en ? /^Updated \d/ : /^更新于 \d/;
      assert.match(c.time.title, prefixRe, `${c.id}: title must hold full localized update time`);
      assert.match(c.time.ariaLabel, prefixRe, `${c.id}: aria-label must hold full localized update time`);
      assert.match(c.time.srText, prefixRe, `${c.id}: sr-only text must hold full localized update time`);
      assert.ok(c.time.datetime.startsWith("2026-12-29"), `${c.id}: datetime attr preserved`);
      assert.ok(Math.abs(c.time.box.y - c.type.box.y) <= 3, `${c.id}: type and time not on same line`);
    }
    if (c.author) {
      assert.ok(Math.abs(c.author.box.y - c.type.box.y) <= 3, `${c.id}: author not on same line`);
    }
    // 5. Book-open / inline read button removed; only the vertically centered external-link icon remains, with zero overlap.
    assert.equal(c.readBtn, null, `${c.id}: no extra read button should be rendered`);
    if (c.ext) {
      assert.ok(Math.abs(c.ext.cy - c.card.cy) <= 3, `${c.id}: ext icon not vertically centered in card`);
      assert.ok(c.meta.right <= c.ext.x + 1, `${c.id}: meta (${c.meta.right}) overlaps ext (${c.ext.x})`);
    }
  }
  // Long author card on narrow phones must truncate the author while keeping type + time intact.
  const sheet = result.cards.find((c) => c.id === "m_sheet_long_author");
  if (width <= 430) {
    assert.ok(sheet.author.sw > sheet.author.cw, `m_sheet_long_author: expected author ellipsis at width ${width}`);
  }
  async function closeReaderHost() {
    await page.evaluate(() => {
      const btn = [...document.querySelectorAll(".fv-head [data-fv-close]")].find((el) => {
        const r = el.getBoundingClientRect();
        return r.width > 0 && r.height > 0;
      });
      if (btn) btn.click();
      window.duomuLarkReader?.close?.(false);
    });
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  }

  // External-link icon keeps 13×13 visual footprint while expanding hit area to 44×44 on mobile/touch
  // without squeezing title width or hijacking card-body clicks; empty enhanceInline hook stays removed.
  const extTarget = await page.evaluate(() => {
    const card = document.querySelector('[data-msg-id="m_docx"] a.im-link-card');
    card.scrollIntoView({ block: "center" });
    const ext = card.querySelector(".im-link-ext");
    const svg = ext.querySelector("svg");
    const title = card.querySelector(".im-link-title");
    const cr = card.getBoundingClientRect();
    const er = ext.getBoundingClientRect();
    const sr = svg.getBoundingClientRect();
    const tr = title.getBoundingClientRect();
    const after = getComputedStyle(ext, "::after");
    const cx = er.left + er.width / 2;
    const cy = er.top + er.height / 2;
    const hitInfo = (x, y) => {
      const el = document.elementFromPoint(x, y);
      return {
        x, y,
        hitExt: Boolean(el?.closest?.(".im-link-ext")),
        tag: el ? `${el.tagName}.${el.className?.baseVal ?? el.className}` : "null",
      };
    };
    return {
      hasEnhanceInline: "enhanceInline" in (window.duomuLarkReader || {}),
      cardBox: { x: cr.x, y: cr.y, w: cr.width, h: cr.height, right: cr.right, bottom: cr.bottom },
      extBox: { x: er.x, y: er.y, w: er.width, h: er.height },
      svgBox: { w: sr.width, h: sr.height },
      afterContent: after.content,
      afterW: parseFloat(after.width) || 0,
      afterH: parseFloat(after.height) || 0,
      points: {
        above: hitInfo(cx, cy - 16),
        below: hitInfo(cx, cy + 16),
        left: hitInfo(cx - 16, cy),
        right: hitInfo(Math.min(cr.right - 2, cx + 11), cy),
        title: hitInfo(tr.left + tr.width * 0.35, tr.top + tr.height / 2),
      },
    };
  });
  assert.equal(extTarget.hasEnhanceInline, false, "empty enhanceInline function must be removed");
  assert.ok(extTarget.extBox.w <= 14 && extTarget.extBox.h <= 14, `ext layout box squeezed title: ${JSON.stringify(extTarget.extBox)}`);
  assert.ok(extTarget.svgBox.w <= 14 && extTarget.svgBox.h <= 14, `ext icon visual size changed: ${JSON.stringify(extTarget.svgBox)}`);
  assert.equal(extTarget.points.title.hitExt, false, `card title must not be covered by ext hit area: ${JSON.stringify(extTarget.points.title)}`);

  // Real pointer click probes on the card: prevent native navigation and observe whether reader intercepts.
  async function clickPointHijacked(pt) {
    await page.evaluate(() => {
      window.__cardClickBubble = false;
      const a = document.querySelector('[data-msg-id="m_docx"] a.im-link-card');
      window.__cardStopNav = (e) => { window.__cardClickBubble = true; e.preventDefault(); };
      a.addEventListener("click", window.__cardStopNav);
    });
    try {
      await page.mouse.click(pt.x, pt.y);
      const state = await page.evaluate(() => {
        const a = document.querySelector('[data-msg-id="m_docx"] a.im-link-card');
        if (a && window.__cardStopNav) a.removeEventListener("click", window.__cardStopNav);
        return { opened: !window.__cardClickBubble, hadAnchor: Boolean(a), hash: location.hash };
      });
      await closeReaderHost();
      assert.equal(state.hadAnchor, true, `click at (${pt.x},${pt.y}) navigated away or removed card (hash=${state.hash})`);
      return state.opened;
    } finally {
      await page.evaluate(() => {
        const a = document.querySelector('[data-msg-id="m_docx"] a.im-link-card');
        if (window.__cardStopNav) a?.removeEventListener("click", window.__cardStopNav);
      });
      await closeReaderHost();
    }
  }

  const expectTouchTarget = width <= 760 || Boolean(touch);
  if (expectTouchTarget) {
    assert.notEqual(extTarget.afterContent, "none", `mobile/touch (${width}) must expand .im-link-ext::after`);
    assert.ok(extTarget.afterW >= 44 && extTarget.afterH >= 44, `mobile/touch (${width}) ext tap area < 44px: ${extTarget.afterW}x${extTarget.afterH}`);
    for (const side of ["above", "below", "left", "right"]) {
      assert.equal(extTarget.points[side].hitExt, true, `mobile/touch (${width}) off-center ${side} of ext icon must hit .im-link-ext, got ${JSON.stringify(extTarget.points[side])} (card=${JSON.stringify(extTarget.cardBox)}, ext=${JSON.stringify(extTarget.extBox)})`);
    }
    assert.equal(await clickPointHijacked(extTarget.points.above), false, `mobile/touch (${width}) off-center tap above ext icon must stay external`);
    assert.equal(await clickPointHijacked(extTarget.points.left), false, `mobile/touch (${width}) off-center tap left of ext icon must stay external`);
    assert.equal(await clickPointHijacked(extTarget.points.title), true, `mobile/touch (${width}) tap on card title must open reader`);
  } else {
    assert.equal(extTarget.afterContent, "none", `desktop (${width}) must not add 44px ::after hit box`);
    assert.equal(extTarget.points.above.hitExt, false, `desktop (${width}) above ext icon should belong to card body, got ${JSON.stringify(extTarget.points.above)}`);
    assert.equal(await clickPointHijacked(extTarget.points.above), true, `desktop (${width}) click above ext icon opens reader`);
  }

  // All 5 Feishu card types: readable cards (wiki/docx/sheet) open reader on card body click and stay external on .im-link-ext;
  // unreadable cards (bitable/slides) stay external on card body click.
  const cardRouting = await page.evaluate(() => {
    const probe = (sel) => {
      const el = document.querySelector(sel);
      const anchor = el.closest("a[href]") || el;
      let reachedBubble = false;
      const stopNav = (e) => { reachedBubble = true; e.preventDefault(); };
      anchor.addEventListener("click", stopNav);
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
      try {
        el.dispatchEvent(ev);
        return !reachedBubble && ev.defaultPrevented;
      } finally {
        anchor.removeEventListener("click", stopNav);
      }
    };
    return {
      wikiBody: probe('[data-msg-id="m_wiki"] a.im-link-card .im-link-title'),
      docxBody: probe('[data-msg-id="m_docx"] a.im-link-card .im-link-title'),
      sheetBody: probe('[data-msg-id="m_sheet_long_author"] a.im-link-card .im-link-title'),
      docxExt: probe('[data-msg-id="m_docx"] a.im-link-card .im-link-ext'),
      bitableBody: probe('[data-msg-id="m_bitable_no_author"] a.im-link-card .im-link-title'),
      slidesBody: probe('[data-msg-id="m_slides_no_time"] a.im-link-card .im-link-title'),
    };
  });
  await closeReaderHost();
  assert.deepEqual(cardRouting, {
    wikiBody: true,
    docxBody: true,
    sheetBody: true,
    docxExt: false,
    bitableBody: false,
    slidesBody: false,
  });
}

async function assertComposerEmoji(page, { expectFiveRows, vhLimit }) {
  await page.locator(".conv-card [data-inline-emoji]").click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

  const beforeScroll = await page.evaluate(() => {
    const picker = document.querySelector(".inline-emoji-picker:popover-open");
    const recent = picker.querySelector(".inline-emoji-recent");
    const headings = [...picker.querySelectorAll("h3")];
    const wrap = picker.querySelector(".inline-emoji-all-wrap");
    const scroller = picker.querySelector(".inline-emoji-all");
    const allGrid = scroller.querySelector(".inline-emoji-grid");
    const btns = [...allGrid.querySelectorAll("button")];
    const pr = picker.getBoundingClientRect();
    const sr = scroller.getBoundingClientRect();
    const row0 = btns[0].getBoundingClientRect();
    const row5 = btns[30].getBoundingClientRect();
    const fullRows = btns.filter((b, i) => i % 6 === 0 && b.getBoundingClientRect().bottom <= sr.bottom + 1).length;
    const cols = getComputedStyle(allGrid).gridTemplateColumns.split(" ").length;
    const imgH = Math.round(btns[0].querySelector("img").getBoundingClientRect().height);
    const msgs = document.querySelector("#inbox-detail .conv-msgs");
    return {
      pickerRect: { top: pr.top, bottom: pr.bottom, left: pr.left, right: pr.right, h: pr.height },
      recentTop: recent.getBoundingClientRect().top,
      h1Top: headings[0].getBoundingClientRect().top,
      h2Top: headings[1].getBoundingClientRect().top,
      moreBottom: wrap.dataset.moreBottom,
      scrollHeight: scroller.scrollHeight,
      clientHeight: scroller.clientHeight,
      fullRows,
      rowHeight: row0.height,
      row5VisiblePx: Math.max(0, sr.bottom - row5.top),
      cols,
      imgH,
      overscrollPicker: getComputedStyle(picker).overscrollBehavior,
      overscrollAll: getComputedStyle(scroller).overscrollBehavior,
      msgsScrollTop: msgs.scrollTop,
      vw: window.innerWidth,
      vh: window.innerHeight,
    };
  });

  const maxBottom = vhLimit || beforeScroll.vh;
  assert.ok(beforeScroll.pickerRect.top >= 0, `picker overflowed top: ${beforeScroll.pickerRect.top}`);
  assert.ok(beforeScroll.pickerRect.bottom <= maxBottom + 1, `picker overflowed bottom: ${beforeScroll.pickerRect.bottom} > ${maxBottom}`);
  assert.ok(beforeScroll.pickerRect.left >= 0 && beforeScroll.pickerRect.right <= beforeScroll.vw + 1, "picker overflowed horizontally");
  assert.equal(beforeScroll.cols, 6, "composer emoji columns must stay 6");
  assert.equal(beforeScroll.imgH, 23, "composer emoji icon size must stay 23px");
  assert.equal(beforeScroll.overscrollPicker, "contain");
  assert.equal(beforeScroll.overscrollAll, "contain");
  assert.ok(beforeScroll.scrollHeight > beforeScroll.clientHeight, "all-emoji region must scroll");
  assert.equal(beforeScroll.moreBottom, "true", "bottom fade indicator must show when more rows exist");

  if (expectFiveRows) {
    assert.equal(beforeScroll.fullRows, 5, `expected exactly 5 full rows, got ${beforeScroll.fullRows}`);
    assert.ok(beforeScroll.row5VisiblePx > 0 && beforeScroll.row5VisiblePx < beforeScroll.rowHeight * 0.65,
      `row 6 peek must hint scrollability without counting as a 6th row (peek=${beforeScroll.row5VisiblePx})`);
  } else if (vhLimit) {
    assert.ok(beforeScroll.fullRows < 5, `short viewport should reduce visible rows (got ${beforeScroll.fullRows})`);
  } else {
    assert.ok(beforeScroll.fullRows >= 1 && beforeScroll.fullRows <= 5,
      `compact landscape composer fits up to 5 rows without overflowing (got ${beforeScroll.fullRows})`);
  }

  // Wheel past top and bottom of all-emoji scroller: background chat must not move.
  const box = await page.locator(".inline-emoji-picker:popover-open .inline-emoji-all").boundingBox();
  if (box) {
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.wheel(0, -400);
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    const topMsgs = await page.evaluate(() => document.querySelector("#inbox-detail .conv-msgs").scrollTop);
    assert.equal(topMsgs, beforeScroll.msgsScrollTop, "wheel past top must not scroll background chat");
  }

  // Scroll all-emoji to bottom: recent + headings stay fixed, fade hides, background chat stays still.
  const afterScroll = await page.evaluate(() => {
    const picker = document.querySelector(".inline-emoji-picker:popover-open");
    const scroller = picker.querySelector(".inline-emoji-all");
    scroller.scrollTop = scroller.scrollHeight;
    scroller.dispatchEvent(new Event("scroll"));
    const recent = picker.querySelector(".inline-emoji-recent");
    const headings = [...picker.querySelectorAll("h3")];
    const msgs = document.querySelector("#inbox-detail .conv-msgs");
    return {
      recentTop: recent.getBoundingClientRect().top,
      h1Top: headings[0].getBoundingClientRect().top,
      h2Top: headings[1].getBoundingClientRect().top,
      moreBottom: scroller.parentElement.dataset.moreBottom,
      msgsScrollTop: msgs.scrollTop,
    };
  });
  if (box) {
    await page.mouse.wheel(0, 600);
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    const botMsgs = await page.evaluate(() => document.querySelector("#inbox-detail .conv-msgs").scrollTop);
    assert.equal(botMsgs, beforeScroll.msgsScrollTop, "wheel past bottom must not scroll background chat");
  }
  assert.equal(afterScroll.recentTop, beforeScroll.recentTop, "recent row must stay fixed on scroll");
  assert.equal(afterScroll.h1Top, beforeScroll.h1Top, "recent heading must stay fixed on scroll");
  assert.equal(afterScroll.h2Top, beforeScroll.h2Top, "all-emoji heading must stay fixed on scroll");
  assert.equal(afterScroll.moreBottom, "false", "bottom fade must hide at scroll end");
  assert.equal(afterScroll.msgsScrollTop, beforeScroll.msgsScrollTop, "background chat must not scroll");

  // Click an emoji and verify insertion still works cleanly.
  await page.locator(".inline-emoji-picker:popover-open .inline-emoji-recent button").first().click();
  const draft = await page.locator(".conv-card textarea").inputValue();
  assert.match(draft, /^\[(?:表情1|Emoji 1)\]/);
  await page.locator(".conv-card textarea").fill("");
  await page.keyboard.press("Escape");
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
}

async function assertReactionEmoji(page, { expectFiveRows, vhLimit }) {
  await page.locator('[data-msg-id="m_docx"] [data-lark-message]').dispatchEvent("contextmenu", { bubbles: true, cancelable: true });
  await page.locator("dialog.lark-inbox-menu[open] [data-lark-more]").click();
  await page.locator("dialog.lark-inbox-menu.lark-emoji-dialog[open] .lark-emoji-all").waitFor();
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

  const state = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.lark-inbox-menu.lark-emoji-dialog[open]");
    const head = dlg.querySelector(".lark-menu-head");
    const recent = dlg.querySelector(".lark-emoji-recent");
    const headings = [...dlg.querySelectorAll("h3")];
    const wrap = dlg.querySelector(".lark-emoji-all-wrap");
    const scroller = dlg.querySelector(".lark-emoji-all");
    const grid = scroller.querySelector(".lark-menu-grid");
    const btns = [...grid.querySelectorAll("button")];
    const dr = dlg.getBoundingClientRect();
    const sr = scroller.getBoundingClientRect();
    const row0 = btns[0].getBoundingClientRect();
    const row5 = btns[35].getBoundingClientRect();
    const fullRows = btns.filter((b, i) => i % 7 === 0 && b.getBoundingClientRect().bottom <= sr.bottom + 1).length;
    const cols = getComputedStyle(grid).gridTemplateColumns.split(" ").length;
    return {
      dlgRect: { top: dr.top, bottom: dr.bottom, left: dr.left, right: dr.right },
      headTop: head.getBoundingClientRect().top,
      recentTop: recent.getBoundingClientRect().top,
      h2Top: headings[1].getBoundingClientRect().top,
      moreBottom: wrap.dataset.moreBottom,
      scrollHeight: scroller.scrollHeight,
      clientHeight: scroller.clientHeight,
      fullRows,
      rowHeight: row0.height,
      row5VisiblePx: Math.max(0, sr.bottom - row5.top),
      cols,
      overscrollAll: getComputedStyle(scroller).overscrollBehavior,
      vw: window.innerWidth,
      vh: window.innerHeight,
    };
  });

  const maxBottom = vhLimit || state.vh;
  assert.ok(state.dlgRect.top >= 0, `reaction dialog overflowed top: ${state.dlgRect.top}`);
  assert.ok(state.dlgRect.bottom <= maxBottom + 1, `reaction dialog overflowed bottom: ${state.dlgRect.bottom} > ${maxBottom}`);
  assert.equal(state.cols, 7, "reaction emoji columns must stay 7");
  assert.equal(state.overscrollAll, "contain");
  assert.ok(state.scrollHeight > state.clientHeight, "reaction all-emoji must scroll");
  assert.equal(state.moreBottom, "true");
  if (expectFiveRows) {
    assert.equal(state.fullRows, 5, `reaction dialog expected 5 full rows, got ${state.fullRows}`);
    assert.ok(state.row5VisiblePx > 0 && state.row5VisiblePx < state.rowHeight * 0.65,
      `reaction row 6 peek out of range: ${state.row5VisiblePx}`);
  } else {
    assert.ok(state.fullRows < 5, `short viewport reaction dialog should reduce rows (got ${state.fullRows})`);
  }

  const afterScroll = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.lark-inbox-menu.lark-emoji-dialog[open]");
    const scroller = dlg.querySelector(".lark-emoji-all");
    scroller.scrollTop = scroller.scrollHeight;
    scroller.dispatchEvent(new Event("scroll"));
    return {
      headTop: dlg.querySelector(".lark-menu-head").getBoundingClientRect().top,
      recentTop: dlg.querySelector(".lark-emoji-recent").getBoundingClientRect().top,
      h2Top: dlg.querySelectorAll("h3")[1].getBoundingClientRect().top,
      moreBottom: scroller.parentElement.dataset.moreBottom,
    };
  });
  assert.equal(afterScroll.headTop, state.headTop, "reaction dialog head must stay fixed");
  assert.equal(afterScroll.recentTop, state.recentTop, "reaction recent row must stay fixed");
  assert.equal(afterScroll.h2Top, state.h2Top, "reaction all heading must stay fixed");
  assert.equal(afterScroll.moreBottom, "false");

  // Click a reaction and verify action fires.
  await page.locator("dialog.lark-inbox-menu.lark-emoji-dialog[open] .lark-emoji-recent button").first().click();
  await page.locator("dialog.lark-inbox-menu[open]").waitFor({ state: "hidden" });
  const actions = await page.evaluate(() => window.__larkActions || []);
  assert.ok(actions.some((a) => a.action === "reaction" && a.key === "EMOJI_1"), "reaction click must trigger action");
}

const MATRIX = [
  { name: "phone-360-dark-en", width: 360, height: 780, theme: "dark", lang: "en", touch: true, expectFiveRows: true },
  { name: "phone-390-light-zh", width: 390, height: 844, theme: "light", lang: "zh", touch: true, expectFiveRows: true },
  { name: "phone-430-dark-zh", width: 430, height: 932, theme: "dark", lang: "zh", touch: true, expectFiveRows: true },
  { name: "phone-landscape-light-zh", width: 844, height: 390, theme: "light", lang: "zh", touch: true, expectFiveRows: false },
  { name: "tablet-760-light-en", width: 760, height: 1024, theme: "light", lang: "en", touch: true, expectFiveRows: true },
  { name: "desktop-1440-dark-zh", width: 1440, height: 960, theme: "dark", lang: "zh", touch: false, expectFiveRows: true },
];

for (const engine of engines) {
  for (const cfg of MATRIX) {
    test(`[${engine.name}] ${cfg.name}: emoji 5-row scroll & doc card single-line meta`, async (t) => {
      if (!browsers.has(engine.name)) { t.skip(`${engine.name} unavailable in this environment`); return; }
      const { page, errors } = await openInbox(t, engine.name, cfg);
      await assertDocCards(page, cfg);
      await assertComposerEmoji(page, { expectFiveRows: cfg.expectFiveRows });
      await assertReactionEmoji(page, { expectFiveRows: cfg.expectFiveRows });
      assert.deepEqual(errors, []);
    });
  }

  test(`[${engine.name}] simulated iOS keyboard (--vh=360px) shrinks emoji pickers without overflowing`, async (t) => {
    if (!browsers.has(engine.name)) { t.skip(`${engine.name} unavailable in this environment`); return; }
    const { page, errors } = await openInbox(t, engine.name, {
      width: 390, height: 844, theme: "light", lang: "zh", touch: true,
    });
    await page.evaluate(() => {
      document.documentElement.style.setProperty("--vh", "360px");
      document.documentElement.style.setProperty("--vtop", "0px");
      document.documentElement.classList.add("kb-open");
      window.dispatchEvent(new Event("resize"));
    });
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    await assertComposerEmoji(page, { expectFiveRows: false, vhLimit: 360 });
    await assertReactionEmoji(page, { expectFiveRows: false, vhLimit: 360 });
    assert.deepEqual(errors, []);
  });
}
