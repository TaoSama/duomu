import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";

// Run against an automation browser after scripts/demo.sh:
// COLLIE_TEST_CDP=http://127.0.0.1:9222 node --test scripts/test/html-preview.test.mjs
// Set COLLIE_TEST_PLAYWRIGHT to the installed Playwright module path if needed.
const endpoint = process.env.COLLIE_TEST_CDP;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const origin = "https://collie-test.example";
const htmlPath = "~/code/shop-api/bench-pagination.html";
const contentTypes = {
  html: "text/html; charset=utf-8", js: "application/javascript", css: "text/css",
  png: "image/png", svg: "image/svg+xml", webp: "image/webp", woff2: "font/woff2",
};
const quoteFixture = `<!doctype html><meta charset="utf-8">
<style>body { margin: 4px; } #scroll { height: 130px; overflow: auto; }</style>
<span id="quote">Selection at the top</span>
<div id="scroll"><div style="height:20px"></div><span id="inner">Selection within the scroller</span><div style="height:350px"></div></div>`;
const fixture = `<!doctype html><meta charset="utf-8">
<p id="result"></p>
<button id="external" onclick="location.href='https://outside.test/navigation'">外部导航</button>
<button id="same-origin" onclick="location.href='${origin}/navigation'">同站导航</button>
<script>
const denied = read => {
  try { read(); return false; }
  catch (error) { return error.name === "SecurityError"; }
};
const result = {
  origin,
  cookie: denied(() => document.cookie),
  parent: denied(() => parent.document.cookie),
  storage: denied(() => localStorage.length),
  parentStorage: denied(() => parent.localStorage.length),
};
const fetchBlocked = fetch("https://outside.test/fetch").then(() => false, () => true);
const imageBlocked = new Promise(resolve => {
  const image = new Image();
  image.onload = () => resolve(false);
  image.onerror = () => resolve(true);
  image.src = "https://outside.test/image.png";
});
Promise.all([fetchBlocked, imageBlocked]).then(([fetchBlocked, imageBlocked]) => {
  document.querySelector("#result").textContent = JSON.stringify({...result, fetchBlocked, imageBlocked});
});
</script>`;

