import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB_DIR = path.join(ROOT, "web");
const I18N_FILES = [
  "i18n.js",
  "i18n-core.js",
  "i18n-chat.js",
  "i18n-search.js",
  "i18n-prompt-library.js",
  "i18n-prompt-buttons.js",
  "i18n-share-card.js",
  "i18n-feedback.js",
  "i18n-sessions.js",
  "i18n-settings.js",
  "i18n-ha.js",
  "i18n-automation.js",
  "i18n-stats.js",
  "i18n-reader.js",
  "i18n-ext.js",
  "i18n-triggers.js",
  "i18n-inbox.js",
  "i18n-inbox-ext.js",
  "i18n-workbench.js",
  "i18n-kb.js",
  "i18n-server.js",
];

function makeStorage(initial = {}) {
  const store = new Map(Object.entries(initial));
  return {
    getItem(k) { return store.has(k) ? store.get(k) : null; },
    setItem(k, v) { store.set(k, String(v)); },
    removeItem(k) { store.delete(k); },
    _map: store,
  };
}

function makeFakeElement(tag = "div", attrs = {}) {
  const map = new Map(Object.entries(attrs));
  const cls = new Set();
  const children = [];
  const el = {
    tagName: tag.toUpperCase(),
    dataset: {},
    textContent: "",
    innerHTML: "",
    title: "",
    tabIndex: 0,
    firstChild: null,
    childNodes: children,
    classList: {
      add(...xs) { xs.forEach((x) => cls.add(x)); },
      remove(...xs) { xs.forEach((x) => cls.delete(x)); },
      toggle(x, on) { if (on === undefined) { cls.has(x) ? cls.delete(x) : cls.add(x); } else if (on) cls.add(x); else cls.delete(x); },
      contains(x) { return cls.has(x); },
    },
    getAttribute(k) { return map.has(k) ? map.get(k) : null; },
    setAttribute(k, v) { map.set(k, String(v)); },
    insertBefore(node, ref) {
      const idx = ref ? children.indexOf(ref) : children.length;
      children.splice(idx < 0 ? 0 : idx, 0, node);
      el.firstChild = children[0] || null;
      return node;
    },
  };
  return el;
}

function createI18nEnv({
  language = "zh-CN",
  languages = ["zh-CN"],
  stored = {},
  intlLocale = "zh-CN",
  elementsBySelector = {},
} = {}) {
  const storage = makeStorage(stored);
  const htmlEl = { lang: "zh-CN", dataset: {} };
  const doc = {
    documentElement: htmlEl,
    body: {},
    title: "Duomu",
    createTextNode(v) { return { nodeType: 3, nodeValue: v }; },
    querySelectorAll(sel) { return elementsBySelector[sel] || []; },
    querySelector(sel) {
      const list = elementsBySelector[sel];
      return Array.isArray(list) ? (list[0] || null) : (list || null);
    },
  };
  const ctx = {
    window: null,
    globalThis: null,
    document: doc,
    navigator: { language, languages },
    localStorage: storage,
    Intl: {
      DateTimeFormat: function DateTimeFormat(loc, opts) {
        if (loc === undefined && opts === undefined) {
          return {
            resolvedOptions: () => ({ locale: intlLocale }),
            format: (d) => new Intl.DateTimeFormat(intlLocale).format(d),
          };
        }
        return new Intl.DateTimeFormat(loc ?? intlLocale, opts);
      },
      NumberFormat: Intl.NumberFormat,
    },
    console,
    URL,
    Date,
    RegExp,
    Map,
    Set,
    Array,
    Object,
    String,
    Number,
    Boolean,
    JSON,
    Math,
    Promise,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  for (const file of I18N_FILES) {
    vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), ctx, { filename: file });
  }
  return { ctx, I: ctx.DuomuI18n, storage, doc, htmlEl };
}

