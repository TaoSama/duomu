import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeI18n(lang) {
  const messages = new Map();
  const listeners = [];
  return {
    add(dict) { for (const [k, pair] of Object.entries(dict)) messages.set(k, pair); },
    onChange(fn) { listeners.push(fn); },
    setLang(next) { lang = next; for (const fn of listeners) fn({ lang }); },
    t(key, vars, fallback) {
      const v = messages.get(key)?.[lang === "en" ? 1 : 0] ?? fallback;
      if (typeof v === "string" && vars) return v.replace(/\{(\w+)\}/g, (_, m) => String(vars[m] ?? ""));
      return v;
    },
    isEn: () => lang === "en",
    applyDOM() {},
  };
}

// Lightweight DOM node that parses tags with id/data-*/disabled/value/textContent
// so tests can drive buttons, inputs, textareas and <dialog> cleanly in Node.
function makeNode(tag = "div") {
  let html = "";
  const listeners = new Map();
  let parsed = [];

  function decode(s) {
    return s.replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, "&");
  }

  function parseChildren(src) {
    const out = [];
    const openRe = /<(button|input|textarea|div|span|p)\b([^>]*)>/gi;
    let m;
    while ((m = openRe.exec(src))) {
      const [full, tName, rawAttrs] = m;
      const tagLower = tName.toLowerCase();
      const child = makeNode(tagLower);
      child.attrs = {};
      child.dataset = {};
      const attrRe = /([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g;
      let am;
      while ((am = attrRe.exec(rawAttrs))) {
        const [, k, v = ""] = am;
        const val = decode(v);
        child.attrs[k] = val;
        if (k === "id") child.id = val;
        else if (k === "disabled") child.disabled = true;
        else if (k === "value") child.value = val;
        else if (k === "class") child.className = val;
        else if (k.startsWith("data-")) {
          const camel = k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
          child.dataset[camel] = val;
        }
      }
      if (tagLower !== "input") {
        // Find matching closing tag accounting for same-tag nesting.
        const tagRe = new RegExp(`<(\\/?)${tagLower}\\b[^>]*>`, "gi");
        tagRe.lastIndex = m.index + full.length;
        let depth = 1;
        let endIdx = src.length;
        let tm;
        while ((tm = tagRe.exec(src))) {
          depth += tm[1] === "/" ? -1 : 1;
          if (depth === 0) { endIdx = tm.index; break; }
        }
        const inner = src.slice(m.index + full.length, endIdx);
        if (tagLower === "textarea") child.value = decode(inner);
        else child.innerHTML = inner;
        child.textContent = decode(inner.replace(/<[^>]+>/g, " ")).replace(/\s+/g, " ").trim();
      }
      out.push(child);
    }
    return out;
  }

  function matches(el, sel) {
    if (sel.startsWith("#")) return el.id === sel.slice(1);
    const attrEq = sel.match(/^\[([a-zA-Z0-9_-]+)="([^"]+)"\]$/);
    if (attrEq) return el.attrs[attrEq[1]] === attrEq[2];
    const attrHas = sel.match(/^\[([a-zA-Z0-9_-]+)\]$/);
    if (attrHas) return Object.hasOwn(el.attrs, attrHas[1]);
    if (sel.startsWith(".")) return (el.className || "").split(/\s+/).includes(sel.slice(1));
    return el.tagName === sel.toUpperCase();
  }

  const node = {
    tagName: tag.toUpperCase(),
    id: "",
    className: "",
    value: "",
    textContent: "",
    disabled: false,
    open: false,
    isConnected: true,
    attrs: {},
    dataset: {},
    get innerHTML() { return html || node._rawInner || ""; },
    set innerHTML(v) {
      html = String(v ?? "");
      node._rawInner = html;
      parsed = parseChildren(html);
      node.textContent = decode(html.replace(/<[^>]+>/g, " ")).replace(/\s+/g, " ").trim();
    },
    setAttribute(k, v) { node.attrs[k] = String(v); },
    getAttribute(k) { return node.attrs[k] ?? null; },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    async dispatch(type, ev = {}) {
      for (const fn of listeners.get(type) || []) await fn({ target: node, preventDefault() {}, ...ev });
    },
    async click() {
      if (node.disabled) return;
      await node.dispatch("click");
    },
    async input(val) {
      if (val !== undefined) node.value = val;
      await node.dispatch("input");
    },
    querySelector(sel) { return parsed.find((c) => matches(c, sel)) || null; },
    querySelectorAll(sel) { return parsed.filter((c) => matches(c, sel)); },
    showModal() { node.open = true; },
    close() {
      node.open = false;
      void node.dispatch("close");
    },
    remove() { node.isConnected = false; },
    append(child) {
      child.isConnected = true;
      node._appended = child;
    },
  };
  return node;
}

function groupFixture(cfg, { lang = "zh", departments, inspect } = {}) {
  const i18n = makeI18n(lang);
  const body = makeNode("body");
  const modules = [];
  const timers = [];
  const shared = {
    esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])),
    ico: (name) => `<i data-ico="${name}"></i>`,
    toast() {},
    resetSheetEdits() {},
  };
  const sandbox = {
    duomuApp: { register: (fn) => modules.push(fn) },
    globalThis: { DuomuI18n: i18n, navigator: { onLine: true } },
    document: { createElement: (tag) => makeNode(tag), body },
    setTimeout: (fn) => { timers.push(fn); return timers.length; },
    clearTimeout() {},
    URLSearchParams,
    TypeError,
  };
  vm.runInNewContext(readWeb("i18n-kb.js"), sandbox);
  vm.runInNewContext(readWeb("app-kb-group.js"), sandbox);
  for (const fn of modules) {
    const gen = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
    gen.next();
  }

  const posts = [];
  const server = {
    cfg: structuredClone(cfg),
    departments: structuredClone(departments ?? {
      count: 2, at: "2026-12-01T10:00:00Z", digest: "now",
      departments: ["示例组织 / 部门甲", "示例组织 / 部门乙"],
    }),
    inspect: inspect ?? {
      items: [
        { ref: "point:1", kind: "topic", title: "示例允许主题", source: "示例群", status: "allowed", reason: "" },
        { ref: "log:2", kind: "project", title: "示例被挡项目", source: "示例项目群", status: "blocked", reason: "在不给的名单里" },
      ],
      allowed: 10, blocked: 3, pending: 0,
    },
    fail: null,
    deptFail: null,
    unread: null,
    cfgUnread: null,
  };

  shared.api = async (path, opts) => {
    if (path === "/api/super/asker-departments") {
      if (!opts?.body) {
        if (server.unread) throw server.unread;
        return structuredClone(server.departments);
      }
      posts.push({ path, body: structuredClone(opts.body) });
      if (server.deptFail) throw server.deptFail;
      if (Array.isArray(opts.body.departments)) {
        const list = [...new Set(opts.body.departments.map((s) => s.trim()).filter(Boolean))].sort();
        server.departments = { count: list.length, at: "2026-12-30T10:00:00Z", digest: "d-saved", departments: list };
      } else {
        const p = server.departments.proposed;
        server.departments = { count: p.count, at: "2026-12-30T10:00:00Z", digest: "d1", departments: ["示例组织 / 部门甲", ...(p.added || [])] };
      }
      return structuredClone(server.departments);
    }
    if (path.startsWith("/api/super/kb/group/inspect")) {
      return structuredClone(server.inspect);
    }
    assert.equal(path, "/api/super/kb/group");
    if (!opts?.body) {
      if (server.cfgUnread) throw server.cfgUnread;
      return structuredClone(server.cfg);
    }
    posts.push({ path, body: structuredClone(opts.body) });
    if (server.fail) throw server.fail;
    const { departments: _, ...rest } = opts.body;
    const same = JSON.stringify(rest.block) === JSON.stringify(server.cfg.block);
    server.cfg = {
      ...server.cfg,
      ...rest,
      version: opts.body.version + 1,
      pending: same ? server.cfg.pending : null,
      allowed: same ? server.cfg.allowed : undefined,
      blocked: same ? server.cfg.blocked : undefined,
    };
    return structuredClone(server.cfg);
  };

  const root = makeNode("section");
  root.id = "kb-group-card";
  const sheet = () => body._appended;
  return { shared, i18n, sandbox, root, sheet, posts, server, timers };
}

