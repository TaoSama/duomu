import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, existsSync } from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (file) => readFileSync(path.join(ROOT, "web", file), "utf8");

function createMockCanvas() {
  const ops = [];
  const ctx = {
    font: "",
    fillStyle: "",
    strokeStyle: "",
    lineWidth: 1,
    textAlign: "left",
    textBaseline: "alphabetic",
    save() { ops.push(["save"]); },
    restore() { ops.push(["restore"]); },
    scale(x, y) { ops.push(["scale", x, y]); },
    translate(x, y) { ops.push(["translate", x, y]); },
    beginPath() {},
    closePath() {},
    moveTo() {},
    lineTo() {},
    arc() {},
    arcTo() {},
    clip() { ops.push(["clip"]); },
    fill() { ops.push(["fill", this.fillStyle]); },
    stroke() { ops.push(["stroke", this.strokeStyle]); },
    strokeRect(x, y, w, h) { ops.push(["strokeRect", x, y, w, h, this.strokeStyle]); },
    fillRect(x, y, w, h) { ops.push(["fillRect", x, y, w, h, this.fillStyle]); },
    fillText(text, x, y) { ops.push(["fillText", String(text), x, y, this.fillStyle]); },
    drawImage() { ops.push(["drawImage"]); },
    measureText(str) {
      const s = String(str ?? "");
      let w = 0;
      for (const ch of s) w += /[\u3000-\u9fff\uf900-\ufaff\uff00-\uffef]/.test(ch) ? 13 : 7.5;
      return { width: w };
    },
  };
  return {
    width: 0,
    height: 0,
    _ops: ops,
    getContext: () => ctx,
    toBlob(cb) { cb(new Blob([new Uint8Array([137, 80, 78, 71])], { type: "image/png" })); },
    toDataURL: () => "data:image/png;base64,iVBORw0KGgo=",
  };
}

function loadShareCard({ lang = "zh", skin = "default", theme = "light", isSecureContext = true, clipboard = null } = {}) {
  const htmlEl = { lang: lang === "en" ? "en" : "zh-CN", dataset: { theme, ...(skin !== "default" ? { skin } : {}) } };
  const doc = {
    documentElement: htmlEl,
    body: null,
    querySelector: () => null,
    querySelectorAll: () => [],
    createElement: (tag) => (tag === "canvas" ? createMockCanvas() : { style: {}, setAttribute() {}, click() {}, remove() {} }),
  };
  const ctx = {
    window: null,
    globalThis: null,
    document: doc,
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"], userAgent: "TestAgent", clipboard },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    Intl,
    URL: { createObjectURL: () => "blob:mock-png", revokeObjectURL() {} },
    Blob,
    Uint8Array,
    atob,
    AbortSignal,
    AbortController,
    isSecureContext,
    setTimeout,
    clearTimeout,
    console: { warn() {}, error() {}, debug() {} },
    addEventListener() {},
    dispatchEvent() {},
    CSS: { escape: (s) => s },
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  for (const f of ["i18n.js", "i18n-core.js", "i18n-chat.js", "i18n-share-card.js", "i18n-settings.js", "i18n-reader.js", "markdown.js", "rich-content.js", "highlight.js", "html-selection.js", "file-quotes.js", "share-card.js"]) {
    vm.runInContext(readWeb(f), ctx, { filename: f });
  }
  ctx.DuomuI18n.setLang(lang, { persist: false, notify: false });
  return { sc: ctx.duomuShareCard, T: ctx.duomuShareCard._test, ctx };
}

test("auto-sanitization masks tokens, secrets, private IPs, emails, local paths, and sensitive inline code", () => {
  const { T } = loadShareCard();
  const sample = [
    "Header: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3OCJ9.signature123456",
    "Key: sk-proj-abc1234567890xyz and ghp_0123456789abcdef0123456789",
    "Secret: api_key=super_secret_val_99",
    "Host: 192.168.1.42:8080 and 127.0.0.1:17789",
    "Mail: dev.user@example.com",
    "Unix: /home/alex/project/secret.env and ~/notes/private.md and internal/collie/hub.go",
    "Win: C:\\Users\\alex\\secrets\\token.json",
    "Branch: feat/private-billing Table: public.audit_logs Env: DATABASE_URL=postgres://x",
    "Safe version: v2.1.306 and 42ms",
  ].join("\n");

  const segs = T.splitSensitiveSegments(sample, true);
  const masked = segs.map((s) => s.text).join("");
  assert.doesNotMatch(masked, /eyJhbGci/);
  assert.doesNotMatch(masked, /sk-proj-abc/);
  assert.doesNotMatch(masked, /ghp_012345/);
  assert.doesNotMatch(masked, /super_secret_val_99/);
  assert.doesNotMatch(masked, /192\.168\.1\.42/);
  assert.doesNotMatch(masked, /127\.0\.0\.1/);
  assert.doesNotMatch(masked, /dev\.user@example\.com/);
  assert.doesNotMatch(masked, /\/home\/alex/);
  assert.doesNotMatch(masked, /~\/notes\/private\.md/);
  assert.doesNotMatch(masked, /internal\/collie\/hub\.go/);
  assert.doesNotMatch(masked, /C:\\Users\\alex/);
  assert.doesNotMatch(masked, /feat\/private-billing/);
  assert.doesNotMatch(masked, /public\.audit_logs/);
  assert.doesNotMatch(masked, /DATABASE_URL=/);
  // Benign version numbers and metrics remain intact
  assert.match(masked, /v2\.1\.306/);
  assert.match(masked, /42ms/);

  // Off mode preserves exact text
  const raw = T.splitSensitiveSegments(sample, false);
  assert.equal(raw.length, 1);
  assert.equal(raw[0].text, sample);

  // Inline code heuristics
  assert.equal(T.isSensitiveInlineCode("server.go:128"), true);
  assert.equal(T.isSensitiveInlineCode("POST /api/super/send"), true);
  assert.equal(T.isSensitiveInlineCode("sk-ant-1234567890"), true);
  assert.equal(T.isSensitiveInlineCode("Promise.all"), false);
  assert.equal(T.isSensitiveInlineCode("JSON.stringify"), false);
});

test("parseMessageBlocks supports Duomu kpi, timeline, callout, tables, code+diff, math, details, and media blocks", () => {
  const { T } = loadShareCard();
  const code48 = Array.from({ length: 48 }, (_, i) => `+line ${i + 1}`).join("\n");
  const entry = {
    id: "e99",
    role: "collie",
    at: "2026-12-08T12:00:00Z",
    text: [
      "## 验收概览",
      "",
      "```kpi",
      "耗时 | 128 ms | -18%",
      "通过率 | 100% | +2.4%",
      "```",
      "",
      "```timeline",
      "done | 构建并同步静态资源",
      "running | 校验 2x PNG 输出",
      "pending | 推送分支",
      "```",
      "",
      "> [!WARNING] 注意事项",
      "> 分享前请检查私有路径脱敏",
      "",
      "| 项目 | 状态 |",
      "| --- | --- |",
      "| 桌面 1280px | 通过 |",
      "| 手机 390px | 通过 |",
      "",
      "- [x] 自动脱敏",
      "- [ ] 手动局部打码",
      "",
      "```mermaid 架构流程",
      "graph LR",
      "  A --> B",
      "```",
      "",
      "```svg 状态徽章",
      "<svg viewBox=\"0 0 20 20\"><circle cx=\"10\" cy=\"10\" r=\"8\"/></svg>",
      "```",
      "",
      "```html card 摘要卡片",
      "<div>Summary</div>",
      "```",
      "",
      "$$E = mc^2$$",
      "",
      "<details><summary>展开详情</summary>内部细节说明</details>",
      "",
      "```diff",
      code48,
      "```",
      "",
      "[image:~/.collie/images/abc123.png]",
    ].join("\n"),
    files: [{ name: "report.md", path: "/tmp/report.md" }],
  };

  const blocks = T.parseMessageBlocks(entry, "m0");
  const types = Array.from(blocks, (b) => b.type);
  assert.deepEqual(types, [
    "heading", "kpi", "timeline", "callout", "table", "list",
    "media", "media", "media", "math", "details", "code", "image", "attach",
  ]);

  const kpi = blocks.find((b) => b.type === "kpi");
  assert.equal(kpi.items.length, 2);
  assert.equal(kpi.items[0].tone, "neg");
  assert.equal(kpi.items[1].tone, "pos");

  const tl = blocks.find((b) => b.type === "timeline");
  assert.deepEqual(Array.from(tl.items, (x) => x.state), ["done", "running", "pending"]);

  const callout = blocks.find((b) => b.type === "callout");
  assert.equal(callout.tone, "warning");
  assert.equal(callout.title, "注意事项");

  const list = blocks.find((b) => b.type === "list");
  assert.deepEqual(Array.from(list.items, (x) => x.task), ["done", "todo"]);

  const media = blocks.filter((b) => b.type === "media");
  assert.deepEqual(Array.from(media, (m) => m.mediaKind), ["mermaid", "svg", "html"]);
  assert.equal(media[0].title, "架构流程");

  const details = blocks.find((b) => b.type === "details");
  assert.equal(details.title, "展开详情");
  assert.equal(details.body, "内部细节说明");
  assert.doesNotMatch(details.body, /<\/?summary/i);

  const code = blocks.find((b) => b.type === "code");
  assert.equal(code.lines.length, T.MAX_CODE_LINES);
  assert.equal(code.omittedLines, 4);
  assert.equal(code.diff.added, 48);
});

test("adversarial auto-sanitization blocks all 16 leak vectors + adjacent forms across DOM and Canvas fillText", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const entry = {
    id: "e-adv",
    role: "collie",
    at: "2026-12-08T14:00:00Z",
    text: [
      'Paragraph: password="Canvas-Pwd-777" and password=`Bare-Pwd-111`',
      'Adjacent: {"client_secret": "json-secret-999"} token: "tok-quote-777" 密码：password="CnColon-Pwd-505" 密钥：RawCnKey909',
      'Mixed quotes: password: "Mixed\'Quote-313" and password: \'Mixed"Quote-414\'',
      'Bare auth & MAC: Authorization: raw-auth-val-808 mac aa:bb:cc:dd:ee:ff / 00-1A-2B-3C-4D-5E host root@ip-10-0-0-1',
      'Inline special: <kbd>password="Kbd-Pwd-101"</kbd> and $admin@dollar.example.com$',
      'Benign intact: react@18.2.0 pkg@latest v2.1.306 42ms',
      "",
      "```kpi",
      '凭据 | password="Kpi-Pwd-555" | ok',
      'password: "Kpi-KeyVal-556"',
      "```",
      "",
      "```timeline",
      "done | Step password='Tl-Pwd-666'",
      "```",
      "",
      "> [!NOTE] 检查",
      '> password="Quote-Pwd-404" mail root@localhost',
      "",
      "| 字段 | 值 |",
      "| --- | --- |",
      "| 密文 | password='Table-Pwd-333' |",
      "",
      "- [x] password: `List-Pwd-222`",
      "",
      "```bash",
      'export PASSWORD="CodeBlock-Pwd-999"',
      'curl -H "Authorization: raw-curl-secret-707" http://127.0.0.1:8080',
      "```",
      "",
      "```mermaid secret@title.example.com",
      "graph LR",
      "  A --> B",
      "```",
      "",
      '```mermaid password="Media-Pwd-303"',
      "graph TD",
      "  C --> D",
      "```",
      "",
      '$$x = math@example.com + password="Math-Pwd-888"$$',
      "",
      '<details><summary>pw="Detail-Pwd-444"</summary>contact root@localhost</details>',
    ].join("\n"),
  };

  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "安全脱敏回归" });
  const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: true, redactedIds: new Set() });

  const domHtml = T.buildDomCardHtml(model, pal);
  const canvas = createMockCanvas();
  T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
  const drawnText = canvas._ops.filter((op) => op[0] === "fillText").map((op) => op[1]).join("\n");

  const forbiddenSecrets = [
    "Canvas-Pwd-777",
    "Kpi-Pwd-555",
    "Kpi-KeyVal-556",
    "Tl-Pwd-666",
    "Quote-Pwd-404",
    "Table-Pwd-333",
    "List-Pwd-222",
    "Bare-Pwd-111",
    "CodeBlock-Pwd-999",
    "Kbd-Pwd-101",
    "admin@dollar.example.com",
    "secret@title.example.com",
    "Media-Pwd-303",
    "math@example.com",
    "Math-Pwd-888",
    "Detail-Pwd-444",
    "root@localhost",
    "json-secret-999",
    "tok-quote-777",
    "CnColon-Pwd-505",
    "RawCnKey909",
    "Mixed'Quote-313",
    'Mixed"Quote-414',
    "raw-auth-val-808",
    "raw-curl-secret-707",
    "aa:bb:cc:dd:ee:ff",
    "00-1A-2B-3C-4D-5E",
    "root@ip-10-0-0-1",
    "<summary>",
    "</summary>",
  ];

  for (const secret of forbiddenSecrets) {
    assert.equal(domHtml.includes(secret), false, `DOM HTML leaked: ${secret}`);
    assert.equal(drawnText.includes(secret), false, `Canvas fillText leaked: ${secret}`);
  }

  // Benign developer tokens stay readable
  for (const benign of ["react@18.2.0", "pkg@latest", "v2.1.306", "42ms"]) {
    assert.equal(domHtml.includes(benign), true, `DOM HTML over-masked benign token: ${benign}`);
    assert.equal(drawnText.includes(benign), true, `Canvas fillText over-masked benign token: ${benign}`);
  }
});

