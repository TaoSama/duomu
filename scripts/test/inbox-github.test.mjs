import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({
  AbortController, URL, document: {},
  matchMedia: () => ({ matches: false }),
  duomuIcons: { svg: () => "" },
  duomuExt: { logo: () => "" },
});
const window = context;
context.window = window;
for (const file of ["markdown.js", "rich-content.js", "inbox-list.js", "inbox-github-read.js", "inbox-github.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}

async function renderDetail(detail, type = "Issue") {
  const item = {
    id: "example/shop/issues/7", repo: "example/shop", number: 7, type,
    title: "Example", why: "仓库有新建的 Issue", kind: "new_issue", version: "1", needs_me: true,
  };
  const stage = { closest: () => null };
  const root = {
    addEventListener() {},
    querySelector: (selector) => selector === ".gh-stage" ? stage : null,
  };
  const inbox = window.duomuGitHubInbox.bind(root, {
    api: async (url, { body }) => {
      assert.equal(url, "/api/inbox/channel/github/detail");
      assert.equal(body.id, item.id);
      assert.equal(body.login, "owner");
      return detail;
    },
    active: () => true,
    esc: window.duomuMarkdown.esc,
    shortTime: () => "",
  });
  const channel = { on: true, view: { at: "now", login: "owner", items: [item] } };
  const channels = { help: "", nav: "" };
  inbox.draw(channel, channels);
  await new Promise(setImmediate);
  inbox.draw(channel, channels, true);
  return stage.innerHTML;
}

test("GitHub detail renders Markdown from the detail response as external content", async () => {
  const html = await renderDetail({
    state: "open",
    body: "<!-- template note -->\n\n**Steps**\n\n- Open the inbox.\n\n<img src=x>",
    activity: [{ actor: "alice", text: "Updated the issue" }],
  });
  assert.match(html, /class="gh-sec gh-body"[\s\S]*<strong>Steps<\/strong>[\s\S]*<li>Open the inbox\.<\/li>/);
  assert.match(html, /&lt;img src=x&gt;[\s\S]*最近动态[\s\S]*Updated the issue/);
  assert.doesNotMatch(html, /template note|<img\b/);
});

test("GitHub detail without a description omits the body section", async () => {
  for (const body of [undefined, "", "  \n <!-- template only --> \n"]) {
    const html = await renderDetail({ state: "open", body });
    assert.match(html, /开放中/);
    assert.doesNotMatch(html, /gh-body/);
  }
});

test("GitHub hides prose comments and preserves code with HTML comment delimiters", async () => {
  const html = await renderDetail({ state: "open", body: [
    "<!-- hidden template", "```example", "-->", "",
    "  ````html", "  <!-- open", "  ````", "",
    "The steps between fences stay visible.", "",
    "~~~html", "close -->", "<!-- keep fenced -->", "~~~", "",
    "Inline ``code with a ` and <!-- keep inline -->``.", "",
    "```<!-- keep at line start -->```", "",
    "Visible <!-- hidden inline --> paragraph.", "",
    "<!-- unfinished", "Still visible.",
  ].join("\n") });
  assert.match(html, /<pre><code>&lt;!-- open<\/code><\/pre>/);
  assert.match(html, /The steps between fences stay visible\./);
  assert.match(html, /<pre><code>close --&gt;\n&lt;!-- keep fenced --&gt;<\/code><\/pre>/);
  assert.match(html, /<code[^>]*>code with a ` and &lt;!-- keep inline --&gt;<\/code>/);
  assert.match(html, /<code[^>]*>&lt;!-- keep at line start --&gt;<\/code>/);
  assert.match(html, /Visible +paragraph\./);
  assert.match(html, /&lt;!-- unfinished<br>Still visible\./);
  assert.doesNotMatch(html, /hidden template|hidden inline/);
});

test("GitHub renders web links without internal or unsupported links", async () => {
  const html = await renderDetail({ state: "open", body: [
    "[Script URI](javascript:void(0)) [Data URI](data:text/plain,example)",
    "[Inbox](#/inbox/github/example%237) [Local file](/example/file.md)",
    "[Reproduction](https://example.com/repro)",
  ].join("\n\n") });
  const links = html.match(/<a\b[^>]*>/g);
  assert.deepEqual(links, ['<a href="https://example.com/repro" target="_blank" rel="noopener noreferrer">']);

});

test("GitHub Issue and PR bodies and comments render multiple images with lightbox controls", async () => {
  for (const type of ["Issue", "PullRequest"]) {
    const html = await renderDetail({
      state: "open",
      body: '<img width="868" height="188" alt="body &amp; detail" src="https://example.com/attachment" />'
        + '\n\n![second](http://example.org/second.png)',
      activity: [{ actor: "alice", text: 'Screenshot\n\n![comment](https://example.com/comment.png)' }],
    }, type);
    assert.equal([...html.matchAll(/class="md-img-btn"/g)].length, 3);
    assert.match(html, /<img class="md-img" src="https:\/\/example\.com\/attachment" alt="body &amp; detail" width="868" height="188" loading="lazy">/);
    assert.match(html, /data-img-url="http:\/\/example\.org\/second\.png" data-img-alt="second"/);
    assert.match(html, /class="gh-tl-body msg"[^]*<img class="md-img" src="https:\/\/example\.com\/comment\.png" alt="comment"/);
  }
});

test("GitHub image rendering accepts only HTTP(S) URLs and allowed attributes", async () => {
  const html = await renderDetail({
    state: "open",
    body: [
      "<img src='https://example.com/ok?a=1&amp;b=2' ALT='&quot; onerror=&quot;evil' onerror=evil style='position:fixed' srcset='https://example.org/ignored' width='100%' height='-5'>",
      "<img src='javascript:evil()'>",
      "<img src='java&#x73;cript:evil()'>",
      "<img src='//example.com/no-scheme'>",
      "<img src='/local.png'>",
      "<img src='data:image/png;base64,AAA'>",
      "<img src='https://user:password@example.com/credentials'>",
      "![bad](javascript:evil()) ![local](/local.png)",
      "`<img src='https://example.com/inline-code'>`",
      "<script>alert(1)</script>",
    ].join("\n\n"),
  });
  const images = html.match(/<img\b[^>]*>/g);
  assert.deepEqual(images, [
    '<img class="md-img" src="https://example.com/ok?a=1&amp;b=2" alt="&quot; onerror=&quot;evil" loading="lazy">',
  ]);
  assert.doesNotMatch(html, /<script|data-path=|href="javascript:/);
});

test("GitHub shows truncation while polling without serializing the detail", async () => {
  const html = await renderDetail({
    state: "open",
    body: "Description preview.",
    body_truncated: true,
    toJSON() { assert.fail("polling serialized the detail"); },
    activity: [{ actor: "alice", text: "Activity after the description" }],
  });
  assert.match(html, /Description preview\.[\s\S]*正文较长，其余内容请在 GitHub 查看。[\s\S]*Activity after the description/);
});

test("switching from GitHub replaces the channel list and preserves the detail host", () => {
  const makeSplit = (rowsSelector) => {
    const rows = {};
    const list = { querySelector: (selector) => selector === rowsSelector ? rows : null };
    const column = { isEqualNode: () => false };
    const detail = { previousSibling: column };
    const querySelector = (selector) => selector === ".inbox-list" ? list : selector === "#inbox-detail" ? detail : null;
    return { column, detail, querySelector };
  };
  const previous = makeSplit("[data-gh-rows]"), next = makeSplit("#inbox-rows");
  previous.className = "inbox-split github-split";
  next.className = "inbox-split";
  previous.column.remove = () => { previous.detail.previousSibling = null; };
  previous.insertBefore = (fragment, reference) => {
    assert.equal(reference, previous.detail);
    assert.equal(previous.detail.previousSibling, null);
    previous.detail.previousSibling = fragment.nodes[0];
  };
  const root = { querySelector: (selector) => selector === ".inbox-split" ? previous : null };
  const html = '<div class="inbox-split"><div class="inbox-col"><div class="inbox-list"><ul id="inbox-rows"></ul></div></div><div id="inbox-detail"></div></div>';
  const globals = { window: {}, document: {
    createElement: () => ({
      set innerHTML(markup) { assert.equal(markup, html); },
      content: { querySelector: (selector) => selector === ".inbox-split" ? next : null },
    }),
    createDocumentFragment: () => ({ append(...nodes) { this.nodes = nodes; } }),
  } };
  vm.runInNewContext(readFileSync(new URL("../../web/inbox-history.js", import.meta.url), "utf8"), globals);

  assert.equal(globals.window.duomuInboxHistory.patchList(root, html, false), true);
  assert.equal(previous.className, "inbox-split");
  assert.equal(previous.detail.previousSibling, next.column);
});
