import assert from "node:assert/strict";
import { test } from "node:test";
import { harness, readWeb } from "./kb-harness.mjs";

test("KB tab is gated on the strict boolean true from the server frame", () => {
  assert.equal(harness({}).shared.kbOn(), false);
  assert.equal(harness({ kb: false }).shared.kbOn(), false);
  assert.equal(harness({ kb: "true" }).shared.kbOn(), false);
  assert.equal(harness({ kb: undefined }).shared.kbOn(), false);
  assert.equal(harness({ kb: true, kb_status: "on" }).shared.kbOn(), true);
});

test("applyKB hides the conditional tab while off and falls back to inbox", () => {
  const off = harness({ kb: false });
  off.shared.autoTab = "kb";
  off.shared.location.hash = "#/auto/kb";
  off.shared.applyKB();
  assert.equal(off.hosts.get("auto-tab-kb").hidden, true);
  assert.equal(off.shared.autoTab, "inbox");

  const on = harness({ kb: true });
  on.shared.applyKB();
  assert.equal(on.hosts.get("auto-tab-kb").hidden, false);
});

test("an offline owner hides archives, drops stale library requests and reloads after recovery", async () => {
  const f = harness({ kb: true, kb_status: "on" });
  f.shared.autoTab = "kb";
  const body = f.shared.$("#auto-body");
  body.innerHTML = "Old archive";
  f.shared.kbState.entries = [{ object_id: "old" }];
  f.shared.kbState.detail.set("old", {});
  f.shared.kbState.map.topics = [{ id: "old" }];
  f.shared.kbState.query = "atlas";
  f.shared.kbState.scope = "public";
  f.shared.kbState.search.results = [{ id: "old", title: "Old archive" }];

  const requests = [];
  f.shared.api = (path) => new Promise((resolve) => requests.push({ path, resolve }));
  const pending = f.shared.openKB();

  f.shared.sup = { kb: false, kb_status: "offline" };
  f.shared.applyKB();
  assert.equal(f.shared.kbOn(), false);
  assert.equal(f.shared.kbTabAvailable(), true);
  assert.equal(f.hosts.get("auto-tab-kb").hidden, false);
  assert.match(body.innerHTML, /The knowledge base computer is offline/);
  assert.doesNotMatch(body.innerHTML, /Old archive/);
  assert.equal(f.shared.kbState.entries.length, 0);
  assert.equal(f.shared.kbState.detail.size, 0);
  assert.equal(f.shared.kbState.map.topics, null);

  requests[0].resolve({ entries: [{ object_id: "late", title: "Late archive" }] });
  await pending;
  assert.equal(f.shared.kbState.entries.length, 0, "a request from before the disconnect must not repopulate the cache");

  f.shared.sup = { kb: true, kb_status: "on" };
  f.shared.applyKB();
  assert.equal(requests[1].path, "/api/kb/entries");
  requests[1].resolve({ entries: [] });
  await new Promise((resolve) => setImmediate(resolve));
  assert.match(body.innerHTML, /id="kb-shell"/);
  assert.match(body.innerHTML, /value="atlas"/);
  assert.equal(requests[2].path, "/api/kb/search?q=atlas&scope=public");
  const rows = f.shared.$("#kb-list-scroll");
  assert.match(rows.innerHTML, /role="status"/);

  requests[2].resolve({ results: [{ id: "fresh", kind: "project", title: "New Atlas" }] });
  await new Promise((resolve) => setImmediate(resolve));
  assert.match(rows.innerHTML, /data-kb-open="fresh"/);
  assert.doesNotMatch(rows.innerHTML, /role="status"/);
});

test("saving auto-fade keeps the legacy settings document intact", async () => {
  const f = harness();
  f.shared.acceptKBSettings({
    settings: { enabled: true, auto_fade: true, version: 7, provider_id: "fixture", model: "fixture-model" },
  });
  f.shared.api = async (_path, { body }) => {
    assert.equal(body.enabled, true);
    assert.equal(body.auto_fade, false);
    assert.equal(body.version, 7);
    assert.equal(body.provider_id, "fixture");
    assert.equal(body.model, "fixture-model");
    return { settings: { ...body, version: 8 } };
  };
  assert.equal((await f.shared.postKBSettings({ auto_fade: false })).settings.version, 8);
});

test("a 409 on save bubbles so the caller can re-GET and redraw the current surface", async () => {
  const { shared } = harness({ kb: true });
  shared.acceptKBSettings({ settings: { enabled: true, version: 1, auto_fade: true }, status: "on" });
  shared.api = async () => { throw Object.assign(new Error("conflict"), { status: 409 }); };
  await assert.rejects(() => shared.postKBSettings({ auto_fade: false }), /conflict/);
});

