import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { makeEl, rulesFixture } from "./kb-rules-fixture.mjs";

const PATH = "/api/super/kb/group";

function groupFixture(cfg, lang = "zh") {
  const { shared, i18n } = rulesFixture({ lang });
  const fields = new Map();
  for (const selector of ["#kb-group-enabled", "#kb-group-mentions", "#kb-group-names", "#kb-group-save", ".kb-group-status", "#kb-group-departments"]) {
    const field = makeEl(selector);
    field.addEventListener = (event, callback) => { field[event] = callback; };
    fields.set(selector, field);
  }
  const posts = [];
  const server = { cfg, fail: null, departments: { count: 2, at: "2026-12-01T10:00:00Z", digest: "now" }, unread: null };
  const confirm = makeEl("confirm");
  confirm.addEventListener = (event, callback) => { confirm[event] = callback; };
  const departments = fields.get("#kb-group-departments");
  departments.querySelector = () => departments.innerHTML.includes("kb-group-departments-confirm") ? confirm : null;
  shared.api = async (path, opts) => {
    if (path === "/api/super/asker-departments") {
      if (!opts?.body && server.unread) throw server.unread;
      if (!opts?.body) return structuredClone(server.departments);
      posts.push(structuredClone(opts.body));
      if (server.fail) throw server.fail;
      server.departments = { count: server.departments.proposed.count, at: "2026-12-30T10:00:00Z", digest: "d1" };
      return structuredClone(server.departments);
    }
    assert.equal(path, PATH);
    if (!opts?.body) return structuredClone(server.cfg);
    posts.push(structuredClone(opts.body));
    if (server.fail) throw server.fail;
    const { departments: _, ...rest } = opts.body;
    server.cfg = { ...rest, version: opts.body.version + 1 };
    return structuredClone(server.cfg);
  };
  const root = makeEl("kb-group-card");
  root.querySelector = (selector) => fields.get(selector);
  const [toggle, mentions, names, save, status] = fields.values();
  return { shared, i18n, root, posts, server, toggle, mentions, names, save, status, departments, confirm };
}

const settle = () => new Promise((resolve) => setImmediate(resolve));
const saved = { enabled: false, version: 3, takeover: 2, block: [{ text: "甲项目", mention: true }, { text: "乙项目" }] };

test("the list is split by kind and saved back in the same shape", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.equal(f.mentions.value, "甲项目");
  assert.equal(f.names.value, "乙项目");
  assert.equal(f.save.disabled, true);

  f.mentions.value = "甲项目\n\n 丙项目 ";
  f.mentions.input();
  assert.equal(f.save.disabled, false);
  await f.save.click();
  assert.deepEqual(f.posts, [{ enabled: false, version: 3, takeover: 2, departments: "now",
    block: [{ text: "甲项目", mention: true }, { text: "丙项目", mention: true }, { text: "乙项目" }] }]);
  assert.equal(f.mentions.value, "甲项目\n丙项目");
  assert.equal(f.save.disabled, true);
});

test("the switch saves on its own and leaves what is being typed", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  f.names.value = "没保存的";
  f.names.input();
  await f.toggle.click();
  assert.deepEqual(f.posts, [{ enabled: true, version: 3, takeover: 2, block: saved.block, departments: "now" }]);
  assert.equal(f.toggle.getAttribute("aria-checked"), "true");
  assert.equal(f.names.value, "没保存的");
  assert.equal(f.save.disabled, false);
});

test("a refused save shows why and keeps the switch and the text", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  f.server.fail = Object.assign(new Error("the list of what to withhold: empty_list"), { status: 422, code: "empty_list", data: { line: 0 } });
  await f.toggle.click();
  assert.equal(f.toggle.getAttribute("aria-checked"), "false");
  assert.equal(f.status.textContent, "先填不给的名单，再打开");
  assert.equal(f.toggle.disabled, false);
});

const proposed = { at: "2026-12-29T10:00:00Z", count: 3, added: ["示例部门"], removed: ["旧部门"], digest: "d1" };

test("a list of departments that lets nobody through says so", async () => {
  const f = groupFixture(saved);
  f.server.departments = { count: 0, problem: "none" };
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
  f.server.fail = Object.assign(new Error("the proposed list was changed"), { status: 409, code: "changed" });
  f.server.departments.proposed = { ...proposed, added: ["另一个部门"], digest: "d2" };
  await f.confirm.click();
  assert.match(f.departments.innerHTML, /另一个部门/);
  assert.match(f.departments.innerHTML, /名单刚在别处改过/);
});

const failed = (code, line) => Object.assign(new Error("the list of what to withhold: " + code), { status: 422, code, data: { code, line } });

