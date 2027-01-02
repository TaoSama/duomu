import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  const changingArchive =");
const end = app.indexOf("  async function closeTerm(", start);

function fixture(others, {
  changeSession = false,
  apiResult = {},
  kind = "codex",
  status = "working",
  choice = "alt",
  worker = null,
  failStop = null,
  failMark = null,
  ext = [],
  onAsk = null,
  onApi = null,
  onMark = null,
  view = "collie",
  current = "",
} = {}) {
  const requests = [], confirmations = [], marks = [], toasts = [], goBackCalls = [];
  const target = { pane_id: "target", workspace_id: "work", session: "thread", status, kind, gen: 7 };
  const state = { agents: [target, ...others], shells: [] };
  const extList = ext.map((e) => ({ ...e }));
  let currentWorker = worker ? { ...worker } : null;
  let markSeq = 0;
  const runtime = vm.runInNewContext([
    "let state = initial, ext = initialExt;",
    "const find = (id) => state.agents.find((a) => a.pane_id === id);",
    app.slice(start, end),
    "({ archiveRow, getState: () => state, getExt: () => ext, setWorker: (w) => { setWorkerRef(w); } })",
  ].join("\n"), {
    initial: state,
    initialExt: extList,
    view,
    current,
    goBack: (force) => { goBackCalls.push(force); },
    setWorkerRef: (w) => { currentWorker = w; },
    ask(opts) {
      confirmations.push(opts);
      if (changeSession) target.session = "another-thread";
      if (onAsk) onAsk({ target, state, ext: extList, setWorker: (w) => { currentWorker = w; }, opts });
      return opts.alt ? choice : !!choice;
    },
    api: async (url, opts) => {
      requests.push([url, opts?.body ? JSON.parse(JSON.stringify(opts.body)) : undefined, opts?.hub]);
      if (onApi) await onApi({ url, opts, target, state, ext: extList, setWorker: (w) => { currentWorker = w; } });
      if (failStop && (url.endsWith("/close") || url === "/api/super/stop" || /\/api\/external\/.+\/stop$/.test(url))) throw failStop;
      return typeof apiResult === "function" ? apiResult(url, opts) : apiResult;
    },
    paneURL: (id, action) => `/api/panes/${id}/${action}`,
    sessionPath: (row) => row.session,
    workerAtPane: (id) => (id === "target" ? currentWorker : null),
    setMark: async (key, change) => {
      marks.push([key, JSON.parse(JSON.stringify(change))]);
      const ret = onMark ? await onMark({ key, change, target, state, ext: extList }) : undefined;
      if (failMark) throw failMark;
      if (ret !== undefined) return ret;
      if (change.collie_archived) return { collie_archived: true, archive_version: ++markSeq };
      return undefined;
    },
    AGENT_LABEL: { codex: "Codex", claude: "Claude", agy: "Antigravity" },
    toast: (msg, kind, opts) => toasts.push({ msg, kind, opts }),
    loadExternal() {}, loadHistory() {},
  });
  return {
    ...runtime, target, requests, confirmations, marks, toasts, goBackCalls,
    archive: (row) => runtime.archiveRow(row ?? {
      id: "target", key: "key", name: "Task", kind, src: "pane", ws: "work",
      session: "thread", status, rawStatus: status,
    }, true),
  };
}

for (const others of [[], [{ pane_id: "sibling", workspace_id: "work", status: "working" }]]) {
  test(`stop-and-archive on a running Codex pane closes only that pane (${others.length} siblings)`, async () => {
    const f = fixture(others, { choice: "alt" });
    await f.archive();
    assert.deepEqual(f.requests.map(([url, body]) => [url, body?.just_closed]), [
      ["/api/panes/target/close", undefined],
      ["/api/sessions/thread/archive", true],
    ]);
    assert.deepEqual(f.requests[0][1], { expect: { kind: "codex", session: "thread", gen: 7 } });
    assert.deepEqual(Array.from(f.getState().agents), others);
    assert.equal(f.confirmations[0].ok, "仅归档，后台继续");
    assert.equal(f.confirmations[0].alt, "停止并归档");
    assert.equal(f.confirmations[0].altWarn, true);
    assert.match(f.confirmations[0].text, /还在运行/);
  });
}

test("archive-keep-running on a running Codex pane archives in Duomu without closing the pane", async () => {
  const f = fixture([], { choice: "ok" });
  await f.archive();
  assert.deepEqual(f.requests, []);
  assert.equal(f.getState().agents.length, 1);
  assert.equal(f.marks.length, 1);
  assert.equal(f.marks[0][0], "key");
  assert.equal(f.marks[0][1].collie_archived, true);
  assert.equal(f.toasts[0].msg, "已归档");
  assert.equal(f.toasts[0].opts?.action?.label, "撤销");

  await f.toasts[0].opts.action.onClick();
  assert.deepEqual(f.requests, []);
  assert.deepEqual(f.marks.at(-1), ["key", { collie_archived: false }]);
  assert.equal(f.toasts.at(-1).msg, "已取消归档");
});

test("cancelling a running archive dialog performs no stop or archive", async () => {
  const f = fixture([], { choice: null });
  await f.archive();
  assert.deepEqual(f.requests, []);
  assert.deepEqual(f.marks, []);
  assert.deepEqual(f.toasts, []);
  assert.equal(f.getState().agents.length, 1);
});

