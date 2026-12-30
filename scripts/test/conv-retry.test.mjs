import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (f) => readFileSync(new URL("../../web/" + f, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const hasChinese = (s) => /[\u4e00-\u9fff]/.test(String(s || ""));

function loadI18n(lang = "zh") {
  const dict = {};
  const ctx = { globalThis: {} };
  ctx.globalThis.DuomuI18n = {
    add(entries) { Object.assign(dict, entries); },
    t(key, vars, fallback) {
      const pair = dict[key];
      let out = pair ? pair[lang === "en" ? 1 : 0] : (fallback ?? key);
      if (vars) out = String(out).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? ""));
      return out;
    },
    isEn: () => lang === "en",
  };
  vm.runInNewContext(readWeb("i18n-core.js"), ctx);
  vm.runInNewContext(readWeb("i18n-chat.js"), ctx);
  return ctx.globalThis.DuomuI18n;
}

function loadRecovery(lang = "zh") {
  const i18n = loadI18n(lang);
  const ctx = vm.createContext({ window: {}, globalThis: {}, DuomuI18n: i18n, Date, console });
  ctx.globalThis = ctx;
  ctx.globalThis.DuomuI18n = i18n;
  vm.runInContext(readWeb("router-recovery.js"), ctx);
  return { recovery: ctx.window.duomuRouterRecovery, i18n };
}

function loadCrew(workers, agents, lang = "zh") {
  const i18n = loadI18n(lang);
  const shared = {
    esc,
    ico: (name) => `<svg data-icon="${name}"></svg>`,
    ROUTER: "collie",
    sup: { workers },
    state: { agents, shells: [] },
    KIND_LABEL: { claude: "Claude", codex: "Codex", antigravity: "Antigravity" },
    STATUS_LABEL: {
      idle: i18n.t("status.idle"), working: i18n.t("status.working"),
      blocked: i18n.t("status.blocked"), done: i18n.t("status.done"),
      retrying: i18n.t("status.retrying"), error: i18n.t("status.error"),
    },
    isLocalRouter: (a) => !!a.is_router && !a.hub,
    tilde: (p) => String(p || ""),
  };
  const ctx = {
    window: null, globalThis: null, DuomuI18n: i18n,
    document: { hidden: false, addEventListener() {} },
    navigator: {},
    location: { hash: "#/duomu", origin: "https://conv.test" },
    addEventListener() {},
    setInterval: () => 0,
    duomuIcons: { svg: (name) => `<svg data-icon="${name}"></svg>` },
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
        g.next();
      },
    },
    Date, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, encodeURIComponent, console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-notifications-presence.js"), ctx);
  return { shared, i18n };
}

test("dedicated conv error chip uses conv_name over raw [collie] prompt topic and places retry button outside <a>", () => {
  const w = {
    name: "larkx-dev",
    kind: "claude",
    status: "idle",
    recovery: "error",
    conv: "larkx:oc_1",
    conv_name: "研发讨论群",
    failed_trigger: "t9001",
    thread: "ext:larkx:oc_1",
    pane_id: "w1:p9",
    created_at: "2026-12-23T08:00:00Z",
  };
  const agent = {
    name: "larkx-dev",
    pane_id: "w1:p9",
    status: "idle",
    kind: "claude",
    topic: "[collie] 1 new event #t9001 · ext:larkx",
  };

  for (const lang of ["zh", "en"]) {
    const { shared } = loadCrew([w], [agent], lang);
    const html = shared.crewStripHTML([w]);
    assert.match(html, />研发讨论群</, `${lang}: should show conv_name`);
    assert.doesNotMatch(html, /\[collie\] 1 new event/, `${lang}: must not leak raw prompt topic`);
    assert.match(html, /class="chip tier-error-act"/, `${lang}: retry button rendered`);
    assert.match(html, /data-conv-retry-menu="larkx-dev"/);
    assert.match(html, /data-trigger="t9001"/);
    assert.doesNotMatch(html, /<a[\s\S]*data-conv-retry-menu[\s\S]*<\/a>/, "button must never nest inside <a>");
    if (lang === "en") {
      const btnText = html.match(/class="chip tier-error-act"[^>]*>([\s\S]*?)<\/button>/)?.[1]?.replace(/<[^>]+>/g, "") || "";
      assert.equal(btnText, "Switch channel &amp; retry");
      assert.equal(hasChinese(btnText), false, `English retry chip leaked Chinese: ${btnText}`);
    }
  }
});

