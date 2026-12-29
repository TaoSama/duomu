// The phone's Tasks tab with hundreds of tasks: a change redraws only its own
// rows and gives the same page as a full redraw, a parked page is current when
// it comes back, and signing out leaves nothing behind.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const TASKS = 240, PROJECTS = 8;

// Serves a large made-up task list in place of the demo's few tasks, counts
// the reads, and announces changes over the event stream like the hub does.
async function openLargeTasks(t) {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-tasks")?.hasAttribute("data-parked"));
  await page.evaluate(({ tasks, projects }) => {
    const at = (i) => new Date(Date.UTC(2026, 0, 1) - i * 60e3).toISOString();
    const make = (i) => ({
      file: { name: `tasks/sample-${i}.md`, text: `# sample-${i} · Sample task ${i}\n下一步：step 0`, projects: [{ id: "p" + (i % projects), name: "project-" + (i % projects) }] },
      followup: { status: "review", detail: "detail " + i, created_at: at(i), version: 1 },
    });
    const T = window.__tasks = { rows: Array.from({ length: tasks }, (_, i) => make(i)), make, reads: 0, version: 0 };
    const real = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(String(input?.url || input), location.href);
      if (T.signedOut && url.pathname.startsWith("/api/")) return new Response('{"error":"unauthorized"}', { status: 401, headers: { "Content-Type": "application/json" } });
      if (url.pathname === "/api/super/memory" && url.searchParams.get("area") === "tasks") {
        T.reads++;
        return new Response(JSON.stringify({
          files: T.rows.map((r) => r.file), followup: Object.fromEntries(T.rows.map((r) => [r.file.name, r.followup])), followup_deliveries: {}, timezone: "UTC",
        }), { headers: { "Content-Type": "application/json" } });
      }
      return real(input, init);
    };
    T.changed = () => window.__testEventsES.emit("tasks-version", "v" + ++T.version);
    T.changed(); // the first version only sets the mark
    T.changed();
  }, { tasks: TASKS, projects: PROJECTS });
  return page;
}
const tap = (page, tab) => page.locator(`#mob-tabbar [data-mob-tab="${tab}"]`).tap();
const frame = (page) => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => setTimeout(done, 0))));
async function openActive(page) {
  await tap(page, "tasks");
  await page.locator("#tp-tab-active").tap();
  await page.waitForFunction((n) => document.querySelector("#tp-tab-active").textContent.includes(String(n)) && document.querySelector('[data-task^="tasks/sample-"]'), TASKS);
  await page.waitForTimeout(300);
}
const pageState = (page) => page.evaluate(() => {
  const panel = document.getElementById("task-panel");
  return {
    tab: panel.querySelector('[data-task-tab][aria-selected="true"]')?.dataset.taskTab,
    folded: [...panel.querySelectorAll('[data-task-group][aria-expanded="false"]')].map((el) => el.dataset.taskGroup),
    scrollTop: Math.round(panel.scrollTop),
    first: [...panel.querySelectorAll(".tp-item")].find((el) => el.getBoundingClientRect().bottom > panel.querySelector(".tp-header").getBoundingClientRect().bottom)?.dataset.task,
  };
});
// Elements added to the list while fn runs, by kind.
async function addedDuring(page, fn) {
  await page.evaluate(() => {
    window.__added = { rows: 0, groups: 0 };
    window.__mo = new MutationObserver((list) => {
      for (const node of list.flatMap((m) => [...m.addedNodes])) {
        if (node.matches?.(".tp-item")) window.__added.rows++;
        if (node.matches?.(".tp-group")) window.__added.groups++;
      }
    });
    window.__mo.observe(document.getElementById("task-panel"), { childList: true, subtree: true });
  });
  await fn();
  return page.evaluate(() => { window.__mo.disconnect(); return window.__added; });
}

test("a long list draws the rows near the reader and adds the rest while scrolling", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  const rows = () => page.locator("#task-panel .tp-item").count();
  const near = await rows();
  assert.ok(near >= 12 && near < TASKS / 2, `rows drawn before scrolling: ${near}`);
  await page.waitForTimeout(500);
  assert.equal(await rows(), near, "an idle page draws no further rows");
  for (let i = 0; i < 60 && (await rows()) < TASKS; i++) {
    await page.evaluate(() => { const p = document.getElementById("task-panel"); p.scrollTop = p.scrollHeight; });
    await page.waitForTimeout(60);
  }
  assert.equal(await rows(), TASKS);
  await page.locator('#task-panel .tp-more[data-task-memory=""]').waitFor({ state: "visible" });
});