for (const kind of ["claude", "agy"]) {
  test(`running ${kind} non-worker pane can be stopped before archiving or kept running`, async () => {
    const stopped = fixture([], { kind, status: "working", choice: "alt" });
    await stopped.archive();
    assert.deepEqual(stopped.requests.map(([url, body]) => [url, body?.just_closed]), [
      ["/api/panes/target/close", undefined],
      ["/api/sessions/thread/archive", true],
    ]);
    assert.equal(stopped.getState().agents.length, 0);
    assert.equal(stopped.marks[0][1].collie_archived, true);

    const kept = fixture([], { kind, status: "working", choice: "ok" });
    await kept.archive();
    assert.deepEqual(kept.requests.map(([url, body]) => [url, body?.just_closed]), [
      ["/api/sessions/thread/archive", false],
    ]);
    assert.equal(kept.getState().agents.length, 1);
    assert.equal(kept.marks[0][1].collie_archived, true);
  });
}

test("stopping a running worker pane uses /api/super/stop before archiving", async () => {
  const f = fixture([], {
    kind: "claude",
    status: "working",
    choice: "alt",
    worker: { name: "w-1", created_at: "2026-01-02T00:00:00Z" },
  });
  await f.archive();
  assert.deepEqual(f.requests, [
    ["/api/super/stop", { worker: "w-1", created_at: "2026-01-02T00:00:00Z" }, false],
    ["/api/sessions/thread/archive", { kind: "claude", just_closed: true }, undefined],
  ]);
  assert.equal(f.getState().agents.length, 0);
  assert.equal(f.marks[0][1].collie_archived, true);
});

test("stop failure aborts archive, leaves session unarchived and reports why without undo", async () => {
  const err = Object.assign(new Error("pane busy"), { status: 502 });
  const f = fixture([], { kind: "claude", status: "working", choice: "alt", failStop: err });
  await f.archive();
  assert.deepEqual(f.requests.map(([url]) => url), ["/api/panes/target/close"]);
  assert.deepEqual(f.marks, []);
  assert.equal(f.getState().agents.length, 1);
  assert.equal(f.toasts.length, 1);
  assert.equal(f.toasts[0].kind, "attn");
  assert.match(f.toasts[0].msg, /停止失败，未归档：pane busy/);
  assert.equal(f.toasts[0].opts, undefined);
});

test("worker stop failure aborts archive and reports the stop error", async () => {
  const err = Object.assign(new Error("worker stop already in progress"), { status: 409 });
  const f = fixture([], {
    kind: "agy",
    status: "blocked",
    choice: "alt",
    worker: { name: "w-2", created_at: "2026-01-02T00:00:00Z" },
    failStop: err,
  });
  await f.archive();
  assert.deepEqual(f.requests.map(([url]) => url), ["/api/super/stop"]);
  assert.deepEqual(f.marks, []);
  assert.equal(f.getState().agents.length, 1);
  assert.match(f.toasts[0].msg, /停止失败，未归档：worker stop already in progress/);
  assert.equal(f.toasts[0].opts, undefined);
});

test("idle Codex pane keeps today's single-choice confirmation and closes before archiving", async () => {
  const f = fixture([], { kind: "codex", status: "idle", choice: "ok" });
  await f.archive();
  assert.equal(f.confirmations[0].alt, undefined);
  assert.equal(f.confirmations[0].ok, "归档");
  assert.deepEqual(f.requests.map(([url, body]) => [url, body?.just_closed]), [
    ["/api/panes/target/close", undefined],
    ["/api/sessions/thread/archive", true],
  ]);
  assert.equal(f.getState().agents.length, 0);
});

test("an archive confirmation cannot close a pane that switched sessions", async () => {
  const f = fixture([], { changeSession: true, choice: "alt" });
  await f.archive();
  assert.deepEqual(f.requests, []);
  assert.deepEqual(f.marks, []);
  assert.equal(f.toasts[0].opts, undefined, "a pane-changed guard must not offer an undo that mutates the old session");
});

test("archiving offers an undo toast action that unarchives on agent and hub", async () => {
  const f = fixture([], { choice: "alt" });
  await f.archive();
  assert.equal(f.toasts.length, 1);
  assert.equal(f.toasts[0].msg, "已归档");
  assert.equal(f.toasts[0].opts?.action?.label, "撤销");

  await f.toasts[0].opts.action.onClick();
  assert.deepEqual(f.requests.at(-1).slice(0, 2), ["/api/sessions/thread/unarchive", { kind: "codex", just_closed: false }]);
  assert.deepEqual(f.marks.at(-1), ["key", { collie_archived: false }]);
  assert.equal(f.toasts.at(-1).msg, "已取消归档");
  assert.equal(f.toasts.at(-1).opts, undefined);
});

test("archiving with a note still offers undo", async () => {
  const f = fixture([], { choice: "alt", apiResult: { note: "仅在 Duomu 隐藏" } });
  await f.archive();
  assert.equal(f.toasts[0].kind, "attn");
  assert.equal(f.toasts[0].opts?.action?.label, "撤销");
});