const settle = () => new Promise((resolve) => setImmediate(resolve));
const saved = {
  enabled: false, version: 3, takeover: 2, allowed: 18, blocked: 6, pending: 0,
  block: [{ text: "甲项目", mention: true }, { text: "乙项目" }],
};

test("summary card shows both lists, counts, and independent default-off switch", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  const toggle = f.root.querySelector("#kb-group-enabled");
  assert.equal(toggle.getAttribute("aria-checked"), "false");
  assert.match(f.root.innerHTML, /可提问部门/);
  assert.match(f.root.innerHTML, /2 个/);
  assert.match(f.root.innerHTML, /不给的内容/);
  assert.match(f.root.innerHTML, /提到 1 · 按名 1/);
  assert.match(f.root.innerHTML, /可给[\s\S]*18[\s\S]*已挡[\s\S]*6[\s\S]*待判[\s\S]*0/);

  await toggle.click();
  await settle();
  assert.equal(f.posts.length, 1);
  assert.deepEqual(f.posts[0].body, {
    enabled: true, version: 3, takeover: 2, block: saved.block, departments: "now",
  });
  assert.equal(f.root.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true");
});

test("departments sheet searches, bulk-pastes, removes and saves 116 departments", async () => {
  const many = Array.from({ length: 116 }, (_, i) => `示例组织 / 部门${String(i + 1).padStart(3, "0")}`);
  const f = groupFixture(saved, {
    departments: { count: many.length, at: "2026-12-01T10:00:00Z", digest: "d116", departments: many },
  });
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  await f.root.querySelector("#kb-group-open-depts").click();
  const dlg = f.sheet();
  assert.equal(dlg.open, true);
  assert.equal(dlg.querySelector("#kb-grp-dept-save").disabled, true, "no-op save disabled before changes");

  // Search filters down to one department.
  await dlg.querySelector("#kb-grp-dept-search").input("部门099");
  assert.match(dlg.querySelector("#kb-grp-dept-list").innerHTML, /部门099/);
  assert.doesNotMatch(dlg.querySelector("#kb-grp-dept-list").innerHTML, /部门001/);

  // Clear search, remove first item, and bulk-paste 2 new departments.
  await dlg.querySelector("#kb-grp-dept-search").input("");
  await dlg.querySelector("#kb-grp-dept-list").querySelector('[data-kb-grp-rm-dept="0"]').click();
  await dlg.querySelector("#kb-grp-dept-paste-toggle").click();
  await dlg.querySelector("#kb-grp-dept-paste").input("示例组织 / 新增一组\n示例组织 / 新增二组\n示例组织 / 新增一组");
  await dlg.querySelector("#kb-grp-dept-paste-apply").click();

  assert.equal(dlg.querySelector("#kb-grp-dept-save").disabled, false);
  await dlg.querySelector("#kb-grp-dept-save").click();
  await settle();
  assert.equal(f.posts.length, 1);
  assert.equal(f.posts[0].path, "/api/super/asker-departments");
  assert.equal(f.posts[0].body.digest, "d116");
  assert.equal(f.posts[0].body.departments.length, 117);
  assert.equal(dlg.open, false);
});

