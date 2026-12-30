import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

const ctx = { window: {} };
vm.runInNewContext(readFileSync(new URL("../../web/icons.js", import.meta.url), "utf8"), ctx);
const app = readAppSource();

function appSection(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

function deliveryPanel(result, linked, reader, draftGap) {
  const requests = [], opened = [];
  let onReaderClose, focused;
  const close = { addEventListener() {} }, note = {};
  const contents = {
    events: {},
    addEventListener(name, callback) { this.events[name] = callback; },
    querySelector: () => ({ focus() {} }),
  };
  const sheet = {
    events: {}, open: false,
    getBoundingClientRect: () => ({ left: 20, right: 100, top: 20, bottom: 100 }),
    querySelector: selector => ({
      "[data-delivery-close]": close, ".task-delivery-body": contents, ".sheet-note": note,
    })[selector],
    showModal() {
      if (this.open) throw new DOMException("Dialog is already open", "InvalidStateError");
      this.open = true;
    },
    close() { this.open = false; this.events.close?.(); },
    addEventListener(name, callback) { this.events[name] = callback; },
  };
  const context = vm.createContext({
    window: { duomuIcons: ctx.window.duomuIcons, duomuLarkReader: reader },
    document: { querySelector: selector => selector === "#task-delivery" ? sheet : { classList: { contains: () => false } } },
    location: { hash: "#/duomu" }, AbortController, URL, URLSearchParams, CSS: { escape: String },
    MutationObserver: class {
      constructor(callback) { onReaderClose = callback; }
      observe() {}
      disconnect() {}
    },
  });
  vm.runInContext(readFileSync(new URL("../../web/lark-doc-icons.js", import.meta.url), "utf8"), context);
  vm.runInContext(readFileSync(new URL("../../web/app-lark-artifact-core.js", import.meta.url), "utf8"), context);
  vm.runInContext(readFileSync(new URL("../../web/task-delivery.js", import.meta.url), "utf8"), context);
  const trigger = { focus: () => { focused = trigger; } };
  const taskPanel = { hidden: false, querySelector: () => trigger };
  let restoredPanel;
  const delivery = context.window.duomuTaskDelivery.create(taskPanel, {
    api: async (path, options) => {
      requests.push({ path, body: options.body });
      const response = typeof result === "function" ? result() : result;
      if (response instanceof Error) throw response;
      return options.body ? linked : response;
    },
    busy() {}, esc: String, openPR() {}, draftGap,
    reopenPanel(state) { restoredPanel = state; taskPanel.hidden = false; },
    openDiff: (path, change) => opened.push(["diff", path, change.head]),
    openArtifact: (path, machine) => opened.push(["file", path, machine]),
    fileHref: (path, machine) => `#/file?path=${path}&machine=${machine}`,
  });
  return {
    opened, requests, sheet, taskPanel, helpers: context.window.duomuTaskDelivery, context,
    get restoredPanel() { return restoredPanel; },
    get triggerFocused() { return focused === trigger; },
    backdropClick(start, end) {
      sheet.events.pointerdown({ target: sheet, button: 0, clientY: 45, ...start });
      sheet.events.click({ target: sheet, clientY: 45, ...end });
    },
    start: (path = "tasks/review.md", state, onClose, meta) => delivery.open(path, "Review", state, onClose, meta),
    get html() { return contents.innerHTML; },
    async bind() {
      const button = { disabled: false }, error = { hidden: true };
      await contents.events.submit({ preventDefault() {}, target: { querySelector: selector =>
        ({ button, ".form-error": error, input: { value: linked.pr.url } })[selector] } });
      assert.equal(error.hidden, true);
    },
    retry() {
      return contents.events.click({ target: { closest: (key) => key === "[data-delivery-retry]" } });
    },
    click(selector, index) {
      const row = { dataset: { deliveryFile: index }, focus: () => { focused = row; } };
      contents.events.click({ target: { closest: key => key === selector ? row : null } });
      assert.equal(sheet.open, false);
      onReaderClose();
      assert.equal(sheet.open, true);
      assert.equal(focused, row);
    },
    clickGap(filter) {
      const selector = filter ? "[data-delivery-ask-gap]" : "[data-delivery-ask-gaps]";
      const button = { dataset: { deliveryAskGap: filter } };
      return contents.events.click({ target: { closest: key => key.split(", ").includes(selector) ? button : null } });
    },
    clickLark(artifact, share) {
      const button = { dataset: { larkArtifact: artifact, larkShare: share } };
      contents.events.click({ target: { closest: key => key === "[data-delivery-lark]" ? button : null } });
    },
  };
}

test("a deep delivery returns its HTTP error without any write", async () => {
  const error = Object.assign(new Error("找不到任务"), { status: 404 });
  const panel = deliveryPanel(error);
  let failure;
  await panel.start(undefined, undefined, (err) => { failure = err; });
  assert.equal(failure, error);
  assert.equal(panel.sheet.open, false);
  assert.deepEqual(panel.requests, [{ path: "/api/super/task/delivery?path=tasks%2Freview.md", body: undefined }]);
});

test("legacy delivery backdrop requires the click to start and end outside the dialog", async () => {
  const panel = deliveryPanel({ status: "unknown" });
  await panel.start();
  panel.backdropClick({ clientX: 60, target: {} }, { clientX: 5 });
  panel.backdropClick({ clientX: 60 }, { clientX: 5 });
  panel.backdropClick({ clientX: 5 }, { clientX: 60 });
  panel.backdropClick({ clientX: 60 }, { clientX: 60 });
  panel.backdropClick({ clientX: 5, button: 2 }, { clientX: 5 });
  assert.equal(panel.sheet.open, true);
  panel.backdropClick({ clientX: 5 }, { clientX: 5 });
  assert.equal(panel.sheet.open, false);
  assert.equal(panel.triggerFocused, true);
});

test("closing archived delivery restores the completed tab and focuses its action", async () => {
  const panel = deliveryPanel({ status: "unknown" });
  const path = "tasks/done/review.md";
  const state = { tab: "done", folded: ["done:project:web"], scrollTop: 42 };
  await panel.start(path, state);
  assert.equal(new URL(panel.requests[0].path, "https://example.com").searchParams.get("path"), path);
  panel.taskPanel.hidden = true;
  panel.sheet.close();
  assert.equal(panel.restoredPanel, state);
  assert.equal(panel.triggerFocused, true);
});

test("delivery groups historical evidence and opens snapshots and diff on the chosen routes", async () => {
  const panel = deliveryPanel({
    status: "unknown", machine: "worker",
    change: { title: "Fix alignment", head: "7654321" },
    artifacts: [
      { name: "current.md", path: "/current.md", kind: "report", version: "7654321" },
      { name: "remote.md", path: "/remote.md", snapshot: "/archive/remote.md", machine: "other", kind: "report", version: "1234567", old: true },
      { name: "local.png", path: "/local.png", snapshot: "/archive/local.png", kind: "screenshot", version: "1234567", old: true },
    ],
  });
  await panel.start();
  const [latest, previous] = panel.html.split('<details class="task-delivery-history">');
  assert.match(latest, /最新成果/);
  assert.match(latest, /data-delivery-diff/);
  assert.match(latest, /7654321/);
  assert.doesNotMatch(latest, /data-delivery-file="[12]"/);
  assert.match(previous, /旧版证据[\s\S]*2 项/);
  assert.equal((previous.match(/class="task-delivery-old"/g) || []).length, 2);
  panel.click("[data-delivery-diff]");
  panel.click("[data-delivery-file]", 0);
  panel.click("[data-delivery-file]", 1);
  panel.click("[data-delivery-file]", 2);
  assert.deepEqual(panel.opened, [
    ["diff", "tasks/review.md", "7654321"],
    ["file", "/current.md", "worker"],
    ["file", "/archive/remote.md", "other"],
    ["file", "/archive/local.png", ""],
  ]);
  // ⌘-click opens the same file in a new tab: each row carries its link.
  assert.match(latest, /data-delivery-file="0" data-tab-url="#\/file\?path=\/current\.md&machine=worker"/);
  assert.match(previous, /data-delivery-file="1" data-tab-url="#\/file\?path=\/archive\/remote\.md&machine=other"/);
  assert.doesNotMatch(latest, /data-delivery-diff[^>]*data-tab-url/);
});

test("manual PR binding keeps older snapshots of the same commit folded", async () => {
  const sha = "7654321";
  const report = { name: "report.md", path: "/report.md", kind: "report", version: sha };
  const panel = deliveryPanel({
    status: "unknown", version: 2,
    artifacts: [
      { ...report, snapshot: "/archive/new.md", captured: "2026-01-03T12:00:00Z" },
      { ...report, snapshot: "/archive/old.md", captured: "2026-01-01T12:00:00Z", old: true },
      { ...report, snapshot: "/archive/other.md", captured: "2026-01-02T12:00:00Z", machine: "other" },
    ],
  }, { status: "linked", pr: { head: sha, title: "Review", url: "https://github.com/example/project/pull/1" } });
  await panel.start();
  await panel.bind();
  const [latest, previous] = panel.html.split('<details class="task-delivery-history">');
  assert.match(latest, /data-delivery-pr/);
  assert.match(latest, /data-delivery-file="0"/);
  assert.match(latest, /data-delivery-file="2"/);
  assert.doesNotMatch(latest, /data-delivery-file="1"/);
  assert.match(previous, /旧版证据[\s\S]*1 项/);
  assert.match(previous, /data-delivery-file="1"/);
  assert.equal(panel.requests[1].body.version, 2);
});

test("historical evidence alone does not render an empty current list", async () => {
  const panel = deliveryPanel({
    status: "unknown",
    artifacts: [{ name: "report.md", path: "/report.md", kind: "report", old: true, version: "1234567" }],
  });
  await panel.start();
  assert.match(panel.html, /旧版证据/);
  assert.doesNotMatch(panel.html, /<ul>\s*<\/ul>/);
});

test("reader history distinguishes the diff and PR for the same task", () => {
  const opened = [];
  const path = "tasks/review.md";
  const previous = { path, deliveryTask: path, start: 1, inPane: true };
  const reader = vm.createContext({
    history: { state: { file: { ...previous, deliveryDiff: true } } },
    fileEntry: previous, fileIdx: 1, navCur: 1, fileShut: -1, fileHistory: new Map(),
    pendingCarriedClose: null,
    $: () => ({ classList: { contains: () => true } }),
    openDeliveryDiff: (task, _, restore) => opened.push(["diff", task, restore]),
    openDeliveryPR: (task, _, restore) => opened.push(["pr", task, restore]),
  });
  vm.runInContext(appSection("  function syncFile(", "  function openReaderLink("), reader);
  reader.syncFile();
  reader.fileEntry = reader.history.state.file;
  reader.history.state.file = previous;
  reader.syncFile();
  assert.deepEqual(opened, [["diff", path, true], ["pr", path, true]]);
});

test("live diff resets the prior image controller and escapes patch text", async () => {
  const nodes = new Map();
  const node = key => {
    if (!nodes.has(key)) nodes.set(key, { classList: { add() {}, remove() {} } });
    return nodes.get(key);
  };
  const calls = [];
  const viewer = vm.createContext({
    $: node, fileSeq: 0, fileImageZoom: {}, fvCur: {},
    quoteSelection: { clear() {} }, closeFeedbackMenu() {}, syncFileBar() {},
    showFilePane: (path, restore, options) => { calls.push(path, restore, options.deliveryDiff, options.inPane); },
    duomuTaskDelivery: { diffEndpoint: path => "/api/super/task/delivery/diff?path=" + path },
    api: async path => {
      calls.push(path);
      return { change: { title: "Changed", base: "1234567", head: "7654321" }, patch: "+<script>\n", truncated: true };
    },
    esc: text => text.replaceAll("<", "&lt;").replaceAll(">", "&gt;"),
  });
  vm.runInContext(appSection("  async function openDeliveryDiff(", "  async function openFile("), viewer);
  await viewer.openDeliveryDiff("tasks/review.md", null, true);
  assert.equal(viewer.fileImageZoom, null);
  assert.deepEqual(calls, ["tasks/review.md", true, true, true, "/api/super/task/delivery/diff?path=tasks/review.md"]);
  assert.match(node("#fv-body").innerHTML, /fv-diff-add">\+&lt;script&gt;/);
  assert.match(node("#fv-body").innerHTML, /仅显示前 1 MB/);
  assert.equal(node("#fv-path").textContent, "1234567 → 7654321");
});

test("task delivery shows a retry for a failed read and reloads the same task", async () => {
  let failed = true;
  const panel = deliveryPanel(() => failed ? new Error("Request failed") : { status: "none" });
  await panel.start("tasks/build.md", { filter: "work" });
  assert.match(panel.html, /role="alert"[^>]*>无法读取交付/);
  assert.match(panel.html, /data-delivery-retry>重试/);
  assert.doesNotMatch(panel.html, /暂无|手动绑定/);
  failed = false;
  await panel.retry();
  assert.match(panel.html, /本轮暂无可打开的成果/);
  assert.doesNotMatch(panel.html, /data-delivery-retry/);
  assert.deepEqual(panel.requests, Array(2).fill({
    path: "/api/super/task/delivery?path=tasks%2Fbuild.md", body: undefined,
  }));
  assert.equal(panel.sheet.open, true);
});

test("external Feishu artifacts render per share and open the multi-tab reader", async () => {
  const calls = [];
  const reader = {
    openTask: (p) => calls.push(["open", p]),
    applyExternalArtifacts: (list) => calls.push(["gate", list]),
  };
  const panel = deliveryPanel({
    status: "unknown",
    external_artifacts: [
      {
        id: "lark-doc1", name: "分工表", kind: "docx", provider: "feishu",
        canonical_url: "https://team.feishu.cn/docx/doc1",
        shares: [
          { id: "shr-a", url: "https://team.feishu.cn/docx/doc1#embed-one" },
          { id: "shr-b", url: "https://team.feishu.cn/sheets/sht1?sheet=t1&range=H4",
            browser_url: "https://team.feishu.cn/sheets/sht1?sheet=t1&range=H4&lk_jump_to_browser=true" },
        ],
      },
    ],
  }, undefined, reader);
  await panel.start("tasks/division.md");
  assert.match(panel.html, /飞书产物/);
  assert.match(panel.html, /data-delivery-lark/);
  assert.match(panel.html, /data-lark-artifact="lark-doc1"/);
  assert.match(panel.html, /data-lark-share="shr-b"/);
  // A new tab opens the browser link, which Feishu's desktop app does not take over.
  assert.match(panel.html, /data-tab-url="https:\/\/team\.feishu\.cn\/sheets\/sht1\?sheet=t1&range=H4&lk_jump_to_browser=true"/);
  assert.match(panel.html, /data-tab-url="https:\/\/team\.feishu\.cn\/docx\/doc1#embed-one"/);
  assert.match(panel.html, />H4</);
  const sharesHTML = panel.html.split('<div class="lk-delivery-shares">')[1];
  // The artifact and its shares carry the inbox's Feishu document icon.
  assert.equal(sharesHTML.split('data-doc-icon="docx"').length - 1, 2);
  assert.match(panel.html, /lk-delivery-head"><svg class="lark-doc-icon" data-doc-icon="docx"/);
  panel.clickLark("lark-doc1", "shr-b");
  assert.equal(panel.sheet.open, false);
  assert.equal(calls[0][0], "gate");
  const open = calls.find((c) => c[0] === "open")[1];
  assert.equal(open.task, "tasks/division.md");
  assert.equal(open.artifact, "lark-doc1");
  assert.equal(open.share, "shr-b");
  assert.equal(open.shareMeta.id, "shr-b");
  assert.equal(open.shareMeta.url, "https://team.feishu.cn/sheets/sht1?sheet=t1&range=H4");
});

test("an explicit empty external_artifacts array clears the reader but null does not", async () => {
  const gates = [];
  const reader = { openTask() {}, applyExternalArtifacts: (list) => gates.push(list) };
  const cleared = deliveryPanel({ status: "none", external_artifacts: [] }, undefined, reader);
  await cleared.start();
  assert.deepEqual(gates, [[]]);
  assert.doesNotMatch(cleared.html, /飞书产物/);

  const untouched = deliveryPanel({ status: "none" }, undefined, reader);
  await untouched.start();
  assert.deepEqual(gates, [[]]); // no new gate call for omitted field
});

test("reader history opens a cited file when the current file entry is null", () => {
  const opened = [];
  const file = { path: "notes/review.md", cite: { version: "v1", a: 4 } };
  const reader = vm.createContext({
    history: { state: { file } },
    fileEntry: null, fileIdx: 0, navCur: 1, fileShut: -1, fileHistory: new Map(),
    pendingCarriedClose: null,
    $: () => ({ classList: { contains: () => true } }),
    openFile: (...args) => opened.push(args),
  });
  vm.runInContext(appSection("  function syncFile(", "  function openReaderLink("), reader);
  reader.syncFile();
  assert.deepEqual(opened, [[file.path, true, file]]);
});

test("delivery basis preserves all nine artifact replay groups and classifies their versions", () => {
  const { artifactsForHead, classifyDeliveryArtifact } = deliveryPanel().helpers;
  const artifact = (version, minute) => ({ path: "synthetic/check.txt", version, captured: "2026-06-01T09:" + minute + ":00+08:00" });
  const current = artifact("B", "31"), prior = artifact("A", "30"), later = artifact("B", "32");
  const unknown = artifact("", "32");
  const v = "verifiable", s = "stale_or_unknown";
  const cases = [
    ["new-head", "B", [prior, current], ["previous", "evidence"], [s, v]],
    ["same-head-later-change", "B", [current, later], ["previous", "evidence"], [s, v]],
    ["identical-time-flag", "B", [{ ...current, old: true }, current], ["previous", "evidence"], [s, v]],
    ["different-origin", "B", [current, { ...later, machine: "alternate" }], ["evidence", "evidence"], [v, v]],
    ["unversioned-current", "B", [current, unknown], ["previous", "current"], [s, s]],
    ["unversioned-and-prior", "B", [prior, unknown], ["previous", "current"], [s, s]],
    ["no-head-new-old-unknown", "", [prior, current], ["evidence", "evidence"], [s, s]],
    ["no-head-respects-flag", "", [{ ...prior, old: true }, current], ["previous", "evidence"], [s, s]],
    ["new-head-older-arrival", "B", [later, current], ["evidence", "previous"], [v, s]],
  ];
  for (const [name, head, files, groups, basis] of cases) {
    const rows = artifactsForHead(files, head, "primary");
    assert.deepEqual(rows.map(f => f.old ? "previous" : f.version ? "evidence" : "current"), groups, name);
    assert.deepEqual(rows.map(f => classifyDeliveryArtifact(f, head)), basis, name);
  }
});

test("summary and rendered badges follow the target head across PR rebinding", async () => {
  const result = { head: "A", artifacts: [{ name: "capture", version: "B" }],
    external_artifacts: [{ name: "live" }], change: { head: "C", title: "Review diff" } };
  const panel = deliveryPanel(result, { pr: { head: "B", url: "https://github.com/example/repo/pull/1" } });
  const meta = { reportText: "  Ready  " };
  const { summarizeDeliveryBasis, classifyDeliveryChange, deliveryTargetHead } = panel.helpers;
  const summary = summarizeDeliveryBasis(result, meta);
  assert.deepEqual(JSON.parse(JSON.stringify(summary)), {
    targetHead: "A", reportText: "Ready", verifiable: 0, reportOnly: 1, staleOrUnknown: 3, hasGaps: true,
    staleItems: [{ name: "Review diff", reason: "old" }, { name: "capture", reason: "old" }],
    unknownItems: [{ name: "live", reason: "unknown" }],
  });
  assert.equal(deliveryTargetHead({ branch: { sha: " C " } }), "C");
  assert.equal(classifyDeliveryChange({}, "B"), "verifiable");
  assert.equal(classifyDeliveryChange({}, ""), "stale_or_unknown");
  assert.equal(classifyDeliveryChange(null, "B"), "");
  await panel.start(undefined, undefined, undefined, meta);
  assert.match(panel.html, /task-delivery-count is-muted">本版可核对 0/);
  assert.match(panel.html, /只有汇报 1/);
  assert.match(panel.html, /旧版\/未知 3/);
  assert.match(panel.html, /task-delivery-basis is-report_only/);
  assert.match(panel.html, /<p>Ready<\/p>/);
  await panel.bind();
  assert.match(panel.html, /本版可核对 2/);
  assert.match(panel.html, /task-delivery-count is-muted">只有汇报 0/);
  assert.match(panel.html, /旧版\/未知 2/);
  assert.match(panel.html, /data-delivery-file="0"[^]*?task-delivery-basis is-verifiable/);
  assert.match(panel.html, /lk-delivery-head[^]*?task-delivery-basis is-stale_or_unknown/);
  assert.doesNotMatch(panel.html, /内容已核实正确|task-delivery-report-head/);
});

test("PR and pushed branch count as verifiable code delivery without duplicating a current diff", async () => {
  const pr = { head: "A", status: "open", url: "https://github.com/example/repo/pull/1" };
  const branch = { sha: "A", name: "example-branch" };
  for (const [result, row] of [[{ pr }, /data-delivery-pr/], [{ branch }, /task-delivery-branch/]]) {
    const panel = deliveryPanel(result);
    const { summarizeDeliveryBasis } = panel.helpers;
    const meta = { reportText: "Ready" };
    await panel.start(undefined, undefined, undefined, meta);
    assert.match(panel.html, row);
    assert.match(panel.html, /本版可核对 1/);
    assert.match(panel.html, /只有汇报 0/);
    assert.doesNotMatch(panel.html, /data-delivery-ask-gap/);
    assert.equal(summarizeDeliveryBasis({ ...result, change: { head: "A" } }, meta).verifiable, 1);
    const staleDiff = summarizeDeliveryBasis({ ...result, head: "A", change: { head: "B" } }, meta);
    assert.equal(staleDiff.verifiable, 1);
    assert.equal(staleDiff.staleOrUnknown, 1);
  }
  const { summarizeDeliveryBasis } = deliveryPanel().helpers;
  for (const result of [{ pr: { ...pr, status: "unavailable" } }, { pr: { ...pr, head: "" } }, { branch: { ...branch, sha: "" } }]) {
    assert.equal(summarizeDeliveryBasis(result, { reportText: "Ready" }).reportOnly, 1);
  }
});

test("localized gap drafts filter, truncate reports, cap named items and omit local paths", () => {
  const { helpers, context } = deliveryPanel();
  const reportText = "x\n" + "文".repeat(90);
  const summary = helpers.summarizeDeliveryBasis({
    head: "B", artifacts: Array.from({ length: 6 }, (_, i) => ({
      name: "file" + i, path: "/private/raw" + i, old: i === 0,
    })),
  }, { reportText });
  let dict, lang = 0;
  context.DuomuI18n = {
    add: entries => { dict = entries; },
    t: (key, vars, fallback) => (dict[key]?.[lang] || fallback).replace(/\{(\w+)\}/g, (_, k) => vars[k]),
  };
  vm.runInContext(readFileSync(new URL("../../web/i18n-chat.js", import.meta.url), "utf8"), context);
  for (lang of [0, 1]) {
    const draft = filter => helpers.buildGapDraftText({ title: "", summary, filter });
    assert.ok(draft().includes(lang ? 'Evidence check for "Delivery"' : "关于「交付」"));
    assert.ok(draft().includes(lang ? "and 2 more" : "等 2 项"));
    assert.ok(draft().includes(lang ? "file0 (earlier version)" : "file0 (旧版)"));
    assert.ok(draft().includes(lang ? "file3 (unknown version)" : "file3 (版本未知)"));
    assert.ok(draft("report_only").includes("x " + "文".repeat(78) + "…"));
    assert.doesNotMatch(draft(), /文{79}|file[45]|\/private/);
    assert.doesNotMatch(draft("report_only"), /file\d/);
    assert.doesNotMatch(draft("stale_or_unknown"), /文文/);
    assert.equal(helpers.buildGapDraftText({ summary: { reportOnly: 0, staleOrUnknown: 0 } }), "");
  }
});

test("all and filtered gap actions only prepare drafts and close without restoring panel focus", async () => {
  for (const filter of [undefined, "report_only", "stale_or_unknown"]) {
    let call;
    const closes = [];
    const panel = deliveryPanel({ artifacts: [{ name: "unknown.txt" }] }, undefined, undefined,
      (text, options) => { call = { text, ...options }; });
    await panel.start("tasks/gap.md", { tab: "work" }, (...args) => closes.push(structuredClone(args)), { reportText: "progress" });
    panel.taskPanel.hidden = true;
    await panel.clickGap(filter);
    assert.equal(call.path, "tasks/gap.md");
    assert.equal(call.title, "Review");
    assert.equal(call.filter, filter || "all");
    assert.equal(call.text.includes("progress"), filter !== "stale_or_unknown");
    assert.equal(call.text.includes("unknown.txt"), filter !== "report_only");
    assert.equal(panel.sheet.open, true);
    call.closeForDraft();
    assert.equal(panel.sheet.open, false);
    assert.deepEqual(closes, [[undefined, { forDraft: true }]]);
    assert.equal(panel.restoredPanel, undefined);
    assert.equal(panel.triggerFocused, false);
    assert.deepEqual(panel.requests, [{ path: "/api/super/task/delivery?path=tasks%2Fgap.md", body: undefined }]);
  }
});

test("mobile delivery close skips the task panel only for an unpinned gap draft", () => {
  const source = appSection("  function syncDeliveryLayer(", "  function clearDeliveryLink(");
  const draft = { forDraft: true };
  for (const [start, layer, pinned, err, opts, expected] of [
    [2, 1, false, undefined, draft, -2],
    [3, 1, false, undefined, draft, -3],
    [2, 1, true, undefined, draft, "back"],
    [2, 1, false, undefined, undefined, "back"],
    [1, undefined, false, undefined, draft, "back"],
    [2, 1, false, new Error("failed"), draft, "back"],
  ]) {
    const delivery = { start, panelState: { layer } };
    const moves = [];
    let onClose;
    const nav = vm.createContext({
      navCur: start, deliveryLayer: null, taskAuthenticated: true, taskDock: { pinned: false },
      taskDelivery: { open: (_path, _title, _state, close) => { onClose = close; } },
      history: { state: { delivery }, go: n => moves.push(n), back: () => moves.push("back") },
    });
    vm.runInContext(source, nav);
    nav.syncDeliveryLayer(delivery);
    nav.taskDock.pinned = pinned;
    onClose(err, opts);
    assert.deepEqual(moves, [expected]);
  }
});

test("task panel appends to existing draft, preserves later typing, and skips undo on edit or sign-out", async () => {
  const draft = { text: "my draft", machine: "hub", files: [] };
  const form = { _draftFor: () => draft }, input = { value: draft.text, scrollTop: 0, scrollHeight: 100 };
  const messages = [];
  let closed = 0, dismissed = 0;
  const shared = { signOutVersion: 0, navCur: 0, taskDock: { pinned: false }, view: "collie", narrow: () => true,
    mainChatTarget: () => ({ form, node: "hub" }), toast: (...args) => messages.push(args) };
  const sandbox = vm.createContext({ shared, history: { state: {} }, input, form, active: draft, selectDraft: () => draft,
    draftsSignedOut: false, draftSession: null, fileBox: { add: () => ({ added: [], saved: Promise.resolve() }), release() {} },
    draw: d => { input.value = d.text; }, save() {}, taskPanel: { hidden: false },
    dismissTaskPanel: () => dismissed++, duomuTaskDelivery: { create: (_, options) => options } });
  const web = name => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
  vm.runInContext(web("share.js"), sandbox);
  const composer = web("app-composer-drafts.js");
  const appendStart = composer.indexOf("    form._appendShare =");
  vm.runInContext(composer.slice(appendStart, composer.indexOf("    const inflightFiles", appendStart)), sandbox);
  const panel = web("app-task-panel.js");
  vm.runInContext(panel.slice(panel.indexOf("  const taskDelivery ="), panel.indexOf("  // Use live decisions")), sandbox);
  const delivery = vm.runInContext("taskDelivery", sandbox);
  await delivery.draftGap("gap?", { closeForDraft: () => { closed++; } });
  assert.equal(closed, 1);
  assert.equal(dismissed, 1);
  assert.equal(draft.text, "my draft\n\ngap?");
  assert.equal(messages[0][0], "已追加到现有草稿末尾，尚未发送");
  input.value += " more typing";
  await messages[0][2].action.onClick();
  assert.equal(draft.text, "my draft more typing");
  assert.equal(messages[1][0], "已撤销");

  // Editing the inserted text itself blocks undo instead of overwriting.
  shared.navCur = 2;
  sandbox.history.state = { delivery: { start: 2 } };
  await delivery.draftGap("another gap?", { closeForDraft: () => { closed++; } });
  assert.equal(closed, 2);
  assert.equal(dismissed, 1);
  input.value = "user replaced draft";
  await messages[2][2].action.onClick();
  assert.equal(input.value, "user replaced draft");
  assert.equal(messages[3][0], "草稿已变化，未撤销");

  // Sign-out invalidates pending undo action silently without overwriting.
  draft.text = "";
  input.value = "";
  await delivery.draftGap("fresh gap", { closeForDraft: () => { closed++; } });
  assert.equal(messages[4][0], "已放入主会话草稿，尚未发送");
  shared.signOutVersion++;
  await messages[4][2].action.onClick();
  assert.equal(messages.length, 5);
  assert.equal(draft.text, "fresh gap");
});

test("delivery styles keep the backdrop blur on the sheet alone", () => {
  const css = readFileSync(new URL("../../web/app-dialogs.css", import.meta.url), "utf8");
  assert.doesNotMatch(css, /\.task-delivery[^{]*\{[^}]*backdrop-filter/);
});
