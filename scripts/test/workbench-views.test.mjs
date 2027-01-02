import { readAppSource } from "./app-source.cjs";
// web/workbench.js: how the workbench orders its groups and modules, and
// names new ones. node --test scripts/test/*.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";


function loadViews(ctx) {
  ctx.window.addEventListener ||= () => {};
  ctx.document.addEventListener ||= () => {};
  for (const file of ["time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js"]) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx);
  }
}

test("wb-edit close and cancel buttons have type=button and error banner is outside sheet-body", () => {
  const html = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  const dlg = html.slice(html.indexOf('id="wb-edit"'), html.indexOf("</dialog>", html.indexOf('id="wb-edit"')));
  // Every button before the submit save button must be type="button" so Enter submits save.
  const buttons = [...dlg.matchAll(/<button\b[^>]*>/g)].map((m) => m[0]);
  const submitButtons = buttons.filter((b) => !/type="button"/.test(b));
  assert.equal(submitButtons.length, 1);
  assert.match(submitButtons[0], /value="save"/);
  // Error element sits after .sheet-body closes, directly above .sheet-foot.
  assert.ok(dlg.indexOf('id="wb-edit-error"') > dlg.lastIndexOf("</div>", dlg.indexOf('id="wb-edit-error"')));
  assert.ok(dlg.indexOf('id="wb-edit-error"') < dlg.indexOf('<footer class="sheet-foot"'));
});

