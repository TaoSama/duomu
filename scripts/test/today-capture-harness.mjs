// Opens the Today page on a made-up hub, for the suites about its message box.
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { createRequire } from "node:module";
import { after, before } from "node:test";
import { fileURLToPath } from "node:url";
import { pageWithScripts } from "./inline-scripts.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const WEB_DIR = path.join(ROOT, "web");
export const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT || "";

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".json": "application/json",
  ".woff2": "font/woff2",
};

// Today counts what waits since midnight, so the message from a while ago is never from yesterday.
const earlierToday = (minutes) => new Date(Math.max(Date.now() - minutes * 60_000, new Date().setHours(0, 0, 0, 0))).toISOString();

export function startMockHub() {
  let seq = 100;
  let uploadSeq = 0;
  let routerMachine = "local";
  const sseClients = new Set();
  const sayCalls = [];
  const uploadCalls = [];
  const fileHeadCalls = [];
  const deletedUploadPaths = new Set();
  let fileHeadOverrideStatus = 0;
  let failNextSay = false;
  let failNextSayStatus = 500;
  let lostResponseNextSay = false;
  let delayNextSayPromise = null;
  let releaseDelayedSay = null;
  let entries = [
    {
      id: "e10",
      role: "collie",
      thread: "chat:main",
      text: "现有待确认：确认今晚灰度发布窗口（20:00 放量 / 明早 10:00）",
      at: earlierToday(15),
      options: ["20:00 放量", "明早 10:00"],
    },
  ];
  let pending = [
    {
      id: "e10",
      kind: "options",
      summary: "确认今晚灰度发布窗口",
      text: "确认今晚灰度发布窗口",
      at: entries[0].at,
      options: ["20:00 放量", "明早 10:00"],
    },
  ];

  function buildSup() {
    return {
      router: { status: "idle", machine: routerMachine, kind: "codex" },
      workbench: true,
      entries,
      pending,
      workers: [
        {
          name: "pay-reconnect-w1",
          kind: "codex",
          task: "支付网关断线重连优化",
          status: "working",
          pane_id: "w1:p1",
          created_at: new Date(Date.now() - 10 * 60_000).toISOString(),
          last_report: "已完成心跳超时单测",
          report_at: new Date(Date.now() - 2 * 60_000).toISOString(),
        },
      ],
      pinned: [],
      queued: 0,
      read: { id: "e10", latest: entries[entries.length - 1]?.id || "e10", unread: 0 },
      chat_revision: seq,
      resource_alerts: [],
    };
  }

  function pushSuper() {
    seq++;
    const payload = `event: super\ndata: ${JSON.stringify(buildSup())}\n\n`;
    for (const res of sseClients) {
      try { res.write(payload); } catch {}
    }
  }

  function pushEntry(item, { addPending = false } = {}) {
    const id = item.id || `e${++seq}`;
    const full = { id, thread: "chat:main", at: new Date().toISOString(), ...item };
    entries = [...entries, full];
    if (addPending) {
      pending = [...pending, {
        id: full.id,
        kind: full.options?.length ? "options" : "check",
        summary: String(full.text || "").split("\n")[0].slice(0, 60),
        text: full.text,
        at: full.at,
        options: full.options || [],
      }];
    }
    pushSuper();
    return full;
  }

  function readBody(req) {
    return new Promise((resolve) => {
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => resolve(Buffer.concat(chunks)));
    });
  }

  const srv = http.createServer(async (req, res) => {
    const u = new URL(req.url || "/", "http://127.0.0.1");
    const p = u.pathname;
    if (p === "/api/events") {
      res.writeHead(200, {
        "Content-Type": "text/event-stream; charset=utf-8",
        "Cache-Control": "no-cache",
        Connection: "keep-alive",
      });
      sseClients.add(res);
      res.write(`event: state\ndata: ${JSON.stringify({ agents: [], machines: [{ id: "local", name: "hub", online: true, os: "linux", arch: "amd64" }] })}\n\n`);
      res.write(`event: super\ndata: ${JSON.stringify(buildSup())}\n\n`);
      req.on("close", () => sseClients.delete(res));
      return;
    }
    if (p === "/api/auth" || p === "/api/me" || p === "/api/session") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, authed: true, auth: false, account: "demo-account" }));
      return;
    }
    if (p === "/api/wb") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({
        enabled: true,
        groups: [{ id: "work", title: "工作" }],
        modules: [],
      }));
      return;
    }
    if (p === "/api/super") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(buildSup()));
      return;
    }
    if (p === "/api/super/settings") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ settings: { worker_machine: "", worker_kind: "codex", worker_model: "", worker_effort: "", worker_alias: "" } }));
      return;
    }
    if (p === "/api/super/aliases") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ machines: [], aliases: [] }));
      return;
    }
    if (p === "/api/super/timers") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ timers: [] }));
      return;
    }
    if (p === "/api/super/memory") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ files: [] }));
      return;
    }
    if (p === "/api/inbox") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ convs: [], unread: 0, extensions: [] }));
      return;
    }
    if (p === "/api/file" && req.method === "HEAD") {
      const targetPath = u.searchParams.get("path") || "";
      const uploadsFlag = u.searchParams.get("uploads") || "";
      fileHeadCalls.push({ path: targetPath, uploads: uploadsFlag });
      if (fileHeadOverrideStatus) {
        res.writeHead(fileHeadOverrideStatus);
        res.end();
        return;
      }
      if (deletedUploadPaths.has(targetPath)) {
        res.writeHead(404);
        res.end();
        return;
      }
      res.writeHead(200);
      res.end();
      return;
    }
    if (p === "/api/uploads" && req.method === "POST") {
      const buf = await readBody(req);
      const name = u.searchParams.get("name") || "file.txt";
      const uploadedPath = `/home/demo/.duomu/uploads/20261230/abc${++uploadSeq}-${name}`;
      uploadCalls.push({ name, machine: u.searchParams.get("machine") || "", size: buf.length, body: buf.toString("utf8"), path: uploadedPath });
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ path: uploadedPath, name, size: buf.length }));
      return;
    }
    if (p === "/api/super/say" && req.method === "POST") {
      const raw = (await readBody(req)).toString("utf8");
      const body = JSON.parse(raw || "{}");
      sayCalls.push(body);
      if (delayNextSayPromise) {
        const wait = delayNextSayPromise;
        delayNextSayPromise = null;
        await wait;
      }
      if (failNextSay) {
        const st = failNextSayStatus;
        failNextSay = false;
        failNextSayStatus = 500;
        res.writeHead(st, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: st >= 400 && st < 500 ? "请求被拒绝" : "模拟网络错误" }));
        return;
      }
      // Idempotency by client_id (matches real Hub)
      let existing = body.client_id && entries.find((e) => e.role === "user" && e.client_id === body.client_id);
      if (!existing) {
        const quoted = body.re ? entries.find((e) => e.id === body.re) : null;
        existing = {
          id: `e${++seq}`,
          client_id: body.client_id || "",
          role: "user",
          thread: "chat:main",
          text: body.text || "",
          at: new Date().toISOString(),
          ...(quoted ? { re: { entry: quoted.id, who: "Duomu", text: quoted.text } } : {}),
          ...(body.answer ? { answer: true } : {}),
          receipt: { state: "delivered", received: new Date().toISOString() },
        };
        entries = [...entries, existing];
        if (quoted) pending = pending.filter((x) => x.id !== quoted.id);
        if (!lostResponseNextSay) pushSuper();
      }
      if (lostResponseNextSay) {
        lostResponseNextSay = false;
        res.writeHead(500, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: "响应丢失" }));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, entry: existing.id, text: existing.text }));
      return;
    }
    if (p.startsWith("/api/")) {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true }));
      return;
    }

    const rel = p === "/" ? "index.html" : p.replace(/^\/+/, "");
    const full = path.join(WEB_DIR, rel);
    if (!full.startsWith(WEB_DIR) || !fs.existsSync(full) || fs.statSync(full).isDirectory()) {
      res.writeHead(404);
      res.end("not found");
      return;
    }
    res.writeHead(200, { "Content-Type": MIME[path.extname(full)] || "application/octet-stream" });
    if (rel === "index.html") res.end(pageWithScripts(WEB_DIR));
    else fs.createReadStream(full).pipe(res);
  });

  srv.unref(); // a test that fails before it closes the hub must not keep the whole file running
  return new Promise((resolve) => {
    srv.listen(0, "127.0.0.1", () => {
      const port = srv.address().port;
      resolve({
        url: `http://127.0.0.1:${port}`,
        sayCalls,
        uploadCalls,
        fileHeadCalls,
        deleteUploadPath: (pathStr) => { deletedUploadPaths.add(pathStr); },
        setFileHeadOverrideStatus: (code) => { fileHeadOverrideStatus = Number(code) || 0; },
        getEntries: () => entries,
        setRouterMachine: (name) => { routerMachine = name; },
        setFailNextSay: (v, status = 500) => { failNextSay = !!v; failNextSayStatus = status; },
        setLostResponseNextSay: (v) => { lostResponseNextSay = !!v; },
        holdNextSay: () => {
          delayNextSayPromise = new Promise((r) => { releaseDelayedSay = r; });
          return () => { const fn = releaseDelayedSay; releaseDelayedSay = null; fn?.(); };
        },
        pushEntry,
        pushSuper,
        closeAllSSE: () => {
          for (const res of sseClients) { try { res.end(); } catch {} }
          sseClients.clear();
        },
        close: () => new Promise((done) => {
          for (const res of sseClients) { try { res.end(); } catch {} }
          srv.close(() => done());
        }),
      });
    });
  });
}

