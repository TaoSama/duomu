import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const web = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const ctx = vm.createContext({ URLSearchParams });
vm.runInContext(web("share-storage.js"), ctx);
vm.runInContext(web("share.js"), ctx);
const { shareItems, draftKey, MAX_MB } = ctx.duomuShareStorage;
const { request, undoPosition } = ctx.duomuShare;
const file = (name, type, size) => ({ name, type, size });
const form = ({ files = [], ...fields }) => ({ get: (key) => fields[key], getAll: () => files });

test("accepts multiple shared files and only keeps metadata for files over the upload limit", () => {
  const limit = MAX_MB * 1024 * 1024;
  const pic = file("screen.png", "image/png", limit);
  const pdf = file("checklist.pdf", "", limit + 1);
  const [a, b, c] = shareItems(form({ files: [pic, pdf], url: "https://example.com" }));
  assert.equal(a.kind, "image");
  assert.equal(a.file, pic);
  assert.equal(b.kind, "pdf");
  assert.equal(b.size, limit + 1);
  assert.equal(b.big, true);
  assert.equal(b.file, undefined);
  assert.equal(c.kind, "link");
});

test("merges share fields without duplicating links and supports title-only shares", () => {
  const url = "https://example.com";
  const links = shareItems(form({ title: "Page", text: url, url }));
  assert.equal(links.length, 1);
  assert.equal(links[0].kind, "link");
  assert.deepEqual(Array.from(shareItems(form({ text: "A note", url })), (it) => it.text), ["A note", url]);
  assert.equal(shareItems(form({ title: "  A title  " }))[0].text, "A title");
  assert.equal(shareItems(form({ title: " " })).length, 0);
});

test("draft identity includes the composer, session and computer", () => {
  const keys = [draftKey("composer", "one", "box"), draftKey("composer", "two", "box"),
    draftKey("composer", "one", "box!hub"), draftKey("x-composer", "one", "box")];
  assert.equal(new Set(keys).size, keys.length);
  assert.equal(draftKey("x-composer", "one!hub", "node!hub!hub"), draftKey("x-composer", "one!hub", "node!hub"));
});

test("share hashes stay separate from conversation routing", () => {
  assert.equal(request("#/share?id=test").get("id"), "test");
  assert.equal(request("#/p/share?id=test"), null);
});

test("undo can remove an intact share without removing later typing", () => {
  const share = "\n\nhttps://example.com";
  assert.equal(undoPosition("draft" + share + "\nnew", 5, share), 5);
  assert.equal(undoPosition("edited draft" + share, 5, share), 12);
  assert.equal(undoPosition(share + share, 1, share), -1);
  assert.equal(undoPosition("nothing remains", 5, share), -1);
});

function picker(items, expires = Date.now() + 30 * 60_000, { session = 1 } = {}) {
  const make = () => ({
    listeners: new Map(), value: "", innerHTML: "", dataset: {}, hidden: false,
    addEventListener(type, callback) { this.listeners.set(type, callback); },
    replaceChildren() { this.innerHTML = ""; },
    focus() {},
  });
  const nodes = new Map(), messages = [], merged = [];
  const el = (id) => {
    if (!nodes.has(id)) nodes.set(id, make());
    return nodes.get(id);
  };
  const dialog = Object.assign(make(), {
    showModal() { this.open = true; },
    close() { this.open = false; },
    querySelector() { return el("login-button"); },
  });
  const hash = "#/share?id=bag";
  let record = { expires, items };
  const sandbox = vm.createContext({
    document: { getElementById: el }, location: { hash }, URLSearchParams,
    setTimeout: () => 1, clearTimeout() {}, console,
  });
  vm.runInContext(web("share-storage.js") + web("share.js"), sandbox);
  Object.assign(sandbox.duomuShareStorage, {
    getShare: async (_id, consume) => {
      const found = record;
      if (consume) record = null;
      return found?.expires > Date.now() ? structuredClone(found) : null;
    },
    deleteShare: async () => { record = null; },
    updateShare: async (_id, next) => { record = structuredClone(next); },
  });
  const rows = [false, true].map((offline) => ({
    offline, name: "Sample", href: offline ? "#/p/off" : "#/p/on", computer: offline ? "away" : "here",
    displayDir: "~/project", sub: "", draft: { text: !offline },
  }));
  const subject = sandbox.duomuShare.createPicker({
    dialog, esc: String, ico: () => "", fmtSize: String,
    renderRow: (row, { selected, nameHTML, sub, end }) =>
      `<button data-share-target="${row.href}" aria-pressed="${selected}">${nameHTML} ${sub}${end}</button>`,
    groupTitle: ({ label }) => `<h2>${label}</h2>`,
    groups: () => [{ rows: [{ href: "#/collie", name: "和 Duomu 对话", sub: "Duomu 主聊天", draft: {} }] }, { label: "Projects", rows }],
    recent: () => rows[0].href, defaultTarget: "#/collie",
    openTarget: async (target, text, files) => { merged.push({ target, text, files }); return { undo: async () => true }; },
    toast: (message) => messages.push(message),
    draftSession: async () => session,
    leave: () => { sandbox.location.hash = "#/"; },
  });
  const click = (selector, data) => dialog.listeners.get("click")({ target: { closest: (s) => s === selector ? data : null } });
  return {
    dialog, el, merged, messages, record: () => record,
    auth: async (ok) => { subject.auth(ok); await new Promise(setImmediate); },
    act: (action) => click("[data-share]", { dataset: { share: action } }),
    remove: (i) => click("[data-share-remove]", { dataset: { shareRemove: i } }),
    choose: (row) => click("[data-share-target]", { dataset: { shareTarget: row.href }, getAttribute: () => String(row.offline) }),
    rows,
  };
}

