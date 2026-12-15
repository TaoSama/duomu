import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const app = readAppSource();

function section(start, end) {
  const from = app.indexOf(start), to = app.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to > from, start);
  return app.slice(from, to);
}

function strip({ pending = [], pinned = [], agents = [], open = false } = {}) {
  const elements = new Map(["#pending-wrap", "#pending-bar", "#pending-list"].map((id) => [id, {
    classList: { toggle() {}, remove() {} },
    querySelector: () => null,
  }]));
  let click;
  elements.get("#pending-wrap").addEventListener = (_, fn) => { click = fn; };
  const jumps = [];
  const ctx = vm.createContext({
    $: (id) => elements.get(id),
    activePending: () => pending, activePinned: () => pinned,
    state: { agents }, pendingOpen: open, pendingBarSig: "", pendingListSig: "",
    title: (agent) => agent.name, machineName: (name) => name, KIND_LABEL: { claude: "Claude" },
    esc: (s) => String(s).replaceAll("<", "&lt;"),
    sepTime: (at) => at, pinDisplaySummary: (p) => p.summary,
    ICON_PIN: "", ICON_X: "", updateSuperJump() {},
    jumpToEntry: (id) => jumps.push(id), location: { hash: "#/collie" },
    followHash: (hash) => { ctx.location.hash = hash; },
  });
  vm.runInContext(section("  function panePrompts()", "  async function dismissPending("), ctx);
  vm.runInContext(section('  $("#pending-wrap").addEventListener("click"', '  document.addEventListener("click", (ev) => {\n    if (pendingOpen'), ctx);
  ctx.renderPendingBar();
  const act = (selector, el, modifiers = {}) => {
    let prevented = false;
    click({ ...modifiers, target: { closest: (s) => s === selector ? el : null },
      preventDefault() { prevented = true; } });
    return prevented;
  };
  return { bar: elements.get("#pending-bar"), list: elements.get("#pending-list"), act, jumps, ctx };
}

const approval = { pane_id: "w1:p1@node", name: "<Review", kind: "claude", machine: "node", status: "blocked" };
const pin = { id: "e1", summary: "Read this", at: "12:00" };

test("groups live approvals with pending checks and choices, counting overlapping pins once", () => {
  const { bar, list } = strip({
    pending: [{ ...pin, check: true }, { id: "e2", summary: "Choose a date", check: true, options: ["Tuesday"], at: "12:01" }],
    pinned: [pin], agents: [approval, { ...approval, pane_id: "w2:p1", status: "idle" }], open: true,
  });
  assert.match(bar.innerHTML, /待你确认 \(2\) · 待你回复 \(1\) · 已钉住 \(1\)/);
  assert.match(list.innerHTML, /待你确认<span>2<\/span>/);
  assert.match(list.innerHTML, /待你回复<span>1<\/span>/);
  assert.match(list.innerHTML, /Choose a date<\/span><span class="pending-time">请选择/);
  assert.match(list.innerHTML, /Read this<\/span><span class="pending-time">请查看/);
  assert.match(list.innerHTML, /&lt;Review/);
  assert.equal((list.innerHTML.match(/data-goto-pending="e1"/g) || []).length, 1);
  assert.doesNotMatch(list.innerHTML, /w2/);
});

test("the only approval links to the original pane in one click", () => {
  const { bar, list, act, ctx } = strip({ agents: [approval], open: true });
  const hash = "#/d/pane/w1%3Ap1%40node";
  assert.match(bar.innerHTML, /data-goto-reply href="#\/d\/pane\/w1%3Ap1%40node"/);
  assert.equal(list.hidden, true);
  for (const modifier of ["ctrlKey", "metaKey"]) {
    assert.equal(act("a[data-goto-reply]", { hash }, { [modifier]: true }), false);
    assert.equal(ctx.location.hash, "#/collie");
  }
  act("a[data-goto-reply]", { hash });
  assert.equal(ctx.location.hash, hash);
});

test("Ctrl and Command clicks on a pending message still jump to that message", () => {
  const { bar, act, jumps } = strip({ pending: [{ ...pin, check: true }] });
  assert.match(bar.innerHTML, /data-goto-pending="e1"/);
  for (const modifier of ["ctrlKey", "metaKey"]) {
    act("[data-goto-pending]", { dataset: { gotoPending: "e1" } }, { [modifier]: true });
  }
  assert.deepEqual(jumps, ["e1", "e1"]);
});

test("clicking a reply in the expanded list closes it before navigating", () => {
  const { list, act, ctx } = strip({ pending: [{ ...pin, check: true }], agents: [approval], open: true });
  const hash = "#/d/pane/w1%3Ap1%40node";
  assert.equal(list.hidden, false);
  assert.equal(act("a[data-goto-reply]", { hash }, { metaKey: true }), false);
  assert.equal(list.hidden, false);
  assert.equal(act("a[data-goto-reply]", { hash }), true);
  assert.equal(ctx.pendingOpen, false);
  assert.equal(list.hidden, true);
  assert.equal(ctx.location.hash, hash);
});

