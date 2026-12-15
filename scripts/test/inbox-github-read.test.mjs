import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const scripts = ["markdown", "rich-content", "inbox-list", "inbox-github-read", "inbox-github"].map((name) =>
  readFileSync(new URL(`../../web/${name}.js`, import.meta.url), "utf8"));
const flush = () => new Promise(setImmediate);
const item = (id, fields = {}) => ({
  id, title: "match " + id, repo: "example/one", actor: "alice", at: "today",
  kind: "review", type: "PullRequest", number: 1, version: "v1", needs_me: true, unread: true, ...fields,
});
const matchesRead = (row, ref) => row.id === ref.id && row.version === ref.version && row.read_generation === ref.read_generation;

function fixture({ mobile = false, canRead = true, readBack = false, items = [item("pr")], confirm = true, failRefresh = false } = {}) {
  const clicks = [], details = [], reads = [], confirmations = [], notices = [], debug = [], timers = new Map();
  const list = { innerHTML: "" }, stage = { innerHTML: "", closest: () => null };
  const all = { dataset: { gh: "read-all" } };
  const root = {
    innerHTML: "", contains: () => true,
    addEventListener: (event, fn, capture) => { if (capture !== true) clicks[event] = fn; },
    querySelector: (selector) => ({
      ".github-split": root.innerHTML ? root : null, ".gh-stage": stage,
      "[data-gh-rows]": list, '[data-gh="read-all"]': all,
    })[selector] || null,
  };
  let nextTimer = 0;
  let active = true;
  const ctx = {
    AbortController, URL, CSS: { escape: (s) => s }, document: {}, innerWidth: mobile ? 390 : 1440,
    matchMedia: () => ({ matches: mobile }),
    console: { debug: (...args) => debug.push(args) },
    duomuIcons: { svg: (icon) => `<svg data-icon="${icon}"></svg>` },
    duomuExt: { logo: () => "", inboxFilters: { readAll: (n) => `<button data-gh="read-all"${n ? "" : " disabled"}>全部已读</button>` } },
    setTimeout: (fn) => { timers.set(++nextTimer, fn); return nextTimer; },
    clearTimeout: (id) => timers.delete(id),
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  for (const script of scripts) vm.runInContext(script, ctx);
  const channel = { on: true, ...(canRead ? { can_read: true } : {}), read_back: readBack, view: { login: "alice", at: "today", items } };
  const draw = () => inbox.draw(channel, { nav: "", help: "" });
  const inbox = ctx.duomuGitHubInbox.bind(root, {
    api: async (path, { body }) => {
      if (path.endsWith("/detail")) return new Promise((resolve) => details.push({ body, resolve }));
      assert.equal(path, "/api/inbox/channel/github/read");
      const request = JSON.parse(JSON.stringify(body));
      reads.push(request);
      const stale = request.items.filter((ref) => !items.some((row) => matchesRead(row, ref))).map((ref) => ref.id);
      return { read: request.items.length - stale.length, stale };
    },
    active: () => active, redraw: draw, leaveLink() {}, esc: String, shortTime: String,
    ask: async (options) => { confirmations.push(options); return confirm; }, busy() {},
    toast: (text, kind, options) => {
      const notice = { text, kind, undo: options?.action, closed: false };
      notices.push(notice);
      return () => { notice.closed = true; };
    },
    refreshRead: async (_login, refs = reads.at(-1).items) => {
      for (const ref of refs) {
        const row = items.find((it) => matchesRead(it, ref));
        if (row) row.unread = false;
      }
      draw();
      if (failRefresh) throw new Error("offline");
    },
  });
  draw();
  const click = (button) => clicks.click({ target: { closest: (selector) => selector === "button" ? button : null } });
  const rowClick = (id, action = false) => clicks.click({ target: {
    closest: (selector) => selector === "[data-gh-item]" ? { dataset: { ghItem: id } } : action,
  } });
  const detail = (index = 0, fields = {}) => details[index].resolve({ state: "open", why: "reason", ...fields });
  const search = (value) => clicks.input({ target: { value, matches: (selector) => selector === "[data-gh-search]" } });
  const repository = (value) => clicks.change({ target: { value, matches: (selector) => selector === "[data-gh-repo]" } });
  return {
    root, ctx, clicks, inbox, draw, details, detail, reads, confirmations, notices, debug, timers, all,
    rowClick, search, repository, click, setActive: (value) => { active = value; },
  };
}

for (const mobile of [false, true]) {
  test(`opening a GitHub row consumes the undo window after detail loads (mobile=${mobile})`, async () => {
    const f = fixture({ mobile });
    assert.equal(f.details.length, mobile ? 0 : 1);
    assert.deepEqual(f.reads, []);
    await f.rowClick("pr", true);
    assert.equal(f.timers.size, 1);
    assert.doesNotMatch(f.root.innerHTML, /gh-row unread/);
    if (mobile) {
      await f.rowClick("pr");
      await f.rowClick("pr");
      assert.deepEqual(f.reads, []);
      f.detail(0, { body: "**Reproduction**" });
    } else {
      f.detail();
      await flush();
      assert.deepEqual(f.reads, []);
      f.clicks.wheel({ target: { closest: (s) => s === "[data-gh-current]" } });
    }
    await flush();
    assert.deepEqual(f.reads, [{ login: "alice", items: [{ id: "pr", version: "v1" }] }]);
    assert.equal(f.timers.size, 0);
    assert.equal(f.notices[0].closed, true);
    if (mobile) assert.match(f.root.innerHTML, /<strong>Reproduction<\/strong>/);
    f.notices[0].undo.onClick();
    assert.doesNotMatch(f.root.innerHTML, /gh-row unread/);
  });
}

test("a GitHub detail completed in another channel is marked read once it is shown", async () => {
  const f = fixture({ mobile: true });
  await f.rowClick("pr");
  f.setActive(false);
  f.detail();
  await flush();
  assert.deepEqual(f.reads, []);
  f.root.innerHTML = "";
  f.setActive(true);
  f.draw();
  await flush();
  assert.equal(f.details.length, 1);
  assert.equal(f.reads.length, 1);
});

test("engaging a GitHub preview after a new notice waits for the new detail", async () => {
  const items = [item("pr", { read_generation: "old" })];
  const f = fixture({ items });
  f.detail(0, { body: "Old detail" });
  await flush();
  assert.match(f.root.querySelector(".gh-stage").innerHTML, /Old detail/);
  items[0] = item("pr", { read_generation: "new" });
  f.draw();
  f.clicks.wheel({ target: { closest: (s) => s === "[data-gh-current]" } });
  await flush();
  assert.deepEqual(f.reads, []);
  assert.equal(f.details.length, 2);
  f.detail(1, { body: "New detail" });
  await flush();
  assert.match(f.root.querySelector(".gh-stage").innerHTML, /New detail/);
  assert.deepEqual(f.reads, [{ login: "alice", items: [{ id: "pr", version: "v1", read_generation: "new" }] }]);
});

test("returning to GitHub after a new notice drops the old detail's pending read", async () => {
  const items = [item("pr", { read_generation: "old" })];
  const f = fixture({ mobile: true, items });
  await f.rowClick("pr");
  f.setActive(false);
  f.detail(0, { body: "Old detail" });
  await flush();
  items[0] = item("pr", { read_generation: "new" });
  f.root.innerHTML = "";
  f.setActive(true);
  f.draw();
  await flush();
  assert.deepEqual(f.reads, []);
  assert.equal(f.details.length, 2);
  f.detail(1, { body: "New detail" });
  await flush();
  assert.match(f.root.querySelector(".gh-stage").innerHTML, /New detail/);
  assert.deepEqual(f.reads, []);
});

test("GitHub bulk read is limited by repository, section, search and unread state", async () => {
  const f = fixture({ mobile: true, readBack: true, items: [
    item("pr", { can_read_back: true }), item("issue", { kind: "new_issue", type: "Issue" }),
    item("other-repo", { repo: "example/two" }), item("other-section", { needs_me: false }),
    item("already-read", { unread: false }), item("archived", { done_at: "today" }), item("no-match", { title: "another title" }),
  ] });
  f.repository("example/one");
  f.search("unmatched");
  assert.equal(f.all.disabled, true);
  f.search("match ");
  assert.equal(f.all.disabled, false);
  await f.click(f.all);
  assert.equal(f.confirmations[0].title, "把 2 个 GitHub 事项标为已读？");
  assert.equal(f.confirmations[0].text, "其中 1 个事项在 GitHub 里也会标为已读（接入里开着「同步为已读」）。");
  assert.deepEqual(f.reads[0].items, [{ id: "pr", version: "v1" }, { id: "issue", version: "v1" }]);
  assert.equal(f.notices.at(-1).text, "2 个 GitHub 事项已读");
});

test("declining GitHub read-back leaves the items unread", async () => {
  const f = fixture({ mobile: true, readBack: true, confirm: false, items: [item("pr", { can_read_back: true })] });
  await f.click(f.all);
  assert.equal(f.confirmations[0].text, "GitHub 里也会标为已读（接入里开着「同步为已读」）。");
  assert.deepEqual(f.reads, []);
  assert.match(f.root.innerHTML, /gh-row unread/);
});

test("a new GitHub notice on the same item cancels the old row's optimistic read", async () => {
  const items = [item("pr", { read_generation: "old" })];
  const f = fixture({ mobile: true, items });
  await f.rowClick("pr", true);
  assert.equal(f.timers.size, 1);
  assert.doesNotMatch(f.root.innerHTML, /gh-row unread/);
  items[0] = item("pr", { read_generation: "new" });
  f.draw();
  assert.equal(f.timers.size, 0);
  assert.match(f.root.innerHTML, /gh-row unread/);
  await f.click(f.all);
  assert.deepEqual(f.reads[0].items, [{ id: "pr", version: "v1", read_generation: "new" }]);
  assert.doesNotMatch(f.root.innerHTML, /gh-row unread/);
});

test("successful local GitHub reads stay successful when refresh fails", async () => {
  const f = fixture({ mobile: true, failRefresh: true, items: [item("pr", { can_read_back: true })] });
  await f.click(f.all);
  assert.deepEqual(f.confirmations, []);
  assert.equal(f.reads.length, 1);
  assert.equal(f.notices.at(-1).text, "1 个 GitHub 事项已读");
  assert.doesNotMatch(f.root.innerHTML, /gh-row unread/);
  assert.match(f.debug[0].join(" "), /refresh: offline/);
});

test("old GitHub extensions keep preview styling and omit durable read actions", async () => {
  const f = fixture({ mobile: true, canRead: false, items: [
    item("pr", { can_read_back: true }), item("issue", { kind: "new_issue", type: "Issue" }),
  ] });
  assert.match(f.root.innerHTML, /data-gh-item="pr"><span class="inbox-ava gh-ava"><svg data-icon="git-pull-request"/);
  assert.match(f.root.innerHTML, /data-gh-item="issue"><span class="inbox-ava gh-ava"><svg data-icon="circle-dot"/);
  assert.doesNotMatch(f.root.innerHTML, /data-inbox-row-act|data-gh="read-all"|inbox-unread/);
  await f.rowClick("pr");
  f.detail();
  await flush();
  assert.equal(f.reads.length, 0);
  assert.match(f.root.innerHTML, /gh-row sel" data-gh-item="pr"/);
});

test("a GitHub redraw moves focus from a hidden read action back to the row title", async () => {
  const f = fixture({ mobile: true });
  const focus = [];
  const oldRow = { dataset: { ghItem: "pr" }, parentElement: {} };
  f.ctx.document.activeElement = { closest: () => oldRow, hasAttribute: () => true };
  const lookup = f.root.querySelector;
  f.root.querySelector = (selector) => selector === '[data-gh-item="pr"]' ? {
    querySelector: (child) => child === ".inbox-open" ? { focus: (opts) => focus.push(opts.preventScroll) } : null,
  } : lookup(selector);
  await f.rowClick("pr", true);
  assert.deepEqual(focus, [true]);
});

test("engaging a GitHub preview keeps keyboard focus in the Markdown body", async () => {
  const f = fixture();
  f.detail(0, { body: "**Reproduction**" });
  await flush();
  const focus = [], body = { focus: (opts) => focus.push(opts.preventScroll) };
  const lookup = f.root.querySelector;
  f.root.querySelector = (selector) => {
    if (selector === ".gh-body .msg:focus") return body;
    if (selector === ".gh-stage") {
      return { closest: () => ({ dataset: { ghCurrent: "pr" } }), querySelector: () => body };
    }
    return lookup(selector);
  };
  f.clicks.focusin({ target: { closest: (selector) => selector === "[data-gh-current]" } });
  await flush();
  assert.equal(f.reads.length, 1);
  assert.ok(focus.length && focus.every(Boolean));
});