test("convRetryOptions matches main option rules when dispatch_fallback is unconfigured (with/without main backups, primary != dispatch) and switches to dispatch chain when configured", () => {
  const futureISO = new Date(Date.now() + 3600_000).toISOString();
  const supWithMainBackups = {
    worker_default: { kind: "claude", machine: "", alias: "ccl-work" },
    router: {
      kind: "codex",
      alias: "codex-b1",
      fallback: {
        phase: "active",
        current_slot_id: "b1",
        current_slot_number: 1,
        primary: { kind: "claude", machine: "", alias: "ccl-main" },
        primary_cooldown_end: futureISO,
        current: { kind: "codex", machine: "", alias: "codex-b1" },
        slots: [
          { id: "b1", kind: "codex", alias: "codex-b1", number: 1, status: "active" },
          { id: "b2", kind: "antigravity", alias: "agy-b2", number: 2, status: "healthy" },
          { id: "b3", kind: "claude", alias: "ccl-b3", number: 3, status: "limited", cooldown_end: futureISO },
        ],
      },
    },
  };
  const failedWorker = { name: "larkx-dev", kind: "claude", machine: "", alias: "ccl-work" };
  const labels = { claude: "Claude", codex: "Codex", antigravity: "Antigravity" };

  // Case 1: unconfigured dispatch_fallback WITH main backups -> exact main order (active, default, primary, b2, b3).
  const zh = loadRecovery("zh").recovery.convRetryOptions({ sup: supWithMainBackups, worker: failedWorker, labels });
  assert.deepEqual(Array.from(zh, (x) => x.id), ["active", "default", "primary", "b2", "b3"]);
  assert.equal(zh[0].glyph, "codex");
  assert.equal(zh[0].title, "codex-b1");
  assert.equal(zh[1].glyph, "claude");
  assert.equal(zh[1].title, "ccl-work");
  assert.equal(zh[1].sub, "派活通道");
  assert.equal(zh[1].badge, "当前·新会话");
  assert.equal(zh[1].current, true);
  assert.equal(zh[2].cooling, true);
  assert.equal(zh[3].badge, "可用");
  assert.equal(zh[4].cooling, true);

  const en = loadRecovery("en").recovery.convRetryOptions({ sup: supWithMainBackups, worker: failedWorker, labels });
  assert.deepEqual(Array.from(en, (x) => x.id), ["active", "default", "primary", "b2", "b3"]);
  for (const item of en) {
    assert.equal(hasChinese(item.title), false, `English title leaked Chinese: ${item.title}`);
    assert.equal(hasChinese(item.label), false, `English label leaked Chinese: ${item.label}`);
    assert.equal(hasChinese(item.sub), false, `English sub leaked Chinese: ${item.sub}`);
    assert.equal(hasChinese(item.badge), false, `English badge leaked Chinese: ${item.badge}`);
  }

  // Case 2: unconfigured dispatch_fallback WITHOUT main backups, primary == dispatch -> [default, __settings__].
  const noSlotsSamePrimary = { worker_default: { kind: "claude" }, router: { kind: "claude" } };
  const noSlotsEn = loadRecovery("en").recovery.convRetryOptions({ sup: noSlotsSamePrimary, worker: failedWorker, labels });
  assert.deepEqual(Array.from(noSlotsEn, (x) => x.id), ["default", "__settings__"]);
  assert.equal(noSlotsEn[1].isSettings, true);
  assert.equal(hasChinese(noSlotsEn[0].label), false);
  assert.equal(hasChinese(noSlotsEn[1].title), false);

  // Case 3: unconfigured dispatch_fallback WITHOUT main backups, primary != dispatch -> [default, primary, __settings__].
  const noSlotsDiffPrimary = {
    worker_default: { kind: "codex", alias: "cx-work" },
    router: { kind: "claude", alias: "ccl-main" },
  };
  const diffZh = loadRecovery("zh").recovery.convRetryOptions({ sup: noSlotsDiffPrimary, worker: failedWorker, labels });
  assert.deepEqual(Array.from(diffZh, (x) => x.id), ["default", "primary", "__settings__"]);
  assert.equal(diffZh[0].title, "cx-work");
  assert.equal(diffZh[1].title, "ccl-main");
  assert.equal(diffZh[2].isSettings, true);

  // Case 4: configured dispatch_fallback -> only dispatch + dispatch backups, and same-day/cross-day cooling format.
  const fixedNow = new Date(2026, 11, 30, 13, 0, 0).getTime();
  const sameDay = new Date(2026, 11, 30, 15, 10, 0).toISOString();
  const nextDay = new Date(2026, 11, 31, 0, 40, 0).toISOString();
  const coolingSup = {
    worker_default: { kind: "codex", alias: "cx" },
    router: supWithMainBackups.router,
    dispatch_fallback: {
      enabled: true,
      primary: { kind: "codex", alias: "cx" },
      primary_cooldown_end: sameDay,
      slots: [
        { id: "d1", kind: "antigravity", alias: "agp", number: 1, status: "limited", cooldown_end: sameDay },
        { id: "d2", kind: "claude", alias: "ccf", number: 2, status: "limited", cooldown_end: nextDay },
      ],
    },
  };
  const coolZh = loadRecovery("zh").recovery.convRetryOptions({ sup: coolingSup, labels, now: fixedNow });
  assert.deepEqual(Array.from(coolZh, (x) => x.id), ["default", "d1", "d2"]);
  assert.equal(coolZh[0].badge, "冷却至 15:10");
  assert.equal(coolZh[1].badge, "冷却至 15:10");
  assert.equal(coolZh[2].badge, "冷却至 12-31 00:40");
  const coolEn = loadRecovery("en").recovery.convRetryOptions({ sup: coolingSup, labels, now: fixedNow });
  assert.equal(coolEn[1].badge, "Until 15:10");
  assert.equal(coolEn[2].badge, "Until 12-31 00:40");
});

