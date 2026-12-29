import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

let citationModule;
const context = vm.createContext({ window: {}, URL, duomuApp: { register(init) {
  citationModule = init({});
} } });
for (const file of ["icons.js", "markdown.js", "rich-content.js", "app-memory-cite.js", "highlight.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}
citationModule.next();
const { createRenderer, esc } = context.window.duomuMarkdown;
const rendererOptions = {
  fileLinkAttrs: (path, escaped) => `href="#" data-path="${escaped}"`,
  filePattern: /(?!)/g, imagePattern: /\.(png|jpg)$/, thumbnailURL: () => "",
  ...context.window.duomuHighlight.createHighlighter(esc),
};
const md = createRenderer(rendererOptions);
const baselineMd = createRenderer(rendererOptions);
const external = createRenderer({ ...rendererOptions, externalContent: true });
const cite = context.window.duomuMemoryCite;
const rich = (src) => md(src, { rich: true });
const simple = (path = "settlement-retry-rules.md#L18-L34") => `<oai-mem-citation>[memory:${path}]</oai-mem-citation>`;
const block = (entries, prefix = "") => `${prefix}<oai-mem-citation>\n<citation_entries>\n${entries}\n</citation_entries>\n<rollout_ids>\n019c6e27-e55b-73d1-87d8-4e01f1f75043\n</rollout_ids>\n</oai-mem-citation>`;
const compact = (note = "not live") => `<oai-mem-citation><citation_entries>MEMORY.md:1-2|note=[${note}]</citation_entries></oai-mem-citation>`;

test("renders a simple inline memory marker as one stable accessible tag", () => {
  const html = rich(`建议按 ${simple()} 分两步推进。`);
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
  assert.match(html, /data-mem-cite-file="settlement-retry-rules.md"/);
  assert.match(html, /data-mem-cite-start="18" data-mem-cite-end="34"/);
  assert.match(html, /aria-haspopup="dialog" aria-expanded="false"/);
  assert.match(html, /<span>记忆 · settlement retry rules<\/span>/);
  assert.doesNotMatch(html, /oai-mem-citation|memory:settlement/);
  assert.equal(rich(`建议按 ${simple()} 分两步推进。`), html, "cached rendering remains deterministic");
});

test("parses real multiline citation entries and hides tracking IDs", () => {
  const html = rich(block("MEMORY.md:234-236|note=[沿用既定回复约定]\nrollout_summaries/release.md:8-10|note=[采用上次灰度步骤]"));
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 2);
  assert.match(html, /data-mem-cite-file="MEMORY.md"/);
  assert.match(html, /data-mem-cite-note="沿用既定回复约定"/);
  assert.match(html, /data-mem-cite-file="rollout_summaries\/release.md"/);
  assert.match(html, /data-mem-cite-note="采用上次灰度步骤"/);
  assert.doesNotMatch(html, /citation_entries|rollout_ids|019c6e27/);
});

test("supports the official same-line prefix and compact entry opening", () => {
  const html = rich("hello<oai-mem-citation><citation_entries>\nMEMORY.md:1-2|note=[prior context]\n</citation_entries>\n<rollout_ids>\n</rollout_ids>\n</oai-mem-citation>");
  assert.match(html, /^<p>hello <button/);
  assert.match(html, /data-mem-cite-note="prior context"/);
  assert.doesNotMatch(html, /oai-mem-citation|citation_entries/);
});

test("does not convert citations in code fences, inline code, or external content", () => {
  const src = ["```text", simple(), block("MEMORY.md:1-2|note=[not live]"), "```", "", `\`${simple()}\``].join("\n");
  const html = rich(src);
  assert.doesNotMatch(html, /class="mem-cite"/);
  assert.match(html, /&lt;oai-mem-citation&gt;/);
  assert.doesNotMatch(external(simple(), { rich: true }), /class="mem-cite"/);
  assert.doesNotMatch(md(simple()), /class="mem-cite"/);
  assert.doesNotMatch(rich(`\`${compact()}\``), /class="mem-cite"/);
});

test("leaves malformed or unsafe locations as escaped text", () => {
  for (const location of ["../secret.md#L1-L2", "/tmp/secret.md#L1-L2", "x.md#L9-L2", "x.md\" onmouseover=\"alert(1)#L1-L2"]) {
    const html = rich(simple(location));
    assert.doesNotMatch(html, /class="mem-cite"/);
    assert.doesNotMatch(html, /\sonmouseover="/);
    assert.match(html, /&lt;oai-mem-citation&gt;/);
  }
  assert.doesNotMatch(rich(simple("not-markdown.txt#L1-L2")), /class="mem-cite"/);
});

test("escapes real citation notes instead of interpreting them as markup", () => {
  const html = rich(block("MEMORY.md:1-2|note=[<img src=x onerror=alert(1)> **safe text**]"));
  assert.match(html, /data-mem-cite-note="&lt;img src=x onerror=alert\(1\)&gt; \*\*safe text\*\*"/);
  assert.doesNotMatch(html, /<img|\sonerror="(?:[^"]*)"/);
});

test("supports multiple simple markers and optional single-line locations", () => {
  const html = rich(`${simple("one.md#L3")} 与 ${simple("notes/two.md")}`);
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 2);
  assert.match(html, /data-mem-cite-file="one.md" data-mem-cite-start="3" data-mem-cite-end="3"/);
  assert.match(html, /data-mem-cite-file="notes\/two.md" data-mem-cite-note=""/);
});

