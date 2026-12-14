import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-handover-switch.js", import.meta.url), "utf8");

function classList() {
  const values = new Set();
  return { add: (n) => values.add(n), remove: (n) => values.delete(n), toggle: (n) => values.add(n), contains: (n) => values.has(n) };
}

function fixture(overrides = {}) {
  const listeners = new Map();
  const paneBtn = { hidden: false, classList: classList() };
  const calls = { api: [], asks: [], toasts: [] };
  const shared = {
    current: "w2:p1@macbook",
    extCur: null,
    ext: [],
    find: () => null,
    workerAtPane: () => null,
    isLocalRouter: () => false,
    paneMachine: (id) => String(id || "").split("@")[1] || "",
    shortKind: (k) => (k === "antigravity" ? "agy" : k),
    aliasKind: (k) => k,
    historyEntry: () => null,
    api: async (path, opts) => { calls.api.push({ path, opts }); return { pane_id: "w9:p1@macbook" }; },
    ask: async (opts) => { calls.asks.push(opts); return true; },
    toast: (msg, kind) => calls.toasts.push({ msg, kind }),
    openHandoverPicker: async () => {},
    ...overrides,
  };
  const documentStub = {
    addEventListener: (type, fn) => listeners.set(type, fn),
    querySelector: (sel) => (sel === '[data-handover-open="pane"]' ? paneBtn : null),
  };
  const context = {
    console,
    document: documentStub,
    location: { hash: "" },
    collieApp: {
      register(fn) {
        const gen = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
        gen.next();
      },
    },
  };
  vm.createContext(context);
  vm.runInContext(source, context);
  return { shared, calls, listeners, paneBtn, context };
}

function host(overrides = {}) {
  const noteEl = { value: "  优先补失败用例  " };
  const form = { elements: { handover_note: noteEl } };
  const errorEl = { hidden: true, textContent: "" };
  const spies = { busy: [], closed: 0, reopened: 0 };
  const h = {
    form,
    selection: { kind: "codex", machine: "macbook", alias: "cx", model: "gpt-x", effort: "high" },
    source: { source_type: "pane", source_id: "w2:p1@macbook", kind: "claude", machine: "macbook", running: false },
    errorEl,
    setBusy: (b) => spies.busy.push(b),
    close: () => { spies.closed++; },
    reopen: () => { spies.reopened++; },
    ...overrides,
  };
  return { h, noteEl, errorEl, spies };
}

test("body maps the final wire contract and trims the note", () => {
  const f = fixture();
  const body = f.shared.buildHandoverBody(
    { source_type: "external", source_id: "x3!hub1", kind: "codex", machine: "macbook", alias: "" },
    { kind: "codex", machine: "macbook", alias: "cx", model: "m", effort: "high" },
    "  补充说明  ",
    false,
  );
  assert.deepEqual(JSON.parse(JSON.stringify(body)), {
    source_kind: "external",
    source_id: "x3!hub1",
    source_machine: "macbook",
    target_kind: "codex",
    target_machine: "macbook",
    alias: "cx",
    model: "m",
    effort: "high",
    note: "补充说明",
    interrupt_confirmed: false,
  });
});

test("explicit empty target machine means hub-local and is not replaced by the source machine", () => {
  const f = fixture();
  const remoteSource = { source_type: "pane", source_id: "w2:p1@macbook", kind: "claude", machine: "macbook" };
  // The picker's "" option is an explicit choice of the hub's own computer.
  const body = f.shared.buildHandoverBody(
    remoteSource,
    { kind: "claude", machine: "", alias: "", model: "", effort: "" },
    "",
    false,
  );
  assert.equal(body.target_machine, "", "empty string must survive (?? not ||)");
  assert.equal(body.source_machine, "macbook");

  // A missing selection value still falls back to the source machine.
  const fallback = f.shared.buildHandoverBody(
    remoteSource,
    { kind: "claude", machine: undefined, alias: "", model: "", effort: "" },
    "",
    false,
  );
  assert.equal(fallback.target_machine, "macbook");
});