test("the picker shows no share while the drafts are closed", async () => {
  const p = picker([{ kind: "text", text: "somebody else's" }], undefined, { session: null });
  await p.auth(true);
  assert.equal(p.el("share-items").innerHTML, "");
  assert.equal(p.record(), null, "it is dropped as expired");
});

test("the picker saves removals while signed out and consumes only remaining items after login", async () => {
  const p = picker([{ kind: "text", text: "deleted" }, { kind: "text", text: "keep" }]);
  await p.auth(false);
  assert.match(p.el("share-gate-note").textContent, /30 分钟/);
  p.remove(0);
  assert.equal(p.record().items.length, 1);
  p.act("login");
  assert.equal(p.dialog.open, false);
  await p.auth(true);
  assert.match(p.el("share-list").innerHTML, /^<button[^>]*data-share-target="#\/collie" aria-pressed="true"/);
  assert.match(p.el("share-list").innerHTML, /Duomu 主聊天[\s\S]*刚才打开/);
  assert.match(p.el("share-list").innerHTML, /class="sh-tag draft">草稿里有字/);
  assert.equal([...p.el("share-list").innerHTML.matchAll(/class="sh-radio" aria-hidden="true"/g)].length, 2);
  p.choose(p.rows[1]);
  assert.equal(p.el("share-go").disabled, true);
  assert.equal(p.el("share-dest").innerHTML, "away 离线");
  p.choose(p.rows[0]);
  p.act("go");
  await new Promise(setImmediate);
  assert.equal(p.record(), null);
  assert.equal(p.merged[0].text, "keep");
});

test("the picker disables login with all items removed and discards canceled or expired parcels", async () => {
  const p = picker([{ kind: "text", text: "remove" }]);
  await p.auth(false);
  p.remove(0);
  assert.equal(p.el("login-button").disabled, true);
  p.act("cancel");
  assert.equal(p.record(), null);
  assert.equal(p.dialog.open, false);
  const expired = picker([{ kind: "text", text: "old" }], Date.now() - 1);
  await expired.auth(false);
  assert.equal(expired.record(), null);
  assert.match(expired.messages[0], /过期/);
});

test("the store releases outdated IndexedDB handles and reopens a closed one", async () => {
  const opened = [];
  const indexedDB = {
    open() {
      const request = {}, connection = {
        close() { this.closed = true; },
        transaction() {
          if (this.closed) throw new DOMException("closed database", "InvalidStateError");
          const read = { result: 2 }, tx = { objectStore: () => ({ get: () => read }) };
          queueMicrotask(() => { read.onsuccess(); tx.oncomplete(); });
          return tx;
        },
      };
      opened.push(connection);
      queueMicrotask(() => { request.result = connection; request.onsuccess(); });
      return request;
    },
  };
  const sandbox = vm.createContext({ indexedDB });
  vm.runInContext(web("share-storage.js"), sandbox);
  const { epoch } = sandbox.duomuShareStorage;
  assert.equal(await epoch(), 2);
  opened.at(-1).onversionchange();
  assert.equal(opened[0].closed, true);
  assert.equal(await epoch(), 2);
  opened.at(-1).onclose();
  assert.equal(await epoch(), 2);
  opened.at(-1).close();
  assert.equal(await epoch(), 2);
  assert.equal(opened.length, 4);
});

