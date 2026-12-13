import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

// Real-browser hit-area regression. Skipped without a CDP endpoint, matching
// the foldable layout tests. Run locally with a headless Chrome:
//   chrome --headless=new --remote-debugging-port=9331 --user-data-dir=/tmp/cdp-profile
//   COLLIE_TEST_CDP=http://127.0.0.1:9331 node --test scripts/test/leader-pin-hit-area.test.mjs
const endpoint = process.env.COLLIE_TEST_CDP;
const skip = !endpoint;

const composerCSS = readFileSync(new URL("../../web/app-composer.css", import.meta.url), "utf8");
const taskPanelCSS = readFileSync(new URL("../../web/app-task-panel.css", import.meta.url), "utf8");
const harnessHTML = `<!doctype html><meta charset="utf-8"><style>:root { --round: 1; --stroke: 1.8; } ${composerCSS} ${taskPanelCSS}</style>
<body style="margin:0">
<div class="composer" style="padding:12px;width:366px">
  <div class="pending-wrap pin-only">
    <div class="pending-bar" id="bar">
      <button type="button" class="pending-main" id="main"><span class="pending-label">已钉住</span></button>
      <button type="button" class="pending-x" id="barx" data-unpin="c1" aria-label="取消钉住"><svg viewBox="0 0 24 24"></svg></button>
    </div>
  </div>
</div>
<div class="pending-list" style="position:static">
  <div class="pending-item is-pin">
    <button type="button" class="pending-jump" id="jump1">j1</button>
    <button type="button" class="pending-x" id="listx1" data-unpin="c2" aria-label="取消钉住"><svg viewBox="0 0 24 24"></svg></button>
  </div>
  <div class="pending-item is-pin">
    <button type="button" class="pending-jump" id="jump2">j2</button>
    <button type="button" class="pending-x" id="listx2" data-unpin="c3" aria-label="取消钉住"><svg viewBox="0 0 24 24"></svg></button>
  </div>
</div>
<details class="leader-progress" data-state="running" open><summary>
  <span class="leader-head"><span class="leader-tail">
    <button type="button" class="leader-pin on" id="leaderpin" aria-pressed="true" aria-label="取消钉住"><svg viewBox="0 0 24 24"></svg></button>
  </span></span>
</summary></details>`;

const MEASURE = `(() => {
  const measure = (sel) => {
    const el = document.querySelector(sel);
    const r = el.getBoundingClientRect();
    const cx = Math.round(r.left + r.width / 2), cy = Math.round(r.top + r.height / 2);
    let left = cx, right = cx, top = cy, bottom = cy;
    // A hit on the inner svg or the ::after pseudo-element still counts as the button.
    const hit = (x, y) => { const e = document.elementFromPoint(x, y); return !!e && (e === el || el.contains(e)); };
    while (hit(left - 1, cy)) left--;
    while (hit(right + 1, cy)) right++;
    while (hit(cx, top - 1)) top--;
    while (hit(cx, bottom + 1)) bottom++;
    const inward = [];
    for (let x = right - 43; x <= right; x++) inward.push(hit(x, cy));
    return {
      width: right - left + 1, height: bottom - top + 1, right,
      inwardAllHit: inward.length === 44 && inward.every(Boolean),
    };
  };
  return { barx: measure("#barx"), listx1: measure("#listx1"), listx2: measure("#listx2"), leaderpin: measure("#leaderpin") };
})()`;

async function cdpTarget() {
  const list = await fetch(new URL("/json/list", endpoint)).then((r) => r.json());
  const page = list.find((t) => t.type === "page");
  assert.ok(page, "no page target on CDP endpoint");
  return page.webSocketDebuggerUrl;
}

function cdpSession(wsUrl) {
  const ws = new WebSocket(wsUrl);
  let seq = 0;
  const pending = new Map();
  const ready = new Promise((resolve, reject) => {
    ws.addEventListener("open", () => resolve());
    ws.addEventListener("error", reject);
  });
  ws.addEventListener("message", (event) => {
    const msg = JSON.parse(event.data);
    if (msg.id && pending.has(msg.id)) {
      const { resolve, reject } = pending.get(msg.id);
      pending.delete(msg.id);
      msg.error ? reject(new Error(JSON.stringify(msg.error))) : resolve(msg.result);
    }
  });
  const send = (method, params = {}) => ready.then(() => new Promise((resolve, reject) => {
    const id = ++seq;
    pending.set(id, { resolve, reject });
    ws.send(JSON.stringify({ id, method, params }));
  }));
  return {
    ready,
    send,
    evaluate: async (expression) => (await send("Runtime.evaluate", { expression, returnByValue: true })).result.value,
    close: () => ws.close(),
  };
}

async function render(cdp, { width, height, mobile }) {
  await cdp.send("Page.enable");
  await cdp.send("Emulation.setDeviceMetricsOverride", {
    width, height, deviceScaleFactor: 1, mobile,
  });
  if (mobile) await cdp.send("Emulation.setTouchEmulationEnabled", { enabled: true, configuration: "mobile" });
  await cdp.send("Page.navigate", { url: "data:text/html;charset=utf-8," + encodeURIComponent(harnessHTML) });
  await new Promise((r) => setTimeout(r, 300));
  // Navigation can reset emulation; re-apply and reload the emulated environment.
  await cdp.send("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 1, mobile });
  if (mobile) await cdp.send("Emulation.setTouchEmulationEnabled", { enabled: true, configuration: "mobile" });
  await new Promise((r) => setTimeout(r, 150));
  return cdp.evaluate(MEASURE);
}

test("mobile pin controls reach a 44px hit area, measured by elementFromPoint not computed style", { skip }, async () => {
  const cdp = cdpSession(await cdpTarget());
  try {
    const got = await render(cdp, { width: 390, height: 844, mobile: true });
    assert.ok(got.barx.width >= 44, `bar X hit width = ${got.barx.width}, want >= 44`);
    assert.ok(got.barx.height >= 44, `bar X hit height = ${got.barx.height}, want >= 44`);
    assert.ok(got.barx.inwardAllHit, "the 44px right-anchored band must all hit the bar X, never the outer composer");
    for (const [name, m] of [["first row", got.listx1], ["second row", got.listx2]]) {
      assert.ok(m.width >= 44, `${name} list X hit width = ${m.width}, want >= 44`);
      assert.ok(m.height >= 44, `${name} list X hit height = ${m.height}, want >= 44 (the next row must not steal its lower edge)`);
    }
    assert.ok(got.leaderpin.width >= 44, `leader pin hit width = ${got.leaderpin.width}, want >= 44`);
    assert.ok(got.leaderpin.height >= 44, `leader pin hit height = ${got.leaderpin.height}, want >= 44`);
  } finally {
    cdp.close();
  }
});

test("desktop keeps the visual 30px control with no 44px touch extension", { skip }, async () => {
  const cdp = cdpSession(await cdpTarget());
  try {
    const got = await render(cdp, { width: 1440, height: 984, mobile: false });
    assert.equal(got.barx.width, 30, `desktop bar X hit width = ${got.barx.width}, want 30`);
    assert.ok(got.listx1.width < 44, `desktop list X hit width = ${got.listx1.width}, must stay below 44`);
    assert.equal(got.leaderpin.width, 30, `desktop leader pin hit width = ${got.leaderpin.width}, want 30`);
    assert.ok(got.leaderpin.height < 44, `desktop leader pin hit height = ${got.leaderpin.height}, must stay below 44`);
  } finally {
    cdp.close();
  }
});