function projectArchiveFixture({
  failMark = "",
  failMarkError = null,
  failNative = "",
  failStop = "",
  failStopStatus = 502,
  note = "",
  agents = [],
  ext = [],
  workers = {},
  choice = "ok",
  onAsk = null,
  onApi = null,
  onMark = null,
  stopResult = { ok: true, stopped: true },
} = {}) {
  const events = [], confirmations = [], toasts = [], markChanges = [];
  const state = { agents: agents.map((a) => ({ ...a })), shells: [] };
  const extList = ext.map((e) => ({ ...e }));
  let markSeq = 0;
  const runtime = vm.runInNewContext([
    "let state = initial, ext = initialExt;",
    "const find = (id) => state.agents.find((a) => a.pane_id === id);",
    app.slice(start, end),
    "({ archiveProjectSessions, getState: () => state, getExt: () => ext, side: () => ({ view: sideView, kind: sideKind, fold: sideFold }) })",
  ].join("\n"), {
    initial: state,
    initialExt: extList,
    view: "collie",
    sideView: "all",
    sideKind: "",
    sideFold: {},
    store: { set: (key, value) => { events.push(["store", key, value]); } },
    renderSessions: () => { events.push(["render"]); },
    loadLifecycle: async (group) => { events.push(["lifecycle", group]); },
    $: () => ({ focus: () => { events.push(["focus", "archived"]); }, scrollIntoView() {} }),
    ask(opts) {
      confirmations.push(opts);
      if (onAsk) onAsk({ state, ext: extList, opts });
      return opts.alt ? choice : !!choice;
    },
    api: async (url, opts) => {
      events.push(["api", url, opts?.body?.just_closed]);
      if (onApi) await onApi({ url, opts, state, ext: extList });
      if (failStop && (url.includes(failStop) || (url === "/api/super/stop" && opts.body.worker === failStop))) {
        const err = new Error("stop boom");
        err.status = failStopStatus;
        throw err;
      }
      if (failNative && url.includes(failNative)) {
        const err = new Error("native boom");
        err.status = 502;
        throw err;
      }
      if (/\/api\/external\/.+\/stop$/.test(url)) {
        return typeof stopResult === "function" ? stopResult(url, opts) : stopResult;
      }
      const responseNote = typeof note === "function" ? note(url, opts.body) : note;
      return responseNote ? { note: responseNote } : {};
    },
    paneURL: (id, action) => `/api/panes/${id}/${action}`,
    sessionPath: (row) => row.session,
    workerAtPane: (id) => workers[id] || null,
    setMark: async (key, change) => {
      events.push(["mark", key, change.collie_archived]);
      markChanges.push([key, JSON.parse(JSON.stringify(change))]);
      const ret = onMark ? await onMark({ key, change, state, ext: extList }) : undefined;
      if (key === failMark) throw failMarkError || new Error("mark boom");
      if (ret !== undefined) return ret;
      if (change.collie_archived) return { collie_archived: true, archive_version: ++markSeq };
      return undefined;
    },
    AGENT_LABEL: { claude: "Claude", codex: "Codex", agy: "Antigravity" },
    toast: (msg, kind, opts) => toasts.push({ msg, kind, opts }),
    loadExternal: async () => { events.push(["load", "external"]); },
    loadHistory: async () => { events.push(["load", "history"]); },
  });
  return { ...runtime, events, confirmations, toasts, markChanges };
}

function projectRow(key, name = key) {
  return { id: key, key, name, kind: "claude", src: "ext", session: "s-" + key, cwd: "/work/repo" };
}

test("project archive confirms once, reuses the native operation sequentially and refreshes once", async () => {
  const rows = [
    projectRow("a", "Alpha"), projectRow("b", "Beta"), projectRow("a", "Duplicate"),
    { id: "term", key: "", session: "", term: "shell", name: "Terminal" },
  ];
  const f = projectArchiveFixture();
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(f.confirmations.length, 1);
  assert.equal(results.length, 2);
  assert.deepEqual(f.events, [
    ["mark", "a", true], ["api", "/api/sessions/s-a/archive", false],
    ["mark", "b", true], ["api", "/api/sessions/s-b/archive", false],
    ["load", "external"], ["load", "history"],
  ]);
  assert.equal(f.toasts.at(-1).msg, "已归档 2 个会话");
  const action = f.toasts.at(-1).opts.action;
  assert.equal(action.label, "查看已归档");
  await action.onClick();
  assert.equal(f.side().view, "status");
  assert.equal(f.side().kind, "");
  assert.equal(f.side().fold["status:archived"], false);
  assert.ok(f.events.some((event) => event[0] === "lifecycle" && event[1] === "archived"));
  assert.ok(f.events.some((event) => event[0] === "focus" && event[1] === "archived"));
});

test("project archive continues after failures and names every failed or partial session", async () => {
  const rows = [projectRow("a", "Alpha"), projectRow("b", "Beta"), projectRow("c", "Gamma")];
  const f = projectArchiveFixture({ failMark: "b", failNative: "s-c" });
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(results.length, 3);
  assert.equal(results[0].result.ok, true);
  assert.equal(results[1].result.reason, "error");
  assert.equal(results[2].result.partial, true);
  assert.deepEqual(f.events.filter((e) => e[0] === "mark").map((e) => e[1]), ["a", "b", "c"]);
  assert.equal(f.events.filter((e) => e[0] === "load").length, 2);
  assert.equal(f.confirmations.length, 2, "failures must remain in a dialog until explicitly dismissed");
  const details = f.confirmations[1];
  assert.match(details.title, /2/);
  assert.match(details.text, /Beta: mark boom/);
  assert.match(details.text, /Gamma: 已在 Duomu 归档，但 Claude 那边没改成：native boom/);
  assert.doesNotMatch(details.text, /Alpha: /);
  const toast = f.toasts.at(-1);
  assert.equal(toast.kind, "attn");
  assert.match(toast.msg, /2\/3/);
  assert.doesNotMatch(toast.msg, /Beta|Gamma/, "acknowledged failure details stay out of the expiring toast");
});

test("project archive surfaces native notes instead of hiding them in an all-success toast", async () => {
  const rows = [projectRow("a", "Alpha")];
  const f = projectArchiveFixture({ note: "native note" });
  await f.archiveProjectSessions("repo", rows);
  assert.equal(f.toasts.at(-1).kind, "attn");
  assert.match(f.toasts.at(-1).msg, /Alpha: 已在 Duomu 归档。native note/);
});