test("dictionary integrity: parity, placeholders, no duplicates, no stray CJK in en, all referenced keys exist", () => {
  const { ctx } = createI18nEnv();
  const dict = {};
  const dups = [];
  const bad = [];
  const probe = {
    window: null,
    globalThis: null,
    document: { documentElement: { lang: "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null },
    navigator: { language: "zh-CN", languages: ["zh-CN"] },
    localStorage: makeStorage(),
    Intl,
    console,
    DuomuI18n: {
      add(entries) {
        for (const [k, v] of Object.entries(entries || {})) {
          if (!Array.isArray(v) || v.length !== 2 || typeof v[0] !== "string" || typeof v[1] !== "string" || !v[0] || !v[1]) {
            bad.push({ k, v });
          }
          if (Object.prototype.hasOwnProperty.call(dict, k)) dups.push(k);
          dict[k] = v;
        }
      },
      registerLocalizers() {},
      applyDOM() {},
    },
  };
  probe.window = probe;
  probe.globalThis = probe;
  vm.createContext(probe);
  for (const file of I18N_FILES.slice(1)) {
    vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), probe, { filename: file });
  }

  assert.ok(Object.keys(dict).length >= 1000, `expected >=1000 dictionary keys, got ${Object.keys(dict).length}`);
  assert.deepEqual(bad, [], "every entry must be a non-empty [zh, en] tuple");
  assert.deepEqual(dups, [], "dictionary keys must not be duplicated across i18n-*.js");

  const placeholderMismatches = [];
  const strayCjk = [];
  for (const [k, [zh, en]] of Object.entries(dict)) {
    const zp = [...new Set([...zh.matchAll(/\{([a-zA-Z0-9_]+)\}/g)].map((m) => m[1]))].sort().join(",");
    const ep = [...new Set([...en.matchAll(/\{([a-zA-Z0-9_]+)\}/g)].map((m) => m[1]))].sort().join(",");
    if (zp !== ep) placeholderMismatches.push({ k, zp, ep });
    if (/[\u4e00-\u9fff]/.test(en) && k !== "prefs.langZh" && k !== "login.langZh") {
      strayCjk.push({ k, en });
    }
  }
  assert.deepEqual(placeholderMismatches, [], "zh and en must share identical {var} placeholders");
  assert.deepEqual(strayCjk, [], "en strings must not contain stray CJK characters");

  // Verify every static data-i18n* attribute in web/index.html and every literal t()/tx() key in web/*.js exists.
  const usedKeys = new Map();
  const addUse = (k, src) => {
    if (!usedKeys.has(k)) usedKeys.set(k, new Set());
    usedKeys.get(k).add(src);
  };
  for (const shellFile of ["index.html", "shell-views.js", "shell-dialogs.js"]) {
    const html = fs.readFileSync(path.join(WEB_DIR, shellFile), "utf8");
    for (const m of html.matchAll(/data-i18n(?:-[a-z]+)?="([^"]+)"/g)) addUse(m[1], `web/${shellFile}`);
  }
  for (const fname of fs.readdirSync(WEB_DIR).filter((f) => f.endsWith(".js") && !f.startsWith("i18n"))) {
    const src = fs.readFileSync(path.join(WEB_DIR, fname), "utf8");
    for (const m of src.matchAll(/(?:DuomuI18n\??\.t|\btx)\(\s*"([a-zA-Z0-9_.-]+)"\s*[,)]/g)) {
      if (!m[1].endsWith(".")) addUse(m[1], `web/${fname}`);
    }
  }
  const missing = [];
  for (const [k, locs] of usedKeys.entries()) {
    if (!Object.prototype.hasOwnProperty.call(dict, k)) missing.push({ k, locs: [...locs] });
  }
  assert.deepEqual(missing, [], "every referenced i18n key must exist in the dictionary");
  assert.equal(ctx.DuomuI18n.getLang(), "zh");
});