test("r3 P0-1..4 regressions: SVG sanitization, Markdown/wiki link values, split table cells, and adjacent regex formats", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });

  // P0-1: SVG text/tspan/entity/attribute/comment sanitization + A/B identical output + sanitize=false intact
  const svgA = '<svg xmlns="http://www.w3.org/2000/svg" width="800" height="120" viewBox="0 0 800 120"><!-- password="Comment-Secret-A" --><title>root@localhost</title><rect width="800" height="120" fill="white"/><text x="24" y="72" aria-label="token: Attr-Secret-A">password="Svg-Media-Secret-A-979"</text></svg>';
  const svgB = '<svg xmlns="http://www.w3.org/2000/svg" width="800" height="120" viewBox="0 0 800 120"><!-- password="Comment-Secret-B" --><title>admin@host</title><rect width="800" height="120" fill="white"/><text x="24" y="72" aria-label="token: Attr-Secret-B">password="Svg-Media-Secret-B-535"</text></svg>';
  const urlSanA = T.svgSourceToDataUrl(svgA, true);
  const urlSanB = T.svgSourceToDataUrl(svgB, true);
  const urlRawA = T.svgSourceToDataUrl(svgA, false);
  assert.ok(urlSanA && urlSanB && urlRawA);
  assert.equal(urlSanA, urlSanB, "Sanitized SVG data URLs for different secrets must be byte-identical");
  assert.notEqual(urlSanA, urlRawA, "sanitize=true must differ from sanitize=false for secret-bearing SVG");
  const decodedSanA = decodeURIComponent(urlSanA);
  assert.doesNotMatch(decodedSanA, /Svg-Media-Secret-A-979|Comment-Secret-A|Attr-Secret-A|root@localhost/);
  assert.match(decodedSanA, /•••/);
  assert.match(decodeURIComponent(urlRawA), /Svg-Media-Secret-A-979/);

  // Cross-<tspan> split secret & XML entities inside SVG
  const svgSplitA = '<svg viewBox="0 0 400 80"><text><tspan>password=</tspan><tspan>&quot;Tspan-Secret-A&quot;</tspan></text></svg>';
  const svgSplitB = '<svg viewBox="0 0 400 80"><text><tspan>password=</tspan><tspan>&quot;Tspan-Secret-B&quot;</tspan></text></svg>';
  const sanSplitA = T.sanitizeSvgMarkup(svgSplitA);
  const sanSplitB = T.sanitizeSvgMarkup(svgSplitB);
  assert.equal(sanSplitA, sanSplitB);
  assert.doesNotMatch(sanSplitA, /Tspan-Secret/);

  // Embedded raster <image> inside SVG falls back to empty (placeholder) when sanitize=true
  const svgWithImg = '<svg viewBox="0 0 100 100"><image href="data:image/png;base64,AAAA" width="100" height="100"/></svg>';
  assert.equal(T.sanitizeSvgMarkup(svgWithImg), "");

  // Benign SVG stays intact under sanitize=true
  const svgBenign = '<svg viewBox="0 0 240 60"><rect width="240" height="60"/><text>Duomu Local Vector OK</text></svg>';
  assert.match(T.sanitizeSvgMarkup(svgBenign), /Duomu Local Vector OK/);

  // P0-2, P0-3, P0-4 end-to-end A/B non-interference across DOM HTML & Canvas fillText
  const buildText = (v) => [
    `password: [${v.mdLink}](https://example.com)`,
    `token: [[${v.wikiLink}|https://example.com]]`,
    `URL: https://admin:${v.urlPass}@api.example.com/v1?key=${v.urlKey}&sig=${v.urlSig}`,
    `Fullwidth eq: password＝${v.fwEq}`,
    `Chinese bare: 密码：${v.cnVal}`,
    `Short email: contact ${v.shortEmail}`,
    `Dotted MAC: mac ${v.dotMac}`,
    `Spaced key: API Key: ${v.spacedKey}`,
    `Bold value: password: **${v.boldVal}**`,
    "Negative controls: **普通加粗正文** · 查看 [发布文档](https://example.com/docs) · 参考 [[设计规范|https://example.com/spec]] · react@18.2.0 · collie@v1.4.0",
    "",
    "| 字段 | 值 | 状态 |",
    "| --- | --- | --- |",
    `| password | ${v.tblSplit} | 已保护 |`,
    `| **API Key** | ${v.tblBoldKey} | 已保护 |`,
    `| 密码 | ${v.tblCnKey} | 已保护 |`,
    "| 常规字段 | 普通表值 | 正常 |",
    "",
    "| 服务 | Password | 备注 |",
    "| --- | --- | --- |",
    `| gateway | ${v.tblColVal} | 运行中 |`,
  ].join("\n");

  const secretsA = {
    mdLink: "Link-Value-Secret-717",
    wikiLink: "Wiki-Value-Secret-818",
    urlPass: "UrlPass-A-101",
    urlKey: "UrlKey-A-202",
    urlSig: "UrlSig-A-303",
    fwEq: "Fullwidth-Eq-333",
    cnVal: "中文口令机密909",
    shortEmail: "root@a",
    dotMac: "aabb.ccdd.eeff",
    spacedKey: "Spaced-Key-Secret-222",
    boldVal: "Bold-Value-919",
    tblSplit: "Table-Raw-Split-787",
    tblBoldKey: "Table-Bold-ApiKey-404",
    tblCnKey: "表格中文秘密606",
    tblColVal: "Table-ColHeader-Pwd-808",
  };
  const secretsB = {
    mdLink: "Other-Link-Value-68021",
    wikiLink: "Other-Wiki-Value-59012",
    urlPass: "UrlPass-B-999",
    urlKey: "UrlKey-B-888",
    urlSig: "UrlSig-B-777",
    fwEq: "Other-Fullwidth-74021",
    cnVal: "不同秘密甲765",
    shortEmail: "zz9@b",
    dotMac: "1122.3344.5566",
    spacedKey: "Other-Spaced-Key-991",
    boldVal: "Other-Bold-Value-42017",
    tblSplit: "Other-Table-Raw-63019",
    tblBoldKey: "Other-Bold-ApiKey-555",
    tblCnKey: "另一表格秘密123",
    tblColVal: "Other-ColHeader-Pwd-999",
  };

  const renderPair = (sec) => {
    const entry = { id: "e-r3", role: "collie", at: "2026-12-08T15:00:00Z", text: buildText(sec) };
    const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "r3 回归" });
    const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });
    const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: true, redactedIds: new Set() });
    const domHtml = T.buildDomCardHtml(model, pal);
    const canvas = createMockCanvas();
    T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
    const fillCalls = canvas._ops.filter((op) => op[0] === "fillText").map((op) => op[1]);
    return { domHtml, fillCalls, fillJoined: fillCalls.join("") };
  };

  const outA = renderPair(secretsA);
  const outB = renderPair(secretsB);

  for (const [k, secret] of Object.entries(secretsA)) {
    assert.equal(outA.domHtml.includes(secret), false, `DOM leaked A.${k}: ${secret}`);
    assert.equal(outA.fillJoined.includes(secret), false, `Canvas fillText leaked A.${k}: ${secret}`);
  }
  for (const [k, secret] of Object.entries(secretsB)) {
    assert.equal(outB.domHtml.includes(secret), false, `DOM leaked B.${k}: ${secret}`);
    assert.equal(outB.fillJoined.includes(secret), false, `Canvas fillText leaked B.${k}: ${secret}`);
  }
  assert.equal(outA.domHtml, outB.domHtml, "A/B sanitized DOM HTML must be byte-identical");
  assert.deepEqual(outA.fillCalls, outB.fillCalls, "A/B sanitized Canvas fillText sequence must be identical");

  // Negative controls must NOT be over-masked
  for (const benign of ["普通加粗正文", "发布文档", "设计规范", "普通表值", "gateway", "运行中", "react@18.2.0", "collie@v1.4.0"]) {
    assert.equal(outA.domHtml.includes(benign), true, `DOM over-masked benign text: ${benign}`);
    assert.equal(outA.fillJoined.includes(benign), true, `Canvas over-masked benign text: ${benign}`);
  }
});

