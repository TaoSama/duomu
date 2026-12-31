import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

const app = readAppSource();
const markdown = readFileSync(new URL("../../web/markdown.js", import.meta.url), "utf8");
const window = {};
vm.runInNewContext(markdown, { window });
const { esc } = window.duomuMarkdown;

function loadMarkRenderer(globals = {}) {
  const ctx = vm.createContext({
    esc,
    approvalBlocksHTML: () => "",
    approvalContextHTML: () => "",
    approvalBoundaryHTML: () => "",
    approvalPreviewHTML: () => "",
    approvalChoiceHTML: () => "",
    current: "w1:p1",
    hubSuffix: (id) => id?.includes("!") ? id.slice(id.lastIndexOf("!")) : "",
    ...globals,
  });
  vm.runInContext(fragment("  function approvalMarkHTML(", "\n  }\n") + "\n  }", ctx);
  return ctx;
}
function fragment(start, end) {
  const from = app.indexOf(start);
  const to = app.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to >= 0, start);
  return app.slice(from, to);
}

test("parsed choices wait for a signature without offering a raw Enter", () => {
  const ctx = loadMarkRenderer({
    readDialog: () => ({ q: "Proceed?", blocks: [] }),
    showRaw: false, title: () => "agent",
  });
  for (const name of ["askHTML", "superAskHTML"]) {
    vm.runInContext(fragment(`  function ${name}(`, "\n  }\n") + "\n  }", ctx);
    const where = name === "askHTML" ? "agent" : { pane_id: "w1:p1" };
    assert.doesNotMatch(ctx[name]({ choices: [{ label: "Yes" }] }, where, ""), /data-k="enter"/);
    const fallback = ctx[name]({ choices: [] }, where, "");
    assert.match(fallback, /data-k="enter"/);
    assert.match(fallback, /class="pill approval-mark attn">需要确认 · 类型不明</);
  }
});

