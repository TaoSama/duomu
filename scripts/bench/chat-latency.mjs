#!/usr/bin/env node
// Interaction latency of the conversations, on the built demo with a large
// made-up fixture. Each sample runs from the input to the first frame whose
// DOM holds the real content: a task posted from requestAnimationFrame, so
// script, style, layout and paint recording are included.
import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { loadavg } from "node:os";
import { extname, resolve, sep } from "node:path";
import { parseArgs } from "node:util";
import { demoScript } from "./chat-fixture.mjs";

const { values } = parseArgs({ options: {
  demo: { type: "string", multiple: true },
  size: { type: "string", default: "390x844" },
  cpu: { type: "string", default: "1" },
  rtt: { type: "string", default: "20" },
  samples: { type: "string", default: "20" },
  rounds: { type: "string", default: "2" },
  only: { type: "string", default: "" },
  out: { type: "string" },
  trace: { type: "string" },
  help: { type: "boolean", short: "h" },
} });
if (values.help || !values.demo) {
  console.log(`Usage: node scripts/bench/chat-latency.mjs --demo [NAME=]DIR [--demo NAME=DIR] [options]

  --demo NAME=DIR   built demo (sh scripts/demo.sh); repeat to alternate versions
  --size WxH        viewport, phones below 761 wide (default 390x844)
  --cpu N           CPU slowdown (default 1)
  --rtt MS          delay of every API answer and stream (default 20)
  --samples N       samples per case and version (default 20)
  --rounds N        alternating rounds the samples are split over (default 2)
  --only A,B        cases to run
  --out FILE        write the raw samples as JSON
  --trace FILE      write a Chrome trace of the last page
PLAYWRIGHT_MODULE can point to an existing Playwright installation.`);
  process.exit(values.help ? 0 : 2);
}
const count = (name) => {
  const n = Number(values[name]);
  if (!Number.isFinite(n) || n < 0) throw new Error(`Invalid --${name}`);
  return n;
};
const cpu = count("cpu"), rtt = count("rtt"), samples = count("samples"), rounds = Math.max(1, count("rounds"));
const [width, height] = values.size.split("x").map(Number);
const mobile = width <= 760;
const versions = values.demo.map((arg, i) => {
  const at = arg.indexOf("=");
  return { name: at < 0 ? `v${i + 1}` : arg.slice(0, at), dir: resolve(arg.slice(at + 1)) };
});
const only = new Set(values.only.split(",").filter(Boolean));
const MIME = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2" };
const ORIGIN = "http://chat-bench.local";
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_MODULE || "playwright");

// Page side: run an action, then resolve once ready() holds in a painted frame.
function pageTools() {
  const channel = new MessageChannel();
  const waiting = [];
  channel.port1.onmessage = () => waiting.shift()?.();
  const painted = () => new Promise((done) => requestAnimationFrame(() => { waiting.push(done); channel.port2.postMessage(0); }));
  window.benchPainted = painted;
  window.benchRun = async (act, ready, arg) => {
    const start = performance.now();
    act(arg);
    for (;;) {
      await painted();
      const now = performance.now();
      if (ready(arg)) return now - start;
      if (now - start > 15000) throw new Error("content did not appear");
    }
  };
  window.benchTail = (sel) => {
    const el = document.querySelector(sel), view = (el?.closest(".viewer.chatbg") || el);
    if (!el || !view || !view.clientHeight) return false;
    const box = view.getBoundingClientRect();
    return [...el.children].some((m) => { if (m.matches(".thread-skel, .thread-empty, .earlier-row")) return false; const r = m.getBoundingClientRect(); return r.height && r.bottom > box.top && r.top < box.bottom; });
  };
}

const quiet = (page) => page.evaluate(() => new Promise((done) => setTimeout(() => requestIdleCallback(done, { timeout: 1500 }), 250)));
const goto = (page, hash, sel) => page.evaluate(([hash, sel]) => window.benchRun((h) => { location.hash = h; }, () => window.benchTail(sel), hash), [hash, sel]);
const paneHash = (id) => "#/p/" + encodeURIComponent(id);

