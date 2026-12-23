duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get EFFORT_LABEL() { return EFFORT_LABEL; },
    get modelsFor() { return modelsFor; },
    get setModelRetry() { return setModelRetry; },
    get modelGen() { return modelGen; }, set modelGen(value) { modelGen = value; },
    get effortsOf() { return effortsOf; },
    get modelOption() { return modelOption; },
    get defaultEffortOf() { return defaultEffortOf; },
    get observedEffortOf() { return observedEffortOf; },
    get aliasUsesOtherCodexConfig() { return aliasUsesOtherCodexConfig; },
    get loadAliases() { return loadAliases; },
    get aliasesOn() { return aliasesOn; },
    get aliasKind() { return aliasKind; },
    get modelName() { return modelName; },
    get aliasRuns() { return aliasRuns; },
    get aliasPins() { return aliasPins; },
    get aliasesOfKind() { return aliasesOfKind; },
    get keptAlias() { return keptAlias; },
    get aliasNamed() { return aliasNamed; },
    get followAlias() { return followAlias; },
    get aliasOpts() { return aliasOpts; },
    get slashCtx() { return slashCtx; },
    get bindSlash() { return bindSlash; },
    get target() { return target; }, set target(value) { target = value; },
    get targetDefault() { return targetDefaultAuth === settingsAuthVersion() ? targetDefault : null; }, set targetDefault(value) { targetDefault = value; },
    get readSuperSettings() { return readSuperSettings; },
    get invalidateSuperSettings() { return invalidateSuperSettings; },
    get loadTargetDefault() { return loadTargetDefault; },
    get renderTarget() { return renderTarget; },
    get modelNow() { return modelNow; },
    get targetNow() { return targetNow; },
  };

  const EFFORT_LABEL_ZH = { none: "关闭", minimal: "最低", low: "低", medium: "中", high: "高", xhigh: "很高", max: "最高", ultra: "极致", persistent: "持续" };
  const EFFORT_LABEL = new Proxy(EFFORT_LABEL_ZH, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return globalThis.DuomuI18n?.t("effort." + prop) ?? target[prop];
      }
      return target[prop];
    },
  });
  const modelInfo = new Map(), modelMachines = new Set();
  const MODEL_KEEP = 10 * 60e3, MODEL_RETRY = 15e3;
  function modelsFor(kind, machine = "", refresh = false) {
    kind = (0, shared.shortKind)(kind);
    const key = kind + "@" + machine;
    let entry = modelInfo.get(key);
    if (!entry) {
      entry = { at: 0, info: null, pending: null, refreshing: false };
      modelInfo.set(key, entry);
    }
    if (entry.pending && (!refresh || entry.refreshing)) return entry.pending;
    const stale = entry.info?.stale;
    if (!refresh && entry.info && Date.now() - entry.at < (stale ? MODEL_RETRY : MODEL_KEEP)) return Promise.resolve(entry.info);

    const q = new URLSearchParams({ kind });
    if (machine) q.set("machine", machine);
    if (refresh) q.set("refresh", "1");
    const p = (0, shared.api)("/api/models?" + q).catch((error) => ({
      error, models: [], efforts: ["low", "medium", "high", "xhigh", "max"],
    })).then((info) => {
      if (entry.pending !== p) return entry.pending || entry.info;
      if (!info?.models?.length || info.stale) {
        const last = entry.info;
        const errCode = typeof info?.error_code === "string" ? info.error_code : "";
        info = !info?.cached && last?.models?.length && (!last.stale || last.cached)
          ? { ...last, error: info?.error, error_code: errCode, stale: true, cached: true }
          : { ...info, error_code: errCode, stale: true };
      }
      entry.pending = null;
      entry.info = info;
      entry.at = Date.now();
      return learnModels(info);
    });
    entry.pending = p;
    entry.refreshing = refresh;
    if (!modelMachines.has(machine)) {
      modelMachines.add(machine);
      // Another agent's list may name this one's models through a gateway.
      for (const [k] of shared.AGENT_KINDS) if (k !== kind) modelsFor(k, machine);
    }
    return p;
  }
  function setModelRetry(sel, info, load) {
    const before = sel._modelRetry;
    const errorCode = typeof info?.error_code === "string" ? info.error_code : "";
    sel._modelRetry = info?.stale ? { hasModels: !!info.cached, errorCode, load } : null;
    if (shared.pickOpen === sel && !shared.pickPop.querySelector("[data-model-retry]:disabled") &&
        (before?.hasModels !== sel._modelRetry?.hasModels || before?.errorCode !== sel._modelRetry?.errorCode)) {
      requestAnimationFrame(() => {
        if (shared.pickOpen === sel && !sel.disabled && !sel.hidden) (0, shared.openPick)(sel);
      });
    }
  }
  // Model display names from every list asked for, any agent, any computer.
  const CLAUDE_MODEL = /^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$/, BARE_ALIAS = /^[a-z]+$/;
  const MODEL_LEVEL = /^(.+)-(minimal|low|medium|high|xhigh|max|ultra|persistent)$/, VENDOR_MODEL = /^(gemini|gpt)-(\d[\w.-]*)$/;
  const modelLabels = new Map();
  let modelGen = 0, renaming = false;
  function learnModels(info) {
    let fresh = false;
    for (const m of info.models || []) {
      if (!m.id || modelLabels.has(m.id) || (!m.label && !CLAUDE_MODEL.test(m.id))) continue;
      modelLabels.set(m.id, m.label || m.id);
      fresh = true;
    }
    if (fresh) modelGen++;
    if (fresh && !renaming) { renaming = true; setTimeout(() => { renaming = false; renamedModels(); }); } // once for a burst of lists
    return info;
  }
  // The levels a model offers (none: an empty list), else the agent's.
  const effortsOf = (info, m) => m?.efforts || info.efforts || [];
  const modelOption = (info, id) => (info.models || []).find((m) => m.id === (id || info.default));
  const EFFORT_ORDER = ["minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"];
  const EFFORT_MEDIUM_IDX = EFFORT_ORDER.indexOf("medium");
  function closestEffortToMedium(effs) {
    if (!effs?.length) return "";
    if (effs.includes("medium")) return "medium";
    let best = "", bestIdx = -1, bestDist = EFFORT_ORDER.length + 1;
    for (const e of effs) {
      const idx = EFFORT_ORDER.indexOf(e);
      if (idx < 0) continue;
      const dist = Math.abs(idx - EFFORT_MEDIUM_IDX);
      if (!best || dist < bestDist || (dist === bestDist && idx > bestIdx)) {
        best = e; bestIdx = idx; bestDist = dist;
      }
    }
    return best || effs[0] || "";
  }
  function aliasCodexProfile(a) {
    if (!a || (a.kind && a.kind !== "codex")) return "";
    const args = a.args || [];
    for (let i = 0; i < args.length; i++) {
      const w = args[i];
      if (w === "-p" || w === "--profile") return args[i + 1] || "";
      if (w.startsWith("--profile=")) return w.slice("--profile=".length);
      if (w.startsWith("-p=")) return w.slice("-p=".length);
    }
    return "";
  }
  function aliasHasFlag(a, ...names) {
    const args = a?.args || [];
    for (const w of args) {
      if (names.includes(w)) return true;
      for (const n of names) if (w.startsWith(n + "=")) return true;
    }
    return false;
  }
  function aliasUsesOtherCodexConfig(a) {
    if (!a || (a.kind && a.kind !== "codex")) return false;
    return !!aliasCodexProfile(a) || (a.env || []).includes("CODEX_HOME");
  }
  function aliasUsesOtherConfig(a) {
    if (!a) return false;
    if (aliasUsesOtherCodexConfig(a)) return true;
    if (a.kind === "claude") {
      return (a.env || []).includes("CLAUDE_CONFIG_DIR") || (a.env || []).includes("CLAUDE_CODE_EFFORT_LEVEL") || aliasHasFlag(a, "--settings");
    }
    if (a.kind === "agy" || a.kind === "antigravity") {
      return aliasHasFlag(a, "--settings");
    }
    return false;
  }
  function observedEffortOf(recorded) {
    return typeof recorded === "string" ? recorded : "";
  }
  function defaultEffortOf(info, m, preferred = "", alias = null) {
    if (!preferred && aliasUsesOtherConfig(alias)) return "";
    const global = info.kind === "agy" && m?.id !== info.default ? "" : info.default_effort || "";
    const effs = m?.efforts;
    if (!effs) return preferred || global || (info.kind === "claude" ? m?.default_effort || "" : "");
    if (!effs.length) return "";
    const candidates = info.kind === "claude" ? [preferred, m?.default_effort, global] : [preferred, global];
    const configured = candidates.find((e) => e && effs.includes(e));
    if (configured) return configured;
    return closestEffortToMedium(effs);
  }
  // Launcher aliases from each computer's shell rc file, as the hub last read them.
  let aliasInfo = null;
  function loadAliases(fresh, reload = false) {
    if (!aliasInfo || fresh || reload) aliasInfo = (0, shared.api)("/api/super/aliases" + (fresh ? "?refresh=1" : "")).catch(() => { aliasInfo = null; return { machines: [], aliases: [] }; });
    return aliasInfo;
  }
  async function aliasesOn(machine) {
    const info = await loadAliases();
    return info.machines.find((m) => m.id === (machine || ""))?.aliases || [];
  }
  // Settings and the launcher call antigravity by its long name.
  const aliasKind = (k) => (k === "agy" ? "antigravity" : k);
  // What a model is called wherever it shows: "claude-opus-5-5[1m]" reads as
  // "Opus 5.5", a Claude alias as the newest of its family ("fable" → "Fable
  // 5.1"), any other id as its agent's list names it ("gpt-6.2-sol" → "GPT-6.2
  // Sol"). Unknown ids show as they are.
  const modelName = (id) => {
    if (!id) return "";
    const base = id.replace(/\[1m\]$/i, "");
    const c = CLAUDE_MODEL.exec(base);
    if (c) return `${c[1][0].toUpperCase() + c[1].slice(1)} ${c[2]}${c[3] ? "." + c[3] : ""}`;
    const newest = BARE_ALIAS.test(base) && claudeNewest(base);
    if (newest) return modelName(newest);
    if (modelLabels.has(base)) return modelLabels.get(base);
    // A listed model at a thinking level ("gemini-4-neon-high": Antigravity
    // lists the model and its levels apart), else a Gemini or GPT id no list
    // has yet, by its words ("gpt-6.2-astra" → "GPT-6.2 Astra").
    const lv = MODEL_LEVEL.exec(base);
    if (lv && modelLabels.has(lv[1])) return modelLabels.get(lv[1]) + " " + capital(lv[2]);
    const v = VENDOR_MODEL.exec(base);
    if (v) return (v[1] === "gpt" ? "GPT-" : "Gemini ") + v[2].split("-").filter(Boolean).map(capital).join(" ");
    return BARE_ALIAS.test(base) ? capital(base) : id;
  };
  const capital = (w) => w[0].toUpperCase() + w.slice(1);
  // The newest "claude-<family>-…" id some list has, or "".
  function claudeNewest(family) {
    let best = null;
    const ver = (m) => +m[2] * 100 + +(m[3] || 0);
    for (const k of modelLabels.keys()) {
      const m = CLAUDE_MODEL.exec(k);
      if (m && m[1] === family && (!best || ver(m) > ver(best))) best = m;
    }
    return best ? best[0] : "";
  }
  // The model an alias runs: what it pins, else what its config says (from
  // the computer that read it; an older one only tells what is pinned).
  const aliasRuns = (a) => a?.runs || a?.model || "";
  const aliasPins = (a) => [aliasRuns(a) && modelName(aliasRuns(a)), a.effort && (EFFORT_LABEL[a.effort] || a.effort)];
  const aliasSub = (a) => [...aliasPins(a), a.base_url].filter(Boolean).join(" · ");
  const aliasesOfKind = (list, kind) => list.filter((a) => aliasKind(a.kind) === kind);
  // The alias to keep selected: one of this agent's, or one this computer
  // didn't report (still shown as such); another agent's alias no longer applies.
  const keptAlias = (all, list, want) => (want && (list.some((a) => a.name === want) || !all.some((a) => a.name === want)) ? want : "");
  // The alias named on that computer; one it didn't report still counts, by name.
  const aliasNamed = async (machine, name) => (name ? (await aliasesOn(machine)).find((x) => x.name === name) || { name } : null);
  // With an alias picked, the model is the alias's: its picker shows that
  // model and can't be changed (no --model goes along; the effort still
  // does). One whose model isn't known runs the agent's default (info's).
  // Without an alias (a null), the picker is free again for its caller to fill.
  function followAlias(sel, a, info) {
    sel.disabled = !!a;
    if (!a) { sel.title = ""; return false; }
    const id = aliasRuns(a) || info?.default || "";
    const name = id ? modelName(id) : (globalThis.DuomuI18n?.t("pane.defaultModel") ?? "默认模型");
    const html = `<option value="" data-short="${(0, shared.esc)(name)}" data-sub="${(0, shared.esc)(id)}" selected>${(0, shared.esc)(name)}</option>`;
    if (sel._html !== html) { sel._html = html; sel.innerHTML = html; }
    sel.value = "";
    const idPart = id ? (globalThis.DuomuI18n?.isEn?.() ? ": " : "：") + id : "";
    sel.title = globalThis.DuomuI18n?.t("picker.aliasModelTitle", { name: a.name, id: idPart }) ?? `alias ${a.name} 用的模型${idPart}，在 alias 里改`;
    (0, shared.syncPick)(sel);
    return true;
  }
  // Options for an alias picker; want stays listed when that computer doesn't have it.
  const aliasOpts = (list, want) => `<option value="">-</option>`
    + (want && !list.some((a) => a.name === want) ? `<option value="${(0, shared.esc)(want)}" data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("launch.notFoundOn") ?? "这台电脑上没读到")}" selected>${(0, shared.esc)(want)}</option>` : "")
    + list.map((a) => `<option value="${(0, shared.esc)(a.name)}" data-glyph="${(0, shared.esc)(a.kind)}" data-sub="${(0, shared.esc)(aliasSub(a) || shared.KIND_LABEL[a.kind] || a.kind)}" ${a.name === want ? "selected" : ""}>${(0, shared.esc)(a.name)}</option>`).join("");
  // ───────────────────────────── slash commands
  // "/" at the start of a line or after a space lists what the agent at the
  // other end takes: its built-in commands, skills and prompts, as the
  // computer it runs on has them (Codex skills go by "$name"). Each session's
  // list is fetched when it opens, so the menu shows from memory.
  const SLASH_FRESH = 60e3, SLASH_RETRY = 15e3, SLASH_MAX = 60, SLASH_WORD = 64;
  const SLASH_SRC_ZH = { builtin: "内置", skill: "技能", command: "命令", prompt: "prompt", plugin: "插件", project: "项目" };
  const SLASH_SRC = new Proxy(SLASH_SRC_ZH, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return globalThis.DuomuI18n?.t("slash." + prop) ?? target[prop];
      }
      return target[prop];
    },
  });
  const slashLists = new Map(); // slashKey -> { at, list, p }
  const slashKey = (c) => [c.machine, c.kind, c.cwd].join("|");
  function slashList(c) {
    const key = slashKey(c);
    let e = slashLists.get(key);
    if (!e || Date.now() - e.at > SLASH_FRESH) {
      const q = new URLSearchParams({ kind: c.kind });
      if (c.cwd) q.set("cwd", c.cwd);
      if (c.machine) q.set("machine", c.machine);
      const n = { at: Date.now(), list: e?.list || null };
      // An old node, or a computer that is away: no menu, and a while before asking again.
      n.p = (0, shared.api)("/api/commands?" + q).then((d) => (n.list = d.commands || []), () => {
        n.at = Date.now() - SLASH_FRESH + SLASH_RETRY;
        return (n.list ||= []);
      });
      slashLists.set(key, e = n);
    }
    return e;
  }
  // The session a composer talks to, as { machine, kind, cwd, builtins }: a
  // CLI's own commands only work typed into its terminal, not relayed.
  const slashCtx = (machine, kind, cwd, builtins) => (kind = (0, shared.shortKind)(kind)) in shared.AGENT_LABEL ? { machine: machine || "", kind, cwd: cwd || "", builtins } : null;
  // Best first: the name starts with it, has it, has its letters in order; then the description.
  function slashScore(c, q, word) {
    if (!q) return 1;
    const n = c.name.toLowerCase();
    if (n.startsWith(q)) return 5000 - n.length;
    const at = n.search(word);
    if (at >= 0) return 4000 - at;
    if (n.includes(q)) return 3000 - n.indexOf(q);
    let j = 0;
    for (const ch of n) if (ch === q[j]) j++;
    if (j === q.length) return 2000 - n.length;
    return (c.desc || "").toLowerCase().includes(q) ? 1000 : 0;
  }
  const slashPop = document.createElement("div");
  slashPop.className = "pick-pop slash-pop"; slashPop.hidden = true; slashPop.setAttribute("role", "listbox");
  let slash = null; // { input, key, start, q, items, i }
  function slashClose() {
    if (!slash) return;
    slash = null;
    slashPop.hidden = true;
  }
  function slashRender() {
    const { items, i } = slash;
    slashPop.innerHTML = items.map((c, k) => `<button type="button" class="po${k === i ? " act" : ""}" role="option" aria-selected="${k === i}" data-k="${k}" tabindex="-1"${c.desc ? ` title="${(0, shared.esc)(c.desc)}"` : ""}>
      <span class="pl"><span><b class="sn">${(0, shared.esc)((c.sigil || "/") + c.name)}</b>${c.hint ? ` <i class="sh">${(0, shared.esc)(c.hint)}</i>` : ""}</span>${c.desc ? `<small>${(0, shared.esc)(c.desc)}</small>` : ""}</span>
      <span class="ss">${(0, shared.esc)(c.plugin || SLASH_SRC[c.src] || c.src || "")}</span></button>`).join("");
    (0, shared.$)(".po.act", slashPop)?.scrollIntoView({ block: "nearest" });
  }
  // The word being typed at the caret, if it is a command being started.
  function slashWord(input) {
    const v = input.value, pos = input.selectionStart;
    if (pos !== input.selectionEnd) return null;
    let s = pos;
    while (s > 0 && pos - s <= SLASH_WORD && !/\s/.test(v[s - 1])) s--;
    if (s > 0 && !/\s/.test(v[s - 1])) return null;
    const sig = v[s], q = v.slice(s + 1, pos);
    if ((sig !== "/" && sig !== "$") || /[/$]/.test(q)) return null;
    return { start: s, sig, q: q.toLowerCase() };
  }
  function slashUpdate(input, ctx) {
    const w = slashWord(input), c = w && ctx();
    if (!c || (w.sig === "$" && c.kind !== "codex")) { if (slash?.input === input) slashClose(); return; }
    const e = slashList(c);
    if (!e.list) {
      if (!e.waiting) e.waiting = e.p.then(() => { if (document.activeElement === input) slashUpdate(input, ctx); });
      return;
    }
    const word = new RegExp("(^|[:_-])" + (0, shared.reEsc)(w.q));
    const items = e.list.filter((x) => (c.builtins || x.src !== "builtin") && (w.sig === "/" || x.sigil === "$"))
      .map((x, k) => [slashScore(x, w.q, word), k, x]).filter((r) => r[0] > 0)
      .sort((a, b) => b[0] - a[0] || a[1] - b[1]).slice(0, SLASH_MAX).map((r) => r[2]);
    if (!items.length) { slashClose(); return; }
    // The highlight stays put only while the word does (a caret move, a fresh list).
    const keep = slash?.input === input && slash.start === w.start && slash.q === w.q ? slash.items[slash.i] : null;
    slash = { input, key: slashKey(c), start: w.start, q: w.q, items, i: Math.max(0, items.indexOf(keep)) };
    const box = input.closest(".cbox");
    if (slashPop.parentNode !== box) box.append(slashPop);
    slashPop.hidden = false;
    slashRender();
  }
  function slashPick(k) {
    const { input, start, items } = slash, c = items[k];
    slashClose();
    if (!c) return;
    const v = input.value;
    let end = input.selectionStart;
    while (end < v.length && !/\s/.test(v[end])) end++;
    const ins = (c.sigil || "/") + c.name + " ", rest = v.slice(end).replace(/^ /, "");
    input.value = v.slice(0, start) + ins + rest;
    input.focus();
    input.setSelectionRange(start + ins.length, start + ins.length);
    input.dispatchEvent(new Event("input"));
  }
  // A tap on the menu keeps the keyboard up; picking puts "/name " in.
  slashPop.addEventListener("mousedown", (e) => e.preventDefault());
  slashPop.addEventListener("click", (e) => {
    const b = e.target.closest(".po[data-k]");
    if (b && slash) slashPick(+b.dataset.k);
  });
  function bindSlash(input, ctx) {
    // Also run when the composer's session may have changed: a menu for another one goes.
    const prefetch = () => {
      const c = ctx();
      if (slash?.input === input && (!c || slashKey(c) !== slash.key)) slashClose();
      if (c) slashList(c);
    };
    input.addEventListener("focus", prefetch);
    // Programmatic writes (e.g. recalling a prompt-history entry) are not a
    // freshly typed "/", so they must not open the completion menu.
    input.addEventListener("input", (event) => { if (!event.promptHistoryRecall) slashUpdate(input, ctx); });
    input.addEventListener("click", () => slashUpdate(input, ctx));
    input.addEventListener("keyup", (e) => { if (/^(Arrow(Left|Right)|Home|End)$/.test(e.key)) slashUpdate(input, ctx); });
    input.addEventListener("blur", () => setTimeout(() => { if (slash?.input === input && document.activeElement !== input) slashClose(); }, 150));
    // Registered ahead of the composer's own Enter: a pick doesn't send.
    input.addEventListener("keydown", (e) => {
      if (slash?.input !== input || (0, shared.composing)(e)) return;
      const n = slash.items.length;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") slash.i = (slash.i + (e.key === "ArrowDown" ? 1 : -1) + n) % n, slashRender();
      else if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey && !e.metaKey && !e.ctrlKey)) slashPick(slash.i);
      else if (e.key === "Escape") slashClose();
      else return;
      e.preventDefault(); e.stopImmediatePropagation();
    });
    return prefetch;
  }

  // "派到": where this message's work runs. Shows the defaults from
  // 自动化 → 设置 (read again whenever this view opens); target holds only
  // what was picked here, so a message never carries a stale default.
  // targetDefaultLoaded: only a successful read is cached; the fallback below keeps retrying.
  let target = null, targetDefault = null, targetDefaultRequest, targetDefaultAuth = null, targetDefaultLoaded = false;
  let settingsRequest, settingsRequestAuth = null;
  const SETTINGS_READ_TIMEOUT_MS = 10_000;
  function settingsAuthVersion() {
    return typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0;
  }
  function readSuperSettings() {
    const authVersion = settingsAuthVersion();
    if (!settingsRequest || settingsRequestAuth !== authVersion) {
      const request = (0, shared.api)("/api/super/settings", {
        signal: AbortSignal.timeout(SETTINGS_READ_TIMEOUT_MS),
      }).finally(() => {
        if (settingsRequest === request) {
          settingsRequest = null;
          settingsRequestAuth = null;
        }
      });
      settingsRequest = request;
      settingsRequestAuth = authVersion;
    }
    return settingsRequest;
  }
  function invalidateSuperSettings() {
    settingsRequest = null;
    settingsRequestAuth = null;
    targetDefaultRequest = null;
    delete shared.autoInflight.settings;
  }
  function loadTargetDefault(fresh = false) {
    const authVersion = settingsAuthVersion();
    if (targetDefaultAuth !== authVersion) {
      targetDefaultAuth = authVersion;
      targetDefault = null;
      targetDefaultLoaded = false;
      targetDefaultRequest = null;
    }
    if (targetDefaultRequest) return targetDefaultRequest;
    if (targetDefaultLoaded && !fresh) return Promise.resolve();
    function staleRequest() { return targetDefaultRequest === request ? undefined : (targetDefaultRequest || undefined); }
    const request = readSuperSettings().then(({ settings: s }) => {
      if (targetDefaultRequest !== request || authVersion !== settingsAuthVersion()) return staleRequest();
      targetDefault = { machine: s.worker_machine || "", kind: (0, shared.shortKind)(s.worker_kind) || "claude", model: s.worker_model || "", effort: s.worker_effort || "", alias: s.worker_alias || "" };
      targetDefaultLoaded = true;
    }, (err) => {
      if (targetDefaultRequest !== request || authVersion !== settingsAuthVersion()) return staleRequest();
      console.warn("loading default target:", err);
      targetDefault ||= { machine: "", kind: "claude", model: "", effort: "", alias: "" };
    }).finally(() => { if (targetDefaultRequest === request) targetDefaultRequest = null; });
    targetDefaultRequest = request;
    return request;
  }
  async function renderTarget(fresh) {
    await loadTargetDefault(fresh);
    if (!targetDefault) return;
    // What was picked here over the defaults: picking only an agent leaves the
    // computer at its default, not unset.
    const t = targetNow();
    const ms = (0, shared.machineChoices)(t.machine);
    const fill = (sel, html) => { if (sel._html !== html) { sel._html = html; sel.innerHTML = html; } };
    const mSel = (0, shared.$)("#t-machine");
    fill(mSel, (0, shared.machineOptions)(ms, t.machine, targetDefault.machine));
    mSel.value = t.machine;
    mSel.hidden = ms.length < 2;
    (0, shared.syncPick)(mSel);
    mSel._pick?.classList.toggle("changed", t.machine !== targetDefault.machine);
    renderAliasChip();
    renderModelChips();
    (0, shared.$)("#super-composer")._selectDraft();
    if (shared.runOpen) (0, shared.$)("#run-composer")._selectDraft();
    (0, shared.$)("#super-input")._slashPrefetch?.();
  }
  // One two-level picker for the agent, its alias and the model: each agent
  // is a group holding this computer's aliases for it, then its models
  // without an alias. The chip reads "alias · model", or "agent · model".
  let aliasSeq = 0;
  async function renderAliasChip(refresh = false) {
    const seq = ++aliasSeq, authVersion = settingsAuthVersion(), defaults = targetDefault;
    if (!defaults) return;
    const t = targetNow(), sel = (0, shared.$)("#t-kind");
    const [all, infos] = await Promise.all([aliasesOn(t.machine),
      Promise.all(shared.AGENT_KINDS.map(([k]) => modelsFor(k, t.machine, refresh && k === t.kind)))]);
    if (seq !== aliasSeq || authVersion !== settingsAuthVersion() || defaults !== targetDefault) return;
    const list = aliasesOfKind(all, aliasKind(t.kind)), want = keptAlias(all, list, t.alias);
    // What is sent is what shows: an alias this agent doesn't have is dropped.
    if (target?.alias !== undefined && target.alias !== want) { target.alias = want; renderModelChips(); }
    const info = infos[shared.AGENT_KINDS.findIndex(([k]) => k === t.kind)];
    setModelRetry(sel, info, () => renderAliasChip(true));
    const html = agentModelOpts({ ...t, alias: want }, all, (0, shared.machineChoices)(t.machine).find((m) => m.id === t.machine)?.agents, infos);
    if (sel._html !== html) { sel._html = html; sel.innerHTML = html; }
    (0, shared.syncPick)(sel);
    const { model, d } = modelNow({ ...t, alias: want });
    const def = keptAlias(all, list, t.kind === defaults.kind ? defaults.alias : "");
    sel._pick?.classList.toggle("changed", t.kind !== defaults.kind || want !== def || (!want && model !== d.model));
  }
  function agentModelOpts(t, all, have, infos) {
    const now = modelNow(t), defLbl = globalThis.DuomuI18n?.t("mach.default") ?? "默认";
    const noAlias = globalThis.DuomuI18n?.t("picker.noAlias") ?? "不用 alias";
    const opt = (k, attrs, value, label, short, on) => `<option value="${(0, shared.esc)(k + ":" + value)}" data-kind="${k}" data-glyph="${k}" data-short="${(0, shared.esc)(short)}" ${attrs}${on ? " selected" : ""}>${(0, shared.esc)(label)}</option>`;
    return shared.AGENT_KINDS.map(([k, l], i) => {
      const info = infos[i] || {}, own = k === t.kind;
      const missing = Array.isArray(have) && !have.includes(k), off = missing && !own ? "disabled" : "";
      const list = aliasesOfKind(all, aliasKind(k));
      if (own && t.alias && !list.some((a) => a.name === t.alias)) list.unshift({ name: t.alias, kind: k, missing: true });
      const runs = (id) => modelName(id || info.default || "") || (globalThis.DuomuI18n?.t("pane.defaultModel") ?? "默认模型");
      const aliases = list.map((a) => opt(k, `data-alias="${(0, shared.esc)(a.name)}" data-sub="${(0, shared.esc)(a.missing ? (globalThis.DuomuI18n?.t("launch.notFoundOn") ?? "这台电脑上没读到") : aliasSub(a) || l)}"`,
        "a:" + a.name, a.name, `${a.name} · ${runs(aliasRuns(a))}`, own && a.name === t.alias)).join("");
      // Without an alias: the agent's own default (unless a dispatch default
      // names a model), then its list; the picked model stays listed.
      const d = own ? now.d : modelDefaults({ kind: k }), model = own ? now.model : d.model;
      const ms = [...(info.models || [])];
      if (model && !ms.some((m) => m.id === model)) ms.unshift({ id: model });
      const bare = own && !t.alias, attrs = (id) => `data-alias="" data-model="${(0, shared.esc)(id)}" data-sec="${(0, shared.esc)(noAlias)}"`;
      const models = (d.model ? "" : opt(k, `${attrs("")} data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("picker.agentOwnDefault") ?? "agent 自己的设置 · 默认")}"`, "m:",
        info.default ? (globalThis.DuomuI18n?.t("launch.defaultWith", { v: modelName(info.default) }) ?? ("默认（" + modelName(info.default) + "）")) : defLbl,
        `${shared.KIND_LABEL[k]} · ${runs("")}`, bare && !model))
        + ms.map((m) => opt(k, `${attrs(m.id)} data-sub="${(0, shared.esc)((modelName(m.id) !== m.id ? m.id : "") + (m.id === d.model ? " · " + defLbl : ""))}"`,
          "m:" + m.id, modelName(m.id), `${shared.KIND_LABEL[k]} · ${modelName(m.id)}`, bare && m.id === model)).join("");
      const sub = missing ? (globalThis.DuomuI18n?.t("launch.notInstalledShort") ?? "这台电脑没装")
        : own ? (t.alias ? `${t.alias} · ${runs(aliasRuns(list.find((a) => a.name === t.alias)))}` : `${noAlias} · ${runs(model)}`) : "";
      return `<optgroup label="${(0, shared.esc)(l)}" data-glyph="${k}"${sub ? ` data-sub="${(0, shared.esc)(sub)}"` : ""}${off ? " disabled" : ""}>${aliases}${models}</optgroup>`;
    }).join("");
  }
  // The default model and effort belong to the default kind of agent; any
  // other kind starts from that agent's own settings.
  const modelDefaults = (t) => t.kind === targetDefault.kind && t.alias === targetDefault.alias ? { model: targetDefault.model, effort: targetDefault.effort } : { model: "", effort: "" };
  const modelNow = (t) => { const d = modelDefaults(t); return { model: t.alias ? "" : t.model ?? d.model, effort: t.effort ?? d.effort, d }; };
  // The effort chip follows the model the agent and alias picker settled on.
  let chipSeq = 0;
  async function renderModelChips() {
    const seq = ++chipSeq, t = targetNow(), { model, effort, d } = modelNow(t);
    const eSel = (0, shared.$)("#t-effort");
    const [info, a] = await Promise.all([modelsFor(t.kind, t.machine), aliasNamed(t.machine, t.alias)]);
    if (seq !== chipSeq) return;
    const defLbl = globalThis.DuomuI18n?.t("mach.default") ?? "默认";
    const cur = modelOption(info, a ? aliasRuns(a) : model);
    const effs = effortsOf(info, cur);
    const eff = effs.includes(effort) ? effort : "";
    if (target?.effort && cur?.efforts && !eff && target.effort === effort) delete target.effort;
    const preferred = d.effort;
    const defE = defaultEffortOf(info, cur, preferred || a?.effort, a);
    const inheritProfile = !defE && aliasUsesOtherCodexConfig(a);
    const agentDecides = inheritProfile
      ? (globalThis.DuomuI18n?.t("effort.inheritProfile") ?? "继承 profile")
      : (globalThis.DuomuI18n?.t("pane.agentDecides") ?? "agent 自己定");
    const defEShort = EFFORT_LABEL[defE] || defE || defLbl;
    const defEText = globalThis.DuomuI18n?.t("launch.defaultWith", { v: EFFORT_LABEL[defE] || defE || agentDecides }) ?? `默认（${EFFORT_LABEL[defE] || defE || agentDecides}）`;
    let ehtml = `<option value="" data-short="${(0, shared.esc)(defEShort)}" data-sub="${(0, shared.esc)(preferred && defE === preferred ? (globalThis.DuomuI18n?.t("picker.dispatchDefault") ?? "派活默认") : (globalThis.DuomuI18n?.t("pane.agentOwn") ?? "agent 自己的设置"))}">${(0, shared.esc)(defEText)}</option>`;
    ehtml += effs.map((e) => `<option value="${(0, shared.esc)(e)}" data-short="${(0, shared.esc)(EFFORT_LABEL[e] || e)}" data-sub="${(0, shared.esc)(e)}" ${e === eff ? "selected" : ""}>${(0, shared.esc)(EFFORT_LABEL[e] || e)}</option>`).join("");
    if (eSel._html !== ehtml) { eSel._html = ehtml; eSel.innerHTML = ehtml; }
    eSel.value = eff === preferred ? "" : eff;
    eSel.hidden = effs.length === 0;
    (0, shared.syncPick)(eSel);
    eSel._pick?.classList.toggle("changed", eff !== preferred && eff !== "");
  }
  // More model names known (another list came in): redraw where they show.
  function renamedModels() {
    if (targetDefault) { renderAliasChip(); renderModelChips(); }
    if (shared.lastRouter) (0, shared.renderRouterModel)(shared.lastRouter);
    const v = shared.view === "pane" && (0, shared.find)(shared.current);
    if (v) (0, shared.renderSessionChips)(v);
    const f = (0, shared.$)("#settings-form");
    if (f?._bound) {
      for (const who of ["router", "worker"]) if (!f[who + "_model"]._pick?.classList.contains("editing")) (0, shared.fillModels)(f, who);
      (0, shared.renderAliasList)();
    }
  }
  const pick = (o) => { target = { ...(target || {}), ...o }; };
  (0, shared.$)("#t-machine").addEventListener("change", (e) => { pick({ machine: e.target.value }); renderTarget(); });
  // "kind" or "kind:alias". An alias brings the model and effort it pins; one
  // that pins none (or none at all) goes back to the defaults.
  // An alias brings the effort it pins (none: back to the defaults); another
  // model of the same agent keeps the effort picked.
  (0, shared.$)("#t-kind").addEventListener("change", async (e) => {
    const { kind, alias = "", model } = e.target.selectedOptions[0]?.dataset || {}, t = targetNow();
    if (!kind) return;
    const a = alias ? await aliasNamed(t.machine, alias) : null;
    pick({ kind, alias, model: alias ? undefined : model, ...(kind !== t.kind || alias || t.alias ? { effort: a?.effort || undefined } : {}) });
    renderTarget();
  });
  (0, shared.$)("#t-effort").addEventListener("change", (e) => { pick({ effort: e.target.value }); renderModelChips(); });
  const targetNow = () => {
    const d = targetDefault || { machine: "", kind: "claude", model: "", effort: "", alias: "" };
    const t = { ...d };
    for (const [k, v] of Object.entries(target || {})) if (v !== undefined) t[k] = v;
    if (target && "kind" in target && t.kind !== d.kind) { t.model = target.model; t.effort = target.effort; t.alias = target.alias ?? ""; }
    if (target && t.alias !== d.alias) t.effort = target.effort;
    return t;
  };

  // Quoting a message: rides along with what you send next, in Duomu's chat and agent sessions.
});