test("remote source can switch back to the hub computer end to end", async () => {
  const f2 = fixture({
    current: "w2:p1@macbook",
    find: () => ({ pane_id: "w2:p1@macbook", is_agent: true, kind: "claude", status: "done", machine: "macbook" }),
  });
  const source = f2.shared.handoverSourceForPane("w2:p1@macbook");
  assert.equal(source.machine, "macbook");
  const { h } = host({ source });
  // Simulate the user picking the hub-local "" machine in the sheet.
  h.selection = { kind: "codex", machine: "", alias: "", model: "", effort: "" };
  const result = await f2.shared.submitHandoverPicker(h);
  assert.equal(result.ok, true);
  assert.equal(f2.calls.api[0].opts.body.target_machine, "");
  assert.equal(f2.calls.api[0].opts.body.source_kind, "pane");
});

test("body keeps a tagged remote source id intact for hub routing", () => {
  const f = fixture();
  const body = f.shared.buildHandoverBody(
    { source_type: "pane", source_id: "w5:p1!devbox", machine: "devbox" },
    { kind: "claude", machine: "devbox", alias: "", model: "", effort: "" },
    "",
    true,
  );
  assert.equal(body.source_id, "w5:p1!devbox");
  assert.equal(body.interrupt_confirmed, true);
});

test("interrupt gate recognizes both code and error_code wire fields", () => {
  const f = fixture();
  assert.equal(f.shared.interruptRequiredError(Object.assign(new Error("busy"), { status: 409, code: "interrupt_required" })), true);
  assert.equal(f.shared.interruptRequiredError(Object.assign(new Error("busy"), { status: 409, error_code: "interrupt_required" })), true);
  assert.equal(f.shared.interruptRequiredError(Object.assign(new Error("busy"), { status: 409, code: "in_progress" })), false);
  assert.equal(f.shared.interruptRequiredError(Object.assign(new Error("busy"), { status: 400, code: "interrupt_required" })), false);
});

test("running statuses cover turns that need interruption, not idle shells", () => {
  const f = fixture();
  for (const s of ["working", "compacting", "blocked", "waiting", "starting", "WORKING"]) assert.equal(f.shared.isHandoverRunning(s), true, s);
  for (const s of ["idle", "done", "shell", "", undefined]) assert.equal(f.shared.isHandoverRunning(s), false, String(s));
});

test("pane source resolves agents and managed workers but excludes shells and the Router", () => {
  const f = fixture({
    current: "w7:p1",
    find: (id) => (id === "w7:p1" ? { pane_id: id, is_agent: false, kind: "", status: "shell", machine: "" } : null),
  });
  assert.equal(f.shared.handoverSourceForPane("w7:p1"), null, "plain shell has no handover entry");

  const f2 = fixture({
    current: "w5:p1",
    find: () => ({ pane_id: "w5:p1", is_agent: true, kind: "codex", status: "working", machine: "", run: ["gpt-x", "medium"] }),
    workerAtPane: () => ({ name: "fix", alias: "cx", status: "working", run: ["gpt-x", "medium"] }),
  });
  const src = f2.shared.handoverSourceForPane("w5:p1");
  assert.equal(src.source_type, "pane");
  assert.equal(src.kind, "codex");
  assert.equal(src.alias, "cx");
  assert.equal(src.model, "gpt-x");
  assert.equal(src.effort, "medium");
  assert.equal(src.running, true);

  const f3 = fixture({
    find: () => ({ pane_id: "w1:p1", is_agent: true, kind: "claude", is_router: true, status: "idle" }),
    isLocalRouter: (v) => !!v?.is_router,
  });
  assert.equal(f3.shared.handoverSourceForPane("w1:p1"), null, "the Router keeps its own switch flow");
});

test("external and history sources carry their ids and history is never running", () => {
  const ext = { id: "x3", kind: "codex", machine: "", alias: "", status: "working", live: true, cwd: "/repo" };
  const f = fixture({ ext: [ext], extCur: "x3" });
  const e = f.shared.handoverSourceForExternal("x3");
  assert.equal(e.source_type, "external");
  assert.equal(e.running, true);
  assert.equal(e.cwd, "/repo");
  assert.equal(f.shared.resolveHandoverSource("ext").source_id, "x3");
  Object.assign(ext, { status: "idle", can_stop: true, send_via: "headless" });
  assert.equal(f.shared.handoverSourceForExternal("x3").running, true, "a stoppable headless turn is still running");

  const h = { id: "s-9", kind: "claude", machine: "macbook", cwd: "/repo" };
  const f2 = fixture({ extCur: "h:s-9", historyEntry: (id) => (id === "s-9" ? h : null) });
  const hist = f2.shared.handoverSourceForHistory("s-9");
  assert.equal(hist.source_type, "history");
  assert.equal(hist.running, false);
  assert.equal(f2.shared.resolveHandoverSource("ext").source_id, "s-9");
});