const cases = {
  async "main-open"(page, n) {
    const out = [];
    for (let i = 0; i < n; i++) {
      await goto(page, paneHash("b0:p1"), "#thread"); await quiet(page);
      out.push(await goto(page, "#/collie", "#super-thread")); await quiet(page);
    }
    return out;
  },
  async "pane-cached"(page, n) {
    const out = [];
    for (const id of ["b1:p1", "b2:p1"]) { await goto(page, paneHash(id), "#thread"); await quiet(page); }
    for (let i = 0; i < n; i++) { out.push(await goto(page, paneHash(i % 2 ? "b2:p1" : "b1:p1"), "#thread")); await quiet(page); }
    return out;
  },
  async "pane-from-main"(page, n) {
    const out = [];
    await goto(page, paneHash("b1:p1"), "#thread"); await quiet(page);
    for (let i = 0; i < n; i++) {
      await goto(page, "#/collie", "#super-thread"); await quiet(page);
      out.push(await goto(page, paneHash("b1:p1"), "#thread")); await quiet(page);
    }
    return out;
  },
  async "pane-cold"(page, n) {
    const out = [];
    for (let i = 0; i < n; i++) { out.push(await goto(page, paneHash(`b${(i % 30) + 5}:p1`), "#thread")); await quiet(page); }
    return out;
  },
  async "pane-older"(page, n) {
    const out = [];
    for (let i = 0; i < n; i++) {
      await goto(page, paneHash(`b${(i % 30) + 5}:p1`), "#thread"); await quiet(page);
      out.push(await page.evaluate(() => {
        const el = document.querySelector("#thread"), view = (el.closest(".viewer.chatbg") || el), before = el._older;
        return window.benchRun(() => { view.scrollTop = 0; }, () => el._older !== before && !el._earlier?.loading);
      }));
    }
    return out;
  },
  async "main-older"(page, n) {
    const out = [];
    await goto(page, "#/collie", "#super-thread"); await quiet(page);
    for (let i = 0; i < Math.min(n, 9); i++) {
      out.push(await page.evaluate(async () => {
        const el = document.querySelector("#super-thread"), view = (el.closest(".viewer.chatbg") || el);
        view.dispatchEvent(new WheelEvent("wheel"));
        view.scrollTop = 600;
        await new Promise((r) => setTimeout(r, 900));
        const top = el.querySelector(".msg")?.dataset.id;
        return window.benchRun(() => { view.scrollTop = 0; }, () => el.querySelector(".msg")?.dataset.id !== top);
      }));
      await quiet(page);
    }
    return out;
  },
  async "type-main"(page, n) {
    await goto(page, "#/collie", "#super-thread"); await quiet(page);
    return typing(page, "#super-input", n);
  },
  async "type-pane"(page, n) {
    await goto(page, paneHash("b1:p1"), "#thread"); await quiet(page);
    return typing(page, "#input", n);
  },
  async "send-main"(page, n) {
    await goto(page, "#/collie", "#super-thread"); await quiet(page);
    return sending(page, "#super-composer", "#super-input", "#super-thread", n);
  },
  async "send-pane"(page, n) {
    await goto(page, paneHash("b3:p1"), "#thread"); await quiet(page);
    return sending(page, "#composer", "#input", "#thread", n);
  },
  async "stream-pane"(page, n) {
    await goto(page, paneHash("b4:p1"), "#thread"); await quiet(page);
    await page.evaluate(() => { const at = window.benchLen("b4:p1"); window.benchPatch("b4:p1", { base: 0, from: at, msgs: [{ kind: "assistant", text: "流式回复开始" }] }); });
    const out = [];
    for (let i = 0; i < n; i++) {
      out.push(await page.evaluate((i) => {
        const word = `片段${i}结束`;
        return window.benchRun(() => window.benchPatch("b4:p1", { base: 0, from: window.benchLen("b4:p1") + 1, append_text: ` 继续输出 ${word}`, msgs: [] }),
          () => document.querySelector("#thread").lastElementChild.textContent.includes(word));
      }, i));
      await page.waitForTimeout(60);
    }
    return out;
  },
  // Main-thread time of one unchanged background snapshot.
  async "super-idle"(page, n) {
    await goto(page, "#/collie", "#super-thread"); await quiet(page);
    const out = [];
    for (let i = 0; i < n; i++) { out.push(await page.evaluate(() => window.benchRun(() => window.benchSuper(), () => true))); await page.waitForTimeout(60); }
    return out;
  },
  async "option-tap"(page, n) {
    const out = [];
    for (let i = 0; i < Math.min(n, 5); i++) {
      await page.reload({ waitUntil: "load" }); await page.waitForSelector("#super-thread .msg"); await goto(page, "#/collie", "#super-thread"); await quiet(page);
      out.push(await page.evaluate(() => {
        const button = document.querySelector("#super-thread .reply-opt");
        return window.benchRun(() => button.click(), () => !button.isConnected || button.disabled);
      }));
    }
    return out;
  },
  // Longest gap between frames over one fling through the history.
  async "scroll-main"(page, n) {
    await goto(page, "#/collie", "#super-thread"); await quiet(page);
    return scrolling(page, "#super-thread", n);
  },
  async "scroll-pane"(page, n) {
    await goto(page, paneHash("b1:p1"), "#thread"); await quiet(page);
    return scrolling(page, "#thread", n);
  },
};

