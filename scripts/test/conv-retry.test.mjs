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

test("convRetryOptions lists dispatch chain when configured, preserves legacy main backups when unconfigured, and isolates per-target cooldown", () => {
  const futureISO = new Date(Date.now() + 3600_000).toISOString();
  const sup = {
    worker_default: { kind: "codex", machine: "", alias: "cx" },
    dispatch_fallback: {
      enabled: true,
      primary: { kind: "codex", machine: "", alias: "cx" },
      primary_cooldown_end: futureISO,
      slots: [
        { id: "dfb_1", kind: "claude", machine: "", alias: "ccf", number: 1, status: "healthy" },
        { id: "dfb_2", kind: "codex", machine: "macbook", alias: "cxm", number: 2, status: "healthy" },
        { id: "dfb_off", kind: "claude", machine: "", alias: "disabled-slot", number: 3, enabled: false, status: "healthy" },
        { id: "dfb_3", kind: "antigravity", machine: "", alias: "agp", number: 4, status: "limited", cooldown_until: futureISO },
      ],
    },
    router: {
      kind: "claude",
      alias: "router-main",
      fallback: {
        phase: "active",
        current_slot_id: "r1",
        current_slot_number: 1,
        primary: { kind: "claude", machine: "", alias: "router-main" },
        primary_cooldown_end: futureISO,
        current: { kind: "codex", machine: "", alias: "router-b1" },
        slots: [
          { id: "r1", kind: "codex", alias: "router-b1", number: 1, status: "active" },
          { id: "r2", kind: "antigravity", alias: "router-b2", number: 2, status: "healthy" },
        ],
      },
    },
  };
  const failedWorker = { name: "larkx-dev", kind: "codex", machine: "", alias: "cx" };
  const labels = { claude: "Claude", codex: "Codex", antigravity: "Antigravity" };
  const machineName = (id) => ({ macbook: "macbook" }[id] || id);

  const zh = loadRecovery("zh").recovery.convRetryOptions({ sup, worker: failedWorker, labels, machineName });
  assert.deepEqual(Array.from(zh, (x) => x.id), ["default", "dfb_1", "dfb_2", "dfb_3"], "disabled slot must be filtered out and router backups must not mix in");
  assert.equal(zh[0].glyph, "codex");
  assert.equal(zh[0].title, "cx");
  assert.equal(zh[0].sub, "派活通道");
  assert.equal(zh[0].cooling, true, "matching global dispatch primary receives primary cooldown");
  assert.match(zh[1].label, /^派活备用 #1/);
  assert.equal(zh[1].badge, "可用");
  assert.match(zh[2].sub, /macbook/);
  assert.equal(zh[3].cooling, true);
  assert.match(zh[3].badge, /冷却至/);
  for (const item of zh) {
    assert.doesNotMatch(item.label, /主通道|当前活跃|router-main|router-b1|router-b2/);
  }

  // Independent bot channel must NOT inherit global primary_cooldown_end when target keys differ.
  const botSup = {
    ...sup,
    conv_dispatch: { "lark-bot:b1/oc_1": { kind: "claude", machine: "", alias: "bot-solo" } },
  };
  const botOpts = loadRecovery("zh").recovery.convRetryOptions({
    sup: botSup,
    worker: { name: "bot-w", conv: "lark-bot:b1/oc_1", kind: "claude", machine: "", alias: "bot-solo" },
    labels,
    machineName,
  });
  assert.equal(botOpts[0].id, "default");
  assert.equal(botOpts[0].title, "bot-solo");
  assert.equal(botOpts[0].cooling, false, "independent bot channel must not inherit global dispatch cooldown");
  assert.equal(botOpts[0].badge, "当前·新会话");

  const en = loadRecovery("en").recovery.convRetryOptions({ sup, worker: failedWorker, labels, machineName });
  assert.deepEqual(Array.from(en, (x) => x.id), ["default", "dfb_1", "dfb_2", "dfb_3"]);
  for (const item of en) {
    assert.equal(hasChinese(item.title), false, `English title leaked Chinese: ${item.title}`);
    assert.equal(hasChinese(item.label), false, `English label leaked Chinese: ${item.label}`);
    assert.equal(hasChinese(item.sub), false, `English sub leaked Chinese: ${item.sub}`);
    assert.equal(hasChinese(item.badge), false, `English badge leaked Chinese: ${item.badge}`);
    assert.doesNotMatch(item.label, /Primary|Active|router-main|router-b1|router-b2/);
  }

  // Unconfigured dispatch fallback with existing main backups preserves legacy options (active, default, primary, main backups).
  const legacySup = {
    worker_default: { kind: "claude", alias: "ccl-work" },
    dispatch_fallback: { enabled: false, primary: { kind: "claude", alias: "ccl-work" }, slots: [] },
    router: sup.router,
  };
  const legacyZh = loadRecovery("zh").recovery.convRetryOptions({ sup: legacySup, worker: failedWorker, labels });
  assert.deepEqual(Array.from(legacyZh, (x) => x.id), ["active", "default", "primary", "r2"]);
  const legacyEn = loadRecovery("en").recovery.convRetryOptions({ sup: legacySup, worker: failedWorker, labels });
  assert.deepEqual(Array.from(legacyEn, (x) => x.id), ["active", "default", "primary", "r2"]);
  for (const item of legacyEn) {
    assert.equal(hasChinese(item.title), false);
    assert.equal(hasChinese(item.sub), false);
    assert.equal(hasChinese(item.badge), false);
  }

  // Neither dispatch nor router backups configured: shows default + legacy backup settings link (matching main).
  const emptySup = { worker_default: { kind: "claude" }, router: { kind: "claude" } };
  const emptyZh = loadRecovery("zh").recovery.convRetryOptions({ sup: emptySup, worker: failedWorker, labels });
  assert.deepEqual(Array.from(emptyZh, (x) => x.id), ["default", "__settings__"]);
  assert.equal(emptyZh[1].title, "配置备用通道…");
  const emptyEn = loadRecovery("en").recovery.convRetryOptions({ sup: emptySup, worker: failedWorker, labels });
  assert.deepEqual(Array.from(emptyEn, (x) => x.id), ["default", "__settings__"]);
  assert.equal(emptyEn[1].isSettings, true);
  assert.equal(emptyEn[1].title, "Backup settings…");
  assert.equal(hasChinese(emptyEn[1].title), false);

  // Cooling badge uses time-only (HH:MM) for same-day recovery and date+time for cross-day recovery.
  const fixedNow = new Date(2026, 11, 30, 13, 0, 0).getTime();
  const sameDay = new Date(2026, 11, 30, 15, 10, 0).toISOString();
  const nextDay = new Date(2026, 11, 31, 0, 40, 0).toISOString();
  const coolingSup = {
    worker_default: { kind: "codex", alias: "cx" },
    dispatch_fallback: {
      enabled: true,
      slots: [
        { id: "d1", kind: "antigravity", alias: "agp", number: 1, status: "limited", cooldown_end: sameDay },
        { id: "d2", kind: "claude", alias: "ccf", number: 2, status: "limited", cooldown_end: nextDay },
      ],
    },
  };
  const coolZh = loadRecovery("zh").recovery.convRetryOptions({ sup: coolingSup, labels, now: fixedNow });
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
    "该飞书机器人已限制工作目录，不能切换至其他电脑",
    "派活默认通道启动选项无效",
    "目标通道的启动别名在目标电脑上不可用",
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

test("plain-language dispatch auto-switch events, failure cards, and needs_confirm warnings localize cleanly to English", () => {
  const i18n = loadI18n("en");
  let localizers = null;
  i18n.getLang = () => "en";
  i18n.registerLocalizers = (l) => { localizers = l; };
  const ctx = vm.createContext({ globalThis: { DuomuI18n: i18n }, Object, String });
  vm.runInContext(readWeb("i18n-server.js"), ctx);

  const eventSamples = [
    "已自动换到备用 #1（ccf）答完 · 「Dev Group」（原通道等首字超过 60 秒）",
    "「Dev Group」原通道等首字超过 60 秒，已自动换到备用 #1（ccf）答完",
    "「Dev Group」这条没有答上来，备用 #1（ccf）、备用 #2（cxm）也试过了，没有发回飞书",
    "「Dev Group」处理时出错（网络或服务暂时不可用），备用 #1（ccf）也试过了，没有发回飞书",
    "「Dev Group」处理时出错，备用 #1（ccf）也试过了，没有发回飞书",
    "「Dev Group」额度用完了，备用 #1（ccf）也试过了，没有发回飞书",
    "「Dev Group」等第一个字超过 60 秒没有回应，备用 #1（ccf）也试过了，没有发回飞书",
    "「Dev Group」的回答已经写好，但没能发回飞书；请打开原会话查看",
    "「Dev Group」没读到这一轮的完整记录，不确定有没有发过消息或删过东西，所以没有自动重答；请打开原会话看一眼",
    "「Dev Group」这一轮发过消息，没有自动重答，避免重复执行，也没有发回飞书；请看一眼再决定要不要换通道重试",
    "「Dev Group」这一轮改过共享文档，没有自动重答，避免重复执行，也没有发回飞书；请看一眼再决定要不要换通道重试",
    "「Dev Group」这一轮删过文件，没有自动重答，避免重复执行，也没有发回飞书；请看一眼再决定要不要换通道重试",
    "「Dev Group」这一轮执行过无法确认后果的操作，不确定有没有影响到外面，所以没有自动重答；请看一眼再决定要不要换通道重试",
  ];
  for (const s of eventSamples) {
    const out = localizers.localizeEventText(s);
    assert.equal(hasChinese(out), false, `EN localizeEventText leaked Chinese: ${s} -> ${out}`);
    assert.notEqual(out, s);
  }
  const enAuto = localizers.localizeEventText(eventSamples[0]);
  assert.match(enAuto, /^Backup #1 \(ccf\) answered\b/, `EN auto-switch must lead with target channel and outcome: ${enAuto}`);

  const warnSamples = [
    "找到刚才写好的回答，已直接发回，没有重跑",
    "这一轮已经发过消息，再试可能重发。确认继续换通道重试吗？",
    "这一轮已经改过共享文档，再试可能重复写入。确认继续换通道重试吗？",
    "这一轮已经做过对外操作，再试可能重发或重复执行。确认继续换通道重试吗？",
    "这一轮已经删过文件，再试可能重复删除。确认继续换通道重试吗？",
    "这一轮执行过无法确认后果的操作，再试可能重发或重复执行。确认继续换通道重试吗？",
    "没法确认这一轮有没有发过消息或删过东西，再试可能重发。确认继续换通道重试吗？",
  ];
  for (const s of warnSamples) {
    const out = localizers.localizeServerText(s);
    assert.equal(hasChinese(out), false, `EN localizeServerText leaked Chinese: ${s} -> ${out}`);
    assert.notEqual(out, s);
  }

  // Quiet mode suppresses the quiet gray auto-switch success event line.
  const histSrc = readWeb("app-main-chat-history.js");
  assert.match(histSrc, /已自动换到\.\+答完/);
});

test("convRetryOptions consumes backend dispatch_fallback.retry_channels as single source of truth (including all-disabled chain -> main fallback)", () => {
  const labels = { claude: "Claude", codex: "Codex", antigravity: "Antigravity" };
  const supAllDisabled = {
    worker_default: { kind: "codex", alias: "cx-work" },
    dispatch_fallback: {
      enabled: true,
      configured: false,
      primary: { kind: "codex", alias: "cx-work" },
      slots: [],
      retry_channels: [
        { id: "default", role: "default", kind: "codex", alias: "cx-work" },
        { id: "primary", role: "primary", kind: "claude", alias: "cc-main" },
        { id: "backup1", role: "router_backup", number: 1, kind: "codex", alias: "cx-b1", status: "healthy" },
        { id: "backup2", role: "router_backup", number: 2, kind: "antigravity", alias: "ag-b2" },
      ],
    },
    router: { kind: "claude", alias: "cc-main" },
  };
  for (const lang of ["zh", "en"]) {
    const opts = loadRecovery(lang).recovery.convRetryOptions({ sup: supAllDisabled, labels });
    assert.deepEqual(Array.from(opts, (o) => o.id), ["default", "primary", "backup1", "backup2"], `${lang}: must mirror backend retry_channels`);
    if (lang === "en") {
      for (const o of opts) {
        assert.equal(hasChinese(o.title), false);
        assert.equal(hasChinese(o.sub), false);
        assert.equal(hasChinese(o.badge), false);
      }
    }
  }

  // When backend retry_channels has dispatch backups (configured: true), menu renders exactly those without mixing router channels.
  const supConfigured = {
    worker_default: { kind: "codex", alias: "cx-work" },
    dispatch_fallback: {
      enabled: true,
      configured: true,
      primary: { kind: "codex", alias: "cx-work" },
      retry_channels: [
        { id: "default", role: "default", kind: "codex", alias: "cx-work" },
        { id: "dfb_1", role: "dispatch_backup", number: 1, kind: "claude", alias: "ccf", status: "healthy" },
      ],
    },
    router: {
      kind: "claude",
      alias: "cc-main",
      fallback: { slots: [{ id: "r1", kind: "codex", alias: "router-b1", number: 1 }] },
    },
  };
  const cfgOpts = loadRecovery("zh").recovery.convRetryOptions({ sup: supConfigured, labels });
  assert.deepEqual(Array.from(cfgOpts, (o) => o.id), ["default", "dfb_1"]);
  assert.equal(cfgOpts[1].badge, "可用");
});