test("click-to-redact toggles state and performs true pixel masking on Canvas 2D output", () => {
  const { T } = loadShareCard();
  const entries = [
    { id: "e1", role: "user", at: "2026-12-08T12:00:00Z", text: "帮我总结一下进展" },
    { id: "e2", role: "collie", at: "2026-12-08T12:01:00Z", text: "第一段公开摘要\n\n第二段机密内部细节" },
  ];
  const bundle = T.resolveContextBundle({ target: entries[1], entries, topic: "测试话题" });
  assert.deepEqual(Array.from(bundle.withQIds), ["e1", "e2"]);

  const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });
  const unredactedModel = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: false, redactedIds: new Set() });
  const targetRid = unredactedModel.messages[0].blocks[1].rid;

  const canvasPlain = createMockCanvas();
  T.renderShareCanvas(unredactedModel, pal, { createCanvas: () => canvasPlain });
  const plainTexts = canvasPlain._ops.filter((op) => op[0] === "fillText").map((op) => op[1]).join("");
  assert.match(plainTexts, /第二段机密内部细节/);

  // Toggle redaction on block 2
  const redactedSet = new Set([targetRid]);
  const redactedModel = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: false, redactedIds: redactedSet });
  const domHtml = T.buildDomCardHtml(redactedModel, pal);
  assert.match(domHtml, new RegExp(`data-rid="${targetRid}"[^>]*aria-pressed="true"`));
  assert.match(domHtml, /is-redacted/);

  const canvasMasked = createMockCanvas();
  const rendered = T.renderShareCanvas(redactedModel, pal, { createCanvas: () => canvasMasked });
  const maskedTexts = canvasMasked._ops.filter((op) => op[0] === "fillText").map((op) => op[1]).join("");
  assert.doesNotMatch(maskedTexts, /第二段机密内部细节/);
  assert.match(maskedTexts, /REDACTED/);
  assert.equal(rendered.scale, 2);
  assert.equal(rendered.width, (T.CARD_W + T.STAGE_PAD * 2) * 2);
});

test("supports all 4 Duomu skins x light/dark, bilingual labels, scale clamp, SVG safety, and HTTP clipboard fallback", async () => {
  for (const skin of ["default", "codex", "linear", "kami"]) {
    for (const theme of ["light", "dark"]) {
      const { T } = loadShareCard({ lang: "zh", skin, theme });
      const app = T.getActiveAppearance();
      assert.equal(app.skin, skin);
      assert.equal(app.theme, theme);
      const pal = T.resolvePalette(app);
      assert.ok(pal.bg && pal.fg && pal.accent && pal.redactBg);
      assert.match(T.buildFilename(app), new RegExp(`^duomu-share-\\d{8}-\\d{4}-${skin}-${theme}\\.png$`));
    }
  }

  const en = loadShareCard({ lang: "en", skin: "kami", theme: "dark" });
  assert.equal(en.ctx.DuomuI18n.t("shareCard.layoutPage"), "Print page");

  // Safari 16M pixel area clamp
  assert.equal(en.T.pickSafeScale(648, 1000, 2), 2);
  assert.ok(en.T.pickSafeScale(648, 12000, 2) < 2);
  assert.ok(en.T.pickSafeScale(648, 20000, 2) >= 1);

  // Safe SVG check
  assert.equal(en.T.isSafeSvgMarkup('<svg viewBox="0 0 10 10"><rect width="10" height="10"/></svg>'), true);
  assert.equal(en.T.isSafeSvgMarkup('<svg><script>alert(1)</script></svg>'), false);
  assert.equal(en.T.isSafeSvgMarkup('<svg><foreignObject><div>hi</div></foreignObject></svg>'), false);
  assert.equal(en.T.isSafeSvgMarkup('<svg><image href="https://evil.example/a.png"/></svg>'), false);

  // HTTP non-secure context clipboard fallback does not throw and notifies user
  const httpEnv = loadShareCard({ lang: "zh", isSecureContext: false });
  const toasts = [];
  httpEnv.sc.init({ toast: (m, k) => toasts.push([m, k]) });
  const fakeModal = { open: true, querySelector: () => null, querySelectorAll: () => [], addEventListener() {}, close() {} };
  httpEnv.ctx.document.querySelector = (sel) => (sel === "#share-card-modal" ? fakeModal : null);
  const entry = { id: "e1", role: "collie", at: "2026-12-08T12:00:00Z", text: "hello" };
  httpEnv.T.state.bundle = httpEnv.T.resolveContextBundle({ target: entry, entries: [entry] });
  const ok = await httpEnv.sc.copyImage();
  assert.equal(ok, false);
  assert.equal(httpEnv.T.state.pngNoticeKind, "http");
  assert.equal(toasts.length, 1);
  assert.match(toasts[0][0], /HTTP/);
});

test("entry button renders only on Duomu replies, avoids PWA share collisions, and stays synced with SW + demo + design tokens", () => {
  const actionsSrc = readWeb("app-file-feedback-message-actions.js");
  const msgActsSection = actionsSrc.slice(actionsSrc.indexOf("const msgActs ="), actionsSrc.indexOf("const mineActs ="));
  const mineActsSection = actionsSrc.slice(actionsSrc.indexOf("const mineActs ="), actionsSrc.indexOf("const quoteLine ="));
  assert.match(msgActsSection, /shareCardAct\(e\)/);
  assert.doesNotMatch(mineActsSection, /shareCardAct|data-share-card/);

  // Zero hardcoded color literals in share-card.css & exact mobile breakpoint + 44px touch targets
  const css = readWeb("share-card.css");
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b/, "share-card.css must use design tokens instead of hex literals");
  assert.doesNotMatch(css, /\brgba?\s*\(/i, "share-card.css must use design tokens instead of rgb/rgba literals");
  assert.match(css, /@media\s*\(max-width:\s*760px\),\s*\(max-height:\s*500px\)\s*and\s*\(pointer:\s*coarse\)/);
  assert.match(css, /min-height:\s*44px/);

  // Share-card assets are lazy-loaded on first use, so they stay out of index.html.
  const indexHtml = readWeb("index.html");
  assert.doesNotMatch(indexHtml, /<link[^>]+href="\/share-card\.css"/);
  assert.doesNotMatch(indexHtml, /<script[^>]+src="\/i18n-share-card\.js"/);
  assert.doesNotMatch(indexHtml, /<script[^>]+src="\/share-card\.js"/);

  // The click entry point awaits the lazy loader instead of touching a global directly.
  const feedbackSrc = readWeb("app-file-feedback-message-actions.js");
  assert.match(feedbackSrc, /function ensureShareCardLoaded\(\)/);
  assert.match(feedbackSrc, /loadShareAsset\("link", "share-card\.css"\)/);
  assert.match(feedbackSrc, /loadShareAsset\("script", "i18n-share-card\.js"\)/);
  assert.match(feedbackSrc, /loadShareAsset\("script", "share-card\.js"\)/);
  assert.match(feedbackSrc, /await ensureShareCardLoaded\(\)/);
  // Relative names resolve against document.baseURI so sub-path demos work.
  assert.match(feedbackSrc, /new URL\(name, document\.baseURI\)/);
  // The lazy dictionary re-translates the DOM once its keys arrive.
  assert.match(feedbackSrc, /DuomuI18n\?\.applyDOM/);

  // Lazy assets stay in the service-worker precache via the deferred shell list.
  const serverWeb = readFileSync(path.join(ROOT, "internal/duomu/server_web.go"), "utf8");
  assert.match(serverWeb, /"\/share-card\.css"/);
  assert.match(serverWeb, /"\/i18n-share-card\.js"/);
  assert.match(serverWeb, /"\/share-card\.js"/);

  // Demo assets synced
  assert.equal(existsSync(path.join(ROOT, "docs/demo/share-card.css")), true);
  assert.equal(existsSync(path.join(ROOT, "docs/demo/share-card.js")), true);

  // No collision with PWA Share Target (web/share.js)
  const dialogs = readWeb("shell-dialogs.js");
  assert.match(dialogs, /id="share-sheet"/);
  assert.match(dialogs, /id="share-card-modal"/);
  assert.doesNotMatch(dialogs.slice(dialogs.indexOf('id="share-card-modal"')), /data-share="/);
});

test("redaction block ids stay bound to the same entry when switching context modes", () => {
  const { T } = loadShareCard();
  const question = {
    id: "e-q1",
    role: "user",
    at: "2026-12-09T10:00:00Z",
    text: "第一段提问内容\n\n第二段提问内容",
  };
  const reply = {
    id: "e-r1",
    role: "collie",
    at: "2026-12-09T10:01:00Z",
    re: { entry: "e-q1" },
    text: [
      "```go",
      "func secret() string { return \"top-secret-value\" }",
      "```",
      "",
      "这是回复的说明段落。",
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: reply, entries: [question, reply], topic: "打码稳定性" });
  const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });

  // Reply-only: the reply is the only message and would be positional m0.
  const replyModel = T.buildRenderModel(bundle, { contextMode: "reply-only", redactedIds: new Set() });
  assert.equal(replyModel.messages.length, 1);
  const replyBlocks = replyModel.messages[0].blocks;
  assert.equal(replyBlocks[0].rid, "e-r1-b0", "block rid must use the stable entry id, not a positional index");
  assert.ok(replyBlocks.every((b) => b.rid.startsWith("e-r1-")));
  // Code-line sub-rids inherit the same stable prefix.
  const codeLineRid = replyBlocks[0].lines[0].rid;
  assert.equal(codeLineRid, "e-r1-b0-ln0");
  // A directly rendered paragraph block carries its own stable rid.
  const paraBlock = replyBlocks.find((b) => b.rid === "e-r1-b1");
  assert.ok(paraBlock, "fixture must include a paragraph block after the fenced code");

  // Mask the reply paragraph, then switch to with-question mode.
  const redactedIds = new Set([paraBlock.rid]);
  const withQModel = T.buildRenderModel(bundle, { contextMode: "with-q", redactedIds });
  assert.equal(withQModel.messages.length, 2);
  const [qMsg, rMsg] = withQModel.messages;
  assert.equal(qMsg.id, "e-q1");
  assert.equal(rMsg.id, "e-r1");
  assert.ok(qMsg.blocks.every((b) => b.rid.startsWith("e-q1-")));
  assert.ok(rMsg.blocks.every((b) => b.rid.startsWith("e-r1-")));
  assert.ok(rMsg.blocks.some((b) => b.rid === paraBlock.rid), "the masked block must keep its id after the mode switch");
  assert.ok(rMsg.blocks[0].lines.some((ln) => ln.rid === codeLineRid), "code-line rids must stay stable across modes");
  assert.ok(qMsg.blocks.every((b) => !redactedIds.has(b.rid)), "the mask must never move onto the question");

  // The DOM card must redact the reply paragraph and nothing from the question.
  const html = T.buildDomCardHtml(withQModel, pal);
  const blockTag = (rid) => {
    const at = html.indexOf(`data-rid="${rid}"`);
    assert.notEqual(at, -1, `block ${rid} must render`);
    return html.slice(html.lastIndexOf("<", at), at);
  };
  assert.match(blockTag(paraBlock.rid), /is-redacted/);
  for (const b of qMsg.blocks) assert.doesNotMatch(blockTag(b.rid), /is-redacted/);

  // Multi-select mode keeps the same stable ids as well.
  const multiModel = T.buildRenderModel(bundle, {
    contextMode: "multi",
    multiSelectedIds: new Set(["e-q1", "e-r1"]),
    redactedIds,
  });
  assert.ok(multiModel.messages.flatMap((m) => m.blocks).some((b) => b.rid === paraBlock.rid && redactedIds.has(b.rid)));
});

