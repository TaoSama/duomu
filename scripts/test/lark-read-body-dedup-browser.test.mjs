// Real-browser regression tests for Feishu inline document hyperlinks opening
// the Duomu reader directly without injected "阅读正文" / "Read" pills across
// desktop (1440px) and phone (390px), dark/light themes, zh/en locales, and
// Chromium + WebKit (when DUOMU_TEST_WEBKIT=1). All fixture data is synthetic.
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");
const pw = createRequire(import.meta.url)(playwright);
const evidence = process.env.DUOMU_LARK_READ_EVIDENCE || "";
const evidenceTag = process.env.DUOMU_LARK_READ_TAG || "after";
const ENGINES = process.env.DUOMU_TEST_WEBKIT === "1" ? ["chromium", "webkit"] : ["chromium"];

function webkitLaunchOptions() {
  const execPath = pw.webkit.executablePath();
  if (process.platform === "linux" && process.env.LD_LIBRARY_PATH) {
    const wpeDir = join(dirname(execPath), "minibrowser-wpe");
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

const browsers = {};
before(async () => {
  for (const engine of ENGINES) {
    browsers[engine] = await pw[engine].launch(engine === "webkit" ? webkitLaunchOptions() : {});
  }
});
after(async () => {
  for (const b of Object.values(browsers)) await b?.close();
});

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
    // 12. Bot card ("云文档助手" permission + change notification): inline doc links mid-sentence
    //     + card action buttons ("查看变更详情" external link, "取消关注" callback button) + unreadable bitable link
    {
      ...base,
      id: "msg-bot-card",
      sender: "cli_cloud_doc",
      sender_name: en ? "Cloud Docs Bot" : "云文档助手",
      at: at(0),
      text: en ? "Doc updated" : "文档内容变更提醒",
      view: {
        kind: "card",
        tone: "indigo",
        title: en ? "Document Updated" : "文档内容变更提醒",
        nodes: [
          {
            kind: "paragraph",
            children: [
              { kind: "mention", text: en ? "Alex" : "李志侠" },
              { kind: "text", text: en ? " edited " : " 编辑了文档 " },
              { kind: "link", url: "https://example.feishu.cn/docx/BotDocInline01", text: en ? "Feature Checklist" : "手机助手 x MoA 合版功能全集" },
              { kind: "text", text: en ? " and referenced " : "，并引用了 " },
              { kind: "link", url: "https://example.feishu.cn/base/BitableExternal01", text: en ? "Tracker Base" : "多维表格排期" },
              { kind: "text", text: en ? "." : " 的内容。" },
            ],
          },
          {
            kind: "actions",
            children: [
              { kind: "button", tone: "primary", text: en ? "View Changes" : "查看变更详情", url: "https://example.feishu.cn/docx/BotDocInline01?diff_version=42" },
              { kind: "button", text: en ? "Unfollow" : "取消关注", action: "unfollow_doc", sig: "sig_bot_1", value: "BotDocInline01" },
            ],
          },
        ],
      },
    },
  ];
}

