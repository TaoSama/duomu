// The fallback card under the small-model providers (接入 → 小模型接入). It draws
// into its own mount, so nothing here ever redraws the provider form.
// The API contract is internal/duomu/small_model_api.go.
(() => {
  "use strict";
  const API = "/api/ext/small-model/failover";
  const MAX_SLOTS = 3;
  const DEFAULT_COOLDOWN = 15;
  const COOLDOWN_CHOICES = [5, DEFAULT_COOLDOWN, 30, 60];
  // A hub clock ahead of this one must not turn the wait for a cooldown into polling.
  const MIN_RECHECK_MS = 15e3;
  const MAX_TIMEOUT_MS = 2 ** 31 - 1;

  const t = (key, vars) => globalThis.DuomuI18n.t(key, vars);
  const esc = (s) => window.duomuMarkdown.esc(s);
  const dateLabel = (value) => globalThis.duomuRouterRecovery.recoveryDate(value) || "";
  const providerName = (p) => window.duomuSmallModel.providerDisplayName(p);
  const target = (slot) => `${slot.provider_id}\0${slot.model}`;
  const indexById = (chain) => new Map(chain.map((slot) => [slot.id, slot]));

  // Go leaves an empty chain out of the policy.
  function readPolicy(raw) {
    return {
      version: raw?.version || 0,
      enabled: !!raw?.enabled,
      base_cooldown_minutes: raw?.base_cooldown_minutes || DEFAULT_COOLDOWN,
      auto_restore: raw?.auto_restore ?? true,
      chain: (raw?.chain || []).map(({ id, enabled, provider_id, model }) => ({ id, enabled: !!enabled, provider_id, model })),
    };
  }
  const content = (policy) => JSON.stringify({ ...policy, version: 0 });
  const readView = (raw) => ({
    policy: readPolicy(raw?.policy),
    slots: raw?.slots || [],
    takeovers: raw?.active_takeovers || [],
    textOnly: raw?.text_only_models || {},
  });

  const reordered = (base, mine) => {
    const kept = (chain, other) => chain.filter((slot) => other.has(slot.id)).map((slot) => slot.id).join();
    return kept(base.chain, indexById(mine.chain)) !== kept(mine.chain, indexById(base.chain));
  };

  // Puts the edits that turned base into mine onto what another device saved
  // meanwhile. Whatever was not edited here keeps the other device's value.
  function replay(base, mine, remote) {
    const out = readPolicy(remote);
    for (const key of ["enabled", "base_cooldown_minutes", "auto_restore"]) {
      if (mine[key] !== base[key]) out[key] = mine[key];
    }
    const before = indexById(base.chain), here = indexById(mine.chain);
    out.chain = out.chain.filter((slot) => here.has(slot.id) || !before.has(slot.id));
    for (const slot of mine.chain) {
      const old = before.get(slot.id), current = out.chain.find((s) => s.id === slot.id);
      if (!old) {
        if (!current && !out.chain.some((s) => target(s) === target(slot))) out.chain.push({ ...slot });
        continue;
      }
      const retargeted = target(slot) !== target(old), toggled = slot.enabled !== old.enabled;
      if (!retargeted && !toggled) continue;
      if (!current) { out.chain.push({ ...slot }); continue; }
      if (toggled) current.enabled = slot.enabled;
      if (retargeted) Object.assign(current, { provider_id: slot.provider_id, model: slot.model });
    }
    if (reordered(base, mine)) {
      const rank = new Map(mine.chain.map((slot, i) => [slot.id, i]));
      out.chain.sort((a, b) => (rank.get(a.id) ?? MAX_SLOTS) - (rank.get(b.id) ?? MAX_SLOTS));
    }
    return out;
  }

  // Names the unsaved edits, and what the other device did to the same setting.
  function editNames(base, mine, remote) {
    const names = [];
    const clash = (text) => t("sm.fbElsewhere", { value: text });
    if (mine.enabled !== base.enabled) names.push(t("sm.fbSwitch"));
    if (mine.base_cooldown_minutes !== base.base_cooldown_minutes) {
      const theirs = remote.base_cooldown_minutes;
      names.push(t("sm.fbBackoff") + (theirs !== base.base_cooldown_minutes && theirs !== mine.base_cooldown_minutes
        ? clash(t("sm.fbMinutes", { n: theirs })) : ""));
    }
    if (mine.auto_restore !== base.auto_restore) names.push(t("sm.fbAfterCooldown"));
    const before = indexById(base.chain), here = indexById(mine.chain), there = indexById(remote.chain);
    const slotName = (chain, id) => t("fallback.backup", { n: chain.findIndex((slot) => slot.id === id) + 1 });
    const changed = (a, b) => !a || !b || target(a) !== target(b) || a.enabled !== b.enabled;
    const slotClash = (id) => before.has(id) && changed(before.get(id), there.get(id)) ? clash(t("sm.fbAlsoChanged")) : "";
    for (const slot of mine.chain) {
      if (changed(before.get(slot.id), slot)) names.push(slotName(mine.chain, slot.id) + slotClash(slot.id));
    }
    for (const slot of base.chain) {
      if (!here.has(slot.id)) names.push(t("fallback.remove", { n: base.chain.indexOf(slot) + 1 }) + slotClash(slot.id));
    }
    if (reordered(base, mine)) names.push(t("fallback.order"));
    return names;
  }

  const ready = (p) => !!p?.has_api_key && p.models?.length > 0;
  // The provider's models no other slot uses, its default one first.
  function freeModels(p, chain, exceptId) {
    const used = new Set(chain.filter((slot) => slot.id !== exceptId).map(target));
    const models = [...new Set([p.default_model, ...p.models])].filter((m) => p.models.includes(m));
    return models.filter((model) => !used.has(target({ provider_id: p.id, model })));
  }

  const STATUS = {
    active: ["ok", "sm.fbActive"], healthy: ["ok", "sm.statusReady"], limited: ["attn", "fallback.slotLimited"],
    error: ["bad", "fallback.checkFailed"], unbound: ["bad", "sm.fbUnbound"], no_key: ["bad", "sm.statusNoKey"],
    model_unavailable: ["bad", "sm.fbModelUnavailable"], disabled: ["", "fallback.disabled"], unknown: ["", "fallback.slotUnknown"],
  };

  function createController(deps) {
    const state = {
      loaded: false, loadError: "",
      view: readView(null),
      base: readPolicy(null), // the saved policy that draft was edited from
      draft: null, // edits that are not saved yet
      remote: null, // another device's policy that draft clashed with
      saveError: "",
      probes: new Map(), // slot id → the last check, and the hub's status it came with
      busy: "",
    };
    let host = null, epoch = 0, saving = false, reading = false, readAgain = false, timer = 0;
    const shown = () => state.draft || state.base;
    const blocked = () => !!(state.remote || state.saveError);
    const providers = () => deps.providers().providers;
    const provider = (id) => providers().find((p) => p.id === id);
    // The provider the next backup starts with, if there is room for one.
    const addable = (chain) => chain.length < MAX_SLOTS ? providers().find((p) => ready(p) && freeModels(p, chain).length) : undefined;

    // ── what the hub says

    const slotView = (slot) => state.view.slots.find((v) => v.id === slot.id && target(v) === target(slot) && v.status !== "disabled");
    const seenStatus = (slot) => { const v = slotView(slot); return v ? `${v.status} ${v.cooldown_end || ""}` : ""; };

    function adopt(raw) {
      const view = state.view = readView(raw);
      epoch++;
      Object.assign(state, { loaded: true, loadError: "" });
      for (const probe of state.probes.values()) probe.seen ||= seenStatus(probe);
      if (!state.draft) state.base = view.policy;
      else if (!saving && content(view.policy) === content(state.draft)) settle(view.policy);
      else if (blocked() && view.policy.version !== state.base.version) { state.remote = view.policy; state.saveError = ""; }
      const refs = {};
      for (const slot of view.policy.chain) refs[slot.provider_id] = (refs[slot.provider_id] || 0) + 1;
      deps.onRefs(refs);
      schedule();
    }
    // An answer that was overtaken by a newer one is read again instead of used.
    const adoptIfCurrent = (raw, at) => { if (at === epoch) adopt(raw); else void refresh(); };
    function settle(policy) {
      Object.assign(state, { base: policy, draft: null, remote: null, saveError: "" });
    }
    // The hub ends a cooldown without telling, so ask again when the next one is over.
    function schedule() {
      clearTimeout(timer);
      const ends = [...state.view.takeovers.filter((tk) => tk.phase === "active"), ...state.view.slots.filter((s) => s.status === "limited")]
        .map((row) => Date.parse(row.cooldown_end)).filter(Boolean);
      if (!ends.length) return;
      const wait = Math.min(...ends) - Date.now() + 1000;
      timer = setTimeout(() => { if (host?.isConnected && !document.hidden) void refresh(); }, Math.min(Math.max(wait, MIN_RECHECK_MS), MAX_TIMEOUT_MS));
    }
    async function refresh() {
      if (reading) { readAgain = true; return; }
      reading = true;
      do {
        readAgain = false;
        const at = epoch;
        try {
          const res = await deps.api(API);
          if (at === epoch) adopt(res); else readAgain = true;
        } catch (err) {
          if (!state.loaded) state.loadError = err.message;
        }
      } while (readAgain);
      reading = false;
      draw();
    }

    // ── edits and saving

    function edit(change) {
      const next = readPolicy(shown());
      change(next);
      state.saveError = "";
      if (!saving && content(next) === content(state.base)) settle(state.remote || state.base);
      else state.draft = next;
      draw();
      void save();
    }
    async function save() {
      if (saving || blocked()) return;
      saving = true;
      while (state.draft && !blocked()) {
        const sent = state.draft;
        let lost = false;
        try {
          const res = await deps.api(API, { body: { ...sent, version: state.base.version } });
          state.base = readPolicy(res.policy);
          if (content(state.draft) === content(state.base)) state.draft = null;
          adopt(res);
        } catch (err) {
          if (err.status === 409 && err.data?.failover) {
            adopt(err.data.failover);
            const theirs = state.view.policy;
            if (content(theirs) === content(state.draft)) settle(theirs); else state.remote = theirs;
          } else {
            state.saveError = err.message;
            lost = !err.status;
          }
        }
        // The request may have arrived even though its answer did not.
        if (lost) void refresh();
        draw();
      }
      saving = false;
    }
    function applyMine() {
      const merged = replay(state.base, state.draft, state.remote);
      if (merged.chain.length > MAX_SLOTS) { deps.toast(t("sm.fbFull", { n: MAX_SLOTS }), "attn"); return; }
      settle(state.remote);
      if (content(merged) !== content(state.base)) state.draft = merged;
      draw();
      focusKey("enabled");
      void save();
    }

    // ── checks

    async function whileBusy(key, work) {
      if (state.busy) return;
      state.busy = key;
      draw();
      try { await work(); } catch (err) { deps.toast(err.message, "attn"); }
      state.busy = "";
      draw();
    }
    const check = () => whileBusy("check", async () => {
      const at = epoch;
      const res = await deps.api(`${API}/probe`, { body: { policy: shown() } });
      adoptIfCurrent(res.failover, at);
      for (const probe of res.slots) {
        if (probe.status !== "disabled") state.probes.set(probe.id, { ...probe, seen: seenStatus(probe) });
      }
      const failed = res.slots.some((probe) => !["healthy", "disabled"].includes(probe.status));
      deps.toast(t("fallback.checked"), failed ? "attn" : "");
    });
    const primaryKey = (tk) => `primary:${tk.primary_provider_id}:${tk.primary_model}`;
    const tryPrimary = (tk) => whileBusy(primaryKey(tk), async () => {
      const at = epoch;
      const res = await deps.api(`${API}/${tk.phase === "primary_ready" ? "restore" : "probe-primary"}`, {
        body: { provider_id: tk.primary_provider_id, model: tk.primary_model },
      });
      adoptIfCurrent(res.failover, at);
      const until = dateLabel(res.cooldown_end);
      if (res.restored) deps.toast(t("sm.fbRestoredToast", { primary: primaryLabel(tk) }));
      else if (res.status === "healthy") deps.toast(t("sm.fbConfigChanged"), "attn");
      else if (res.status === "limited") deps.toast(until ? t("fallback.primaryLimitedUntil", { at: until }) : t("fallback.primaryLimited"), "attn");
      else deps.toast(res.status === "error" ? res.error_summary || t("fallback.checkFailed") : t(STATUS[res.status][1]), "attn");
    });

    // ── drawing

    const key = (name) => ` data-sm-fb-key="${esc(name)}"`;
    const busyAttr = (name) => state.busy === name ? ` aria-busy="true"` : "";
    const primaryLabel = (tk) => `${tk.primary_provider_name || tk.primary_provider_id} / ${tk.primary_model}`;
    const option = (value, label, { selected, disabled, badge, dot, sub } = {}) =>
      `<option value="${esc(value)}"${dot ? ` data-dot="${dot}"` : ""}${sub ? ` data-sub="${esc(sub)}"` : ""}${badge ? ` data-badge="${esc(badge)}"` : ""}${selected ? " selected" : ""}${disabled ? " disabled" : ""}>${esc(label)}</option>`;

    function providerOptions(slot, chain) {
      const options = providers().map((p) => {
        const full = ready(p) && !freeModels(p, chain, slot.id).length;
        return option(p.id, providerName(p), {
          selected: p.id === slot.provider_id, disabled: p.id !== slot.provider_id && (!ready(p) || full),
          dot: p.has_api_key ? "online" : "offline", sub: window.duomuSmallModel.protoShort(p.protocol),
          badge: !p.has_api_key ? t("sm.statusNoKey") : full ? t("sm.fbAdded") : "",
        });
      });
      if (!provider(slot.provider_id)) options.unshift(option(slot.provider_id, t("sm.fbUnbound"), { selected: true, dot: "offline" }));
      return options.join("");
    }
    function modelOptions(slot, chain) {
      const p = provider(slot.provider_id), models = p?.models || [];
      const free = p ? freeModels(p, chain, slot.id) : [];
      const textOnly = state.view.textOnly[slot.provider_id] || [];
      const options = models.map((m) => option(m, m, {
        selected: m === slot.model, disabled: m !== slot.model && !free.includes(m),
        badge: [m === p.default_model && t("sm.defaultTag"), textOnly.includes(m) && t("sm.fbTextOnly"), !free.includes(m) && t("sm.fbAdded")].filter(Boolean).join(" · "),
      }));
      if (!models.includes(slot.model)) options.unshift(option(slot.model, slot.model, { selected: true, badge: models.length ? t("sm.fbModelUnavailable") : "" }));
      return options.join("");
    }

    function statusHTML(slot) {
      const p = provider(slot.provider_id), view = slotView(slot);
      const probe = state.probes.get(slot.id);
      let info = view || { status: "unknown" };
      if (probe && target(probe) === target(slot) && probe.seen === seenStatus(slot) && !(info.status === "active" && probe.status === "healthy")) info = probe;
      let status = !slot.enabled ? "disabled" : !p ? "unbound" : !p.has_api_key ? "no_key"
        : p.models?.length && !p.models.includes(slot.model) ? "model_unavailable" : info.status;
      const at = dateLabel(info.cooldown_end);
      // The last answer was a limit, and that limit is over.
      if (status === "limited" && !at) status = "unknown";
      const [tone, label] = STATUS[status] || STATUS.unknown;
      const tip = status === "limited" || status === "error" ? info.error_summary : "";
      return `<span${tone ? ` class="pill ${tone}"` : ""}${tip ? ` title="${esc(tip)}"` : ""}>${esc(t(label, { at }))}</span>`;
    }

    function headHTML(policy, expanded) {
      if (!state.loaded) return `<h4>${esc(t("sm.fbTitle"))}</h4>`;
      const checkable = policy.chain.some((slot) => slot.enabled);
      return `<label class="check"><input type="checkbox" data-sm-fb-enabled${key("enabled")}${policy.enabled ? " checked" : ""}><span>${esc(t("sm.fbTitle"))}</span></label>
        <div class="fb-head-actions set-row-acts">
          ${expanded ? `<button type="button" class="btn small" data-sm-fb-action="check"${key("check")}${busyAttr("check")}${checkable ? "" : " disabled"}>${esc(t(state.busy === "check" ? "fallback.probing" : "fallback.check"))}</button>` : ""}
          <button type="button" class="btn small" data-sm-fb-action="add"${key("add")}${addable(policy.chain) ? "" : " disabled"}>${deps.ico("plus")}${esc(t("fallback.add"))}</button>
        </div>`;
    }
    function barHTML(lead, detail, buttons, tip) {
      return `<div class="fb-cooldown" role="status">
        <div class="fb-bar-text"${tip ? ` title="${esc(tip)}"` : ""}><span class="dot quota-cooling" aria-hidden="true"></span><span><strong>${esc(lead)}</strong>${detail ? ` · ${esc(detail)}` : ""}</span></div>
        <div class="fb-bar-actions">${buttons}</div>
      </div>`;
    }
    const barButton = (action, label, primary) => `<button type="button" class="btn small${primary ? " primary" : ""}" data-sm-fb-action="${action}"${key(action)}>${esc(t(label))}</button>`;
    function noticeHTML() {
      if (state.remote) {
        return barHTML(t("sm.fbConflict"), editNames(state.base, state.draft, state.remote).join(t("sm.fbListSep")),
          barButton("discard", "sm.fbUseLatest") + barButton("apply", "sm.fbApplyMine", true));
      }
      if (state.saveError) return barHTML(t("sm.fbNotSaved"), state.saveError, barButton("discard", "sm.fbDiscard") + barButton("retry", "common.retry", true));
      if (!state.loaded) return barHTML(t("sm.fbLoadFailed"), state.loadError, barButton("reload", "common.retry"));
      return "";
    }
    function takeoverHTML(tk) {
      const isReady = tk.phase === "primary_ready", at = dateLabel(tk.cooldown_end), primary = primaryLabel(tk), name = primaryKey(tk);
      const lead = isReady ? t("sm.fbTakeoverReady", { primary }) : at ? t("sm.fbTakeoverCooling", { primary, at }) : t("sm.fbTakeoverCoolingNoAt", { primary });
      const detail = t("sm.fbTakeoverBy", { n: tk.slot_number, backup: tk.backup_provider_name || tk.backup_provider_id });
      const label = state.busy === name ? "fallback.probing" : isReady ? "fallback.probeRestore" : "fallback.probe";
      return barHTML(lead, detail, `<button type="button" class="btn small${isReady ? " primary" : ""}" data-sm-fb-primary="${esc(name)}"${key(name)}${busyAttr(name)}>${esc(t(label))}</button>`, tk.error_summary);
    }
    function rowHTML(slot, i, chain) {
      const n = i + 1;
      const select = (field, label, title, options) => `<label class="fb-cell"><span>${esc(label)}</span><select data-sm-fb-field="${field}" data-title="${esc(title)}" aria-label="${esc(t("fallback.slotField", { n, field: label }))}">${options}</select></label>`;
      const op = (action, icon, disabled, danger) => `<button type="button" class="icon-btn${danger ? " danger" : ""}" data-sm-fb-action="${action}"${key(`${slot.id}:${action}`)} aria-label="${esc(t(`fallback.${action}`, { n }))}"${disabled ? " disabled" : ""}>${deps.ico(icon)}</button>`;
      return `<div class="fb-row${slot.enabled ? "" : " off"}" data-sm-fb-row="${esc(slot.id)}">
        <label class="fb-idx"><input type="checkbox" data-sm-fb-field="enabled"${key(`${slot.id}:enabled`)} aria-label="${esc(t("fallback.enable", { n }))}"${slot.enabled ? " checked" : ""}><span>#${n}</span></label>
        ${select("provider_id", t("sm.fbProvider"), t("sm.fbPickProvider"), providerOptions(slot, chain))}
        ${select("model", t("sm.fbModel"), t("sm.fbPickModel"), modelOptions(slot, chain))}
        <div class="fb-status"></div>
        <div class="fb-ops">${op("up", "arrow-up", i === 0)}${op("down", "arrow-down", i === chain.length - 1)}${op("remove", "x", false, true)}</div>
      </div>`;
    }
    function listHTML(chain) {
      if (!chain.length) return `<div class="fb-empty">${esc(t("fallback.empty"))}</div>`;
      const heads = ["fallback.order", "sm.fbProvider", "sm.fbModel", "fallback.status", "fallback.actions"].map((name) => `<span>${esc(t(name))}</span>`);
      return `<div class="fb-list-head" aria-hidden="true">${heads.join("")}</div><div class="fb-chain">${chain.map(rowHTML).join("")}</div>`;
    }
    function policyHTML(policy) {
      const base = policy.base_cooldown_minutes;
      const minutes = [...new Set([...COOLDOWN_CHOICES, base])].sort((a, b) => a - b);
      const field = (name, label, options) => `<label class="set-row-field"><span class="set-row-key">${esc(label)}</span><span class="set-row-val"><select data-sm-fb-policy="${name}" data-title="${esc(label)}">${options}</select></span></label>`;
      return field("base_cooldown_minutes", t("sm.fbBackoff"), minutes.map((n) => option(n, t("fallback.backoffMinutes", { n }), { selected: n === base })).join(""))
        + field("auto_restore", t("sm.fbAfterCooldown"), option("auto", t("sm.fbAutoRestore"), { selected: policy.auto_restore }) + option("prompt", t("fallback.prompt"), { selected: !policy.auto_restore }));
    }

    // Redraws only the parts that changed, so a refresh leaves an open picker alone.
    function setPart(name, html) {
      const el = host.querySelector(`[data-sm-fb-part="${name}"]`);
      el.hidden = !html;
      if (el._html === html) return;
      el.innerHTML = el._html = html;
      el.querySelectorAll("select").forEach((sel) => {
        deps.enhance(sel);
        const id = sel.closest("[data-sm-fb-row]")?.dataset.smFbRow;
        sel._pick.dataset.smFbKey = id ? `${id}:${sel.dataset.smFbField}` : sel.dataset.smFbPolicy;
      });
    }
    const byKey = (name) => host.querySelector(`[data-sm-fb-key="${CSS.escape(name)}"]`);
    // A control that went away or got disabled hands the focus to its row, then to the card.
    function focusKey(name) {
      const usable = [name, `${name.split(":")[0]}:enabled`, "add", "enabled"].map(byKey).find((el) => el && !el.disabled);
      if (usable !== document.activeElement) usable?.focus({ preventScroll: true });
    }
    function draw() {
      syncNote();
      if (!host?.isConnected) return;
      const policy = shown(), expanded = policy.enabled || policy.chain.length > 0 || blocked();
      const visible = deps.providers().loaded && (state.loaded || state.loadError) && (expanded || providers().length > 0);
      host.hidden = !visible;
      if (!visible) return;
      const focused = host.contains(document.activeElement) ? document.activeElement.dataset.smFbKey : "";
      setPart("head", headHTML(policy, expanded));
      setPart("notice", noticeHTML());
      setPart("takeovers", state.view.takeovers.map(takeoverHTML).join(""));
      setPart("list", expanded ? listHTML(policy.chain) : "");
      for (const slot of policy.chain) {
        const el = host.querySelector(`[data-sm-fb-row="${CSS.escape(slot.id)}"] .fb-status`), html = statusHTML(slot);
        if (el._html !== html) el.innerHTML = el._html = html;
      }
      setPart("policy", expanded ? policyHTML(policy) : "");
      setPart("note", expanded ? `${esc(t("sm.fbNoteCost"))}<br>${esc(t("sm.fbNoteScope"))}` : "");
      if (focused) focusKey(focused);
    }
    // One quiet line next to the extension's own status.
    function syncNote() {
      const box = document.querySelector('.ext-card[data-ext="small-model"] .ext-status > div');
      if (!box) return;
      const rows = state.view.takeovers, [first] = rows;
      const text = !first ? "" : rows.length > 1 ? t("sm.fbExtTakeoverSubMany", { count: rows.length })
        : t(first.phase === "primary_ready" ? "sm.fbExtTakeoverSubReady" : "sm.fbExtTakeoverSub", { primary: primaryLabel(first), n: first.slot_number });
      let note = box.querySelector(".sm-ext-takeover-note");
      if (!text) { note?.remove(); return; }
      if (!note) box.append(note = Object.assign(document.createElement("span"), { className: "sm-ext-takeover-note" }));
      if (note.textContent !== text) note.textContent = text;
    }

    // ── events

    function onChange(e) {
      const el = e.target;
      if (el.matches("[data-sm-fb-enabled]")) return edit((policy) => { policy.enabled = el.checked; });
      if (el.dataset.smFbPolicy === "base_cooldown_minutes") return edit((policy) => { policy.base_cooldown_minutes = +el.value; });
      if (el.dataset.smFbPolicy === "auto_restore") return edit((policy) => { policy.auto_restore = el.value === "auto"; });
      const id = el.closest("[data-sm-fb-row]")?.dataset.smFbRow;
      if (!id) return;
      edit((policy) => {
        const slot = policy.chain.find((s) => s.id === id);
        if (el.dataset.smFbField === "enabled") slot.enabled = el.checked;
        if (el.dataset.smFbField === "model") slot.model = el.value;
        if (el.dataset.smFbField === "provider_id") {
          Object.assign(slot, { provider_id: el.value, model: freeModels(provider(el.value), policy.chain, id)[0] });
        }
      });
    }
    function add() {
      const { chain } = shown(), from = addable(chain);
      if (!from) return;
      const id = "fb_" + crypto.getRandomValues(new Uint32Array(2)).join("_");
      edit((policy) => { policy.chain.push({ id, enabled: true, provider_id: from.id, model: freeModels(from, chain)[0] }); });
      focusKey(`${id}:provider_id`);
    }
    async function remove(id) {
      const n = shown().chain.findIndex((slot) => slot.id === id) + 1;
      if (!await deps.ask({ title: t("fallback.remove", { n }), warn: true })) return;
      const { chain } = shown(), i = chain.findIndex((slot) => slot.id === id);
      if (i < 0) return;
      const next = chain[i + 1] || chain[i - 1];
      edit((policy) => { policy.chain.splice(i, 1); });
      focusKey(next ? `${next.id}:remove` : "add");
    }
    function move(id, step) {
      edit(({ chain }) => {
        const i = chain.findIndex((slot) => slot.id === id);
        [chain[i], chain[i + step]] = [chain[i + step], chain[i]];
      });
    }
    function onClick(e) {
      const button = e.target.closest("button");
      if (!button || button.disabled) return;
      if (button.dataset.smFbPrimary) {
        const tk = state.view.takeovers.find((row) => primaryKey(row) === button.dataset.smFbPrimary);
        if (tk) void tryPrimary(tk);
        return;
      }
      const id = button.closest("[data-sm-fb-row]")?.dataset.smFbRow;
      const actions = {
        check, add, apply: applyMine, reload: refresh,
        discard: () => { settle(state.remote || state.base); draw(); focusKey("enabled"); },
        retry: () => { state.saveError = ""; draw(); focusKey("enabled"); void save(); },
        up: () => move(id, -1), down: () => move(id, 1), remove: () => remove(id),
      };
      void actions[button.dataset.smFbAction]?.();
    }

    function bind(el, { skipFetch } = {}) {
      host = el;
      host.hidden = true;
      host.innerHTML = `<section class="card set-sec fb-section" id="sm-failover-settings">
        <header class="set-head fb-head set-row-head" data-sm-fb-part="head"></header>
        <div class="fb-cooldown-stack" data-sm-fb-part="notice"></div>
        <div class="fb-cooldown-stack" data-sm-fb-part="takeovers"></div>
        <div class="fb-list" data-sm-fb-part="list"></div>
        <div class="set-grid set-row-fields set-row-divided fb-policy" data-sm-fb-part="policy"></div>
        <p class="fb-note" data-sm-fb-part="note"></p>
      </section>`;
      host.addEventListener("change", onChange);
      host.addEventListener("click", onClick);
      if (!skipFetch) { state.probes.clear(); void refresh(); }
      draw();
    }
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden && host?.isConnected && state.loaded) void refresh();
    });

    return { bind, draw, providersChanged: ({ changed } = {}) => { draw(); if (changed) void refresh(); } };
  }

  window.duomuSmallModelFailover = { createController, replay, readPolicy };
})();
