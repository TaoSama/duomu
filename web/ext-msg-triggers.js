// Controller & event bindings for minimal message trigger rules (接入 → 飞书).
// Compact rule list lives on the settings page; editing and the filter-records
// ledger run inside a single-rule sheet dialog.
(() => {
  "use strict";
  const tx = (key, vars, zh) => globalThis.CollieI18n?.t(key, vars, zh)
    ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh);

  const MT_FOCUS_ATTRS = [
    (el) => {
      const open = el.getAttribute?.("data-mt-open");
      if (!open) return "";
      const tab = el.getAttribute?.("data-mt-tab");
      const base = `[data-mt-open="${CSS.escape(open)}"]` + (tab ? `[data-mt-tab="${CSS.escape(tab)}"]` : "");
      return el.classList?.contains?.("mt-rule-row-main") ? `.mt-rule-row-main${base}` : `.mt-row-ops ${base}`;
    },
    "data-mt-batch-mode", "data-mt-quota-mode", "data-mt-filter-mode", "data-mt-exec-mode", "data-mt-mode",
    "data-mt-scope", "data-mt-opt", "data-mt-field", "data-mt-tab", "data-mt-lf", "data-mt-win",
    "data-mt-inline", "data-mt-logs", "data-mt-chat",
    "data-mt-toggle-enabled", "data-mt-toggle-footer", "data-mt-toggle-reaction", "data-mt-toggle-writes",
    "data-mt-chat-q", "data-mt-new",
    (el) => (el.closest?.(".mt-reaction") ? ".mt-reaction .emoji-current" : ""),
  ];

  function view() {
    return window.collieMsgTriggersView || {};
  }

  function chats() {
    return window.collieMsgTriggerChats || null;
  }

  function createController(deps) {
    const state = {
      channel: "larkx",
      window: "7d",
      logFilter: "all",
      rules: [],
      stats: {},
      totalStats: { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0, saved_pct: 0 },
      providers: [],
      readiness: {},
      smEnabled: false,
      feishuNoWrites: false,
      ruleReactionOn: false,
      defaultReaction: "",
      groups: [],
      draft: null,
      draftDirty: false,
      modal: null,
      sheetNotice: null,
      hits: [],
      hitsRuleID: "",
      hitsWindow: "",
      hitsLoaded: false,
      hitsLoading: false,
      loaded: false,
      loading: false,
    };
    let hostEl = null;
    let sheetEl = null;
    let sheetOpener = null;
    let sheetOpenerSel = "";
    let refreshSeq = 0;
    let hitsSeq = 0;
    let ctxSig = "";

    function normalizeGroups(groups = []) {
      return (groups || []).map((c) => ({
        id: c.chat || c.id,
        name: c.name || c.chat || c.id,
        muted: !!c.muted,
        bot: !!c.bot || !!c.tags?.includes?.("bot"),
      }));
    }

    function syncDraftFromDOM() {
      const root = sheetEl || hostEl;
      if (!root || !state.draft) return;
      const nameEl = sheetEl?.querySelector('[data-mt-field="name"]');
      const filterEl = sheetEl?.querySelector('[data-mt-field="filter_prompt"]');
      const exactEl = sheetEl?.querySelector('[data-mt-field="filter_exact"]');
      const patternEl = sheetEl?.querySelector('[data-mt-field="filter_pattern"]');
      const reactMinEl = sheetEl?.querySelector('[data-mt-field="reaction_min_count"]');
      const reactListMinEl = sheetEl?.querySelector('[data-mt-field="reaction_reactor_min_count"]');
      const reactorsEl = sheetEl?.querySelector('[data-mt-field="reaction_reactors"]');
      const llmEl = sheetEl?.querySelector('[data-mt-field="llm_prompt"]');
      const fixedEl = sheetEl?.querySelector('[data-mt-field="fixed_reply"]');
      const batchQuietEl = sheetEl?.querySelector('[data-mt-field="batch_quiet"]');
      const batchMaxWaitEl = sheetEl?.querySelector('[data-mt-field="batch_max_wait"]');
      const quotaWindowEl = sheetEl?.querySelector('[data-mt-field="quota_window"]');
      const quotaMaxEl = sheetEl?.querySelector('[data-mt-field="quota_max"]');
      const incBotEl = sheetEl?.querySelector('[data-mt-opt="include_bot"]');
      const incMutedEl = sheetEl?.querySelector('[data-mt-opt="include_muted"]');
      const incTopicEl = sheetEl?.querySelector('[data-mt-opt="include_topic_groups"]');
      if (nameEl) state.draft.name = nameEl.value;
      if (filterEl) state.draft.filter_prompt = filterEl.value;
      if (exactEl) state.draft.filter_exact = exactEl.value;
      if (patternEl) state.draft.filter_pattern = patternEl.value;
      if (reactMinEl) state.draft.reaction_min_count = reactMinEl.value;
      if (reactListMinEl) state.draft.reaction_reactor_min_count = reactListMinEl.value;
      if (reactorsEl) state.draft.reaction_reactors = reactorsEl.value;
      if (llmEl) state.draft.llm_prompt = llmEl.value;
      if (fixedEl) state.draft.fixed_reply = fixedEl.value;
      if (batchQuietEl) state.draft.batch_quiet = batchQuietEl.value;
      if (batchMaxWaitEl) state.draft.batch_max_wait = batchMaxWaitEl.value;
      if (quotaWindowEl) state.draft.quota_window = quotaWindowEl.value;
      if (quotaMaxEl) state.draft.quota_max = quotaMaxEl.value;
      if (incBotEl) state.draft.include_bot = !!incBotEl.checked;
      if (incMutedEl) state.draft.include_muted = !!incMutedEl.checked;
      if (incTopicEl) state.draft.include_topic_groups = !!incTopicEl.checked;
    }

    function resetHits() {
      state.hits = [];
      state.hitsRuleID = "";
      state.hitsWindow = "";
      state.hitsLoaded = false;
      state.hitsLoading = false;
    }

    function setNotice(text, kind = "attn") {
      state.sheetNotice = text ? { text, kind } : null;
      draw(["sheet"]);
    }

    function clearNotice() {
      if (state.sheetNotice) {
        state.sheetNotice = null;
        draw(["sheet"]);
      }
    }

    // A modal <dialog> closes silently when its node is moved out of the
    // document (parent redraws replace the mount). Re-open it while state
    // still says the sheet should be present.
    function reopenSheetIfNeeded() {
      if (state.modal && sheetEl && sheetEl.isConnected && !sheetEl.open) {
        try { sheetEl.showModal(); } catch {}
      }
    }

    function ensureSlots(el) {
      if (!el || typeof document === "undefined" || typeof el.appendChild !== "function") return null;
      let card = el.querySelector('[data-mt-slot="card"]');
      sheetEl = el.querySelector('[data-mt-sheet]');
      if (!card || !sheetEl) {
        el.innerHTML = `<div data-mt-slot="card"></div><dialog class="sheet mt-sheet" data-mt-sheet aria-modal="true" aria-labelledby="mt-sheet-title"></dialog>`;
        card = el.querySelector('[data-mt-slot="card"]');
        sheetEl = el.querySelector('[data-mt-sheet]');
      }
      return { card, sheet: sheetEl };
    }

    function draw(parts = null) {
      if (!hostEl || !hostEl.isConnected) return;
      const slots = ensureSlots(hostEl);
      if (!slots) {
        hostEl.innerHTML = view().renderAll(state);
        return;
      }
      const want = (k) => !parts || parts.includes(k);
      if (want("card")) {
        const h = view().renderCompactCard(state);
        if (slots.card._mtHtml !== h) {
          const restore = globalThis.collieViewState?.captureViewState(slots.card, { focusAttrs: MT_FOCUS_ATTRS });
          slots.card._mtHtml = h;
          slots.card.innerHTML = h;
          restore?.();
        }
      }
      if (want("sheet") && sheetEl) {
        const h = view().renderRuleSheet(state);
        if (sheetEl._mtHtml !== h) {
          const nextView = state.modal && state.draft
            ? `${state.draft.isNew ? "__new" : (state.draft.id || "")}:${state.modal.tab === "logs" && !state.draft.isNew ? "logs" : "config"}`
            : "";
          const sameView = !!nextView && sheetEl._mtView === nextView;
          const restore = globalThis.collieViewState?.captureViewState(sheetEl, {
            scroll: sameView ? [".mt-sheet-body", ".mt-chat-chips", ".mt-msel-list"] : null,
            focusAttrs: MT_FOCUS_ATTRS,
          });
          sheetEl._mtHtml = h;
          sheetEl._mtView = nextView;
          sheetEl.innerHTML = h;
          restore?.();
        }
      }
    }

    // Runs onProceed immediately when the draft is clean; otherwise asks once.
    function requestDiscard(onProceed) {
      syncDraftFromDOM();
      if (!state.draft || !state.draftDirty) {
        onProceed();
        return;
      }
      Promise.resolve(deps.ask({
        title: tx("mt.discardTitle", null, "放弃未保存修改？"),
        text: tx("mt.discardText", null, "当前规则有未保存的配置修改，关闭后需要重新编辑。"),
        ok: tx("mt.discardOk", null, "放弃修改"),
        warn: true,
      })).then((ok) => {
        if (ok) {
          state.draftDirty = false;
          onProceed();
        }
      });
    }

    function actuallyCloseSheet() {
      const opener = sheetOpener, openerSel = sheetOpenerSel;
      sheetOpener = null;
      sheetOpenerSel = "";
      if (sheetEl && sheetEl.open) sheetEl.close();
      state.modal = null;
      state.draft = null;
      state.draftDirty = false;
      state.sheetNotice = null;
      chats()?.reset(state);
      resetHits();
      draw(["sheet"]);
      const cardSlot = hostEl?.querySelector?.('[data-mt-slot="card"]');
      const target = opener?.isConnected ? opener : (openerSel ? cardSlot?.querySelector?.(openerSel) : null);
      target?.focus?.({ preventScroll: true });
    }

    function closeSheet() {
      requestDiscard(actuallyCloseSheet);
    }

    async function loadHits(ruleID) {
      const seq = ++hitsSeq;
      if (!ruleID) {
        resetHits();
        draw(["sheet"]);
        return;
      }
      const verdict = state.logFilter;
      const win = state.window;
      state.hitsLoading = true;
      draw(["sheet"]);
      try {
        const res = await deps.api(`/api/super/watches/${encodeURIComponent(ruleID)}/hits?verdict=${encodeURIComponent(verdict)}&window=${encodeURIComponent(win)}&limit=50`);
        if (seq !== hitsSeq) return;
        state.hits = res.hits || [];
        state.hitsRuleID = ruleID;
        state.hitsWindow = win;
        state.hitsLoaded = true;
      } catch (err) {
        if (seq !== hitsSeq) return;
        state.hits = [];
        setNotice(err.message, "attn");
      } finally {
        if (seq === hitsSeq) {
          state.hitsLoading = false;
          draw(["sheet"]);
        }
      }
    }

    function openRule(ruleID, tab) {
      const proceed = () => {
        const rule = ruleID ? state.rules.find((r) => r.id === ruleID) : null;
        if (ruleID && !rule) return;
        if (!state.modal && typeof document !== "undefined") {
          sheetOpener = document.activeElement;
          const cardSlot = hostEl?.querySelector?.('[data-mt-slot="card"]');
          sheetOpenerSel = globalThis.collieViewState?.captureFocus(cardSlot, MT_FOCUS_ATTRS) || "";
        }
        syncDraftFromDOM();
        state.draft = rule ? view().ruleToDraft(rule, state.providers) : view().ruleToDraft(null, state.providers);
        state.draftDirty = false;
        state.sheetNotice = null;
        state.modal = { tab: rule ? tab : "config" };
        chats()?.reset(state);
        state.logFilter = "all";
        if (state.hitsRuleID !== state.draft.id) resetHits();
        draw(["sheet"]);
        if (sheetEl && !sheetEl.open) {
          try { sheetEl.showModal(); } catch {}
        }
        if (!rule) sheetEl?.querySelector?.('[data-mt-field="name"]')?.focus?.();
        if (state.modal.tab === "logs" && state.draft.id) loadHits(state.draft.id);
      };
      if (state.modal && state.draftDirty) requestDiscard(proceed);
      else proceed();
    }

    async function refresh(opts = {}) {
      const { refreshHits = true } = opts;
      const seq = ++refreshSeq;
      const win = state.window;
      state.loading = true;
      try {
        const [watchRes, smRes] = await Promise.all([
          deps.api(`/api/super/watches?all=1&kind=rule&channel=${encodeURIComponent(state.channel)}&window=${encodeURIComponent(win)}`),
          deps.api("/api/ext/small-model/providers"),
        ]);
        if (seq !== refreshSeq) return;
        state.rules = watchRes.watches || [];
        state.stats = watchRes.stats || {};
        state.totalStats = watchRes.total_stats || { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0, saved_pct: 0 };
        state.readiness = watchRes.semantic_readiness || {};
        state.providers = smRes.providers || [];
        state.smEnabled = !!smRes.enabled;
        state.loaded = true;
        if (state.modal && state.draft) {
          if (!state.draftDirty && !state.draft.isNew) {
            const found = state.rules.find((r) => r.id === state.draft.id);
            if (found) state.draft = view().ruleToDraft(found, state.providers);
          }
        } else {
          state.draft = state.rules[0] ? view().ruleToDraft(state.rules[0], state.providers) : null;
          state.draftDirty = false;
        }
      } catch (err) {
        if (seq !== refreshSeq) return;
        if (state.modal) setNotice(err.message, "attn");
        else deps.toast(err.message, "attn");
      } finally {
        if (seq === refreshSeq) {
          state.loading = false;
          draw(["card", "sheet"]);
          if (refreshHits && state.modal?.tab === "logs" && state.draft && !state.draft.isNew && state.draft.id) {
            if (state.hitsRuleID !== state.draft.id || state.hitsWindow !== state.window || !state.hitsLoaded) {
              loadHits(state.draft.id);
            }
          }
        }
      }
    }

    function contextSig() {
      return JSON.stringify([state.feishuNoWrites, state.groups, state.ruleReactionOn, state.defaultReaction]);
    }

    function applyContext(ctx) {
      state.feishuNoWrites = !!ctx.noWrites;
      state.groups = normalizeGroups(ctx.groups);
      state.ruleReactionOn = !!ctx.ruleReaction;
      state.defaultReaction = ctx.defaultReaction || "";
    }

    function updateContext(ctx = {}) {
      reopenSheetIfNeeded();
      const nextSig = JSON.stringify([!!ctx.noWrites, normalizeGroups(ctx.groups), !!ctx.ruleReaction, ctx.defaultReaction || ""]);
      if (nextSig === ctxSig) return;
      ctxSig = nextSig;
      syncDraftFromDOM();
      applyContext(ctx);
      draw(["card", "sheet"]);
      reopenSheetIfNeeded();
    }

    function wireSheet() {
      if (!sheetEl || sheetEl._mtSheetWired) return;
      sheetEl._mtSheetWired = true;
      // Native Esc triggers "cancel": intercept it so the dirty guard runs.
      sheetEl.addEventListener("cancel", (e) => {
        e.preventDefault();
        closeSheet();
      });
      sheetEl.addEventListener("click", (e) => {
        if (e.target === sheetEl) closeSheet();
      });
    }

    function bind(el, ctx = {}, opts = {}) {
      if (!el) return;
      const sameHost = hostEl === el;
      hostEl = el;
      applyContext(ctx);
      ctxSig = contextSig();
      ensureSlots(el);
      wireSheet();
      draw();
      if (!el._mtWired) {
        el._mtWired = true;
        chats()?.wire(el, {
          state,
          root: () => sheetEl || hostEl,
          sync: syncDraftFromDOM,
          changed: () => { state.draftDirty = true; clearNotice(); },
          draw: () => draw(["sheet"]),
          invalidate: () => { if (sheetEl) delete sheetEl._mtHtml; },
        });
        el.addEventListener("input", (e) => {
          if (e.target.closest("[data-mt-field]") && state.draft) {
            state.draftDirty = true;
            if (state.sheetNotice) state.sheetNotice = null;
            const note = sheetEl?.querySelector?.("[data-mt-dirty-note]");
            if (note) note.hidden = false;
            const noticeEl = sheetEl?.querySelector?.("[data-mt-notice]");
            if (noticeEl) noticeEl.remove();
            const field = e.target.closest("[data-mt-field]");
            if (field.dataset?.mtField === "quota_max") {
              state.draft.quota_max = field.value;
              const summary = sheetEl?.querySelector?.("[data-mt-quota-summary]");
              if (summary) summary.textContent = view().quotaSummary(state.draft);
            }
          }
        });
        el.addEventListener("change", (e) => {
          if (e.target.name === "reaction_key" && state.draft) {
            syncDraftFromDOM();
            state.draft.reaction_key = e.target.value;
            state.draftDirty = true;
            clearNotice();
            draw(["sheet"]);
            // The redraw replaces the picker; keep keyboard focus on it.
            sheetEl?.querySelector?.(".mt-reaction:not(.mt-reaction-trigger) .emoji-current")?.focus({ preventScroll: true });
            return;
          }
          if (e.target.name === "reaction_trigger_key" && state.draft) {
            syncDraftFromDOM();
            state.draft.reaction_trigger_key = e.target.value;
            state.draftDirty = true;
            clearNotice();
            draw(["sheet"]);
            sheetEl?.querySelector?.(".mt-reaction-trigger .emoji-current")?.focus({ preventScroll: true });
            return;
          }
          const opt = e.target.closest("[data-mt-opt]");
          if (opt && state.draft) {
            syncDraftFromDOM();
            const k = opt.dataset.mtOpt;
            if (k === "include_bot" || k === "include_muted" || k === "include_topic_groups") {
              state.draft[k] = !!opt.checked;
              state.draftDirty = true;
              clearNotice();
              draw(["sheet"]);
            }
            return;
          }
          const field = e.target.closest("[data-mt-field]");
          if (!field || !state.draft) return;
          const k = field.dataset.mtField;
          state.draftDirty = true;
          clearNotice();
          if (k === "provider_id") {
            syncDraftFromDOM();
            state.draft.provider_id = field.value;
            const p = state.providers.find((x) => x.id === field.value);
            const checked = p?.models || [];
            if (!p || !checked.includes(state.draft.model)) {
              state.draft.model = (p?.default_model && checked.includes(p.default_model)) ? p.default_model : (checked[0] || "");
            }
            draw(["sheet"]);
          } else if (k === "quota_window") {
            syncDraftFromDOM();
            state.draft.quota_window = field.value;
            draw(["sheet"]);
          } else if (k === "model") {
            syncDraftFromDOM();
            state.draft.model = field.value;
            draw(["sheet"]);
          }
        });
        el.addEventListener("click", async (e) => {
          const btn = e.target.closest("button");
          if (!btn) return;
          if (btn.dataset.mtWin) {
            syncDraftFromDOM();
            state.window = btn.dataset.mtWin;
            draw(["card"]);
            await refresh();
            return;
          }
          if (btn.hasAttribute("data-mt-new")) {
            openRule(null, "config");
            return;
          }
          if (btn.dataset.mtOpen) {
            openRule(btn.dataset.mtOpen, btn.dataset.mtTab === "logs" ? "logs" : "config");
            return;
          }
          if (btn.dataset.mtLogs) {
            openRule(btn.dataset.mtLogs, "logs");
            return;
          }
          if (btn.dataset.mtInline) {
            const id = btn.dataset.mtInline;
            const rule = state.rules.find((r) => r.id === id);
            if (!rule) return;
            const next = rule.enabled === false;
            deps.busy(btn);
            try {
              await deps.api(`/api/super/watches/${encodeURIComponent(id)}`, { body: { enabled: next } });
              rule.enabled = next;
              if (state.draft && !state.draft.isNew && state.draft.id === id) {
                state.draft.enabled = next;
                state.draft.persistedEnabled = next;
              }
              draw(["card", "sheet"]);
            } catch (err) {
              deps.toast(err.message, "attn");
              await refresh();
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.dataset.mtTab && state.modal) {
            syncDraftFromDOM();
            clearNotice();
            const tab = btn.dataset.mtTab === "logs" ? "logs" : "config";
            state.modal.tab = tab;
            draw(["sheet"]);
            if (tab === "logs" && state.draft && !state.draft.isNew) {
              if (state.hitsRuleID !== state.draft.id || state.hitsWindow !== state.window || !state.hitsLoaded) {
                loadHits(state.draft.id);
              }
            }
            return;
          }
          if (btn.hasAttribute("data-mt-sheet-close")) {
            closeSheet();
            return;
          }
          if (btn.dataset.mtLf) {
            state.logFilter = btn.dataset.mtLf;
            if (state.draft && !state.draft.isNew && state.draft.id) loadHits(state.draft.id);
            else draw(["sheet"]);
            return;
          }
          if (btn.hasAttribute("data-mt-toggle-enabled") && state.draft) {
            syncDraftFromDOM();
            state.draft.enabled = !state.draft.enabled;
            state.draftDirty = true;
            clearNotice();
            draw(["sheet"]);
            return;
          }
          if (btn.dataset.mtScope && state.draft) {
            syncDraftFromDOM();
            const k = btn.dataset.mtScope;
            if (k === "dm" || k === "group" || k === "all_groups" || k === "at_me") {
              state.draft.scopes[k] = !state.draft.scopes[k];
              if (k === "all_groups" && state.draft.scopes.all_groups) {
                state.draft.scopes.group = false;
              } else if (k === "group" && state.draft.scopes.group) {
                state.draft.scopes.all_groups = false;
              }
              state.draftDirty = true;
              clearNotice();
              draw(["sheet"]);
            }
            return;
          }
          if (btn.dataset.mtFilterMode && state.draft) {
            syncDraftFromDOM();
            const next = ["exact", "regex", "reaction_count"].includes(btn.dataset.mtFilterMode) ? btn.dataset.mtFilterMode : "llm";
            if (state.draft.filter_mode !== next) {
              state.draft.filter_mode = next;
              if (next === "reaction_count") {
                if (!state.draft.reaction_trigger_key) state.draft.reaction_trigger_key = "THUMBSUP";
                if (!state.draft.reaction_min_count) state.draft.reaction_min_count = 3;
              }
              state.draftDirty = true;
              clearNotice();
              draw(["sheet"]);
            }
            return;
          }
          if (btn.dataset.mtExecMode && state.draft) {
            syncDraftFromDOM();
            const mode = btn.dataset.mtExecMode;
            const next = mode === "fixed" || mode === "reaction" ? mode : "llm";
            if (state.draft.exec_mode !== next) {
              state.draft.exec_mode = next;
              state.draftDirty = true;
              clearNotice();
              draw(["sheet"]);
              sheetEl?.querySelector(`[data-mt-exec-mode="${next}"]`)?.focus({ preventScroll: true });
            }
            return;
          }
          if (btn.dataset.mtBatchMode && state.draft) {
            syncDraftFromDOM();
            const next = btn.dataset.mtBatchMode === "quiet" ? "quiet" : "off";
            if (state.draft.batch_mode !== next) {
              state.draft.batch_mode = next;
              state.draftDirty = true;
              clearNotice();
              draw(["sheet"]);
            }
            return;
          }
          if (btn.dataset.mtQuotaMode && state.draft) {
            syncDraftFromDOM();
            const next = btn.dataset.mtQuotaMode === "limit" ? "limit" : "off";
            if (state.draft.quota_mode !== next) {
              state.draft.quota_mode = next;
              state.draftDirty = true;
              clearNotice();
              draw(["sheet"]);
            }
            return;
          }
          if (btn.dataset.mtMode && state.draft) {
            syncDraftFromDOM();
            state.draft.reply_mode = btn.dataset.mtMode === "auto" ? "auto" : "approval";
            state.draftDirty = true;
            clearNotice();
            draw(["sheet"]);
            return;
          }
          if (btn.hasAttribute("data-mt-toggle-footer") && state.draft) {
            syncDraftFromDOM();
            state.draft.include_ai_footer = state.draft.include_ai_footer === false;
            state.draftDirty = true;
            clearNotice();
            draw(["sheet"]);
            return;
          }
          if (btn.hasAttribute("data-mt-toggle-reaction")) {
            const next = !state.ruleReactionOn;
            deps.busy(btn);
            try {
              const ok = await deps.setRuleReaction(next);
              if (ok !== false) {
                state.ruleReactionOn = next;
                ctxSig = contextSig();
                draw(["sheet"]);
              }
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.hasAttribute("data-mt-toggle-writes")) {
            const nextNoWrites = !state.feishuNoWrites;
            deps.busy(btn);
            try {
              const ok = await deps.setNoWrites(nextNoWrites);
              if (ok !== false) {
                state.feishuNoWrites = nextNoWrites;
                ctxSig = contextSig();
                draw(["sheet"]);
              }
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.hasAttribute("data-mt-save") && state.draft) {
            syncDraftFromDOM();
            const payload = view().draftToPayload(state.draft, state.channel);
            const validationErr = view().validatePayload(payload, state.providers);
            if (validationErr) {
              setNotice(validationErr, "attn");
              return;
            }
            deps.busy(btn);
            try {
              const path = state.draft.isNew
                ? "/api/super/watches"
                : `/api/super/watches/${encodeURIComponent(state.draft.id)}`;
              const res = await deps.api(path, { body: payload });
              state.draft = view().ruleToDraft(res.watch, state.providers);
              state.draftDirty = false;
              state.modal = { tab: "config" };
              chats()?.reset(state);
              resetHits();
              await refresh({ refreshHits: false });
              setNotice(tx("mt.ruleSaved", null, "规则已保存"), "ok");
            } catch (err) {
              setNotice(err.message, "attn");
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.hasAttribute("data-mt-del") && state.draft && !state.draft.isNew && state.draft.id) {
            const r = state.draft;
            const ok = await deps.ask({
              title: tx("mt.delRuleAskTitle", { name: r.name || tx("mt.unnamedRule", null, "未命名规则") }, `删除规则「${r.name || "未命名规则"}」？`),
              text: tx("mt.delRuleAskText", null, "删除后该规则及其统计记录将被移除。"),
              ok: tx("mt.delRuleBtn", null, "删除规则"),
              warn: true,
            });
            if (!ok) return;
            deps.busy(btn);
            try {
              await deps.api(`/api/super/watches/${encodeURIComponent(r.id)}/delete`, { body: {} });
              deps.toast(tx("mt.ruleDeleted", null, "已删除规则"));
              actuallyCloseSheet();
              await refresh();
            } catch (err) {
              setNotice(err.message, "attn");
            } finally {
              deps.busy(btn, false);
            }
          }
        });
      }
      if (!opts.skipFetch && (!sameHost || !state.loaded)) refresh();
      reopenSheetIfNeeded();
    }

    return {
      bind,
      updateContext,
      refresh,
      draw,
      syncDraft: syncDraftFromDOM,
      openRule,
      closeSheet,
      loadHits,
      state,
    };
  }

  window.collieMsgTriggers = {
    ruleToDraft: (...a) => view().ruleToDraft(...a),
    draftToPayload: (...a) => view().draftToPayload(...a),
    validatePayload: (...a) => view().validatePayload(...a),
    quotaSummary: (...a) => view().quotaSummary(...a),
    scopeSummary: (...a) => view().scopeSummary(...a),
    ruleModelState: (...a) => view().ruleModelState(...a),
    renderCompactCard: (...a) => view().renderCompactCard(...a),
    renderConfigBody: (...a) => view().renderConfigBody(...a),
    renderHitsPane: (...a) => view().renderHitsPane(...a),
    renderRuleSheet: (...a) => view().renderRuleSheet(...a),
    renderAll: (...a) => view().renderAll(...a),
    createController,
  };
})();
