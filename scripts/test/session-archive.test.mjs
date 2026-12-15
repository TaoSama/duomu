import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  const changingArchive =");
const end = app.indexOf("  async function closeTerm(", start);

function fixture(others, changeSession = false, apiResult = {}) {
  const requests = [], confirmations = [], marks = [], toasts = [];
  const target = { pane_id: "target", workspace_id: "work", session: "thread", status: "working", kind: "codex" };
  const state = { agents: [target, ...others], shells: [] };
  const runtime = vm.runInNewContext([
    "let state = initial;",
    app.slice(start, end),
    "({ archiveRow, getState: () => state })",
  ].join("\n"), {
    initial: state,
    view: "collie",
    ask(opts) {
      confirmations.push(opts);
      if (changeSession) target.session = "another-thread";
      return true;
    },
    api: async (url, opts) => { requests.push([url, opts.body.just_closed]); return apiResult; },
    paneURL: (id, action) => `/api/panes/${id}/${action}`,
    sessionPath: (row) => row.session,
    find: (id) => state.agents.find((a) => a.pane_id === id),
    setMark: async (key, change) => marks.push([key, { ...change }]),
    AGENT_LABEL: { codex: "Codex" },
    toast: (msg, kind, opts) => toasts.push({ msg, kind, opts }),
    loadExternal() {}, loadHistory() {},
  });
  return {
    ...runtime, requests, confirmations, marks, toasts,
    archive: () => runtime.archiveRow({ id: "target", key: "key", kind: "codex", src: "pane", ws: "work", session: "thread", status: "working" }, true),
  };
}

for (const others of [[], [{ pane_id: "sibling", workspace_id: "work", status: "working" }]]) {
  test(`archiving a Codex pane closes only that pane (${others.length} siblings)`, async () => {
    const f = fixture(others);
    await f.archive();
    assert.deepEqual(f.requests, [
      ["/api/panes/target/close", undefined],
      ["/api/sessions/thread/archive", true],
    ]);
    assert.deepEqual(Array.from(f.getState().agents), others);
    assert.match(f.confirmations[0].text, /正在运行/);
  });
}

test("an archive confirmation cannot close a pane that switched sessions", async () => {
  const f = fixture([], true);
  await f.archive();
  assert.deepEqual(f.requests, []);
  assert.deepEqual(f.marks, []);
  assert.equal(f.toasts[0].opts, undefined, "a pane-changed guard must not offer an undo that mutates the old session");
});

test("archiving offers an undo toast action that unarchives on agent and hub", async () => {
  const f = fixture([]);
  await f.archive();
  assert.equal(f.toasts.length, 1);
  assert.equal(f.toasts[0].msg, "已归档");
  assert.equal(f.toasts[0].opts?.action?.label, "撤销");

  await f.toasts[0].opts.action.onClick();
  assert.deepEqual(f.requests.at(-1), ["/api/sessions/thread/unarchive", false]);
  assert.deepEqual(f.marks.at(-1), ["key", { collie_archived: false }]);
  assert.equal(f.toasts.at(-1).msg, "已取消归档");
  assert.equal(f.toasts.at(-1).opts, undefined);
});

test("archiving with a note still offers undo", async () => {
  const f = fixture([], false, { note: "仅在 Duomu 隐藏" });
  await f.archive();
  assert.equal(f.toasts[0].kind, "attn");
  assert.equal(f.toasts[0].opts?.action?.label, "撤销");
});

function projectArchiveFixture({ failMark = "", failNative = "", note = "" } = {}) {
  const events = [], confirmations = [], toasts = [];
  const runtime = vm.runInNewContext([
    "let state = initial;",
    app.slice(start, end),
    "({ archiveProjectSessions, side: () => ({ view: sideView, kind: sideKind, fold: sideFold }) })",
  ].join("\n"), {
    initial: { agents: [], shells: [] },
    view: "collie",
    sideView: "all",
    sideKind: "",
    sideFold: {},
    store: { set: (key, value) => { events.push(["store", key, value]); } },
    renderSessions: () => { events.push(["render"]); },
    loadLifecycle: async (group) => { events.push(["lifecycle", group]); },
    $: () => ({ focus: () => { events.push(["focus", "archived"]); }, scrollIntoView() {} }),
    ask(opts) { confirmations.push(opts); return true; },
    api: async (url, opts) => {
      events.push(["api", url, opts.body.just_closed]);
      if (failNative && url.includes(failNative)) {
        const err = new Error("native boom");
        err.status = 502;
        throw err;
      }
      const responseNote = typeof note === "function" ? note(url, opts.body) : note;
      return responseNote ? { note: responseNote } : {};
    },
    paneURL: (id, action) => `/api/panes/${id}/${action}`,
    sessionPath: (row) => row.session,
    find: () => undefined,
    setMark: async (key, change) => {
      events.push(["mark", key, change.collie_archived]);
      if (key === failMark) throw new Error("mark boom");
    },
    AGENT_LABEL: { claude: "Claude", codex: "Codex", agy: "Antigravity" },
    toast: (msg, kind, opts) => toasts.push({ msg, kind, opts }),
    loadExternal: async () => { events.push(["load", "external"]); },
    loadHistory: async () => { events.push(["load", "history"]); },
  });
  return { ...runtime, events, confirmations, toasts };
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