test("keeps case-insensitive simple markers on the inline fast path", () => {
  const html = rich("<OAI-MEM-CITATION>[memory:one.md]</OAI-MEM-CITATION>");
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
  assert.match(html, /data-mem-cite-file="one.md"/);
});

test("demo metadata enriches details without changing production fallback data", () => {
  const citation = { path: "release-checklist.md", start: 42, end: 56, note: "原始摘要" };
  assert.deepEqual({ ...cite.detail(citation) }, {
    title: "release checklist", label: "记忆 · release checklist",
    source: "memory/release-checklist.md · L42-56", updated: "", summary: "原始摘要",
  });
  context.window.__duomuDemoCitations = {
    "release-checklist.md#L42-L56": { label: "记忆 · 灰度放量清单", title: "支付通道灰度放量核对清单", updated: "3 天前", excerpt: "演示摘要" },
  };
  try {
    assert.equal(cite.detail(citation).label, "记忆 · 灰度放量清单");
    assert.equal(cite.detail(citation).summary, "演示摘要");
    assert.equal(cite.detail(citation).updated, "3 天前");
  } finally {
    delete context.window.__duomuDemoCitations;
  }
});

test("keeps real citations inside quote, list, and heading contexts", () => {
  const quoted = rich(block("MEMORY.md:1-2|note=[quoted]", "> "));
  assert.match(quoted, /^<blockquote><button[^>]*class="mem-cite"/);
  assert.doesNotMatch(quoted, /&gt;|oai-mem-citation/);
  const listed = rich(`- before\n${block("MEMORY.md:1-2|note=[listed]", "- ")}\n- after`);
  assert.equal([...listed.matchAll(/<li>/g)].length, 3);
  assert.equal([...listed.matchAll(/class="mem-cite"/g)].length, 1);
  assert.match(listed, /<li>before<\/li><li><button/);
  assert.match(listed, /<\/button><\/li><li>after<\/li>/);
  const heading = rich(block("MEMORY.md:1-2|note=[heading]", "## "));
  assert.match(heading, /^<h3><button[^>]*class="mem-cite"/);
});

test("allows balanced inline code beside a real block without opening code contents", () => {
  const html = rich(block("MEMORY.md:1-2|note=[used]", "详见 `rules.md` "));
  assert.match(html, /<code data-chip>rules.md<\/code> <button[^>]*class="mem-cite"/);
  assert.doesNotMatch(html, /oai-mem-citation/);
  const code = rich(`\`${compact()}\``);
  assert.doesNotMatch(code, /class="mem-cite"/);
});

test("handles long citation blocks and removes tracking-only blocks", () => {
  const long = `<oai-mem-citation>\n<citation_entries>\nMEMORY.md:1-2|note=[long]\n</citation_entries>\n<rollout_ids>\n${Array.from({ length: 80 }, (_, i) => `019c6e27-e55b-73d1-87d8-${String(i).padStart(12, "0")}`).join("\n")}\n</rollout_ids>\n</oai-mem-citation>`;
  const html = rich(long);
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
  assert.doesNotMatch(html, /rollout_ids|019c6e27/);
  const trackingOnly = rich(`before\n<oai-mem-citation>\n<rollout_ids>\n019c6e27-e55b-73d1-87d8-4e01f1f75043\n</rollout_ids>\n</oai-mem-citation>\nafter`);
  assert.doesNotMatch(trackingOnly, /mem-cite|oai-mem|019c6e27/);
  assert.match(trackingOnly, /before/);
  assert.match(trackingOnly, /after/);
});

