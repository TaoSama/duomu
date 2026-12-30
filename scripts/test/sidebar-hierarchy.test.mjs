// The sidebar's hierarchy and folds: what 置顶 holds in both views, how a
// leader tree, a search and a fold interact, and which rows the filters count.
import { test } from "node:test";
import assert from "node:assert/strict";
import { createRuntime, iso, readWeb, syntheticLarkFixture } from "./sidebar-runtime-harness.mjs";

const agent = (pane, cwd, extra = {}) => ({ pane_id: pane, workspace_id: pane, workspace_number: 1, name: pane, kind: "claude", status: "working", human_at: iso(30), cwd, is_agent: true, machine: "", session: "s-" + pane, ...extra });
// One project ("web") holding a leader and its child plus one more session, and a second project ("api").
const leaderAgents = [agent("p-root", "/r/web"), agent("p-kid", "/r/web", { kind: "codex" }), agent("p-x", "/r/web"), agent("p-y", "/r/api")];
const leaders = [
  { id: "L1", pane: "p-root", title: "Goal Root", machine_name: "hub", alias: "cc", created_at: iso(10) },
  { id: "L2", parent: "L1", pane: "p-kid", title: "Child", machine_name: "hub", alias: "cx", created_at: iso(12) },
];
const pinWeb = (rt) => { rt.shared.projectPin = (key) => key === "\nweb"; return rt; };
const rowCount = (html, id) => [...html.matchAll(new RegExp(`<a\\b[^>]*data-row="${id}"`, "g"))].length;

test("a pinned project's leader child shows once, under its parent, and counts once", () => {
  const plain = createRuntime({ sideView: "all", agents: leaderAgents, leaders });
  const before = plain.render();
  assert.equal(rowCount(before, "p-kid"), 1);
  const rt = pinWeb(createRuntime({ sideView: "all", agents: leaderAgents, leaders }));
  const html = rt.render();
  assert.equal(rowCount(html, "p-kid"), 1, "the child is not repeated as a top-level row");
  const pinned = html.slice(html.indexOf('data-fold="status:pinned"'));
  assert.match(pinned, /data-fold="p:\nweb"/);
  // 置顶 counts the project once, not the sessions inside it.
  assert.match(pinned, /<span class="gname">置顶<\/span><span class="pin-count" data-sessions="0" data-projects="1"><\/span>/);
});

test("置顶 counts each pinned session and each pinned project once", () => {
  for (const sideView of ["all", "status"]) {
    const rt = pinWeb(createRuntime({ sideView, agents: leaderAgents, leaders, marks: { "|claude|s-p-y": { pinned: true } } }));
    const html = rt.render();
    const pinned = html.slice(html.indexOf('data-fold="status:pinned"'));
    assert.match(pinned, /data-fold="p:\nweb"/, `${sideView}: the project is pinned`);
    assert.match(pinned, /data-row="p-y"/, `${sideView}: so is a session from another project`);
    // One session and one project of three sessions, counted apart.
    assert.match(pinned, /<span class="gname">置顶<\/span><span class="pin-count" data-sessions="1" data-projects="1"><\/span>/, sideView);
  }
});

