import assert from "node:assert/strict";
import { access, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { test } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const demo = process.env.DUOMU_TEST_DEMO_DIR
  ? pathToFileURL(process.env.DUOMU_TEST_DEMO_DIR.replace(/\/?$/, "/"))
  : new URL("../../docs/demo/", import.meta.url);
const origin = "http://duomu.test";
const CJK_RE = /[\u4e00-\u9fff]/;

const modelsPatch = `    if (p === "/api/models") {
      if (q.get("kind") === "agy" && window.__agyModelResp) {
        const resp = typeof window.__agyModelResp === "function"
          ? window.__agyModelResp(q)
          : window.__agyModelResp;
        return json(resp);
      }
      return json(models[q.get("kind")] || { models: [], efforts: [] });
    }`;

async function openLauncher(browser, viewport, { lang, agyModelResp }) {
  const mobile = viewport.width <= 760;
  const context = await browser.newContext({
    viewport,
    colorScheme: "light",
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    offline: true,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  const errors = [];
  await context.addInitScript(({ initialLang, modelResp }) => {
    try {
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
      localStorage.setItem("duomu.lang", JSON.stringify(initialLang));
    } catch {}
    window.__agyModelResp = modelResp;
  }, { initialLang: lang, modelResp: agyModelResp });

  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) {
      errors.push("Unexpected external request: " + url.origin);
      await route.abort();
      return;
    }
    const asset = new URL(url.pathname === "/" ? "index.html" : "." + url.pathname, demo);
    if (url.pathname === "/demo.js") {
      let source = await readFile(asset, "utf8");
      const orig = `    if (p === "/api/models") return json(models[q.get("kind")] || { models: [], efforts: [] });`;
      assert.ok(source.includes(orig), "demo.js /api/models handler not found");
      source = source.replace(orig, modelsPatch);
      await route.fulfill({ contentType: "text/javascript", body: source });
    } else {
      const candidates = [
        fileURLToPath(asset),
        fileURLToPath(new URL("../../docs" + url.pathname, import.meta.url)),
      ];
      let served = false;
      for (const filePath of candidates) {
        try {
          await access(filePath);
          await route.fulfill({ path: filePath });
          served = true;
          break;
        } catch {}
      }
      if (!served) {
        await route.fulfill({ status: 200, contentType: "application/octet-stream", body: "" });
      }
    }
  });

  const page = await context.newPage();
  page.on("pageerror", (error) => errors.push("pageerror: " + error.message));
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push("console.error: " + msg.text());
  });
  await page.goto(origin + "/?clean#/collie", { waitUntil: "domcontentloaded" });
  await page.waitForFunction(() => [...(document.querySelector("#t-kind")?.options || [])].some((o) => o.dataset.kind === "agy"));
  // Switch dispatch picker (#t-kind) to Antigravity so setModelRetry attaches agy diagnostics.
  await page.evaluate(() => {
    const sel = document.querySelector("#t-kind");
    if (!sel) throw new Error("missing #t-kind");
    const opt = [...sel.options].find((o) => o.dataset.kind === "agy");
    if (!opt) throw new Error("missing agy option in #t-kind");
    sel.value = opt.value;
    sel.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await page.waitForFunction(() => !!document.querySelector("#t-kind")?._modelRetry);
  const pickBtn = page.locator("#t-kind").locator("xpath=following-sibling::button[contains(@class,'pick')]").first();
  await pickBtn.click();
  await page.locator(".pick-pop:not([hidden]) [data-model-retry]").waitFor({ state: "visible" });
  return { page, context, errors };
}

test("model picker displays localized ZH/EN diagnostics without CJK leaks or overflow", { skip: !playwright, timeout: 120_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());

  const scenarios = [
    {
      name: "zh auth_required desktop 1440",
      viewport: { width: 1440, height: 900 },
      lang: "zh",
      resp: { kind: "agy", models: [], efforts: [], stale: true, error_code: "auth_required", error: "未登录或凭据不可用，请重新登录" },
      expectTitle: "重试加载模型",
      expectSub: "未登录或凭据不可用",
    },
    {
      name: "en network_error half-screen 960",
      viewport: { width: 960, height: 900 },
      lang: "en",
      resp: { kind: "agy", models: [], efforts: [], stale: true, error_code: "network_error", error: "网络或代理连接失败，请检查代理配置" },
      expectTitle: "Retry loading models",
      expectSub: "Network or proxy connection failed",
    },
    {
      name: "en auth_required mobile 390",
      viewport: { width: 390, height: 844 },
      lang: "en",
      resp: { kind: "agy", models: [], efforts: [], stale: true, error_code: "auth_required", error: "未登录或凭据不可用，请重新登录" },
      expectTitle: "Retry loading models",
      expectSub: "Not signed in or credentials unavailable",
    },
  ];

  for (const sc of scenarios) {
    await t.test(sc.name, async (t) => {
      const { page, context, errors } = await openLauncher(browser, sc.viewport, {
        lang: sc.lang,
        agyModelResp: sc.resp,
      });
      t.after(() => context.close());

      const retry = page.locator(".pick-pop:not([hidden]) [data-model-retry]");
      const title = (await retry.locator(".pl > span").textContent())?.trim() || "";
      const sub = (await retry.locator(".pl > small").textContent())?.trim() || "";
      assert.equal(title, sc.expectTitle);
      assert.ok(sub.includes(sc.expectSub), `expected ${sc.expectSub} in ${sub}`);
      if (sc.lang === "en") {
        assert.equal(CJK_RE.test(title + " " + sub), false, `Chinese leaked into EN retry row: ${title} / ${sub}`);
      }

      const overflow = await page.evaluate(() => {
        const pop = document.querySelector(".pick-pop:not([hidden])");
        return {
          docOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
          popOverflow: pop ? pop.scrollWidth > pop.clientWidth + 1 : false,
        };
      });
      assert.equal(overflow.docOverflow, false, "page horizontally overflowed");
      assert.equal(overflow.popOverflow, false, "picker popover horizontally overflowed");
      assert.deepEqual(errors, [], `unexpected browser errors: ${errors.join("; ")}`);
    });
  }
});