test("a remote decision keeps the approval request and flash on the same hub", async () => {
  const hub = { key: "other", url: "https://other.example", token: "fixture" };
  const pane = "w1:p1@node!other", requests = [], flashed = [];
  const location = { hash: "#/d/pane/" + encodeURIComponent(pane) };
  const ctx = vm.createContext({
    location, hubs: [hub], URLSearchParams, navCur: 0,
    paneURL: (id, action) => "/api/panes/" + encodeURIComponent(id) + "/" + action,
    hideDecided() {}, route() {}, replaceHash: (hash) => { location.hash = hash; },
    showDecided: () => assert.fail("active approval must not appear settled"),
    fetch: async (url) => {
      requests.push(url);
      return Response.json(requests.length === 1
        ? { kind: "dialog", pane: "w1:p1@node", status: "open" }
        : { asking: true });
    },
    onFlash: (id) => flashed.push(id),
  });
  vm.runInContext([
    section("  const tagged =", "  async function readProgressFrames("),
    section("  let focusAsk =", "  function flashAsk("),
    "const flashAsk = () => onFlash(focusAsk.pane);",
  ].join("\n"), ctx);

  await ctx.openDecision(location.hash.slice(4));
  assert.deepEqual(requests, [
    hub.url + "/api/super/decision?pane=w1%3Ap1%40node",
    hub.url + "/api/panes/w1%3Ap1%40node/ask",
  ]);
  assert.deepEqual(flashed, [pane]);
  assert.equal(location.hash, "#/p/" + encodeURIComponent(pane));
});

test("the demo returns an open dialog decision for its blocked pane", async () => {
  const demo = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
  const window = { fetch: () => assert.fail("demo request left the browser") };
  const docs = readFileSync(new URL("../demo/inbox-docs-demo.js", import.meta.url), "utf8");
  vm.runInNewContext(docs + "\n" + demo, {
    window, location: new URL("https://demo.example/?clean"), URL, URLSearchParams,
    Response, setTimeout,
  });
  const open = await window.fetch("/api/super/decision?pane=w3%3Ap1");
  assert.equal(open.status, 200);
  assert.deepEqual(await open.json(), { kind: "dialog", pane: "w3:p1", status: "open", origin: { entry: "e101", who: "你", text: "订单接口的分页测试偶尔会挂，帮我查一下。顺便把 v1.4 的发布说明写了。" } });
  const missing = await window.fetch("/api/super/decision?pane=w4%3Ap1");
  assert.equal(missing.status, 404);
});

test("the demo serves family and outbound approval projections", async () => {
  const demo = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
  const docs = readFileSync(new URL("../demo/inbox-docs-demo.js", import.meta.url), "utf8");
  for (const [mode, count] of [["family", 4], ["outbound", 2]]) {
    const window = { fetch: () => assert.fail("demo request left the browser") };
    vm.runInNewContext(docs + "\n" + demo, {
      window, location: new URL("https://demo.example/?clean&approval=" + mode), URL, URLSearchParams,
      Response, setTimeout,
    });
    const response = await window.fetch("/api/panes/w3%3Ap1/ask");
    const body = await response.json();
    assert.equal(body.asking, true);
    assert.equal(body.approval.origin.entry, "e101");
    assert.equal(body.approval.choices.length, count);
    if (mode === "family") assert.equal(body.approval.choices[2].family, "lark-cli:base");
    else assert.equal(body.approval.command_boundary, "outbound");
  }
});

test("pin-only bar applies unified --pin-accent styling regardless of pinned item count", () => {
  const composerCSS = readFileSync(new URL("../../web/app-composer.css", import.meta.url), "utf8");
  assert.doesNotMatch(composerCSS, /:has\(\s*>\s*\[data-unpin\]\s*\)/, "pin-only styling must not branch on single-pin [data-unpin]");
  const wrapRule = composerCSS.match(/\.pending-wrap\.pin-only\s*\{([^}]*)\}/);
  const barRule = composerCSS.match(/\.pending-wrap\.pin-only\s+\.pending-bar\s*\{([^}]*)\}/);
  const hoverRule = composerCSS.match(/\.pending-wrap\.pin-only\s+\.pending-bar:hover,\s*\.pending-wrap\.pin-only\.open\s+\.pending-bar\s*\{([^}]*)\}/);
  const bodyRule = composerCSS.match(/\.pending-wrap\.pin-only\s+\.pin-body\s*\{([^}]*)\}/);
  assert.ok(wrapRule, "expected .pending-wrap.pin-only token override");
  assert.match(wrapRule[1], /--pin:\s*var\(--pin-accent\)/, "pin-only bar and list share --pin-accent");
  assert.ok(barRule, "expected .pending-wrap.pin-only .pending-bar rule");
  assert.match(barRule[1], /border-color:\s*color-mix\(in srgb,\s*var\(--pin\)\s+35%,\s*var\(--line\)\)/);
  assert.match(barRule[1], /background:\s*color-mix\(in srgb,\s*var\(--pin\)\s+10%,\s*var\(--bg\)\)/);
  assert.ok(hoverRule, "expected .pending-wrap.pin-only hover/open rule");
  assert.match(hoverRule[1], /border-color:\s*color-mix\(in srgb,\s*var\(--pin\)\s+50%,\s*var\(--line\)\)/);
  assert.match(hoverRule[1], /background:\s*color-mix\(in srgb,\s*var\(--pin\)\s+10%,\s*var\(--bg\)\)/);
  assert.ok(bodyRule, "expected .pending-wrap.pin-only .pin-body rule");
  assert.match(bodyRule[1], /fill:\s*color-mix\(in srgb,\s*currentColor\s+28%,\s*transparent\)/);

  const single = strip({ pinned: [pin] });
  const multi = strip({ pinned: [pin, { id: "e2", summary: "Second pin", at: "12:05" }] });
  assert.match(single.bar.innerHTML, /class="pending-pin-ico".*class="pending-label">已钉住<\/span><span class="pending-sep">·<\/span><span class="pending-sum">Read this<\/span>/);
  assert.match(multi.bar.innerHTML, /class="pending-pin-ico".*class="pending-label">已钉住 \(2\)<\/span><span class="pending-sep">·<\/span><span class="pending-sum">Second pin<\/span>/);
});
