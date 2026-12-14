import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

test("chat file cards escape metadata and use the existing preview click handler", () => {
  const listeners = new Map(), opens = [], galleries = [], lightboxes = [];
  const shared = {
    $: () => ({ addEventListener() {} }),
    md: () => "<p>Reply text</p>",
    imagesIn: () => "",
    inboxLink: () => null,
    machineName: (id) => id === "node-2" ? "Build node" : id,
    dragGrip: () => {},
    state: { machines: [{ id: "node-2", name: "Build node" }] },
    openFile: (...args) => opens.push(args),
    collectGallery: (_, item) => { galleries.push(item); return { items: [item], index: 0 }; },
    openLightbox: (...args) => lightboxes.push(args),
  };
  const context = vm.createContext({
    collieApp: { register: (fn) => {
      const module = fn(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
    window: {},
    document: { addEventListener: (event, handler) => listeners.set(event, handler) },
    MutationObserver: class { observe() {} },
    collieHTMLSelection: { bindSwipe() {} },
    addEventListener() {},
    setInterval() {},
  });
  function load(name) {
    vm.runInContext(readFileSync(new URL("../../web/" + name, import.meta.url), "utf8"), context);
  }
  load("icons.js");
  shared.ico = context.window.collieIcons.svg;
  load("markdown.js");
  shared.esc = context.window.collieMarkdown.esc;
  load("app-file-fetch.js");
  load("app-file-feedback-message-actions.js");
  load("app-file-preview-controls.js");

  const html = shared.talkHTML({ id: "e1", machine: "node-2", files: [
    { name: 'Report "</a>.md', path: '/reports/Read "me".md', machine: "" },
    { name: "Chart.PNG", path: "/reports/chart.png", machine: "node&1" },
    { name: "Trends.html", path: "/reports/trends.html", machine: "node-2", fallback: true },
    { name: "check.go", path: "/reports/check.go", machine: "" },
    { name: "Makefile", path: "/reports/Makefile", machine: "" },
  ] }, {});
  assert.match(html, /data-file-origin="node-2"/);
  assert.match(html, /<p>Reply text<\/p><ul class="reply-files" role="list">/);
  assert.match(html, /data-path="\/reports\/Read &quot;me&quot;\.md" data-file-machine=""/);
  assert.match(html, /Report &quot;&lt;\/a&gt;\.md/);
  assert.match(html, /class="fpath reply-file img-link"[^>]+data-file-machine="node&amp;1"/);
  const cards = [...html.matchAll(/<li>(<a class="fpath reply-file[^]*?<\/a>)<\/li>/g)].map(([, card]) => card);
  assert.equal(cards.length, 5);
  for (const [index, [icon, machine, label]] of [
    ["file-text", "hub", "MD"], ["image", "node&amp;1", "PNG"],
    ["globe", "Build node", "HTML"], ["file-code", "hub", "GO"],
  ].entries()) {
    const card = cards[index];
    assert.ok(card.includes(shared.ico(icon)));
    assert.ok(card.includes(`<span class="reply-file-machine">${machine} ·</span>${label}</span>`));
    assert.ok(card.includes(shared.ico("arrow-up-right", "reply-file-open")));
  }
  assert.match(cards[2], /data-file-machine="node-2" data-file-fallback="1"/);
  assert.doesNotMatch(cards[0], /data-file-fallback/);
  assert.doesNotMatch(cards[4], /reply-file-meta/);
  for (const [file, machine, label] of [
    [{ name: "a.json", path: "/reports/a.json" }, "hub", "JSON"],
    [{ name: "index.html", path: "/reports/index.html", machine: "node-2" }, "Build node", "HTML"],
  ]) {
    const single = shared.talkHTML({ files: [file] }, {});
    assert.equal((single.match(/<li>/g) || []).length, 1);
    assert.ok(single.includes('<span class="reply-file-machine">' + machine + ' ·</span>' + label + '</span>'));
  }
  for (const file of [
    { path: "/reports/legacy.md" },
    { name: ".env", path: "/reports/.env" },
    { name: ".bashrc", path: "/reports/.bashrc" },
  ]) {
    const single = shared.talkHTML({ files: [file] }, {});
    assert.ok(single.includes('data-path="' + file.path + '"'));
    assert.doesNotMatch(single, /reply-file-meta/);
  }
  assert.doesNotMatch(shared.talkHTML({ id: "legacy" }, {}), /reply-files/);

  function click(path, machine, fallback, origin) {
    const link = { dataset: { path, fileMachine: machine, fileFallback: fallback },
      closest: (selector) => selector === ".msg" && origin ? { dataset: { fileOrigin: origin } } : null };

    let prevented = false;
    listeners.get("click")({
      target: { closest: (selector) => selector === "a.fpath" ? link : null },
      preventDefault: () => { prevented = true; },
    });
    assert.equal(prevented, true);
  }
  click("/reports/Read me.md", "");
  assert.equal(opens[0][0], "/reports/Read me.md");
  assert.equal(opens[0][1], false);
  assert.equal(opens[0][2].machine, "");
  click("/reports/trends.html", "node-2", "1");
  assert.equal(opens[1][0], "/reports/trends.html");
  assert.equal(opens[1][2].machine, "node-2");
  assert.equal(opens[1][2].fallback, true);
  click("/reports/chart.png", "node&1");
  assert.equal(galleries[0].path, "/reports/chart.png");
  assert.equal(galleries[0].machine, "node&1");
  assert.equal(lightboxes[0][0][0], galleries[0]);

  click("/reports/notes.md", undefined, "1", "node-2");
  assert.equal(opens[2][2].machine, "node-2");
  assert.equal(opens[2][2].fallback, true);
  click("/reports/notes.md", "BUILD NODE", undefined, "node-1");
  assert.equal(opens[3][2].machine, "node-2");
  assert.equal(opens[3][2].fallback, false);
  click("/reports/notes.md", "LOCAL");
  click("/reports/notes.md", "unknown");
  assert.equal(opens[4][2].machine, "");
  assert.equal(opens[5][2].machine, "unknown");
  assert.equal(opens[5][2].fallback, false);
});

test("Feishu link attachments render as file cards for the Feishu reader", () => {
  const shared = {
    $: () => ({ addEventListener() {} }),
    md: () => "<p>Reply text</p>",
    imagesIn: () => "",
    inboxLink: () => null,
    machineName: (id) => id,
    dragGrip: () => {},
    state: { machines: [] },
    tx: (key, zh) => zh,
  };
  const context = vm.createContext({
    collieApp: { register: (fn) => {
      const module = fn(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
    window: {},
    document: { addEventListener() {} },
    MutationObserver: class { observe() {} },
    collieHTMLSelection: { bindSwipe() {} },
    addEventListener() {},
    setInterval() {},
  });
  context.globalThis = context;
  const load = (name) => vm.runInContext(readFileSync(new URL("../../web/" + name, import.meta.url), "utf8"), context);
  load("icons.js");
  shared.ico = context.window.collieIcons.svg;
  load("markdown.js");
  shared.esc = context.window.collieMarkdown.esc;
  context.collieIcons = context.window.collieIcons;
  load("lark-doc-icons.js");
  context.collieLarkDocIcons = context.window.collieLarkDocIcons;
  load("inbox-message.js");
  context.collieInboxMessage = context.window.collieInboxMessage;
  load("app-lark-artifact-core.js");
  load("app-file-fetch.js");
  load("app-file-feedback-message-actions.js");

  const doc = "https://team.feishu.cn/docx/doc1?from=chat&a=1";
  const html = shared.talkHTML({ id: "e9", files: [
    { name: "", url: doc, provider: "feishu", kind: "docx" },
    { name: '周报 "<b>"', url: "https://team.feishu.cn/sheets/sht1", provider: "feishu", kind: "sheet" },
    { name: "report.md", path: "/reports/report.md", machine: "" },
  ] }, {});
  const cards = [...html.matchAll(/<li>(<a [^]*?<\/a>)<\/li>/g)].map(([, card]) => card);
  assert.equal(cards.length, 3);
  // The inbox's link card, titled by the message until the preview arrives.
  assert.match(cards[0], /^<a class="im-link-card reply-file-lark" href="https:\/\/team\.feishu\.cn\/docx\/doc1\?from=chat&amp;a=1" target="_blank" rel="noopener noreferrer" data-lark-url="[^"]+" data-lark-kind="docx"/);
  assert.ok(cards[0].includes(context.collieLarkDocIcons.svg("docx")));
  assert.ok(cards[0].includes('<strong class="im-link-title">飞书文档</strong>'));
  assert.doesNotMatch(cards[0], /im-link-meta|fpath|data-path|data-lark-title/);
  assert.ok(cards[1].includes('<strong class="im-link-title">周报 &quot;&lt;b&gt;&quot;</strong>'));
  assert.ok(cards[1].includes('<span class="im-link-meta"><span class="im-link-seg">飞书电子表格</span></span>'));
  assert.match(cards[1], /data-lark-title="周报 &quot;&lt;b&gt;&quot;"/);
  assert.ok(cards[1].includes(context.collieLarkDocIcons.svg("sheet")));
  assert.match(cards[2], /^<a class="fpath reply-file"/);
});

test("Markdown image links only use their own machine-scoped target", () => {
  const app = readAppSource();
  const start = app.indexOf("  const IMG_PATH ="), end = app.indexOf("  // Markdown as one plain line", start);
  const imagesIn = vm.runInNewContext(app.slice(start, end) + "\nimagesIn", { thumbBtn: (path) => path });
  const html = imagesIn("[Locked](node-1:/reports/chart.png) [Preferred](/reports/plot.png) /reports/bare.png");
  assert.equal(html, '<span class="thumbs">/reports/bare.png</span>');
});

function codeCopyFixture(overrides = {}) {
  const listeners = new Map(), timers = new Map();
  const copiedText = [], toasts = [], attributes = new Set();
  const source = "first\n  <&>\n";
  const block = { querySelector: (selector) => selector === "pre > code" ? { textContent: source } : null };
  const label = { textContent: "复制" };
  const button = {
    closest: (selector) => selector === ".md-code" ? block : null,
    querySelector: (selector) => selector === "span" ? label : null,
    removeAttribute: (name) => attributes.delete(name),
    toggleAttribute: (name, force) => force ? attributes.add(name) : attributes.delete(name),
  };
  let ok, timerId = 0;
  const shared = {
    $: () => ({ addEventListener() {} }),
    dragGrip() {},
    async copyText(text) { copiedText.push(text); return ok; },
    toast: (...args) => toasts.push(args),
    ...overrides,
  };
  const context = vm.createContext({
    collieApp: { register(fn) {
      const module = fn(shared);
      module.next();
      module.next();
    } },
    document: { addEventListener: (event, handler) => listeners.set(event, handler) },
    addEventListener() {},
    collieHTMLSelection: { bindSwipe() {} },
    setTimeout(callback, delay) { timers.set(++timerId, { callback, delay }); return timerId; },
    clearTimeout: (id) => timers.delete(id),
  });
  vm.runInContext(readFileSync(new URL("../../web/app-file-preview-controls.js", import.meta.url), "utf8"), context);

  async function dispatch(match, element) {
    let prevented = false;
    listeners.get("click")({
      target: { closest: (selector) => selector === match ? element : null },
      preventDefault() { prevented = true; },
    });
    await Promise.resolve();
    return prevented;
  }
  async function click(result) {
    ok = result;
    await dispatch(".md-code-copy", button);
  }
  return { click, dispatch, timers, label, attributes, copiedText, source, toasts };
}

test("code copy shows success and resets after 1500 ms", async () => {
  const { click, timers, label, attributes, copiedText, source, toasts } = codeCopyFixture();
  await click(true);
  assert.deepEqual(copiedText, [source]);
  assert.equal(label.textContent, "已复制");
  assert.ok(attributes.has("data-copied"));
  assert.deepEqual(toasts, [["已复制代码", ""]]);
  const [firstTimer] = timers.keys();
  await click(true);
  assert.equal(timers.size, 1);
  assert.equal(timers.has(firstTimer), false);
  const [{ callback, delay }] = timers.values();
  assert.equal(delay, 1500);
  callback();
  assert.equal(label.textContent, "复制");
  assert.equal(attributes.has("data-copied"), false);
});

test("failed code copy clears a previous success and shows the failure toast", async () => {
  const { click, timers, label, attributes, toasts } = codeCopyFixture();
  await click(true);
  assert.ok(attributes.has("data-copied"));
  await click(false);
  assert.equal(label.textContent, "复制");
  assert.equal(attributes.has("data-copied"), false);
  assert.equal(timers.size, 0);
  assert.deepEqual(toasts.at(-1), ["复制失败", "attn"]);
});


test("table buttons copy the original Markdown and quote multiline TSV cells", async () => {
  const copied = [], toasts = [];
  const { dispatch } = codeCopyFixture({
    async copyText(text) { copied.push(text); return copied.length === 1; },
    toast: (...args) => toasts.push(args),
  });
  const markdown = '| Name | Value |\n| --- | --- |\n| A | One<br>Two |';
  const table = { rows: [["Name", "Value"], ["A", 'One\n"Two"']].map((row) => ({
    cells: row.map((innerText) => ({ innerText })),
  })) };
  const region = {
    dataset: { tableSource: markdown },
    querySelector: (selector) => selector === "table" ? table : null,
  };
  for (const tableFormat of ["MD", "TSV"]) {
    await dispatch(".md-table-copy", {
      dataset: { tableFormat },
      closest: (selector) => selector === ".rich-table" ? region : null,
    });
  }
  assert.deepEqual(copied, [markdown, 'Name\tValue\nA\t"One\n""Two"""']);
  assert.deepEqual(toasts, [["已复制表格", ""], ["复制失败", "attn"]]);
});

test("relative chat file clicks forward the machine, drawer origin and line from a root cwd", async () => {
  const opens = [];
  const { dispatch } = codeCopyFixture({
    runOpen: { root: "root-message" },
    relativeFilePath(source, path) {
      assert.equal(source, "/");
      return source + path;
    },
    openFile: (...args) => opens.push(args),
  });
  const prevented = await dispatch("a.fpath", {
    dataset: { chatFile: "etc/config.txt", fileLine: "42" },
    closest(selector) {
      if (selector === ".msg") return { dataset: { fileCwd: "/", fileOrigin: "test-node" } };
      return selector === "#run-thread" ? {} : null;
    },
  });
  const [[path, history, { machine, origin, line }]] = opens;
  assert.equal(prevented, true);
  assert.deepEqual([path, history, machine, origin, line], ["/etc/config.txt", false, "test-node", "run:root-message", 42]);
});

test("reader reveals the line selected in a relative file reference", () => {
  const app = readAppSource();
  const start = app.indexOf("  function locateFileLine"), end = app.indexOf("  async function openFile", start);
  assert.ok(start >= 0 && end > start);
  const locate = vm.runInNewContext(app.slice(start, end) + "\nlocateFileLine");
  const rangeStart = app.indexOf("  function locateFileRange"), rangeEnd = app.indexOf("  function renderCiteStale", rangeStart);
  assert.ok(rangeStart >= 0 && rangeEnd > rangeStart);
  const locateRange = vm.runInNewContext(app.slice(rangeStart, rangeEnd) + "\nlocateFileRange");
  const highlighted = [];
  const makeRow = (n) => ({
    dataset: { sourceLine: String(n) },
    setAttribute: (name) => highlighted.push([name, n]),
    getBoundingClientRect: () => ({ top: 540 }),
  });
  const codeRows = [makeRow(1), makeRow(2), makeRow(3)];
  const body = {
    querySelector: () => null,
    querySelectorAll: (selector) => selector === ".fv-code .fv-line[data-source-line]" ? codeRows : [],
    scrollTop: 0,
    clientHeight: 300,
    getBoundingClientRect: () => ({ top: 40 }),
  };
  locate(body, 2);
  assert.deepEqual(highlighted, [["data-located-line", 2]]);
  assert.equal(body.scrollTop, 400);
  // A quoted span marks every code row in the range and scrolls to its first line.
  highlighted.length = 0;
  body.scrollTop = 0;
  locateRange(body, 2, 3);
  assert.deepEqual(highlighted, [["data-located-line", 2], ["data-located-line", 3]]);
  assert.equal(body.scrollTop, 400);
});

test("citation clicks only trust the stable machine id and keep the raw excerpt", () => {
  const listeners = new Map(), opens = [];
  const shared = {
    $: () => ({ addEventListener() {} }),
    dragGrip: () => {},
    state: { machines: [
      { id: "", name: "hub-host", local: true, online: true },
      { id: "devnode", name: "devnode", local: false, online: false },
      { id: "dup-one", name: "dup", local: false, online: true },
      { id: "dup-two", name: "dup", local: false, online: true },
      { id: "node-a", name: "new-name", local: false, online: true },
      { id: "node-b", name: "old-box", local: false, online: true },
      { id: "node-a!hub-a", name: "remote-box", local: false, online: true },
      { id: "!hub-a", name: "hub-a-host", local: false, online: false },
    ] },
    openFile: (...args) => opens.push(args),
  };
  const context = vm.createContext({
    collieApp: { register(fn) {
      const module = fn(shared);
      module.next();
      module.next();
    } },
    window: {},
    document: { addEventListener: (event, handler) => listeners.set(event, handler) },
    collieHTMLSelection: { bindSwipe() {} },
    addEventListener() {},
  });
  vm.runInContext(readFileSync(new URL("../../web/app-file-preview-controls.js", import.meta.url), "utf8"), context);

  function click(dataset) {
    const citeLink = {
      dataset: { citeNode: "head", citePath: "/tmp/cite-sample.go", citeVersion: "3f9a1c2", citeA: "4", citeB: "6",
        citeExcerpt: "line 4\nline 5\nline 6", ...dataset },
      closest: (selector) => selector === ".re"
        ? { querySelector: (s) => s === ".q-r" ? { textContent: "核对这三行" } : null }
        : null,
    };
    listeners.get("click")({
      target: { closest: (selector) => selector === "a[data-cite-path]" ? citeLink : null },
      preventDefault() {},
    });
  }
  const lastOptions = () => opens.at(-1)[2];

  // Proven ids follow the fleet record, including the local machine and an offline node.
  click({ citeMachine: "devnode" });
  assert.equal(lastOptions().machine, "devnode");
  assert.equal(lastOptions().offline, true);
  assert.equal(lastOptions().unresolved, undefined);
  assert.equal(lastOptions().cite.excerpt, "line 4\nline 5\nline 6");
  assert.equal(lastOptions().cite.note, "核对这三行");

  click({ citeMachine: "" });
  assert.equal(lastOptions().machine, "");
  assert.equal(lastOptions().offline, false);

  // A renamed device is followed by id, while node-b owns the header's old display name.
  click({ citeNode: "old-box", citeMachine: "node-a" });
  assert.equal(lastOptions().machine, "node-a");
  assert.equal(lastOptions().unresolved, undefined);

  // Cross-hub tags resolve against the fleet record with the full tagged id.
  click({ citeMachine: "node-a!hub-a" });
  assert.equal(lastOptions().machine, "node-a!hub-a");
  assert.equal(lastOptions().offline, false);
  assert.equal(lastOptions().unresolved, undefined);
  click({ citeMachine: "!hub-a" });
  assert.equal(lastOptions().machine, "!hub-a");
  assert.equal(lastOptions().offline, true, "the remote hub's local machine carries its tag");

  // Unknown ids cannot be matched to a current machine.
  click({ citeMachine: "ghost" });
  assert.equal(lastOptions().unresolved, true);
  assert.equal(lastOptions().machine, undefined);

  // Legacy headers without an id never trust a display name, even when it is unique.
  click({ citeNode: "old-box" });
  assert.equal(lastOptions().unresolved, true, "a unique current name is not identity proof");
  assert.equal(lastOptions().machine, undefined);
  click({ citeNode: "dup" });
  assert.equal(lastOptions().unresolved, true);
  assert.equal(lastOptions().cite.excerpt, "line 4\nline 5\nline 6");
});

test("the stale citation view always names the source machine and keeps excerpt line breaks", () => {
  const app = readAppSource();
  const start = app.indexOf("  function renderCiteStale"), end = app.indexOf("  async function openFile", start);
  assert.ok(start >= 0 && end > start);
  const elements = new Map();
  const el = () => ({ classList: { remove() {}, add() {} }, textContent: "", innerHTML: "", querySelector: () => null });
  for (const id of ["#fv-body", "#fv-name", "#fv-path"]) elements.set(id, el());
  const opened = [];
  const context = {
    $: (id) => elements.get(id),
    syncFileBar() {},
    baseFileName: (p) => p.split("/").pop(),
    machineName: (id) => id || "hub-host",
    esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])),
    openFile: (...args) => opened.push(args),
    wideFileHash: (path, machine, handoff, same) => `#/file?${new URLSearchParams({ path, machine, same })}`,
    CollieI18n: { t: (k, vars, zh) => typeof vars === "object" && vars
      ? zh.replace(/\{(\w+)\}/g, (_, m) => vars[m] ?? "") : zh },
    collieIcons: { svg: () => "" },
  };
  const renderCiteStale = vm.runInNewContext(app.slice(start, end) + "\nrenderCiteStale", context);
  const cite = { node: "hub-host", excerpt: "line 4\nline 5\nline 6", note: "核对这三行" };

  renderCiteStale("/tmp/cite-sample.go", "", cite, "lost");
  // The local machine keeps a name prefix instead of a bare path.
  assert.equal(elements.get("#fv-path").textContent, "hub-host · /tmp/cite-sample.go");
  assert.match(elements.get("#fv-body").innerHTML, /<pre>line 4\nline 5\nline 6<\/pre>/);
  assert.match(elements.get("#fv-body").innerHTML, /意见：核对这三行/);

  renderCiteStale("/tmp/cite-sample.go", "", { ...cite, node: "old-box" }, "unresolved");
  assert.equal(elements.get("#fv-path").textContent, "old-box · /tmp/cite-sample.go");

  renderCiteStale("/tmp/cite-sample.go", "devnode", cite, "updated");
  const action = elements.get("#fv-body").querySelector(".open-current");
  assert.ok(elements.get("#fv-body").innerHTML.includes("open-current"));
  // ⌘/Ctrl-click opens the current file on the same computer in a new tab.
  assert.match(elements.get("#fv-body").innerHTML, /class="open-current" data-tab-url="#\/file\?path=%2Ftmp%2Fcite-sample\.go&amp;machine=devnode&amp;same=true"/);
  assert.equal(elements.get("#fv-path").textContent, "devnode · /tmp/cite-sample.go");
});