test("single-block models select exact rich blocks, read full code, and choose smart widths", () => {
  const { T } = loadShareCard();
  const code = Array.from({ length: 130 }, (_, i) => i === 0
    ? "const deliberatelyLongLine = \"" + "x".repeat(80) + "\";"
    : `line ${i + 1}`).join("\n");
  const entry = {
    id: "e-blocks", role: "collie", at: "2026-12-09T12:00:00Z",
    text: [
      "Opening paragraph", "",
      "```mermaid Release flow", "flowchart LR", "A --> B", "```", "",
      "| A | B | C | D | E |", "| --- | --- | --- | --- | --- |",
      "| 1 | 2 | 3 | 4 | 5 |", "| 6 | 7 | 8 | 9 | 10 |", "",
      "```go retry.go", code, "```", "",
      "Closing paragraph",
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "发布产物" });
  const mermaid = T.findSingleBlock(bundle, { kind: "mermaid", index: 0 });
  const table = T.findSingleBlock(bundle, { kind: "table", index: 0 });
  const codeBlock = T.findSingleBlock(bundle, { kind: "code", index: 0 });
  assert.equal(mermaid.title, "Release flow");
  assert.equal(table.rows.length, 2);
  assert.equal(codeBlock.lines.length, T.MAX_BLOCK_CODE_LINES);
  assert.equal(codeBlock.omittedLines, 10);
  assert.equal(T.defaultBlockWidth(mermaid, { width: 640, height: 200 }), 760);
  assert.equal(T.defaultBlockWidth(mermaid, { width: 500, height: 800 }), 600);
  assert.equal(T.defaultBlockWidth(table, {}), 760);
  assert.equal(T.defaultBlockWidth({ type: "table", headers: Array(6).fill("x") }, {}), 920);
  assert.equal(T.defaultBlockWidth({ type: "table", headers: Array(3).fill("x") }, {}), 600);
  assert.equal(T.defaultBlockWidth(codeBlock, {}), 760);

  const model = T.buildRenderModel(bundle, {
    scopeMode: "block", block: { kind: "table", index: 0, title: "发布产物" },
    cardWidth: T.defaultBlockWidth(table, {}), redactedIds: new Set(), deletedIds: new Set(),
  });
  assert.equal(model.scopeMode, "block");
  assert.equal(model.cardWidth, 760);
  assert.equal(model.messages.length, 1);
  assert.equal(model.messages[0].blocks.length, 1);
  assert.equal(model.messages[0].blocks[0].type, "table");

  const canvas = createMockCanvas();
  const layout = T.layoutCardCanvas(canvas.getContext("2d"), model, T.resolvePalette());
  assert.equal(layout.totalW, 808);
  assert.equal(layout.ops.some((op) => op.kind === "collie-head"), false);
  const rendered = T.renderShareCanvas(model, T.resolvePalette(), { createCanvas: () => canvas });
  assert.equal(rendered.width, 1616);
});

test("trim and redact stay independent, restore in place, and compact canvas layout", () => {
  const { T } = loadShareCard();
  const entry = {
    id: "e-trim", role: "collie", at: "2026-12-09T12:00:00Z",
    text: [
      "First paragraph", "", "Second paragraph", "",
      "| Name | Value |", "| --- | --- |", "| one | 1 |", "| two | 2 |", "",
      "```go", "first()", "second()", "third()", "```",
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "删减" });
  const full = T.buildRenderModel(bundle, { contextMode: "reply-only", redactedIds: new Set(), deletedIds: new Set() });
  const blocks = full.messages[0].blocks;
  const paragraph = blocks.find((b) => b.type === "paragraph");
  const table = blocks.find((b) => b.type === "table");
  const code = blocks.find((b) => b.type === "code");
  const pal = T.resolvePalette();
  const measure = createMockCanvas();
  const before = T.layoutCardCanvas(measure.getContext("2d"), full, pal).cardH;

  const deletedIds = new Set([paragraph.rid, table.rows[0].rid, code.lines[1].rid]);
  const redactedIds = new Set([table.rows[1].rid]);
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", deletedIds, redactedIds });
  const filtered = model.messages[0].blocks;
  assert.equal(filtered.some((b) => b.rid === paragraph.rid), false);
  assert.equal(filtered.find((b) => b.type === "table").rows.length, 1);
  assert.equal(filtered.find((b) => b.type === "code").lines.length, 2);
  const after = T.layoutCardCanvas(measure.getContext("2d"), model, pal).cardH;
  assert.ok(after < before, `deleted content must compact ${before} -> ${after}`);

  const trimModel = T.buildRenderModel(bundle, { contextMode: "reply-only", deletedIds, redactedIds, includeDeleted: true, editMode: "trim" });
  const trimHtml = T.buildDomCardHtml(trimModel, pal);
  assert.match(trimHtml, new RegExp(`data-restore-id="${paragraph.rid}"`));
  assert.match(trimHtml, new RegExp(`data-restore-id="${table.rows[0].rid}"`));
  assert.match(trimHtml, new RegExp(`data-restore-id="${code.lines[1].rid}"`));
  assert.match(trimHtml, new RegExp(`data-rid="${table.rows[1].rid}"[^>]*aria-pressed="true"`));

  const allRowsGone = T.buildRenderModel(bundle, {
    contextMode: "reply-only", redactedIds: new Set(),
    deletedIds: new Set(table.rows.map((row) => row.rid)),
  });
  assert.equal(allRowsGone.messages[0].blocks.some((b) => b.type === "table"), false);

  T.state.bundle = bundle;
  T.state.scopeMode = "block";
  T.state.block = { kind: "table", index: 0 };
  T.state.contextMode = "reply-only";
  T.state.deletedIds = new Set();
  T.state.redactedIds = new Set();
  T.toggleTrimBlock(table.rows[0].rid);
  assert.equal(T.state.deletedIds.size, 1);
  T.toggleTrimBlock(table.rows[1].rid);
  assert.equal(T.state.deletedIds.size, 1, "last visible row must be protected");
  T.toggleTrimBlock(table.rows[0].rid);
  assert.equal(T.state.deletedIds.size, 0, "clicking a removed item restores it");
});

test("trim removes the eyebrow while protecting the only remaining content block", () => {
  const { sc, T } = loadShareCard();
  const entry = {
    id: "e-one-media", role: "collie", at: "2026-12-09T12:00:00Z",
    text: ["```mermaid Solo", "flowchart LR", "A --> B", "```"].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "单块" });
  const media = T.findSingleBlock(bundle, { kind: "mermaid", index: 0 });
  const notices = [];
  sc.init({ toast: (msg) => notices.push(msg) });
  T.state.bundle = bundle;
  T.state.scopeMode = "block";
  T.state.block = { kind: "mermaid", index: 0 };
  T.state.contextMode = "reply-only";
  T.state.deletedIds = new Set();
  T.state.redactedIds = new Set();
  T.toggleTrimBlock("eyebrow");
  assert.equal(T.state.deletedIds.has("eyebrow"), true);
  assert.equal(notices.length, 0, "eyebrow is not the last content block");
  T.toggleTrimBlock(media.rid);
  assert.equal(T.state.deletedIds.has(media.rid), false, "the actual last content block stays protected");
  assert.equal(notices.length, 1);
});

test("dynamic width presets and fine slider values drive real 2x export pixels", () => {
  const { T } = loadShareCard();
  const entry = { id: "e-width", role: "collie", at: "2026-12-09T12:00:00Z", text: "short reply" };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry] });
  for (const width of [420, 600, 680, 760, 920]) {
    const model = T.buildRenderModel(bundle, { contextMode: "reply-only", cardWidth: width, redactedIds: new Set(), deletedIds: new Set() });
    const canvas = createMockCanvas();
    const rendered = T.renderShareCanvas(model, T.resolvePalette(), { createCanvas: () => canvas });
    assert.equal(model.cardWidth, width);
    assert.equal(rendered.width, (width + T.STAGE_PAD * 2) * 2);
    assert.equal(rendered.scale, 2);
  }
  assert.equal(T.normalizeCardWidth(200), 380);
  assert.equal(T.normalizeCardWidth(1200), 960);
});

test("Mermaid capture filters nested frames and invalidates stale bitmap tasks", async () => {
  const { T, ctx } = loadShareCard();
  const entry = {
    id: "e-frame", role: "collie", at: "2026-12-09T12:00:00Z",
    text: ["```mermaid Demo", "flowchart LR", "A --> B", "```"].join("\n"),
  };
  const nestedFrame = { contentWindow: {}, closest: () => ({}) };
  const frame = { contentWindow: {}, closest: () => null };
  const msgEl = {
    dataset: { id: entry.id },
    querySelectorAll(selector) { return selector.includes("iframe.rich-diagram") ? [nestedFrame, frame] : []; },
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], msgEl });
  T.state.bundle = bundle;
  T.state.mediaCache.clear();
  let calls = 0;
  ctx.duomuRichViewer = {
    async frameSVG(actual, signal) {
      calls++;
      assert.equal(actual, frame);
      assert.equal(signal.aborted, false);
      return '<svg xmlns="http://www.w3.org/2000/svg" width="640" height="200" viewBox="0 0 640 200"><text>safe diagram</text></svg>';
    },
  };
  ctx.Image = class {
    set src(value) {
      this._src = value;
      this.naturalWidth = 640;
      this.naturalHeight = 200;
      setTimeout(() => this.onload?.(), 0);
    }
    get src() { return this._src; }
  };
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: true, redactedIds: new Set(), deletedIds: new Set() });
  await T.captureMediaForModel(model);
  assert.equal(calls, 1);
  const captured = T.state.mediaCache.get("e-frame:mermaid:0:san=1");
  assert.ok(captured, "safe SVG bitmap must be cached");
  assert.equal(captured.width, 640);
  assert.match(decodeURIComponent(captured.src), /safe diagram/);

  T.state.mediaCache.clear();
  let release;
  ctx.duomuRichViewer.frameSVG = () => new Promise((resolve) => { release = resolve; });
  const stale = T.captureMediaForModel(model);
  const withoutMedia = T.buildRenderModel(bundle, {
    contextMode: "reply-only", sanitize: true, redactedIds: new Set(),
    deletedIds: new Set([model.messages[0].blocks[0].rid]),
  });
  await T.captureMediaForModel(withoutMedia);
  release('<svg xmlns="http://www.w3.org/2000/svg" width="640" height="200"><text>stale</text></svg>');
  await stale;
  assert.equal(T.state.mediaCache.size, 0, "an older capture must not overwrite a newer theme or message");
});

