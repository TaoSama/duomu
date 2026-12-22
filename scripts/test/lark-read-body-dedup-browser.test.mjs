// Real-browser regression tests for Feishu inline "阅读正文" / "Read" button
// deduplication across desktop (1440px) and phone (390px), dark/light themes,
// and zh/en locales. All fixture names, groups and URLs are synthetic.
import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");
const evidence = process.env.DUOMU_LARK_READ_EVIDENCE || "";
const evidenceTag = process.env.DUOMU_LARK_READ_TAG || "after";

let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

const CASES = [
  { name: "phone-dark-zh", width: 390, height: 844, theme: "dark", lang: "zh", touch: true },
  { name: "phone-light-en", width: 390, height: 844, theme: "light", lang: "en", touch: true },
  { name: "desktop-dark-zh", width: 1440, height: 960, theme: "dark", lang: "zh", touch: false },
  { name: "desktop-light-en", width: 1440, height: 960, theme: "light", lang: "en", touch: false },
];

function fixtureMessages(conv, lang) {
  const en = lang === "en";
  const now = Date.now();
  const at = (minAgo) => new Date(now - minAgo * 60e3).toISOString();
  const base = { conv: conv.id, sender: "u_alpha", sender_name: en ? "Alex Chen" : "成员甲" };
  const docLabel = en ? "Feishu Docs" : "飞书文档";
  const docShort = en ? "Doc" : "文档";
  const wikiShort = en ? "Wiki" : "知识库";
  const sheetShort = en ? "Sheet" : "表格";
  const updated = new Date(now - 25 * 60e3).toISOString();

  const mainDocUrl = "https://example.feishu.cn/docx/DocTimeout01";
  const mainDocInlineUrl = "https://example.feishu.cn/docx/DocTimeout01?from=from_copylink";
  const mainDocTitle = en
    ? "Service Dispatch Timeout Investigation | Preprocess Stage"
    : "服务端接口直发超时排查 | 预处理阶段分析";

  const mixedCardUrl = "https://example.feishu.cn/docx/DocMixedCard02";
  const mixedCardAliasUrl = "https://example.larkoffice.com/docx/DocMixedCard02?from=share";
  const mixedCardlessUrl = "https://example.feishu.cn/wiki/WikiMixedOnly03";

  const quoteCardUrl = "https://example.feishu.cn/docx/DocQuoteCard04";
  const quoteOnlyUrl = "https://example.feishu.cn/docx/DocQuoteOnly05";

  return [
    // 1. Exact screenshot morphology: @mention + inline rich doc link + follow-up text + bottom doc card + comment chip
    {
      ...base,
      id: "msg-post-at-card",
      at: at(45),
      thread_id: "thread-doc-1",
      reply_count: 1,
      text: `${en ? "@Blair" : "@成员乙"} ${mainDocTitle}`,
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "mention", text: en ? "Blair" : "成员乙" },
              { kind: "text", text: " " },
              { kind: "link", tone: "docx", name: docShort, text: mainDocTitle, url: mainDocInlineUrl },
            ],
          },
          {
            kind: "paragraph",
            children: [
              {
                kind: "text",
                text: en
                  ? "This online helper has been timing out recently; looks like a server-side change, can we review together? cc "
                  : "这个线上工具异常了一段时间，初步分析是服务端的改动导致的，一起看下？cc ",
              },
              { kind: "mention", text: en ? "Casey" : "成员丙" },
            ],
          },
          {
            kind: "link-card",
            tone: "docx",
            url: mainDocUrl,
            text: mainDocTitle,
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
    // 2. Mixed multi-doc message: Doc A has inline (larkoffice alias) + bottom card; Doc B has inline only (no card)
    {
      ...base,
      id: "msg-mixed-docs",
      at: at(35),
      text: "Mixed docs",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "text", text: en ? "Primary spec: " : "主方案：" },
              { kind: "link", tone: "docx", name: docShort, text: en ? "Release Spec" : "发布方案文档", url: mixedCardAliasUrl },
              { kind: "text", text: en ? " and backup notes: " : "，补充参考：" },
              { kind: "link", tone: "wiki", name: wikiShort, text: en ? "Rollback Runbook" : "回滚操作手册", url: mixedCardlessUrl },
            ],
          },
          {
            kind: "link-card",
            tone: "docx",
            url: mixedCardUrl,
            text: en ? "Release Spec" : "发布方案文档",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
    // 3. Cardless multi-doc message (>3 links: card_mode=False): repeated Doc1 + 2 distinct sheet tabs + 2 more docs
    {
      ...base,
      id: "msg-cardless-multi",
      at: at(25),
      text: "Many docs without cards",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "link", tone: "docx", name: docShort, text: en ? "Design A" : "设计文档 A", url: "https://example.feishu.cn/docx/DocMulti01" },
              { kind: "text", text: " / " },
              { kind: "link", tone: "docx", name: docShort, text: en ? "Design A (again)" : "设计文档 A（重复引用）", url: "https://example.feishu.cn/docx/DocMulti01?from=copy" },
              { kind: "text", text: " / " },
              { kind: "link", tone: "sheet", name: sheetShort, text: en ? "Metrics Q1" : "指标表 Q1", url: "https://example.feishu.cn/sheets/SheetMulti02?sheet=q1" },
              { kind: "text", text: " / " },
              { kind: "link", tone: "sheet", name: sheetShort, text: en ? "Metrics Q2" : "指标表 Q2", url: "https://example.feishu.cn/sheets/SheetMulti02?sheet=q2" },
              { kind: "text", text: " / " },
              { kind: "link", tone: "wiki", name: wikiShort, text: en ? "Checklist" : "上线核对表", url: "https://example.feishu.cn/wiki/WikiMulti03" },
              { kind: "text", text: " / " },
              { kind: "link", tone: "docx", name: docShort, text: en ? "Retrospective" : "复盘记录", url: "https://example.feishu.cn/docx/DocMulti04" },
            ],
          },
        ],
      },
    },
    // 4. Quote block inside message: one doc covered by bottom card, one cardless doc
    {
      ...base,
      id: "msg-quote-block",
      at: at(18),
      text: "Quoted links",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "quote",
            children: [
              { kind: "link", tone: "docx", name: docShort, text: en ? "Quoted Covered Doc" : "引用中的已出卡文档", url: quoteCardUrl },
              { kind: "text", text: " · " },
              { kind: "link", tone: "docx", name: docShort, text: en ? "Quoted Standalone Doc" : "引用中的无卡文档", url: quoteOnlyUrl },
            ],
          },
          {
            kind: "link-card",
            tone: "docx",
            url: quoteCardUrl,
            text: en ? "Quoted Covered Doc" : "引用中的已出卡文档",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
    // 5. Plain text message (no view) containing a bare Feishu doc URL (same doc as #1, separate message!)
    {
      ...base,
      id: "msg-plain-url",
      at: at(10),
      text: `${en ? "Direct link for reference: " : "纯文本链接参考："}${mainDocUrl}`,
    },
    // 6. R2 P1-1: same doc with different sheet / range / block anchors vs bottom cards
    {
      ...base,
      id: "msg-sublocation-diff",
      at: at(8),
      text: "Sub-location targets",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "link", tone: "sheet", name: sheetShort, text: en ? "Tab B" : "工作表 B", url: "https://example.feishu.cn/sheets/ReviewSheetA?sheet=B" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "sheet", name: sheetShort, text: en ? "Range B2" : "选区 B2", url: "https://example.feishu.cn/sheets/ReviewSheetR?range=B2" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "docx", name: docShort, text: en ? "Section B" : "章节 B", url: "https://example.feishu.cn/docx/ReviewDocB#doxcnReviewB" },
            ],
          },
          {
            kind: "link-card",
            tone: "sheet",
            url: "https://example.feishu.cn/sheets/ReviewSheetA?sheet=A",
            text: en ? "Tab A" : "工作表 A",
            name: en ? "Spreadsheet" : "电子表格",
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
          {
            kind: "link-card",
            tone: "sheet",
            url: "https://example.feishu.cn/sheets/ReviewSheetR?range=A1",
            text: en ? "Range A1" : "选区 A1",
            name: en ? "Spreadsheet" : "电子表格",
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
          {
            kind: "link-card",
            tone: "docx",
            url: "https://example.feishu.cn/docx/ReviewDocB#doxcnReviewA",
            text: en ? "Section A" : "章节 A",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
    // 7. R2 P1-1: cardless wiki table/view combinations and ?sheet=Same vs #Same
    {
      ...base,
      id: "msg-wiki-table-view",
      at: at(6),
      text: "Wiki table/view targets",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "link", tone: "wiki", name: wikiShort, text: "T1-V1", url: "https://example.feishu.cn/wiki/ReviewWikiTV?table=T1&view=V1" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "wiki", name: wikiShort, text: "T2-V1", url: "https://example.feishu.cn/wiki/ReviewWikiTV?table=T2&view=V1" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "wiki", name: wikiShort, text: "T1-V2", url: "https://example.feishu.cn/wiki/ReviewWikiTV?table=T1&view=V2" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "sheet", name: sheetShort, text: "Sheet Same", url: "https://example.feishu.cn/sheets/ReviewSheetCol?sheet=Same" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "sheet", name: sheetShort, text: "Hash Same", url: "https://example.feishu.cn/sheets/ReviewSheetCol#Same" },
            ],
          },
        ],
      },
    },
    // 8. R2 P1-2: unreadable non-standard port (:8443) card must not suppress valid inline link
    {
      ...base,
      id: "msg-port-unreadable-card",
      at: at(4),
      text: "Non-standard port card",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "link", tone: "docx", name: docShort, text: en ? "Valid Doc Link" : "有效文档链接", url: "https://example.feishu.cn/docx/ReviewDocPort" },
            ],
          },
          {
            kind: "link-card",
            tone: "docx",
            url: "https://example.feishu.cn:8443/docx/ReviewDocPort",
            text: en ? "Custom Port Card" : "非标准端口卡片",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
    // 9. R3 P1-1: repeated query parameter order (?sheet=First&sheet=Second vs ?sheet=Second&sheet=First)
    {
      ...base,
      id: "msg-r3-param-order",
      at: at(3),
      text: "Repeated query param order",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "link", tone: "sheet", name: sheetShort, text: "First then Second", url: "https://example.feishu.cn/sheets/ReviewOrder1?sheet=First&sheet=Second" },
            ],
          },
          {
            kind: "link-card",
            tone: "sheet",
            url: "https://example.feishu.cn/sheets/ReviewOrder1?sheet=Second&sheet=First",
            text: "Second then First",
            name: en ? "Spreadsheet" : "电子表格",
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
    // 10. R3 P1-2: unreadable raw query/fragment cards (?utm_source=%ZZ, ?utm_source=a;b, #%ZZ) must not cover valid links
    {
      ...base,
      id: "msg-r3-bad-query-cards",
      at: at(2),
      text: "Bad query cards",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "link", tone: "docx", name: docShort, text: "Valid Pct", url: "https://example.feishu.cn/docx/ReviewBadPct" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "docx", name: docShort, text: "Valid Semi", url: "https://example.feishu.cn/docx/ReviewBadSemi" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "docx", name: docShort, text: "Valid Frag", url: "https://example.feishu.cn/docx/ReviewBadFrag" },
            ],
          },
          {
            kind: "link-card",
            tone: "docx",
            url: "https://example.feishu.cn/docx/ReviewBadPct?utm_source=%ZZ",
            text: "Bad Pct Card",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
          {
            kind: "link-card",
            tone: "docx",
            url: "https://example.feishu.cn/docx/ReviewBadSemi?utm_source=a;b",
            text: "Bad Semi Card",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
          {
            kind: "link-card",
            tone: "docx",
            url: "https://example.feishu.cn/docx/ReviewBadFrag#%ZZ",
            text: "Bad Frag Card",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
    // 11. R3 P1-3: equivalent percent-encoded fragment (#%41bc vs #Abc) deduplicates while ?sheet=Same stays separate
    {
      ...base,
      id: "msg-r3-encoded-frag",
      at: at(1),
      text: "Encoded fragment dedup",
      view: {
        kind: "post",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "link", tone: "docx", name: docShort, text: "Encoded Section", url: "https://example.feishu.cn/docx/ReviewFragEq#%41bc" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "sheet", name: sheetShort, text: "Query Same", url: "https://example.feishu.cn/sheets/ReviewFragSame?sheet=Same" },
              { kind: "text", text: " · " },
              { kind: "link", tone: "sheet", name: sheetShort, text: "Encoded Hash Same", url: "https://example.feishu.cn/sheets/ReviewFragSame#%53ame" },
            ],
          },
          {
            kind: "link-card",
            tone: "docx",
            url: "https://example.feishu.cn/docx/ReviewFragEq#Abc",
            text: "Decoded Section Card",
            name: docLabel,
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
          {
            kind: "link-card",
            tone: "sheet",
            url: "https://example.feishu.cn/sheets/ReviewFragSame#Same",
            text: "Hash Same Card",
            name: en ? "Spreadsheet" : "电子表格",
            meta: en ? "Alex Chen" : "成员甲",
            updated_at: updated,
          },
        ],
      },
    },
  ];
}

