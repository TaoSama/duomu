duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get drawInboxSearchRows() { return drawInboxSearchRows; },
    get refreshInboxSearch() { return refreshInboxSearch; },
    get setInboxQuery() { return setInboxQuery; },
  };

  function drawInboxSearchRows(r = shared.inboxList.present(shared.autoData.inbox), syncFilters = false) {
    const ul = (0, shared.$)("#inbox-rows");
    if (!ul || !r) return;
    const channel = (0, shared.selectedInboxChannel)(), sub = (0, shared.selectedInboxFilter)(channel);
    const workbench = (0, shared.workbenchInbox)();
    const part = shared.inboxWindow?.draw(r, channel, sub);
    const html = duomuExt.inboxListRowsHTML(r, shared.inboxCur, channel, sub, shared.inboxQuery, shared.inboxSearchMatches, workbench, part);
    if (syncFilters && !workbench) duomuInboxHistory.patchConversationSearchRows(ul, html);
    else {
      ul.innerHTML = html;
      if (part) ul.closest(".inbox-list").scrollTop = part.top;
    }
    const shown = (0, shared.shownInboxConvs)(r);
    const root = (0, shared.inboxControls)();
    root.querySelector(".inbox-search-cnt").textContent = String(shown.length);
    root.querySelector(".inbox-search-meta").hidden = !shared.inboxQuery.trim();
    root.querySelector("[data-inbox-read-all]").disabled = !shown.some((c) => c.unread > 0);
    if (workbench) return;
    const filtersHTML = syncFilters && duomuExt.inboxFiltersHTML(duomuExt.inboxPlace(r, channel, sub));
    const filters = filtersHTML && (0, shared.$)("#auto-body .inbox-chips");
    if (filters) {
      const position = shared.inboxFilters.capture();
      filters.outerHTML = filtersHTML;
      shared.inboxFilters.mount(position);
    }
  }
  async function refreshInboxSearch(draw) {
    const query = shared.inboxQuery.trim();
    if (!query) return;
    const request = shared.inboxSearchRequest = new AbortController();
    try {
      const r = await (0, shared.api)("/api/inbox/search?q=" + encodeURIComponent(query), { hub: false, signal: request.signal });
      if (request.signal.aborted || (0, shared.showGitHubInbox)?.()) return;
      const list = Array.isArray(r?.matches) ? r.matches : [];
      const matches = new Set(list);
      if (matches.size === shared.inboxSearchMatches.size && list.every((id) => shared.inboxSearchMatches.has(id))) return;
      shared.inboxSearchMatches = matches;
      if ((0, shared.inboxOpen)?.()) (draw || drawInboxSearchRows)();
    } catch (err) {
      if (!request.signal.aborted && (0, shared.inboxOpen)?.() && !(0, shared.showGitHubInbox)?.()) (0, shared.toast)(err.message, "attn");
    } finally {
      if (shared.inboxSearchRequest === request) shared.inboxSearchRequest = null;
    }
  }
  function setInboxQuery(query) {
    shared.inboxQuery = query;
    shared.inboxSearchRequest?.abort();
    clearTimeout(shared.inboxSearchTimer);
    shared.inboxSearchTimer = null;
    shared.inboxSearchMatches = new Set();
    drawInboxSearchRows();
    if (query.trim()) {
      shared.inboxSearchTimer = setTimeout(() => {
        shared.inboxSearchTimer = null;
        refreshInboxSearch();
      }, 200);
    }
  }

  // A setting changed and not yet saved: the save button says so, and the
  // page is not redrawn under it.
  (0, shared.$)("#auto-body").addEventListener("click", (e) => {
    const retry = e.target.closest("[data-bot-agent-retry]");
    if (!retry) return;
    shared.botAgents.delete(retry.dataset.botAgentRetry);
    (0, shared.drawAuto)(shared.autoData.settings);
  });
  (0, shared.$)("#auto-body").addEventListener("beforeinput", (e) => {
    if (e.target.matches("[data-conv-input]")) (0, shared.beforeInboxInput)(e.target);
  });
  (0, shared.$)("#auto-body").addEventListener("input", (e) => {
    e.target.closest("[data-bot-profile], [data-bot-agent]")?.classList.add("dirty");
    const cfgInput = e.target.closest("[data-ext-config]");
    if (cfgInput) {
      cfgInput.dataset.extDirty = "1";
      cfgInput.closest(".ext-config")?.classList.add("dirty");
    }
    if (shared.botWizard && e.target.closest("[data-bot-wizard-form]")) {
      const key = e.target.name || e.target.dataset.extConfig;
      if (key && Object.hasOwn(shared.botWizard.config, key)) shared.botWizard.config[key] = e.target.value;
    }
    if (e.target.matches("[data-ext-proxy-manual]")) {
      const dirty = e.target.value !== e.target.defaultValue, section = e.target.closest(".lark-bot-runtime");
      section.classList.toggle("dirty", dirty);
      section.querySelector("[data-ext-proxy-action]").hidden = !dirty;
    }
    if (e.target.matches("[data-inbox-search]")) setInboxQuery(e.target.value);
    if (e.target.matches("[data-conv-input]")) {
      if (shared.activeInboxLink) shared.activeInboxLink.edited = true;
      (0, shared.typedInboxInput)(e.target.value);
      if (shared.activeInboxLink?.prefilled && e.target.dataset.reminder === shared.activeInboxLink.draft) {
        if (typeof shared.editReminderDraft === "function") (0, shared.editReminderDraft)(shared.activeInboxLink.draft, (0, shared.inboxWireText)(shared.inboxCur, "reply", e.target.value));
      }
      const direct = e.target.closest(".conv-cbox")?.querySelector("[data-conv-ai-direct]");
      if (direct) direct.hidden = !e.target.value.trim();
      e.target.style.height = "auto";
      e.target.style.height = Math.min(112, e.target.scrollHeight) + "px";
    }
    if (e.target.matches("[data-conv-draft-text]") && shared.inboxDraft) {
      if (shared.activeInboxLink) shared.activeInboxLink.edited = true;
      shared.inboxDraft = { ...shared.inboxDraft, text: e.target.value };
    }
  });
  (0, shared.$)("#auto-body").addEventListener("cancel", (e) => {
    if (!e.target.matches(".lark-bot-wizard")) return;
    e.preventDefault();
    (0, shared.closeBotWizard)();
    (0, shared.drawAuto)(shared.autoData.settings);
  }, true);
  (0, shared.$)("#auto-body").addEventListener("keydown", (e) => {
    if (!e.target.matches("[data-conv-input], [data-conv-draft-text]") || !(0, shared.isSendKey)(e)) return;
    const button = (0, shared.$)(".conv-act-btn.primary:not(:disabled), [data-conv-draft-send]:not(:disabled)", e.target.closest(".conv-cbox"));
    if (button) { e.preventDefault(); button.click(); }
  });
  (0, shared.$)("#auto-body").addEventListener("change", async (e) => {
    if (e.target.matches("[data-conv-draft-footer]")) {
      if (shared.inboxDraft?.source !== "reminder") {
        shared.inboxAiFooter = e.target.checked;
        shared.inboxAiFooterManual = true;
      }
      if (shared.inboxDraft) {
        shared.inboxDraft = { ...shared.inboxDraft, footer: e.target.checked, footerManual: true };
        const context = e.target.closest(".conv-draft")?.querySelector("[data-conv-draft-context]");
        if (context) context.textContent = e.target.checked ? context.dataset.footerContext : context.dataset.selfContext;
      }
      return;
    }
    const cfgChanged = e.target.closest("[data-ext-config]");
    if (cfgChanged) {
      cfgChanged.dataset.extDirty = "1";
      cfgChanged.closest(".ext-config")?.classList.add("dirty");
      return;
    }
    const sel = e.target.closest("[data-ext-machine]");
    if (sel) { (0, shared.extConfigure)(sel.closest("[data-ext]").dataset.ext, { machine: sel.value }, (globalThis.DuomuI18n?.t("ext.machineChanged") ?? "已换电脑")); return; }
    const proxy = e.target.closest("[data-ext-proxy]");
    if (proxy) {
      if (!proxy.hasAttribute("data-ext-proxy-manual")) (0, shared.extConfigure)(proxy.closest("[data-ext]").dataset.ext, { proxy: proxy.value }, (globalThis.DuomuI18n?.t("ext.proxyChanged") ?? "已改网络代理"));
      return;
    }
    const signup = e.target.closest("[data-signup-avatar-input]");
    if (signup) {
      const file = signup.files?.[0], id = signup.closest("[data-ext]").dataset.ext;
      signup.value = "";
      if (!file) return;
      if (file.size > 25 * 1024 * 1024) { (0, shared.toast)((globalThis.DuomuI18n?.t("ext.avatarSizeLimit") ?? "请选择不超过 25 MiB 的图片"), "attn"); return; }
      const src = URL.createObjectURL(file);
      try {
        const result = await window.duomuImageEditor.openAvatar(src, (msg) => (0, shared.toast)(msg, "attn"));
        if (result?.blob) (0, shared.setSignupAvatar)(id, result.blob);
      } finally { URL.revokeObjectURL(src); }
      return;
    }
    const input = e.target.closest("[data-ext-avatar-input]");
    if (!input) return;
    const file = input.files?.[0];
    input.value = "";
    if (!file) return;
    const card = input.closest("[data-ext]"), id = card?.dataset.ext;
    if (!id) return;
    const btn = card.querySelector("[data-ext-avatar-pick]");
    if (btn) (0, shared.busy)(btn, true, (globalThis.DuomuI18n?.t("ext.avatarUploading") ?? "上传中…"));
    try {
      const body = await (0, shared.shrinkImage)(file, file.name || "avatar.png");
      const res = await fetch(`/api/ext/${encodeURIComponent(id)}/avatar`, { method: "POST", body, credentials: "same-origin" });
      if (res.status === 401) { (0, shared.showLogin)(); throw new Error("unauthorized"); }
      const d = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(d.error || res.statusText);
      (0, shared.toast)((globalThis.DuomuI18n?.t("ext.avatarUpdated") ?? "已更新头像"));
      await (0, shared.refreshExtAvatar)(id);
    } catch (err) { (0, shared.toast)(err.message, "attn"); }
    if (btn) (0, shared.busy)(btn, false);
  });

  (0, shared.$)("#auto-body").addEventListener("click", async (e) => {
    const t = e.target.closest("button");
    if (!t) return;
    if (t.dataset.act === "mem-edit" || t.dataset.act === "mem-cancel") {
      const box = t.closest("[data-path]");
      shared.memEditing = t.dataset.act === "mem-edit";
      box.querySelector(".mem-edit").hidden = !shared.memEditing;
      box.querySelector("[data-view]").hidden = shared.memEditing;
      box.querySelector(".mem-tools").hidden = shared.memEditing;
      if (shared.memEditing) box.querySelector("textarea").focus();
      else { (0, shared.$)("#auto-body")._memSig = ""; (0, shared.loadAuto)(); }
      return;
    }
    if (t.dataset.act === "mem-del") {
      const path = t.closest("[data-path]").dataset.path;
      const note = /^notes\/[^/]+\.md$/.test(path) && path !== "notes/index.md";
      if (!(await (0, shared.ask)({
        title: globalThis.DuomuI18n?.t("mem.delAskTitle", { path }) ?? `删除「${path}」？`,
        text: note ? (globalThis.DuomuI18n?.t("mem.delNoteIndexHint") ?? "notes/index.md 里对应的那一行也会删掉。") : "",
        ok: globalThis.DuomuI18n?.t("mem.del") ?? "删除", warn: true,
      }))) return;
      try {
        await (0, shared.api)("/api/super/memory/delete", { body: { path } });
        shared.invalidateMemText?.(path);
        (0, shared.taskMemoryChanged)(path);
        (0, shared.goalsChanged)?.(path);
        (0, shared.toast)(globalThis.DuomuI18n?.t("mem.deleted") ?? "已删除");
        (0, shared.loadAuto)();
      } catch (err) { (0, shared.toast)(err.message, "attn"); }
      return;
    }
    if (t.dataset.act === "dream-now") {
      t.disabled = true; t.textContent = globalThis.DuomuI18n?.t("mem.dreamStarting") ?? "开始中…";
      try { await (0, shared.api)("/api/super/dream", { body: {} }); (0, shared.toast)(globalThis.DuomuI18n?.t("mem.dreamStarted") ?? "Duomu 去做梦了"); }
      catch (err) { (0, shared.toast)(err.message, "attn"); }
      (0, shared.loadAuto)();
      return;
    }
    if (t.dataset.timerFilter) {
      shared.setTimerFilter?.(t.dataset.timerFilter, { focusTab: true });
    } else if (t.dataset.toggleTimerPause) {
      const id = t.dataset.toggleTimerPause;
      if (t.disabled || t.getAttribute("aria-busy") === "true") return;
      const isPaused = t.getAttribute("aria-checked") !== "true";
      t.disabled = true;
      t.setAttribute("aria-busy", "true");
      try {
        const res = await (0, shared.api)(`/api/super/timers/${encodeURIComponent(id)}/${isPaused ? "resume" : "pause"}`, { method: "POST", body: {} });
        shared.invalidateAuto?.("timers");
        shared.applyUpdatedTimer?.(res);
        if (isPaused) {
          const next = res?.next_run ? (0, shared.sepTime)(res.next_run) : "";
          (0, shared.toast)(next
            ? (0, shared.tx)("tm.resumedToast", "已恢复，下次 {time}", { time: next })
            : (0, shared.tx)("tm.resumedSimpleToast", "已恢复定时"));
        } else {
          (0, shared.toast)((0, shared.tx)("tm.pausedToast", "已暂停，恢复后不补跑"));
        }
        (0, shared.loadAuto)(null, { background: true });
      } catch (err) {
        (0, shared.toast)(err.message, "attn");
      } finally {
        if (t.isConnected) {
          t.disabled = false;
          t.removeAttribute("aria-busy");
        }
      }
    } else if (t.dataset.openHistory) {
      (0, shared.toggleTimerHistory)(t.dataset.openHistory);
    } else if (t.dataset.editTimer) {
      (0, shared.editTimer)(t.dataset.editTimer);
    } else if (t.dataset.newTimer !== undefined) {
      await (0, shared.newTimer)();
    } else if (t.dataset.delTimer) {
      const id = t.dataset.delTimer;
      const item = shared.timerById?.(id);
      const title = item?.title || item?.text || id;
      if (!(await (0, shared.ask)({
        title: (0, shared.tx)("tm.delAskTitle", "删除定时「{title}」？", { title }),
        text: (0, shared.tx)("tm.delAskText", "删除后将停止后续触发，并一并清理该定时的执行历史，此操作无法撤销。"),
        ok: globalThis.DuomuI18n?.t("mem.del") ?? "删除",
        warn: true,
        compact: true,
      }))) return;
      if (shared.timerEditing === id) {
        const form = (0, shared.$)("#timer-form");
        if (form) (0, shared.resetTimerForm)(form);
        else shared.timerEditing = "";
      }
      shared.closeTimerHistory?.({ ifTimerId: id });
      try {
        await (0, shared.api)(`/api/super/timers/${encodeURIComponent(id)}/delete`, { method: "POST", body: {} });
        shared.invalidateAuto?.("timers");
        (0, shared.toast)((0, shared.tx)("tm.deleted", "已删除定时"));
        (0, shared.loadAuto)(null, { background: true });
      } catch (err) {
        (0, shared.toast)(err.message, "attn");
      }
    } else if (t.dataset.copy) {
      await (0, shared.copy)(t.dataset.copy); (0, shared.toast)(globalThis.DuomuI18n?.t("common.copied") ?? "已复制");
    } else if (t.id === "add-policy") {
      (0, shared.$)("#policies").insertAdjacentHTML("beforeend", (0, shared.policyRow)());
    } else if (t.hasAttribute("data-del-policy")) {
      t.closest(".policy").remove();
    } else if (t.id === "save-policies") {
      const policies = (0, shared.$$)(".policy").map((row) => ({
        source: (0, shared.$)("[data-f=source]", row).value.trim(), action: (0, shared.$)("[data-f=action]", row).value,
        allow: (0, shared.$)("[data-f=allow]", row).value.split(",").map((x) => x.trim()).filter(Boolean),
      })).filter((p) => p.source);
      try {
        await (0, shared.api)("/api/super/settings", { body: { policies } });
        (0, shared.invalidateSuperSettings)();
        (0, shared.toast)(globalThis.DuomuI18n?.t("hook.policiesSaved") ?? "策略已保存");
        (0, shared.fetchAuto)("settings").catch(() => {});
      } catch (err) { (0, shared.toast)(err.message, "attn"); }
    }
  });

});