test("restoring trimmed media recaptures bitmaps after cache eviction", async () => {
  const { T, ctx } = loadShareCard();
  const fakeModal = { open: true, querySelector: () => null, querySelectorAll: () => [], addEventListener() {}, close() {} };
  ctx.document.querySelector = (selector) => selector === "#share-card-modal" ? fakeModal : null;
  const entry = {
    id: "e-restore-media", role: "collie", at: "2026-12-09T12:00:00Z",
    text: ["```mermaid Restore", "flowchart LR", "A --> B", "```"].join("\n"),
  };
  const nestedFrame = { contentWindow: {}, closest: () => ({}) };
  const frame = { contentWindow: {}, closest: () => null };
  const msgEl = {
    dataset: { id: entry.id },
    querySelectorAll(selector) { return selector.includes("iframe.rich-diagram") ? [nestedFrame, frame] : []; },
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], msgEl });
  const media = T.findSingleBlock(bundle, { kind: "mermaid", index: 0 });
  let calls = 0;
  ctx.duomuRichViewer = {
    async frameSVG(actual) {
      assert.equal(actual, frame);
      calls++;
      return '<svg xmlns="http://www.w3.org/2000/svg" width="640" height="200"><text>restored</text></svg>';
    },
  };
  ctx.Image = class {
    set src(value) {
      this._src = value;
      this.naturalWidth = 640;
      this.naturalHeight = 200;
      setTimeout(() => this.onload?.(), 0);
    }
    get src() { return this._src; }
  };
  T.state.bundle = bundle;
  T.state.contextMode = "reply-only";
  T.state.scopeMode = "reply";
  T.state.block = null;
  T.state.editMode = "trim";
  T.state.redactedIds = new Set();
  T.state.mediaCache.clear();
  const cacheKey = "e-restore-media:mermaid:0:san=1";
  const waitForCapture = async (expected) => {
    for (let i = 0; i < 30; i++) {
      if (calls === expected && T.state.mediaCache.has(cacheKey)) return;
      await new Promise((resolve) => setTimeout(resolve, 0));
    }
    assert.fail(`capture ${expected} did not rebuild the media cache (calls=${calls})`);
  };

  T.state.deletedIds = new Set([media.rid]);
  T.toggleTrimBlock(media.rid);
  await waitForCapture(1);

  T.state.mediaCache.clear();
  T.state.deletedIds = new Set([media.rid]);
  T.resetTrim();
  await waitForCapture(2);
  assert.match(decodeURIComponent(T.state.mediaCache.get(cacheKey).src), /restored/);
});

test("share-card tokenizeInline keeps currency dollar pairs as plain text and preserves inline math", () => {
  const { T } = loadShareCard();
  for (const line of [
    "Opus 5.5：约 $452，表里写的约 400$，高 13%",
    "Sol：约 $226，表里写的约 240$，低 6%",
  ]) {
    const tokens = JSON.parse(JSON.stringify(T.tokenizeInline(line, false)));
    assert.deepEqual(tokens, [{ kind: "text", text: line }]);
  }
  const mixed = JSON.parse(JSON.stringify(T.tokenizeInline("约 $452，**高 13%**，约 400$，公式 $x^2$、$\\alpha + \\beta$ 与 $\\text{费用} = 10$", false)));
  assert.deepEqual(mixed, [
    { kind: "text", text: "约 $452，" },
    { kind: "bold", text: "高 13%" },
    { kind: "text", text: "，约 400$，公式 " },
    { kind: "code", text: "x^2" },
    { kind: "text", text: "、" },
    { kind: "code", text: "\\alpha + \\beta" },
    { kind: "text", text: " 与 " },
    { kind: "code", text: "\\text{费用} = 10" },
  ]);
});

test("share-card fence parsing matches CommonMark for multi-backtick, indented and inline triple-backtick lines", () => {
  const { T } = loadShareCard();
  const text = [
    "First line",
    "```inline``` prose stays in the same paragraph",
    "",
    "  ````diff",
    "   EOF",
    "   ```",
    "  +- kept line",
    "  ````",
  ].join("\n");
  const blocks = JSON.parse(JSON.stringify(T.parseMessageBlocks({ role: "collie", text }, "m1")));
  assert.equal(blocks.length, 2);
  assert.equal(blocks[0].type, "paragraph");
  assert.equal(blocks[0].text, "First line ```inline``` prose stays in the same paragraph");
  assert.equal(blocks[1].type, "code");
  assert.equal(blocks[1].lang, "diff");
  assert.deepEqual(blocks[1].lines.map((l) => l.text), [" EOF", " ```", "+- kept line"]);

  const bundle = T.resolveContextBundle({
    target: {
      id: "m1",
      role: "collie",
      text: "Summary\n\n````diff\n ```\nsecret-code-line\n````\n\nDone",
    },
  });
  assert.doesNotMatch(bundle.topic, /secret-code-line/);
  assert.match(bundle.topic, /Summary \[code\] Done/);
});

test("share-card snippetOf stays self-contained when rich-content.js is not loaded", () => {
  const standalone = {
    document: { documentElement: { dataset: {} }, querySelector() { return null; } },
    navigator: {},
    setTimeout,
    clearTimeout,
    console: { warn() {}, error() {}, debug() {} },
    addEventListener() {},
    dispatchEvent() {},
    CSS: { escape: (s) => s },
  };
  standalone.window = standalone;
  standalone.globalThis = standalone;
  vm.createContext(standalone);
  for (const f of ["i18n.js", "i18n-core.js", "i18n-chat.js", "i18n-share-card.js", "i18n-settings.js", "i18n-reader.js", "share-card.js"]) {
    vm.runInContext(readWeb(f), standalone, { filename: f });
  }
  assert.equal(standalone.duomuRichContent, undefined);
  const T = standalone.duomuShareCard._test;
  const fourTick = T.resolveContextBundle({
    target: {
      id: "m1",
      role: "collie",
      text: "Intro\n\n````diff\n ```\nhidden-line\n````\n\n~~~sh\necho secret\n~~~\n\nOutro",
    },
  });
  assert.doesNotMatch(fourTick.topic, /hidden-line|secret/);
  assert.match(fourTick.topic, /Intro \[code\] \[code\] Outro/);

  const unclosed = T.resolveContextBundle({
    target: { id: "m2", role: "collie", text: "Header\n```diff\nnever-closed" },
  });
  assert.doesNotMatch(unclosed.topic, /never-closed/);
  assert.match(unclosed.topic, /Header \[code\]/);
});

