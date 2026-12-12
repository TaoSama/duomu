import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import test from "node:test";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  function openAuto(");
const end = app.indexOf("  async function loadAuto(", start);
assert.ok(start >= 0 && end > start);

function fixture(tab, { workbench = false } = {}) {
  const body = { innerHTML: "", _memSig: "" };
  const autoData = {};
  const autoErr = {};
  const draws = [];
  let pendingLoad;
  let pendingIcon;
  let icons = 0;
  let loads = 0;
  const finishedLoading = new Promise((resolve) => { pendingLoad = resolve; });
  const finishedIcons = new Promise((resolve) => { pendingIcon = resolve; });
  const source = workbench || tab === "inbox" ? "inbox" : "triggers";
  const runtime = {
    window: {},
    $: () => body, view: workbench ? "wb" : "auto", autoTab: tab, eventsSub: "events", autoData, autoErr, current: null,
    inboxLink: () => null, hooksSub: () => "", memEditing: false, botWizard: null,
    activityLogsOpen() {}, activityLogsLoad() {},
    shownAutoTab: () => workbench ? "inbox" : runtime.autoTab,
    workbenchInbox: () => workbench,
    inboxOpen: () => workbench || (runtime.view === "auto" && runtime.autoTab === "inbox"),
    syncInboxChrome() {}, markTab() {},
    // Present but inert: openAuto prefers the KB highlight override when the
    // real module is loaded, and falls back to autoTab in this snippet harness.
    kbTabHighlight: undefined,
    loadAuto() { loads++; return finishedLoading; },
    autoSources: () => [source], AUTO_API: { inbox: "inbox", events: "triggers" },
    drawAuto: (r) => draws.push(r),
    fetchAuto() { icons++; return finishedIcons; },
    autoTimer: null, clearInterval() {}, setInterval() {},
  };
  const open = vm.runInNewContext(app.slice(start, end) + "\nopenAuto;", runtime);
  return { open, pendingLoad, pendingIcon, source, autoData, autoErr, body, draws, icons: () => icons, loads: () => loads };
}

for (const tab of ["inbox", "events"]) {
  test(`extension logo hydration preserves the ${tab} loading error`, async () => {
    const f = fixture(tab);
    f.open();
    f.body.innerHTML = "error with retry";
    f.autoErr[f.source] = "503";
    f.pendingLoad();
    await Promise.resolve();
    assert.equal(f.icons(), 0);
    assert.equal(f.body.innerHTML, "error with retry");
    assert.deepEqual(f.draws, []);
  });
}

test("an error arriving during extension logo hydration blocks redraw", async () => {
  const f = fixture("inbox");
  f.open();
  f.autoData[f.source] = { convs: [] };
  f.pendingLoad();
  await Promise.resolve();
  assert.equal(f.icons(), 1);
  f.autoErr[f.source] = "503";
  f.pendingIcon();
  await Promise.resolve();
  assert.deepEqual(f.draws, []);
});

test("events load the full extension list when the inbox already has channel logos", async () => {
  const f = fixture("events");
  f.autoData.inbox = { icon_urls: { larkx: "/api/ext/larkx/icon" } };
  f.open();
  f.autoData.triggers = { triggers: [] };
  f.pendingLoad();
  await Promise.resolve();
  assert.equal(f.icons(), 1);
  f.pendingIcon();
  await Promise.resolve();
  assert.deepEqual(f.draws, [f.autoData.triggers]);
});

test("inbox logos from its response need no extension list request", async () => {
  const f = fixture("inbox");
  f.open();
  f.autoData.inbox = { icon_urls: { larkx: "/api/ext/larkx/icon" } };
  f.pendingLoad();
  await Promise.resolve();
  assert.equal(f.icons(), 0);
});

test("standalone automation still loads inbox when workbench is disabled", () => {
  const f = fixture("inbox");
  const inbox = f.autoData.inbox = { convs: [], icon_urls: {} };
  f.open();
  assert.equal(f.loads(), 1);
  assert.deepEqual(f.draws, [inbox]);
});

test("workbench loads the inbox even when another automation tab is selected", () => {
  const f = fixture("events", { workbench: true });
  const inbox = f.autoData.inbox = { convs: [], icon_urls: {} };
  f.open();
  assert.equal(f.loads(), 1);
  assert.deepEqual(f.draws, [inbox]);
});