async function installFixture(context, lang) {
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  await context.route("http://collie-test.local/demo.js", (route) => route.fulfill({
    contentType: "application/javascript",
    body: demo + `
;(() => {
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/super/lark-artifact/read") {
      window.__larkReadRequests = (window.__larkReadRequests || []);
      let req = {};
      try { req = JSON.parse(init?.body || "{}"); window.__larkReadRequests.push(req); } catch {}
      const reqUrl = req.url || "https://example.feishu.cn/docx/DocTimeout01";
      const sep = reqUrl.includes("?") ? "&" : "?";
      const isSheet = reqUrl.includes("/sheets/");
      return Response.json({
        kind: isSheet ? "sheet" : reqUrl.includes("/wiki/") ? "wiki" : "docx",
        format: isSheet ? "csv" : "xml",
        url: reqUrl,
        browser_url: reqUrl + sep + "lk_jump_to_browser=true",
        document_id: "DocPreview01",
        title: ${JSON.stringify(lang === "en" ? "Feishu Doc Reader" : "飞书文档阅读页")},
        content: isSheet ? "[row=1] A,B\\n[row=2] 1,2" : ('<title id="t1">' + ${JSON.stringify(lang === "en" ? "Feishu Doc Reader" : "飞书文档阅读页")} + '</title><p id="p1">' + reqUrl + '</p>'),
      });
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

async function openFixtureInbox(t, engine, { width, height, theme, lang, touch }) {
  const context = await browsers[engine].newContext({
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
  page.on("console", (message) => {
    if (message.type() !== "error") return;
    const text = message.text();
    if (engine === "webkit" && /Viewport argument key "interactive-widget"/.test(text)) return;
    errors.push(text);
  });
  await page.goto("http://collie-test.local/#/auto/inbox");
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await page.locator('[data-msg-id="msg-post-at-card"] .lk-read-card-button').waitFor();
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  return { page, errors };
}

for (const engine of ENGINES) {
  for (const cfg of CASES) {
    test(`[${engine}] ${cfg.name}: zero inline 阅读正文 pills, clicking doc links opens reader with Feishu entry, card buttons & modifiers stay native`, async (t) => {
      const { page, errors } = await openFixtureInbox(t, engine, cfg);
      const expectedLabel = cfg.lang === "en" ? "Read" : "阅读正文";

      if (evidence && engine === "chromium") {
        await mkdir(evidence, { recursive: true });
        await page.locator('[data-msg-id="msg-bot-card"]').scrollIntoViewIfNeeded();
        await page.screenshot({ path: join(evidence, `${cfg.name}-${evidenceTag}.png`) });
      }

      const inspect = await page.evaluate(() => {
        const readMsg = (id) => {
          const el = document.querySelector(`[data-msg-id="${id}"]`);
          const inlineBtns = [...el.querySelectorAll(".lk-read-inline")].length;
          const cardBtns = [...el.querySelectorAll(".lk-read-card-button")].map((b) => ({
            aria: b.getAttribute("aria-label"),
            url: b.dataset.larkUrl,
          }));
          return { inlineBtns, cardBtns };
        };
        const botActions = [...document.querySelectorAll('[data-msg-id="msg-bot-card"] .im-actions > *')];
        const botActionRects = botActions.map((el) => {
          const r = el.getBoundingClientRect();
          return { tag: el.tagName, text: el.textContent.trim(), top: r.top, left: r.left, right: r.right, height: r.height };
        });
        const scroller = document.querySelector("#inbox-detail .conv-msgs");
        return {
          totalInlinePills: document.querySelectorAll(".lk-read-inline").length,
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
          botCard: readMsg("msg-bot-card"),
          botActionRects,
          overflow: Math.max(
            (scroller?.scrollWidth || 0) - (scroller?.clientWidth || 0),
            document.documentElement.scrollWidth - innerWidth,
          ),
        };
      });

      if (evidence && engine === "chromium") {
        await writeFile(join(evidence, `${cfg.name}-${evidenceTag}.json`), JSON.stringify({ ...inspect, errors }, null, 2) + "\n");
      }

      // 1. ZERO inline "阅读正文" / "Read" pills anywhere across all message types
      assert.equal(inspect.totalInlinePills, 0, `no .lk-read-inline pills may render anywhere: ${JSON.stringify(inspect)}`);

      // 2. Bot card action row keeps only the 2 original buttons side by side with no gap or injected pill
      assert.equal(inspect.botActionRects.length, 2);
      assert.equal(inspect.botActionRects[0].tag, "A");
      assert.equal(inspect.botActionRects[1].tag, "BUTTON");
      assert.ok(Math.abs(inspect.botActionRects[0].top - inspect.botActionRects[1].top) <= 2,
        `bot card buttons should stay on one row: ${JSON.stringify(inspect.botActionRects)}`);

      // 3. Standalone readable link-cards keep their compact book-open button; unreadable cards do not
      assert.equal(inspect.postAtCard.cardBtns.length, 1);
      assert.equal(inspect.postAtCard.cardBtns[0].aria, expectedLabel);
      assert.equal(inspect.portUnreadableCard.cardBtns.length, 0);
      assert.equal(inspect.r3BadQueryCards.cardBtns.length, 0);

      // 4. Clicking inline doc links across bot card, rich post, and plain-text URL opens the Duomu reader
      //    and the reader exposes an entry to open the original Feishu document.
      const clickTargets = [
        ['[data-msg-id="msg-bot-card"] .im-body a[href*="BotDocInline01"]', "https://example.feishu.cn/docx/BotDocInline01"],
        ['[data-msg-id="msg-mixed-docs"] a.im-rich-link[href*="WikiMixedOnly03"]', "https://example.feishu.cn/wiki/WikiMixedOnly03"],
        ['[data-msg-id="msg-plain-url"] a.url[href*="DocTimeout01"]', "https://example.feishu.cn/docx/DocTimeout01"],
        ['[data-msg-id="msg-sublocation-diff"] a.im-rich-link[href*="sheet=B"]', "https://example.feishu.cn/sheets/ReviewSheetA?sheet=B"],
      ];
      for (const [sel, expectedUrl] of clickTargets) {
        const prevCount = await page.evaluate(() => (window.__larkReadRequests || []).length);
        const loc = page.locator(sel).first();
        await loc.scrollIntoViewIfNeeded();
        await loc.click();
        await page.waitForFunction((n) => (window.__larkReadRequests || []).length > n, prevCount);
        await page.locator("#lark-artifact-reader .lk-doc, #lark-artifact-reader .lk-sheet").waitFor();
        const state = await page.evaluate(() => {
          const reqs = window.__larkReadRequests || [];
          const wide = document.querySelector("#fv-wide");
          const appBtn = document.querySelector("#lark-artifact-reader [data-lk-app]");
          return {
            lastUrl: reqs.at(-1)?.url || "",
            wideHref: wide?.getAttribute("href") || "",
            wideHidden: !!wide?.hidden,
            hasAppBtn: !!appBtn,
          };
        });
        assert.equal(state.lastUrl, expectedUrl);
        assert.equal(state.wideHidden, false, "reader header must expose open-in-browser Feishu link");
        assert.ok(state.wideHref.includes("lk_jump_to_browser=true"), `unexpected #fv-wide href: ${state.wideHref}`);
        assert.equal(state.hasAppBtn, true, "reader footer must keep open-in-Feishu-app button");
        await page.locator(".fv-head [data-fv-close]:visible").first().click();
        await page.waitForFunction(() => !document.getElementById("app").classList.contains("has-file"));
      }

      // 5. Native fallback checks (without navigating away): bot card "查看变更详情" button, unreadable bitable link,
      //    Ctrl/Meta/middle-click on readable link, and disabled larkx must NOT be prevented by the reader handler.
      const nativeCheck = await page.evaluate(() => {
        const probe = (selector, init = {}) => {
          const el = document.querySelector(selector);
          const ev = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, ...init });
          let preventedBeforeBubble = false;
          // Stop native navigation only in bubble phase so we measure whether the capture-phase reader hijacked it.
          // Always remove the listener in finally in case app-link-new-tab.js stopped propagation on window capture.
          const stopNav = (e) => { preventedBeforeBubble = e.defaultPrevented; e.preventDefault(); };
          el.addEventListener("click", stopNav);
          try {
            el.dispatchEvent(ev);
            return preventedBeforeBubble;
          } finally {
            el.removeEventListener("click", stopNav);
          }
        };
        const beforeReads = (window.__larkReadRequests || []).length;
        const actionBtnHijacked = probe('[data-msg-id="msg-bot-card"] a.im-action');
        const bitableHijacked = probe('[data-msg-id="msg-bot-card"] a[href*="BitableExternal01"]');
        const ctrlHijacked = probe('[data-msg-id="msg-bot-card"] .im-body a[href*="BotDocInline01"]', { ctrlKey: true });
        const metaHijacked = probe('[data-msg-id="msg-bot-card"] .im-body a[href*="BotDocInline01"]', { metaKey: true });
        const middleHijacked = probe('[data-msg-id="msg-bot-card"] .im-body a[href*="BotDocInline01"]', { button: 1 });
        window.duomuLarkReader.setInlineEnabled(false);
        const disabledHijacked = probe('[data-msg-id="msg-bot-card"] .im-body a[href*="BotDocInline01"]');
        window.duomuLarkReader.setInlineEnabled(true);
        const afterReads = (window.__larkReadRequests || []).length;
        return { actionBtnHijacked, bitableHijacked, ctrlHijacked, metaHijacked, middleHijacked, disabledHijacked, addedReads: afterReads - beforeReads };
      });
      assert.deepEqual(nativeCheck, {
        actionBtnHijacked: false,
        bitableHijacked: false,
        ctrlHijacked: false,
        metaHijacked: false,
        middleHijacked: false,
        disabledHijacked: false,
        addedReads: 0,
      });

      // 6. Standalone card's book-open button still opens the Feishu reader cleanly
      const beforeCardClick = await page.evaluate(() => (window.__larkReadRequests || []).length);
      await page.locator('[data-msg-id="msg-post-at-card"] .lk-read-card-button').scrollIntoViewIfNeeded();
      await page.locator('[data-msg-id="msg-post-at-card"] .lk-read-card-button').click();
      await page.waitForFunction((n) => (window.__larkReadRequests || []).length > n, beforeCardClick);
      await page.locator("#lark-artifact-reader .lk-doc").waitFor();
      const cardUrl = await page.evaluate(() => (window.__larkReadRequests || []).at(-1)?.url || "");
      assert.equal(cardUrl, "https://example.feishu.cn/docx/DocTimeout01");

      assert.equal(inspect.overflow, 0, `horizontal overflow detected: ${inspect.overflow}`);
      assert.deepEqual(errors, []);
    });
  }
}