test("language detection, auto/zh/en switching, persistence, interpolation, fallback and onChange", () => {
  // English system locale in auto mode resolves to en
  const enEnv = createI18nEnv({ language: "en-US", languages: ["en-US"], intlLocale: "en-US" });
  assert.equal(enEnv.I.getPref(), "auto");
  assert.equal(enEnv.I.getLang(), "en");
  assert.equal(enEnv.I.isEn(), true);
  assert.equal(enEnv.htmlEl.lang, "en");
  assert.equal(enEnv.htmlEl.dataset.lang, "en");
  assert.equal(enEnv.htmlEl.dataset.langPref, "auto");

  // Non-Chinese locale (e.g. ja-JP) falls back to en per spec
  const jaEnv = createI18nEnv({ language: "ja-JP", languages: ["ja-JP"], intlLocale: "ja-JP" });
  assert.equal(jaEnv.I.getLang(), "en");

  // Traditional Chinese resolves to zh
  const twEnv = createI18nEnv({ language: "zh-TW", languages: ["zh-TW"], intlLocale: "zh-TW" });
  assert.equal(twEnv.I.getLang(), "zh");
  assert.equal(twEnv.htmlEl.lang, "zh-CN");

  // Stored preference overrides system locale
  const storedEnv = createI18nEnv({
    language: "zh-CN",
    stored: { "duomu.lang": JSON.stringify("en") },
  });
  assert.equal(storedEnv.I.getPref(), "en");
  assert.equal(storedEnv.I.getLang(), "en");

  // setLang persists, fires onChange, and supports unsubscribe
  const events = [];
  const off = storedEnv.I.onChange((ev) => events.push([ev.lang, ev.pref]));
  storedEnv.I.setLang("zh");
  assert.equal(storedEnv.I.getLang(), "zh");
  assert.equal(storedEnv.I.getPref(), "zh");
  assert.equal(storedEnv.storage.getItem("duomu.lang"), JSON.stringify("zh"));
  assert.equal(storedEnv.htmlEl.lang, "zh-CN");
  assert.deepEqual(events, [["zh", "zh"]]);

  storedEnv.I.setLang("en");
  assert.equal(storedEnv.I.t("side.onlineComputers", { online: 2, total: 3 }), "2/3 online");
  assert.equal(storedEnv.I.t("nonexistent.key"), "nonexistent.key");

  off();
  storedEnv.I.setLang("auto");
  assert.equal(events.length, 2, "unsubscribed listener must not be called");
  assert.equal(storedEnv.I.getPref(), "auto");
  assert.equal(storedEnv.I.getLang(), "zh");
});

test("applyDOM updates text, html, placeholder, title, aria, lead text, pick-title, router-restart and login-lang", () => {
  const txtEl = makeFakeElement("span", { "data-i18n": "common.save" });
  const htmlEl = makeFakeElement("p", { "data-i18n-html": "login.hint" });
  const phEl = makeFakeElement("input", { "data-i18n-placeholder": "login.placeholder" });
  const titleEl = makeFakeElement("button", { "data-i18n-title": "common.closeEsc" });
  const ariaEl = makeFakeElement("button", { "data-i18n-aria": "side.collapse" });
  const leadEl = makeFakeElement("button", { "data-i18n-lead": "common.send" });
  leadEl.insertBefore({ nodeType: 3, nodeValue: "发送 " }, null);
  const pickEl = makeFakeElement("select", { "data-i18n-pick-title": "ie.width" });
  const restartEl = makeFakeElement("button", { "data-act": "router-restart" });
  restartEl.textContent = "强制重启 Duomu";
  const zhRadio = makeFakeElement("button");
  zhRadio.dataset.langOpt = "zh";
  const enRadio = makeFakeElement("button");
  enRadio.dataset.langOpt = "en";

  const { I } = createI18nEnv({
    elementsBySelector: {
      "[data-i18n]": [txtEl],
      "[data-i18n-html]": [htmlEl],
      "[data-i18n-placeholder]": [phEl],
      "[data-i18n-title]": [titleEl],
      "[data-i18n-aria]": [ariaEl],
      "[data-i18n-lead]": [leadEl],
      "[data-i18n-pick-title]": [pickEl],
      '#duomu-menu [data-act="router-restart"]': [restartEl],
      ".login-lang [data-lang-opt]": [zhRadio, enRadio],
    },
  });

  I.setLang("en");
  assert.equal(txtEl.textContent, "Save");
  assert.match(htmlEl.innerHTML, /Phone:/);
  assert.equal(phEl.getAttribute("placeholder"), "Pairing code or access token");
  assert.equal(titleEl.title, "Close (Esc)");
  assert.equal(ariaEl.getAttribute("aria-label"), "Collapse sidebar");
  assert.equal(leadEl.firstChild.nodeValue, "Send ");
  assert.equal(pickEl.dataset.title, "Stroke width");
  assert.equal(restartEl.textContent, "Force restart Duomu");
  assert.equal(enRadio.classList.contains("on"), true);
  assert.equal(enRadio.getAttribute("aria-checked"), "true");
  assert.equal(zhRadio.getAttribute("aria-checked"), "false");
});