test("convRetryInlineButton uses .reply-ack.reply-retry with leading swap icon and mobile short label", () => {
  for (const lang of ["zh", "en"]) {
    const { recovery } = loadRecovery(lang);
    const html = recovery.convRetryInlineButton({
      event: { role: "collie", ref: "larkx-dev", retry_trigger: "t9001", retry_ext: "larkx", retry_conv: "larkx:oc_1" },
      esc,
      ico: (n) => `<svg data-icon="${n}"></svg>`,
    });
    assert.match(html, /class="reply-ack reply-retry"/);
    assert.match(html, /data-icon="arrow-left-right"/);
    assert.match(html, /data-icon="chevron-down"/);
    assert.match(html, /class="lbl-full"/);
    assert.match(html, /class="lbl-short"/);
    if (lang === "zh") {
      assert.match(html, />换通道重试</);
      assert.match(html, />换通道</);
    } else {
      assert.equal(hasChinese(html), false, `EN inline button leaked Chinese: ${html}`);
      assert.match(html, />Switch</);
    }
  }
});

test("convRetryEventRow and convRetryActions keep button outside <a> and stay bilingual", () => {
  for (const lang of ["zh", "en"]) {
    const { recovery } = loadRecovery(lang);
    const row = recovery.convRetryEventRow({
      event: { id: "e9", role: "event", tone: "error", retry_trigger: "t99", retry_ext: "larkx" },
      tag: 'a href="#/p/w1%3Ap9"',
      contents: '<span class="dot failed"></span><span class="when">15:22</span>',
      anchor: 'data-id="e9"',
      text: "<span>startup failed</span>",
      esc,
      ico: (n) => `<svg data-icon="${n}"></svg>`,
    });
    assert.match(row, /^<div class="event error" data-id="e9">/);
    assert.match(row, /data-conv-retry-menu=""/);
    assert.match(row, /data-trigger="t99"/);
    assert.match(row, /data-ext="larkx"/);
    assert.doesNotMatch(row, /<a[\s\S]*data-conv-retry-menu[\s\S]*<\/a>/);
    if (lang === "en") {
      assert.equal(hasChinese(row), false, `English event row leaked Chinese: ${row}`);
    }
  }
});

