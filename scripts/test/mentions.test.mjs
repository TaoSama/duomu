import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const escapeHTML = (value) => String(value ?? "").replace(/[&<>"']/g, (ch) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[ch]);
function loadModule(name, shared) {
  let register;
  const context = vm.createContext({ duomuApp: { register(fn) { register = fn; } }, console, URL, URLSearchParams, Date, Map, Set, Promise });
  vm.runInContext(readFileSync(new URL(`../../web/${name}.js`, import.meta.url), "utf8"), context);
  const iterator = register(shared);
  const bindings = iterator.next().value;
  iterator.next();
  Object.assign(shared, bindings);
  return bindings;
}
function fixture(overrides = {}) {
  const calls = [];
  const worker = { name: "worker-a", status: "working", machine: "node-a", pane_id: "w1:p1", session: "session-a", created_at: "2026-12-01T00:00:00Z", run: ["model-a"], last_report: "已完成第一阶段" };
  const router = { is_router: true, machine: "node-a", cwd: "/workspace/router", pane_id: "w0:p1" };
  const pane = { is_router: false, name: "worker-a", machine: "node-a", pane_id: "w1:p1", session: "session-a", run: ["model-a"] };
  const shared = {
    sup: { router: { machine: "node-a" }, workers: [worker] },
    state: { agents: [router, pane], machines: [{ id: "node-a", name: "Node A" }] },
    ext: [], sideByRow: new Map(),
    STATUS_LABEL: { working: "工作中", blocked: "等你确认", idle: "空闲", done: "已完成" },
    liveWorkerPane: (w) => shared.state.agents.find((a) => !a.is_router && a.name === w.name && a.pane_id === w.pane_id),
    workerStatus: (w) => w.status,
    workerLabel: (w) => w.name,
    workerHref: (w) => w.pane_id ? `#/p/${w.pane_id}` : "",
    machineName: (id) => shared.state.machines.find((m) => m.id === id)?.name || id || "hub",
    tilde: (p) => p,
    fmtSize: (n) => `${n} B`,
    IMG_EXT: /\.(png|jpe?g|gif|webp|svg|bmp|ico)$/i,
    ico: (name, cls = "") => `<svg data-icon="${name}" class="${cls}"></svg>`,
    esc: escapeHTML,
    api: async (url) => {
      calls.push(url);
      const u = new URL(url, "https://unit.invalid");
      if (u.pathname === "/api/fs/complete") return { root: "/workspace/router", display: "~/router", items: [{ name: "app.go", path: "web/app.go", kind: "file", size: 128 }] };
      if (u.pathname === "/api/dirs") return { path: "/workspace/router/web", display: "~/router/web", dirs: ["memory"] };
      throw new Error("unexpected API " + u.pathname);
    },
    ...overrides,
  };
  return { shared, calls, worker, router, pane };
}
function core(overrides = {}) {
  const f = fixture(overrides);
  return { ...f, api: loadModule("app-mention-core", f.shared) };
}

test("status mapping includes live and ended states and Chinese labels", () => {
  const { api } = core();
  assert.equal(api.mentionStatusCategory("blocked"), "blocked");
  assert.equal(api.mentionStatusCategory("compacting"), "working");
  assert.equal(api.mentionStatusCategory("工作中"), "working");
  assert.equal(api.mentionStatusCategory("done"), "ended");
  assert.equal(api.mentionStatusCategory("失败"), "ended");
  assert.equal(api.mentionStatusCategory("运行中"), "working");
  assert.equal(api.mentionStatusCategory("等待中"), "working");
  assert.equal(api.mentionStatusCategory("idle"), "idle");
  assert.equal(api.mentionStatusText("ended"), "已结束");
});

test("session candidates dedupe workers and panes and give duplicate names unique tokens", () => {
  const f = fixture();
  f.shared.sup.workers.push({ name: "worker-b", status: "idle", machine: "node-b", session: "session-b", created_at: "2026-12-02T00:00:00Z" });
  f.shared.sideByRow.set("w1:p1", { id: "w1:p1", src: "pane", name: "重复标题", machine: "node-a", status: "working", session: "session-a", href: "#/p/w1:p1" });
  f.shared.sideByRow.set("ext-1", { id: "ext-1", src: "ext", name: "重复标题", machine: "node-b", status: "idle", live: true, session: "external-session", href: "#/x/ext-1" });
  f.shared.sideByRow.set("ext-2", { id: "ext-2", src: "ext", name: "重复标题", machine: "node-b", status: "idle", live: true, session: "external-session-2", href: "#/x/ext-2" });
  for (const id of ["ext-3", "ext-4"]) f.shared.sideByRow.set(id, { id, src: "ext", name: "重复标题", machine: "node-b", status: "idle", live: true, session: "session-" + id, href: "#/x/" + id });
  const candidates = loadModule("app-mention-core", f.shared).mentionSessionCandidates();
  assert.equal(candidates.filter((s) => s.name === "worker-a").length, 1);
  const duplicates = candidates.filter((s) => s.title === "重复标题");
  assert.equal(new Set(duplicates.map((s) => s.token)).size, duplicates.length);
  assert.ok(candidates.every((s) => !/\s/.test(s.token)));
});

test("plain text without @ skips session candidate construction", () => {
  const f = fixture();
  let reads = 0;
  Object.defineProperty(f.shared.sup, "workers", { get() { reads++; return []; } });
  const api = loadModule("app-mention-core", f.shared);
  assert.equal(api.mentionTokens("普通文本，没有引用").length, 0);
  assert.equal(api.mentionTokenAt("普通文本，没有引用", 2), null);
  assert.equal(reads, 0);
});

test("token boundaries accept Chinese prose and reject emails and absolute paths", () => {
  const { api } = core();
  const tokens = api.mentionTokens("参考 @web/app.go ，对照 @worker-a；邮箱 a@b.com 与 @/etc/passwd");
  assert.deepEqual([...tokens].map((t) => t.token), ["@web/app.go", "@worker-a"]);
  assert.equal(tokens[0].start, 3);
  assert.equal(tokens[0].end, 3 + "@web/app.go".length);
});

test("paired brackets stay inside explicit file and external session tokens", async () => {
  const f = fixture();
  f.shared.sideByRow.set("ext-brackets", { id: "ext-brackets", src: "ext", name: "foo「bar」", machine: "node-b", status: "idle", live: true, href: "#/x/ext-brackets" });
  const { api, calls } = core({ sideByRow: f.shared.sideByRow });
  for (const path of ["docs/a(b).go", "docs/需求《最终》.md"]) {
    api.mentionRegisterFile("@" + path, { kind: "file", path, root: "/workspace/router", machine: "node-a" });
  }
  const text = "看 @foo「bar」、（@docs/a(b).go）和 @docs/需求《最终》.md";
  assert.deepEqual([...api.mentionTokens(text)].map((tok) => tok.token), ["@foo「bar」", "@docs/a(b).go", "@docs/需求《最终》.md"]);
  assert.deepEqual([...api.mentionTokens("“@worker-a”")].map((tok) => tok.token), ["@worker-a"]);
  const refs = await api.prepareMentionRefs(text);
  assert.equal(refs.length, 3);
  assert.equal(refs[0].external, "ext-brackets");
  assert.equal(refs[1].path, "docs/a(b).go");
  assert.equal(refs[2].path, "docs/需求《最终》.md");
  assert.equal(calls.length, 0);
});

test("a registered file wins over a same-name session candidate", () => {
  const { api } = core();
  api.mentionRegisterFile("@worker-a", { kind: "file", path: "worker-a", root: "/workspace/router", machine: "node-a" });
  const hit = api.mentionTokens("@worker-a")[0];
  assert.equal(hit.ref.kind, "file");
  assert.equal(hit.ref.path, "worker-a");
});

test("mirror preview escapes prose and renders file and session sigils", () => {
  const { api } = core();
  const rendered = api.mentionPreview("<script> @web/app.go @worker-a", escapeHTML);
  assert.equal(rendered.found, true);
  assert.match(rendered.html, /&lt;script&gt;/);
  assert.doesNotMatch(rendered.html, /<script>/);
  assert.match(rendered.html, /c-pill is-file/);
  assert.match(rendered.html, /c-pill is-session st-working/);
  assert.match(rendered.html, /data-icon="file-code"/);
  assert.match(rendered.html, /data-icon="messages-square"/);
  assert.match(rendered.html, /c-sigil-ch">@<\/span>/);
  assert.equal(api.mentionFileIcon("icon.ico"), "image");
});

test("sent context block round-trips absolute file metadata and session status", () => {
  const { api } = core();
  const text = "看 @web/app.go 和 @worker-a\n\n[引用上下文]\n文件 @web/app.go = node-a:/workspace/router/web/app.go\n会话 @worker-a = worker-a | node-a | working | 最近汇报：已完成 | 看全文用 collie show worker-a\n[/引用上下文]";
  const parsed = api.mentionParseSent(text);
  assert.equal(parsed.text, "看 @web/app.go 和 @worker-a");
  assert.equal(parsed.refs.get("@web/app.go").absolute, "/workspace/router/web/app.go");
  assert.equal(parsed.refs.get("@worker-a").category, "working");
  const html = api.mentionRenderText(parsed.text, escapeHTML, parsed.refs);
  assert.match(html, /sent-inline-ref is-file/);
  assert.match(html, /data-path="\/workspace\/router\/web\/app.go"/);
  assert.match(html, /sent-inline-ref is-session st-working/);
  assert.match(html, /href="#\/p\/w1:p1"/);
  assert.doesNotMatch(html, /引用上下文/);
});

test("sent file references resolve a current machine display name back to its id", () => {
  const { shared, api } = core();
  shared.state.machines.push({ id: "node-7", name: "Build Box" });
  const parsed = api.mentionParseSent("看 @web/app.go\n\n[引用上下文]\n文件 @web/app.go = Build Box:/workspace/router/web/app.go\n[/引用上下文]");
  assert.equal(parsed.refs.get("@web/app.go").machine, "node-7");
  const html = api.mentionRenderText(parsed.text, escapeHTML, parsed.refs);
  assert.match(html, /data-file-machine="node-7"/);
});

test("prepare resolves restored file drafts and dedupes repeated references", async () => {
  const { api, calls } = core();
  const refs = await api.prepareMentionRefs("@web/app.go @worker-a @web/app.go");
  assert.equal(refs.length, 2);
  assert.deepEqual({ ...refs[0] }, { token: "@web/app.go", kind: "file", machine: "node-a", root: "/workspace/router", path: "web/app.go" });
  assert.equal(refs[1].name, "worker-a");
  assert.equal(refs[1].summary, "已完成第一阶段");
  assert.equal(calls.filter((url) => url.startsWith("/api/fs/complete?")).length, 1);
  const u = new URL(calls[0], "https://unit.invalid");
  assert.equal(u.searchParams.get("path"), "web");
  assert.equal(u.searchParams.get("q"), "app.go");
  assert.equal(u.searchParams.get("machine"), "node-a");
});

test("prepare resolves independent restored files concurrently and preserves order", async () => {
  let active = 0, maxActive = 0;
  const { api } = core({ api: async () => {
    active++;
    maxActive = Math.max(maxActive, active);
    await new Promise((resolve) => setTimeout(resolve, 20));
    active--;
    return { root: "/workspace/router", items: [{ path: "a.go", kind: "file" }, { path: "b.go", kind: "file" }] };
  } });
  const refs = await api.prepareMentionRefs("@a.go @b.go");
  assert.equal(maxActive, 2);
  assert.deepEqual([...refs].map((ref) => ref.token), ["@a.go", "@b.go"]);
});

test("prepare resolves a restored directory from its parent listing", async () => {
  const calls = [];
  const { api } = core({ api: async (url) => { calls.push(url); return { root: "/workspace/router", items: [{ name: "memory", path: "memory/", kind: "directory" }] }; } });
  const refs = await api.prepareMentionRefs("参考 @memory/ ");
  assert.deepEqual({ ...refs[0] }, { token: "@memory/", kind: "file", machine: "node-a", root: "/workspace/router", path: "memory/" });
  const u = new URL(calls[0], "https://unit.invalid");
  assert.equal(u.searchParams.get("path"), "", calls[0]);
  assert.equal(u.searchParams.get("q"), "", calls[0]);
});

test("prepare skips unresolved file-shaped prose instead of blocking the message", async () => {
  const { api } = core({ api: async () => ({ root: "/workspace/router", items: [] }) });
  const refs = await api.prepareMentionRefs("用 @scope/pkg 的实现，对照 @types/node");
  assert.equal(refs.length, 0);
});

test("prepare degrades to plain text when file resolution fails", async () => {
  const { api } = core({ api: async () => { throw new Error("offline"); } });
  const refs = await api.prepareMentionRefs("看 @missing/file.go");
  assert.equal(refs.length, 0);
});

test("file query cache evicts the oldest entry beyond its bound", async () => {
  const { api, calls } = core();
  for (let i = 0; i < 65; i++) await api.mentionQueryFiles("dir" + i, "");
  const before = calls.length;
  await api.mentionQueryFiles("dir0", "");
  assert.equal(calls.length, before + 1);
});

test("file query cache is bounded by a single in-flight request", async () => {
  const { api, calls } = core();
  await Promise.all([api.mentionQueryFiles("web", "app.go"), api.mentionQueryFiles("web", "app.go")]);
  assert.equal(calls.length, 1);
});

test("legacy fallback stays rooted at the router cwd and returns directories only", async () => {
  const { api, calls } = core();
  const data = await api.mentionLegacyFiles("web");
  assert.equal(data.legacy, true);
  assert.equal(data.root, "/workspace/router");
  assert.deepEqual({ ...data.items[0] }, { name: "memory", path: "web/memory/", kind: "directory" });
  const u = new URL(calls[0], "https://unit.invalid");
  assert.equal(u.pathname, "/api/dirs");
  assert.equal(u.searchParams.get("path"), "/workspace/router/web");
});

test("prepare restores a directory through the legacy endpoint on old nodes", async () => {
  const calls = [];
  const { api } = core({ api: async (url) => {
    calls.push(url);
    const u = new URL(url, "https://unit.invalid");
    if (u.pathname === "/api/fs/complete") {
      const err = new Error("old node");
      err.status = 404;
      throw err;
    }
    if (u.pathname === "/api/dirs") return { display: "~/router", dirs: ["memory"] };
    throw new Error("unexpected API " + u.pathname);
  } });
  const refs = await api.prepareMentionRefs("参考 @memory/ ");
  assert.equal(refs.length, 1);
  assert.equal(refs[0].path, "memory/");
  assert.equal(refs[0].root, "/workspace/router");
  assert.ok(calls.some((url) => url.startsWith("/api/dirs?")));
});

test("mention trigger enforces boundaries, length, and committed-token suppression", () => {
  const { shared, api } = core();
  const { mentionWord } = loadModule("app-mentions", shared);
  const input = (value) => ({ value, selectionStart: value.length, selectionEnd: value.length });
  assert.equal(mentionWord(input("看 @")).raw, "");
  assert.equal(mentionWord(input("看 @web")).raw, "web");
  assert.equal(mentionWord(input("看（@web")).raw, "web");
  assert.equal(mentionWord(input("看 @docs/a(b)")).raw, "docs/a(b)");
  assert.equal(mentionWord({}), null);
  assert.equal(mentionWord(input("a@b.com")), null);
  assert.equal(mentionWord(input("@" + "a".repeat(64))).raw.length, 64);
  assert.equal(mentionWord(input("@" + "a".repeat(65))), null);
  shared.mentionCommittedToken = (token) => token === "@web/app.go" ? { kind: "file" } : null;
  assert.equal(mentionWord(input("@web/app.go")), null);
  assert.equal(mentionWord(input("@web/")).raw, "web/");
});

test("mirror CSS guards both decoration and sigil colors above the shared link rule", () => {
  const css = readFileSync(new URL("../../web/app-mentions.css", import.meta.url), "utf8");
  assert.match(css, /\.composer-link-preview \.c-pill\s*\{[^}]*text-decoration:\s*none/s);
  assert.match(css, /\.composer-link-preview \.c-pill \.c-sigil-ch\s*\{[^}]*color:\s*transparent/s);
  const mobile = css.slice(css.indexOf("@media (max-width: 599.98px)"));
  assert.ok(!css.slice(0, css.indexOf("@media (max-width: 599.98px)")).includes("44px"));
  assert.ok(mobile.includes("44px"));
});
