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
        if (opts.body.digest !== server.departments.digest) {
          throw Object.assign(new Error("changed"), { status: 409, code: "changed" });
        }
        const list = [...new Set(opts.body.departments.map((s) => s.trim()).filter(Boolean))].sort();
        server.departments = { count: list.length, at: "2026-12-30T10:00:00Z", digest: "d-saved-" + posts.length, departments: list };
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
    if (opts.body.version !== server.cfg.version || opts.body.departments !== server.departments.digest) {
      throw Object.assign(new Error("changed"), { status: 409, code: "changed" });
    }
    const { departments: _, ...rest } = opts.body;
    const same = JSON.stringify(rest.block) === JSON.stringify(server.cfg.block);
    // Enforce the real backend 409 code=pending guard (enabled=true requires unchanged block, no problem, and real pending=0).
    if (rest.enabled && (!same || server.cfg.pending !== 0 || server.cfg.problem)) {
      throw Object.assign(new Error("pending"), { status: 409, code: "pending" });
    }
    server.cfg = {
      ...server.cfg,
      ...rest,
      problem: "",
      version: opts.body.version + 1,
      pending: null,
      allowed: undefined,
      blocked: undefined,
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

test("withheld sheet shows paid-model warning only when mentions change, blocks no-op save, and saves edited lists", async () => {
  const f = groupFixture(saved);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  assert.equal(dlg.querySelector("#kb-grp-recheck-note"), null, "no paid-model note before mentions change");
  assert.equal(dlg.querySelector("#kb-grp-block-save").disabled, true);

  // Changing only by-name items needs no model -> no paid-model line.
  await dlg.querySelector('[data-kb-grp-tab="names"]').click();
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("仅按名项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
  assert.equal(dlg.querySelector("#kb-grp-recheck-note"), null, "by-name change shows no paid-model line");
  await dlg.querySelector("#kb-grp-block-list").querySelector('[data-kb-grp-rm-block="0"]').click();
  await dlg.querySelector('[data-kb-grp-tab="mentions"]').click();

  // Add then remove the exact same mention -> paid-model line appears while changed, vanishes on net no-op.
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("丙项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
  assert.match(dlg.querySelector("#kb-grp-recheck-note").textContent, /付费小模型重判/);
  assert.equal(dlg.querySelector("#kb-grp-block-save").disabled, false);
  await dlg.querySelector("#kb-grp-block-list").querySelector('[data-kb-grp-rm-block="0"]').click();
  assert.equal(dlg.querySelector("#kb-grp-recheck-note"), null);
  assert.equal(dlg.querySelector("#kb-grp-block-save").disabled, true);
  assert.equal(f.posts.length, 0);

  // Now add a real mention item and save -> triggers re-marking progress.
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

    await dlg.querySelector("#kb-grp-block-paste-toggle").click();
    await dlg.querySelector("#kb-grp-block-paste").input("丁项目");
    await dlg.querySelector("#kb-grp-block-paste-apply").click();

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
  await dlg.querySelector("#kb-grp-block-paste").input("新增提及词");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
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
  assert.match(dlg.querySelector("#kb-grp-recheck-note").textContent, /保存先关搜索，需手动再开/);

  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("戊项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
  assert.match(dlg.querySelector("#kb-grp-recheck-note").textContent, /先关搜索.*付费小模型重判.*手动再开/);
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

  // 2) Step 2 fails: stays off, keeps sheet open with edits, retry does only step 2.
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

  await dlg2.querySelector("#kb-grp-block-save").click();
  await settle();

  assert.equal(f2.server.cfg.enabled, false, "server stayed off after step 2 failure");
  assert.equal(f2.root.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "false", "UI reflects switch stayed off");
  assert.equal(dlg2.open, true, "sheet remains open");
  assert.match(dlg2.innerHTML, /己项目/, "added item preserved");
  assert.match(dlg2.innerHTML, /搜索已先关闭/);

  // Retry succeeds with 1 POST (already off) and never turns back on.
  await dlg2.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(postCount, 3, "retry only needed step 2");
  assert.equal(dlg2.open, false);
  assert.equal(f2.server.cfg.enabled, false, "never re-enabled automatically");
});

test("regression #1 (P0): polling a newer version never replaces draft baseVersion and conflict merges restrictions", async () => {
  const v2 = {
    enabled: false, version: 2, takeover: 1, allowed: 10, blocked: 2, pending: 5,
    block: [{ text: "甲项目", mention: true }, { text: "乙项目" }],
  };
  const f = groupFixture(v2);
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  // Open withheld draft at v2 and add local restriction "丙项目".
  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("丙项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();

  // Another device adds "绝密项目" and saves v3; polling fetches v3 into background card.
  f.server.cfg = {
    ...v2, version: 3, pending: 4,
    block: [{ text: "甲项目", mention: true }, { text: "绝密项目", mention: true }, { text: "乙项目" }],
  };
  assert.ok(f.timers.length >= 1, "poll scheduled while pending > 0");
  await f.timers.at(-1)();
  await settle();

  // Saving MUST send the draft's original version (2), hit 409, and merge "绝密项目" + "丙项目" for review.
  await dlg.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(f.posts.length, 1);
  assert.equal(f.posts[0].body.version, 2, "must send draft baseVersion 2, not polled v3");
  assert.equal(dlg.open, true, "sheet stays open after 409 conflict");
  assert.match(dlg.innerHTML, /绝密项目/, "other device's new restriction merged in");
  assert.match(dlg.innerHTML, /丙项目/, "human's own addition kept");
  assert.match(dlg.innerHTML, /合并/);

  // Retrying after reviewing the merged list sends v3 with BOTH restrictions.
  await dlg.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(f.posts.length, 2);
  assert.equal(f.posts[1].body.version, 3);
  const savedTexts = f.posts[1].body.block.map((b) => b.text);
  assert.ok(savedTexts.includes("绝密项目"), "other device's restriction preserved on save");
  assert.ok(savedTexts.includes("丙项目"), "human's addition preserved on save");
  assert.equal(dlg.open, false);
});

test("regression #2: department 409 conflict merges only human additions/removals and never resurrects removed items", async () => {
  const f = groupFixture(saved, {
    departments: {
      count: 3, at: "2026-12-01T10:00:00Z", digest: "d1",
      departments: ["示例组织 / 部门甲", "示例组织 / 部门乙", "示例组织 / 部门丙"],
    },
  });
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  // Open departments sheet at d1 and add "部门丁".
  await f.root.querySelector("#kb-group-open-depts").click();
  const dlg = f.sheet();
  await dlg.querySelector("#kb-grp-dept-paste-toggle").click();
  await dlg.querySelector("#kb-grp-dept-paste").input("示例组织 / 部门丁");
  await dlg.querySelector("#kb-grp-dept-paste-apply").click();

  // Another device removes "部门乙" and saves d2.
  f.server.departments = {
    count: 2, at: "2026-12-02T10:00:00Z", digest: "d2",
    departments: ["示例组织 / 部门甲", "示例组织 / 部门丙"],
  };

  // First save sends d1 -> hits 409, merges only "部门丁" onto d2 (does NOT restore "部门乙").
  await dlg.querySelector("#kb-grp-dept-save").click();
  await settle();
  assert.equal(f.posts.length, 1);
  assert.equal(f.posts[0].body.digest, "d1");
  assert.equal(dlg.open, true);
  assert.match(dlg.querySelector("#kb-grp-dept-list").innerHTML, /部门丁/);
  assert.doesNotMatch(dlg.querySelector("#kb-grp-dept-list").innerHTML, /部门乙/, "must not resurrect removed department");

  // Retry sends d2 without "部门乙".
  await dlg.querySelector("#kb-grp-dept-save").click();
  await settle();
  assert.equal(f.posts.length, 2);
  assert.equal(f.posts[1].body.digest, "d2");
  assert.ok(f.posts[1].body.departments.includes("示例组织 / 部门丁"));
  assert.ok(!f.posts[1].body.departments.includes("示例组织 / 部门乙"), "removed department stays gone");
  assert.equal(dlg.open, false);
});

test("regression #3: page re-mount on language switch keeps open sheet and draft intact", async () => {
  const f = groupFixture(saved);
  f.sandbox.location = { hash: "#/auto/hooks/ext/kb" };
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("示例新增词");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("未点击加入的草稿");

  // Simulate real app refreshAllForLang(): stopKBGroupPoll() -> setLang("en") -> re-hydrate into a brand new root.
  f.shared.stopKBGroupPoll();
  f.i18n.setLang("en");
  const newRoot = makeNode("section");
  newRoot.id = "kb-group-card";
  await f.shared.hydrateKBGroupCard(newRoot);
  await settle();

  assert.equal(dlg.open, true, "sheet stays open across re-mount");
  assert.match(dlg.innerHTML, /Withheld content/);
  assert.match(dlg.innerHTML, /示例新增词/, "added draft item preserved");
  assert.equal(dlg.querySelector("#kb-grp-block-paste").value, "未点击加入的草稿", "paste draft preserved");
});

test("regression #5: network drop or error on step 1 (turn off) saves nothing, keeps search ON, and says so plainly", async () => {
  for (const lang of ["zh", "en"]) {
    for (const mode of ["offline", "server"]) {
      const f = groupFixture({ ...saved, enabled: true, pending: 0 }, { lang });
      await f.shared.hydrateKBGroupCard(f.root);
      await settle();

      await f.root.querySelector("#kb-group-open-block").click();
      const dlg = f.sheet();
      await dlg.querySelector("#kb-grp-block-paste-toggle").click();
      await dlg.querySelector("#kb-grp-block-paste").input("庚项目");
      await dlg.querySelector("#kb-grp-block-paste-apply").click();

      if (mode === "offline") {
        f.sandbox.globalThis.navigator.onLine = false;
        f.server.fail = new f.sandbox.TypeError("Failed to fetch");
      } else {
        f.server.fail = Object.assign(new Error("boom"), { status: 500 });
      }

      await dlg.querySelector("#kb-grp-block-save").click();
      await settle();

      assert.equal(f.posts.length, 1, `${lang}/${mode}: step 2 must never be sent after step 1 fails`);
      assert.equal(f.server.cfg.enabled, true, `${lang}/${mode}: search remains enabled on server`);
      assert.equal(f.root.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true", `${lang}/${mode}: never show switch as off`);
      assert.equal(dlg.open, true, `${lang}/${mode}: sheet stays open`);
      assert.match(dlg.innerHTML, /庚项目/, `${lang}/${mode}: edited item kept`);
      const alertText = dlg.querySelector(".kb-grp-alert").textContent;
      if (lang === "zh") assert.match(alertText, /搜索仍开着.*旧名单/, `${lang}/${mode}: ${alertText}`);
      else assert.match(alertText, /Search (is|may) still be on with the old list|Search is still on with the old list/, `${lang}/${mode}: ${alertText}`);
    }
  }
});

test("regression #7: locks edits during slow save, prevents stale reply from closing new sheet, and guards unapplied paste text", async () => {
  const f = groupFixture(saved);
  let resolveSlow;
  const origApi = f.shared.api;
  f.shared.api = (path, opts) => {
    if (path === "/api/super/kb/group" && opts?.body) {
      return new Promise((resolve) => {
        resolveSlow = () => resolve(origApi(path, opts));
      });
    }
    return origApi(path, opts);
  };
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("辛项目");
  await dlg.querySelector("#kb-grp-block-paste-apply").click();

  // Unapplied paste text must NOT vanish on save.
  await dlg.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg.querySelector("#kb-grp-block-paste").input("还没点加入的行");
  await dlg.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(f.posts.length, 0, "does not submit while unapplied paste text exists");
  assert.equal(dlg.open, true);
  assert.equal(dlg.querySelector("#kb-grp-block-paste").value, "还没点加入的行", "unapplied paste text kept");
  assert.match(dlg.querySelector(".kb-grp-alert").textContent, /未加入名单/);

  // Clear paste text and start slow save -> all editing controls lock immediately.
  await dlg.querySelector("#kb-grp-block-paste").input("");
  const savePromise = dlg.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(dlg.querySelector("#kb-grp-block-search").disabled, true, "search locked during save");
  assert.equal(dlg.querySelector("#kb-grp-block-paste-toggle").disabled, true, "paste toggle locked during save");
  assert.equal(dlg.querySelector('[data-kb-grp-rm-block="0"]').disabled, true, "remove buttons locked during save");
  assert.equal(dlg.querySelector('[data-kb-grp-tab="names"]').disabled, true, "tabs locked during save");

  // Clicking remove while saving does nothing.
  await dlg.querySelector("#kb-grp-block-list").querySelector('[data-kb-grp-rm-block="0"]').click();
  assert.match(dlg.innerHTML, /辛项目/, "item not removed while locked");

  // Close sheet during slow save and open departments sheet -> old reply must NOT close the new sheet.
  await dlg.querySelector('[data-kb-grp-act="close"]').click();
  await f.root.querySelector("#kb-group-open-depts").click();
  const newDlg = f.sheet();
  assert.equal(newDlg.open, true);
  assert.match(newDlg.innerHTML, /可提问部门/);

  resolveSlow();
  await savePromise;
  await settle();
  assert.equal(newDlg.open, true, "stale save reply must NOT close newly opened sheet");
  assert.match(newDlg.innerHTML, /可提问部门/);
});

test("regression #t119930: damaged and takeover with search on recover cleanly by saving enabled=false", async () => {
  for (const problem of ["damaged", "takeover"]) {
    for (const changed of [false, true]) {
      for (const pending of [null, 0]) {
        const f = groupFixture({ ...saved, enabled: true, problem, pending });
        await f.shared.hydrateKBGroupCard(f.root);
        await settle();

        // Card alert tells the user saving leaves search off and needs manual re-enable.
        assert.match(f.root.innerHTML, /保存后搜索会关闭/);
        // Turning search off via switch stays possible for takeover (server accepts it), disabled for damaged.
        const sw = f.root.querySelector("#kb-group-enabled");
        assert.equal(sw.disabled, problem === "damaged", `${problem}/${changed}/${pending}: switch disabled check`);

        await f.root.querySelector("#kb-group-open-block").click();
        const dlg = f.sheet();
        if (changed) {
          await dlg.querySelector("#kb-grp-block-paste-toggle").click();
          await dlg.querySelector("#kb-grp-block-paste").input("核对补充词");
          await dlg.querySelector("#kb-grp-block-paste-apply").click();
        }
        assert.equal(dlg.querySelector("#kb-grp-block-save").disabled, false, `${problem}/${changed}/${pending}: save enabled`);
        await dlg.querySelector("#kb-grp-block-save").click();
        await settle();

        assert.equal(f.posts.length, 1, `${problem}/${changed}/${pending}: clears problem in 1 POST`);
        assert.equal(f.posts[0].body.enabled, false, `${problem}/${changed}/${pending}: must send enabled=false`);
        assert.equal(dlg.open, false, `${problem}/${changed}/${pending}: recovery save succeeds`);
        assert.equal(f.server.cfg.problem, "", `${problem}/${changed}/${pending}: problem cleared`);
        assert.equal(f.server.cfg.enabled, false, `${problem}/${changed}/${pending}: search left off`);
        assert.equal(f.root.querySelector("#kb-group-enabled").disabled, true, `${problem}/${changed}/${pending}: switch waits for fresh real 0`);

        // After polling brings a fresh real 0, switch becomes available again.
        f.server.cfg = { ...f.server.cfg, allowed: 18, blocked: 6, pending: 0 };
        assert.ok(f.timers.length >= 1, `${problem}/${changed}/${pending}: polls for fresh count`);
        await f.timers.at(-1)();
        await settle();
        assert.equal(f.root.querySelector("#kb-group-enabled").disabled, false, `${problem}/${changed}/${pending}: switch enabled once fresh 0 arrives`);
      }
    }
  }

  // Direct switch turn-off works on takeover when enabled=true.
  const ft = groupFixture({ ...saved, enabled: true, problem: "takeover", pending: null });
  await ft.shared.hydrateKBGroupCard(ft.root);
  await settle();
  const swt = ft.root.querySelector("#kb-group-enabled");
  assert.equal(swt.disabled, false, "takeover with search on allows turning search off directly");
  await swt.click();
  await settle();
  assert.equal(ft.posts.length, 1);
  assert.equal(ft.posts[0].body.enabled, false);
  assert.equal(ft.server.cfg.enabled, false);
});

test("round 2 #2 (P1): language switch while save is in flight updates new mounted card and starts polling", async () => {
  const f = groupFixture({ ...saved, enabled: true, pending: 0 });
  f.sandbox.location = { hash: "#/auto/hooks/ext/kb" };
  let releaseStep1;
  let postN = 0;
  const origApi = f.shared.api;
  f.shared.api = (path, opts) => {
    if (path === "/api/super/kb/group" && opts?.body) {
      postN++;
      if (postN === 1) {
        return new Promise((resolve) => {
          releaseStep1 = () => resolve(origApi(path, opts));
        });
      }
    }
    return origApi(path, opts);
  };
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  // Open withheld sheet while search is ON, remove 1 mention, start Save (step 1 turn-off delayed).
  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  await dlg.querySelector("#kb-grp-block-list").querySelector('[data-kb-grp-rm-block="0"]').click();
  const savePromise = dlg.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(typeof releaseStep1, "function", "step 1 POST is in flight");

  // Switch language and re-mount into a brand new root while step 1 POST is still pending.
  f.shared.stopKBGroupPoll();
  f.root.isConnected = false;
  f.i18n.setLang("en");
  const newRoot = makeNode("section");
  newRoot.id = "kb-group-card";
  await f.shared.hydrateKBGroupCard(newRoot);
  await settle();

  const timersBefore = f.timers.length;
  // Release delayed step 1 -> step 2 completes -> new card MUST reflect off, new count, uncounted, and schedule poll.
  releaseStep1();
  await savePromise;
  await settle();

  assert.equal(dlg.open, false, "sheet closes once save completes");
  assert.equal(newRoot.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "false", "new card shows search is OFF");
  assert.equal(newRoot.querySelector("#kb-group-enabled").disabled, true, "new card disables switch until fresh 0");
  assert.match(newRoot.innerHTML, /0 mention · 1 exact/, "new card shows updated withheld list count");
  assert.match(newRoot.innerHTML, /Not counted yet/, "new card shows uncounted pending state");
  assert.ok(f.timers.length > timersBefore, "new mount schedules polling after save finishes");
});

test("round 2 #3 (P1): 409 wording reflects actual read enabled state (or unknown) on both step 1 and step 2", async () => {
  // 1) Step 1 409 (another device changed departments while search is ON): alert says search is STILL ON.
  for (const lang of ["zh", "en"]) {
    const f = groupFixture({ ...saved, enabled: true, pending: 0 }, { lang });
    await f.shared.hydrateKBGroupCard(f.root);
    await settle();
    await f.root.querySelector("#kb-group-open-block").click();
    const dlg = f.sheet();
    await dlg.querySelector("#kb-grp-block-paste-toggle").click();
    await dlg.querySelector("#kb-grp-block-paste").input("丙项目");
    await dlg.querySelector("#kb-grp-block-paste-apply").click();

    // Another device updates departments -> step 1 gets 409, server search is still ON.
    f.server.departments = { ...f.server.departments, digest: "d-other" };
    await dlg.querySelector("#kb-grp-block-save").click();
    await settle();

    assert.equal(f.posts.length, 1, `${lang} step1 409: only step 1 attempted`);
    assert.equal(f.server.cfg.enabled, true);
    const alert = dlg.querySelector(".kb-grp-alert").textContent;
    if (lang === "zh") assert.match(alert, /搜索当前仍开着/);
    else assert.match(alert, /search is still on/i);
  }

  // 2) Step 2 409 after another device re-enabled search: alert says search is STILL ON (never "turned off").
  for (const lang of ["zh", "en"]) {
    const f = groupFixture({ ...saved, enabled: true, pending: 0 }, { lang });
    let postN = 0;
    const origApi = f.shared.api;
    f.shared.api = async (path, opts) => {
      if (path === "/api/super/kb/group" && opts?.body) {
        postN++;
        if (postN === 2) {
          // Another device bumped version and re-enabled search before our step 2 arrived.
          f.server.cfg = { ...f.server.cfg, enabled: true, version: f.server.cfg.version + 1, pending: 0 };
        }
      }
      return origApi(path, opts);
    };
    await f.shared.hydrateKBGroupCard(f.root);
    await settle();
    await f.root.querySelector("#kb-group-open-block").click();
    const dlg = f.sheet();
    await dlg.querySelector("#kb-grp-block-paste-toggle").click();
    await dlg.querySelector("#kb-grp-block-paste").input("丙项目");
    await dlg.querySelector("#kb-grp-block-paste-apply").click();

    await dlg.querySelector("#kb-grp-block-save").click();
    await settle();

    assert.equal(postN, 2, `${lang} step2 409: step 1 succeeded then step 2 hit 409`);
    assert.equal(f.server.cfg.enabled, true);
    const alert = dlg.querySelector(".kb-grp-alert").textContent;
    if (lang === "zh") {
      assert.match(alert, /搜索当前仍开着/);
      assert.doesNotMatch(alert, /已先关闭|已关闭/);
    } else {
      assert.match(alert, /search is still on/i);
      assert.doesNotMatch(alert, /turned off|now off/i);
    }
  }

  // 3) Step 2 409 where search remained OFF: alert says search is NOW OFF.
  const fOff = groupFixture({ ...saved, enabled: true, pending: 0 });
  let offPostN = 0;
  const origOffApi = fOff.shared.api;
  fOff.shared.api = async (path, opts) => {
    if (path === "/api/super/kb/group" && opts?.body) {
      offPostN++;
      if (offPostN === 2) {
        fOff.server.cfg = { ...fOff.server.cfg, enabled: false, version: fOff.server.cfg.version + 1 };
      }
    }
    return origOffApi(path, opts);
  };
  await fOff.shared.hydrateKBGroupCard(fOff.root);
  await settle();
  await fOff.root.querySelector("#kb-group-open-block").click();
  const dlgOff = fOff.sheet();
  await dlgOff.querySelector("#kb-grp-block-paste-toggle").click();
  await dlgOff.querySelector("#kb-grp-block-paste").input("丙项目");
  await dlgOff.querySelector("#kb-grp-block-paste-apply").click();
  await dlgOff.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.match(dlgOff.querySelector(".kb-grp-alert").textContent, /搜索当前已关闭/);

  // 4) 409 when follow-up GET fails: alert says status is UNKNOWN.
  for (const lang of ["zh", "en"]) {
    const fUnk = groupFixture({ ...saved, enabled: true, pending: 0 }, { lang });
    await fUnk.shared.hydrateKBGroupCard(fUnk.root);
    await settle();
    await fUnk.root.querySelector("#kb-group-open-block").click();
    const dlgUnk = fUnk.sheet();
    await dlgUnk.querySelector("#kb-grp-block-paste-toggle").click();
    await dlgUnk.querySelector("#kb-grp-block-paste").input("丙项目");
    await dlgUnk.querySelector("#kb-grp-block-paste-apply").click();
    fUnk.server.fail = Object.assign(new Error("changed"), { status: 409, code: "changed" });
    fUnk.server.cfgUnread = new Error("read failed");
    await dlgUnk.querySelector("#kb-grp-block-save").click();
    await settle();
    const alert = dlgUnk.querySelector(".kb-grp-alert").textContent;
    if (lang === "zh") assert.match(alert, /状态未知/);
    else assert.match(alert, /unknown/i);
  }
});

test("round 2 #4 (P2): no-op 409 merge reports already in sync and clears filter hiding merged items", async () => {
  // 1) Block list: both devices remove the exact same item -> Save disabled & alert says already in sync (not "save again").
  const f1 = groupFixture({
    ...saved,
    enabled: false,
    block: [{ text: "甲项目", mention: true }, { text: "丁项目", mention: true }, { text: "乙项目" }],
  });
  await f1.shared.hydrateKBGroupCard(f1.root);
  await settle();
  await f1.root.querySelector("#kb-group-open-block").click();
  const dlg1 = f1.sheet();
  await dlg1.querySelector("#kb-grp-block-list").querySelector('[data-kb-grp-rm-block="0"]').click();
  // Remote also removed "甲项目".
  f1.server.cfg = {
    ...f1.server.cfg,
    version: f1.server.cfg.version + 1,
    block: [{ text: "丁项目", mention: true }, { text: "乙项目" }],
  };
  await dlg1.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(dlg1.querySelector("#kb-grp-block-save").disabled, true);
  assert.match(dlg1.querySelector(".kb-grp-alert").textContent, /已同步，无需再保存/);
  assert.doesNotMatch(dlg1.querySelector(".kb-grp-alert").textContent, /核对后再点保存/);

  // 2) Block list: active search filter hides a remotely added item -> 409 merge clears filter so item is visible.
  const f2 = groupFixture(saved);
  await f2.shared.hydrateKBGroupCard(f2.root);
  await settle();
  await f2.root.querySelector("#kb-group-open-block").click();
  const dlg2 = f2.sheet();
  await dlg2.querySelector("#kb-grp-block-search").input("甲项目");
  await dlg2.querySelector("#kb-grp-block-paste-toggle").click();
  await dlg2.querySelector("#kb-grp-block-paste").input("甲项目补充");
  await dlg2.querySelector("#kb-grp-block-paste-apply").click();
  f2.server.cfg = {
    ...f2.server.cfg,
    version: f2.server.cfg.version + 1,
    block: [{ text: "远端隐藏词", mention: true }, ...f2.server.cfg.block],
  };
  await dlg2.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(dlg2.querySelector("#kb-grp-block-search").value, "", "filter cleared when merged item would be hidden");
  assert.match(dlg2.querySelector("#kb-grp-block-list").innerHTML, /远端隐藏词/);

  // 3) Departments: same-removal 409 reports already in sync, and hidden remote addition clears filter.
  const f3 = groupFixture(saved, {
    departments: {
      count: 3, at: "2026-12-01T10:00:00Z", digest: "d1",
      departments: ["示例组织 / 部门甲", "示例组织 / 部门乙", "示例组织 / 部门丙"],
    },
  });
  await f3.shared.hydrateKBGroupCard(f3.root);
  await settle();
  await f3.root.querySelector("#kb-group-open-depts").click();
  const dlg3 = f3.sheet();
  await dlg3.querySelector("#kb-grp-dept-search").input("部门甲");
  await dlg3.querySelector("#kb-grp-dept-list").querySelector('[data-kb-grp-rm-dept="0"]').click();
  f3.server.departments = {
    count: 2, at: "2026-12-02T10:00:00Z", digest: "d2",
    departments: ["示例组织 / 部门乙", "示例组织 / 部门丙"],
  };
  await dlg3.querySelector("#kb-grp-dept-save").click();
  await settle();
  assert.equal(dlg3.querySelector("#kb-grp-dept-save").disabled, true);
  assert.equal(dlg3.querySelector("#kb-grp-dept-search").value, "", "dept filter cleared on merge");
  assert.match(dlg3.querySelector(".kb-grp-alert").textContent, /已同步，无需再保存/);
});

test("round 2 #5 (P2) & proposal guard: compact EN cost line and disabled proposal confirm with unsaved/unapplied edits", async () => {
  // Compact English cost line when search is ON and mentions changed.
  const fe = groupFixture({ ...saved, enabled: true, pending: 0 }, { lang: "en" });
  await fe.shared.hydrateKBGroupCard(fe.root);
  await settle();
  await fe.root.querySelector("#kb-group-open-block").click();
  const dlge = fe.sheet();
  await dlge.querySelector("#kb-grp-block-paste-toggle").click();
  await dlge.querySelector("#kb-grp-block-paste").input("NewWord");
  await dlge.querySelector("#kb-grp-block-paste-apply").click();
  assert.equal(dlge.querySelector("#kb-grp-recheck-note").textContent, "Turns off search · Paid recheck · Restart manually");

  // Proposal "确认新名单" disabled whenever sheet has unsaved edits or unapplied pasted text.
  const proposed = { at: "2026-12-29T10:00:00Z", count: 3, added: ["示例组织 / 新增部门"], removed: [], digest: "p1" };
  const fp = groupFixture(saved, {
    departments: { count: 2, at: "2026-12-01T10:00:00Z", digest: "now", departments: ["示例组织 / 部门甲", "示例组织 / 部门乙"], proposed },
  });
  await fp.shared.hydrateKBGroupCard(fp.root);
  await settle();
  await fp.root.querySelector("#kb-group-open-depts").click();
  const dlgp = fp.sheet();
  assert.equal(dlgp.querySelector("#kb-group-departments-confirm").disabled, false, "confirm enabled with clean draft");

  // Typing unapplied pasted text disables confirm button immediately.
  await dlgp.querySelector("#kb-grp-dept-paste-toggle").click();
  await dlgp.querySelector("#kb-grp-dept-paste").input("示例组织 / 粘贴未加入");
  assert.equal(dlgp.querySelector("#kb-group-departments-confirm").disabled, true, "confirm disabled with unapplied paste text");
  await dlgp.querySelector("#kb-group-departments-confirm").click();
  await settle();
  assert.equal(fp.posts.length, 0, "confirm does not submit while unapplied paste text exists");

  // Clearing pasted text re-enables confirm.
  await dlgp.querySelector("#kb-grp-dept-paste").input("");
  assert.equal(dlgp.querySelector("#kb-group-departments-confirm").disabled, false, "confirm re-enabled after clearing paste text");

  // Removing a department (unsaved edit) disables confirm.
  await dlgp.querySelector("#kb-grp-dept-list").querySelector('[data-kb-grp-rm-dept="0"]').click();
  assert.equal(dlgp.querySelector("#kb-group-departments-confirm").disabled, true, "confirm disabled with unsaved list edits");
  await dlgp.querySelector("#kb-group-departments-confirm").click();
  await settle();
  assert.equal(fp.posts.length, 0, "confirm does not submit while unsaved edits exist");
});

test("round 3 P1 #1: delayed pre-leave GET cannot overwrite new page state, stop polling, or invert switch click", async () => {
  const v1 = { ...saved, enabled: false, version: 1, pending: 0 };
  const f = groupFixture(v1);
  f.sandbox.location = { hash: "#/auto/hooks/ext/kb" };

  let releaseOldGet;
  let getN = 0;
  const origApi = f.shared.api;
  f.shared.api = (path, opts) => {
    if (path === "/api/super/kb/group" && !opts?.body) {
      getN++;
      if (getN === 1) {
        const snapshot = structuredClone(f.server.cfg);
        return new Promise((resolve) => { releaseOldGet = () => resolve(snapshot); });
      }
    }
    return origApi(path, opts);
  };

  // Tab A opens settings; its first GET (v1, off, pending: 0) is delayed.
  const firstMount = f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.equal(typeof releaseOldGet, "function");

  // Tab A leaves the page; Tab B enables search to v2 (on, pending: 9).
  f.sandbox.location.hash = "#/auto/timers";
  f.shared.stopKBGroupPoll();
  f.root.isConnected = false;
  f.server.cfg = { ...saved, enabled: true, version: 2, pending: 9 };

  // Tab A returns to settings and loads fresh v2 (on, pending: 9).
  f.sandbox.location.hash = "#/auto/hooks/ext/kb";
  const root2 = makeNode("section");
  root2.id = "kb-group-card";
  await f.shared.hydrateKBGroupCard(root2);
  await settle();
  assert.equal(root2.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true");
  const pollCountAfterReturn = f.timers.length;
  assert.ok(pollCountAfterReturn >= 1, "returning to page with pending > 0 starts polling");

  // Now the old delayed v1 GET resolves!
  releaseOldGet();
  await firstMount;
  await settle();

  // Polling MUST continue (not stopped by stale pending: 0), and poll fires GET.
  const getsBeforePoll = getN;
  await f.timers.at(-1)();
  await settle();
  assert.equal(getN, getsBeforePoll + 1, "polling continues after stale GET arrives");
  assert.ok(f.timers.length > pollCountAfterReturn, "next poll timer scheduled");
  assert.equal(root2.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true");

  // Tapping the switch OFF MUST send enabled: false with version: 2 (never enabled: true with version: 1).
  await root2.querySelector("#kb-group-enabled").click();
  await settle();
  assert.equal(f.posts.length, 1);
  assert.equal(f.posts[0].body.enabled, false, "tapping off must send enabled=false");
  assert.equal(f.posts[0].body.version, 2, "must send current version 2, not stale version 1");
  assert.equal(f.server.cfg.enabled, false, "server search is turned off");
});

test("round 3 P1 #2: delayed OFF receipt from earlier mount cannot overwrite newer ON version (late or early)", async () => {
  // Case A (late): A clicks OFF (v2->v3, delayed), leaves, B enables v4, A returns & loads v4, then delayed v3 arrives.
  const f = groupFixture({ ...saved, enabled: true, version: 2, pending: 0 });
  f.sandbox.location = { hash: "#/auto/hooks/ext/kb" };
  let releaseOffPost;
  let postN = 0;
  const origApi = f.shared.api;
  f.shared.api = (path, opts) => {
    if (path === "/api/super/kb/group" && opts?.body) {
      postN++;
      if (postN === 1) {
        // Server commits v3 (enabled: false, pending: null) immediately, but HTTP response is delayed.
        const committed = origApi(path, opts);
        return new Promise((resolve) => { releaseOffPost = () => resolve(committed); });
      }
    }
    return origApi(path, opts);
  };

  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  const offPromise = f.root.querySelector("#kb-group-enabled").click();
  await settle();
  assert.equal(typeof releaseOffPost, "function");

  // Tab A leaves the page; Tab B sees v3 with pending=0 and re-enables search to v4 (enabled: true).
  f.sandbox.location.hash = "#/auto/timers";
  f.shared.stopKBGroupPoll();
  f.root.isConnected = false;
  f.server.cfg = { ...saved, enabled: true, version: 4, pending: 0 };

  // Tab A returns and loads v4 -> switch must show ON and NOT be stuck disabled from abandoned busy flag.
  f.sandbox.location.hash = "#/auto/hooks/ext/kb";
  const root2 = makeNode("section");
  root2.id = "kb-group-card";
  await f.shared.hydrateKBGroupCard(root2);
  await settle();
  assert.equal(root2.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true");
  assert.equal(root2.querySelector("#kb-group-enabled").disabled, false, "returning page is not stuck busy");

  // Release delayed v3 OFF receipt -> MUST be dropped, card stays ON and enabled!
  releaseOffPost();
  await offPromise;
  await settle();
  assert.equal(root2.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true", "old v3 receipt must not overwrite v4");
  assert.equal(root2.querySelector("#kb-group-enabled").disabled, false, "switch stays usable");

  // Case B (early): delayed v3 OFF receipt arrives AFTER returning to page but BEFORE mount 2's GET resolves with v4.
  const f2 = groupFixture({ ...saved, enabled: true, version: 2, pending: 0 });
  f2.sandbox.location = { hash: "#/auto/hooks/ext/kb" };
  let releaseOff2;
  let releaseReturnGet;
  let p2 = 0;
  let g2 = 0;
  const origApi2 = f2.shared.api;
  f2.shared.api = (path, opts) => {
    if (path === "/api/super/kb/group" && opts?.body) {
      p2++;
      if (p2 === 1) {
        const committed = origApi2(path, opts);
        return new Promise((resolve) => { releaseOff2 = () => resolve(committed); });
      }
    }
    if (path === "/api/super/kb/group" && !opts?.body) {
      g2++;
      if (g2 === 2) {
        const snap = origApi2(path, opts);
        return new Promise((resolve) => { releaseReturnGet = () => resolve(snap); });
      }
    }
    return origApi2(path, opts);
  };

  await f2.shared.hydrateKBGroupCard(f2.root);
  await settle();
  const off2 = f2.root.querySelector("#kb-group-enabled").click();
  await settle();

  f2.sandbox.location.hash = "#/auto/timers";
  f2.shared.stopKBGroupPoll();
  f2.root.isConnected = false;
  f2.server.cfg = { ...saved, enabled: true, version: 4, pending: 0 };

  f2.sandbox.location.hash = "#/auto/hooks/ext/kb";
  const root2b = makeNode("section");
  root2b.id = "kb-group-card";
  const mount2b = f2.shared.hydrateKBGroupCard(root2b);
  await settle();

  // Delayed v3 receipt arrives BEFORE mount 2's GET resolves! Must NOT flash OFF.
  releaseOff2();
  await off2;
  await settle();
  assert.equal(root2b.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true", "early stale v3 receipt must not flash OFF");

  releaseReturnGet();
  await mount2b;
  await settle();
  assert.equal(root2b.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true");
  assert.equal(root2b.querySelector("#kb-group-enabled").disabled, false);
});

test("round 3 invariant: same-version out-of-order poll drops older request and returning restarts polling", async () => {
  const f = groupFixture({ ...saved, enabled: false, version: 5, allowed: 10, blocked: 2, pending: 50 });
  f.sandbox.location = { hash: "#/auto/hooks/ext/kb" };
  let releasePoll1;
  let getCount = 0;
  const origApi = f.shared.api;
  f.shared.api = (path, opts) => {
    if (path === "/api/super/kb/group" && !opts?.body) {
      getCount++;
      if (getCount === 2) {
        const snap = { ...f.server.cfg, pending: 40 };
        return new Promise((resolve) => { releasePoll1 = () => resolve(snap); });
      }
    }
    return origApi(path, opts);
  };

  await f.shared.hydrateKBGroupCard(f.root);
  await settle();

  // Start poll 1 (will resolve late with pending: 40), then click reload/fresh GET with pending: 0 at same version 5.
  const poll1 = f.timers.at(-1)();
  await settle();
  f.server.cfg = { ...f.server.cfg, allowed: 60, blocked: 2, pending: 0 };
  // Trigger fresh GET via reload/re-entry at same version 5 -> pending: 0.
  f.sandbox.location.hash = "#/auto/timers";
  f.shared.stopKBGroupPoll();
  f.sandbox.location.hash = "#/auto/hooks/ext/kb";
  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.match(f.root.innerHTML, /待判<\/span><strong>0<\/strong>/);

  // Stale poll 1 arrives with same version 5 but older pending: 40 -> dropped by request counter.
  releasePoll1();
  await poll1;
  await settle();
  assert.match(f.root.innerHTML, /待判<\/span><strong>0<\/strong>/, "older same-version poll must not regress counts");
});

test("round 4 P1: delayed step-1 turn-off across language switch followed by step-2 503 shows OFF on rebuilt card and reloads true state", async () => {
  const f = groupFixture({ ...saved, enabled: true, version: 1, pending: 0 });
  f.sandbox.location = { hash: "#/auto/hooks/ext/kb" };
  let releaseStep1;
  let postN = 0;
  let getCount = 0;
  const origApi = f.shared.api;
  f.shared.api = (path, opts) => {
    if (path === "/api/super/kb/group" && !opts?.body) {
      getCount++;
      return origApi(path, opts);
    }
    if (path === "/api/super/kb/group" && opts?.body) {
      postN++;
      if (postN === 1) {
        return new Promise((resolve) => {
          releaseStep1 = () => resolve(origApi(path, opts));
        });
      }
      if (postN === 2) {
        return Promise.reject(Object.assign(new Error("Service Unavailable"), { status: 503, data: {} }));
      }
    }
    return origApi(path, opts);
  };

  await f.shared.hydrateKBGroupCard(f.root);
  await settle();
  assert.equal(f.root.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true");

  // Open withheld sheet while search is ON, remove 1 mention, start Save (step 1 turn-off delayed).
  await f.root.querySelector("#kb-group-open-block").click();
  const dlg = f.sheet();
  await dlg.querySelector("#kb-grp-block-list").querySelector('[data-kb-grp-rm-block="0"]').click();
  const savePromise = dlg.querySelector("#kb-grp-block-save").click();
  await settle();
  assert.equal(typeof releaseStep1, "function", "step 1 turn-off POST is delayed");

  // Switch page to English while step 1 is still pending (rebuilt card loads v1 ON).
  f.shared.stopKBGroupPoll();
  f.root.isConnected = false;
  f.i18n.setLang("en");
  const newRoot = makeNode("section");
  newRoot.id = "kb-group-card";
  await f.shared.hydrateKBGroupCard(newRoot);
  await settle();
  assert.equal(newRoot.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "true", "rebuilt card initially shows v1 ON");
  const getsBeforeRelease = getCount;

  // Release step 1 (commits v2 OFF) -> step 2 returns plain 503.
  releaseStep1();
  await savePromise;
  await settle();

  assert.equal(postN, 2, "both step 1 and step 2 ran");
  assert.equal(f.server.cfg.enabled, false, "server is OFF after step 1");
  assert.equal(dlg.open, true, "sheet stays open after step 2 503");
  assert.match(dlg.querySelector(".kb-grp-alert").textContent, /Search was turned off, but the new list was not saved/i);
  assert.equal(newRoot.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "false", "rebuilt card MUST show OFF after confirmed turn-off");
  assert.ok(getCount > getsBeforeRelease, "failed step 2 reloads authoritative state from server");

  // Closing the sheet leaves the rebuilt card showing OFF matching the server.
  await dlg.querySelector('[data-kb-grp-act="close"]').click();
  await settle();
  assert.equal(newRoot.querySelector("#kb-group-enabled").getAttribute("aria-checked"), "false", "card remains OFF after closing sheet");
});