test("round-trips brackets, backticks, Unicode, and markup in real notes", () => {
  const note = "使用 `rules.md` [第一段] 与 <b>安全文本</b> 😀";
  const html = rich(block(`MEMORY.md:1-2|note=[${note}]`));
  assert.match(html, /data-mem-cite-note="使用 `rules.md` \[第一段\] 与 &lt;b&gt;安全文本&lt;\/b&gt; 😀"/);
  assert.doesNotMatch(html, /<b>|oai-mem-citation/);
});

test("preserves original source indices around Unicode case expansion", () => {
  const html = rich(`İ 笔记 ${block("İ-notes.md:1-2|note=[保留上下文]")}。尾`);
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
  assert.match(html, /data-mem-cite-file="İ-notes.md"/);
  assert.match(html, /data-mem-cite-note="保留上下文"/);
  assert.match(html, /。尾/);
  assert.doesNotMatch(html, /& <button|oai-mem-citation/);
});

test("does not pair backticks across physical lines around a citation", () => {
  const html = rich(`用 \`make 命令\n\n${block("MEMORY.md:1-2|note=[运行 `make test`]")}\n\n之后 \`test\` 收尾`);
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
  assert.match(html, /data-mem-cite-note="运行 `make test`"/);
  assert.match(html, /之后 <code data-chip>test<\/code> 收尾/);
  assert.doesNotMatch(html, /oai-mem-citation/);
});

test("does not invent code spans from mismatched or escaped backtick runs", () => {
  for (const src of ["`` " + compact("mismatched") + " `", "\\` " + compact("escaped") + " \\`"]) {
    const html = rich(src);
    assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
    assert.doesNotMatch(html, /&lt;oai-mem-citation&gt;/);
  }
});

test("keeps real citations inside GFM table cells", () => {
  const html = rich(`| 项 | 引用 |\n| --- | --- |\n| 1 | ${compact("table")} |`);
  assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
  assert.equal([...html.matchAll(/<td(?:\s[^>]*)?>/g)].length, 2, html);
  assert.match(html, /data-mem-cite-note="table"/);
  const bodyMatch = html.match(/<tbody>[\s\S]*?<\/tbody>/);
  assert.ok(bodyMatch, html);
  assert.doesNotMatch(bodyMatch[0], /oai-mem-citation/);
});

test("returns malformed internal payloads unchanged", () => {
  const payloads = ["not-json", "%E0%A4%A", encodeURIComponent(JSON.stringify(["a.md", 1, 2])), encodeURIComponent(JSON.stringify({}))];
  for (const payload of payloads) {
    const raw = `&lt;oai-mem-citation&gt;[memory-cite:${payload}]&lt;/oai-mem-citation&gt;`;
    assert.equal(cite.inline(raw, (value) => value), raw);
  }
});

test("does not abort rendering on lone UTF-16 surrogates", () => {
  for (const src of [block("MEMORY.md:1-2|note=[x\uD800]"), block("M\uD800.md:1-2|note=[safe]")]) {
    let html;
    assert.doesNotThrow(() => { html = rich(src); });
    assert.equal([...html.matchAll(/class="mem-cite"/g)].length, 1);
  }
});

test("falls back to baseline rendering for malformed or indented blocks", () => {
  const quoted = "> <oai-mem-citation>\n> <citation_entries>\n> a.md:1-2|note=[q]\n> </citation_entries>\n> </oai-mem-citation>";
  const indented = "- before\n- <oai-mem-citation>\n  <citation_entries>\n  a.md:1-2|note=[nested]\n  </citation_entries>\n  </oai-mem-citation>\n- after";
  const malformed = "<oai-mem-citation>\n<citation_entries>\nM.md:1-2|note=[line1\nline2]\n</citation_entries>\n</oai-mem-citation>";
  const escapedClose = "` " + compact("code") + " \\`";
  for (const src of [quoted, indented, malformed, escapedClose]) {
    const actual = rich(src);
    delete context.window.duomuMemoryCite;
    try {
      assert.equal(actual, baselineMd(src, { rich: true }));
    } finally {
      context.window.duomuMemoryCite = cite;
    }
    assert.match(actual, /oai-mem-citation/);
  }
});