export let browser;

before(async () => {
  if (!playwrightPath) return;
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});

after(async () => {
  await browser?.close();
});

// Opening parses the whole app, which takes most of this time on a runner that is
// already busy with other pages. It is no promise the product makes.
export const OPEN_MS = 30_000;

export async function openToday(hubUrl, { width = 390, height = 844, isMobile = true, hasTouch = true, theme = "light", lang = "zh" } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile,
    hasTouch,
    locale: lang === "en" ? "en-US" : "zh-CN",
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("console", (msg) => {
    if (msg.type() === "error" && !/status of (400|500)\b/.test(msg.text())) errors.push(msg.text());
  });
  await page.addInitScript(({ t, l }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(t));
    localStorage.setItem("duomu.lang", JSON.stringify(l));
    localStorage.removeItem("duomu.skin");
  }, { t: theme, l: lang });
  await page.goto(`${hubUrl}/#/wb`, { waitUntil: "domcontentloaded", timeout: OPEN_MS });
  await page.waitForSelector(".wb-cap-wrap", { timeout: OPEN_MS });
  return { context, page, errors };
}

export const TEXT = "先写的内容", LATER = "接着打的字", FILE = "note.txt", FILE_BODY = "attached-body";
export const KINDS = { text: { text: TEXT }, file: { file: true }, both: { text: TEXT, file: true } };
export const FILE_CHIP = ".wb-cap-files .file", INPUT = "[data-wb-cap-input]", SEND = "[data-wb-cap-send]";
export const BAD = ".wb-cap-expanded .pill.bad", DELIVERED = '.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]';
export const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