test("idle source submits once without confirm and navigates to the full pane id", async () => {
  const f = fixture();
  const { h, spies } = host();
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, true);
  assert.equal(f.calls.api.length, 1);
  assert.equal(f.calls.api[0].path, "/api/handover/switch");
  assert.equal(f.calls.api[0].opts.body.interrupt_confirmed, false);
  assert.equal(f.context.location.hash, "#/p/w9%3Ap1%40macbook");
  assert.equal(spies.closed, 1);
  assert.deepEqual(f.calls.asks, []);
});

test("running source asks with the exact copy before the first request and sends confirmed", async () => {
  const f = fixture();
  const prompts = [];
  f.shared.ask = async (opts) => { prompts.push(opts); return true; };
  const { h, spies } = host({ source: { source_type: "pane", source_id: "w2:p1@macbook", running: true } });
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, true);
  assert.equal(prompts.length, 1);
  assert.equal(prompts[0].title, "中断当前轮次并切换？");
  assert.equal(prompts[0].text, "原会话正在运行。切换会中断当前这轮，随后关闭原会话并启动新 Agent。旧对话仍可翻看。");
  assert.equal(prompts[0].ok, "中断并切换");
  assert.equal(prompts[0].warn, true);
  assert.equal(f.calls.api[0].opts.body.interrupt_confirmed, true);
  assert.ok(spies.closed >= 1);
});

test("cancelling the pre-submit confirm sends nothing, touches nothing and reopens the sheet", async () => {
  const f = fixture();
  f.shared.ask = async () => null;
  const { h, noteEl, spies } = host({ source: { source_type: "external", source_id: "x3", running: true } });
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.cancelled, true);
  assert.equal(f.calls.api.length, 0);
  assert.equal(spies.reopened, 1);
  assert.equal(noteEl.value, "  优先补失败用例  ");
});

test("409 interrupt_required asks and retries once with confirmation", async () => {
  const f = fixture();
  let calls = 0;
  f.shared.api = async () => {
    calls++;
    if (calls === 1) throw Object.assign(new Error("busy"), { status: 409, code: "interrupt_required" });
    return { pane_id: "w9:p1" };
  };
  const prompts = [];
  f.shared.ask = async (opts) => { prompts.push(opts); return true; };
  const { h, spies } = host({ source: { source_type: "external", source_id: "x1", running: false } });
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, true);
  assert.equal(calls, 2);
  assert.equal(prompts.length, 1);
  assert.equal(f.calls.api.length, 0, "fake api replaced the recorder");
  assert.ok(spies.closed >= 1);
  assert.equal(f.context.location.hash, "#/p/w9%3Ap1");
});

test("cancelling the 409 confirm does not retry and reopens with inputs intact", async () => {
  const f = fixture();
  let calls = 0;
  f.shared.api = async () => {
    calls++;
    throw Object.assign(new Error("busy"), { status: 409, code: "interrupt_required" });
  };
  f.shared.ask = async () => null;
  const { h, errorEl, spies } = host();
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.cancelled, true);
  assert.equal(calls, 1);
  assert.equal(spies.reopened, 1);
  assert.equal(errorEl.hidden, true, "cancellation is not an error");
});

test("a non-interrupt 409 or other failure shows the error, keeps the sheet and never asks", async () => {
  const f = fixture();
  f.shared.api = async () => { throw Object.assign(new Error("machine offline"), { status: 409, code: "machine_offline" }); };
  let asked = 0;
  f.shared.ask = async () => { asked++; return true; };
  const { h, errorEl, noteEl, spies } = host();
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, false);
  assert.equal(asked, 0);
  assert.equal(errorEl.hidden, false);
  assert.equal(errorEl.textContent, "machine offline");
  assert.equal(spies.closed, 0);
  assert.equal(noteEl.value, "  优先补失败用例  ");
});

test("a 409 after an already confirmed request is surfaced instead of re-prompting", async () => {
  const f = fixture();
  f.shared.api = async () => { throw Object.assign(new Error("still busy"), { status: 409, code: "interrupt_required" }); };
  let asked = 0;
  f.shared.ask = async () => { asked++; return true; };
  const { h, errorEl, spies } = host({ source: { source_type: "pane", source_id: "w2:p1", running: true } });
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, false);
  assert.equal(asked, 1, "only the upfront confirm");
  assert.equal(errorEl.textContent, "still busy");
  assert.equal(spies.reopened, 1, "the sheet closed for confirmation must reopen on failure");
});