test("project archive shows an identical Claude CLI note once for the whole project", async () => {
  const note = "Claude Code 命令行没有会话归档。";
  const rows = [projectRow("a", "Alpha"), projectRow("b", "Beta"), projectRow("c", "Gamma")];
  const f = projectArchiveFixture({ note });
  await f.archiveProjectSessions("repo", rows);
  const toast = f.toasts.at(-1);
  assert.equal(toast.kind, "attn");
  assert.equal(toast.msg.split(note).length - 1, 1, `note repeated in: ${toast.msg}`);
  assert.match(toast.msg, /已在 Duomu 归档 3\/3 个会话/);
  assert.match(toast.msg, /Alpha, Beta, Gamma: 已在 Duomu 归档。Claude Code 命令行没有会话归档。/);
  assert.equal(f.confirmations.length, 1, "successful archives do not open the failure dialog");
});

test("project archive keeps distinct notes and leaves sessions without notes out of the details", async () => {
  const same = "shared note";
  const rows = [
    projectRow("a", "Alpha"), projectRow("b", "Beta"), projectRow("c", "Gamma"),
    { ...projectRow("d", "Delta"), kind: "codex" },
  ];
  const f = projectArchiveFixture({
    note: (url, body) => body.kind !== "claude" ? "" : url.includes("s-c") ? "special note" : same,
  });
  await f.archiveProjectSessions("repo", rows);
  const msg = f.toasts.at(-1).msg;
  assert.equal(msg.split(same).length - 1, 1);
  assert.equal(msg.split("special note").length - 1, 1);
  assert.match(msg, /Alpha, Beta: 已在 Duomu 归档。shared note/);
  assert.match(msg, /Gamma: 已在 Duomu 归档。special note/);
  assert.doesNotMatch(msg, /Delta: /, "a Codex success without a note adds no detail row");
});

test("batch archive with running sessions offers keep-running choice that leaves running panes open", async () => {
  const agents = [
    { pane_id: "p-codex-run", session: "s-cr", kind: "codex", status: "working", gen: 1 },
    { pane_id: "p-claude-run", session: "s-clr", kind: "claude", status: "working", gen: 2 },
    { pane_id: "p-codex-idle", session: "s-ci", kind: "codex", status: "idle", gen: 3 },
  ];
  const rows = [
    { id: "p-codex-run", key: "k-cr", name: "Codex Run", kind: "codex", src: "pane", session: "s-cr", status: "working", rawStatus: "working" },
    { id: "p-claude-run", key: "k-clr", name: "Claude Run", kind: "claude", src: "pane", session: "s-clr", status: "working", rawStatus: "working" },
    { id: "p-codex-idle", key: "k-ci", name: "Codex Idle", kind: "codex", src: "pane", session: "s-ci", status: "idle", rawStatus: "idle" },
  ];
  const f = projectArchiveFixture({ agents, choice: "ok" });
  const { results } = await f.archiveProjectSessions("repo", rows, { title: "归档选中的 3 个会话？" });
  assert.equal(f.confirmations.length, 1);
  assert.equal(f.confirmations[0].title, "归档选中的 3 个会话？");
  assert.equal(f.confirmations[0].ok, "仅归档，后台继续");
  assert.equal(f.confirmations[0].alt, "停止并归档");
  assert.equal(f.confirmations[0].altWarn, true);
  assert.match(f.confirmations[0].text, /3 个会话.*2 个还在运行.*1 个空闲 Codex 窗格/);
  assert.equal(results.every((x) => x.result.ok), true);
  assert.deepEqual(f.getState().agents.map((a) => a.pane_id), ["p-codex-run", "p-claude-run"]);
  assert.deepEqual(f.events.filter((e) => e[0] === "api"), [
    ["api", "/api/sessions/s-clr/archive", false],
    ["api", "/api/panes/p-codex-idle/close", undefined],
    ["api", "/api/sessions/s-ci/archive", true],
  ]);
  assert.deepEqual(f.events.filter((e) => e[0] === "mark"), [
    ["mark", "k-cr", true],
    ["mark", "k-clr", true],
    ["mark", "k-ci", true],
  ]);
});

test("batch archive stop-and-archive stops running sessions first and leaves failed stops unarchived", async () => {
  const agents = [
    { pane_id: "p-worker", session: "s-w", kind: "claude", status: "working", gen: 1 },
    { pane_id: "p-fail", session: "s-f", kind: "agy", status: "working", gen: 2 },
    { pane_id: "p-codex", session: "s-c", kind: "codex", status: "blocked", gen: 3 },
  ];
  const rows = [
    { id: "p-worker", key: "k-w", name: "Worker", kind: "claude", src: "pane", session: "s-w", status: "working", rawStatus: "working" },
    { id: "p-fail", key: "k-f", name: "Stuck Agy", kind: "agy", src: "pane", session: "s-f", status: "working", rawStatus: "working" },
    { id: "p-codex", key: "k-c", name: "Codex Blocked", kind: "codex", src: "pane", session: "s-c", status: "blocked", rawStatus: "blocked" },
  ];
  const f = projectArchiveFixture({
    agents,
    workers: { "p-worker": { name: "w-batch", created_at: "2026-01-02T00:00:00Z" } },
    failStop: "p-fail",
    choice: "alt",
  });
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(results[0].result.ok, true);
  assert.equal(results[1].result.ok, false);
  assert.equal(results[1].result.reason, "stop_failed");
  assert.equal(results[2].result.ok, true);
  assert.deepEqual(f.getState().agents.map((a) => a.pane_id), ["p-fail"]);
  assert.deepEqual(f.events.filter((e) => e[0] === "mark"), [
    ["mark", "k-w", true],
    ["mark", "k-c", true],
  ]);
  assert.equal(f.confirmations.length, 2);
  assert.match(f.confirmations[1].text, /Stuck Agy: 停止失败，未归档：stop boom/);
  assert.match(f.toasts.at(-1).msg, /2\/3/);
});