test("server localizers preserve zh and translate quota, event and server strings in en", () => {
  const { I } = createI18nEnv();
  assert.equal(I.localizeQuotaText("订阅用量"), "订阅用量");
  assert.equal(I.localizeEventText("定时触发：早报"), "定时触发：早报");
  assert.equal(I.localizeServerText("对话框已变化"), "对话框已变化");

  I.setLang("en");
  assert.equal(I.localizeQuotaText("订阅用量"), "Subscription usage");
  assert.equal(I.localizeQuotaText("可用"), "Available");
  assert.equal(I.localizeQuotaText("受限"), "Limited");
  assert.equal(I.localizeQuotaText("耗尽"), "Exhausted");
  assert.equal(I.localizeQuotaText("剩 99% ($2.43 / $483.87)"), "99% left ($2.43 / $483.87)");
  assert.equal(I.localizeQuotaText("用 1% ($2.43 / $483.87)"), "1% used ($2.43 / $483.87)");
  assert.equal(I.localizeQuotaText("已扫描 3 台在线电脑"), "Scanned 3 online computers");
  assert.equal(I.localizeQuotaText("剩余 82%（已用 18%）"), "82% left (18% used)");
  assert.equal(I.localizeQuotaText("读 1.2M / 写 340K"), "Read 1.2M / Write 340K");
  assert.equal(I.localizeEventText("Duomu 正在重启…"), "Duomu is restarting…");
  assert.equal(I.localizeEventText("定时触发：早报"), "Timer triggered: 早报");
  assert.equal(I.localizeServerText("对话框已变化"), "The dialog has changed");
  assert.equal(I.localizeServerText("配对码无效或已过期"), "Pairing code is invalid or expired");
});

test("directory sync notices are English in en, with file and computer names untouched", () => {
  const { I } = createI18nEnv();
  const conflict = "目录同步发现 2 份文件在两台电脑上改得不一样，两份都留着，需要合并：\n- router/memory/周报.md：原位置是 主服 的版本，书房 Mac 的版本在 router/.conflicts/ab/memory/周报.md\n- router/memory/b.md：在 主服 上被删，但 mac 上改过，已留下改过的版本\n- 另有 3 份";
  const skipped = "目录同步跳过了 1 份超过 75 MB 的文件，两边都保持原样：\n- mac 上的 router/memory/big.bin（200 MB）";
  const full = "主服 的磁盘空间不足，目录同步已暂停。请清理这台电脑，之后每 10 分钟自动再试。";
  const fullLarge = "mac 的磁盘空间不足，超过 4 MB 的文件暂停同步，其余文件照常。请清理这台电脑，之后每 10 分钟自动再试。";
  const io = "mac 读写文件出错，目录同步连续 3 次没有完成。请检查这台电脑的磁盘和目录权限，恢复后会自动继续。";
  for (const text of [conflict, skipped, full, fullLarge, io]) assert.equal(I.localizeEventText(text), text);

  I.setLang("en");
  assert.equal(I.localizeEventText(conflict), "Directory sync: 2 files were edited on both computers. Both versions are kept and need merging:\n- router/memory/周报.md: has the version from Primary; the one from 书房 Mac is in router/.conflicts/ab/memory/周报.md\n- router/memory/b.md: deleted on Primary but edited on mac; the edited version is kept\n- and 3 more");
  assert.equal(I.localizeEventText(skipped), "Directory sync skipped 1 file over 75 MB. Both computers keep what they have:\n- router/memory/big.bin on mac (200 MB)");
  assert.equal(I.localizeEventText(full), "Primary is out of disk space. Directory sync is paused. Free up space there; it retries every 10 minutes.");
  assert.equal(I.localizeEventText(full.replace("主服", "主站")), I.localizeEventText(full));
  assert.equal(I.localizeEventText(io), "mac cannot read or write files. Directory sync failed 3 times in a row. Check the disk and folder permissions there; it resumes by itself.");
  assert.equal(I.localizeEventText(fullLarge), "mac is out of disk space. Files over 4 MB are paused, the rest still sync. Free up space there; it retries every 10 minutes.");
});

