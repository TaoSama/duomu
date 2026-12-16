import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function makeEl(tag = "div") {
  const classes = new Set();
  const listeners = new Map();
  const attrs = new Map();
  const el = {
    tagName: tag.toUpperCase(),
    hidden: false,
    disabled: false,
    textContent: "",
    _innerHTML: "",
    get innerHTML() { return this._innerHTML; },
    set innerHTML(v) { this._innerHTML = String(v); },
    style: {},
    dataset: {},
    scrollTop: 0,
    scrollLeft: 0,
    offsetWidth: 0,
    children: [],
    classList: {
      add: (...xs) => xs.forEach((x) => classes.add(x)),
      remove: (...xs) => xs.forEach((x) => classes.delete(x)),
      toggle: (x, v) => { const on = v === undefined ? !classes.has(x) : !!v; if (on) classes.add(x); else classes.delete(x); return on; },
      contains: (x) => classes.has(x),
    },
    setAttribute: (k, v) => attrs.set(k, String(v)),
    getAttribute: (k) => attrs.get(k) ?? null,
    removeAttribute: (k) => attrs.delete(k),
    hasAttribute: (k) => attrs.has(k),
    addEventListener: (t, fn) => listeners.set(t, [...(listeners.get(t) || []), fn]),
    emit(t, ev = {}) { for (const fn of listeners.get(t) || []) fn(ev); },
    querySelector(sel) {
      if (sel === "video" || sel === "audio" || sel === "iframe") return this._mediaEl || (this._mediaEl = makeEl(sel));
      if (sel === ".fv-note") return this._noteEl || (this._noteEl = makeEl("p"));
      return null;
    },
    querySelectorAll(sel) {
      if (sel.includes("video") && this._mediaEl && (this._mediaEl.tagName === "VIDEO" || this._mediaEl.tagName === "AUDIO")) {
        return [this._mediaEl];
      }
      return [];
    },
    pause() { this._paused = true; },
    load() { this._loaded = true; },
    focus() {},
    remove() { this._removed = true; },
  };
  return el;
}

function loadRenderingHarness(fetchImpl) {
  const nodes = {
    "#fv-body": makeEl("div"),
    "#fv-name": makeEl("h3"),
    "#fv-path": makeEl("p"),
    "#fv-lang": makeEl("span"),
    "#fv-dl": makeEl("button"),
    "#fv-copy-wrap": makeEl("span"),
    "#fv-copy": makeEl("button"),
    "#fv-wide": makeEl("a"),
    "#fv-wrap": makeEl("button"),
    "#rv-wrap": makeEl("button"),
  };
  const calls = { lightbox: [], showPane: [], html: [], showImg: [], fetchLog: [] };
  const shared = {
    $: (sel) => nodes[sel] || null,
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    fmtSize: (n) => `${n} B`,
    IMG_EXT: /\.(png|jpe?g|gif|webp|svg|bmp|ico)$/i,
    MD_EXT: /\.(md|markdown|mdx)$/i,
    HTML_EXT: /\.html?$/i,
    VIDEO_EXT: /\.(mp4|webm|mov|m4v|ogv|mkv)$/i,
    AUDIO_EXT: /\.(mp3|wav|m4a|ogg|opus|aac|flac|weba)$/i,
    PDF_EXT: /\.pdf$/i,
    STRUCTURED_EXT: /\.(xlsx|csv|tsv|docx|pptx|zip|tar|tgz|tar\.gz)$/i,
    quoteSelection: { clear() {} },
    closeFeedbackMenu() {},
    openLightbox: (items, idx) => calls.lightbox.push({ items, idx }),
    showFilePane: (path, fromHistory, opts) => calls.showPane.push({ path, fromHistory, opts }),
    showFileImage: (url, alt, svg) => calls.showImg.push({ url, alt, svg }),
    md: (text) => `<p>${text}</p>`,
    store: { get: (_k, d) => d, set() {} },
    toast() {},
  };
  const createdURLs = [];
  const revokedURLs = [];
  const ctx = vm.createContext({
    window: { duomuIcons: { svg: (n) => `<svg data-ico="${n}"></svg>` } },
    document: { createElement: (t) => makeEl(t), body: { append() {} }, documentElement: { dataset: {} } },
    URL: {
      createObjectURL: (b) => { const u = `blob:test/${createdURLs.length}`; createdURLs.push({ u, b }); return u; },
      revokeObjectURL: (u) => revokedURLs.push(u),
    },
    Blob,
    AbortController,
    fetch: async (url, init = {}) => {
      calls.fetchLog.push({ url, method: init.method || "GET" });
      return fetchImpl(url, init);
    },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        const exports = it.next().value;
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exports));
        it.next();
      },
    },
  });
  vm.runInContext(readFileSync(new URL("../../web/app-sheet-grid.js", import.meta.url), "utf8"), ctx);
  vm.runInContext(readFileSync(new URL("../../web/app-file-preview-rendering.js", import.meta.url), "utf8"), ctx);
  return { shared, nodes, calls, createdURLs, revokedURLs, ctx };
}