// ── Review round-1 regression tests (each fails on 379895a2b) ──

test("finding 1: stop refuses when pane restarts at a new generation with the same session", async () => {
  const f = fixture([], {
    kind: "codex",
    status: "working",
    choice: "alt",
    onAsk: ({ target }) => { target.gen = 8; },
  });
  await f.archive();
  assert.deepEqual(f.requests, [], "must not close the restarted generation 8");
  assert.deepEqual(f.marks, []);
  assert.equal(f.getState().agents.length, 1);
  assert.equal(f.getState().agents[0].gen, 8);
  assert.equal(f.toasts[0].opts, undefined);
});

test("finding 1: stop refuses when worker created_at changes while dialog is open", async () => {
  const f = fixture([], {
    kind: "claude",
    status: "working",
    choice: "alt",
    worker: { name: "w-1", created_at: "2026-01-02T00:00:00Z" },
    onAsk: ({ setWorker }) => { setWorker({ name: "w-1", created_at: "2026-01-02T00:05:00Z" }); },
  });
  await f.archive();
  assert.deepEqual(f.requests, [], "must not stop the newer worker generation");
  assert.deepEqual(f.marks, []);
  assert.equal(f.toasts[0].opts, undefined);
});

test("finding 1: stopping generation 7 removes only generation 7 if generation 8 arrives in flight", async () => {
  const f = fixture([], {
    kind: "codex",
    status: "working",
    choice: "alt",
    view: "pane",
    current: "target",
    onApi: ({ url, state }) => {
      if (url.endsWith("/close")) {
        state.agents = [{ pane_id: "target", workspace_id: "work", session: "thread", status: "working", kind: "codex", gen: 8 }];
      }
    },
  });
  await f.archive();
  assert.deepEqual(f.requests[0][1], { expect: { kind: "codex", session: "thread", gen: 7 } });
  assert.equal(f.getState().agents.length, 1, "generation 8 must remain in state.agents");
  assert.equal(f.getState().agents[0].gen, 8);
  assert.deepEqual(f.goBackCalls, [], "must not navigate away from generation 8");
});

test("finding 2: mixed batch keep-running skips an idle Codex pane that starts working while dialog is open", async () => {
  const agents = [
    { pane_id: "p-claude-run", session: "s-clr", kind: "claude", status: "working", gen: 1 },
    { pane_id: "p-codex-idle", session: "s-ci", kind: "codex", status: "idle", gen: 2 },
  ];
  const rows = [
    { id: "p-claude-run", key: "k-clr", name: "Claude Run", kind: "claude", src: "pane", session: "s-clr", status: "working", rawStatus: "working" },
    { id: "p-codex-idle", key: "k-ci", name: "Codex Idle", kind: "codex", src: "pane", session: "s-ci", status: "idle", rawStatus: "idle" },
  ];
  const f = projectArchiveFixture({
    agents,
    choice: "ok",
    onAsk: ({ state }) => {
      const codex = state.agents.find((a) => a.pane_id === "p-codex-idle");
      if (codex) codex.status = "working";
    },
  });
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(results[0].result.ok, true);
  assert.equal(results[1].result.ok, false);
  assert.equal(results[1].result.reason, "state_changed");
  assert.deepEqual(f.events.filter((e) => e[0] === "api"), [
    ["api", "/api/sessions/s-clr/archive", false],
  ], "must not close or archive the Codex pane that became running");
  assert.deepEqual(f.events.filter((e) => e[0] === "mark"), [
    ["mark", "k-clr", true],
  ]);
  assert.equal(f.getState().agents.some((a) => a.pane_id === "p-codex-idle"), true);
  assert.equal(f.confirmations.length, 2, "must ask the user to confirm again via the issues dialog");
  assert.match(f.confirmations[1].text, /Codex Idle/);
  assert.match(f.toasts.at(-1).msg, /1\/2/);
});

test("finding 2: mixed batch re-checks right before closing an idle Codex pane that starts working mid-batch", async () => {
  const agents = [
    { pane_id: "p-claude-run", session: "s-clr", kind: "claude", status: "working", gen: 1 },
    { pane_id: "p-codex-idle", session: "s-ci", kind: "codex", status: "idle", gen: 2 },
  ];
  const rows = [
    { id: "p-claude-run", key: "k-clr", name: "Claude Run", kind: "claude", src: "pane", session: "s-clr", status: "working", rawStatus: "working" },
    { id: "p-codex-idle", key: "k-ci", name: "Codex Idle", kind: "codex", src: "pane", session: "s-ci", status: "idle", rawStatus: "idle" },
  ];
  const f = projectArchiveFixture({
    agents,
    choice: "ok",
    onApi: ({ url, state }) => {
      if (url === "/api/sessions/s-clr/archive") {
        const codex = state.agents.find((a) => a.pane_id === "p-codex-idle");
        if (codex) codex.status = "working";
      }
    },
  });
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(results[1].result.ok, false);
  assert.equal(results[1].result.reason, "state_changed");
  assert.equal(f.events.some((e) => e[0] === "api" && e[1].includes("p-codex-idle")), false);
  assert.equal(f.events.some((e) => e[0] === "mark" && e[1] === "k-ci"), false);
});