test("a failure after the stale-state confirmation reopens the sheet with the error", async () => {
  const f = fixture();
  let calls = 0;
  f.shared.api = async () => {
    calls++;
    if (calls === 1) throw Object.assign(new Error("busy"), { status: 409, code: "interrupt_required" });
    throw Object.assign(new Error("target launch failed"), { status: 502 });
  };
  const { h, errorEl, spies } = host();
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, false);
  assert.equal(calls, 2);
  assert.equal(spies.reopened, 1);
  assert.equal(errorEl.hidden, false);
  assert.equal(errorEl.textContent, "target launch failed");
});

test("warning is shown verbatim without a contradictory success while navigation still happens", async () => {
  const f = fixture();
  f.shared.api = async () => ({ pane_id: "w9:p1", warning: "首条任务还没送达，请检查" });
  const { h } = host();
  await f.shared.submitHandoverPicker(h);
  assert.ok(f.calls.toasts.some((t) => t.msg === "首条任务还没送达，请检查" && t.kind === "attn"));
  assert.equal(f.calls.toasts.some((t) => /已交接/.test(t.msg)), false);
  assert.equal(f.context.location.hash, "#/p/w9%3Ap1");
});

test("starting worker warning without a pane is not reported as navigation failure", async () => {
  const f = fixture();
  f.shared.api = async () => ({ worker: "job", warning: "新 worker 正在启动，窗格出现后可直接跳转" });
  const { h } = host();
  await f.shared.submitHandoverPicker(h);
  assert.deepEqual(f.calls.toasts, [{ msg: "新 worker 正在启动，窗格出现后可直接跳转", kind: "attn" }]);
  assert.equal(f.context.location.hash, "");
});

test("missing pane id reports a follow-up toast without throwing", async () => {
  const f = fixture();
  f.shared.api = async () => ({ ok: true });
  const { h } = host();
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, true);
  assert.ok(f.calls.toasts.some((t) => /从列表进入/.test(t.msg)));
});

test("pane entry hides for shells and shows for agents via syncPaneHandoverEntry", () => {
  const f = fixture({
    current: "w7:p1",
    find: () => ({ pane_id: "w7:p1", is_agent: false, status: "shell" }),
  });
  f.shared.syncPaneHandoverEntry();
  assert.equal(f.paneBtn.hidden, true);

  const f2 = fixture({
    current: "w3:p1",
    find: () => ({ pane_id: "w3:p1", is_agent: true, kind: "codex", status: "blocked" }),
  });
  f2.shared.syncPaneHandoverEntry();
  assert.equal(f2.paneBtn.hidden, false);
});

test("click delegation resolves the source and opens the picker with the toggle button", async () => {
  const f = fixture({
    current: "w6:p1@macbook",
    find: () => ({ pane_id: "w6:p1@macbook", is_agent: true, kind: "claude", status: "done" }),
  });
  let opened = null;
  f.shared.openHandoverPicker = async (source, btn) => { opened = { source, btn }; };
  const item = { dataset: { handoverOpen: "pane" } };
  const event = { target: { closest: (sel) => (sel === "[data-handover-open]" ? item : null) } };
  await f.listeners.get("click")(event);
  assert.ok(opened);
  assert.equal(opened.source.source_id, "w6:p1@macbook");
  assert.equal(opened.btn, item);
});

test("missing source on click toasts instead of opening", async () => {
  const f = fixture();
  const item = { dataset: { handoverOpen: "pane" } };
  await f.listeners.get("click")({ target: { closest: () => item } });
  assert.ok(f.calls.toasts.some((t) => /找不到这个会话/.test(t.msg)));
});