test("HTML reports use the Duomu reader and isolate their scripts", { skip: !endpoint }, async () => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  try {
    for (const [name, mobile, viewport] of [
      ["desktop", false, { width: 1440, height: 900 }],
      ["mobile", true, { width: 390, height: 844 }],
    ]) {
      const context = await browser.newContext({ viewport, locale: "zh-CN", isMobile: mobile, hasTouch: mobile, reducedMotion: "reduce", serviceWorkers: "block" });
      try {
        let report = null;
        const network = [];
        await context.addCookies([{ url: origin, name: "collie_token", value: "test-cookie", httpOnly: true }]);
        await context.route("**/*", async route => {
          const { origin: requestedOrigin, pathname } = new URL(route.request().url());
          if (pathname === "/navigation" || requestedOrigin !== origin) {
            network.push(pathname);
            return route.abort();
          }
          if (pathname === "/demo/bench-pagination.html" && report) return route.fulfill({ contentType: contentTypes.html, body: report });
          const path = pathname === "/demo/" ? "demo/index.html" : pathname.slice(1);
          const contentType = contentTypes[path.split(".").pop()];
          if (!/^(demo|img)\/[-\w./]+$/.test(path) || path.includes("..") || !contentType) return route.fulfill({ status: 404 });
          try {
            let body = await readFile(new URL("../../docs/" + path, import.meta.url));
            if (path === "demo/demo.js") body = body.toString().replace("const machines = [", `const machines = [
              { id: "launch-test", name: "launch-test", online: true, agents: ["claude"] },`);
            return route.fulfill({ contentType, body });
          } catch (error) {
            if (error.code !== "ENOENT") throw error;
            return route.fulfill({ status: 404 });
          }
        });
        const page = await context.newPage();
        const home = origin + "/demo/?clean";
        await page.goto(home + "#/collie");
        const link = path => page.locator(`a.fpath[data-path="${path}"]`).first();
        await link("~/code/shop-web/docs/preview-dark.png").click();
        await page.locator("#lightbox[open] #lb-open:not([aria-disabled=true])").waitFor();
        await page.locator("#lb-close").click();
        await page.locator("#lightbox").waitFor({ state: "hidden" });
        await link("~/code/shop-api/docs/perf-audit-v1.4.md").click();
        await page.locator("#fv-body .fv-md").waitFor();
        await closeFile(page);
        await verifyRelativeFiles(page, mobile);
        await verifyLauncherEdits(page, name, mobile);
        await link(htmlPath).click();
        const embedded = reportFrame(page, "#fv-body");
        await reportControls(embedded);
        const padding = await page.locator("#fv-body").evaluate((body) => {
          const style = getComputedStyle(body);
          return [style.paddingTop, style.paddingLeft, style.paddingRight];
        });
        assert.deepEqual(padding, ["0px", "0px", "0px"]);
        assert.equal(await page.locator("#fv-copy-wrap").isVisible(), false);
        assert.equal(await page.locator("#fv-dl").isVisible(), true);
        if (screenshots) {
          await mkdir(screenshots, { recursive: true });
          await page.screenshot({ path: join(screenshots, `${name}-html-preview.png`), animations: "disabled" });
        }
        const opened = page.waitForEvent("popup");
        await page.getByRole("link", { name: "在浏览器中打开" }).click();
        const popup = await opened;
        await reportControls(reportFrame(popup, "#rv-body"));
        assert.equal(await popup.evaluate(() => window.opener), null);
        await popup.close();
        await closeFile(page);
        assert.equal(await page.locator("#fv-body iframe").count(), 0);

        report = quoteFixture;
        await link(htmlPath).click();
        const quoteFrame = reportFrame(page, "#fv-body");
        const toolbar = page.getByRole("toolbar", { name: "选中的原文" });
        await selectText(quoteFrame.locator("#inner"));
        await toolbar.waitFor();
        await quoteFrame.locator("#scroll").evaluate(el => { el.scrollTop = 100; });
        await toolbar.waitFor({ state: "hidden" });
        await quoteFrame.locator("#scroll").evaluate(el => { el.scrollTop = 0; });
        await toolbar.waitFor();

        await selectText(quoteFrame.locator("#quote"));
        await toolbar.getByText("第 3 行（按原文匹配）").waitFor();
        const panelBox = await page.locator("#fv-body").boundingBox(), toolbarBox = await toolbar.boundingBox();
        assert.ok(panelBox && toolbarBox);
        if (!mobile) {
          assert.ok(toolbarBox.x >= panelBox.x && toolbarBox.x + toolbarBox.width <= panelBox.x + panelBox.width);
          assert.ok(toolbarBox.y >= panelBox.y && toolbarBox.y < panelBox.y + 100);
        } else {
          // On phones the toolbar sits just above the reader's send-to row at the bottom of the screen.
          const rowBox = await page.locator(".qt-row").boundingBox();
          assert.ok(rowBox && Math.abs(rowBox.y + rowBox.height - viewport.height) <= 1);
          const gap = rowBox.y - (toolbarBox.y + toolbarBox.height);
          assert.ok(gap >= 0 && gap <= 16, `toolbar gap above the send-to row: ${gap}`);
        }
        if (screenshots) await page.screenshot({ path: join(screenshots, `${name}-single-file-top-quote.png`), animations: "disabled" });
        await page.evaluate(() => {
          const base = window.fetch.bind(window);
          window.quoteRequests = [];
          window.fetch = async (input, opts) => {
            const path = new URL(input instanceof Request ? input.url : input, location.href).pathname;
            const response = await base(input, opts);
            if (path === "/api/file" || path === "/api/super/say") window.quoteRequests.push({
              path, method: opts?.method, empty: response.body === null,
            });
            return response;
          };
        });
        await toolbar.getByRole("button", { name: "引用到输入框" }).click();
        if (mobile) await page.getByRole("button", { name: "回去写意见" }).click();
        const note = page.locator("#super-composer .qd-note").first();
        if (mobile) assert.ok(await note.evaluate(el => parseFloat(getComputedStyle(el).fontSize) >= 16));
        await note.fill("Keep this draft");
        await note.press("Enter");
        await note.press("Control+Enter");
        assert.equal(await note.inputValue(), "Keep this draft");
        assert.deepEqual(await page.evaluate(() => window.quoteRequests), []);
        report = quoteFixture.replace("Selection at the top", "Selection at the TOP");
        await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
        await page.waitForFunction(() => window.quoteRequests.length);
        assert.deepEqual(await page.evaluate(() => window.quoteRequests), [{ path: "/api/file", method: "HEAD", empty: true }]);
        const record = page.locator("#super-composer .qd-it");
        await record.getByText(/文件在你引用后更新了/).waitFor();
        assert.match(await record.locator(".qd-q").textContent(), /Selection at the top/);

        report = quoteFixture;
        if (mobile) await link(htmlPath).click();
        const quotePopup = page.waitForEvent("popup");
        await page.getByRole("link", { name: "在浏览器中打开" }).click();
        const wide = await quotePopup;
        await selectText(reportFrame(wide, "#rv-body").locator("#quote"));
        await wide.getByRole("button", { name: "引用到输入框" }).click();
        await wide.getByText("已引用到原标签页的输入框").waitFor();
        await page.locator("#super-composer .qd-note").nth(1).waitFor({ state: "attached" });
        await wide.close();
        await closeFile(page);

        if (!mobile) {
          const cold = await context.newPage();
          await cold.goto(home + "#/p/w5:p1");
          await cold.locator("#thread .msg.user").first().waitFor();
          await cold.evaluate((path) => {
            const root = document.querySelector("#thread .msg.user");
            const link = Object.assign(document.createElement("a"), { href: "#", className: "fpath", textContent: "打开 HTML" });
            link.dataset.path = path;
            root.append(link);
            const base = window.fetch.bind(window);
            const ready = new Promise(resolve => { window.releaseWorkerMachine = resolve; });
            window.fetch = async (input, opts) => {
              const response = await base(input, opts);
              if (new URL(input instanceof Request ? input.url : input, location.href).pathname !== "/api/super/settings") return response;
              await ready;
              const settings = await response.json();
              settings.settings.worker_machine = "macbook";
              return Response.json(settings);
            };
          }, htmlPath);
          await cold.locator("#thread a.fpath").click();
          await selectText(reportFrame(cold, "#fv-body").locator("#quote"));
          await cold.getByRole("button", { name: "引用到输入框" }).click();
          await cold.locator("#composer .qd-note").fill("Moved note");
          await cold.locator(".qt-to").click();
          await cold.locator('.qt-menu [data-feedback="collie"]').click();
          await cold.evaluate(() => window.releaseWorkerMachine());
          await cold.waitForFunction(() => document.querySelector("#t-machine").value === "macbook");
          // The new tab also carries the two quotes already saved in this composer's draft.
          const moved = cold.locator("#super-composer .qd-note");
          await moved.nth(2).waitFor();
          assert.deepEqual(await moved.evaluateAll((notes) => notes.map((note) => note.value)), ["Keep this draft", "", "Moved note"]);
          assert.equal(await cold.locator("#composer .qd-note").count(), 0);
          if (screenshots) await cold.screenshot({ path: join(screenshots, "desktop-cold-feedback-target.png"), animations: "disabled" });
          await cold.close();
        }

        report = fixture;
        const hash = "#/file?" + new URLSearchParams({ path: htmlPath, machine: "" });
        for (const selector of ["#external", "#same-origin"]) {
          const probe = await context.newPage();
          await probe.addInitScript((origin) => {
            if (window === window.top && location.origin === origin) localStorage.setItem("test-marker", "test-storage");
          }, origin);
          await probe.goto(home + hash);
          const frame = reportFrame(probe, "#rv-body");
          await frame.locator("#result").filter({hasText: "imageBlocked"}).waitFor();
          assert.deepEqual(JSON.parse(await frame.locator("#result").textContent()), {
            origin: "null", cookie: true, parent: true, storage: true, parentStorage: true, fetchBlocked: true, imageBlocked: true,
          });
          const blocked = probe.waitForEvent("console", { predicate: message => message.text().includes("frame-src 'none'") });
          await frame.locator(selector).click();
          await blocked;
          await probe.close();
        }
        assert.deepEqual(network, []);
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
});

async function verifyRelativeFiles(page, mobile) {
  const report = "~/code/shop-api/docs/perf-audit-v1.4.md";
  const sibling = "~/code/shop-api/docs/other.md";
  const parent = "~/code/shop-api/top.md";
  await page.evaluate(({ report, sibling, parent }) => {
    const base = window.fetch;
    const paragraph = "原报告中的段落。\n\n";
    const files = {
      [report]: paragraph.repeat(55) + "[同目录](./other.md)\n\n" + paragraph.repeat(55),
      [sibling]: "# 同节点证据\n\n[上级](../top.md)",
      [parent]: "# 上级文件",
    };
    window.relativePreviewReads = [];
    window.fetch = (input, opts) => {
      const url = new URL(input, location.href);
      if (url.pathname !== "/api/file" || !url.searchParams.get("path")?.endsWith(".md")) return base(input, opts);
      const path = url.searchParams.get("path"), machine = url.searchParams.get("machine") || "";
      window.relativePreviewReads.push({ path, machine });
      if (machine !== "macbook" || !files[path]) return Promise.resolve(new Response(null, { status: 404 }));
      const blob = new Blob([files[path]]);
      return Promise.resolve(new Response(blob, { headers: {
        "X-File-Kind": "text", "X-File-Size": String(blob.size), "X-File-Path": encodeURIComponent(path),
      } }));
    };
    window.restorePreviewFetch = () => { window.fetch = base; };
  }, { report, sibling, parent });
  try {
    const open = () => page.locator(`a.fpath[data-path="${report}"]`).first().click();
    const body = page.locator("#fv-body");
    const same = body.getByRole("link", { name: "同目录" });
    const scroll = () => body.evaluate(el => el.scrollTop);
    const closed = () => page.locator("#file-view").waitFor({ state: "hidden" });
    const close = () => page.locator("#file-view .fv-x").click();

    await open();
    await same.scrollIntoViewIfNeeded();
    const originalScroll = await scroll();
    assert.ok(originalScroll > 100);
    await same.click();
    await body.getByRole("link", { name: "上级" }).click();
    await body.getByText("上级文件").waitFor();
    const reads = await page.evaluate(() => window.relativePreviewReads);
    assert.deepEqual(reads.filter(r => r.path !== report), [
      { path: sibling, machine: "macbook" }, { path: parent, machine: "macbook" },
    ]);
    if (mobile) await page.locator("#file-view .fv-back").click();
    else await page.goBack();
    await body.getByText("同节点证据").waitFor();
    await page.goBack();
    await same.waitFor();
    assert.equal(await scroll(), originalScroll);
    await same.click();
    await body.getByRole("link", { name: "上级" }).click();
    await body.getByText("上级文件").waitFor();
    await close();
    await closed();

    await open();
    await same.click();
    await body.getByText("同节点证据").waitFor();
    await page.keyboard.press("Escape");
    await closed();
  } finally {
    await page.evaluate(() => window.restorePreviewFetch());
  }
}

async function verifyLauncherEdits(page, name, mobile) {
  if (mobile) await page.evaluate(() => { location.hash = "#/"; });
  await page.evaluate(() => {
    const base = window.fetch;
    let modelCalls = 0;
    localStorage.setItem("duomu.machine", JSON.stringify("launch-test"));
    window.launchPosts = [];
    window.launchModelRefreshes = [];
    window.fetch = (input, opts) => {
      const url = new URL(input, location.href);
      if (url.pathname === "/api/models" && url.searchParams.get("kind") === "claude" && url.searchParams.get("machine") === "launch-test") {
        window.launchModelRefreshes.push(url.searchParams.get("refresh"));
        const denied = () => Response.json({ error: "暂时无法核对模型" }, { status: 502 });
        if (++modelCalls !== 2) return Promise.resolve(denied());
        return new Promise(resolve => {
          window.releaseLaunchModels = () => resolve(denied());
        });
      }
      if (url.pathname === "/api/agents") {
        window.launchPosts.push(JSON.parse(opts.body));
        return Promise.resolve(Response.json({ error: "目录不存在" }, { status: 400 }));
      }
      return base(input, opts);
    };
    window.restoreLauncherFetch = () => { window.fetch = base; };
  });
  try {
    await page.locator("#new-btn").click();
    const effort = page.locator("#l-effort");
    await effort.locator('option[value="high"]').waitFor({ state: "attached" });
    await effort.evaluate(el => {
      el.value = "high";
      el.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await page.locator("#launch-go").click();
    await page.waitForFunction(() => !!window.releaseLaunchModels, null, { timeout: 5000 });
    assert.deepEqual(await page.evaluate(() => window.launchModelRefreshes), [null, "1"]);
    await page.locator("#l-cwd").fill("~/edited-during-check");
    await page.evaluate(() => window.releaseLaunchModels());
    await page.locator("#launch-error").filter({ hasText: "启动选项已更改，请确认后重新启动" }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.launchPosts), []);
    assert.equal(await page.locator("#l-cwd").inputValue(), "~/edited-during-check");
    if (screenshots) {
      await mkdir(screenshots, { recursive: true });
      await page.screenshot({ path: join(screenshots, `${name}-launcher-edited.png`), animations: "disabled" });
    }

    await page.locator("#launch-go").click();
    await page.locator("#launch-error").filter({ hasText: "无法核对这台电脑的模型和档位，请重试：暂时无法核对模型" }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.launchModelRefreshes), [null, "1", "1"]);
    assert.deepEqual(await page.evaluate(() => window.launchPosts), []);

    await page.locator('#launch label.kind-card').filter({ hasText: "终端" }).click();
    await page.locator("#launch-go").click();
    await page.locator("#launch-error").filter({ hasText: "目录不存在" }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.launchPosts), [
      { kind: "shell", cwd: "~/edited-during-check", machine: "launch-test", require_cwd: true },
    ]);
    await page.locator('#launch button[value="cancel"]').last().click();
  } finally {
    await page.evaluate(() => window.restoreLauncherFetch());
    if (mobile) await page.evaluate(() => { location.hash = "#/collie"; });
  }
}

function reportFrame(page, body) {
  return page.frameLocator(body + " > .fv-html-sandbox").frameLocator('iframe[sandbox="allow-scripts"]');
}

async function reportControls(frame) {
  await frame.getByRole("button", { name: "P50 延迟" }).click();
  assert.equal(await frame.locator("#kpi-p95").textContent(), "2.2 ms");
  const summary = frame.locator("summary");
  await summary.click();
  assert.equal(await frame.locator("details").getAttribute("open"), "");
  await summary.click();
  assert.equal(await frame.locator("details").getAttribute("open"), null);
  await summary.click();
}

async function closeFile(page) {
  await page.locator("#file-view [data-fv-close]:visible").first().click();
  await page.locator("#file-view").waitFor({ state: "hidden" });
}


async function selectText(locator) {
  await locator.evaluate(el => {
    const selection = el.ownerDocument.getSelection();
    const range = el.ownerDocument.createRange();
    range.selectNodeContents(el);
    selection.removeAllRanges();
    selection.addRange(range);
  });
}