test("nested share inline styles reach the canvas without exposing Markdown delimiters", () => {
  const { T } = loadShareCard();
  const text = "**1. 确认：`open_mode` 走 `route_action`？**\n\n"
    + "**2. *分支*中的 ~~旧入口~~ [`run_job`](https://example.com)？**\n\n"
    + "**`job_next` 侧需配置：**（不碰已废弃的 `entry_source`）与 *`inline`*";
  const messages = [{ role: "collie", blocks: T.parseMessageBlocks({ role: "collie", text }, "m0") }];
  const model = { messages, redactedIds: new Set() };
  const pal = T.resolvePalette();
  const layout = T.layoutCardCanvas(createMockCanvas().getContext(), model, pal);
  const pieces = layout.ops.filter((op) => op.kind === "paragraph").flatMap((op) => op.lines.flat());
  assert.doesNotMatch(pieces.map((seg) => seg.text).join(""), /[`*~]|https:/);
  assert.deepEqual(Array.from(pieces.filter((seg) => seg.kind === "code"), (seg) => seg.text),
    ["open_mode", "route_action", "run_job", "job_next", "entry_source", "inline"]);
  const html = T.buildDomCardHtml(model, pal);
  assert.match(html, /<strong><code[^>]*>job_next<\/code><\/strong>/);
  assert.match(html, /<em><code[^>]*>inline<\/code><\/em>/);
  assert.match(html, /<strong><em>分支<\/em><\/strong>/);
  assert.match(html, /<strong><del>旧入口<\/del><\/strong>/);
});

test("share cards recognize consecutive sent citations and user blockquotes", () => {
  const { T } = loadShareCard();
  const entry = { role: "user", text: [
    "[引用 1] 聊天消息 e42 · Duomu · 15:17", "> 第一行 `job_next`", "> 第二行",
    "", "[引用 2] 聊天消息 e43 · Duomu · 15:19", "> 另一个引用", "意见：继续核对",
    "", "> 普通引用", "", "回复正文",
  ].join("\n") };
  const blocks = T.parseMessageBlocks(entry, "m0");
  assert.deepEqual(Array.from(blocks, (b) => b.type), ["quote", "quote", "quote", "paragraph"]);
  assert.equal(blocks[0].title, "Duomu · 15:17");
  assert.equal(blocks[0].text, "第一行 `job_next`\n第二行");
  assert.equal(blocks[1].note, "继续核对");
  const anonymous = T.parseMessageBlocks(entry, "m0", { hideUser: true });
  assert.equal(anonymous[0].title, "");
  assert.equal(anonymous[0].text, blocks[0].text);
  const model = { messages: [{ role: "user", blocks }], redactedIds: new Set() };
  const pal = T.resolvePalette();
  const layout = T.layoutCardCanvas(createMockCanvas().getContext(), model, pal);
  assert.equal(layout.ops.find((op) => op.kind === "user-bubble").innerOps[0].kind, "user-quote");
  assert.match(T.buildDomCardHtml(model, pal), /<blockquote[^>]*>[\s\S]*Duomu · 15:17/);
});

test("share canvas keeps mixed list nesting, source numbering and task markers", () => {
  const { T } = loadShareCard();
  const text = "3. parent\n   - child\n     + [x] task\n3. sibling";
  const model = { messages: [{ role: "collie", blocks: T.parseMessageBlocks({ text }, "m0") }], redactedIds: new Set() };
  const layout = T.layoutCardCanvas(createMockCanvas().getContext(), model, T.resolvePalette());
  const items = layout.ops.filter((op) => op.kind === "list").flatMap((op) => op.items);
  assert.equal(items[0].marker, "3.");
  assert.ok(items[0].indent < items[1].indent && items[1].indent < items[2].indent);
  assert.equal(items[2].task, "done");
  assert.equal(items[3].marker, "4.");
  assert.equal(items[3].indent, items[0].indent);
});

test("share table alignment, code highlighting and code wrapping reach both outputs", () => {
  const { T } = loadShareCard();
  const long = "long_identifier_".repeat(45);
  const text = [
    "## Table and code",
    "| Left | Center | Right |",
    "| :--- | :---: | ---: |",
    "| [Readme.md](https://example.com/a(b)) | **\`" + long + "\`** | 42 |",
    "---",
    "~~~javascript",
    "const message = \"hello\";",
    "    " + long,
    "~~~",
  ].join("\n");
  const blocks = T.parseMessageBlocks({ text }, "m0");
  const model = { messages: [{ role: "collie", blocks }], redactedIds: new Set(), cardWidth: 380 };
  const pal = T.resolvePalette();
  const canvas = createMockCanvas();
  const layout = T.layoutCardCanvas(canvas.getContext(), model, pal);
  const table = layout.ops.find((op) => op.kind === "table");
  assert.deepEqual(Array.from(table.align), ["left", "center", "right"]);
  const chipLines = table.rows[0].cells[1];
  assert.ok(chipLines.length > 1);
  assert.equal(chipLines.flat().map((seg) => seg.text).join(""), long);
  assert.ok(chipLines.every((row) => row.reduce((width, seg) => width + seg.w + 2, 0) <= table.colW - table.cellPadX * 2));
  const html = T.buildDomCardHtml(model, pal);
  assert.match(html, /text-align:center/);
  assert.match(html, /Readme\.md<\/span>/);
  assert.doesNotMatch(html, /https?:/);
  assert.match(html, /<span class="hl-k">const<\/span>/);
  assert.match(html, /<span class="hl-s">&quot;hello&quot;<\/span>/);
  T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
  assert.ok(canvas._ops.some((op) => op[0] === "fillText" && op[1] === "const"), "Canvas draws highlighted code runs");
});

test("share inline delimiter matching keeps escapes, literal backticks and identifiers", () => {
  const { T } = loadShareCard();
  const input = "（**_强调_并含 \`a*b\`**） 以及 __\`snake_case\`__，***强调*** 和 a_b_c、\\*literal\\*、\`\` a\`b \`\`";
  const tokens = T.tokenizeInline(input);
  const code = tokens.filter((tok) => tok.kind === "code");
  assert.deepEqual(Array.from(code, (tok) => tok.text), ["a*b", "snake_case", "a\`b"]);
  assert.ok(code[0].styles.includes("bold") && code[1].styles.includes("bold"));
  assert.match(tokens.map((tok) => tok.text).join(""), /a_b_c、\*literal\*、a\`b$/);
});

test("share cards render an empty language fence in both outputs", async (t) => {
  const { T } = loadShareCard();
  const text = ["Before", "~~~js", "~~~", "After"].join("\n");
  const blocks = T.parseMessageBlocks({ text }, "m0");
  assert.equal(blocks.find((block) => block.type === "code").lines.length, 0);
  const model = { messages: [{ role: "collie", author: "Duomu", blocks }], redactedIds: new Set() };
  const pal = T.resolvePalette();

  await t.test("DOM keeps the language header and surrounding text", () => {
    const html = T.buildDomCardHtml(model, pal);
    assert.match(html, /Before[\s\S]*sc-code-head[^>]*><span>js<\/span>[\s\S]*After/);
  });

  await t.test("Canvas keeps the language header and surrounding text", () => {
    const canvas = createMockCanvas();
    T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
    const text = canvas._ops.filter((op) => op[0] === "fillText").map((op) => op[1]);
    assert.deepEqual(text, ["Duomu", "Before", "js", "After"]);
  });
});

test("share bold preserves literal single asterisks and nested emphasis", async (t) => {
  const { T } = loadShareCard();
  const examples = ["匹配 *.js 文件", "2*3 矩阵", "路径 assets/*.ts"];
  const text = [...examples.map((example) => "**" + example + "**"), "**a *b***", "*c **d***"].join("\n\n");
  const blocks = T.parseMessageBlocks({ text }, "m0");
  const model = { messages: [{ role: "collie", blocks }], redactedIds: new Set() };
  const pal = T.resolvePalette();

  await t.test("DOM retains the outer bold and the deliberate italic spans", () => {
    const html = T.buildDomCardHtml(model, pal);
    for (const example of examples) assert.ok(html.includes("<strong>" + example + "</strong>"), example);
    assert.match(html, /<strong><em>b<\/em><\/strong>/);
    assert.match(html, /<em><strong>d<\/strong><\/em>/);
  });

  await t.test("Canvas keeps the literal asterisks inside bold text", () => {
    const { ops } = T.layoutCardCanvas(createMockCanvas().getContext(), model, pal);
    const paragraphs = ops.filter((op) => op.kind === "paragraph").map((op) => op.lines.flat());
    for (const [index, example] of examples.entries()) {
      const segments = paragraphs[index];
      assert.equal(segments.map((segment) => segment.text).join(""), example);
      assert.ok(segments.every((segment) => segment.kind === "bold"), example);
    }
  });
});

test("share layout, surface, theme and reading font remain independent in Canvas", () => {
  const { T } = loadShareCard({ theme: "dark" });
  const target = { id: "a", role: "collie", text: "| A | B |\n|---|---|\n| x | y |" };
  const user = { id: "q", role: "user", text: "A question" };
  const bundle = T.resolveContextBundle({ target, entries: [user, target] });
  const model = T.buildRenderModel(bundle, { cardWidth: 600 });
  const app = T.getActiveAppearance();
  const page = T.resolvePalette(app, { layout: "page", tone: "light", pageSurface: "cream", pageFont: "serif" });
  const bright = T.resolvePalette(app, { layout: "page", tone: "light", pageSurface: "white" });
  const frame = T.resolvePalette(app, { layout: "frame", tone: "follow", frameSurface: "aurora" });
  const pure = T.resolvePalette(app, { layout: "frame", tone: "follow", frameSurface: "plain" });
  assert.equal(page.theme, "light");
  assert.equal(frame.theme, "dark");
  assert.notEqual(page.cardBg, bright.cardBg);
  assert.match(page.sans, /Songti/);
  assert.notEqual(frame.stageBg, pure.stageBg);

  const draw = (pal) => {
    const canvas = createMockCanvas();
    T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
    return canvas;
  };
  const printed = draw(page);
  const framed = draw(frame);
  assert.equal(printed.width, 1200);
  assert.equal(pure.stagePad, 0);
  assert.ok(framed.width > printed.width);
  assert.ok(printed._ops.some(([op, value]) => op === "fillText" && value === "问"));
  assert.ok(framed._ops.some(([op, value]) => op === "fill" && value === frame.userBg));
  assert.ok(!printed._ops.some(([op, value]) => op === "fillText" && /本地/.test(value)));
});

test("trim recovery masks generic inline-code values and fallback titles before shortening", () => {
  const { T } = loadShareCard();
  const target = { id: "a", role: "collie", text: "`GET /draft/" + "example".repeat(9) + "`\n\n| Token |\n| --- |\n| hiddenvalue |\n\nuser@example.org" };
  const bundle = T.resolveContextBundle({ target, entries: [target] });
  const opts = { editMode: "trim", includeDeleted: true, deletedIds: new Set(["a-0", "eyebrow"]) };
  const base = T.buildRenderModel(bundle, opts);
  for (const rid of T.editableLeafRids(base)) opts.deletedIds.add(rid);
  const html = (sanitize) => T.buildDomCardHtml(T.buildRenderModel(bundle, { ...opts, sanitize }), T.resolvePalette());
  assert.match(html(false), /GET \/draft/);
  assert.match(html(true), /•••/);
  assert.match(html(false), /hiddenvalue|user@example/);
  assert.doesNotMatch(html(true), /GET \/draft|hiddenvalue|user@example/);
});

test("anonymous share hides chat citation timestamps in the fallback title and Canvas", () => {
  const { T } = loadShareCard();
  const user = { id: "q", role: "user", text: "[引用 1] 聊天消息 e42 · Someone · 15:17\n> Excerpt\n\nQuestion" };
  const target = { id: "a", role: "collie", text: "Answer" };
  const bundle = T.resolveContextBundle({ target, entries: [user, target] });
  const model = T.buildRenderModel(bundle, { hideUser: true });
  const canvas = createMockCanvas();
  T.renderShareCanvas(model, T.resolvePalette(), { createCanvas: () => canvas });
  assert.ok(canvas._ops.some(([op, value]) => op === "fillText" && value === "Excerpt"));
  assert.doesNotMatch(JSON.stringify(canvas._ops), /15:17|Someone/);
  assert.doesNotMatch(T.buildDomCardHtml(model, T.resolvePalette()), /15:17|Someone/);
});

test("theme SVG capture receives the export palette and paints the loaded image", async () => {
  const { T, ctx } = loadShareCard();
  let themed;
  ctx.duomuRichText = { safeSVG: () => ({}) };
  ctx.duomuRichViewer = { staticSVG: (_svg, _context, appearance) => {
    themed = appearance;
    return '<svg viewBox="0 0 240 80"><rect fill="var(--bg-2)" width="240" height="80"/></svg>';
  } };
  ctx.Image = class {
    naturalWidth = 480;
    naturalHeight = 160;
    set src(value) { this.value = value; queueMicrotask(() => this.onload()); }
  };
  const target = { id: "a", role: "collie", text: '```svg\n<svg viewBox="0 0 240 80"><rect width="240" height="80"/></svg>\n```' };
  const bundle = T.resolveContextBundle({ target, entries: [target] });
  T.state.bundle = bundle;
  const model = T.buildRenderModel(bundle, { sanitize: true });
  const pal = T.resolvePalette(T.getActiveAppearance(), { layout: "page", tone: "dark", pageSurface: "charcoal" });
  await T.captureMediaForModel(model, pal);
  assert.equal(themed.palette["--bg-2"], pal.bg2);
  assert.equal(themed.palette["--fg"], pal.fg);
  assert.equal(themed.dark, true);
  const canvas = createMockCanvas();
  T.renderShareCanvas(model, pal, { mediaMap: T.state.mediaCache, createCanvas: () => canvas });
  assert.ok(canvas._ops.some(([op]) => op === "drawImage"));
});

test("details blocks parse and render full nested Markdown tables, lists and nested details without truncation", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const entry = {
    id: "e-details-table",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: [
      "<details>",
      "<summary>各功能现有日免费额度参考（每日 00:00 重置）</summary>",
      "",
      "| 功能 | 日免费额度 |",
      "| --- | --- |",
      "| 语音通话 / 视频通话 | 60 分钟/天 / 30 分钟/天 |",
      "| 生图 / 生视频 | App 60 张/天（PC 100 张） / 100 秒/天 |",
      "| AI 演示文稿 | 3 轮/天（每轮含完整大纲与排版） |",
      "| 录音纪要转写 | 120 分钟/天（含发言人区分） |",
      "| 文档智能总结 | 20 篇/天（单篇上限 200 页） |",
      "",
      "- **补充说明**：超额后自动切入共享池",
      "",
      "<details><summary>嵌套说明</summary>",
      "内部密码：token=nested-secret-999",
      "</details>",
      "",
      "</details>",
    ].join("\n"),
  };
  const blocks = T.parseMessageBlocks(entry, "m-det");
  assert.equal(blocks.length, 1);
  assert.equal(blocks[0].type, "details");
  assert.ok(Array.isArray(blocks[0].blocks), "details must expose parsed child blocks");
  assert.equal(blocks[0].blocks.some((b) => b.type === "table"), true);
  const table = blocks[0].blocks.find((b) => b.type === "table");
  assert.equal(table.rows.length, 5);

  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "额度参考" });
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: true, redactedIds: new Set() });
  const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });

  const html = T.buildDomCardHtml(model, pal);
  assert.match(html, /<table class="sc-table">/);
  assert.doesNotMatch(html, /\|\s*---\s*\|/, "DOM must not expose raw markdown table separator");
  assert.match(html, /文档智能总结/);
  assert.match(html, /20 篇\/天（单篇上限 200 页）/);
  assert.match(html, /<strong>补充说明<\/strong>/);
  assert.doesNotMatch(html, /nested-secret-999/, "nested details must stay sanitized");

  const canvas = createMockCanvas();
  const layout = T.layoutCardCanvas(canvas.getContext(), model, pal);
  const detailsOp = layout.ops.find((op) => op.kind === "details");
  assert.ok(detailsOp && Array.isArray(detailsOp.childOps), "Canvas details op must contain structured childOps");
  assert.equal(detailsOp.childOps.some((op) => op.kind === "table"), true);

  T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
  const drawn = canvas._ops.filter((op) => op[0] === "fillText").map((op) => op[1]).join("");
  assert.doesNotMatch(drawn, /\|\s*---\s*\|/, "Canvas must not draw raw markdown pipes");
  assert.match(drawn, /语音通话/);
  assert.match(drawn, /AI 演示文稿/);
  assert.match(drawn, /录音纪要转写/);
  assert.match(drawn, /文档智能总结/);
  assert.match(drawn, /20 篇\/天/);
  assert.match(drawn, /▾ 嵌套说明/);
  assert.doesNotMatch(drawn, /nested-secret-999/);
});

test("Mermaid capture falls back to on-demand theme-aware renderer and preserves benign text with equals", async () => {
  const { T, ctx } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const entry = {
    id: "e-mermaid-ondemand",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: [
      "```mermaid",
      "flowchart LR",
      "  A[1. 日免费额度] --> B[2. 共享免费池]",
      "```",
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], msgEl: null });
  T.state.bundle = bundle;
  T.state.mediaCache.clear();

  const renderCalls = [];
  ctx.duomuRichText = {
    async renderDiagramSVG(source, opts) {
      renderCalls.push({ source, opts });
      return '<svg xmlns="http://www.w3.org/2000/svg" width="520" height="80" viewBox="0 0 520 80"><text>online=1 日免费额度</text></svg>';
    },
  };
  ctx.Image = class {
    set src(value) {
      this._src = value;
      this.naturalWidth = 1040;
      this.naturalHeight = 160;
      queueMicrotask(() => this.onload?.());
    }
    get src() { return this._src; }
  };

  assert.equal(T.isSafeSvgMarkup('<svg viewBox="0 0 100 40"><text>online=1 only=true</text></svg>'), true);
  assert.equal(T.isSafeSvgMarkup('<svg onload="alert(1)"><text>bad</text></svg>'), false);

  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: true, redactedIds: new Set() });
  const darkPal = T.resolvePalette(T.getActiveAppearance(), { tone: "dark", layout: "frame", frameSurface: "mist" });
  await T.captureMediaForModel(model, darkPal);

  assert.equal(renderCalls.length, 1);
  assert.equal(renderCalls[0].opts.palette["--bg"], darkPal.bg);
  assert.equal(renderCalls[0].opts.palette["--fg"], darkPal.fg);
  assert.equal(renderCalls[0].opts.palette["--diagram-scheme"], "dark");
  const cap = T.state.mediaCache.get("e-mermaid-ondemand:mermaid:0:san=1");
  assert.ok(cap, "on-demand Mermaid capture must populate mediaCache even without chat iframe");
  assert.equal(cap.width, 520);
  assert.equal(cap.height, 80);

  const canvas = createMockCanvas();
  T.renderShareCanvas(model, darkPal, { mediaMap: T.state.mediaCache, createCanvas: () => canvas });
  assert.ok(canvas._ops.some(([op]) => op === "drawImage"), "Mermaid bitmap must be drawn to Canvas");
  const drawn = canvas._ops.filter((op) => op[0] === "fillText").map((op) => op[1]).join("\n");
  assert.doesNotMatch(drawn, /已稳定占位/);
});