test("convRetryOptions prefers per-conv conv_dispatch (bot profile) over per-ext and worker_default (P1-6 / R2 P1-3)", () => {
  const sup = {
    worker_default: { kind: "claude", machine: "machine-a", alias: "" },
    conv_dispatch: {
      larkx: { kind: "claude", machine: "machine-b", alias: "" },
      "lark-bot": { kind: "claude", machine: "machine-offline", alias: "" },
      "lark-bot:bot-1/oc_grp": { kind: "codex", machine: "", alias: "bot-codex" },
    },
    router: { kind: "claude", machine: "machine-a" },
  };
  const labels = { claude: "Claude", codex: "Codex" };
  const machineName = (id) => ({ "machine-a": "Host-A", "machine-b": "Host-B", "machine-offline": "Host-Off" }[id] || id);
  const worker = { name: "larkx-dev", conv: "larkx:oc_1", kind: "claude", machine: "machine-b" };
  const botWorker = { name: "lark-bot-err", conv: "lark-bot:bot-1/oc_grp", kind: "codex", machine: "", alias: "bot-codex" };

  for (const lang of ["zh", "en"]) {
    const opts = loadRecovery(lang).recovery.convRetryOptions({ sup, worker, labels, machineName });
    const def = opts.find((o) => o.id === "default");
    assert.ok(def, `${lang}: default option missing`);
    assert.match(def.label, /Host-B/, `${lang}: dispatch option must show larkx's machine-b (Host-B), got ${def.label}`);
    assert.doesNotMatch(def.label, /Host-A/, `${lang}: must not show Settings.WorkerMachine (Host-A)`);

    const botOpts = loadRecovery(lang).recovery.convRetryOptions({ sup, worker: botWorker, labels, machineName });
    const botDef = botOpts.find((o) => o.id === "default");
    assert.ok(botDef, `${lang}: bot default option missing`);
    assert.match(botDef.label, /Codex · bot-codex/, `${lang}: bot profile dispatch must show bot-codex, got ${botDef.label}`);
    assert.doesNotMatch(botDef.label, /Host-Off/, `${lang}: bot profile must override offline global lark-bot machine`);
  }
});

test("localizeServerText translates all conv retry 409/4xx/503 server errors into English (P1-8)", () => {
  const i18n = loadI18n("en");
  let localizers = null;
  i18n.getLang = () => "en";
  i18n.registerLocalizers = (l) => { localizers = l; };
  const ctx = vm.createContext({ globalThis: { DuomuI18n: i18n }, Object, String });
  vm.runInContext(readWeb("i18n-server.js"), ctx);
  assert.ok(localizers?.localizeServerText);
  const samples = [
    "该请求已发出或正在发送答复，无法重复重试",
    "该请求正在换通道重试中，请稍候",
    "该会话正在处理其他请求，请等待当前回合完成后再试",
    "该请求正在投递中，请稍候",
    "飞书会话授权已变更，无法重试",
    "该飞书机器人已配置独立专属通道",
    "未知通道，请刷新后重试",
    "目标电脑 node-a 当前离线",
    "目标电脑未安装 Codex",
  ];
  for (const s of samples) {
    const out = localizers.localizeServerText(s);
    assert.equal(hasChinese(out), false, `English localizeServerText leaked Chinese for ${s} -> ${out}`);
    assert.notEqual(out, s);
  }
});