test("finding 3: stop-and-archive fails cleanly without mark or undo when target disappears from agents", async () => {
  const f = fixture([], {
    kind: "claude",
    status: "working",
    choice: "alt",
    onAsk: ({ state }) => { state.agents = []; },
  });
  const res = await f.archive();
  assert.equal(res.ok, false);
  assert.deepEqual(f.requests, []);
  assert.deepEqual(f.marks, []);
  assert.equal(f.toasts.length, 1);
  assert.equal(f.toasts[0].kind, "attn");
  assert.match(f.toasts[0].msg, /无法确认/);
  assert.equal(f.toasts[0].opts, undefined, "must not offer undo when stop could not be confirmed");
});

test("finding 4: running stoppable external task offers two choices, keep-running only writes mark, stop requires stopped=true", async () => {
  const liveBg = {
    id: "claude-900", kind: "claude", session: "s-bg", live: true, status: "working",
    can_send: true, send_via: "headless", read_only: "", can_take_over: false, can_stop: true,
  };
  const row = {
    id: "claude-900", key: "|claude|s-bg", name: "Bg Task", kind: "claude", src: "ext",
    session: "s-bg", status: "working", rawStatus: "working", live: true,
    canStop: true, sendVia: "headless", canSend: true, readOnly: "",
  };

  // Keep running: two choices offered, only writes mark (no stop, no native archive).
  const keep = fixture([], { ext: [liveBg], choice: "ok" });
  await keep.archive(row);
  assert.equal(keep.confirmations[0].ok, "仅归档，后台继续");
  assert.equal(keep.confirmations[0].alt, "停止并归档");
  assert.equal(keep.confirmations[0].altWarn, true);
  assert.deepEqual(keep.requests, [], "keep running on running external task must only write mark");
  assert.equal(keep.marks.length, 1);
  assert.equal(keep.marks[0][1].collie_archived, true);

  // Stop and archive with stopped: true -> stops via /api/external/{id}/stop then marks and archives.
  const stopOk = fixture([], {
    ext: [liveBg],
    choice: "alt",
    apiResult: (url) => (url.endsWith("/stop") ? { ok: true, stopped: true } : {}),
  });
  await stopOk.archive(row);
  assert.deepEqual(stopOk.requests.map(([url, body]) => [url, body]), [
    ["/api/external/claude-900/stop", {}],
    ["/api/sessions/s-bg/archive", { kind: "claude", just_closed: true }],
  ]);
  assert.equal(stopOk.marks.length, 1);
  assert.equal(stopOk.marks[0][1].collie_archived, true);

  // Stop returns stopped: false -> aborts without mark or native archive or undo.
  const stopFalse = fixture([], {
    ext: [liveBg],
    choice: "alt",
    apiResult: (url) => (url.endsWith("/stop") ? { ok: true, stopped: false } : {}),
  });
  const falseRes = await stopFalse.archive(row);
  assert.equal(falseRes.ok, false);
  assert.deepEqual(stopFalse.requests.map(([url]) => url), ["/api/external/claude-900/stop"]);
  assert.deepEqual(stopFalse.marks, []);
  assert.equal(stopFalse.toasts[0].kind, "attn");
  assert.equal(stopFalse.toasts[0].opts, undefined);

  // Read-only external task must NOT get two choices or call /stop.
  const roExt = {
    id: "claude-ro", kind: "claude", session: "s-ro", live: true, status: "working",
    can_send: false, send_via: "", read_only: "只能看", can_stop: false,
  };
  const roRow = {
    id: "claude-ro", key: "|claude|s-ro", name: "RO Task", kind: "claude", src: "ext",
    session: "s-ro", status: "working", rawStatus: "working", live: true,
    canStop: false, sendVia: "", canSend: false, readOnly: "只能看",
  };
  const ro = fixture([], { ext: [roExt], choice: "ok" });
  await ro.archive(roRow);
  assert.equal(ro.confirmations[0].alt, undefined, "read-only external must keep single-choice confirmation");
  assert.deepEqual(ro.requests.map(([url]) => url), ["/api/sessions/s-ro/archive"]);
});

test("finding 4: batch archive counts running stoppable external tasks and stops them via /api/external/{id}/stop", async () => {
  const liveBg = {
    id: "codex-bg", kind: "codex", session: "s-bg", live: true, status: "working",
    can_send: true, send_via: "headless", read_only: "", can_stop: true,
  };
  const rows = [
    {
      id: "codex-bg", key: "k-bg", name: "Bg Codex", kind: "codex", src: "ext",
      session: "s-bg", status: "working", rawStatus: "working", live: true,
      canStop: true, sendVia: "headless", canSend: true, readOnly: "",
    },
    projectRow("b", "Beta"),
  ];
  const f = projectArchiveFixture({ ext: [liveBg], choice: "alt", stopResult: { ok: true, stopped: true } });
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(f.confirmations[0].alt, "停止并归档");
  assert.match(f.confirmations[0].text, /2 个会话.*1 个还在运行/);
  assert.equal(results.every((x) => x.result.ok), true);
  assert.deepEqual(f.events.filter((e) => e[0] === "api"), [
    ["api", "/api/external/codex-bg/stop", undefined],
    ["api", "/api/sessions/s-bg/archive", true],
    ["api", "/api/sessions/s-b/archive", false],
  ]);
});

test("finding 5: undo after keep-running reverses only the mark even after the pane exits and native unarchive would 502", async () => {
  const f = fixture([], {
    kind: "codex",
    status: "working",
    choice: "ok",
    apiResult: (url) => {
      if (url.endsWith("/unarchive")) throw Object.assign(new Error("codex 502"), { status: 502 });
      return {};
    },
  });
  await f.archive();
  assert.deepEqual(f.requests, []);
  assert.equal(f.marks[0][1].collie_archived, true);

  // Pane exits before user clicks Undo.
  f.getState().agents.length = 0;
  await f.toasts[0].opts.action.onClick();
  assert.deepEqual(f.requests, [], "undo of mark-only keep-running must not call native unarchive");
  assert.deepEqual(f.marks.at(-1), ["key", { collie_archived: false }]);
  assert.equal(f.toasts.at(-1).msg, "已取消归档");
});