test("callout supports nested Markdown tables and lists and KPI notes do not truncate 3rd line", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const entry = {
    id: "e-rich-audit",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: [
      "```kpi",
      "语音日免费 | 60 分钟 | 视频通话 30 分钟/天",
      "7 天共享窗 | 月池×7/30 | 所有高级功能共享",
      "5 小时共享窗 | 7 天窗 × 35% | 付费用户日免费用完后触发，滚动 5 小时重置并继续生效",
      "月度套餐池 | ×5 / ×20 | 当月清零不结转",
      "```",
      "",
      "> [!TIP] 核对清单",
      "> - 第一项检查",
      "> - 第二项检查",
      ">",
      "> | 项 | 状态 |",
      "> | --- | --- |",
      "> | 浅色 | 正常 |",
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "富文本核查" });
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: false, redactedIds: new Set() });
  const pal = T.resolvePalette();
  const canvas = createMockCanvas();
  T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
  const drawn = canvas._ops.filter((op) => op[0] === "fillText").map((op) => op[1]).join("");
  assert.match(drawn, /并继续生效/, "KPI multi-line note must not be clipped at 2 lines");
  assert.doesNotMatch(drawn, /\|\s*---\s*\|/, "Callout nested table must render structurally");
  assert.match(drawn, /第一项检查/);
  assert.match(drawn, /浅色/);
});

test("P1 #1: closing modal or starting a new capture aborts in-flight Mermaid capture signal", async () => {
  const { T, sc, ctx } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const entry = {
    id: "e-abort-mermaid",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: "```mermaid\nflowchart LR\nA-->B\n```",
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], msgEl: null });
  T.state.bundle = bundle;
  T.state.mediaCache.clear();

  const signals = [];
  let disposed = 0;
  ctx.duomuRichText = {
    renderDiagramSVG(_source, opts) {
      signals.push(opts.signal);
      return new Promise((_resolve, reject) => {
        opts.signal?.addEventListener?.("abort", () => reject(opts.signal.reason || new Error("Aborted")), { once: true });
      });
    },
    disposeDiagramRenderer() { disposed++; },
  };
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: true, redactedIds: new Set() });
  const lightPal = T.resolvePalette(T.getActiveAppearance(), { tone: "light", layout: "frame", frameSurface: "mist" });
  const darkPal = T.resolvePalette(T.getActiveAppearance(), { tone: "dark", layout: "frame", frameSurface: "mist" });

  const first = T.captureMediaForModel(model, lightPal);
  assert.equal(signals.length, 1);
  assert.equal(signals[0].aborted, false);

  // Starting a second capture round must abort the first round's signal
  const second = T.captureMediaForModel(model, darkPal);
  assert.equal(signals.length, 2);
  assert.equal(signals[0].aborted, true, "new capture round must abort previous round signal");
  assert.equal(signals[1].aborted, false);

  // Closing the modal must abort the active round and dispose offscreen renderer
  sc.close();
  assert.equal(signals[1].aborted, true, "closing modal must abort active capture signal");
  assert.ok(disposed >= 1);
  await Promise.all([first, second]);
  assert.equal(T.state.mediaCache.size, 0);
});

test("P1 #2: wide 18-column table inside details on a 380px card wraps within real column widths without overlap", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const cols = Array.from({ length: 18 }, (_, i) => `列${i + 1}`);
  const sep = cols.map(() => "---");
  const row = cols.map((_, i) => `值${i + 1}号`);
  const entry = {
    id: "e-wide-18",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: [
      "<details>",
      "<summary>18列宽表</summary>",
      "",
      `| ${cols.join(" | ")} |`,
      `| ${sep.join(" | ")} |`,
      `| ${row.join(" | ")} |`,
      "</details>",
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "宽表" });
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", cardWidth: 380, sanitize: false, redactedIds: new Set() });
  const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });
  const canvas = createMockCanvas();
  const layout = T.layoutCardCanvas(canvas.getContext(), model, pal);
  const detailsOp = layout.ops.find((op) => op.kind === "details");
  assert.ok(detailsOp, "details op must exist");
  const tableOps = detailsOp.childOps.filter((op) => op.kind === "table");
  assert.ok(tableOps.length >= 2, "18-column table in 380px card should split into readable horizontal bands");
  let totalCols = 0;
  for (const op of tableOps) {
    totalCols += op.colCount;
    const innerW = op.colW - op.cellPadX * 2;
    assert.ok(op.colW >= 40, `column width ${op.colW} must stay readable`);
    for (const cellLines of op.headCells) {
      for (const ln of cellLines) {
        const lw = ln.reduce((w, s) => w + s.w, 0);
        assert.ok(lw <= innerW + 0.5, `header line width ${lw} must not exceed real cell inner width ${innerW}`);
      }
    }
    for (const r of op.rows) {
      for (const cellLines of r.cells) {
        for (const ln of cellLines) {
          const lw = ln.reduce((w, s) => w + s.w, 0);
          assert.ok(lw <= innerW + 0.5, `cell line width ${lw} must not exceed real cell inner width ${innerW}`);
        }
      }
    }
  }
  assert.equal(totalCols, 18, "all 18 columns must be preserved across bands");
});

test("P1 #3: oversized details table is rejected before canvas allocation with clear export-limit guard", async () => {
  const { T, sc, ctx } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const rows = Array.from({ length: 1500 }, (_, i) => `| R${i + 1} | 内容 ${i + 1} |`);
  const entry = {
    id: "e-huge-details",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: [
      "<details>",
      "<summary>超长表</summary>",
      "",
      "| 编号 | 内容 |",
      "| --- | --- |",
      ...rows,
      "</details>",
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "超长表" });
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", cardWidth: 380, sanitize: false, redactedIds: new Set() });
  const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });

  let allocatedHuge = false;
  const trackingCanvas = () => {
    const c = createMockCanvas();
    let _w = 0, _h = 0;
    Object.defineProperty(c, "width", {
      get() { return _w; },
      set(v) { _w = v; if (_w * _h > T.MAX_CANVAS_AREA || _w > T.MAX_CANVAS_SIDE || _h > T.MAX_CANVAS_SIDE) allocatedHuge = true; },
    });
    Object.defineProperty(c, "height", {
      get() { return _h; },
      set(v) { _h = v; if (_w * _h > T.MAX_CANVAS_AREA || _w > T.MAX_CANVAS_SIDE || _h > T.MAX_CANVAS_SIDE) allocatedHuge = true; },
    });
    return c;
  };

  assert.throws(
    () => T.renderShareCanvas(model, pal, { createCanvas: trackingCanvas }),
    (err) => err?.code === "SHARE_CARD_TOO_LARGE",
    "renderShareCanvas must refuse over-limit canvas before allocation",
  );
  assert.equal(allocatedHuge, false, "must never allocate an oversized canvas");

  const toasts = [];
  sc.init({ toast: (msg, kind) => toasts.push([msg, kind]) });
  const fakeModal = { open: true, querySelector: () => null, querySelectorAll: () => [] };
  ctx.document.querySelector = (sel) => (sel === "#share-card-modal" ? fakeModal : null);
  T.state.bundle = bundle;
  T.state.cardWidth = 380;
  T.state.contextMode = "reply-only";
  assert.equal(await sc.downloadImage(), false);
  assert.equal(T.state.pngNoticeKind, "too-large");
  assert.equal(await sc.copyImage(), false);
  assert.equal(T.state.pngNoticeKind, "too-large");
  assert.ok(toasts.length >= 2);
});

test("P1 #4: inline code or mid-line </details> does not prematurely close details block", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const entry = {
    id: "e-inline-details",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: [
      "<details>",
      "<summary>标签说明</summary>",
      "",
      "行内代码 `</details>` 和双反引号 `` `</details>` `` 以及行尾 `</details>`",
      "行中提到 </details> 也不应截断折叠块。",
      "",
      "| 列A | 列B |",
      "| --- | --- |",
      "| 甲 | 乙 |",
      "",
      "尾部说明仍在折叠内。",
      "</details>",
    ].join("\n"),
  };
  const blocks = T.parseMessageBlocks(entry, "m-in");
  assert.equal(blocks.length, 1, "must stay a single details block without leaking table or tail paragraph to top level");
  assert.equal(blocks[0].type, "details");
  assert.equal(blocks[0].blocks.some((b) => b.type === "table"), true, "table must stay inside details");
  const lastChild = blocks[0].blocks.at(-1);
  assert.equal(lastChild?.type, "paragraph");
  assert.match(lastChild.text, /尾部说明仍在折叠内/);
});

