// Real-browser verification for citation jump: file references open the
// reader and highlight the quoted range, stale files keep the excerpt, and
// the existing chat-source jump still lands with a flash. Serves the real
// web/ tree with the cite harness injected before boot.
//
// Enable with:
//   COLLIE_TEST_PLAYWRIGHT=/path/to/playwright-core
//   COLLIE_TEST_CHROMIUM=/path/to/chrome   (optional; else bundled)
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { launch, withServer } from "./harness-server.mjs";
import { measureTouchHit } from "../touch-hit-helper.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const canRunBrowser = !!playwrightPath;

async function seedQuote(page, node) {
  await page.evaluate((n) => {
    const e = window.__e2e;
    e.setEntries([e.talkEntry("user", e.quoteText(n), { ago: 2 }), e.talkEntry("collie", "收到，这就看。", { ago: 1 })]);
  }, node);
  await page.evaluate(() => window.__e2e.nextFrame());
}

test("citation jump: same-version open highlights the quoted lines", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("match"));
      await seedQuote(page, "hub");
      const link = page.locator("#super-thread a[data-cite-path]").first();
      await link.waitFor({ timeout: 5000 });
      assert.match(await link.getAttribute("data-cite-a"), /4/);
      await link.click();
      await page.waitForSelector("#app.has-file .fv-line[data-located-line]", { timeout: 5000 });
      const marked = await page.locator("#fv-body .fv-line[data-located-line]").count();
      assert.equal(marked, 3, "lines 4-6 all highlighted");
      await page.waitForSelector("#fv-path .fv-ver");
      assert.match(await page.locator("#fv-path .fv-ver").innerText(), /3f9a1c2/);
      // The excerpt survives in the message untouched.
      assert.match(await page.locator("#super-thread .q-excerpt").first().innerText(), /line 4/);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: changed version shows the stale notice and opens current on demand", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("updated"));
      await seedQuote(page, "hub");
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector(".stale-wrap .stale-notice", { timeout: 5000 });
      assert.match(await page.locator(".stale-notice h3").innerText(), /文件已更新/);
      assert.match(await page.locator(".stale-excerpt pre").innerText(), /line 4[\s\S]*line 6/);
      assert.match(await page.locator(".stale-excerpt .note").innerText(), /核对这三行/);
      // Original tools retire; only the current-file action remains.
      assert.equal(await page.locator("#fv-dl").isHidden(), true);
      assert.equal(await page.locator("#fv-copy-wrap").isHidden(), true);
      // ⌘/Ctrl-click opens the current file in the full-page reader in a new tab.
      assert.match(await page.locator(".open-current").getAttribute("data-tab-url"), /^#\/file\?path=%2Ftmp%2Fcite-sample\.go/);
      await page.locator(".open-current").click();
      await page.waitForSelector("#fv-body .fv-line", { timeout: 5000 });
      assert.equal(await page.locator(".fv-line[data-located-line]").count(), 0, "no stale highlight on current file");
      assert.match(await page.locator("#fv-path .fv-ver").innerText(), /8ab44d0/);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: lost file keeps the excerpt without a dead action", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("lost"));
      await seedQuote(page, "hub");
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector(".stale-wrap", { timeout: 5000 });
      assert.match(await page.locator(".stale-notice h3").innerText(), /暂时读不到原文/);
      assert.match(await page.locator(".stale-notice p").innerText(), /没找到/);
      assert.match(await page.locator("#fv-path").innerText(), /^hub · /, "the local machine keeps a name prefix");
      assert.equal(await page.locator(".open-current").count(), 0);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: offline machine states the reason and keeps the excerpt", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("offline"));
      await seedQuote(page, "devnode");
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector(".stale-wrap", { timeout: 5000 });
      assert.match(await page.locator(".stale-notice p").innerText(), /devnode 当前不在线/);
      assert.equal(await page.locator(".open-current").count(), 0);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: mobile width keeps the link tappable and opens full-screen reader", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 390, height: 844 }, true);
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("match"));
      await seedQuote(page, "hub");
      const link = page.locator("#super-thread a[data-cite-path]").first();
      await link.scrollIntoViewIfNeeded();
      const box = await link.boundingBox();
      // Keep the inline link's compact visual height while expanding its real touch hit target to >=44px
      // without stealing taps from the adjacent excerpt text.
      assert.ok(box.height <= 24, `inline cite link visual height ${box.height} should stay compact`);
      const tapInfo = await link.evaluate((el, fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const m = measure(el);
        const ex = el.closest(".qs")?.querySelector(".q-excerpt");
        const er = ex?.getBoundingClientRect();
        const exHit = er && er.height > 2 ? document.elementFromPoint(er.left + 12, er.top + er.height / 2) : null;
        return { m, exStolen: !!exHit && (exHit === el || el.contains(exHit)) };
      }, measureTouchHit.toString());
      assert.ok(tapInfo.m.hitH >= 44 && !tapInfo.m.clipped, `real tap height ${JSON.stringify(tapInfo.m)} below 44px`);
      assert.equal(tapInfo.exStolen, false, "expanded link hit area must not steal adjacent excerpt text");
      await link.click();
      await page.waitForSelector("#app.has-file .fv-line[data-located-line]", { timeout: 5000 });
      assert.equal(await page.locator("#fv-body .fv-line[data-located-line]").count(), 3);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: mobile 44px tap growth never applies to legacy chat quote links", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 390, height: 844 }, true);
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => {
        const e = window.__e2e;
        const quote = `[引用 1] 聊天消息 e12 · Duomu · 12:00\n> 当时的问题`;
        e.setEntries([e.talkEntry("user", quote, { ago: 1 })]);
      });
      await page.evaluate(() => window.__e2e.nextFrame());
      const chatLink = page.locator("#super-thread a[data-chat-source]").first();
      await chatLink.waitFor({ timeout: 5000 });
      const box = await chatLink.boundingBox();
      assert.ok(box.height < 44, `chat quote keeps its inline height, got ${box.height}px`);
      const fileLink = page.locator("#super-thread a[data-cite-path]");
      assert.equal(await fileLink.count(), 0);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: chat quote rolls back to the original message and flashes it", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => {
        const e = window.__e2e;
        const filler = Array.from({ length: 30 }, (_, i) => e.talkEntry(i % 2 ? "collie" : "user", "长消息 " + i + "：" + "占位正文撑高会话。".repeat(3), { ago: 40 - i }));
        const target = filler[3];
        const quote = `[引用 1] 聊天消息 ${target.id} · Duomu · 12:00\n> 当时的问题`;
        e.setEntries([...filler, e.talkEntry("user", quote, { ago: 1 })]);
      });
      await page.evaluate(() => window.__e2e.nextFrame());
      await page.locator("#super-thread a[data-chat-source]").first().click();
      const flashed = await page.waitForFunction(() => {
        const el = document.querySelector("#super-thread .msg.flash");
        return el ? el.dataset.id : null;
      }, undefined, { timeout: 5000 });
      const targetId = await page.evaluate(() => window.__e2e.raw.entries[3].id);
      assert.equal(await flashed.jsonValue(), targetId);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: legacy headers without a machine id never read, even on a unique current name", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      for (const node of ["dup", "ghost", "bare", "old-box"]) {
        await page.evaluate((n) => {
          const e = window.__e2e;
          e.setFileScenario("match");
          const text = n === "bare"
            ? e.legacyQuoteText("hub").replace("[引用 1] hub:", "[引用 1] ")
            : e.legacyQuoteText(n);
          e.setEntries([e.talkEntry("user", text, { ago: 2 })]);
        }, node);
        await page.evaluate(() => window.__e2e.nextFrame());
        await page.locator("#super-thread a[data-cite-path]").first().click();
        await page.waitForSelector(".stale-wrap", { timeout: 5000 });
        assert.match(await page.locator(".stale-notice h3").innerText(), /暂时读不到原文/);
        const counters = await page.evaluate(() => window.__e2e.fileCounters());
        assert.deepEqual(counters, { fileCalls: 0, directoryCalls: 0 }, `node ${JSON.stringify(node)} must not trigger reads`);
        const pathText = await page.locator("#fv-path").innerText();
        if (node === "bare") assert.equal(pathText, "/tmp/cite-sample.go", "an empty header name gets no fabricated machine prefix");
        else assert.match(pathText, new RegExp(node.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + " · /tmp/cite-sample.go"));
        await page.keyboard.press("Escape");
        await page.waitForSelector("#app.has-file", { state: "detached" });
      }
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: a proven machine id follows the renamed device instead of the same-named one", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => {
        const e = window.__e2e;
        e.setFileScenario("match");
        // Header display name is old-box (now node-b's name); the id proves node-a.
        e.setEntries([e.talkEntry("user", e.quoteText("old-box", { machine: "node-a" }), { ago: 2 })]);
      });
      await page.evaluate(() => window.__e2e.nextFrame());
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector("#app.has-file .fv-line[data-located-line]", { timeout: 5000 });
      const urls = await page.evaluate(() => window.__e2e.fileURLs());
      assert.equal(urls.some((q) => q.includes("machine=node-a")), true, "reads follow the stable id node-a");
      assert.equal(urls.some((q) => q.includes("machine=node-b")), false, "must never read the same-named node-b");
      assert.equal(await page.locator("#fv-body .fv-line[data-located-line]").count(), 3);
      assert.match(await page.locator("#fv-path").innerText(), /^new-name · /, "the path shows the device's current name");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: cross-hub tagged machine ids render as links and keep their tag", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await page.goto(origin + "/?e2e_hubs=1#/collie", { waitUntil: "load" });
      await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, { timeout: 8000 });
      // The remote hub's EventSource connects and contributes its tagged machines.
      await page.waitForFunction(() => window.__e2eES.instances.length >= 2, { timeout: 5000 });
      await page.evaluate(() => window.__e2e.nextFrame());
      for (const [machine, untagged] of [["node-a!hub-a", "node-a"], ["!hub-a", ""]]) {
        await page.evaluate((m) => {
          const e = window.__e2e;
          e.setFileScenario("match");
          e.setEntries([e.talkEntry("user", e.quoteText("remote-box", { machine: m }), { ago: 2 })]);
        }, machine);
        await page.evaluate(() => window.__e2e.nextFrame());
        const link = page.locator("#super-thread a[data-cite-path]").first();
        await link.waitFor({ timeout: 5000 });
        assert.equal(await link.getAttribute("data-cite-machine"), machine, "the full tag survives rendering");
        await link.click();
        await page.waitForSelector("#app.has-file .fv-line[data-located-line]", { timeout: 5000 });
        const urls = await page.evaluate(() => window.__e2e.fileURLs());
        assert.equal(urls.some((u) => u.startsWith("http://hub-a.test/api/file?") &&
          new URL(u).searchParams.get("machine") === untagged), true,
          `reads route to the remote hub with untagged machine ${JSON.stringify(untagged)}`);
        assert.equal(urls.some((u) => u.startsWith(origin)), false, "tagged reads never hit the local hub");
        assert.equal(await page.locator("#fv-body .fv-line[data-located-line]").count(), 3);
        await page.keyboard.press("Escape");
        await page.waitForSelector("#app.has-file", { state: "detached" });
      }
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: directory and binary results fall back to the excerpt state", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      for (const scenario of ["directory", "binary"]) {
        await page.evaluate((s) => {
          const e = window.__e2e;
          e.setFileScenario(s);
          e.setEntries([e.talkEntry("user", e.quoteText("hub"), { ago: 2 })]);
        }, scenario);
        await page.evaluate(() => window.__e2e.nextFrame());
        await page.locator("#super-thread a[data-cite-path]").first().click();
        await page.waitForSelector(".stale-wrap", { timeout: 5000 });
        assert.match(await page.locator(".stale-notice h3").innerText(), /暂时读不到原文/);
        const counters = await page.evaluate(() => window.__e2e.fileCounters());
        assert.equal(counters.directoryCalls, 0, scenario + " must not open the directory view");
        assert.match(await page.locator("#fv-path").innerText(), /^hub · /);
        await page.keyboard.press("Escape");
        await page.waitForSelector("#app.has-file", { state: "detached" });
      }
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: the stale excerpt keeps every quoted line break", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("updated"));
      await seedQuote(page, "hub");
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector(".stale-wrap", { timeout: 5000 });
      const lines = await page.locator(".stale-excerpt pre").innerText();
      assert.deepEqual(lines.split("\n"), ['fmt.Println("line 4")', 'fmt.Println("line 5")', 'fmt.Println("line 6")']);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: back and forward restores the citation highlight from history", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("match"));
      await seedQuote(page, "hub");
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector("#app.has-file .fv-line[data-located-line]", { timeout: 5000 });
      assert.equal(await page.locator("#fv-body .fv-line[data-located-line]").count(), 3);
      await page.goBack();
      await page.waitForSelector("#app.has-file", { state: "detached" });
      await page.goForward();
      await page.waitForSelector("#app.has-file .fv-line[data-located-line]", { timeout: 5000 });
      assert.equal(await page.locator("#fv-body .fv-line[data-located-line]").count(), 3, "cite context survived the history round trip");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: opening the current file keeps the stale excerpt one history step back", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("updated"));
      await seedQuote(page, "hub");
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector(".stale-wrap", { timeout: 5000 });
      await page.locator(".open-current").click();
      await page.waitForSelector("#fv-body .fv-line", { timeout: 5000 });
      assert.equal(await page.locator(".stale-wrap").count(), 0);
      // Back returns to the stale step with the full excerpt, not a closed pane.
      await page.goBack();
      await page.waitForSelector(".stale-wrap", { timeout: 5000 });
      const lines = await page.locator(".stale-excerpt pre").innerText();
      assert.deepEqual(lines.split("\n"), ['fmt.Println("line 4")', 'fmt.Println("line 5")', 'fmt.Println("line 6")']);
      // Forward reopens the current file without any stale highlight.
      await page.goForward();
      await page.waitForSelector("#fv-body .fv-line", { timeout: 5000 });
      assert.equal(await page.locator(".fv-line[data-located-line]").count(), 0);
      assert.match(await page.locator("#fv-path .fv-ver").innerText(), /8ab44d0/);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: returning from a relative link re-marks the quoted range with the saved scroll", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => {
        const e = window.__e2e;
        e.setFileScenario("markdown");
        e.setEntries([e.talkEntry("user", e.quoteText("hub", { path: "/tmp/doc.md", a: 1, b: 1 }), { ago: 2 })]);
      });
      await page.evaluate(() => window.__e2e.nextFrame());
      await page.locator("#super-thread a[data-cite-path]").first().click();
      await page.waitForSelector("#app.has-file [data-located-line]", { timeout: 5000 });
      assert.ok(await page.locator("#fv-body [data-located-line]").count() >= 1);
      // The relative navigation writes scrollTop into the cite history entry.
      await page.locator("#fv-body a[data-relative-file]").first().click();
      await page.waitForFunction(() => document.querySelector("#fv-path")?.textContent.includes("other.md"), null, { timeout: 5000 });
      await page.goBack();
      await page.waitForSelector("#app.has-file [data-located-line]", { timeout: 5000 });
      assert.ok(await page.locator("#fv-body [data-located-line]").count() >= 1,
        "the quoted range is marked again even though the entry carries a saved scrollTop");
      assert.match(await page.locator("#fv-path").innerText(), /doc\.md/);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("citation jump: the out-of-preview-range notice stays visible at the top of a long file", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => {
        const e = window.__e2e;
        e.setFileScenario("truncated");
        e.setEntries([e.talkEntry("user", e.quoteText("hub", { a: 150, b: 160 }), { ago: 2 })]);
      });
      await page.evaluate(() => window.__e2e.nextFrame());
      await page.locator("#super-thread a[data-cite-path]").first().click();
      const notice = await page.waitForSelector(".cite-out-of-range", { timeout: 5000 });
      assert.equal(await page.locator(".fv-line[data-located-line]").count(), 0);
      const visible = await page.evaluate((el) => {
        const body = document.querySelector("#fv-body");
        const r = el.getBoundingClientRect(), b = body.getBoundingClientRect();
        return r.top >= b.top - 1 && r.bottom <= b.bottom + 1 && r.height > 0;
      }, notice);
      assert.equal(visible, true, "the notice is inside the visible reader area without scrolling");
      assert.equal(await page.locator("#fv-body").evaluate((b) => b.scrollTop), 0);
      const [bg, attnSoft] = await page.evaluate(() => {
        const probe = document.createElement("span");
        probe.style.background = "var(--attn-soft)";
        document.body.append(probe);
        const want = getComputedStyle(probe).backgroundColor;
        probe.remove();
        return [getComputedStyle(document.querySelector(".cite-out-of-range")).backgroundColor, want];
      });
      assert.equal(bg, attnSoft, "the code-view override must not replace the attn-soft fill");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("sidebar view filter keeps working next to citation links", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("match"));
      await seedQuote(page, "hub");
      const all = page.locator("#side-view [data-view='all']");
      const status = page.locator("#side-view [data-view='status']");
      await all.waitFor({ timeout: 5000 });
      assert.equal(await all.count(), 1);
      assert.equal(await status.count(), 1);
      await status.click();
      assert.equal(await status.evaluate((el) => el.classList.contains("on")), true);
      assert.equal(await all.evaluate((el) => el.classList.contains("on")), false);
      await all.click();
      assert.equal(await all.evaluate((el) => el.classList.contains("on")), true);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});