test("ended dedicated hard-quota worker still renders error chip and retry button (P1-5)", () => {
  const endedHardQuota = {
    name: "larkx-hq",
    kind: "claude",
    status: "error",
    ended: true,
    conv: "larkx:oc_hq",
    conv_name: "核心群",
    failed_trigger: "t9900",
    last_error: "额度已耗尽：429 quota exceeded",
    pane_id: "w-hq:p1",
    thread: "ext:larkx:oc_hq",
    created_at: "2026-12-23T08:00:00Z",
  };
  const { shared } = loadCrew([endedHardQuota], [], "en");
  const html = shared.crewStripHTML([endedHardQuota]);
  assert.match(html, /href="#\/p\/w-hq%3Ap1"/, "ended hard-quota worker chip should link to pane for #worker-error");
  assert.match(html, /data-conv-retry-menu="larkx-hq"/);
  assert.match(html, /data-trigger="t9900"/);
  assert.match(html, /data-ext="larkx"/);
});

test("deferPinButton keeps ordinary option/check cards untouched and only adds short label when compact=true", () => {
  for (const lang of ["zh", "en"]) {
    const i18n = loadI18n(lang);
    const shared = {
      esc,
      ico: (name) => `<svg data-icon="${name}"></svg>`,
      sup: { workers: [] },
      state: { agents: [], shells: [] },
      pinnedLocal: new Map(),
      chatEntries: () => [],
      $: () => null,
      $$: () => [],
      KIND_LABEL: {},
      title: () => "",
      machineName: () => "",
    };
    const ctx = {
      window: null, globalThis: null, DuomuI18n: i18n,
      document: { addEventListener() {}, querySelector: () => null, querySelectorAll: () => [] },
      addEventListener() {},
      duomuThreads: { group: () => [] },
      duomuIcons: { svg: (name) => `<svg data-icon="${name}"></svg>` },
      duomuApp: {
        register(fn) {
          const g = fn(shared);
          Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
          g.next();
        },
      },
      Date, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, console,
    };
    ctx.window = ctx;
    ctx.globalThis = ctx;
    vm.createContext(ctx);
    vm.runInContext(readWeb("app-main-chat-history.js"), ctx);

    const ordinary = shared.deferPinButton("e-opt-1", false, false);
    assert.doesNotMatch(ordinary, /lbl-short|lbl-full/, `${lang}: ordinary option/check card must not render .lbl-short/.lbl-full`);
    const ordinaryText = ordinary.replace(/<svg[\s\S]*?<\/svg>/g, "").replace(/<[^>]+>/g, "").trim();
    assert.equal(ordinaryText, lang === "en" ? "Pin &amp; mute" : "钉住免扰", `${lang}: ordinary pin button must have single label`);

    const compact = shared.deferPinButton("e-retry-1", false, false, true);
    assert.match(compact, /class="lbl-full"/, `${lang}: compact retry row pin button renders .lbl-full`);
    assert.match(compact, /class="lbl-short"/, `${lang}: compact retry row pin button renders .lbl-short`);
  }
});

test("web/i18n-chat.js has no duplicate keys", () => {
  const lines = readWeb("i18n-chat.js").split("\n");
  const seen = new Map();
  const dups = [];
  lines.forEach((line, idx) => {
    const m = line.match(/^\s*"([^"]+)"\s*:/);
    if (!m) return;
    if (seen.has(m[1])) dups.push(`${m[1]} (lines ${seen.get(m[1])} & ${idx + 1})`);
    else seen.set(m[1], idx + 1);
  });
  assert.deepEqual(dups, [], `duplicate keys in web/i18n-chat.js: ${dups.join(", ")}`);
});