test("a changed task replaces one row; folding touches one group; an unchanged frame touches nothing", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  const target = await page.locator("#task-panel .tp-item").first().getAttribute("data-task");
  const changed = await addedDuring(page, async () => {
    await page.evaluate((name) => {
      const row = window.__tasks.rows.find((r) => r.file.name === name);
      row.file = { ...row.file, text: row.file.text.replace("step 0", "step changed") };
      window.__tasks.changed();
    }, target);
    await page.locator(`[data-task="${target}"]`).getByText("step changed").waitFor();
  });
  assert.deepEqual(changed, { rows: 1, groups: 0 });

  const idle = await addedDuring(page, async () => {
    await page.evaluate(() => { for (let i = 0; i < 5; i++) window.__testEventsES.emit("super", {}); });
    await frame(page);
  });
  assert.deepEqual(idle, { rows: 0, groups: 0 });

  const group = page.locator("[data-task-group]").first();
  const fold = await addedDuring(page, async () => { await group.tap(); await frame(page); });
  assert.equal(await group.getAttribute("aria-expanded"), "false");
  assert.equal(await page.evaluate(() => document.activeElement?.dataset.taskGroup), await group.getAttribute("data-task-group"));
  // Later groups move up into the drawn part of the list; none is drawn twice.
  assert.ok(fold.rows <= TASKS / PROJECTS * 2 && fold.groups <= 2, JSON.stringify(fold));
});

test("after random changes the updated page equals a full redraw", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  const different = await page.evaluate(async ({ projects }) => {
    let seed = 20261229;
    const rand = (n) => { seed = (seed * 1103515245 + 12345) % 2147483648; return seed % n; };
    const T = window.__tasks, wait = (ms) => new Promise((r) => setTimeout(r, ms));
    const list = () => document.getElementById("tp-content");
    // Clock readouts tick on their own between the two snapshots.
    const html = () => { const c = list().cloneNode(true); for (const el of c.querySelectorAll("time[data-timer-since]")) el.textContent = ""; return c.innerHTML; };
    const any = () => T.rows[rand(T.rows.length)];
    const ops = {
      text() { const r = any(); r.file = { ...r.file, text: r.file.text + "\n- 10:00 问人 " + rand(100) }; },
      title() { const r = any(); r.file = { ...r.file, text: r.file.text.replace(/Sample task \d+/, "Sample task " + rand(1000)) }; },
      add() { T.rows.push(T.make(1000 + rand(100000))); },
      addFirst() { const r = T.make(1000 + rand(100000)); r.followup.created_at = new Date(Date.UTC(2026, 6, 1) + rand(1000)).toISOString(); T.rows.push(r); },
      remove() { T.rows.splice(rand(T.rows.length), 1); },
      project() { const r = any(), i = rand(projects + 2); r.file = { ...r.file, projects: [{ id: "p" + i, name: "project-" + i }] }; },
      manyProjects() { const r = any(); r.file = { ...r.file, projects: [{ id: "p0", name: "project-0" }, { id: "p1", name: "project-1" }] }; },
      noProject() { const r = any(); r.file = { ...r.file, projects: [] }; },
      followup() { const r = any(); r.followup = { ...r.followup, detail: "detail " + rand(1000), status: ["review", "waiting", "stalled"][rand(3)] }; },
      reorder() { const r = any(); r.followup = { ...r.followup, created_at: new Date(Date.UTC(2026, 3, 1) + rand(1e9)).toISOString() }; },
      fold() { const all = document.querySelectorAll("[data-task-group]"); all[rand(all.length)].click(); },
      emptyGroup() { const id = "p" + rand(projects); T.rows = T.rows.filter((r) => r.file.projects[0]?.id !== id); T.rows.push(T.make(rand(projects))); },
    };
    const names = Object.keys(ops), bad = [];
    for (let i = 0; i < 80; i++) {
      const done = [];
      for (let k = 0; k <= rand(3); k++) { const name = names[(i + k * 5) % names.length]; ops[name](); done.push(name); }
      T.rows = [...new Map(T.rows.map((r) => [r.file.name, r])).values()];
      const reads = T.reads;
      T.changed();
      while (T.reads === reads) await wait(5);
      await wait(60);
      const updated = html();
      list()._list = null; // forget what is drawn: the next draw writes it whole
      window.__testEventsES.emit("super", {});
      await wait(5);
      if (html() !== updated) bad.push({ i, done });
    }
    return bad;
  }, { projects: PROJECTS });
  assert.deepEqual(different, []);
});