test("openInboxFile streams video/audio/pdf via HEAD and routes images to lightbox and structured files to #file-view", async () => {
  const responses = new Map([
    ["/api/inbox/media?id=1&kind=video&inline=1", {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "video/mp4", "X-File-Kind": "video", "X-File-Size": "52428800" }),
    }],
    ["/api/inbox/media?id=1&kind=audio&inline=1", {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "audio/ogg", "X-File-Kind": "audio", "X-File-Size": "1024" }),
    }],
    ["/api/inbox/media?id=1&kind=file&name=doc.pdf&inline=1", {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "application/pdf", "X-File-Kind": "pdf", "X-File-Size": "4096" }),
    }],
    ["/api/inbox/media?id=1&kind=file&name=readme.md&inline=1", {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "text/plain; charset=utf-8", "X-File-Kind": "text", "X-File-Size": "12" }),
      blob: async () => new Blob(["# Hello"], { type: "text/plain" }),
    }],
    ["/api/inbox/media?id=1&kind=file&name=report.xlsx&structured=1", {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "application/json", "X-File-Size": "8192" }),
      json: async () => ({
        kind: "sheet", format: "xlsx",
        sheets: [
          { name: "Summary", rows: [["Item", "Amount"], ["Alpha", "42"]], total_rows: 2, total_cols: 2 },
          { name: "Raw", rows: [["ID"], ["1"]], total_rows: 1, total_cols: 1 },
        ],
      }),
    }],
    ["/api/inbox/media?id=1&kind=file&name=pack.zip&structured=1", {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "application/json", "X-File-Size": "4096" }),
      json: async () => ({
        kind: "archive", format: "zip", total: 2,
        entries: [{ path: "docs/", dir: true, size: 0 }, { path: "docs/a.txt", size: 120, compressed: 80 }],
      }),
    }],
    ["/api/inbox/media?id=1&kind=file&name=huge.xlsx&structured=1", {
      ok: false, status: 413,
      headers: new Headers({ "Content-Type": "application/json", "X-File-Size": "25000000" }),
      json: async () => ({ error: "文件超过 20 MB，暂不支持在线结构化预览，请下载原件查看" }),
    }],
    ["/api/inbox/media?id=1&kind=file&name=app.apk&inline=1", {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "application/octet-stream", "X-File-Kind": "binary", "X-File-Size": "83886080" }),
    }],
    ["/api/inbox/media?id=1&kind=video&big=1&inline=1", {
      ok: false, status: 413,
      headers: new Headers({ "Content-Type": "text/plain; charset=utf-8" }),
      text: async () => "飞书附件超过 100 MB 大小上限",
    }],
  ]);

  const { shared, nodes, calls, createdURLs } = loadRenderingHarness(async (url) => responses.get(url));

  // Image file opens directly in #lightbox with inline=1.
  await shared.openInboxFile({ url: "/api/inbox/media?id=1&kind=file", name: "photo.png", kind: "file" });
  assert.equal(calls.lightbox.length, 1);
  assert.equal(calls.lightbox[0].items[0].url, "/api/inbox/media?id=1&kind=file&inline=1");
  assert.equal(calls.showPane.length, 0);

  // Video validates with HEAD and streams directly via inlineURL (zero Blob allocation).
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=video", name: "demo.mp4", kind: "video",
    size: 52428800, duration: 9000, poster: "/api/inbox/media?id=1&kind=image",
  });
  assert.equal(calls.fetchLog.at(-1).method, "HEAD");
  assert.equal(createdURLs.length, 0);
  assert.match(nodes["#fv-body"].innerHTML, /<video class="fv-video" controls playsinline/);
  assert.equal(nodes["#fv-body"]._mediaEl.src, "/api/inbox/media?id=1&kind=video&inline=1");
  assert.equal(nodes["#fv-body"]._mediaEl.poster, "/api/inbox/media?id=1&kind=image");
  assert.equal(nodes["#fv-lang"].textContent, "VIDEO");
  assert.equal(nodes["#fv-dl"].hidden, false);

  // Audio streams directly via inlineURL and renders transcript.
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=audio", name: "语音", kind: "audio",
    size: 1024, duration: 4000, transcript: "请看一下视频",
  });
  assert.equal(calls.fetchLog.at(-1).method, "HEAD");
  assert.match(nodes["#fv-body"].innerHTML, /<audio class="fv-audio" controls/);
  assert.match(nodes["#fv-body"].innerHTML, /请看一下视频/);
  assert.equal(nodes["#fv-lang"].textContent, "AUDIO");

  // PDF streams directly via inlineURL into iframe.
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=file&name=doc.pdf", name: "doc.pdf", kind: "file",
  });
  assert.equal(calls.fetchLog.at(-1).method, "HEAD");
  assert.match(nodes["#fv-body"].innerHTML, /<iframe class="fv-pdf"/);
  assert.equal(nodes["#fv-body"]._mediaEl.src, "/api/inbox/media?id=1&kind=file&name=doc.pdf&inline=1");
  assert.equal(nodes["#fv-lang"].textContent, "PDF");

  // Excel spreadsheet opens in #file-view reusing .lk-sheet / .lk-grid with sheet tabs.
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=file&name=report.xlsx", name: "report.xlsx", kind: "file",
  });
  assert.equal(nodes["#fv-lang"].textContent, "XLSX");
  assert.match(nodes["#fv-body"].innerHTML, /class="lk-grid"/);
  assert.match(nodes["#fv-body"].innerHTML, /lk-sheet-tab/);
  assert.match(nodes["#fv-body"].innerHTML, /Alpha/);

  // Zip archive opens structured entry list.
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=file&name=pack.zip", name: "pack.zip", kind: "file",
  });
  assert.equal(nodes["#fv-lang"].textContent, "ZIP");
  assert.match(nodes["#fv-body"].innerHTML, /fv-archive-table/);
  assert.match(nodes["#fv-body"].innerHTML, /docs\/a\.txt/);

  // Oversized (>20 MiB) structured file shows note and KEEPS download button visible.
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=file&name=huge.xlsx", name: "huge.xlsx", kind: "file",
  });
  assert.match(nodes["#fv-body"].innerHTML, /20 MB/);
  assert.equal(nodes["#fv-dl"].hidden, false);

  // Markdown preflights with HEAD then fetches text via GET.
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=file&name=readme.md", name: "readme.md", kind: "file",
  });
  assert.match(nodes["#fv-body"].innerHTML, /fv-md/);
  assert.equal(nodes["#fv-lang"].textContent, "Markdown");

  // Unpreviewable 80 MB binary stops at HEAD without downloading body into browser RAM.
  const beforeApk = calls.fetchLog.length;
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=file&name=app.apk", name: "app.apk", kind: "file",
  });
  assert.equal(calls.fetchLog.length, beforeApk + 1);
  assert.equal(calls.fetchLog.at(-1).method, "HEAD");
  assert.equal(nodes["#fv-dl"].hidden, false);

  // 413 oversized (>100 MiB) video surfaces clear error and hides broken download button.
  await shared.openInboxFile({
    url: "/api/inbox/media?id=1&kind=video&big=1", name: "huge.mp4", kind: "video",
  });
  assert.match(nodes["#fv-body"].innerHTML, /100 MB/);
  assert.equal(nodes["#fv-dl"].hidden, true);
});