test("key modules render clean English copy without CJK residue when lang=en", () => {
  const { ctx, I } = createI18nEnv({ language: "en-US", languages: ["en-US"], intlLocale: "en-US" });
  I.setLang("en");

  const run = (file) => vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), ctx, { filename: file });
  run("icons.js");
  run("markdown.js");
  run("rich-content.js");
  run("machines.js");
  run("topics.js");
  run("diagnostics.js");
  run("html-selection.js");
  run("file-quotes.js");
  run("worker-turn-files.js");

  // machines.js
  const machHtml = ctx.duomuMachines.options(
    [
      { id: "", name: "hub", local: true, os: "darwin/arm64" },
      { id: "m2", name: "mac", online: false, os: "linux/amd64" },
    ],
    { cur: "", def: "", isUp: (m) => m.local || !!m.online },
  );
  assert.match(machHtml, /Apple Silicon/);
  assert.match(machHtml, /Default/);
  assert.match(machHtml, /Offline/);
  assert.doesNotMatch(machHtml, /离线|默认|芯片/);

  // topics.js
  assert.equal(ctx.duomuTopics.STATE_LABEL.pending, "Needs decision");
  assert.equal(ctx.duomuTopics.STATE_LABEL.doing, "In progress");
  assert.equal(ctx.duomuTopics.STATE_LABEL.done, "Done");

  // diagnostics.js
  const diagHtml = ctx.duomuDiagnostics.render(
    { id: "mac", name: "macbook" },
    {
      open: new Set(),
      report: {
        at: new Date().toISOString(),
        ms: 320,
        checks: [
          { id: "heartbeat", state: "ok", value: "38 ms", evidence: [["方式", "Hub"]] },
          { id: "proxy", state: "bad", value: "timeout", cause: "proxy-connect", evidence: [["地址", "127.0.0.1:7890"]] },
        ],
      },
    },
    { esc: (s) => String(s ?? ""), bytesText: (n) => String(n), updateCmd: () => "collie update" },
  );
  assert.match(diagHtml, /Connectivity/);
  assert.match(diagHtml, /HTTPS proxy/);
  assert.doesNotMatch(diagHtml, /连通|端口可达|代理无响应/);

  // file-quotes.js: wire format preserved, rendered badge localized
  const formatted = ctx.duomuFileQuotes.format([
    { node: "devbox", path: "/a/b.go", a: 10, b: 12, version: "abcdef1", text: "line", at: Date.now() },
  ]);
  assert.match(formatted, /\[引用 1\]/);
  const rendered = ctx.duomuFileQuotes.renderSent(formatted);
  assert.match(rendered.html, /Lines 10–12/);

  // worker-turn-files.js
  const receipt = ctx.duomuWorkerTurns.receipt({
    files: [{ path: "web/i18n.js", added: 10, removed: 2, tool: "Edit" }],
  });
  assert.match(receipt, /Changed this turn/);
  assert.match(receipt, /1 file/);
  assert.doesNotMatch(receipt, /本轮改动/);
  const diffHtml = ctx.duomuWorkerTurns.dialogHTML([
    { path: "web/i18n.js", added: 10, removed: 2, lines: ["@@ -1 +1 @@", "-a", "+b"] },
    { path: "web/app.js", added: 4, removed: 1, lines: ["@@ -2 +2 @@", "-c", "+d"] },
  ], 0, false);
  assert.match(diffHtml, /Turn file diff/);
  assert.match(diffHtml, /Expand all/);
  assert.match(diffHtml, /Quote to composer/);
  assert.match(diffHtml, /From this turn(?:&#39;|')s tool log/);
  assert.doesNotMatch(diffHtml, /[\u4e00-\u9fff]/);
  const diffAllOpen = ctx.duomuWorkerTurns.dialogHTML([
    { path: "web/i18n.js", added: 10, removed: 2, lines: ["@@ -1 +1 @@", "-a", "+b"] },
    { path: "web/app.js", added: 4, removed: 1, lines: ["@@ -2 +2 @@", "-c", "+d"] },
  ], 0, false, { openFiles: new Set([0, 1]) });
  assert.match(diffAllOpen, /Collapse all/);
  assert.doesNotMatch(diffAllOpen, /[\u4e00-\u9fff]/);

  // compact multi-bucket pending bar labels (P1-3)
  assert.equal(I.t("chat.pendingConfirmShort"), "Confirm");
  assert.equal(I.t("chat.pendingReplyShort"), "Reply");
  assert.equal(I.t("chat.pendingPinnedShort"), "Pinned");
});