test("coming back keeps sub-tab, folds and scroll position without drawing anything", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  await page.locator("[data-task-group]").first().tap();
  await page.evaluate(() => { document.getElementById("task-panel").scrollTop = 2600; });
  await page.waitForTimeout(400);
  const left = await pageState(page);
  assert.equal(left.tab, "active");
  assert.equal(left.folded.length, 1);
  for (const other of ["chat", "inbox", "more"]) {
    await tap(page, other);
    await page.waitForTimeout(300);
    const added = await addedDuring(page, async () => { await tap(page, "tasks"); await page.waitForTimeout(300); });
    assert.deepEqual(added, { rows: 0, groups: 0 }, `${other} -> tasks`);
    assert.deepEqual(await pageState(page), left, `${other} -> tasks`);
  }
});

test("a change while parked shows in the first frame, and a burst of changes shares one read", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  const target = await page.locator("#task-panel .tp-item").first().getAttribute("data-task");
  await tap(page, "more");
  const reads = await page.evaluate(() => window.__tasks.reads);
  await page.evaluate((name) => {
    const row = window.__tasks.rows.find((r) => r.file.name === name);
    for (let i = 1; i <= 20; i++) {
      row.file = { ...row.file, text: row.file.text.replace(/step \d+/, "step " + i) };
      window.__tasks.changed();
    }
  }, target);
  await page.waitForFunction((name) => document.querySelector(`[data-task="${name}"]`).textContent.includes("step 20"), target);
  assert.equal(await page.evaluate(() => document.getElementById("task-panel").hidden), true, "still on the other tab");
  assert.equal(await page.evaluate(() => window.__tasks.reads) - reads, 1);
  const shown = await page.evaluate((name) => new Promise((done) => {
    addEventListener("hashchange", () => requestAnimationFrame(() => done(document.querySelector(`[data-task="${name}"]`).textContent.includes("step 20"))), { once: true });
    document.querySelector('[data-mob-tab="tasks"]').click();
  }), target);
  assert.equal(shown, true);
});

test("a parked page with no changes does not work: no reads and no redraws", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  await tap(page, "more");
  await page.waitForTimeout(2500);
  const reads = await page.evaluate(() => window.__tasks.reads);
  const added = await addedDuring(page, () => page.waitForTimeout(11000));
  assert.deepEqual(added, { rows: 0, groups: 0 });
  assert.equal(await page.evaluate(() => window.__tasks.reads), reads);
});

test("signing out empties the page, and the next session starts from the default view", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  await page.locator("[data-task-group]").first().tap();
  await page.evaluate(() => { document.getElementById("task-panel").scrollTop = 1500; });
  await tap(page, "more");
  await page.evaluate(() => { window.__tasks.signedOut = true; window.__tasks.changed(); });
  await page.locator("#login").waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => document.getElementById("task-panel").innerHTML), "");

  // Another account signs in without a reload and sees only its own tasks.
  await page.evaluate(() => {
    const T = window.__tasks;
    T.signedOut = false;
    T.rows = [T.make(9001)];
  });
  await page.locator("#login-token").fill("another-session-token");
  await page.locator("#login-form").evaluate((form) => form.requestSubmit());
  await page.locator("#app").waitFor({ state: "visible" });
  await tap(page, "chat");
  await tap(page, "tasks");
  await page.waitForTimeout(500);
  const state = await pageState(page);
  assert.equal(state.tab, "topics");
  assert.equal(state.scrollTop, 0);
  await page.locator("#tp-tab-active").tap();
  await page.locator('[data-task="tasks/sample-9001.md"]').waitFor();
  assert.deepEqual((await pageState(page)).folded, []);
  assert.equal(await page.locator("#task-panel .tp-item").count(), 1);
});

