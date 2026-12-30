import assert from "node:assert/strict";
import { test } from "node:test";
import { makeEl, rulesFixture } from "./kb-rules-fixture.mjs";

const PATH = "/api/super/kb/group";

function groupFixture(cfg) {
  const { shared } = rulesFixture();
  const fields = new Map();
  for (const selector of ["#kb-group-enabled", "#kb-group-mentions", "#kb-group-names", "#kb-group-save", ".kb-group-status", "#kb-group-departments"]) {
    const field = makeEl(selector);
    field.addEventListener = (event, callback) => { field[event] = callback; };
    fields.set(selector, field);
  }
  const posts = [];
  const server = { cfg, fail: null, departments: { count: 2, at: "2026-12-01T10:00:00Z" } };
  const confirm = makeEl("confirm");
  confirm.addEventListener = (event, callback) => { confirm[event] = callback; };
  const departments = fields.get("#kb-group-departments");
  departments.querySelector = () => departments.innerHTML.includes("kb-group-departments-confirm") ? confirm : null;
  shared.api = async (path, opts) => {
    if (path === "/api/super/asker-departments") {
      if (!opts?.body) return structuredClone(server.departments);
      posts.push(structuredClone(opts.body));
      if (server.fail) throw server.fail;
      server.departments = { count: server.departments.proposed.count, at: "2026-12-30T10:00:00Z" };
      return structuredClone(server.departments);
    }
    assert.equal(path, PATH);
    if (!opts?.body) return structuredClone(server.cfg);
    posts.push(structuredClone(opts.body));
    if (server.fail) throw server.fail;
    server.cfg = { ...opts.body, version: opts.body.version + 1 };
    return structuredClone(server.cfg);
  };
  const root = makeEl("kb-group-card");
  root.querySelector = (selector) => fields.get(selector);
  const [toggle, mentions, names, save, status] = fields.values();
  return { shared, root, posts, server, toggle, mentions, names, save, status, departments, confirm };
}

const saved = { enabled: false, version: 3, block: [{ text: "甲项目", mention: true }, { text: "乙项目" }] };

test("the list is split by kind and saved back in the same shape", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  assert.equal(f.mentions.value, "甲项目");
  assert.equal(f.names.value, "乙项目");
  assert.equal(f.save.disabled, true);

  f.mentions.value = "甲项目\n\n 丙项目 ";
  f.mentions.input();
  assert.equal(f.save.disabled, false);
  await f.save.click();
  assert.deepEqual(f.posts, [{ enabled: false, version: 3,
    block: [{ text: "甲项目", mention: true }, { text: "丙项目", mention: true }, { text: "乙项目" }] }]);
  assert.equal(f.mentions.value, "甲项目\n丙项目");
  assert.equal(f.save.disabled, true);
});

test("the switch saves on its own and leaves what is being typed", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  f.names.value = "没保存的";
  f.names.input();
  await f.toggle.click();
  assert.deepEqual(f.posts, [{ enabled: true, version: 3, block: saved.block }]);
  assert.equal(f.toggle.getAttribute("aria-checked"), "true");
  assert.equal(f.names.value, "没保存的");
  assert.equal(f.save.disabled, false);
});

test("a refused save shows why and keeps the switch and the text", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  f.server.fail = Object.assign(new Error("先填不给的名单，再打开"), { status: 422 });
  await f.toggle.click();
  assert.equal(f.toggle.getAttribute("aria-checked"), "false");
  assert.equal(f.status.textContent, "先填不给的名单，再打开");
  assert.equal(f.toggle.disabled, false);
});

const settle = () => new Promise((resolve) => setImmediate(resolve));
const proposed = { at: "2026-12-29T10:00:00Z", count: 3, added: ["示例部门"], removed: ["旧部门"], digest: "d1" };

test("a list of departments that lets nobody through says so", async () => {
  const f = groupFixture(saved);
  f.server.departments = { count: 0, problem: "还没有名单，现在谁都不放行" };
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.match(f.departments.innerHTML, /kb-set-err">还没有名单，现在谁都不放行/);
  assert.equal(f.departments.innerHTML.includes("kb-group-departments-confirm"), false);
});

test("a new list of departments shows what changes and is confirmed as shown", async () => {
  const f = groupFixture(saved);
  f.server.departments.proposed = proposed;
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.match(f.departments.innerHTML, /示例部门/);
  assert.match(f.departments.innerHTML, /旧部门/);
  await f.confirm.click();
  assert.deepEqual(f.posts, [{ digest: "d1" }]);
  assert.equal(f.departments.innerHTML.includes("kb-group-departments-confirm"), false);
  assert.match(f.departments.innerHTML, /2026-12-30/);
});

test("a list that changed meanwhile is shown again", async () => {
  const f = groupFixture(saved);
  f.server.departments.proposed = proposed;
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  f.server.fail = Object.assign(new Error("名单又变了，请重新看一遍再确认"), { status: 409 });
  f.server.departments.proposed = { ...proposed, added: ["另一个部门"], digest: "d2" };
  await f.confirm.click();
  assert.match(f.departments.innerHTML, /另一个部门/);
  assert.match(f.departments.innerHTML, /名单又变了/);
});