test("finding 5: undo after stop-and-archive still calls native unarchive even if a pane with the same id exists", async () => {
  const f = fixture([], { kind: "codex", status: "working", choice: "alt" });
  await f.archive();
  assert.equal(f.getState().agents.length, 0);

  // Same pane id appears again before user clicks Undo.
  f.getState().agents.push({ pane_id: "target", workspace_id: "work", session: "thread", status: "idle", kind: "codex", gen: 8 });
  await f.toasts[0].opts.action.onClick();
  assert.deepEqual(f.requests.at(-1).slice(0, 2), ["/api/sessions/thread/unarchive", { kind: "codex", just_closed: false }]);
  assert.deepEqual(f.marks.at(-1), ["key", { collie_archived: false }]);
  assert.equal(f.toasts.at(-1).msg, "已取消归档");
});

// ── Review round-2 regression tests (each fails on ee773f3c1) ──

test("round 2 (single): idle Codex keeps pane open when writing the archive mark fails with 502 (base 377c3790e behavior)", async () => {
  const f = fixture([], {
    kind: "codex",
    status: "idle",
    choice: "ok",
    failMark: Object.assign(new Error("mark write 502"), { status: 502 }),
  });
  await assert.rejects(() => f.archive(), /mark write 502/);
  assert.deepEqual(f.requests, [], "must mark before closing so a failed mark never closes the idle Codex pane");
  assert.equal(f.getState().agents.length, 1, "idle Codex pane must stay open when mark fails");
});

test("round 2 (single): idle Codex keeps local archive mark and offers undo when pane/close returns 502/504 (base 377c3790e behavior)", async () => {
  for (const status of [502, 504]) {
    const f = fixture([], {
      kind: "codex",
      status: "idle",
      choice: "ok",
      failStop: Object.assign(new Error("close timeout"), { status }),
    });
    const res = await f.archive();
    assert.equal(res.ok, false);
    assert.equal(res.partial, true);
    assert.equal(res.reason, "native");
    assert.equal(f.marks.length, 1);
    assert.equal(f.marks[0][1].collie_archived, true);
    assert.deepEqual(f.requests.map(([url]) => url), ["/api/panes/target/close"]);
    assert.equal(f.toasts.length, 1);
    assert.equal(f.toasts[0].kind, "attn");
    assert.match(f.toasts[0].msg, /已在 Duomu 归档，但 Codex 那边没改成：close timeout/);
    assert.equal(f.toasts[0].opts?.action?.label, "撤销");
  }
});

test("round 2 (single): idle Codex starting while mark is written reverts only that version and tolerates 409 from a newer device write", async () => {
  const f = fixture([], {
    kind: "codex",
    status: "idle",
    choice: "ok",
    onMark: ({ change, target }) => {
      if (change.collie_archived) {
        target.status = "working";
        return { collie_archived: true, archive_version: 5 };
      }
      return undefined;
    },
  });
  const res = await f.archive();
  assert.equal(res.ok, false);
  assert.equal(res.reason, "state_changed");
  assert.deepEqual(f.requests, [], "must not close the Codex pane once it started working");
  assert.deepEqual(f.marks, [
    ["key", { collie_archived: true, archive: { name: "Task" } }],
    ["key", { collie_archived: false, expected_version: 5 }],
  ], "must revert by the exact archive_version written in this action");
  assert.equal(f.getState().agents.length, 1);
  assert.equal(f.toasts[0].opts, undefined, "must not offer undo when rolled back for re-confirmation");

  // Newer mark from another device advances version -> rollback receives 409 and preserves the newer mark.
  const newer = fixture([], {
    kind: "codex",
    status: "idle",
    choice: "ok",
    onMark: ({ change, target }) => {
      if (change.collie_archived) {
        target.status = "working";
        return { collie_archived: true, archive_version: 5 };
      }
      throw Object.assign(new Error("归档状态已变化，请刷新后重试"), { status: 409 });
    },
  });
  const conflictRes = await newer.archive();
  assert.equal(conflictRes.ok, false);
  assert.equal(conflictRes.reason, "state_changed");
  assert.deepEqual(newer.requests, []);
  assert.deepEqual(newer.marks, [
    ["key", { collie_archived: true, archive: { name: "Task" } }],
    ["key", { collie_archived: false, expected_version: 5 }],
  ]);
  assert.equal(newer.toasts[0].opts, undefined);
});

test("round 2 (batch): idle Codex mark 502 keeps pane open while sibling archives normally", async () => {
  const agents = [
    { pane_id: "p-codex-idle", session: "s-ci", kind: "codex", status: "idle", gen: 2 },
  ];
  const rows = [
    { id: "p-codex-idle", key: "k-ci", name: "Codex Idle", kind: "codex", src: "pane", session: "s-ci", status: "idle", rawStatus: "idle" },
    projectRow("b", "Beta"),
  ];
  const f = projectArchiveFixture({
    agents,
    failMark: "k-ci",
    failMarkError: Object.assign(new Error("mark 502"), { status: 502 }),
  });
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(results[0].result.ok, false);
  assert.equal(results[0].result.reason, "error");
  assert.equal(results[1].result.ok, true);
  assert.equal(f.events.some((e) => e[0] === "api" && e[1].includes("p-codex-idle")), false, "must not close idle Codex when mark fails");
  assert.equal(f.getState().agents.length, 1);
  assert.match(f.confirmations[1].text, /Codex Idle: mark 502/);
  assert.match(f.toasts.at(-1).msg, /1\/2/);
});