test("shell brand titles use Duomu while assistant persona stays Duomu", () => {
  const { I, doc } = createI18nEnv({ language: "zh-CN", languages: ["zh-CN"] });
  doc.title = "Duomu";
  I.applyDOM();
  assert.equal(doc.title, "Duomu");
  assert.equal(I.t("app.title"), "Duomu");
  assert.equal(I.t("demo.title"), "Duomu 演示");
  assert.equal(I.t("side.chatDuomu"), "和 Duomu 对话");
  assert.equal(I.t("common.updateAvailableBar"), "Duomu 有新版本，点这里刷新");
  assert.equal(I.t("dev.updateAskTitle", { name: "mac" }), "更新「mac」上的 Duomu？");
  assert.equal(I.t("dev.updateNoteTitle", { ver: "v2026.1208.15", names: "mac" }), "Duomu v2026.1208.15 已发布，可以更新：mac（看「设备」页）");
  assert.equal(I.t("reader.noHub"), "找不到文件所在的 Duomu");
  assert.equal(I.t("reader.backHomeTitle"), "返回 Duomu 主界面");
  assert.equal(I.t("dir.unsupported"), "文件夹所在的 Duomu 版本暂不支持目录预览");
  assert.equal(I.t("dir.deniedDetail"), "请确认 Duomu 在这台电脑上有读取权限。");
  assert.equal(I.t("launch.updateTargetHub"), "目标 Duomu 需要更新后才能核对启动目录");
  assert.equal(I.t("wb.backDuomu"), "回到 Duomu");
  assert.equal(I.t("wb.srcLink"), "Duomu 页面");
  assert.equal(I.t("wb.addNoLinks"), "都已经添加了");
  assert.equal(I.t("wb.extIncompat"), "更新 Duomu 后就能看");
  assert.equal(I.t("set.notifyActiveHint"), "你正开着 Duomu 的网页时不推");
  assert.equal(I.t("disk.oldTitle"), "这台电脑的 Duomu 还不会扫描目录");
  assert.equal(I.t("diag.oldTitle"), "这台电脑的 Duomu 还不会自检");
  assert.equal(I.t("diag.oldVerFallback"), "旧版 Duomu");
  assert.equal(I.t("ctx.oldVersion"), "这台电脑的 Duomu 版本可能较旧");
  assert.equal(I.t("evt.delScopeDuomu"), " Duomu 中的");

  I.setLang("en");
  assert.equal(doc.title, "Duomu");
  assert.equal(I.t("demo.title"), "Duomu Demo");
  assert.equal(I.t("side.chatDuomu"), "Chat with Duomu");
  assert.equal(I.t("common.updateAvailableBar"), "A new version of Duomu is available. Click to reload");
  assert.equal(I.t("dev.updateAskTitle", { name: "mac" }), 'Update Duomu on "mac"?');
  assert.equal(I.t("dev.updateNoteTitle", { ver: "v2026.1208.15", names: "mac" }), "Duomu v2026.1208.15 available for: mac (see Devices)");
  assert.equal(I.t("reader.noHub"), "Cannot find the Duomu hub for this file");
  assert.equal(I.t("reader.backHome"), "Back to Duomu");
  assert.equal(I.t("reader.backHomeTitle"), "Back to Duomu");
  assert.equal(I.t("dir.unsupported"), "This computer's Duomu version does not support directory preview yet");
  assert.equal(I.t("dir.deniedDetail"), "Ensure Duomu has read permission on this computer.");
  assert.equal(I.t("launch.updateTargetHub"), "Target Duomu needs an update to validate the launch directory");
  assert.equal(I.t("wb.backDuomu"), "Back to Duomu");
  assert.equal(I.t("wb.srcLink"), "Duomu page");
  assert.equal(I.t("wb.addNoLinks"), "Everything is already added");
  assert.equal(I.t("wb.extIncompat"), "Update Duomu to see this");
  assert.equal(I.t("set.notifyActiveHint"), "Suppressed while Duomu is open in front of you");
  assert.equal(I.t("disk.oldTitle"), "Duomu on this computer doesn't support disk scan yet");
  assert.equal(I.t("diag.oldTitle"), "Duomu on this computer doesn't support diagnostics yet");
  assert.equal(I.t("diag.oldVerFallback"), "an older Duomu");
  assert.equal(I.t("ctx.oldVersion"), "Duomu on this computer may be outdated");
  assert.equal(I.t("evt.delScopeDuomu"), " in Duomu");
  assert.equal(I.t("set.notifyNormal"), "Also push Duomu replies");
  assert.equal(I.t("wb.askDuomu"), "Ask Duomu");

  // HTML/shell markup attributes and JS fallbacks stay aligned with Duomu shell naming.
  const indexHtml = fs.readFileSync(path.join(WEB_DIR, "index.html"), "utf8");
  const shellViews = fs.readFileSync(path.join(WEB_DIR, "shell-views.js"), "utf8");
  const autoSettings = fs.readFileSync(path.join(WEB_DIR, "app-automation-settings.js"), "utf8");
  const launcher = fs.readFileSync(path.join(WEB_DIR, "app-launcher.js"), "utf8");
  const dirJs = fs.readFileSync(path.join(WEB_DIR, "app-file-directory.js"), "utf8");
  assert.doesNotMatch(indexHtml, /Collie 页面|回到 Collie|只在 Collie 保留/);
  assert.match(indexHtml, /data-wb-add-source="link" data-i18n="wb\.srcLink">Duomu 页面/);
  assert.match(indexHtml, /data-wb-web-source="link"[^>]*>Duomu 页面/);
  assert.match(shellViews, /id="rv-home"[^>]*title="返回 Duomu 主界面"/);
  assert.match(autoSettings, /你正开着 Duomu 的网页时不推/);
  assert.match(launcher, /目标 Duomu 需要更新后才能核对启动目录/);
  assert.match(dirJs, /文件夹所在的 Duomu 版本暂不支持目录预览/);

  const demoJs = fs.readFileSync(path.join(ROOT, "scripts", "demo", "demo.js"), "utf8");
  assert.match(demoJs, /把常用网页和 Duomu 的页面钉在一处/);
  assert.match(demoJs, /在 Duomu 里读过的同步为飞书已读/);
  assert.match(demoJs, /显示在 Duomu 的微信会话中/);
  assert.match(demoJs, /「已处理」只在 Duomu 保留 30 天/);
  assert.match(demoJs, /Duomu 隧道往返/);
  assert.match(demoJs, /Duomu 进程的代理环境/);
  assert.match(demoJs, /将飞书自建应用机器人接入 Duomu，支持私聊、群提及、回复与私聊确认卡。/);
  assert.doesNotMatch(demoJs, /把常用网页和 Collie 的页面|在 Collie 里读过的同步为|显示在 Collie 的微信会话中|只在 Collie 保留 30 天|Collie 隧道往返|Collie 进程的代理环境|将飞书自建应用机器人接入 Collie/);
});

