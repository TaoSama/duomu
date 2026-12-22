import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { performance } from "node:perf_hooks";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({ window: {}, URL });
for (const file of ["icons.js", "markdown.js", "rich-content.js", "highlight.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}
const { createRenderer, esc } = context.window.duomuMarkdown;
const md = createRenderer({
  fileLinkAttrs: (path, escaped) => `href="#" data-path="${escaped}"${/\.png$/.test(path) ? ' class="img-link"' : ""}`,
  filePattern: /(?!)/g, imagePattern: /\.(png|jpg)$/, thumbnailURL: () => "",
  ...context.window.duomuHighlight.createHighlighter(esc),
});
const reply = (src) => md(src, { session: true });

test("bare URL spans round-trip the original composer text", () => {
  const { replaceBareURLs, unesc } = context.window.duomuMarkdown;
  for (const [src, links] of [
    ["网址（https://example.com/a(b)?x=1&y=2）。\n下一行 🐈", ["https://example.com/a(b)?x=1&y=2"]],
    ["<span>https://example.com/\"<img src=x> &amp; &#39;</span>", ["https://example.com/"]],
    ["[https://example.com/a, https://example.org/#next]", ["https://example.com/a", "https://example.org/#next"]],
    ["javascript:alert(1) & <em>文字</em>\t\n", []],
  ]) {
    const seen = [];
    const html = replaceBareURLs(esc(src), (url) => {
      seen.push(url);
      return `<span>${esc(url)}</span>`;
    });
    const text = html.replace(/<\/?span>/g, "");
    assert.deepEqual(seen, links);
    assert.doesNotMatch(text, /[<>]/);
    assert.equal(unesc(text), src);
  }
});

test("separates headings and merges adjacent quote lines in session replies", () => {
  const src = "# One\n## Two\n### Three\n#### Four\n\n> **First**\n>\n> Second\n\n> Separate";
  assert.equal(reply(src), "<h1>One</h1><h2>Two</h2><h3>Three</h3><h4>Four</h4>"
    + "<blockquote><strong>First</strong><br><br>Second</blockquote><blockquote>Separate</blockquote>");
  assert.match(md(src), /<h2>One<\/h2>.*<blockquote><strong>First<\/strong><\/blockquote>/);
});

test("right-aligns numeric columns and honors explicit table alignment", () => {
  const src = "| Sample | Count | Rate | Mixed | Empty |\n| --- | --- | :---: | --- | --- |\n"
    + "| A | 12 | 2.5% | 8 | |\n| B | -1,204 | 10% | 1 item | |";
  const html = reply(src);
  assert.match(html, /<th>Sample<\/th><th class="md-number" style="text-align:right">Count<\/th>/);
  assert.match(html, /<th class="md-number" style="text-align:center">Rate<\/th><th>Mixed<\/th><th>Empty<\/th>/);
  assert.match(html, /<td class="md-number" style="text-align:right">-1,204<\/td>/);
  assert.match(reply("| Name | Code |\n| --- | :--- |\n| A | 123 |"), /style="text-align:left">123<\/td>/);
  assert.doesNotMatch(md(src), /md-number/);
});

test("adds a code toolbar and only closes fences on a matching standalone line", () => {
  const src = ["````text", "echo ```", "```", "```` trailing", "<tag>", "`````  ", "after"].join("\n");
  const html = reply(src);
  assert.match(html, /class="md-code-lang">text<\/span>/);
  assert.doesNotMatch(html, /data-share-block="code"/);
  assert.match(html, /class="md-code-copy" aria-label="复制代码"><svg[^]*?<span>复制<\/span><\/button>/);
  assert.match(html, /<pre><code>echo ```\n```\n```` trailing\n&lt;tag&gt;<\/code><\/pre><\/div><p>after<\/p>/);
  assert.match(reply("~~~go\r\npackage main\r\n~~~"), /<span class="md-code-lang">Go<\/span>.*data-lang="go"/);
  assert.match(reply("``` <unsafe>\n partial"), /<span class="md-code-lang">&lt;unsafe&gt;<\/span>.*<pre><code> partial<\/code><\/pre>/);
  assert.match(reply("```\n"), /<span class="md-code-lang">纯文本<\/span>/);
  assert.doesNotMatch(md("```go\npackage main\n```"), /md-code/);
});

test("main chat opts into block sharing without leaking entries to session threads", () => {
  const src = "# Heading\n\n```go\npackage main\n```\n\n```\n<&>\n```\n\n`inline`\n\n```mermaid\ngraph TD; A-->B\n```";
  const plain = md(src, { rich: true });
  const copied = md(src, { rich: true, copyCode: true });
  const html = md(src, { rich: true, copyCode: true, shareBlocks: true });
  assert.match(html, /^<h2>Heading<\/h2>/);
  assert.equal([...html.matchAll(/aria-label="复制代码"/g)].length, 2);
  assert.equal([...html.matchAll(/data-share-block="code"/g)].length, 2);
  assert.match(html, /data-share-block="mermaid"/);
  assert.doesNotMatch(copied, /data-share-block=/);
  assert.doesNotMatch(md(src, { session: true, rich: true }), /data-share-block=/);
  assert.equal([...copied.matchAll(/aria-label="复制代码"/g)].length, 2, "copy remains enabled independently");
  assert.match(html, /data-lang="go"><span class="hl-k">package<\/span> main/);
  assert.match(html, /<pre><code>&lt;&amp;&gt;<\/code><\/pre>/);
  assert.match(html, /data-rich-card="mermaid"/);
  assert.doesNotMatch(plain, /md-code-copy|data-share-block=/);
  assert.equal(md(src, { rich: true }), plain);
  assert.equal(md(src, { rich: true, copyCode: true }), copied, "cache remains isolated from the share-enabled variant");
  assert.match(md("~~~~text\nfirst\n~~~\nlast\n~~~~", { copyCode: true }),
    /md-code-copy[^]*<pre><code>first\n~~~\nlast<\/code><\/pre>/);
  assert.match(readAppSource(), /md\(e\.text, \{ rich: true, copyCode: true, shareBlocks: true, cwd: e.cwd, workers \}\)/);
});

test("block sharing works without copy controls in pane and external threads", () => {
  const src = "```go\npackage main\n```";
  const shareOnly = md(src, { rich: true, shareBlocks: true });
  assert.match(shareOnly, /class="md-code"/);
  assert.match(shareOnly, /data-share-block="code"/);
  assert.doesNotMatch(shareOnly, /md-code-copy/);
  const copyOnly = md(src, { rich: true, copyCode: true });
  assert.match(copyOnly, /md-code-copy/);
  assert.doesNotMatch(copyOnly, /data-share-block=/);
  assert.notEqual(shareOnly, copyOnly);
});

test("block share buttons carry data-i18n so the lazy dictionary can re-translate them", () => {
  const src = "```go\npackage main\n```\n\n```mermaid\ngraph TD; A-->B\n```\n\n| H1 | H2 |\n| -- | -- |\n| a | b |";
  const html = md(src, { rich: true, copyCode: true, shareBlocks: true });

  // Code block: title/aria re-translated, visible label re-translated.
  const codeBtn = html.match(/<button[^>]*md-code-share[\s\S]*?<\/button>/)[0];
  assert.match(codeBtn, /data-i18n-title="shareCard.codeModalTitle"/);
  assert.match(codeBtn, /data-i18n-aria="shareCard.codeModalTitle"/);
  assert.match(codeBtn, /<span data-i18n="shareCard.blockExport">/);

  // Mermaid block (icon-only): data-tip/aria re-translated without native title.
  const mermaidBtn = html.match(/<button[^>]*data-share-block="mermaid"[\s\S]*?<\/button>/)[0];
  assert.match(mermaidBtn, /data-i18n-tip="shareCard.diagramModalTitle"/);
  assert.match(mermaidBtn, /data-i18n-aria="shareCard.diagramModalTitle"/);
  assert.doesNotMatch(mermaidBtn, /\btitle="/);

  // Table block: title/aria plus the visible export label.
  const tableBtn = html.match(/<button[^>]*md-table-share[\s\S]*?<\/button>/)[0];
  assert.match(tableBtn, /data-i18n-title="shareCard.tableModalTitle"/);
  assert.match(tableBtn, /data-i18n-aria="shareCard.tableModalTitle"/);
  assert.match(tableBtn, /<span data-i18n="shareCard.blockExport">/);
});

test("rich chat links decorate forge objects and keep custom inline labels", () => {
  const html = md([
    "https://github.com/org/repo/pull/17?plain=1",
    "https://gitlab.example.org/group/sub/project/-/issues/9",
    "https://gitlab.com/group/project/-/merge_requests/4",
    "https://github.com/org/repo/releases/tag/v1.0.0",
    "[*发布* ==说明==](https://gitlab.com/group/project/-/releases/v2.0.0)",
    "https://github.com.evil.test/org/repo/pull/17",
  ].join("\n"), { rich: true });
  assert.match(html, /class="url chat-ref" href="https:\/\/github.com\/org\/repo\/pull\/17\?plain=1"[^>]*>PR #17<\/a>/);
  assert.match(html, />Issue #9<\/a>.*>PR #4<\/a>.*>Release v1.0.0<\/a>/);
  assert.match(html, />Release <em>发布<\/em> <mark class="rich-mark">说明<\/mark><\/a>/);
  assert.match(html, /class="url" href="https:\/\/github.com.evil.test/);
});

test("forge link labels keep an author-supplied type, including formatted types", () => {
  const html = md([
    "[PR #42](https://github.com/org/repo/pull/42)",
    "[**Issue** #9](https://github.com/org/repo/issues/9)",
    "[==release== v2](https://github.com/org/repo/releases/tag/v2)",
    "[`MR` !4](https://gitlab.com/group/project/-/merge_requests/4)",
  ].join("\n"), { rich: true });
  assert.match(html, />PR #42<\/a>/);
  assert.match(html, /><strong>Issue<\/strong> #9<\/a>/);
  assert.match(html, /><mark class="rich-mark">release<\/mark> v2<\/a>/);
  assert.match(html, /><code data-chip>MR<\/code> !4<\/a>/);
});

test("prose slashes, ordinary inline code and URI schemes remain outside the file reader", () => {
  const prose = "通过/不通过、14/14、1280/390、TSV/MD、P0/P1/P2、origin/main、feat/chat-update、GitHub/GitLab、PR/Issue/Release、2026/12/05";
  const code = ["e.text", "console.log", "os.Getwd", "window.location", "s.sup", "a.b", "origin/main", "12/12"];
  const src = [prose, code.map((word) => "`" + word + "`").join(" "),
    "[call](tel:12345) [port](localhost:8080) [mail](mailto:test@example.test)"].join("\n");
  const options = { rich: true, cwd: "/project" };
  const html = md(src, options);
  assert.doesNotMatch(html, /data-chat-file|chat-ref/);
  assert.ok(html.includes(prose));
  for (const word of code) assert.ok(html.includes(`<code data-chip>${word}</code>`));
  const files = md("`src/main.go` src/说明.md `README.md:12` [build](Makefile#L8)", options);
  assert.match(files, /data-chat-file="src\/main.go"/);
  assert.match(files, /data-chat-file="src\/说明.md"/);
  assert.match(files, /data-chat-file="README.md"[^>]*data-file-line="12"/);
  assert.match(files, /data-chat-file="Makefile"[^>]*data-file-line="8"/);
});

test("rich chat resolves only file references with an originating directory", () => {
  const text = "`src/check.go:42` · [note](README.md#L9-L10) · [log](log.txt:12) · src/tally.go · src/lib.go#L5.";
  assert.doesNotMatch(md(text, { rich: true }), /data-chat-file/);
  const html = md(text, { rich: true, cwd: "/project" });
  assert.match(html, /data-chat-file="src\/check.go"[^>]*data-file-line="42"/);
  assert.match(html, /data-chat-file="README.md"[^>]*data-file-line="9"/);
  assert.match(html, /data-chat-file="log.txt"[^>]*data-file-line="12"/);
  assert.match(html, /data-chat-file="src\/tally.go"/);
  assert.match(html, /data-chat-file="src\/lib.go"[^>]*data-file-line="5".*\.<\/p>/);
  assert.match(md("[file](node:/work/test.go#L48)", { rich: true }), /data-file-machine="node" data-file-line="48"/);
  assert.doesNotMatch(md("[external](https://example.org/notes)", { rich: true, cwd: "/project" }), /data-chat-file/);
});

test("only links known workers in prose and matching inline code", () => {
  const text = "build-check：`build-check` `build-check -n` build-check-next [label](https://example.org/build-check)";
  const link = '<a href="#/p/worker"><span class="dot working"></span>build-check</a>';
  const html = md(text, { rich: true, workers: [["build-check", link]] });
  assert.equal(html.split(link).length, 3);
  assert.match(html, /<code data-chip>build-check -n<\/code> build-check-next/);
  assert.doesNotMatch(md(text, { rich: true }), /dot working/);
});

test("rich table controls carry exact Markdown and classify narrow and wide tables", () => {
  const short = "| List | Total |\n| --- | ---: |\n| A \\| B | 12 |";
  const wide = "| A | B | C | D |\n| --- | --- | --- | --- |\n| 1 | 2 | 3 | 4 |";
  const html = md(short + "\n\n" + wide, { rich: true, shareBlocks: true });
  assert.ok(html.includes(`data-table-source="${esc(short)}"`));
  assert.match(html, /data-table-format="TSV"[^>]*>TSV<\/button>/);
  assert.match(html, /data-table-format="MD"[^>]*>MD<\/button>/);
  assert.match(html, /class="md-table-share" data-share-block="table"/);
  assert.doesNotMatch(html, /class="[^"]*md-table-copy[^"]*" data-share-block/);
  assert.doesNotMatch(md(short, { rich: true }), /data-share-block=/);
  assert.match(html, /md-table-small.*<th scope="col">List<\/th>.*<td>A \| B<\/td>/);
  assert.match(html, /md-table-wide.*md-table-scroll-hint/);
  assert.doesNotMatch(md(short), /data-table-format/);
});

test("file preview keeps source lines across tables, fences, math and CRLF", () => {
  const src = ["# Heading", "", "one", "two", "", "| A | B |", "|---|---|", "| a | b |",
    "", "```go", "package main", "```", "", "$$", "x^2", "$$", "", "- item"].join("\r\n");
  const html = md(src, { sourceLines: true });
  assert.match(html, /<h2 data-source-line="1">Heading/);
  assert.match(html, /<span data-source-line="3">one<\/span><br><span data-source-line="4">two/);
  assert.match(html, /<tr data-source-line="6"><th>A/);
  assert.match(html, /<tr data-source-line="8"><td>a/);
  assert.match(html, /<pre data-source-line="10" data-source-end="12">/);
  assert.match(html, /<div data-source-line="14" data-source-end="16" class="md-math/);
  assert.match(html, /<li data-source-line="18">item/);
  assert.doesNotMatch(md(src), /data-source-line/);
});

test("renders relative file links only in file previews", () => {
  const render = createRenderer({
    fileLinkAttrs: (_raw, escaped) => `href="#" data-path="${escaped}"`,
    imagePattern: /\.png$/,
    ...context.window.duomuHighlight.createHighlighter(esc),
  });
  const src = '[sibling](other.md) [dot](./x.md) [parent](../a%20b.md#section) '
    + '[absolute](/tmp/report.md) [site](https://example.com) [anchor](#section) [mail](mailto:hello@example.com)';
  const preview = render(src, { relativeFiles: true });
  assert.deepEqual([...preview.matchAll(/data-relative-file="([^"]+)"/g)].map(m => m[1]),
    ["other.md", "./x.md", "../a b.md"]);
  assert.match(preview, /data-path="\/tmp\/report.md"/);
  assert.match(preview, /href="https:\/\/example.com" target="_blank"/);
  assert.match(preview, /\[anchor\]\(#section\)/);
  assert.match(preview, /\[mail\]\(mailto:hello@example.com\)/);
  assert.doesNotMatch(render(src), /data-relative-file/);
});

test("file previews render relative Markdown and HTML images on the source machine", () => {
  const options = { sourceLines: true, relativeFiles: true, fileImage: {
    machine: "devbox", resolve: (path) => "/project/docs/" + path,
  } };
  const src = [
    "![](shots/desktop.png)",
    `<img src='  ./shots/mobile%20view.png  ' alt='Phone > desktop' width="260" height=160 loading="eager" onerror="alert(1)" style="display:none" />`,
    `<img src="https://example.com/figure.png?x=1&amp;y=2" alt="Figure">`,
    "[source](notes.md)",
  ].join("\n");
  const html = md(src, options);
  assert.match(html, /data-source-line="1"><button[^>]*data-img="\/project\/docs\/shots\/desktop.png" data-img-machine="devbox"/);
  assert.match(html, /data-img="\/project\/docs\/\.\/shots\/mobile view.png" data-img-machine="devbox"/);
  assert.match(html, /alt="Phone &gt; desktop" width="260" height="160"/);
  assert.doesNotMatch(html, /onerror|display:none|loading="eager"/);
  assert.match(html, /<img class="md-img" src="https:\/\/example.com\/figure.png\?x=1&amp;y=2"/);
  assert.match(html, /data-relative-file="notes.md"/);
  assert.doesNotMatch(md(src), /<img\b/);
  assert.match(md(src, { ...options, fileImage: { ...options.fileImage, machine: "" } }), /data-img-machine=""/);
});

test("file preview HTML emits only safe image attributes", () => {
  const options = { sourceLines: true, relativeFiles: true, fileImage: {
    machine: "", resolve: (path) => "/docs/" + path,
  } };
  const html = md([
    `<img src="data:image/svg+xml,foo"><img src="  javascript:alert(1).png  ">`,
    `<img src="//example.com/a.png"><img src="%2Fapi.png"><img src="x%00.png">`,
    `<img src="local.png" alt='x" onerror="bad' width="9px" height="10%" srcset="external.png 2x">`,
    "<iframe src=\"unsafe\"></iframe>",
    "`<img src='inline.png'>`",
    "```html", "<img src='fenced.png'>", "```",
  ].join("\n"), options);
  assert.equal((html.match(/<img\b/g) || []).length, 1);
  assert.match(html, /<img class="md-img" alt="x&quot; onerror=&quot;bad">/);
  assert.doesNotMatch(html, /<iframe|srcset=|width=|height=|data-img-url=/);
});

test("file preview scans successive and unclosed image tags within one second", () => {
  const options = { fileImage: { machine: "", resolve: (path) => "/docs/" + path } };
  const unclosed = '<img x '.repeat(20_000);
  const valid = '<img src="a.png"> '.repeat(5_000);
  const start = performance.now();
  const literal = md(unclosed + ">" + valid, options);
  const openOnly = md(unclosed, options);
  const elapsed = performance.now() - start;
  assert.equal((literal.match(/<img\b/g) || []).length, 5_000);
  assert.doesNotMatch(openOnly, /<img\b/);
  assert.ok(elapsed < 1_000, `image scan took ${elapsed.toFixed(0)} ms`);
});

test("preview images stay out of other Markdown attributes", () => {
  const tag = `<img src="shot.png" alt="screenshot">`;
  const html = md(`[link](https://example.com/${tag}) ![${tag}](other.png)`, {
    relativeFiles: true, fileImage: { machine: "", resolve: (path) => "/docs/" + path },
  });
  assert.doesNotMatch(html, /(?:href|alt)="[^"]*<button/);
  assert.equal((html.match(/<img\b/g) || []).length, 2);
});

test("an HTML image in a Markdown link uses its alt text as the link label", () => {
  const tag = `<img src="shot.png" alt="UI &amp; UX">`;
  const html = md(`[${tag}](https://example.com/) [${tag}](notes.md)`, {
    relativeFiles: true, fileImage: { machine: "", resolve: (path) => "/docs/" + path },
  });
  assert.match(html, /<a href="https:\/\/example.com\/"[^>]*>UI &amp; UX<\/a>/);
  assert.match(html, /data-relative-file="notes.md">UI &amp; UX<\/a>/);
  assert.doesNotMatch(html, /<button/);
});

test("renders validated inbox links in the current app tab", () => {
  const { inboxLink } = context.window.duomuMarkdown;
  const href = "#/inbox/github/owner%2Frepo%23412?draft=e12";
  assert.equal(inboxLink(href).id, "owner/repo#412");
  assert.equal(inboxLink(href).draft, "e12");
  assert.equal(md(`[打开草稿](${href})`), `<p><a href="${href}">打开草稿</a></p>`);
  for (const invalid of [
    "#/inbox/github/%FF", "#/inbox/larkx/%0D", "#/inbox/larkx/c?next=https://example.com",
    "#/inbox/unknown/c", "#/inbox/github/%", "#/inbox/larkx/c&quot;onclick=x",
  ]) {
    assert.equal(inboxLink(invalid), null, invalid);
    assert.doesNotMatch(md(`[打开草稿](${invalid})`), /href="#\/inbox/);
  }
});

test("app inbox routes accept other extensions without expanding Markdown or reminder links", () => {
  const { inboxLink } = context.window.duomuMarkdown;
  const href = "#/inbox/example-addon/team%2Fnotes";
  assert.equal(inboxLink(href, { extension: true }).id, "team/notes");
  assert.equal(inboxLink(href, { extension: true }).channel, "example-addon");
  assert.equal(inboxLink(href), null);
  assert.equal(inboxLink(href + "?draft=e42", { extension: true }), null);
  assert.equal(inboxLink(href + "/om_root", { extension: true }), null);
});

test("Today reaches the exact extension conversation when its ID contains reserved characters", () => {
  const source = readAppSource();
  const start = source.indexOf("  function workbenchInboxAttention(");
  const end = source.indexOf("  function workbenchAgenda(", start);
  assert.ok(start >= 0 && end > start);
  const { inboxLink } = context.window.duomuMarkdown;
  const chat = "team/project(a)!";
  const conv = { id: "example-addon:" + chat, chat, ext: "example-addon", kind: "dm", name: "记录" };
  const ctx = vm.createContext({
    wbMessages: { show: () => [conv], alert: () => false },
    inboxList: { present: (value) => value }, autoData: {},
    inboxLink, legacyInboxPath: "#/auto/inbox",
  });
  vm.runInContext(source.slice(start, end), ctx);
  const [row] = ctx.workbenchInboxAttention();
  assert.equal(row.href, "#/inbox/example-addon/team%2Fproject%28a%29%21");
  assert.equal(inboxLink(row.href, { extension: true }).id, chat);
});

test("Feishu topic links carry the root message in their own segment", () => {
  const { inboxLink } = context.window.duomuMarkdown;
  const href = "#/inbox/larkx/oc_1/om_root?draft=e12";
  assert.equal(inboxLink(href).topic, "om_root");
  assert.equal(inboxLink(href).draft, "e12");
  assert.equal(md(`[打开话题](${href})`), `<p><a href="${href}">打开话题</a></p>`);
  assert.equal(inboxLink("#/inbox/github/item/om_root"), null);
  assert.equal(inboxLink("#/inbox/lark-bot/oc_1/om_root"), null);
  assert.equal(inboxLink("#/inbox/larkx/oc_1/om_root?extra=1"), null);
});

test("Markdown file links distinguish locked hosts, preferred paths, and URLs", () => {
  assert.match(reply("[T](node-1:/a/b.md)"), /data-path="\/a\/b.md" data-file-machine="node-1">T/);
  assert.match(reply("[T](node-1:/a/b.png)"), /data-path="\/a\/b.png" class="img-link" data-file-machine="node-1"/);
  assert.match(reply("[T](hub:/a/b.md)"), /data-file-machine="hub"/);
  for (const href of ["/a/b.md", "file:///a/b.md"]) {
    assert.match(reply(`[T](${href})`), /data-path="\/a\/b.md" data-file-fallback="1"/);
  }
  assert.match(reply("[T](https://x/y)"), /href="https:\/\/x\/y"/);
  for (const href of ["javascript:/a", "data:/a", "mailto:/a", "file:/a", "node-1://a/b.md",
    "node:~/a.md", "bad name:/a.md", "node-1:/a b.md", "node-1:/a%20b.md", "node-1:/a%00b.md"]) {
    assert.doesNotMatch(reply(`[T](${href})`), /<a\b/, href);
  }
});

test("links absolute and home directory paths in inline code", () => {
  for (const path of ["/work/docs/", "~/repo/docs/", "~/工作/"]) {
    assert.ok(reply("`" + path + "`").includes(`data-path="${path}"`));
  }
  for (const path of ["../docs/", "docs/", "/work/../", "//example.test/docs/"]) {
    assert.doesNotMatch(reply("`" + path + "`"), /data-path=/);
  }
});

test("markdown render cache invalidates when the dictionary generation changes", () => {
  const c = vm.createContext({ window: {}, URL });
  for (const file of ["icons.js", "markdown.js", "rich-content.js", "highlight.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), c);
  }
  let dictVer = 0;
  let blockLabel = "出图";
  c.DuomuI18n = {
    getLang: () => "en",
    dictVersion: () => dictVer,
    // Only the block-export label varies with the (lazy) dictionary generation.
    t: (key, _vars, fallback) => (key === "shareCard.blockExport" ? blockLabel : (fallback ?? key)),
  };
  const localMd = c.window.duomuMarkdown.createRenderer({
    fileLinkAttrs: (p, e) => `href="#" data-path="${e}"`,
    filePattern: /(?!)/g, imagePattern: /\.(png|jpg)$/, thumbnailURL: () => "",
    ...c.window.duomuHighlight.createHighlighter(c.window.duomuMarkdown.esc),
  });
  const src = "```go\npackage main\n```";
  const before = localMd(src, { copyCode: true, shareBlocks: true });
  assert.match(before, /出图/, "pre-lazy render uses the fallback copy");

  // Lazy dictionary arrives: generation advances and the label becomes English.
  dictVer += 1;
  blockLabel = "Image";
  const after = localMd(src, { copyCode: true, shareBlocks: true });
  assert.match(after, /Image/, "post-load render reflects the new dictionary");
  assert.doesNotMatch(after, /出图/, "stale pre-load HTML is not reused");

  // Unchanged generation reuses the cached HTML.
  assert.equal(localMd(src, { copyCode: true, shareBlocks: true }), after);
});

test("bare URLs in messages keep their scheme so http and https stay distinguishable", () => {
  for (const [src, href, label] of [
    ["表格 https://example.larkoffice.com/sheets/abc?sheet=1 见", "https://example.larkoffice.com/sheets/abc?sheet=1", "https://example.larkoffice.com/sheets/abc?sheet=1"],
    ["旧站 http://example.com/docs/ 别用", "http://example.com/docs/", "http://example.com/docs"],
  ]) {
    const html = md(src);
    const link = html.match(/<a class="url" href="([^"]+)"[^>]*title="([^"]+)"[^>]*>([^<]+)<\/a>/);
    assert.ok(link, html);
    assert.equal(link[1], href);
    assert.equal(link[2], href);
    assert.equal(link[3], label);
  }
  const { replaceBareLinks } = context.window.duomuMarkdown;
  const verbatim = replaceBareLinks(esc("旧站 http://example.com/docs/ 别用"), (html) => html, true);
  assert.match(verbatim, />http:\/\/example\.com\/docs\/<\/a>/);
});

test("inline dollar math rejects currency pairs while keeping genuine formulas", () => {
  const currency = reply([
    "- Opus 5.5：约 $452，表里写的约 400$，高 13%",
    "- Sol：约 $226，表里写的约 240$，低 6%",
  ].join("\n"));
  assert.doesNotMatch(currency, /md-math/);
  assert.match(currency, /约 \$452，表里写的约 400\$，高 13%/);
  assert.match(currency, /约 \$226，表里写的约 240\$，低 6%/);

  const mixed = reply("约 $452，表里写的约 400$，公式 $x^2$ 与 $\\alpha + \\beta$ 和 $2^n + 1$\n\n$$a^2 + b^2 = c^2$$");
  assert.match(mixed, /约 \$452，表里写的约 400\$/);
  assert.equal((mixed.match(/<span class="md-math(?:\s|")/g) || []).length, 3);
  assert.match(mixed, /<div class="md-math-block\b/);
});

test("file preview and plain markdown follow CommonMark fence length, tilde, diff and indent rules", () => {
  const previewOpts = { sourceLines: true, relativeFiles: true };

  // 4-backtick diff fence containing a 1-space context line with 3 backticks.
  const fourTickDiff = [
    "````diff",
    "@@ -10,4 +10,5 @@",
    " EOF",
    " ```",
    "-- old command",
    "+- new command",
    "````",
    "",
    "Trailing prose",
  ].join("\n");
  for (const html of [md(fourTickDiff, previewOpts), md(fourTickDiff)]) {
    assert.equal((html.match(/<pre\b/g) || []).length, 1);
    assert.doesNotMatch(html, /<p>[^<]*`<pre|<span[^>]*>`<pre/);
    assert.match(html, /<code data-lang="diff">[\s\S]* EOF\n ```\n<span class="hl-del">-- old command<\/span>\n<span class="hl-add">\+- new command<\/span><\/code><\/pre>/);
    assert.match(html, /Trailing prose<\/(?:span|p)>/);
  }
  const fourTickPreview = md(fourTickDiff, previewOpts);
  assert.match(fourTickPreview, /<pre data-source-line="1" data-source-end="7">/);
  assert.match(fourTickPreview, /<span data-source-line="9">Trailing prose<\/span>/);
  assert.doesNotMatch(fourTickPreview, /md-code/);

  // Tilde fence containing backtick lines and shorter tilde lines.
  const tildeDiff = [
    "~~~~diff",
    " ```",
    " ~~~",
    "+added line",
    "~~~~",
  ].join("\n");
  const tildeHtml = md(tildeDiff, previewOpts);
  assert.equal((tildeHtml.match(/<pre\b/g) || []).length, 1);
  assert.match(tildeHtml, /<pre data-source-line="1" data-source-end="5"><code data-lang="diff"> ```\n ~~~\n<span class="hl-add">\+added line<\/span><\/code><\/pre>/);

  // 3-backtick diff fence must not close on +/- backtick lines, mid-line backticks, or 4-space indented backticks.
  const diffWithTicks = [
    "```diff",
    "-```sh",
    "+```bash",
    " echo ```inline",
    "    ```",
    "-```",
    "+```",
    "```",
  ].join("\n");
  const diffHtml = md(diffWithTicks, previewOpts);
  assert.equal((diffHtml.match(/<pre\b/g) || []).length, 1);
  assert.match(diffHtml, /<pre data-source-line="1" data-source-end="8"><code data-lang="diff"><span class="hl-del">-```sh<\/span>\n<span class="hl-add">\+```bash<\/span>\n echo ```inline\n    ```\n<span class="hl-del">-```<\/span>\n<span class="hl-add">\+```<\/span><\/code><\/pre>/);

  // Indented fence (0-3 spaces) strips up to the opening indentation width.
  const indented = [
    "  ```diff",
    "  +added",
    "   context",
    "    four-spaces",
    "  ```",
    "After",
  ].join("\n");
  const indentedHtml = md(indented, previewOpts);
  assert.match(indentedHtml, /<pre data-source-line="1" data-source-end="5"><code data-lang="diff"><span class="hl-add">\+added<\/span>\n context\n  four-spaces<\/code><\/pre><p><span data-source-line="6">After<\/span><\/p>/);

  // Per CommonMark §4.5, a 1-space indented ``` closes a 3-backtick fence cleanly without stray spaces,
  // and inline triple-backtick code on one line never opens a fenced block.
  const threeTickClosed = md("```diff\n EOF\n ```\noutside\n```", previewOpts);
  assert.match(threeTickClosed, /<pre data-source-line="1" data-source-end="3"><code data-lang="diff"> EOF<\/code><\/pre><p><span data-source-line="4">outside<\/span><\/p>/);
  const inlineTriple = md("```inline``` stays prose\nnext line", previewOpts);
  assert.doesNotMatch(inlineTriple, /<pre\b/);
  assert.match(inlineTriple, /<code data-chip>inline<\/code> stays prose/);
});

test("markdown syntax highlighter respects multi-backtick and tilde fences", () => {
  const { highlightCode } = context.window.duomuHighlight.createHighlighter(esc);
  const src = [
    "# Title",
    "````diff",
    " EOF",
    " ```",
    "+kept inside",
    "````",
    "~~~sh",
    "echo ```",
    "~~~",
    "## After",
  ].join("\n");
  const html = highlightCode(src, "md");
  const blocks = [...html.matchAll(/<span class="hl-s">([\s\S]*?)<\/span>/g)].map((m) => m[1]);
  assert.equal(blocks.length, 2);
  assert.equal(blocks[0], "````diff\n EOF\n ```\n+kept inside\n````");
  assert.equal(blocks[1], "~~~sh\necho ```\n~~~");
  assert.match(html, /<span class="hl-fn"># Title<\/span>/);
  assert.match(html, /<span class="hl-fn">## After<\/span>/);
});