test("a palette action only executes after confirmation and announces the result immediately", async () => {
  const deferred = () => {
    let resolve;
    const promise = new Promise((done) => { resolve = done; });
    return { promise, resolve };
  };
  let opened = deferred();
  const dialog = {
    open: false,
    querySelector() { return {}; },
    showModal() { this.open = true; opened.resolve(); },
    addEventListener(type, handler) { this["on" + type] = handler; },
    close(value = "") { this.returnValue = value; this.open = false; this.onclose(); },
  };
  const message = { hidden: true };
  const actionButton = { dataset: { wbAction: "update" }, setAttribute() {}, removeAttribute() {}, focus() {} };
  const main = {
    innerHTML: "",
    contains: () => false,
    querySelector: () => message,
    querySelectorAll: () => [{ ...actionButton, disabled: true }, actionButton],
  };
  const viewCtx = {
    window: {}, document: { querySelector: () => dialog }, AbortController,
    setInterval: () => 0, clearInterval() {},
  };
  loadViews(viewCtx);

  const renders = [], operations = [];
  const views = viewCtx.window.duomuWorkbenchViews.mount({
    esc: (x) => String(x ?? ""),
    api(path, opt) {
      assert.match(path, /^\/api\/wb\/example%3Apanel\//);
      if (path.endsWith("/prepare")) {
        operations.push(opt.body.action);
        return Promise.resolve({ title: "Confirm", detail: "Sample", ticket: "operation" });
      }
      if (path.endsWith("/execute")) {
        operations.push(opt.body.ticket);
        return Promise.resolve({ message: "Confirmed" });
      }
      const response = deferred();
      renders.push({ ...response, signal: opt.signal });
      return response.promise;
    },
  });
  const show = (status) => ({ state: "ready", view: { status, sections: [{ rows: [
    { label: "重复的停用行", action: { id: "update", label: "切换", disabled: true } },
    { label: "示例设备", action: { id: "update", label: "切换" } },
    { label: "暂不可用", action: { id: "skip", label: "切换", disabled: true } },
  ] }] } });
  try {
    views.showExtension({ id: "example:panel", title: "模块" }, main);
    assert.equal(views.paletteActions().length, 0);
    renders[0].resolve(show("Initial"));
    await new Promise(setImmediate);
    const old = views.reload();
    assert.equal(renders.length, 2);

    assert.equal(JSON.stringify(views.paletteActions()), JSON.stringify([{ id: "update", title: "切换 · 示例设备", module: "模块" }]));
    assert.equal(views.paletteAction("skip"), undefined);
    const cancelled = views.paletteAction("update");
    await opened.promise;
    assert.deepEqual(operations, ["update"], "selection only prepares the operation");
    dialog.close();
    await cancelled;
    assert.deepEqual(operations, ["update"], "closing the confirmation never executes the operation");
    assert.equal(renders[1].signal.aborted, false);

    opened = deferred();
    const execution = views.paletteAction("update");
    await opened.promise;
    assert.deepEqual(operations, ["update", "update"]);
    dialog.close("ok");
    await new Promise(setImmediate);
    assert.deepEqual(operations, ["update", "update", "operation"]);
    assert.equal(message.textContent, "Confirmed");
    assert.equal(message.hidden, false);
    assert.equal(renders[1].signal.aborted, true);
    assert.equal(renders.length, 3);

    renders[2].resolve(show("Fresh"));
    await execution;
    renders[1].resolve(show("Stale"));
    await old;
    assert.match(main.innerHTML, /Confirmed/);
    assert.match(main.innerHTML, /Fresh/);
    assert.doesNotMatch(main.innerHTML, /Stale/);

    const pending = views.reload();
    assert.equal(message.textContent, "");
    assert.equal(message.hidden, true);
    const manual = views.reload();
    assert.equal(renders[3].signal.aborted, true);
    renders[4].resolve(show("Manually refreshed"));
    await manual;
    renders[3].resolve(show("Superseded"));
    await pending;
    assert.match(main.innerHTML, /Manually refreshed/);
    assert.doesNotMatch(main.innerHTML, /Confirmed|Superseded/);
  } finally {
    views.hideExtension();
  }
});

test("extension view consumes one prefetch and only reuses fresh, non-sensitive content", async () => {
  let now = 5000, requestCount = 0;
  const viewCtx = {
    window: {}, document: { querySelector: () => ({}) }, AbortController,
    Date: { now: () => now }, setInterval: () => 0, clearInterval() {},
  };
  loadViews(viewCtx);
  const main = { innerHTML: "", contains: () => false };
  const views = viewCtx.window.duomuWorkbenchViews.mount({
    esc: (x) => String(x ?? ""),
    async api() {
      requestCount++;
      return { state: "ready", view: { sections: [{ title: "Retained view" }] } };
    },
  });
  const module = { id: "sample" };
  const prefetch = views.prefetch(module.id);
  assert.equal(requestCount, 1);
  views.showExtension(module, main, prefetch);
  assert.match(main.innerHTML, /data-state="loading"[\s\S]*正在读取/);
  await new Promise(setImmediate);
  assert.equal(requestCount, 1);
  assert.match(main.innerHTML, /data-state="ready"/);
  assert.match(main.innerHTML, /Retained view/);
  views.hideExtension();

  views.showExtension(module, main);
  assert.match(main.innerHTML, /Retained view/);
  views.hideExtension();
  now += 30_001;
  views.showExtension(module, main);
  assert.doesNotMatch(main.innerHTML, /Retained view/);
  views.hideExtension();

  views.showExtension({ ...module, sensitive: true }, main);
  await new Promise(setImmediate);
  assert.match(main.innerHTML, /Retained view/);
  views.hideExtension();
  views.showExtension(module, main);
  assert.doesNotMatch(main.innerHTML, /Retained view/);
  views.hideExtension();
});

test("extension trend refreshes reuse the default two-digit number formatter", async () => {
  const values = [1234.567, -12.345, 0, 0.1001];
  const expected = values.map((value) => new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 }).format(value)).join(" · ");
  let constructions = 0, poll;
  const main = { innerHTML: "", contains: () => false };
  const viewCtx = {
    window: {}, document: { querySelector: () => ({}) }, AbortController,
    setInterval: (fn) => { poll = fn; },
    Intl: { DateTimeFormat: Intl.DateTimeFormat, NumberFormat: class extends Intl.NumberFormat {
      constructor(...args) { super(...args); constructions++; }
    } },
  };
  loadViews(viewCtx);
  const views = viewCtx.window.duomuWorkbenchViews.mount({
    esc: (value) => String(value ?? ""),
    async api() { return { state: "ready", view: { sections: [{ rows: [{ trend: values }] }] } }; },
  });

  views.showExtension({ id: "example:panel" }, main);
  await new Promise(setImmediate);
  const first = main.innerHTML;
  assert.equal(first.match(/<summary>最近变化<\/summary><p>([^<]+)<\/p>/)?.[1], expected);
  poll();
  await new Promise(setImmediate);
  assert.equal(main.innerHTML, first);
  assert.equal(constructions, 1);
});

test("extension view localizes undated missing daily_electricity values and keeps other rows verbatim", async () => {
  const main = { innerHTML: "", contains: () => false };
  const viewCtx = {
    window: {}, document: { documentElement: { lang: "en", dataset: { lang: "en" } }, querySelector: () => ({}), addEventListener() {} },
    AbortController, setInterval: () => 0, clearInterval() {},
  };
  viewCtx.globalThis = viewCtx.window;
  for (const file of ["i18n.js", "i18n-core.js", "i18n-workbench.js"]) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), viewCtx);
  }
  viewCtx.window.DuomuI18n.setLang("en");
  loadViews(viewCtx);
  const views = viewCtx.window.duomuWorkbenchViews.mount({
    esc: (x) => String(x ?? ""),
    async api() {
      return {
        state: "ready",
        view: { sections: [{ rows: [
          { kind: "metric", reading: "daily_electricity", label: "Daily power", value: "unavailable" },
          { kind: "metric", label: "Weather", value: "Cloudy" },
        ] }] },
      };
    },
  });
  try {
    views.showExtension({ id: "example:panel" }, main);
    await new Promise(setImmediate);
    assert.match(main.innerHTML, /No data yet/);
    assert.match(main.innerHTML, /Weather[\s\S]*Cloudy/);
    assert.doesNotMatch(main.innerHTML, /unavailable/);
  } finally {
    views.hideExtension();
  }
});