const SLOW_ANSWER_MS = 1200;

// Network faults, switched while a test runs. "hang" never answers.
async function faults(page) {
  const net = { upload: "", head: "", say: "" };
  const gate = {};
  net.release = (name) => { net[name] = ""; gate[name]?.splice(0).forEach((go) => go()); };
  const wait = (name) => new Promise((resolve) => (gate[name] ||= []).push(resolve));
  const handle = (name) => async (route) => {
    const mode = net[name];
    if (name === "head" && route.request().method() !== "HEAD") return route.continue();
    if (mode === "fail") return route.fulfill({ status: 503, json: { error: "暂时不可用" } });
    if (mode === "refuse") return route.fulfill({ status: 400, json: { error: "请求被拒绝" } });
    if (mode === "hang") return undefined;
    if (mode === "lose") { await route.fetch(); return undefined; }
    if (mode === "hold") await wait(name);
    if (mode === "slow") await pause(SLOW_ANSWER_MS);
    return route.continue().catch(() => {});
  };
  await page.route("**/api/uploads?**", handle("upload"));
  await page.route("**/api/file?**", handle("head"));
  await page.route("**/api/super/say", handle("say"));
  return net;
}

export async function lossPage(hub, { context: shared, timeout = 0 } = {}) {
  const context = shared || await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, locale: "zh-CN", serviceWorkers: "block" });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  if (timeout) await page.addInitScript((ms) => { const real = AbortSignal.timeout.bind(AbortSignal); AbortSignal.timeout = (n) => real(n === 60_000 ? ms : n); }, timeout);
  const net = await faults(page);
  await page.goto(`${hub.url}/#/wb`, { waitUntil: "domcontentloaded", timeout: OPEN_MS });
  await page.waitForSelector(".wb-cap-wrap", { timeout: OPEN_MS });
  return { context, page, net };
}

export async function compose(page, kind, { settle = true } = {}) {
  if (await page.locator("[data-wb-cap-open]").count()) await page.click("[data-wb-cap-open]");
  if (KINDS[kind].file) {
    const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.click("[data-wb-cap-attach]")]);
    await chooser.setFiles({ name: FILE, mimeType: "text/plain", buffer: Buffer.from(FILE_BODY) });
    if (settle) await page.waitForSelector(`${FILE_CHIP}:not(.busy)`);
  }
  if (KINDS[kind].text) await page.fill(INPUT, KINDS[kind].text);
}
export const typeLater = async (page, text = LATER) => {
  await page.locator(INPUT).focus();
  await page.keyboard.press("Control+End");
  await page.keyboard.type(text);
};
export const press = (page) => page.locator(INPUT).press("Enter");
export const reload = async (page) => {
  await pause(150);
  await page.reload({ waitUntil: "domcontentloaded", timeout: OPEN_MS });
  await page.waitForSelector(".wb-cap-wrap", { timeout: OPEN_MS });
  await pause(350);
};
export const box = (page) => page.evaluate(() => {
  const root = document.querySelector(".wb-cap-wrap");
  return {
    text: root.querySelector("[data-wb-cap-input]")?.value || "",
    files: [...root.querySelectorAll(".wb-cap-files .file .fn")].map((e) => e.textContent),
  };
});
// Messages the hub holds, with the bytes behind each attachment path.
export const received = (hub) => hub.getEntries().filter((e) => e.role === "user").map((e) => {
  const [text, list = ""] = e.text.startsWith("附件：\n") ? ["", e.text.slice(4)] : e.text.split("\n\n附件：\n");
  return { text, files: list.split("\n").filter(Boolean).map((p) => hub.uploadCalls.find((u) => u.path === p)?.body ?? `missing ${p}`) };
});
export const message = (kind, later = "") => ({
  text: [KINDS[kind].text, later].filter(Boolean).join("\n"), files: KINDS[kind].file ? [FILE_BODY] : [],
});
export const unsent = (kind, later = "") => ({ text: message(kind, later).text, files: KINDS[kind].file ? [FILE] : [] });
export const later = { text: LATER, files: [] }, empty = { text: "", files: [] };