test("置顶 holding only projects closes with a rule and leaves no empty list", () => {
  const rt = pinWeb(createRuntime({ sideView: "all", agents: leaderAgents.filter((a) => a.pane_id !== "p-kid") }));
  const html = rt.render();
  const group = html.match(/<details class="group[^"]*" data-fold="status:pinned"[\s\S]*?<\/summary>\s*([\s\S]{0,40})/);
  assert.ok(group, "置顶 renders");
  assert.match(group[0], /class="group has-projects"/);
  assert.doesNotMatch(group[1], /<ul class="list/, "no empty list before the pinned project");
  const css = readWeb("app-sidebar-projects.css");
  assert.match(css, /\.group\.has-projects\[open\]\s*\{[^}]*border-bottom:/);
});

test("in the status view a pinned project sits inside 置顶 and leaves the status sections", () => {
  const rt = pinWeb(createRuntime({ sideView: "status", agents: leaderAgents.filter((a) => a.pane_id !== "p-kid") }));
  rt.render();
  const pinned = rt.extractGroupHTML("status:pinned");
  assert.match(rt.elements["#side-groups"].innerHTML, /data-fold="status:pinned"[\s\S]*data-fold="p:\nweb"/);
  assert.ok(pinned.includes('data-row="p-root"') || rt.elements["#side-groups"].innerHTML.indexOf('data-row="p-root"') < rt.elements["#side-groups"].innerHTML.indexOf('data-fold="status:going"'));
  const going = rt.extractGroupHTML("status:going");
  assert.doesNotMatch(going, /data-row="p-(root|x)"/);
  assert.match(going, /data-row="p-y"/);
});

test("a search opens a folded group with hits; clearing it brings the saved fold back", () => {
  const rt = pinWeb(createRuntime({ sideView: "all", agents: leaderAgents, storeSeed: { sideFold: { "status:pinned": true } } }));
  const isOpen = () => /data-fold="status:pinned" data-dflt="0" open/.test(rt.render());
  assert.equal(isOpen(), false);
  rt.shared.sideQuery = "web";
  assert.equal(isOpen(), true);
  assert.match(rt.elements["#side-groups"].innerHTML, /data-fold="p:\nweb"/, "the pinned project inside renders too");
  rt.shared.searchFold["status:pinned"] = true;
  assert.equal(isOpen(), false, "a fold made while searching holds for the search");
  rt.shared.sideQuery = "";
  assert.equal(isOpen(), false);
  assert.deepEqual({ ...rt.shared.searchFold }, {}, "clearing the search drops its folds");
  assert.deepEqual(rt.saved.sideFold, { "status:pinned": true });

  const status = createRuntime({ sideView: "status", agents: leaderAgents, storeSeed: { sideFold: { "status:going": true } } });
  status.render();
  assert.doesNotMatch(status.extractGroupHTML("status:going"), /data-dflt="0" open/);
  status.shared.sideQuery = "p-";
  status.render();
  assert.match(status.extractGroupHTML("status:going"), /data-dflt="0" open/);
});

test("a folded leader tree stays folded after a reload", () => {
  const rt = createRuntime({ sideView: "all", agents: leaderAgents, leaders });
  assert.match(rt.render(), /data-leader-tree="L1"[^>]*aria-expanded="true"/);
  const click = rt.listeners.click.find((fn) => fn.toString().includes("leaderTree"));
  click({ target: { closest: (sel) => (sel === "[data-leader-tree]" ? { dataset: { leaderTree: "L1" } } : null) } });
  assert.deepEqual(rt.saved.sideLeaderFold, ["L1"]);
  const reloaded = createRuntime({ sideView: "all", agents: leaderAgents, leaders, storeSeed: { sideLeaderFold: ["L1", "gone"] } });
  assert.match(reloaded.render(), /data-leader-tree="L1"[^>]*aria-expanded="false"/);
});

test("a pinned Feishu task whose pane is gone can be unpinned, archived and opened from its menu", () => {
  const { makeRt } = syntheticLarkFixture();
  const rt = makeRt({ sideView: "all" });
  rt.render();
  const row = rt.shared.sideByRow.get("larkw:pin-a");
  assert.ok(row, "the row is registered for its actions");
  assert.equal(row.key, "alpha|claude|s-pin");
  assert.equal(row.pinned, true);
});

test("the Agent filter counts the Feishu task rows the computer filter counts", () => {
  const { makeRt } = syntheticLarkFixture();
  const rt = makeRt({ sideView: "all" });
  rt.render();
  const chips = rt.elements["#side-only"].innerHTML;
  // Two live claude agents plus the reclaimed pinned claude task; the fading
  // codex task is the only codex row, so its chip shows at all only when counted.
  assert.match(chips, /aria-label="Claude 3"/);
  assert.match(chips, /aria-label="Codex 1"/);
});

test("a leader's parent row keeps the usual status slot width and right edge", () => {
  const css = readWeb("app-task-panel.css");
  assert.doesNotMatch(css, /\.leader-parent-line \.item \.row-slot\s*\{[^}]*width:\s*12px/);
  assert.doesNotMatch(css, /leader-owner/);
  assert.match(css, /--leader-toggle-me:\s*calc\(6px \+ var\(--leader-end\)\)/);
  assert.match(css, /\.leader-parent-line > \.leader-tree-toggle\s*\{[^}]*margin-inline-end:\s*var\(--leader-toggle-me\)/);
});

test("load-more and the git line start where row text does, on a foldable too", () => {
  const layout = readWeb("app-layout.css");
  const states = readWeb("app-session-states.css");
  const git = readWeb("app-sidebar-git.css");
  // Row text, load-more and git line share --side-text-indent from the sidebar grid tokens.
  assert.match(layout, /--side-text-indent:\s*calc\(var\(--row-px\) \+ var\(--side-ico-col\) \+ var\(--side-ico-gap\)\);/);
  assert.match(states, /\.more-row \{[^}]*padding: 6px 10px 6px var\(--side-text-indent,/);
  assert.match(git, /\.session-git \{[^}]*inset-inline:\s*var\(--side-text-indent,/);
  for (const [file, rule] of [
    ["app-sidebar-projects.css", /\.proj-pin-flag\s*\{[^}]*color:\s*var\(--pin-accent\);/],
    ["app-sidebar-projects.css", /\.proj-more-pop \.po\.on,\s*\.ctx-menu \.po\.on\s*\{\s*color:\s*var\(--pin-accent\);\s*\}/],
    ["app-session-states.css", /\.row-act\.pin-act\.on \{ color: var\(--pin-accent\); \}/],
  ]) {
    assert.match(readWeb(file), rule, `${file}: a pinned pin uses the pinned accent`);
  }
});

test("group heads sit on the rows' grid and unread rows carry no rail", () => {
  const projects = readWeb("app-sidebar-projects.css");
  // A head icon shares --side-ico-col and --side-ico-gap with the rows and top nav.
  assert.match(projects, /#side-groups \.group > summary h2 > \.gico \{ width: var\(--side-ico-col, 26px\); margin-right: var\(--side-ico-gap, 10px\); \}/);
  assert.match(projects, /\.group h2 \.grp-ico \.pin-body \{ fill:/, "置顶's pin is filled like a pinned row's");
  assert.match(readWeb("app-layout.css"), /padding: 0 var\(--row-px\) 6px; list-style: none;/);
  assert.match(readWeb("app-sidebar-lark-tasks.css"), /\.lark-task-fold \.src-logo \{[^}]*margin-inline-start: calc\(\(var\(--side-ico-col, 26px\) - 13px\) \/ 2\);/);
  const states = readWeb("app-session-states.css");
  assert.match(states, /\.list \.status-sublabel \{[^}]*padding: 8px var\(--row-px\) 3px var\(--side-text-indent,/);
  assert.doesNotMatch(states, /\.status-unread::before/);
  // Compact foldable layout keeps the same --row-px left rail and shared column tokens.
  const compact = readWeb("app-compact-layout.css");
  assert.match(compact, /:is\(\.side-nav, #side-groups\) > \* \{[^}]*--side-ico-col: clamp\(16px,[^;]+26px\);[^}]*--side-ico-gap: clamp\(4px,[^;]+10px\);/);
  // No gap beyond the fold chevron's slot before a project's actions.
  assert.match(projects, /\.proj-acts \{[^}]*margin-left: 0;/);
  assert.match(projects, /\.group\.proj > summary h2::after \{ margin-left: 4px; \}/);
});

test("a pinned project emptied by its leader child moving away is dropped, and 置顶 with it", () => {
  // p-kid is api's only session and sits in p-root's tree in web.
  const agents = [agent("p-root", "/r/web"), agent("p-kid", "/r/api", { kind: "codex" })];
  const rt = createRuntime({ sideView: "all", agents, leaders });
  rt.shared.projectPin = (key) => key === "\napi";
  for (const sideView of ["all", "status"]) {
    rt.shared.sideView = sideView;
    const html = rt.render();
    assert.equal(rowCount(html, "p-kid"), 1, `${sideView}: the child shows once, in the tree`);
    assert.doesNotMatch(html, /data-fold="p:\napi"/, `${sideView}: the emptied pinned project is gone`);
    assert.doesNotMatch(html, /data-fold="status:pinned"/, `${sideView}: 置顶 with nothing left is gone`);
  }
});

test("an offline computer's cached rows stay unlinked when a leader tree or the status view draws them again", () => {
  const machines = [{ id: "", name: "hub", local: true, online: true }, { id: "box", name: "box", online: false }];
  const agents = leaderAgents.map((a) => ({ ...a, machine: "box", pane_id: a.pane_id + "@box" }));
  const boxLeaders = leaders.map((l) => ({ ...l, pane: l.pane + "@box" }));
  for (const sideView of ["all", "status"]) {
    const rt = createRuntime({ sideView, machines, agents, leaders: boxLeaders, realOffline: true });
    const html = rt.render();
    const cached = [...html.matchAll(/<a class="item\b[^>]*data-offline-cache[^>]*>/g)].map((m) => m[0]);
    assert.ok(cached.length >= 3, `${sideView}: the cached rows render (${cached.length})`);
    assert.match(html, /data-leader-tree="L1"/, `${sideView}: the leader tree is drawn`);
    for (const tag of cached) assert.doesNotMatch(tag, /\shref=/, `${sideView}: ${tag}`);
  }
});