test("withheld sheet shows paid-model warning, blocks no-op save, and saves edited lists", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  assert.match(dlg.querySelector("#kb-grp-recheck-note").textContent, /付费小模型重判全库/);
  assert.equal(dlg.querySelector("#kb-grp-block-save").disabled, true);

  // Add then remove the exact same item -> net no-op -> save stays disabled and posts nothing.
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("丙项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
  assert.equal(dlg.querySelector("#kb-grp-block-save").disabled, false);
  await dlg.querySelector("#kb-grp-block-list").querySelector('[data-kb-grp-rm-block="0"]').click();
  assert.equal(dlg.querySelector("#kb-grp-block-save").disabled, true);
  assert.equal(f.posts.length, 0);

  // Now add a real item and save -> triggers re-marking progress.
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("丙项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
  await dlg.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(f.posts.length, 1);
  assert.deepEqual(f.posts[0].body.block, [
    { text: "丙项目", mention: true },
    { text: "甲项目", mention: true },
    { text: "乙项目" },
  ]);
  assert.match(f.root.innerHTML, /统计中/);
  assert.match(f.root.innerHTML, /未统计/);
  assert.doesNotMatch(f.root.innerHTML, /待判<\/span><strong>0<\/strong>/);
  assert.equal(f.root.querySelector("#kb-group-enabled").disabled, true, "switch stays unavailable while pending is uncounted");
});

test("uncounted and non-zero pending states never show 0 and keep the switch unavailable until a real 0", async () => {
  // 1) pending: null ("not counted yet") in ZH and EN
  for (const lang of ["zh", "en"]) {
    const f = groupFixture({ ...saved, enabled: false, allowed: null, blocked: null, pending: null }, {
      lang,
      inspect: { items: [], allowed: null, blocked: null, pending: null },
    });
    await f.shared.hydrateKBGroupCard(f.root);
    await settle();
    const html = f.root.innerHTML;
    if (lang === "zh") {
      assert.match(html, /统计中/);
      assert.match(html, /未统计/);
      assert.doesNotMatch(html, /待判<\/span><strong>0<\/strong>/);
    } else {
      assert.match(html, /Counting/);
      assert.match(html, /Not counted yet/);
      assert.doesNotMatch(html, /Pending<\/span><strong>0<\/strong>/);
    }
    const sw = f.root.querySelector("#kb-group-enabled");
    assert.equal(sw.disabled, true, `${lang}: switch disabled when pending is null`);
    await sw.click();
    await settle();
    assert.equal(f.posts.length, 0, `${lang}: clicking disabled switch posts nothing`);

    // Inspect sheet footer also shows plain uncounted text, never 0.
    await f.root.querySelector("#kb-group-inspect").click();
    await settle();
    const tot = f.sheet().querySelector("#kb-grp-why-total").textContent;
    if (lang === "zh") assert.match(tot, /未统计/);
    else assert.match(tot, /Not counted yet/i);
    assert.doesNotMatch(tot, /\b0\b/);
  }

  // 2) pending > 0 keeps switch disabled when off, then real 0 enables it
  const f2 = groupFixture({ ...saved, enabled: false, allowed: 1502, blocked: 618, pending: 340 });
  await f2.shared.hydrateKBGroupCard(f2.root);
  await settle();
  assert.equal(f2.root.querySelector("#kb-group-enabled").disabled, true, "switch disabled while pending > 0");
  assert.ok(f2.timers.length >= 1, "polls while checking");

  // Simulate poll returning real 0.
  f2.server.cfg = { ...saved, enabled: false, allowed: 1842, blocked: 618, pending: 0 };
  await f2.timers.at(-1)();
  await settle();
  assert.equal(f2.root.querySelector("#kb-group-enabled").disabled, false, "switch enabled once pending is real 0");
  assert.match(f2.root.innerHTML, /待判<\/span><strong>0<\/strong>/);

  // 3) If already enabled while pending becomes null, turning it off remains available as an immediate stop.
  const f3 = groupFixture({ ...saved, enabled: true, allowed: null, blocked: null, pending: null });
  await f3.shared.hydrateKBGroupCard(f3.root);
  await settle();
  const sw3 = f3.root.querySelector("#kb-group-enabled");
  assert.equal(sw3.disabled, false, "can still turn off an already-enabled switch");
  await sw3.click();
  await settle();
  assert.equal(f3.posts.length, 1);
  assert.equal(f3.posts[0].body.enabled, false);
  assert.equal(f3.root.querySelector("#kb-group-enabled").disabled, true, "once turned off, cannot re-enable until pending is 0");
});

test("save conflict, offline, and server failure keep the sheet open and preserve typed content", async () => {
  for (const mode of ["conflict", "offline", "server"]) {
    const f = groupFixture(saved);
    await f.shared.hydrateKBGroupCard(f.root);
    await settle();
    await f.root.querySelector("#kb-group-open-block").click();
    const dlg = f.sheet();

    // Add one item AND leave unapplied text in the paste box.
    await dlg.querySelector("#kb-grp-block-paste-toggle").click();
    await dlg.querySelector("#kb-grp-block-paste").input("丁项目");
    await dlg.querySelector("#kb-grp-block-paste-apply").click();
    await dlg.querySelector("#kb-grp-block-paste-toggle").click();
    await dlg.querySelector("#kb-grp-block-paste").input("未点击加入的草稿");

    if (mode === "conflict") {
      f.server.fail = Object.assign(new Error("changed"), { status: 409, code: "changed" });
      f.server.cfg = { ...saved, version: 5 };
    } else if (mode === "offline") {
      f.sandbox.globalThis.navigator.onLine = false;
      f.server.fail = new f.sandbox.TypeError("Failed to fetch");
    } else {
      f.server.fail = Object.assign(new Error("boom"), { status: 500 });
    }

    await dlg.querySelector("#kb-grp-block-save").click();
    await settle();

    assert.equal(dlg.open, true, `${mode}: sheet stays open`);
    assert.match(dlg.innerHTML, /丁项目/, `${mode}: added item kept`);
    assert.equal(dlg.querySelector("#kb-grp-block-paste").value, "未点击加入的草稿", `${mode}: paste draft kept`);
    if (mode === "conflict") assert.match(dlg.innerHTML, /名单刚在别处改过/);
    if (mode === "offline") assert.match(dlg.innerHTML, /网络已断开/);
    if (mode === "server") assert.match(dlg.innerHTML, /没保存上/);

    // Retrying after clearing error succeeds using refreshed version on 409.
    f.server.fail = null;
    f.sandbox.globalThis.navigator.onLine = true;
    await dlg.querySelector("#kb-grp-block-save").click();
    await settle();
    assert.equal(dlg.open, false, `${mode}: retry save succeeds`);
    if (mode === "conflict") assert.equal(f.posts.at(-1).body.version, 5);
  }
});

test("every policy error code is shown in the active language without raw server codes", async () => {
  const listed = readFileSync(new URL("../../internal/duomu/kb_group_policy.go", import.meta.url), "utf8")
    .match(/\tkbGroup(?:List|Line)\w+\s+= "(\w+)"/g).map((line) => line.match(/"(\w+)"/)[1]).filter((code) => code !== "damaged");
  assert.ok(listed.length >= 7);
  for (const lang of ["zh", "en"]) {
    for (const code of [...listed, "changed", "something_new"]) {
      const f = groupFixture(saved, { lang });
      await f.shared.hydrateKBGroupCard(f.root);
      await settle();
      await f.root.querySelector("#kb-group-open-block").click();
      const dlg = f.sheet();
      await dlg.querySelector("#kb-grp-block-paste-toggle").click();
      await dlg.querySelector("#kb-grp-block-paste").input("新的一行");
      await dlg.querySelector("#kb-grp-block-paste-apply").click();
      f.server.fail = Object.assign(new Error("the list of what to withhold: " + code), { status: 422, code, data: { code, line: 1 } });
      await dlg.querySelector("#kb-grp-block-save").click();
      await settle();
      const alert = dlg.querySelector(".kb-grp-alert");
      const text = alert?.textContent || "";
      assert.ok(text && !(code.includes("_") && text.includes(code)) && !text.includes("withhold:"), `${lang} ${code}: ${text}`);
      assert.equal(/[a-z]{4}/.test(text), lang === "en", `${lang} ${code}: ${text}`);
      if (code.startsWith("line_")) assert.match(text, /新的一行/);
    }
  }
});

test("progress bar shows existing counts and updates while checking", async () => {
  const f = groupFixture({ ...saved, allowed: 1502, blocked: 618, pending: 340 });
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.match(f.root.innerHTML, /2,120 \/ 2,460 · 86%/);
  assert.match(f.root.innerHTML, /未判完的 340 条暂不给/);
  assert.ok(f.timers.length >= 1, "schedules polling while pending > 0");
});

test("language switch updates open sheet and card while preserving unsaved edits", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("草稿行");
  f.i18n.setLang("en");
  assert.match(f.root.innerHTML, /Colleague search/);
  assert.match(dlg.innerHTML, /paid small model/);
  assert.equal(dlg.querySelector("#kb-grp-block-paste").value, "草稿行");
});