test("fetchFile handles HEAD non-OK without JSON SyntaxError and keeps CSV/TSV as text in main chat", async () => {
  const fetchLog = [];
  const shared = {
    esc: (s) => String(s ?? ""),
    routeReq: (u) => ({ url: u, hub: null }),
    hubOf: () => null,
    untag: (m) => m,
    directOfMachine: () => null,
    state: { machines: [] },
    IMG_FIXED: /^$/,
  };
  const ctx = vm.createContext({
    window: {},
    location: { href: "http://127.0.0.1/" },
    Headers,
    Blob,
    URL,
    URLSearchParams,
    AbortController,
    AbortSignal,
    fetch: async (url, init = {}) => {
      const method = init.method || "GET";
      fetchLog.push({ url, method });
      if (url.includes("offline.mp4")) {
        if (method === "HEAD") {
          return {
            ok: false, status: 503,
            headers: new Headers({ "Content-Type": "application/json" }),
            json: async () => { throw new SyntaxError("Unexpected end of JSON input"); },
          };
        }
        return {
          ok: false, status: 503,
          headers: new Headers({ "Content-Type": "application/json" }),
          json: async () => ({ error: "这台电脑现在不在线" }),
        };
      }
      return {
        ok: true, status: 200,
        headers: new Headers({ "Content-Type": "application/octet-stream", "X-File-Kind": "text", "X-File-Size": "7" }),
        blob: async () => new Blob(["a,b\n1,2"]),
      };
    },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value));
        it.next();
      },
    },
  });
  vm.runInContext(readFileSync(new URL("../../web/app-file-fetch.js", import.meta.url), "utf8"), ctx);

  // HEAD 503 on main-chat video falls back to GET error JSON instead of throwing SyntaxError.
  await assert.rejects(
    () => shared.fetchFile("/tmp/offline.mp4", "", { reader: true }),
    /这台电脑现在不在线/,
  );

  // HEAD 503 followed by an unexpected ok GET discards the response stream before throwing.
  let cancelled = false;
  const origFetch = ctx.fetch;
  ctx.fetch = async (url, init = {}) => {
    if ((init.method || "GET") === "HEAD") {
      return { ok: false, status: 503, headers: new Headers(), body: { cancel: async () => {} } };
    }
    return {
      ok: true, status: 200,
      headers: new Headers({ "Content-Type": "video/mp4" }),
      body: { cancel: async () => { cancelled = true; } },
    };
  };
  await assert.rejects(() => shared.fetchFile("/tmp/flaky.mp4", "", { reader: true }), /打不开/);
  assert.equal(cancelled, true);
  ctx.fetch = origFetch;

  // Main chat keeps .csv in text/code viewer (no as=structured).
  fetchLog.length = 0;
  await shared.fetchFile("/tmp/table.csv", "", { reader: true, structured: true });
  assert.equal(fetchLog.length, 1);
  assert.doesNotMatch(fetchLog[0].url, /as=structured/);
});