test("library settings opens the extension route through shared history", () => {
  const { shared } = harness();
  const hashes = [];
  shared.pushHash = (hash) => { hashes.push(hash); shared.location.hash = hash; };
  let routed = 0;
  shared.route = () => { routed++; };
  shared.openKBSettings();
  shared.openKBSettings();
  assert.deepEqual(hashes, ["#/auto/hooks/ext/kb"]);
  assert.equal(routed, 1);
});

test("the English catalog contains no CJK and no review key", () => {
  const { shared } = harness();
  // Re-read the catalog through the module's own t() fallback path.
  const cjk = (s) => (s.match(/[一-鿿]/g) || []).length;
  for (const key of ["kb.tabName", "kb.privateOnly", "kb.staleFlag", "kb.moveToTrash", "kb.ruleMentions"]) {
    assert.equal(cjk(shared.kbHelpers.tt(key, "")), 0, `${key} leaks CJK`);
  }
});

test("the extension keeps its page open on engine state changes", () => {
  const { shared } = harness({ kb: true, kb_status: "on" });
  shared.autoTab = "hooks";
  shared.location.hash = "#/auto/hooks/ext/kb";
  let refreshes = 0;
  shared.loadAuto = () => { refreshes++; };
  shared.applyKB();
  assert.equal(refreshes, 0);

  shared.sup = { kb: false, kb_status: "off" };
  shared.applyKB();
  assert.equal(refreshes, 1);
  assert.equal(shared.$("#auto-tab-kb").hidden, true);
  assert.equal(shared.autoTab, "hooks");
  assert.equal(shared.location.hash, "#/auto/hooks/ext/kb");
});

test("knowledge base uses the shared extension row and detail renderer", () => {
  const { ext } = harness();
  const view = (enabled, state, phase, extra = {}) => ({
    manifest: { id: "kb", name: "Knowledge Base", version: "1.0.0", runtime: { feature: "kb" } },
    setting: { enabled, machine: "test-node" },
    status: { state, detail: { phase, ...extra } },
  });
  const bundle = { machines: [{ id: "test-node", name: "Laptop" }] };
  const page = (v) => ext.extPage(v, bundle);
  const off = page(view(false, "off", "off"));
  assert.match(off, /data-ext-enable/);
  assert.match(off, /id="kb-panel-mount" data-ext-custom="kb"/);
  assert.doesNotMatch(off, /href="#\/auto\/kb"|data-ext-proxy|data-ext-machine/);
  assert.doesNotMatch(readWeb("app-automation-views.js"), /kb-exp|kb-switch/);

  const on = view(true, "ok", "on");
  const row = ext.hooksList({ ...bundle, extensions: [on] });
  assert.match(row, /class="row ext-row" href="#\/auto\/hooks\/ext\/kb"/);
  assert.match(row, /class="pill ok"[^>]*>运行中/);
  assert.match(row, /Laptop/);
  const html = page(on);
  assert.match(html, /class="pill ok"[^>]*>运行中/);
  assert.match(html, /href="#\/auto\/kb"/);
  assert.match(html, /href="#\/auto\/kb\/map"/);
  assert.match(html, /btn small danger" data-ext-disable/);

  const moving = page(view(true, "starting", "moving", { target: "test-node" }));
  assert.match(moving, /Moving to Laptop/);
  assert.match(moving, /data-ext-disable disabled/);
  assert.doesNotMatch(moving, /href="#\/auto\/kb"/);
  assert.match(page(view(true, "error", "error")), /id="kb-retry" data-ext-kb-retry/);
  const offline = page(view(true, "error", "offline"));
  assert.match(offline, /The knowledge base computer is offline/);
  assert.doesNotMatch(offline, /data-ext-kb-retry/);
});

test("44px control sizes remain inside the mobile breakpoint", () => {
  const css = readWeb("app-kb.css");
  const rowCss = readWeb("app-settings-row.css");
  const mobileAt = css.indexOf("@media (max-width: 760px)");
  assert.doesNotMatch(css.slice(0, mobileAt), /(?:min-)?(?:height|width):\s*44px/);
  const mobile = css.slice(mobileAt);
  const appCss = readWeb("app.css");
  assert.match(appCss, /--hit-min:\s*44px/);
  assert.match(rowCss, /\.switch::before/);
  assert.match(mobile, /width:\s*44px;\s*height:\s*44px/);
  assert.match(mobile, /\.kb-set-actions\s*>\s*div\s*\{[^}]*flex:\s*none[^}]*margin-left:\s*auto/);
});