test("has() reports known vs missing keys and applyDOM preserves original content on missing keys", () => {
  const txtEl = makeFakeElement("span", { "data-i18n": "shareCard.doesNotExist" });
  txtEl.textContent = "保留原文";
  const titleEl = makeFakeElement("button", { "data-i18n-title": "shareCard.alsoMissing" });
  titleEl.title = "原始标题";
  const { I } = createI18nEnv({
    elementsBySelector: {
      "[data-i18n]": [txtEl],
      "[data-i18n-title]": [titleEl],
    },
  });

  assert.equal(I.has("common.save"), true);
  assert.equal(I.has("shareCard.doesNotExist"), false);

  I.applyDOM();
  // Missing keys must not overwrite existing text/attributes with raw keys.
  assert.equal(txtEl.textContent, "保留原文");
  assert.equal(titleEl.title, "原始标题");

  // A known key still translates normally.
  const known = makeFakeElement("span", { "data-i18n": "common.save" });
  const env2 = createI18nEnv({ elementsBySelector: { "[data-i18n]": [known] } });
  env2.I.applyDOM();
  assert.equal(known.textContent, "保存");
});

test("dictionary version bumps on add and invalidates language-keyed render caches", () => {
  const { I } = createI18nEnv();
  const before = I.dictVersion();
  assert.equal(typeof before, "number");
  I.add({ "probe.lazyKey": ["中文", "English"] });
  assert.equal(I.dictVersion(), before + 1);
  assert.equal(I.has("probe.lazyKey"), true);
  // Adding nothing meaningful does not bump the version.
  const after = I.dictVersion();
  I.add(null);
  assert.equal(I.dictVersion(), after);
});