test("renderStructuredFile renders docx and pptx cleanly inside #file-view", () => {
  const { shared, nodes } = loadRenderingHarness(async () => null);
  shared.renderStructuredFile(nodes["#fv-body"], {
    kind: "docx", format: "docx", truncated: true,
    blocks: [
      { type: "heading", level: 1, text: "Spec" },
      { type: "paragraph", text: "Body text" },
      { type: "table", rows: [["Col1", "Col2"], ["A", "B"]] },
    ],
  }, { name: "spec.docx" });
  assert.match(nodes["#fv-body"].innerHTML, /<h2>Spec<\/h2>/);
  assert.match(nodes["#fv-body"].innerHTML, /class="md-table"/);
  assert.match(nodes["#fv-body"].innerHTML, /1 MB/);

  shared.renderStructuredFile(nodes["#fv-body"], {
    kind: "pptx", format: "pptx",
    slides: [{ index: 1, lines: ["Deck Title", "Bullet 1"] }],
  }, { name: "deck.pptx" });
  assert.match(nodes["#fv-body"].innerHTML, /fv-slide/);
  assert.match(nodes["#fv-body"].innerHTML, /Deck Title/);
});

test("C16-02: late error body from a superseded or closed attachment never overwrites current preview", async () => {
  let release413Body;
  let release403Body;
  let releaseGetErrBody;

  const { shared, nodes } = loadRenderingHarness(async (url, init = {}) => {
    if (url.includes("a.xlsx") && url.includes("structured=1")) {
      return {
        ok: false, status: 413,
        headers: new Headers({ "Content-Type": "application/json", "X-File-Size": "25000000" }),
        json: () => new Promise((resolve) => { release413Body = () => resolve({ error: "A 文件超过 20 MB" }); }),
      };
    }
    if (url.includes("b.xlsx") && url.includes("structured=1")) {
      return {
        ok: true, status: 200,
        headers: new Headers({ "Content-Type": "application/json", "X-File-Size": "4096" }),
        json: async () => ({
          kind: "sheet", format: "xlsx",
          sheets: [{ name: "Budget", rows: [["Item", "Cost"], ["Server", "100"]], total_rows: 2, total_cols: 2 }],
        }),
      };
    }
    if (url.includes("c.xlsx") && url.includes("structured=1")) {
      return {
        ok: false, status: 403,
        headers: new Headers({ "Content-Type": "text/plain" }),
        text: () => new Promise((resolve) => { release403Body = () => resolve("C 无权限"); }),
      };
    }
    if (url.includes("d.txt") && (init.method || "GET") === "HEAD") {
      return { ok: true, status: 200, headers: new Headers({ "Content-Type": "text/plain", "X-File-Kind": "text" }) };
    }
    if (url.includes("d.txt")) {
      return {
        ok: false, status: 500,
        headers: new Headers({ "Content-Type": "text/plain" }),
        text: () => new Promise((resolve) => { releaseGetErrBody = () => resolve("D 服务器错误"); }),
      };
    }
    return { ok: false, status: 404, headers: new Headers(), text: async () => "not found" };
  });

  // Start A.xlsx (suspends while awaiting 413 JSON error body).
  const openA = shared.openInboxFile({ url: "/api/inbox/media?id=a&kind=file&name=a.xlsx", name: "a.xlsx", kind: "file" });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(typeof release413Body, "function");

  // Open B.xlsx and let it finish rendering.
  await shared.openInboxFile({ url: "/api/inbox/media?id=b&kind=file&name=b.xlsx", name: "b.xlsx", kind: "file" });
  assert.equal(nodes["#fv-name"].textContent, "b.xlsx");
  assert.match(nodes["#fv-body"].innerHTML, /Budget/);
  assert.match(nodes["#fv-body"].innerHTML, /Server/);

  // Now release A's late 413 body: B's preview MUST stay untouched.
  release413Body();
  await openA;
  assert.equal(nodes["#fv-name"].textContent, "b.xlsx");
  assert.equal(nodes["#fv-lang"].textContent, "XLSX");
  assert.match(nodes["#fv-body"].innerHTML, /Budget/);
  assert.doesNotMatch(nodes["#fv-body"].innerHTML, /A 文件超过 20 MB/);

  // Start C.xlsx (403 text body), then close the reader (fileSeq++ + abortFileLoad) before body resolves.
  const openC = shared.openInboxFile({ url: "/api/inbox/media?id=c&kind=file&name=c.xlsx", name: "c.xlsx", kind: "file" });
  await new Promise((r) => setTimeout(r, 0));
  shared.fileSeq++;
  shared.abortFileLoad();
  nodes["#fv-body"].innerHTML = "<p>closed</p>";
  release403Body();
  await openC;
  assert.equal(nodes["#fv-body"].innerHTML, "<p>closed</p>");

  // Start D.txt (non-ok GET text body), supersede with B.xlsx before D's text body resolves.
  const openD = shared.openInboxFile({ url: "/api/inbox/media?id=d&kind=file&name=d.txt", name: "d.txt", kind: "file" });
  await new Promise((r) => setTimeout(r, 0));
  await shared.openInboxFile({ url: "/api/inbox/media?id=b&kind=file&name=b.xlsx", name: "b.xlsx", kind: "file" });
  releaseGetErrBody();
  await openD;
  assert.match(nodes["#fv-body"].innerHTML, /Budget/);
  assert.doesNotMatch(nodes["#fv-body"].innerHTML, /D 服务器错误/);
});