test("round 2 (batch): idle Codex close 502/504 retains local partial archive mark", async () => {
  for (const status of [502, 504]) {
    const agents = [
      { pane_id: "p-codex-idle", session: "s-ci", kind: "codex", status: "idle", gen: 2 },
    ];
    const rows = [
      { id: "p-codex-idle", key: "k-ci", name: "Codex Idle", kind: "codex", src: "pane", session: "s-ci", status: "idle", rawStatus: "idle" },
      projectRow("b", "Beta"),
    ];
    const f = projectArchiveFixture({
      agents,
      failStop: "p-codex-idle",
      failStopStatus: status,
    });
    const { results } = await f.archiveProjectSessions("repo", rows);
    assert.equal(results[0].result.ok, false);
    assert.equal(results[0].result.partial, true);
    assert.equal(results[0].result.reason, "native");
    assert.equal(results[1].result.ok, true);
    assert.deepEqual(f.markChanges.filter(([k]) => k === "k-ci").map(([, c]) => c.collie_archived), [true]);
    assert.match(f.confirmations[1].text, /Codex Idle: 已在 Duomu 归档，但 Codex 那边没改成：stop boom/);
    assert.match(f.toasts.at(-1).msg, /2\/2/);
  }
});

test("round 2 (batch): idle Codex starting during mark write reverts by version and skips close", async () => {
  const agents = [
    { pane_id: "p-codex-idle", session: "s-ci", kind: "codex", status: "idle", gen: 2 },
  ];
  const rows = [
    { id: "p-codex-idle", key: "k-ci", name: "Codex Idle", kind: "codex", src: "pane", session: "s-ci", status: "idle", rawStatus: "idle" },
    projectRow("b", "Beta"),
  ];
  const f = projectArchiveFixture({
    agents,
    onMark: ({ key, change, state }) => {
      if (key === "k-ci" && change.collie_archived) {
        const codex = state.agents.find((a) => a.pane_id === "p-codex-idle");
        if (codex) codex.status = "working";
        return { collie_archived: true, archive_version: 9 };
      }
      return undefined;
    },
  });
  const { results } = await f.archiveProjectSessions("repo", rows);
  assert.equal(results[0].result.ok, false);
  assert.equal(results[0].result.reason, "state_changed");
  assert.equal(results[1].result.ok, true);
  assert.equal(f.events.some((e) => e[0] === "api" && e[1].includes("p-codex-idle")), false);
  assert.deepEqual(f.markChanges.filter(([k]) => k === "k-ci"), [
    ["k-ci", { collie_archived: true, archive: { name: "Codex Idle" } }],
    ["k-ci", { collie_archived: false, expected_version: 9 }],
  ]);
  assert.equal(f.getState().agents.length, 1);
  assert.match(f.confirmations[1].text, /Codex Idle: 会话运行状态已变化，已跳过，请重新确认/);
  assert.match(f.toasts.at(-1).msg, /1\/2/);
});

test("sidebar view filter omits the archived view and resets stored archive view", () => {
  assert.doesNotMatch(app, /sideView === "archive"/);
  assert.doesNotMatch(app, /\["archive",\s*"已归档"\]/);
  assert.doesNotMatch(app, /侧栏「已归档」/);
});

test("permanent deletion removes cached recent rows and discards older list responses", async () => {
  const target = { id: "claude-node@mac", machine: "mac", kind: "claude", session: "session" };
  const sibling = { id: "same-id-home", machine: "", kind: "claude", session: "session" };
  const ended = { ...target, id: "recent-archive" };
  const pending = new Map();
  const api = (path) => new Promise((resolve) => pending.set(path, resolve));
  const runtime = vm.runInNewContext([
    app.slice(app.indexOf("  let ext ="), app.indexOf("  // The same list from every other hub")),
    "let hist = [ended, sibling]; ext = [target, sibling];",
    "let lifecycle = { archived: { rows: [{id: 's-archive'}] } };",
    "let lifecycleCounts = {};",
    app.slice(app.indexOf("  async function loadHistory()"), app.indexOf("  const ago =")),
    app.slice(app.indexOf("  const machineParts ="), app.indexOf("  async function loadMarks()")),
    app.slice(app.indexOf("  let archiveDeleteDialog;"), app.indexOf("  // ───────────────────────────── a session's menu")),
    "({ loadExternal, loadHistory, deleteArchivedSession, rows: () => [ext, hist, lifecycle.archived.rows] })",
  ].join("\n"), {
    target, sibling, ended, api, document: { hidden: false }, view: "collie",
    fromHubs: async () => [], renderExt() {}, renderHist() {}, renderSuper() {},
    ask() {}, busy() {}, esc: String, machineName: String, AGENT_LABEL: {},
    loadMarks() {}, loadVisibleLifecycle() {}, renderSessions() {}, shortKind: String,
    duomuArchiveDelete: ({ deleted }) => deleted,
  });
  const external = runtime.loadExternal();
  const history = runtime.loadHistory();
  runtime.deleteArchivedSession({ ...target, id: "s-archive" });
  pending.get("/api/external")({ sessions: [target, sibling] });
  pending.get("/api/history")({ sessions: [ended, sibling] });
  await Promise.all([external, history]);
  const [extRows, recent, archives] = runtime.rows();
  assert.deepEqual(Array.from(extRows), [sibling]);
  assert.deepEqual(Array.from(recent), [sibling]);
  assert.equal(archives.length, 0);
});