test("every reason is told in the page's language, never as the server puts it", async () => {
  const listed = readFileSync(new URL("../../internal/duomu/kb_group_policy.go", import.meta.url), "utf8")
    .match(/\tkbGroup(?:List|Line)\w+\s+= "(\w+)"/g).map((line) => line.match(/"(\w+)"/)[1]).filter((code) => code !== "damaged");
  assert.ok(listed.length >= 7, listed.join());
  for (const lang of ["zh", "en"]) {
    for (const code of [...listed, "changed", "something_new"]) {
      const f = groupFixture(saved, lang);
      await f.shared.hydrateKBGroupCard(f.root);
  await settle();
      f.names.value = "乙项目\n新的一行";
      f.names.input();
      f.server.fail = failed(code, 3);
      await f.save.click();
      const text = f.status.textContent;
      assert.ok(text && !(code.includes("_") && text.includes(code)) && !text.includes("withhold:"), `${lang} ${code}: ${text}`);
      assert.equal(/[a-z]{4}/.test(text), lang === "en", `${lang} ${code}: ${text}`);
      if (code.startsWith("line_")) assert.match(text, /新的一行/);
      assert.equal(f.names.value, "乙项目\n新的一行");
    }
  }
});

for (const [problem, words] of [["damaged", /名单有误/], ["takeover", /主备切换过/]]) {
  test(`a list that is ${problem} is put right by saving it, not by the switch`, async () => {
    const f = groupFixture({ ...saved, enabled: true, problem, takeover: 4 });
    await f.shared.hydrateKBGroupCard(f.root);
  await settle();
    assert.match(f.status.textContent, words);
    assert.equal(f.toggle.disabled, true);
    assert.equal(f.save.disabled, false);
    await f.save.click();
    assert.equal(f.posts[0].takeover, 4);
    assert.doesNotMatch(f.status.textContent, words);
    assert.equal(f.toggle.disabled, false);
    assert.equal(f.save.disabled, true);
  });
}

test("the titles sit in the same row structure as those of the other settings", () => {
  const { shared } = groupFixture(saved);
  const rows = shared.kbGroupCardHTML().split('class="kb-set-row').slice(1);
  assert.equal(rows.length, 4);
  for (const row of rows.filter((row) => !row.includes("kb-group-departments"))) {
    assert.match(row, /<div class="set-row-main">\s*<b class="set-row-title"/);
  }
});

test("switching the language keeps what is typed and says the same in the other one", async () => {
  const f = groupFixture({ ...saved, problem: "takeover" });
  f.server.departments = { count: 0, problem: "none" };
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  f.names.value = "没保存的";
  f.i18n.setLang("en");
  assert.equal(f.names.value, "没保存的");
  assert.match(f.status.textContent, /standby/);
  assert.match(f.root.innerHTML, /Allow search/);
  assert.match(f.departments.innerHTML, /nobody is let through/);
});

test("nothing can be saved until the list of departments is on the page", async () => {
  const f = groupFixture({ ...saved, enabled: true, problem: "takeover", takeover: 4 });
  let answer;
  const api = f.shared.api;
  f.shared.api = (path, opts) => path === "/api/super/asker-departments"
    ? new Promise((resolve) => { answer = resolve; }).then(() => api(path, opts)) : api(path, opts);
  f.server.unread = Object.assign(new Error("boom"), { status: 502 });
  await f.shared.hydrateKBGroupCard(f.root);
  assert.equal(f.save.disabled, true);
  assert.match(f.status.textContent, /主备切换过.*正在读部门名单/);
  answer();
  await settle();
  assert.equal(f.save.disabled, true);
  assert.equal(f.toggle.disabled, true);
  assert.match(f.status.textContent, /主备切换过.*部门名单没读到/);
  assert.deepEqual(f.posts, []);
});

test("a save refused for another list of departments shows that one to check again", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  f.server.fail = failed("changed");
  f.server.fail.status = 409;
  f.server.departments = { count: 2, at: "2026-12-05T10:00:00Z", digest: "other" };
  await f.toggle.click();
  await settle();
  assert.match(f.departments.innerHTML, /2026-12-05/);
  assert.match(f.status.textContent, /名单刚在别处改过/);
  f.server.fail = null;
  await f.toggle.click();
  assert.deepEqual(f.posts.map((post) => post.departments), ["now", "other"]);
});

test("entries still being checked are counted", async () => {
  const f = groupFixture({ ...saved, pending: 12 });
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.match(f.status.textContent, /12/);
  assert.equal(f.status.classList.contains("kb-set-err"), false);
});