test("C16-08: structured XLSX sheet switch restores keyboard focus to active tab and supports arrow keys", () => {
  const { shared, ctx } = loadRenderingHarness(async () => null);
  let activeElement = null;
  ctx.document.activeElement = null;
  Object.defineProperty(ctx.document, "activeElement", {
    get: () => activeElement,
    set: (v) => { activeElement = v; },
    configurable: true,
  });

  // Minimal stateful DOM stub for body that parses .lk-sheet-tab buttons on innerHTML assignment.
  let tabButtons = [];
  const body = {
    _html: "",
    scrollTop: 0,
    scrollLeft: 0,
    get innerHTML() { return this._html; },
    set innerHTML(html) {
      this._html = String(html);
      // Detaching previous DOM drops activeElement to body (just like real browsers).
      if (tabButtons.includes(activeElement)) activeElement = { tagName: "BODY" };
      tabButtons = [];
      const re = /<button[^>]*class="([^"]*lk-sheet-tab[^"]*)"[^>]*>([^<]*)<\/button>/g;
      for (const m of this._html.matchAll(re)) {
        const tag = m[0];
        const cls = m[1].split(/\s+/);
        const lkSheet = /data-lk-sheet="([^"]*)"/.exec(tag)?.[1] ?? "";
        const listeners = new Map();
        const btn = {
          tagName: "BUTTON",
          textContent: m[2],
          dataset: lkSheet !== "" ? { lkSheet } : {},
          classList: { contains: (c) => cls.includes(c) },
          getAttribute: (k) => (k === "data-lk-sheet" ? (lkSheet !== "" ? lkSheet : null) : k === "role" ? "tab" : null),
          closest: (sel) => (sel.includes(".lk-sheet-tab") ? btn : null),
          addEventListener: (t, fn) => listeners.set(t, [...(listeners.get(t) || []), fn]),
          dispatch(t, ev = {}) { for (const fn of listeners.get(t) || []) fn(ev); },
          focusCalls: [],
          focus(opts) { this.focusCalls.push(opts); activeElement = this; },
        };
        tabButtons.push(btn);
      }
    },
    contains: (node) => tabButtons.includes(node),
    querySelectorAll: (sel) => (sel.includes(".lk-sheet-tab") ? tabButtons : []),
    querySelector: (sel) => (sel.includes(".lk-sheet-tab.active") ? tabButtons.find((b) => b.classList.contains("active")) || null : null),
  };

  shared.renderStructuredFile(body, {
    kind: "sheet", format: "xlsx",
    sheets: [
      { name: "Summary", rows: [["K", "V"], ["Alpha", "1"]], total_rows: 2, total_cols: 2 },
      { name: "Detail", rows: [["K", "V"], ["Beta", "2"]], total_rows: 2, total_cols: 2 },
      { name: "Notes", rows: [["K"], ["Gamma"]], total_rows: 2, total_cols: 1 },
    ],
  }, { name: "multi.xlsx" });

  assert.equal(tabButtons.length, 3);
  assert.match(body.innerHTML, /Alpha/);

  // Focus and click the second sheet tab -> focus must stay on the newly active "Detail" tab, not drop to BODY.
  activeElement = tabButtons[1];
  tabButtons[1].dispatch("click");
  assert.match(body.innerHTML, /Beta/);
  assert.equal(activeElement?.textContent, "Detail");
  assert.equal(activeElement?.classList.contains("active"), true);
  assert.equal(activeElement?.focusCalls.length, 1);
  assert.equal(activeElement?.focusCalls[0]?.preventScroll, true);

  // Press ArrowRight from the active "Detail" tab -> moves to "Notes" and preserves focus.
  let prevented = false;
  activeElement.dispatch("keydown", { key: "ArrowRight", target: activeElement, preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  assert.match(body.innerHTML, /Gamma/);
  assert.equal(activeElement?.textContent, "Notes");
  assert.equal(activeElement?.classList.contains("active"), true);

  // Press Home -> returns to "Summary" and preserves focus.
  activeElement.dispatch("keydown", { key: "Home", target: activeElement, preventDefault() {} });
  assert.match(body.innerHTML, /Alpha/);
  assert.equal(activeElement?.textContent, "Summary");
});