test("truncated terminal approvals offer only the option marked safe", () => {
  const ctx = loadApprovalRenderers();
  vm.runInContext(fragment("  const askCutHTML =", "\n  };\n") + "\n  };", ctx);
  const approval = { truncated: true, choices: [{ label: "Yes" }, { label: "No" }] };
  for (const [name, where] of [["askHTML", "agent"], ["superAskHTML", { pane_id: "w1:p1" }]]) {
    const html = ctx[name](approval, where, "sig");
    assert.match(html, /内容没有显示完整，请在终端里确认/);
    assert.doesNotMatch(html, /data-k=|data-choice=/);
    const folded = { truncated: true, choices: [{ label: "Yes", text: "1" }, { label: "No", text: "2", reject: true }] };
    const rejectable = ctx[name](folded, where, "sig");
    assert.deepEqual([...rejectable.matchAll(/data-label="([^"]*)"/g)].map((m) => m[1]), ["No"]);
    assert.match(rejectable, /内容没有显示完整，请在终端里确认/);
    assert.doesNotMatch(ctx[name](folded, where, ""), /data-label=/);
  }
});

test("terminal-only terms cards show the terminal action without raw keys", () => {
  const heading = "Antigravity · Terms of Service & Data Use";
  const instruction = "Review the terms in the terminal, then select [Done] to continue.";
  const ctx = loadApprovalRenderers();
  ctx.readDialog = (question) => {
    const [q, text] = question.split("\n\n");
    return { q, blocks: [{ code: false, text }] };
  };
  const approval = {
    question: heading + "\n\n" + instruction,
    mark: { label: "条款确认 · 数据使用", tone: "attn" },
    terminal_only: true,
  };
  for (const [name, where] of [["askHTML", "agent"], ["superAskHTML", { pane_id: "w1:p1" }]]) {
    const html = ctx[name](approval, where, "sig");
    assert.ok(html.includes(esc(heading)));
    assert.ok(html.includes(esc(instruction)));
    assert.match(html, /条款确认 · 数据使用/);
    assert.doesNotMatch(html, /data-k=|类型不明/);
  }
});

test("approval mark uses status tones and escapes its content", () => {
  const { approvalMarkHTML } = loadMarkRenderer();
  assert.match(approvalMarkHTML({ label: "<rm> & sudo", tone: "danger" }), /class="pill approval-mark bad">&lt;rm&gt; &amp; sudo</);
  assert.match(approvalMarkHTML({ label: "Hooks · 全局", tone: "ok" }), /class="pill approval-mark ok">Hooks · 全局</);
  assert.match(approvalMarkHTML({ label: "未知", tone: 'attn" title="extra' }), /attn&quot; title=&quot;extra/);
});

function loadApprovalRenderers() {
  const ctx = loadMarkRenderer({
    readDialog: () => ({ q: "Allow?", blocks: [{ code: false, text: "Run the checked command" }, { code: true, text: "lark-cli base +record-list" }] }),
    showRaw: false,
    current: "w1:p1",
    title: () => "agent",
  });
  for (const name of ["approvalBlocksHTML", "approvalChoiceHTML", "approvalChoicesHTML", "approvalContextHTML", "approvalBoundaryHTML", "approvalPreviewHTML", "askHTML", "superAskHTML"]) {
    vm.runInContext(fragment(`  function ${name}(`, "\n  }\n") + "\n  }", ctx);
  }
  return ctx;
}

test("both approval cards render escaped origin, source, family and boundary", () => {
  const ctx = loadApprovalRenderers();
  const approval = {
    origin: { entry: "e9", who: "你", text: "<source> & why" },
    command_boundary: "outbound",
    choices: [{ label: "允许，以后 lark-cli base 命令不再问", desc: "server desc", family: "lark-cli:base" }],
  };
  for (const name of ["askHTML", "superAskHTML"]) {
    const where = name === "askHTML" ? "agent" : { pane_id: "w1:p1" };
    const html = ctx[name](approval, where, "sig");
    assert.match(html, /触发背景/);
    assert.match(html, /&lt;source&gt; &amp; why/);
    assert.match(html, /href="#\/duomu\?entry=e9"/);
    assert.match(html, /允许，以后 lark-cli base 命令不再问/);
    assert.match(html, /可识别的非外发命令跨会话有效/);
    assert.match(html, /这是外发操作，每次都需要确认/);
    assert.ok(html.indexOf("approval-context") < html.indexOf("ctx-code"), "context precedes the command");
    assert.doesNotMatch(html, /<source>/);
  }
  const plain = ctx.askHTML({ choices: [] }, "agent", "sig");
  assert.doesNotMatch(plain, /approval-context/);
  const remote = ctx.superAskHTML(approval, { pane_id: "w1:p1!other" }, "sig");
  assert.doesNotMatch(remote, /href="#\/duomu\?entry=e9"/);
});

test("outbound message preview shows the real target, mentions and body on both cards", () => {
  const ctx = loadApprovalRenderers();
  const approval = {
    command_boundary: "outbound",
    message_preview: {
      target_name: "项目群 <ops>", target_id: "oc_1", target_kind: "group",
      mentions: ["张三", "li"],
      body: "第一行\n第二行 <b>", truncated: true,
    },
    choices: [{ label: "允许" }, { label: "不允许" }],
  };
  for (const name of ["askHTML", "superAskHTML"]) {
    const where = name === "askHTML" ? "agent" : { pane_id: "w1:p1" };
    const html = ctx[name](approval, where, "sig");
    assert.match(html, /class="approval-preview"/);
    assert.match(html, /发给/);
    assert.match(html, /项目群 &lt;ops&gt;/);
    assert.match(html, /data-message-preview-target="group"/);
    assert.match(html, /提及/);
    assert.match(html, /@张三/);
    assert.match(html, /@li/);
    assert.match(html, /第一行\n第二行 &lt;b&gt;/);
    assert.match(html, /内容已截断/);
    assert.doesNotMatch(html, /<b>/);
    assert.ok(html.indexOf("approval-preview") < html.indexOf("choices"), "preview precedes the choices");
  }
});

test("reply preview labels the target as a reply and cards without preview stay unchanged", () => {
  const ctx = loadApprovalRenderers();
  const reply = {
    command_boundary: "outbound",
    message_preview: { target_id: "om_9", target_kind: "reply", body: "ok" },
  };
  const html = ctx.askHTML(reply, "agent", "sig");
  assert.match(html, /回复/);
  assert.match(html, /om_9/);
  assert.doesNotMatch(html, /approval-preview-mentions/);
  assert.doesNotMatch(html, /approval-preview-truncated/);

  const without = { command_boundary: "outbound", choices: [{ label: "允许" }] };
  assert.doesNotMatch(ctx.askHTML(without, "agent", "sig"), /approval-preview/);
  assert.doesNotMatch(ctx.superAskHTML(without, { pane_id: "w1:p1" }, "sig"), /approval-preview/);
});

test("empty preview payload renders nothing", () => {
  const ctx = loadApprovalRenderers();
  const empty = { message_preview: { target_id: "", body: "  " } };
  assert.equal(ctx.approvalPreviewHTML(empty), "");
  assert.equal(ctx.approvalPreviewHTML({ message_preview: null }), "");
});

test("modified command cards renumber choices without rewriting raw text", () => {
  const ctx = loadApprovalRenderers();
  const outbound = ctx.askHTML({ command_boundary: "outbound", choices: [{ label: "允许", text: "2" }, { label: "不允许", text: "3" }] }, "agent", "sig");
  assert.deepEqual([...outbound.matchAll(/<span class="n">([^<]+)/g)].map((m) => m[1]), ["1", "2"]);
  const plain = ctx.askHTML({ choices: [{ label: "Custom", text: "4" }] }, "agent", "sig");
  assert.match(plain, /<span class="n">4<\/span>/);
});

test("context expansion controls appear only for overflowing or expanded text", () => {
  const ctx = vm.createContext({});
  vm.runInContext(fragment("  const contextCut = ", "\n  document.addEventListener("), ctx);
  const body = { scrollHeight: 40, clientHeight: 40 }, toggle = { hidden: false }, actions = { hidden: false };
  const block = {
    classList: { contains: () => false },
    querySelector(selector) {
      return selector === ".approval-context-text" ? body : selector === "[data-context-toggle]" ? toggle : selector === ".approval-context-actions" ? actions : null;
    },
  };
  const root = { querySelectorAll: () => [block] };
  ctx.syncApprovalContexts(root);
  assert.equal(toggle.hidden, true);
  assert.equal(actions.hidden, true);
  body.scrollHeight = 100;
  ctx.syncApprovalContexts(root);
  assert.equal(toggle.hidden, false);
  assert.equal(actions.hidden, false);
  block.matches = (selector) => selector === ".approval-context";
  block.querySelectorAll = () => [];
  body.scrollHeight = 40;
  ctx.syncApprovalContexts(block);
  assert.equal(toggle.hidden, true, "a context passed as the root still syncs after collapse");
});

test("Router shows the unknown mark on the existing unreadable-dialog card", () => {
  const pane = "w1:p1";
  const ctx = loadMarkRenderer({
    state: { agents: [{ pane_id: pane, status: "blocked", kind: "claude", cwd: "/project" }] },
    superAsks: new Map([[pane, { a: null, at: Date.now() }]]),
    title: () => "worker", isLocalRouter: () => false, KIND_LABEL: { claude: "Claude" }, tilde: (cwd) => cwd,
    mutedAsksLocal: new Map(),
    loadSuperAsk() {}, approvalMarkHTML: () => "",
    html: "",
  });
  vm.runInContext(`
    const KEYS = { needs: "needs" };
    function push(markup) { html += markup; }
    function renderPendingBar() {}
    ${fragment("    const needs = state.agents.filter", "    renderPendingBar(")}
  `, ctx);
  assert.match(ctx.html, /href="#\/p\/w1%3Ap1"/);
  assert.match(ctx.html, /class="pill approval-mark attn">需要确认 · 类型不明</);
});

test("an initial approval read failure draws the pending fallback once", async () => {
  const pane = "w1:p1";
  let redraws = 0, settleRetry;
  const ctx = loadMarkRenderer({
    state: { agents: [{ pane_id: pane, status: "blocked", kind: "claude", cwd: "/project" }] },
    view: "collie", title: () => "worker", isLocalRouter: () => false, KIND_LABEL: { claude: "Claude" }, tilde: (cwd) => cwd,
    api: async (path) => {
      assert.equal(path, "/ask");
      throw new Error("temporary read failure");
    },
    paneURL: () => "/ask", mutedAsksLocal: new Map(), console: { warn() {} },
    setInterval(tick, delay) {
      assert.equal(delay, 4000);
      settleRetry = tick;
    },
    renderBackgroundChat() {
      redraws++;
      ctx.renderNeeds();
    },
    html: "",
  });
  vm.runInContext(`
    ${fragment("  const superAsks = new Map();", "  function approvalMarkHTML(")}
    const KEYS = { needs: "needs" };
    function push(markup) { html += markup; }
    function renderNeeds() {
      html = "";
      ${fragment("    const needs = state.agents.filter", "    renderPendingBar(")}
    }
  `, ctx);

  ctx.renderNeeds();
  assert.doesNotMatch(ctx.html, /class="need"/, "initial read has not settled");
  await new Promise((resolve) => setImmediate(resolve));
  assert.match(ctx.html, /class="need" href="#\/p\/w1%3Ap1"/);
  assert.equal(redraws, 1);

  settleRetry();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(redraws, 1);
  assert.match(ctx.html, /class="need"/);
});

for (const box of ["#live", "#super-thread"]) {
  test(`${box} submits the displayed version and refreshes immediately on conflict`, async () => {
    const pane = "w1:p1", calls = [], refreshed = [], notices = [];
    const card = { dataset: { pane, sig: "previous-sig" }, style: {} };
    const btn = { dataset: { choice: "0", label: "Yes" }, closest: () => card, hasAttribute: () => false };
    let click;
    const ctx = vm.createContext({
      $: () => ({ addEventListener: (event, fn) => { if (event === "click") click = fn; } }),
      api: async (path, opts) => {
        calls.push({ path, body: opts.body });
        throw Object.assign(new Error("对话框已变化"), { status: 409 });
      },
      current: pane, view: box === "#live" ? "pane" : "collie", curMode: () => "chat",
      superAsks: new Map(),
      sendKeys: (keys) => calls.push({ keys }),
      paneURL: (id, part) => `/api/panes/${encodeURIComponent(id)}/${part}`,
      sleep: async () => { assert.fail("a conflict should refresh without a delay"); },
      loadSuperAsk: (id, force) => refreshed.push({ pane: id, force }),
      refreshChatAsk: (id) => refreshed.push({ pane: id }),
      toast: (message) => notices.push(message),
      setTimeout,
    });
    vm.runInContext(fragment("  async function answerCard(", "\n  }\n") + "\n  }", ctx);
    if (box === "#live") vm.runInContext(fragment(`  $("${box}").addEventListener("click",`, "\n  });\n") + "\n  });", ctx);
    else click = vm.runInContext("(" + fragment("  async function answerAsk(", "\n  }\n") + "\n  })", ctx);
    await click({ target: { closest: (selector) => selector === "button" ? btn : undefined } });
    assert.deepEqual(JSON.parse(JSON.stringify(calls)), [{
      path: "/api/super/decide", body: { pane, sig: "previous-sig", choice: "Yes" },
    }]);
    assert.deepEqual(refreshed, [box === "#live" ? { pane } : { pane, force: true }]);
    assert.deepEqual(notices, ["对话框已变化"]);
    assert.equal(card.dataset.busy, undefined);
  });
}

test("pruneSuperAsks clears cached dialogs when panes leave blocked state", () => {
  const superAsks = new Map();
  const ctx = vm.createContext({ superAsks });
  vm.runInContext(fragment("  function pruneSuperAsks(", "\n  }\n") + "\n  }", ctx);
  superAsks.set("w1:p1", { at: Date.now(), a: { question: "Allow?", choices: [{ label: "Yes" }] }, sig: "sig-1" });
  superAsks.set("w1:p2", { at: Date.now(), a: { question: "Quiet?", choices: [{ label: "Yes" }] }, sig: "sig-2" });
  superAsks.set("w1:p3", { at: Date.now(), a: { question: "Still blocked", choices: [{ label: "Yes" }] }, sig: "sig-3" });
  superAsks.set("w1:p4", { at: Date.now(), a: { question: "Sending", choices: [{ label: "Yes" }] }, sig: "sig-4", sending: true });

  ctx.pruneSuperAsks([
    { pane_id: "w1:p1", status: "working" },
    { pane_id: "w1:p2", status: "blocked", quiet_ask: true },
    { pane_id: "w1:p3", status: "blocked" },
    { pane_id: "w1:p4", status: "idle" },
  ]);

  assert.equal(superAsks.has("w1:p1"), false);
  assert.equal(superAsks.has("w1:p2"), false);
  assert.equal(superAsks.has("w1:p3"), true);
  assert.equal(superAsks.has("w1:p4"), true);
});