test("P1 #5: table-only callout inside details parses plain GFM separator without colons", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const entry = {
    id: "e-callout-table-only",
    role: "collie",
    at: "2026-12-22T14:48:00Z",
    text: [
      "<details>",
      "<summary>折叠详情</summary>",
      "",
      "> [!NOTE] 表格说明",
      "> | A | B |",
      "> | --- | --- |",
      "> | x | y |",
      "",
      "</details>",
    ].join("\n"),
  };
  const blocks = T.parseMessageBlocks(entry, "m-co");
  assert.equal(blocks.length, 1);
  const callout = blocks[0].blocks.find((b) => b.type === "callout");
  assert.ok(callout, "callout must be parsed inside details");
  assert.ok(Array.isArray(callout.blocks) && callout.blocks.some((b) => b.type === "table"), "table-only callout must parse structured table child");

  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "折叠表格提示" });
  const model = T.buildRenderModel(bundle, { contextMode: "reply-only", sanitize: false, redactedIds: new Set() });
  const pal = T.resolvePalette();
  const html = T.buildDomCardHtml(model, pal);
  assert.match(html, /class="sc-callout-body">[\s\S]*<table class="sc-table">/);
  assert.doesNotMatch(html, /\|\s*---\s*\|/);

  const canvas = createMockCanvas();
  T.renderShareCanvas(model, pal, { createCanvas: () => canvas });
  const drawn = canvas._ops.filter((op) => op[0] === "fillText").map((op) => op[1]).join("");
  assert.doesNotMatch(drawn, /\|\s*---\s*\|/);
  assert.match(drawn, /表格说明/);
});

test("R2 P1 #2: wide 18-column table DOM edit preview shares column bands with Canvas and preserves row trim/redact ids", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });
  const cols = Array.from({ length: 18 }, (_, i) => `WWWW ${i + 1}`);
  const sep = cols.map(() => "---");
  const row1 = cols.map((_, i) => `V1-${i + 1}`);
  const row2 = cols.map((_, i) => `V2-${i + 1}`);
  const entry = {
    id: "e-dom-wide-18",
    role: "collie",
    at: "2026-12-23T00:15:00Z",
    text: [
      `| ${cols.join(" | ")} |`,
      `| ${sep.join(" | ")} |`,
      `| ${row1.join(" | ")} |`,
      `| ${row2.join(" | ")} |`,
    ].join("\n"),
  };
  const bundle = T.resolveContextBundle({ target: entry, entries: [entry], topic: "宽表编辑" });
  const base = T.buildRenderModel(bundle, { contextMode: "reply-only", cardWidth: 380, sanitize: false });
  const table = base.messages[0].blocks.find((b) => b.type === "table");
  const pal = T.resolvePalette({ skin: "default", theme: "light", isDark: false });

  const model = T.buildRenderModel(bundle, {
    contextMode: "reply-only",
    cardWidth: 380,
    editMode: "trim",
    includeDeleted: true,
    deletedIds: new Set([table.rows[0].rid]),
    redactedIds: new Set([table.rows[1].rid]),
    sanitize: false,
  });
  const html = T.buildDomCardHtml(model, pal);
  const tableMatches = html.match(/<table class="sc-table">/g) || [];
  assert.ok(tableMatches.length >= 2, "DOM edit preview must split 18-column table at 380px into multiple bands");
  assert.match(html, /class="sc-table-bands"/);
  assert.equal((html.match(new RegExp(`data-restore-id="${table.rows[0].rid}"`, "g")) || []).length, 1, "deleted row should show a single restore stub across bands");
  assert.equal((html.match(new RegExp(`data-rid="${table.rows[1].rid}"`, "g")) || []).length, tableMatches.length, "live row keeps the same rid across all bands for synchronized trim/redact");
});

test("R2 P1 #3: escaped closing tag, multi-line inline code span, and nested closing tag with trailing text keep details boundaries intact", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });

  // Case 1: backslash-escaped \</details> at end of line
  const escapedEntry = {
    id: "e-esc-det",
    role: "collie",
    at: "2026-12-23T00:15:00Z",
    text: [
      "<details>",
      "<summary>转义标签</summary>",
      "",
      "说明末尾写 \\</details>",
      "",
      "| A | B |",
      "| --- | --- |",
      "| 1 | 2 |",
      "",
      "</details>",
    ].join("\n"),
  };
  const escBlocks = T.parseMessageBlocks(escapedEntry, "m-esc");
  assert.equal(escBlocks.length, 1, "escaped \\</details> must not prematurely close details");
  assert.equal(escBlocks[0].type, "details");
  assert.equal(escBlocks[0].blocks.some((b) => b.type === "table"), true, "table after escaped \\</details> must stay inside details");

  // Case 2: multi-line backtick inline code span containing a standalone </details> line
  const multilineCodeEntry = {
    id: "e-ml-code-det",
    role: "collie",
    at: "2026-12-23T00:15:00Z",
    text: [
      "<details>",
      "<summary>跨行行内代码</summary>",
      "",
      "示例 `第一行",
      "</details>",
      "第三行` 结束。",
      "",
      "| A | B |",
      "| --- | --- |",
      "| 1 | 2 |",
      "",
      "</details>",
    ].join("\n"),
  };
  const mlBlocks = T.parseMessageBlocks(multilineCodeEntry, "m-ml");
  assert.equal(mlBlocks.length, 1, "standalone </details> inside multi-line inline code span must not close details");
  assert.equal(mlBlocks[0].type, "details");
  assert.equal(mlBlocks[0].blocks.some((b) => b.type === "table"), true, "table after multi-line code span must stay inside details");

  // Case 3: nested details closing tag followed by trailing prose on the same line must keep subsequent table in outer details (not swallowed into inner details)
  const nestedTrailingEntry = {
    id: "e-nested-trail-det",
    role: "collie",
    at: "2026-12-23T00:15:00Z",
    text: [
      "<details>",
      "<summary>外层折叠</summary>",
      "",
      "<details>",
      "<summary>内层折叠</summary>",
      "内层正文",
      "</details> 同一行后续说明",
      "",
      "| 列1 | 列2 |",
      "| --- | --- |",
      "| 甲 | 乙 |",
      "",
      "</details>",
    ].join("\n"),
  };
  const ntBlocks = T.parseMessageBlocks(nestedTrailingEntry, "m-nt");
  assert.equal(ntBlocks.length, 1, "outer details must remain a single top-level block");
  const outerChildren = ntBlocks[0].blocks;
  const innerDetails = outerChildren.find((b) => b.type === "details");
  assert.ok(innerDetails, "inner details must be parsed");
  assert.equal(innerDetails.blocks.some((b) => b.type === "table"), false, "outer table must NOT be swallowed into inner details");
  assert.equal(outerChildren.some((b) => b.type === "table"), true, "table after nested </details> + trailing text must remain in outer details");
  assert.equal(outerChildren.some((b) => b.type === "paragraph" && /同一行后续说明/.test(b.text)), true, "trailing prose after inner </details> must remain in outer details");
});

test("R3 P1: unpaired backtick inside details does not swallow adjacent details, following heading, or external paragraph", () => {
  const { T } = loadShareCard({ lang: "zh", skin: "default", theme: "light" });

  // Case 1: adjacent <details> with no blank line, each containing an unpaired backtick, second block has a table
  const adjacentEntry = {
    id: "e-r3-adj",
    role: "collie",
    at: "2026-12-23T00:55:00Z",
    text: [
      "<details>",
      "<summary>第一块</summary>",
      "正文一含未配对反引号 `",
      "</details>",
      "<details>",
      "<summary>第二块</summary>",
      "正文二含未配对反引号 `",
      "",
      "| 列A | 列B |",
      "| --- | --- |",
      "| 1 | 2 |",
      "",
      "</details>",
    ].join("\n"),
  };
  const adjBlocks = T.parseMessageBlocks(adjacentEntry, "m-adj");
  assert.equal(adjBlocks.length, 2, "two adjacent details blocks must remain two sibling top-level blocks");
  assert.equal(adjBlocks[0].type, "details");
  assert.equal(adjBlocks[1].type, "details");
  assert.equal(adjBlocks[0].blocks.some((b) => b.type === "table"), false, "first details must not swallow second block's table");
  assert.equal(adjBlocks[0].blocks.some((b) => b.type === "details"), false, "first details must not swallow second details");
  assert.equal(adjBlocks[1].blocks.some((b) => b.type === "table"), true, "second details must retain its table");

  // Trimming first details leaves second details and its table intact
  const adjBundle = T.resolveContextBundle({ target: adjacentEntry, entries: [adjacentEntry], topic: "相邻折叠" });
  const baseAdj = T.buildRenderModel(adjBundle, { contextMode: "reply-only", sanitize: false });
  const firstRid = baseAdj.messages[0].blocks[0].rid;
  const trimmedAdj = T.buildRenderModel(adjBundle, { contextMode: "reply-only", deletedIds: new Set([firstRid]), sanitize: false });
  assert.equal(trimmedAdj.messages[0].blocks.length, 1, "trimming first details must keep second details");
  assert.equal(trimmedAdj.messages[0].blocks[0].title, "第二块");
  assert.equal(trimmedAdj.messages[0].blocks[0].blocks.some((b) => b.type === "table"), true);

  // Case 2: details with unpaired backtick immediately followed by a heading with inline code
  const headingAfterEntry = {
    id: "e-r3-head",
    role: "collie",
    at: "2026-12-23T00:55:00Z",
    text: [
      "<details>",
      "<summary>折叠块</summary>",
      "正文含未配对反引号 `",
      "</details>",
      "### 紧接标题 `code`",
      "后续普通正文。",
    ].join("\n"),
  };
  const headBlocks = T.parseMessageBlocks(headingAfterEntry, "m-head");
  assert.equal(headBlocks.length, 3, "heading and prose after </details> must not be swallowed into details");
  assert.equal(headBlocks[0].type, "details");
  assert.equal(headBlocks[1].type, "heading");
  assert.match(headBlocks[1].text, /紧接标题/);
  assert.equal(headBlocks[2].type, "paragraph");
  assert.match(headBlocks[2].text, /后续普通正文/);

  // Case 3: details with unpaired backtick immediately followed by ordinary external paragraph with inline code
  const paraAfterEntry = {
    id: "e-r3-para",
    role: "collie",
    at: "2026-12-23T00:55:00Z",
    text: [
      "<details>",
      "<summary>折叠块</summary>",
      "正文含未配对反引号 `",
      "</details>",
      "外部紧接段落含 `code`。",
    ].join("\n"),
  };
  const paraBlocks = T.parseMessageBlocks(paraAfterEntry, "m-para");
  assert.equal(paraBlocks.length, 2, "external paragraph after </details> must not be swallowed into details");
  assert.equal(paraBlocks[0].type, "details");
  assert.equal(paraBlocks[1].type, "paragraph");
  assert.match(paraBlocks[1].text, /外部紧接段落/);
});