test("the chat's task popover closes before the page opens, and does not lend it its sub-tab", async (t) => {
  const page = await openLargeTasks(t);
  await tap(page, "chat");
  await page.evaluate(() => document.getElementById("task-btn").click());
  await page.waitForFunction(() => !document.getElementById("task-panel").hidden);
  await page.evaluate(() => document.getElementById("tp-tab-done").click());
  await page.evaluate(() => { location.hash = "#/tasks"; });
  await page.locator("#v-tasks #task-panel").waitFor({ state: "visible" });
  assert.equal((await pageState(page)).tab, "topics");
});

test("a worker's live status, sent only with the pane state, reaches the parked row", async (t) => {
  const page = await openLargeTasks(t);
  const worker = await page.evaluate(async () => {
    const [state, sup] = await Promise.all(["/api/state", "/api/super"].map(async (url) => (await fetch(url)).json()));
    window.__state = state;
    const w = sup.workers.find((x) => !x.ended && state.agents.some((a) => a.name === x.name && (!x.pane_id || a.pane_id === x.pane_id)));
    const row = window.__tasks.rows[0];
    row.followup = { ...row.followup, worker: w.name, worker_created: w.created_at };
    row.file = { ...row.file, text: row.file.text + `\n- 10:00 ${w.name}` };
    window.__setStatus = (status) => window.__testEventsES.emit("state", { ...state, agents: state.agents.map((a) => a.name === w.name ? { ...a, status } : a) });
    window.__setStatus("working");
    window.__tasks.changed();
    return w.name;
  });
  await openActive(page);
  const row = page.locator('[data-task="tasks/sample-0.md"]');
  await row.getByText(worker).first().waitFor({ state: "attached" });
  await tap(page, "more");
  await page.waitForTimeout(2500);
  const reads = await page.evaluate(() => window.__tasks.reads);
  // Three changes in a row: the ten-second redraw alone could only cover one.
  for (const status of ["blocked", "working", "blocked"]) {
    const before = await row.evaluate((el) => el.outerHTML);
    await page.evaluate((s) => window.__setStatus(s), status);
    await page.waitForFunction((html) => document.querySelector('[data-task="tasks/sample-0.md"]').outerHTML !== html, before, { timeout: 3500 });
  }
  assert.equal(await page.evaluate(() => document.getElementById("task-panel").hidden), true);
  assert.equal(await page.evaluate(() => window.__tasks.reads), reads, "no request needed");
});

test("a new count is written into the tab row in place, on every sub-tab", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  for (const [i, tab] of ["topics", "active", "done"].entries()) {
    await page.locator("#tp-tab-" + tab).tap();
    await page.waitForTimeout(200);
    await page.evaluate(() => { window.__tab = document.getElementById("tp-tab-active"); window.__tasks.rows.push(window.__tasks.make(5000 + window.__tasks.rows.length)); window.__tasks.changed(); });
    await page.waitForFunction((n) => document.getElementById("tp-tab-active").textContent.includes(String(n)), TASKS + i + 1);
    assert.equal(await page.evaluate(() => window.__tab === document.getElementById("tp-tab-active")), true, `${tab}: tab row not rebuilt`);
    assert.equal((await pageState(page)).tab, tab);
  }
});

test("task files changed again soon after a read are read before the tap, not after it", async (t) => {
  const page = await openLargeTasks(t);
  await openActive(page);
  const target = await page.locator("#task-panel .tp-item").first().getAttribute("data-task");
  await tap(page, "more");
  for (const step of [31, 32]) {
    await page.evaluate(([name, n]) => {
      const row = window.__tasks.rows.find((r) => r.file.name === name);
      row.file = { ...row.file, text: row.file.text.replace(/step \d+/, "step " + n) };
      window.__tasks.changed();
    }, [target, step]);
    await page.waitForTimeout(2300);
  }
  const shown = await page.evaluate((name) => new Promise((done) => {
    addEventListener("hashchange", () => requestAnimationFrame(() => done(document.querySelector(`[data-task="${name}"]`).textContent.includes("step 32"))), { once: true });
    document.querySelector('[data-mob-tab="tasks"]').click();
  }), target);
  assert.equal(shown, true);
});