test("an anonymous embed probe is diagnostic and cannot permanently hide a signed-in iframe", async () => {
  const listeners = {}, frameListeners = {};
  const details = {}, show = { hidden: true, hasAttribute: () => false };
  const loading = {};
  const exit = { hidden: true, focus() {} };
  const classes = new Set();
  let pressed = "false", overlay, menuOpen = true;
  const fallback = { hidden: true, contains: () => false, querySelector: (selector) => selector === "p" ? details : show };
  const frame = {
    parentElement: { clientWidth: 800, clientHeight: 600 }, style: {},
    hasAttribute: (name) => name === "src" && !!frame.src,
    addEventListener: (type, listener) => { frameListeners[type] = listener; },
    focus() {},
  };
  const page = {
    isConnected: true,
    dataset: {},
    classList: { contains: (name) => classes.has(name), toggle: (name, on) => on ? classes.add(name) : classes.delete(name) },
    querySelector: (selector) => ({ iframe: frame, ".wb-frame-loading": loading, ".wb-frame-fallback": fallback, ".wb-frame-exit": exit })[selector] || {},
    addEventListener: (type, listener) => { listeners[type] = listener; },
  };
  let timeout, probes = 0;
  const viewCtx = {
    window: {}, document: { querySelector: () => ({}), addEventListener() {}, removeEventListener() {} },
    URL, AbortController, location: { protocol: "https:" },
    ResizeObserver: class { observe() {} disconnect() {} },
    setTimeout(fn, ms) { assert.equal(ms, 12000); timeout = fn; },
    clearTimeout() { timeout = undefined; },
  };
  loadViews(viewCtx);
  const views = viewCtx.window.duomuWorkbenchViews.mount({
    async api(path) {
      probes++;
      assert.equal(path, "/api/wb/probe");
      return { embed: "tab", reason: "X-Frame-Options: DENY" };
    },
  });
  const url = "https://example.test/signed-in";
  const mounted = views.mountFrame({ querySelector: () => page }, { url }, null, {
    fitButton: () => ({ setAttribute: (_, value) => { pressed = value; } }),
    menuButton: () => ({
      focus() {},
      getAttribute: () => String(menuOpen),
      click: () => { menuOpen = false; },
    }),
    trackOverlay(key, show, hide) {
      assert.equal(menuOpen, false);
      overlay = { key, show, hide };
    },
    untrackOverlay() { overlay = null; },
  });
  const click = (button) => listeners.click({ target: { closest: () => button } });
  try {
    assert.equal(page.dataset.state, "loading");
    assert.equal(loading.hidden, false);
    assert.equal(frame.inert, true);
    frameListeners.load();
    await new Promise(setImmediate);
    assert.equal(probes, 0, "ordinary navigation never probes the unsigned site");
    assert.equal(timeout, undefined);
    assert.equal(frame.hidden, false);
    assert.equal(frame.inert, false);
    assert.equal(loading.hidden, true);
    assert.equal(page.dataset.state, "ready");

    mounted.fit();
    assert.equal(pressed, "true");
    assert.equal(frame.style.width, "960px");
    mounted.fullscreen();
    assert.equal(exit.hidden, false);
    assert.equal(overlay.key, page);
    overlay.hide();
    assert.equal(exit.hidden, true);
    overlay.show();
    assert.equal(exit.hidden, false);
    mounted.fullscreen();
    assert.equal(exit.hidden, true);
    assert.equal(overlay, null);

    mounted.help();
    await new Promise(setImmediate);
    assert.match(details.textContent, /^这个网站不允许在工作台里打开，请在新标签打开$/);
    assert.equal(probes, 1);
    assert.equal(page.dataset.state, "error");
    frameListeners.load();
    assert.equal(page.dataset.state, "error", "ambiguous load events leave a visible diagnosis alone");
    assert.equal(show.hidden, false);
    click(show);
    assert.equal(frame.src, url);
    assert.equal(frame.hidden, false);
    assert.equal(fallback.hidden, true);
    assert.equal(page.dataset.state, "ready");

    await mounted.reload();
    assert.equal(probes, 1, "retry does not probe either until there is a reason to diagnose");
    await timeout();
    assert.equal(probes, 2);
    assert.equal(show.hidden, false);
    assert.equal(page.dataset.state, "error");
  } finally {
    mounted.close();
  }
});