async function installFixture(context, lang) {
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  const mockReadBody = {
    kind: "docx",
    format: "xml",
    url: "https://example.feishu.cn/docx/DocTimeout01",
    browser_url: "https://example.feishu.cn/docx/DocTimeout01",
    document_id: "DocTimeout01",
    title: lang === "en" ? "Service Dispatch Timeout Investigation" : "服务端接口直发超时排查",
    content: `<title id="t1">${lang === "en" ? "Service Dispatch Timeout Investigation" : "服务端接口直发超时排查"}</title><p id="p1">${lang === "en" ? "Synthetic reader preview body." : "示例正文内容，用于验证阅读器正常打开。"}</p>`,
  };
  await context.route("http://collie-test.local/demo.js", (route) => route.fulfill({
    contentType: "application/javascript",
    body: demo + `
;(() => {
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/super/lark-artifact/read") {
      window.__larkReadRequests = (window.__larkReadRequests || []);
      try { window.__larkReadRequests.push(JSON.parse(init?.body || "{}")); } catch {}
      return Response.json(${JSON.stringify(mockReadBody)});
    }
    const response = await fetchDemo(input, init);
    if (url.pathname !== "/api/inbox/conv" || url.searchParams.get("id") !== "larkx:oc_5" ||
        url.searchParams.has("preview") || init?.method === "POST") return response;
    const detail = await response.json();
    const conv = { ...detail.conv, name: ${JSON.stringify(lang === "en" ? "Platform Tooling Group" : "平台工具协作群")} };
    return Response.json({ ...detail, conv, lark: { topic_mode: false }, msgs: (${fixtureMessages})(conv, ${JSON.stringify(lang)}) });
  };
})();
`,
  }));
}

