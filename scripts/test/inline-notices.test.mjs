import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import vm from "node:vm";

const web = new URL("../../web/", import.meta.url);
const source = name => readFileSync(new URL(name, web), "utf8");

function page(store) {
  const listeners = {};
  const ctx = vm.createContext({
    TextEncoder, Event,
    localStorage: { getItem: k => store.get(k), setItem: (k, v) => store.set(k, v), removeItem: k => store.delete(k) },
    document: { addEventListener: (name, fn) => { listeners[name] = fn; } },
    addEventListener() {},
    duomuMarkdown: { esc: String }, DuomuI18n: { t: () => "Dismiss notice" }, duomuIcons: { svg: name => name },
  });
  ctx.window = ctx;
  for (const name of ["top-alert-model.js", "xfer-sha256.js", "app-inline-notices.js"]) vm.runInContext(source(name), ctx);
  const notice = ctx.duomuInlineNotice;
  function dismiss(id, state) {
    const { button } = notice(id, state);
    assert.match(button, /class="icon-btn".*aria-label="Dismiss notice".*>x<\/button>/);
    const banner = { dispatchEvent: event => assert.equal(event.type, "noticeclose") };
    const dataset = { noticeClose: button.match(/data-notice-close="([^"]+)"/)[1], noticeState: button.match(/data-notice-state="([^"]+)"/)[1] };
    listeners.click({ target: { closest: () => ({ dataset, closest: () => banner }) }, stopPropagation() {} });
    assert.equal(banner.hidden, true);
  }
  return { notice, dismiss };
}

test("inline dismissal survives reload until escalation, replacement or observed recovery", () => {
  const store = new Map(), id = "worker-error:private-name", incident = ["warn", "private-reason"];
  const first = page(store);
  first.dismiss(id, incident);
  first.dismiss("primary:one", "down");
  first.dismiss("primary:two", "down");
  assert.doesNotMatch([...store.values()].join(""), /private-/);
  const { notice, dismiss } = page(store);
  assert.equal(notice(id, incident).hidden, true);
  assert.equal(notice(id, ["error", "private-reason"]).hidden, false);
  assert.equal(notice(id, incident).hidden, false);
  dismiss(id, incident);
  notice(id, null);
  notice.reconcile("primary", ["primary:two"]);
  const next = page(store);
  assert.equal(next.notice(id, incident).hidden, false);
  assert.equal(next.notice("primary:one", "down").hidden, false);
  assert.equal(next.notice("primary:two", "down").hidden, true);
  assert.equal(next.notice("primary:two", "new failure").hidden, false);
});

// Scan templates, including banners added after this test. The exceptions are
// a filter chip, a file placeholder, a dialog hint and a privacy description.
test("banner and notice templates register a close control", () => {
  const descriptions = new Set(["bm-entry-banner", "stale-notice", "sc-png-notice", "kb-notice"]);
  const dedicated = /data-(?:conv-out-alert-close|conv-banner-close|search-dismiss|mt-notice-close)\b/;
  for (const file of readdirSync(web).filter(name => /\.(js|html)$/.test(name))) {
    const text = source(file);
    for (const match of text.matchAll(/<(?:div|aside|section|p|header)\b[^<>]*?class="([^"]+)"[^<>]*>/g)) {
      const name = match[1].split(/[ $]/).find(c => /-(banner|notice)$/.test(c));
      if (!name || descriptions.has(name)) continue;
      const fragment = text.slice(match.index).split(/<\/(?:div|aside|section|p|header)>/)[0];
      assert.ok(match[0].includes("data-inline-notice") || dedicated.test(fragment), file + " " + name);
    }
  }
  for (const [file, marker] of [
    ["app-core.js", "update-reload"], ["workbench-today-brief.js", "wb-brief-foot$"],
    ["stats.js", "tu-coverage-warn"], ["ext-msg-triggers-view.js", "mt-warn-box"],
    ["app-handover-preview.js", "handover-stale"], ["app-prompt-buttons.js", "pb-preview-warn"],
    ["workbench-views.js", "wb-ext-status wb-module-notice\""],
  ]) {
    const templates = source(file).split('class="' + marker).slice(1);
    assert.ok(templates.length, marker);
    for (const template of templates) {
      const body = template.split(/<\/div>`|<\/p>\s*<div class="handover-brief-body"|`;/, 1)[0];
      assert.match(body, /\.button\b|data-wb-brief-dismiss/, marker);
    }
  }
});