test("block export shareCard keys are in the preloaded chat dictionary without the lazy one", () => {
  // Build an engine that loads only i18n.js + the preloaded chat dictionary,
  // deliberately excluding i18n-share-card.js.
  const htmlEl = { lang: "en", dataset: {} };
  const ctx = {
    window: null, globalThis: null,
    document: { documentElement: htmlEl, body: {}, title: "x", querySelectorAll: () => [], querySelector: () => null },
    navigator: { language: "en-US", languages: ["en-US"] },
    localStorage: makeStorage(),
    Intl: { DateTimeFormat: () => ({ resolvedOptions: () => ({ locale: "en-US" }) }) },
    console, URL, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise,
  };
  ctx.window = ctx; ctx.globalThis = ctx;
  vm.createContext(ctx);
  for (const file of ["i18n.js", "i18n-chat.js"]) {
    vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), ctx, { filename: file });
  }
  const I = ctx.DuomuI18n;
  I.setLang("en");
  for (const key of ["shareCard.blockExport", "shareCard.codeModalTitle", "shareCard.diagramModalTitle", "shareCard.tableModalTitle"]) {
    assert.equal(I.has(key), true, `${key} must be preloaded`);
    assert.doesNotMatch(I.t(key), /^shareCard\./, `${key} must resolve to real copy, not a raw key`);
  }
  assert.equal(I.t("shareCard.blockExport"), "Image");
  assert.equal(I.t("shareCard.codeModalTitle"), "Export code image");
  // The always-visible message action and its failure copy must translate even
  // before the lazy share-card dictionary loads (or when that load fails).
  assert.equal(I.has("shareCard.btnTitle"), true);
  assert.equal(I.t("shareCard.btnTitle"), "Export image");
  assert.equal(I.has("shareCard.loadFail"), true);
  assert.doesNotMatch(I.t("shareCard.loadFail"), /^shareCard\./);
  // The preloaded keys live in one dictionary: the lazy file must not keep a
  // second definition that could drift out of sync.
  const lazyDict = fs.readFileSync(path.join(WEB_DIR, "i18n-share-card.js"), "utf8");
  for (const key of ["shareCard.btnTitle", "shareCard.loadFail", "shareCard.blockExport",
    "shareCard.codeModalTitle", "shareCard.diagramModalTitle", "shareCard.tableModalTitle"]) {
    assert.doesNotMatch(lazyDict, new RegExp(`"${key.replace(/\./g, "\\.")}"`), `${key} must be defined only in the preloaded dictionary`);
  }
});