const typing = async (page, sel, n) => {
  await page.focus(sel);
  const out = await page.evaluate(async ([sel, n]) => {
    const input = document.querySelector(sel), out = [];
    for (let i = 0; i < n; i++) {
      out.push(await window.benchRun(() => document.execCommand("insertText", false, i % 12 === 11 ? "\n" : "字"), () => true));
      await new Promise((r) => setTimeout(r, 40));
    }
    input.value = ""; input.dispatchEvent(new Event("input", { bubbles: true }));
    return out;
  }, [sel, n]);
  await quiet(page);
  return out;
};
const sending = async (page, form, input, thread, n) => {
  const out = [];
  for (let i = 0; i < n; i++) {
    const text = `测量消息 ${Date.now()}-${i}`;
    await page.evaluate(([input, text]) => { const el = document.querySelector(input); el.value = text; el.dispatchEvent(new Event("input", { bubbles: true })); }, [input, text]);
    await quiet(page);
    out.push(await page.evaluate(([form, thread, text]) => window.benchRun(() => document.querySelector(form).requestSubmit(),
      () => [...document.querySelectorAll(thread + " .msg.user")].slice(-3).some((m) => m.textContent.includes(text))), [form, thread, text]));
    await quiet(page);
  }
  return out;
};
const scrolling = async (page, sel, n) => {
  const out = [];
  for (let i = 0; i < n; i++) {
    out.push(await page.evaluate(async ([sel, up]) => {
      const el = document.querySelector(sel), view = el.closest(".viewer.chatbg") || el;
      let last = await new Promise((r) => requestAnimationFrame(r)), worst = 0;
      for (let k = 0; k < 40; k++) {
        view.scrollTop += up ? -240 : 240;
        const now = await new Promise((r) => requestAnimationFrame(r)); worst = Math.max(worst, now - last); last = now;
      }
      return worst;
    }, [sel, i % 2 === 0]));
    await quiet(page);
  }
  return out;
};

const pick = (sorted, p) => sorted[Math.max(0, Math.ceil(sorted.length * p) - 1)];
const results = {}, loads = [], failures = [];
const browser = await chromium.launch({ executablePath: process.env.DUOMU_TEST_CHROMIUM || undefined });
try {
  for (let round = 0; round < rounds; round++) {
    const order = round % 2 ? [...versions].reverse() : versions;
    for (const version of order) {
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, deviceScaleFactor: mobile ? 3 : 1, serviceWorkers: "block", locale: "zh-CN" });
      const script = demoScript(version.dir, rtt);
      await context.route("**/*", (route) => {
        const url = new URL(route.request().url());
        if (url.origin !== ORIGIN) return route.abort();
        if (url.pathname === "/demo.js") return route.fulfill({ contentType: MIME[".js"], body: script });
        // The demo badge's own rules are not part of the app.
        if (url.pathname === "/app-router.css") return route.fulfill({ contentType: MIME[".css"], body: readFileSync(resolve(version.dir, "app-router.css"), "utf8").split("/* demo only */")[0] });
        const file = resolve(version.dir, "." + (url.pathname === "/" ? "/index.html" : url.pathname));
        if (!file.startsWith(version.dir + sep) || !existsSync(file) || statSync(file).isDirectory()) return route.fulfill({ status: 404, body: "" });
        return route.fulfill({ contentType: MIME[extname(file)] || "application/octet-stream", body: readFileSync(file) });
      });
      await context.addInitScript(pageTools);
      for (const [name, run] of Object.entries(cases)) {
        if (only.size && !only.has(name)) continue;
        const page = await context.newPage();
        page.setDefaultTimeout(60000);
        page.on("pageerror", (err) => failures.push({ version: version.name, name, error: err.message.split("\n")[0] }));
        try {
          await page.goto(ORIGIN + "/#/collie", { waitUntil: "load" });
          await page.waitForSelector("#super-thread .msg");
          const cdp = await context.newCDPSession(page);
          await cdp.send("Emulation.setCPUThrottlingRate", { rate: cpu });
          await quiet(page);
          if (values.trace) await browser.startTracing(page, { path: values.trace, categories: ["devtools.timeline", "disabled-by-default-devtools.timeline", "blink.user_timing", "v8.execute", "disabled-by-default-v8.cpu_profiler"] });
          const got = await run(page, Math.ceil(samples / rounds));
          if (values.trace) await browser.stopTracing();
          loads.push(loadavg()[0]);
          ((results[name] ||= {})[version.name] ||= []).push(...got);
        } catch (err) {
          failures.push({ version: version.name, name, error: err.message.split("\n")[0] });
        } finally {
          await page.close();
        }
      }
      await context.close();
    }
  }
} finally {
  await browser.close();
}
const ms = (n) => Math.round(n * 10) / 10;
const summary = Object.fromEntries(Object.entries(results).map(([name, by]) => [name, Object.fromEntries(Object.entries(by).map(([version, list]) => {
  const sorted = [...list].sort((a, b) => a - b);
  return [version, { n: sorted.length, p50: ms(pick(sorted, 0.5)), p95: ms(pick(sorted, 0.95)) }];
}))]));
const report = { size: values.size, cpu, rtt, load: [ms(Math.min(...loads)), ms(Math.max(...loads))], summary, failures };
if (values.out) writeFileSync(values.out, JSON.stringify({ ...report, results }, null, 1));
console.log(JSON.stringify(report, null, 1));
if (failures.length) process.exitCode = 1;