async function openFixtureInbox(t, { width, height, theme, lang, touch }) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    hasTouch: touch,
    isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN",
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
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (message) => { if (message.type() === "error") errors.push(message.text()); });
  await page.goto("http://collie-test.local/#/auto/inbox");
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await page.locator('[data-msg-id="msg-post-at-card"] .lk-read-card-button').waitFor();
  await page.evaluate(() => document.fonts.ready);
  // Wait one animation frame for MutationObserver -> enhanceInline pass to settle.
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  return { page, errors };
}

for (const cfg of CASES) {
  test(`${cfg.name}: inline doc links covered by cards never duplicate 阅读正文/Read button while cardless links keep entry`, async (t) => {
    const { page, errors } = await openFixtureInbox(t, cfg);
    const expectedLabel = cfg.lang === "en" ? "Read" : "阅读正文";

    if (evidence) {
      await mkdir(evidence, { recursive: true });
      await page.locator('[data-msg-id="msg-post-at-card"]').scrollIntoViewIfNeeded();
      await page.screenshot({ path: join(evidence, `${cfg.name}-${evidenceTag}.png`) });
    }

    const inspect = await page.evaluate(() => {
      const readMsg = (id) => {
        const el = document.querySelector(`[data-msg-id="${id}"]`);
        const inlineBtns = [...el.querySelectorAll(".lk-read-inline")].map((b) => ({
          text: b.textContent.trim(),
          url: b.dataset.larkUrl,
        }));
        const cardBtns = [...el.querySelectorAll(".lk-read-card-button")].map((b) => ({
          aria: b.getAttribute("aria-label"),
          url: b.dataset.larkUrl,
        }));
        const richLinks = el.querySelectorAll("a.im-rich-link").length;
        return { inlineBtns, cardBtns, richLinks };
      };
      const scroller = document.querySelector("#inbox-detail .conv-msgs");
      return {
        postAtCard: readMsg("msg-post-at-card"),
        mixedDocs: readMsg("msg-mixed-docs"),
        cardlessMulti: readMsg("msg-cardless-multi"),
        quoteBlock: readMsg("msg-quote-block"),
        plainUrl: readMsg("msg-plain-url"),
        sublocationDiff: readMsg("msg-sublocation-diff"),
        wikiTableView: readMsg("msg-wiki-table-view"),
        portUnreadableCard: readMsg("msg-port-unreadable-card"),
        r3ParamOrder: readMsg("msg-r3-param-order"),
        r3BadQueryCards: readMsg("msg-r3-bad-query-cards"),
        r3EncodedFrag: readMsg("msg-r3-encoded-frag"),
        overflow: Math.max(
          (scroller?.scrollWidth || 0) - (scroller?.clientWidth || 0),
          document.documentElement.scrollWidth - innerWidth,
        ),
      };
    });

    if (evidence) {
      await writeFile(join(evidence, `${cfg.name}-${evidenceTag}.json`), JSON.stringify({ ...inspect, errors }, null, 2) + "\n");
    }

    // 1. Exact screenshot morphology: inline link + bottom card -> 0 inline pills, 1 card book-open button
    assert.equal(inspect.postAtCard.richLinks, 1);
    assert.equal(inspect.postAtCard.inlineBtns.length, 0,
      `msg-post-at-card must have no duplicate inline button: ${JSON.stringify(inspect.postAtCard)}`);
    assert.equal(inspect.postAtCard.cardBtns.length, 1);
    assert.equal(inspect.postAtCard.cardBtns[0].aria, expectedLabel);

    // 2. Mixed message: covered doc has card button only; cardless wiki doc keeps inline button
    assert.equal(inspect.mixedDocs.cardBtns.length, 1);
    assert.equal(inspect.mixedDocs.inlineBtns.length, 1);
    assert.equal(inspect.mixedDocs.inlineBtns[0].text, expectedLabel);
    assert.match(inspect.mixedDocs.inlineBtns[0].url, /\/wiki\/WikiMixedOnly03$/);

    // 3. Cardless multi-doc message: repeated DocMulti01 deduplicated (5 buttons instead of 6), distinct sheet tabs kept
    assert.equal(inspect.cardlessMulti.cardBtns.length, 0);
    assert.equal(inspect.cardlessMulti.inlineBtns.length, 5);
    assert.ok(inspect.cardlessMulti.inlineBtns.every((b) => b.text === expectedLabel));

    // 4. Quote block: covered doc suppressed, cardless quoted doc preserved
    assert.equal(inspect.quoteBlock.cardBtns.length, 1);
    assert.equal(inspect.quoteBlock.inlineBtns.length, 1);
    assert.match(inspect.quoteBlock.inlineBtns[0].url, /\/docx\/DocQuoteOnly05$/);

    // 5. Separate plain-text message referencing the same doc without a card keeps its inline button
    assert.equal(inspect.plainUrl.cardBtns.length, 0);
    assert.equal(inspect.plainUrl.inlineBtns.length, 1);
    assert.equal(inspect.plainUrl.inlineBtns[0].text, expectedLabel);

    // 6. R2 P1-1: cards for sheet=A / range=A1 / #doxcnReviewA never suppress inline sheet=B / range=B2 / #doxcnReviewB
    assert.equal(inspect.sublocationDiff.cardBtns.length, 3);
    assert.equal(inspect.sublocationDiff.inlineBtns.length, 3,
      `distinct sub-locations must keep inline read entries: ${JSON.stringify(inspect.sublocationDiff)}`);
    assert.deepEqual(
      inspect.sublocationDiff.inlineBtns.map((b) => b.url),
      [
        "https://example.feishu.cn/sheets/ReviewSheetA?sheet=B",
        "https://example.feishu.cn/sheets/ReviewSheetR?range=B2",
        "https://example.feishu.cn/docx/ReviewDocB#doxcnReviewB",
      ],
    );

    // 7. R2 P1-1: cardless wiki table/view params & ?sheet=Same vs #Same keep 5 distinct entries
    assert.equal(inspect.wikiTableView.cardBtns.length, 0);
    assert.equal(inspect.wikiTableView.inlineBtns.length, 5,
      `table/view and ?sheet=Same vs #Same must keep 5 distinct entries: ${JSON.stringify(inspect.wikiTableView)}`);

    // 8. R2 P1-2: unreadable :8443 card gets no reader button and does not cover valid inline link
    assert.equal(inspect.portUnreadableCard.cardBtns.length, 0,
      `unreadable :8443 card must not get a reader button: ${JSON.stringify(inspect.portUnreadableCard)}`);
    assert.equal(inspect.portUnreadableCard.inlineBtns.length, 1,
      `valid inline link must keep its read button: ${JSON.stringify(inspect.portUnreadableCard)}`);
    assert.equal(inspect.portUnreadableCard.inlineBtns[0].url, "https://example.feishu.cn/docx/ReviewDocPort");

    // 9. R3 P1-1: repeated query parameter order preserves first-value identity
    assert.equal(inspect.r3ParamOrder.cardBtns.length, 1);
    assert.equal(inspect.r3ParamOrder.inlineBtns.length, 1,
      `?sheet=First&sheet=Second must not be suppressed by ?sheet=Second&sheet=First card: ${JSON.stringify(inspect.r3ParamOrder)}`);
    assert.equal(inspect.r3ParamOrder.inlineBtns[0].url, "https://example.feishu.cn/sheets/ReviewOrder1?sheet=First&sheet=Second");

    // 10. R3 P1-2: invalid raw query/fragment cards (?utm_source=%ZZ, ?utm_source=a;b, #%ZZ) never cover valid links
    assert.equal(inspect.r3BadQueryCards.cardBtns.length, 0,
      `unreadable query/fragment cards must not get reader buttons: ${JSON.stringify(inspect.r3BadQueryCards)}`);
    assert.deepEqual(
      inspect.r3BadQueryCards.inlineBtns.map((b) => b.url),
      [
        "https://example.feishu.cn/docx/ReviewBadPct",
        "https://example.feishu.cn/docx/ReviewBadSemi",
        "https://example.feishu.cn/docx/ReviewBadFrag",
      ],
      `valid inline links must keep read buttons: ${JSON.stringify(inspect.r3BadQueryCards)}`,
    );

    // 11. R3 P1-3: #%41bc deduplicates with #Abc and #%53ame deduplicates with #Same while ?sheet=Same stays independent
    assert.equal(inspect.r3EncodedFrag.cardBtns.length, 2);
    assert.deepEqual(
      inspect.r3EncodedFrag.inlineBtns.map((b) => b.url),
      ["https://example.feishu.cn/sheets/ReviewFragSame?sheet=Same"],
      `equivalent encoded fragments must deduplicate while ?sheet=Same stays separate: ${JSON.stringify(inspect.r3EncodedFrag)}`,
    );

    // Clicking the bottom card's book-open button still opens the Feishu reader cleanly
    await page.locator('[data-msg-id="msg-post-at-card"] .lk-read-card-button').click();
    await page.locator("#lark-artifact-reader .lk-doc").waitFor();
    const reqs = await page.evaluate(() => window.__larkReadRequests || []);
    assert.equal(reqs.length, 1);
    assert.equal(reqs[0].url, "https://example.feishu.cn/docx/DocTimeout01");

    assert.equal(inspect.overflow, 0, `horizontal overflow detected: ${inspect.overflow}`);
    assert.deepEqual(errors, []);
  });
}