function pendingDB() {
  let openRequest;
  const transactions = [];
  const indexedDB = { open() { openRequest = {}; return openRequest; } };
  const sandbox = vm.createContext({ indexedDB, setTimeout, clearTimeout, console });
  vm.runInContext(web("share-storage.js"), sandbox);
  return {
    sandbox,
    transactions,
    succeedOpen() {
      const connection = {
        close() {},
        transaction() {
          const tx = {
            requests: [],
            aborted: false,
            abort() { this.aborted = true; this.onabort(); },
            objectStore(name) {
              return {
                get() {
                  const req = { result: undefined };
                  tx.requests.push({ name, req });
                  return req;
                },
                put() { return {}; },
                delete() { return {}; },
                clear() {},
              };
            },
          };
          transactions.push(tx);
          return tx;
        },
      };
      openRequest.result = connection;
      openRequest.onsuccess();
    },
  };
}

const flushIDB = () => new Promise(setImmediate);
const finishEpoch = (tx, value = 0) => {
  const epoch = tx.requests.find((item) => item.name === "composeSession");
  epoch.req.result = value;
  epoch.req.onsuccess();
};

test("logout cleanup waits for a blocked database open", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const db = pendingDB();
  let state = "pending";
  const done = db.sandbox.duomuShareStorage.clear().then(
    () => { state = "resolved"; },
    () => { state = "rejected"; },
  );
  t.mock.timers.tick(30000);
  await flushIDB();
  assert.equal(state, "pending");

  db.succeedOpen();
  await flushIDB();
  const tx = db.transactions[0];
  finishEpoch(tx);
  tx.oncomplete();
  await done;
  assert.equal(state, "resolved");
});

test("sent draft cleanup is not aborted by the write deadline", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const db = pendingDB(), storage = db.sandbox.duomuShareStorage;
  const empty = storage.emptyDraft();
  let state = "pending";
  const done = storage.writeDraft("draft-key", 0, empty, empty, false).then(
    () => { state = "resolved"; },
    () => { state = "rejected"; },
  );
  db.succeedOpen();
  await flushIDB();
  const tx = db.transactions[0];
  finishEpoch(tx);
  await flushIDB();
  assert.ok(tx.requests.some((item) => item.name === "draftFiles"));

  t.mock.timers.tick(30000);
  await flushIDB();
  assert.equal(state, "pending");
  assert.equal(tx.aborted, false);

  const draft = tx.requests.find((item) => item.name === "draftFiles");
  draft.req.onsuccess();
  tx.oncomplete();
  await done;
  assert.equal(state, "resolved");
});

test("draft cleanup protects active and oversized drafts and evicts oldest orphans first", () => {
  const mb = 1024 * 1024;
  const at = Date.now(), old = at - 15 * 86400_000;
  const draft = (key, at, size) => ({ key, at, bytes: size * mb });
  const candidates = [
    draft("active", old, 100), draft("newest", at, 130), draft("middle", at - 1, 100), draft("oldest", at - 2, 1),
  ];
  const keys = (removed) => Array.from(removed, (entry) => entry.key);
  const remove = ctx.duomuShareStorage.expiredDrafts;
  assert.deepEqual(keys(remove(candidates, (key) => key !== "active", at)), ["oldest", "middle"]);
  assert.deepEqual(keys(remove([draft("large", at, 300)], () => false, at)), []);
  assert.deepEqual(keys(remove([draft("closed", old, 1), draft("active", old, 1)], (key) => key === "closed", at)), ["closed"]);
});

test("an online node omitted from one snapshot does not lose even an expired draft", () => {
  const { orphanDeadline, expiredDrafts } = ctx.duomuShareStorage;
  const key = draftKey("composer", "w2:p3@node", "node");
  const now = Date.now(), day = 86400_000, missingSince = new Map();
  const index = [{ key, at: now - 15 * day, bytes: 1 }];
  const sweep = (present, ready, clock) => expiredDrafts(index, (key) => {
    const due = orphanDeadline(missingSince, key, ready && !present, clock);
    return due !== 0 && due <= clock;
  }, clock);
  assert.equal(sweep(true, true, now).length, 0);
  assert.equal(sweep(false, true, now + 1000).length, 0);
  assert.equal(sweep(true, true, now + 2000).length, 0);
  assert.equal(sweep(false, true, now + day + 3000).length, 0);
  assert.equal(sweep(false, false, now + day * 2).length, 0);
  assert.equal(sweep(false, true, now + day * 2 + 1000).length, 0);
  assert.equal(sweep(false, true, now + day * 3 + 1000).length, 1);
});
