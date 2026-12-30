import { test } from "node:test";
import assert from "node:assert/strict";

// Exercise the real sidebar and settings together with a larger discovery
// payload than the demo normally returns.
export async function seedProjectList(page) {
  await page.locator("#scopes-settings-body .scopes-grid").waitFor();
  await page.evaluate(() => {
    duomuApp.register(function* (shared) {
      yield;
      window.scopeApp = shared;
    });
    duomuApp.start();
    const app = window.scopeApp;
    const data = app.projectScopeData();
    const add = (name, config = null, cwd = "", note = null) => {
      data.projects.push({ key: "project:" + name, name, kind: "project", config, cwd, note, effective: {} });
    };
    add("agents", null, "", { exists: true, mode: "fts_only", size_bytes: 3800 });
    add("b3", null, "/archive/worktrees/b3");
    add("archive", { cwd: "~/archive" }, "~/archive");
    add("manual", { instructions: "Review" });
    add("reports", { strict_project_scope: false });
    add("roadmap");
    data.topics.push({ key: "topic:plans", name: "plans", kind: "topic", closed: true, config: { project: "Roadmap" } });
    data.projects.sort((a, b) => a.name.localeCompare(b.name));
    const pin = app.rowProjectKey(app.sideAllRows.find((row) => row.machine && app.projectLabelOf(row) === "shop-web"));
    app.store.set("sideProjects", { [pin]: { p: true } });
    app.sideFold["p:" + pin] = true;
    app.state.shells.push({ ...app.state.shells[0], pane_id: "sample-temp", cwd: "/tmp/scratch" });
    app.renderSessions();
    app.refreshScopeSettingsForLang();
  });
}

export function projectListCases(withDemo) {
  const selector = '#scopes-settings-body [data-scope-select^="project:"]';
  const names = (page) => page.locator(selector + " .scopes-item-name").allTextContents();
  testList("uses All order including folded pins, independent of transient filters", async (page) => {
    const expected = await page.evaluate(() => {
      const titles = [...document.querySelectorAll("#side-groups .proj:not(.lark-task-fold) > summary .gname")];
      return [...new Set(titles.map((node) => node.textContent.trim()))];
    });
    assert.equal(expected[0], "shop-web");
    await page.evaluate(() => {
      const app = window.scopeApp;
      app.sideKind = "codex";
      app.sideView = "status";
      app.sideQuery = "no match";
      app.renderSessions();
      app.refreshScopeSettingsForLang();
    });
    assert.deepEqual((await names(page)).slice(0, expected.length), expected);
  });
  testList("retains directory, instructions, explicit false and closed topic bindings after sidebar projects", async (page) => {
    assert.deepEqual((await names(page)).slice(-4), ["archive", "manual", "reports", "roadmap"]);
  });
  testList("hides note-only and stale directories without pruning topic options", async (page) => {
    assert.deepEqual((await names(page)).filter((n) => ["agents", "b3"].includes(n)), []);
    await page.locator('[data-scope-select="topic:plans"]').click();
    for (const name of ["agents", "b3"]) {
      assert.equal(await page.locator('#scopes-settings-body select[name="project"] option[value="' + name + '"]').count(), 1);
    }
  });
  testList("shares one configuration across machines and preserves drafts on language change", async (page) => {
    const row = page.locator('[data-scope-select="project:shop-web"]');
    assert.equal(await row.count(), 1);
    assert.match(await row.innerText(), /共用/);
    await row.click();
    const input = page.locator("#scope-inst-page");
    await input.fill("draft");
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    assert.match(await row.innerText(), /Shared/);
    assert.equal(await input.inputValue(), "draft");
  });
  testList("keeps temporary sessions missing from the API and refreshes without losing edits", async (page) => {
    assert.ok((await names(page)).includes("scratch"));
    await page.locator('[data-scope-select="project:scratch"]').click();
    assert.equal(await page.locator("#scopes-settings-body [data-scope-form]").getAttribute("data-scope-key"), "project:scratch");
    const editor = await page.locator("#scope-inst-page").elementHandle();
    await editor.fill("pending");
    await page.evaluate(() => {
      const app = window.scopeApp;
      app.state.shells = app.state.shells.filter((row) => row.pane_id !== "sample-temp");
      app.state.shells.push({ ...app.state.shells[0], pane_id: "late", cwd: "/tmp/late" });
      app.renderSessions();
    });
    await page.locator('[data-scope-select="project:late"]').waitFor();
    assert.equal(await editor.evaluate((node) => node.isConnected && node.value), "pending");
    await page.locator('[data-scope-select="project:late"]').click();
    assert.ok(!(await names(page)).includes("scratch"));
  });

  testList("adding a hidden project selects it without changing discovery or retaining stale rows", async (page) => {
    const input = page.locator("[data-scope-add-project] input");
    for (const name of ["agents", "new-project"]) {
      await input.fill(name);
      await input.press("Enter");
      assert.equal(await page.locator(selector + ".is-active").getAttribute("data-scope-select"), "project:" + name);
    }
    assert.ok(!(await names(page)).includes("agents"));
    assert.equal(await page.evaluate(() => window.scopeApp.projectScopeData().projects.some((p) => p.name === "new-project")), false);
  });
  testList("unchanged project order does not rebuild settings for large session updates", async (page) => {
    const result = await page.evaluate(() => {
      const app = window.scopeApp;
      const sample = app.state.shells[0];
      app.state.shells = Array.from({ length: 2000 }, (_, i) => ({
        ...sample, pane_id: "shell-" + i, cwd: "/tmp/group-" + (i % 100),
      }));
      app.renderSessions();
      const rows = [...document.querySelectorAll('[data-scope-select^="project:group-"]')];
      app.renderSessions();
      return [rows.length, rows.every((row) => row.isConnected)];
    });
    assert.deepEqual(result, [100, true]);
  });

  function testList(name, run) {
    test("project list " + name, () => withDemo({ hash: "#/settings/scopes" }, async (page) => {
      await seedProjectList(page);
      await run(page);
    }));
  }
}