test("i18n dictionary ships zh/en handover copy with matching placeholders", () => {
  const entries = {};
  const ctx = {
    console,
    globalThis: {},
    CollieI18n: { add: (e) => Object.assign(entries, e) },
  };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readFileSync(new URL("../../web/i18n-sessions.js", import.meta.url), "utf8"), ctx);
  for (const key of [
    "handover.note", "handover.machineHint", "handover.noteLabel", "handover.notePlaceholder",
    "handover.confirmTitle", "handover.confirmText", "handover.confirmOk", "handover.done",
    "handover.sourceMissing", "handover.navigateFailed",
  ]) {
    assert.ok(Array.isArray(entries[key]), key);
    assert.equal(entries[key].length, 2, `${key} needs zh/en`);
    assert.ok(entries[key][0] && entries[key][1], key);
  }
  assert.equal(entries["handover.confirmTitle"][0], "中断当前轮次并切换？");
  assert.equal(entries["handover.confirmText"][0], "原会话正在运行。切换会中断当前这轮，随后关闭原会话并启动新 Agent。旧对话仍可翻看。");
  assert.equal(entries["handover.confirmOk"][0], "中断并切换");
  assert.doesNotMatch(entries["handover.confirmText"][1], /[一-鿿]/);
});

test("shell markup wires all three entry surfaces and the new script is loaded", () => {
  const views = readFileSync(new URL("../../web/shell-views.js", import.meta.url), "utf8");
  assert.match(views, /id="more-menu"[\s\S]*?data-handover-open="pane"[\s\S]*?data-act="interrupt"/);
  assert.match(views, /id="x-more-menu"[\s\S]*?data-handover-open="ext"/);
  const index = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  assert.match(index, /<script src="\/app-handover-switch\.js"><\/script>/);
  // The new module stays within the project file-size convention.
  const bytes = Buffer.byteLength(source);
  assert.ok(bytes < 20000, `app-handover-switch.js too large: ${bytes}`);
});

test("app-menus exposes the handover opener and branches submit by sheet mode", () => {
  const menus = readFileSync(new URL("../../web/app-menus.js", import.meta.url), "utf8");
  assert.match(menus, /get openHandoverPicker/);
  assert.match(menus, /async function openHandoverPicker/);
  assert.match(menus, /routerPickerForm\._handover === true/);
  assert.match(menus, /submitHandoverPicker/);
  // Main Router endpoint and copy remain untouched.
  assert.match(menus, /\/api\/super\/router\/switch-agent/);
  assert.match(menus, /menu\.noteSwitch/);
});

function previewForm({ selection, canSubmit = true } = {}) {
  const stale = { count: 0 };
  const form = {
    elements: { handover_note: { value: "补充" } },
    _handoverPreview: { selection: () => selection, canSubmit: () => canSubmit, markStale: () => { stale.count++; } },
  };
  return { form, stale };
}

test("the preview selection rides along with the switch request", async () => {
  const f = fixture();
  const picked = { revision: "r1", goal: "修好失败用例", turns: [0, 2] };
  const { form } = previewForm({ selection: picked });
  const { h } = host({ form });
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, true);
  assert.deepEqual(JSON.parse(JSON.stringify(f.calls.api[0].opts.body.selection)), picked);
  assert.equal(f.calls.api[0].opts.body.note, "补充");
});

test("an unloaded or empty preview blocks the request", async () => {
  for (const [selection, canSubmit, text] of [[null, false, "读取完成"], [{ revision: "r", goal: "", turns: [] }, false, "至少保留"]]) {
    const f = fixture();
    const { form } = previewForm({ selection, canSubmit });
    const { h, errorEl } = host({ form });
    const result = await f.shared.submitHandoverPicker(h);
    assert.equal(result.cancelled, true);
    assert.equal(f.calls.api.length, 0, "nothing is sent");
    assert.match(errorEl.textContent, new RegExp(text));
  }
});

test("source_changed marks the preview stale and keeps the sheet open", async () => {
  const err = Object.assign(new Error("会话内容已更新，请刷新交接预览后重新选择"), { status: 409, code: "source_changed" });
  const f = fixture({ api: async () => { throw err; } });
  const { form, stale } = previewForm({ selection: { revision: "old", goal: "g", turns: [] } });
  const { h, errorEl, spies } = host({ form });
  const result = await f.shared.submitHandoverPicker(h);
  assert.equal(result.ok, false);
  assert.equal(stale.count, 1);
  assert.equal(spies.reopened, 1);
  assert.equal(errorEl.hidden, false);
  assert.equal(f.shared.sourceChangedError(Object.assign(new Error(), { status: 409, error_code: "source_changed" })), true);
  assert.equal(f.shared.sourceChangedError(Object.assign(new Error(), { status: 409, code: "interrupt_required" })), false);
});