test("derives legacy-marker summaries from the exact memory line range", () => {
  const citation = { path: "notes/shop-api.md", start: 2, end: 3, note: "" };
  const file = { name: citation.path, text: "# shop-api\n- 仓库与测试命令\n- 分页要加稳定排序\n- 下一条不入选", mod: "2026-12-07T08:00:00Z" };
  assert.deepEqual({ ...cite.memoryDetail(citation, file, (value) => `已格式化:${value}`) }, {
    title: "shop-api", summary: "- 仓库与测试命令\n- 分页要加稳定排序", updated: "已格式化:2026-12-07T08:00:00Z",
  });
  assert.equal(cite.memoryDetail(citation, { ...file, text: "# 只有标题" }, String), null);
  assert.equal(cite.memoryDetail(citation, null, String), null);
  const withoutLines = cite.memoryDetail({ ...citation, start: 0, end: 0 }, file, String);
  assert.equal(withoutLines.summary, "- 仓库与测试命令\n- 分页要加稳定排序\n- 下一条不入选");
});

test("positions popovers inside the viewport and flips above near the bottom", () => {
  assert.deepEqual({ ...cite.place({ left: 100, top: 100, bottom: 122 }, 332, 150, 1440, 900) }, { left: 100, top: 130, maxHeight: 754 });
  assert.deepEqual({ ...cite.place({ left: 1380, top: 800, bottom: 822 }, 332, 150, 1440, 900) }, { left: 1096, top: 642, maxHeight: 780 });
  assert.deepEqual({ ...cite.place({ left: -30, top: 20, bottom: 42 }, 332, 150, 400, 300) }, { left: 12, top: 50, maxHeight: 234 });
});

test("caps long popovers to the space beside their trigger", () => {
  assert.deepEqual({ ...cite.place({ left: 100, top: 100, bottom: 122 }, 332, 800, 1440, 900) }, { left: 100, top: 130, maxHeight: 754 });
  assert.deepEqual({ ...cite.place({ left: 100, top: 700, bottom: 722 }, 332, 800, 1440, 900) }, { left: 100, top: 12, maxHeight: 680 });
});

test("the popover's full-memory button carries the memory view link for a new tab", () => {
  const src = readFileSync(new URL("../../web/app-memory-cite.js", import.meta.url), "utf8");
  const start = src.indexOf("  function renderPop("), end = src.indexOf("  function fillSheet(", start);
  assert.ok(start > 0 && end > start);
  const scroll = {};
  const renderPop = vm.runInNewContext(`(${src.slice(start, end).trim()})`, {
    scroll, esc, tx: (_, text) => text, icon: () => "",
    shared: { memoryHash: (file) => "#/auto/memory?" + new URLSearchParams({ file }) },
    currentDetail: () => ({ title: "t", source: "s" }), header: () => "", source: () => "", excerpt: () => "",
  });
  renderPop({ path: "rollout_summaries/release notes.md" });
  assert.match(scroll.innerHTML, /data-mem-cite-open data-tab-url="#\/auto\/memory\?file=rollout_summaries%2Frelease\+notes\.md"/);
});

test("strip removes paired and multiple citation blocks while preserving unpaired opening tags", () => {
  assert.equal(cite.strip(`结论如下。\n${simple()}`), "结论如下。");
  assert.equal(cite.strip(`第一段 ${compact("a")} 中间 ${block("MEMORY.md:1-2|note=[b]")} 结尾`), "第一段  中间  结尾");
  assert.equal(cite.strip("大小写 <OAI-MEM-CITATION>hidden</OAI-MEM-CITATION> 保留"), "大小写  保留");
  assert.equal(cite.strip("前文 <oai-mem-citation> 未闭合的正文不应被吞掉"), "前文 <oai-mem-citation> 未闭合的正文不应被吞掉");
  assert.equal(cite.strip(""), "");
});