test("inspect sheet queries /api/super/kb/group/inspect and shows verdict reasons", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  await f.root.querySelector("#kb-group-inspect").click();
  await settle();
  const dlg = f.sheet();
  assert.equal(dlg.open, true);
  const results = dlg.querySelector("#kb-grp-why-results").innerHTML;
  assert.match(results, /示例允许主题/);
  assert.match(results, /示例被挡项目/);
  assert.match(results, /在不给的名单里/);
});

test("pending department proposal can still be reviewed and confirmed from the sheet", async () => {
  const proposed = { at: "2026-12-29T10:00:00Z", count: 3, added: ["示例组织 / 新增部门"], removed: ["示例组织 / 部门乙"], digest: "p1" };
  const f = groupFixture(saved, {
    departments: { count: 2, at: "2026-12-01T10:00:00Z", digest: "now", departments: ["示例组织 / 部门甲", "示例组织 / 部门乙"], proposed },
  });
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.match(f.root.innerHTML, /新部门名单待确认/);
  await f.root.querySelector("#kb-group-open-depts").click();
  const dlg = f.sheet();
  assert.match(dlg.innerHTML, /示例组织 \/ 新增部门/);
  await dlg.querySelector("#kb-group-departments-confirm").click();
  await settle();
  assert.equal(f.posts[0].body.digest, "p1");
  assert.equal(dlg.open, false);
});

test("turning on too early (409 code=pending) shows localized message and refreshes state", async () => {
  for (const lang of ["zh", "en"]) {
    const f = groupFixture({ ...saved, enabled: false, pending: 0 }, { lang });
    await f.shared.hydrateKBGroupCard(f.root);
    await settle();
    f.server.fail = Object.assign(new Error("pending"), { status: 409, code: "pending" });
    f.server.cfg = { ...saved, enabled: false, allowed: null, blocked: null, pending: null };
    await f.root.querySelector("#kb-group-enabled").click();
    await settle();
    const alert = f.root.querySelector(".kb-grp-alert");
    assert.ok(alert, `${lang}: shows alert`);
    if (lang === "zh") assert.match(alert.textContent, /还有条目没判完/);
    else assert.match(alert.textContent, /Checks are still running/);
    assert.equal(f.root.querySelector("#kb-group-enabled").disabled, true, `${lang}: refreshed pending=null disables switch`);
  }
});

test("saving a changed withheld list while enabled warns, turns off first then saves, and stays off on failure", async () => {
  // 1) Happy path: 1 Save tap -> turn off first, then save new list, stay off.
  const f = groupFixture({ ...saved, enabled: true, pending: 0 });
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  assert.match(dlg.querySelector("#kb-grp-recheck-note").textContent, /先关闭搜索.*付费小模型重判全库/);

  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("戊项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
  await dlg.querySelector("#kb-grp-block-save").click();
  await settle();

  assert.equal(f.posts.length, 2, "two sequential POSTs: turn off, then save");
  assert.equal(f.posts[0].body.enabled, false);
  assert.deepEqual(f.posts[0].body.block, saved.block, "first POST keeps old block while turning off");
  assert.equal(f.posts[0].body.version, 3);
  assert.equal(f.posts[1].body.enabled, false, "second POST keeps enabled=false (never re-enables)");
  assert.equal(f.posts[1].body.version, 4, "second POST uses version returned by step 1");
  assert.equal(f.posts[1].body.block[0].text, "戊项目");
  assert.equal(dlg.open, false);
  assert.equal(f.root.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "false");
  assert.equal(f.root.querySelector("#kb-group-enabled").disabled, true);

  // 2) Step 2 fails: stays off, keeps sheet open with edits & paste draft, retry does only step 2.
  const f2 = groupFixture({ ...saved, enabled: true, pending: 0 });
  let postCount = 0;
  const origApi = f2.shared.api;
  f2.shared.api = async (path, opts) => {
    if (path === "/api/super/kb/group" && opts?.body) {
      postCount++;
      if (postCount === 2) {
        throw Object.assign(new Error("boom"), { status: 500 });
      }
    }
    return origApi(path, opts);
  };
  await f2.shared.hydrateKBGroupCard(f2.root);
  await settle();
  await f2.root.querySelector("#kb-group-open-block").click();
  const dlg2 = f2.sheet();
  await dlg2.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg2.querySelector("#kb-grp-block-paste").input("己项目");
  await dlg2.querySelector("#kb-grp-block-paste-apply").click();
  await dlg2.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg2.querySelector("#kb-grp-block-paste").input("未提交的粘贴草稿");

  await dlg2.querySelector("#kb-grp-block-save").click();
  await settle();

  assert.equal(f2.server.cfg.enabled, false, "server stayed off after step 2 failure");
  assert.equal(f2.root.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "false", "UI reflects switch stayed off");
  assert.equal(dlg2.open, true, "sheet remains open");
  assert.match(dlg2.innerHTML, /己项目/, "added item preserved");
  assert.equal(dlg2.querySelector("#kb-grp-block-paste").value, "未提交的粘贴草稿", "paste draft preserved");
  assert.match(dlg2.innerHTML, /没保存上/);

  // Retry succeeds with 1 POST (already off) and never turns back on.
  await dlg2.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(postCount, 3, "retry only needed step 2");
  assert.equal(dlg2.open, false);
  assert.equal(f2.server.cfg.enabled, false, "never re-enabled automatically");
});
