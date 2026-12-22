duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get promptAction() { return act; },
    get promptButtonsOn() { return enabled; },
    get syncPromptButtons() { return sync; },
    get setPromptButtonsEnabled() { return setEnabled; },
    get promptExternalEvent() { return externalEvent; },
    get promptPaneSend() { return paneSend; },
    get syncAsidePromptButtons() { return syncAside; },
    get refreshPromptButtonsConfig() { return refreshConfig; },
    get applyPromptButtonsConfig() { return applyRemoteConfig; },
    get promptButtonsRevSeen() { return revSeen; },
    get openPromptButtonFinder() { return openFinder; },
  };

  const model = window.duomuPromptButtons;
  if (!model) return;
  const forms = {
    super: "#super-composer", topic: "#run-composer", pane: "#composer", ext: "#x-composer",
  };
  const viewKind = { collie: "super", pane: "pane", ext: "ext" };
  const devKinds = new Set(["claude", "codex", "agy", "antigravity", "gemini", "opencode"]);
  let externalFailed = false;
  const failedPaneSend = new Map(); // paneId -> stable worker key ("name:created_at")
  let enabledOverride;
  let loadedAuth = -1;
  let loadedRev = -1;
  let configInFlight = null;
  let activeAsideForm = null;
  let activeAsideError = false;
  const enabled = () => enabledOverride ?? (shared.sup?.prompt_buttons !== false);
  const tx = (zh, en) => window.DuomuI18n?.isEn?.() ? en : zh;
  const esc = (s) => (0, shared.esc)(String(s ?? ""));
  const formOf = (kind) => document.querySelector(forms[kind]);
  const workerKey = (worker) => worker ? `${worker.name || ""}:${worker.created_at || ""}` : "";

  const dialog = document.createElement("dialog");
  dialog.className = "sheet prompt-result-sheet";
  dialog.setAttribute("aria-labelledby", "prompt-result-sheet-title");
  dialog.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><div class="prompt-result-title"><h3 id="prompt-result-sheet-title"></h3><span class="prompt-result-meta muted" hidden></span></div>
      <button type="button" class="icon-btn" data-preview-action="close">${shared.ico("x")}</button></header>
    <div class="sheet-body session-markdown msg" aria-live="polite"></div>
    <footer class="sheet-foot"></footer>`;
  document.body.append(dialog);
  const heading = dialog.querySelector("h3");
  const metaBadge = dialog.querySelector(".prompt-result-meta");
  const body = dialog.querySelector(".sheet-body");
  const footer = dialog.querySelector(".sheet-foot");
  let preview;
  const close = () => {
    preview?.request?.abort();
    preview = null;
    if (dialog.open) dialog.close();
  };
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    close();
    shared.untrackOverlay(dialog);
  });
  dialog.addEventListener("cancel", (event) => { event.preventDefault(); close(); });

  // Ctrl+. / Cmd+. quick prompt button finder dialog.
  const finder = document.createElement("dialog");
  finder.className = "sheet prompt-finder-sheet";
  finder.setAttribute("aria-labelledby", "prompt-finder-title");
  finder.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><h3 id="prompt-finder-title"></h3>
      <button type="button" class="icon-btn" data-finder-close>${shared.ico("x")}</button></header>
    <div class="prompt-finder-search"><input type="search" data-finder-query autocomplete="off" spellcheck="false"></div>
    <div class="sheet-body prompt-finder-list" role="listbox"></div>
    <footer class="sheet-foot prompt-finder-foot"></footer>`;
  document.body.append(finder);
  const finderTitle = finder.querySelector("#prompt-finder-title");
  const finderInput = finder.querySelector("[data-finder-query]");
  const finderList = finder.querySelector(".prompt-finder-list");
  const finderFoot = finder.querySelector(".prompt-finder-foot");
  let finderIdx = 0;
  let finderItems = [];

  function closeFinder() {
    if (finder.open) finder.close();
  }
  finder.addEventListener("close", () => shared.untrackOverlay?.(finder));
  finder.addEventListener("cancel", (event) => { event.preventDefault(); closeFinder(); });

  function renderFinder() {
    const q = (finderInput.value || "").trim().toLowerCase();
    const all = model.listItems().filter((it) => it.enabled);
    finderItems = q
      ? all.filter((it) => (model.label(it.id) + "\n" + (it.prompt || "")).toLowerCase().includes(q))
      : all;
    if (finderIdx >= finderItems.length) finderIdx = Math.max(0, finderItems.length - 1);
    finderTitle.textContent = tx("快捷按钮面板", "Prompt buttons");
    finderInput.placeholder = tx("搜索并运行快捷按钮…", "Search and run prompt buttons…");
    finderInput.setAttribute("aria-label", finderInput.placeholder);
    const closeBtn = finder.querySelector("[data-finder-close]");
    closeBtn.title = tx("关闭", "Close");
    closeBtn.setAttribute("aria-label", closeBtn.title);
    if (!finderItems.length) {
      finderList.innerHTML = `<div class="empty-row">${esc(tx("没有匹配的快捷按钮", "No matching prompt buttons"))}</div>`;
    } else {
      finderList.innerHTML = finderItems.map((it, i) => {
        const modeText = it.mode === "preview" ? tx("预览", "Preview") : it.mode === "fill" ? tx("填空", "Fill") : tx("草稿", "Draft");
        return `<button type="button" role="option" aria-selected="${i === finderIdx}" class="prompt-finder-row${i === finderIdx ? " on" : ""}" data-finder-run="${esc(it.id)}">
          <span class="prompt-finder-ico" data-prompt-tone="${esc(it.tone || "analysis")}">${window.duomuIcons?.svg(it.icon || "sparkles") || ""}</span>
          <span class="prompt-finder-main"><span class="prompt-finder-name">${esc(model.label(it.id))}</span><span class="prompt-finder-snippet">${esc((it.prompt || "").split("\n")[0])}</span></span>
          <span class="pill plain">${esc(modeText)}</span>
        </button>`;
      }).join("");
    }
    finderFoot.innerHTML = `<a class="btn small ghost" href="#/auto/hooks/ext/prompt-buttons" data-finder-manage>${shared.ico("sliders-horizontal")}<span>${esc(tx("管理快捷按钮", "Manage shortcuts"))}</span></a>`;
  }

  function openFinder() {
    if (!enabled()) return;
    finderIdx = 0;
    finderInput.value = "";
    renderFinder();
    if (!finder.open) {
      finder.showModal();
      shared.trackOverlay?.(finder, null, closeFinder);
    }
    setTimeout(() => finderInput.focus({ preventScroll: true }), 0);
  }

  function runFinderItem(id) {
    closeFinder();
    const sel = String(getSelection?.()?.toString() || "").trim();
    const kind = shared.topicReaderName ? "topic" : viewKind[shared.view] || "super";
    void act(id, sel, kind).catch((err) => shared.toast(err.message, "attn"));
  }

  finderInput.addEventListener("input", () => { finderIdx = 0; renderFinder(); });
  finderInput.addEventListener("keydown", (event) => {
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (finderItems.length) { finderIdx = (finderIdx + 1) % finderItems.length; renderFinder(); }
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      if (finderItems.length) { finderIdx = (finderIdx - 1 + finderItems.length) % finderItems.length; renderFinder(); }
    } else if (event.key === "Enter" && finderItems[finderIdx]) {
      event.preventDefault();
      runFinderItem(finderItems[finderIdx].id);
    }
  });
  finder.addEventListener("click", (event) => {
    if (event.target === finder || event.target.closest("[data-finder-close]")) return closeFinder();
    if (event.target.closest("[data-finder-manage]")) return closeFinder();
    const row = event.target.closest("[data-finder-run]");
    if (row) runFinderItem(row.dataset.finderRun);
  });

  document.addEventListener("keydown", (event) => {
    if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key === ".") {
      if (!enabled()) return;
      event.preventDefault();
      if (finder.open) closeFinder();
      else openFinder();
    }
  });

  function applyRemoteConfig(cfg) {
    if (!cfg || !Array.isArray(cfg.items)) return;
    model.applyConfig(cfg);
    if (typeof cfg.revision === "number") loadedRev = cfg.revision;
    loadedAuth = shared.signOutVersion ?? 0;
    sync(true);
  }

  async function refreshConfig(force = false) {
    const auth = shared.signOutVersion ?? 0;
    if (!force && loadedAuth === auth && configInFlight) return configInFlight;
    if (!force && loadedAuth === auth && loadedRev >= 0) return model.getConfig();
    const req = (0, shared.api)("/api/prompt-buttons")
      .then((cfg) => {
        if ((shared.signOutVersion ?? 0) !== auth) return null;
        applyRemoteConfig(cfg);
        return cfg;
      })
      .catch(() => null)
      .finally(() => { if (configInFlight === req) configInFlight = null; });
    configInFlight = req;
    return req;
  }

  function revSeen(rev) {
    const next = Number(rev) || 0;
    const auth = shared.signOutVersion ?? 0;
    if (loadedAuth !== auth || loadedRev < 0 || next !== loadedRev) {
      void refreshConfig(true);
    }
  }

  function setEnabled(value) {
    enabledOverride = value;
    sync();
  }

  function externalEvent(event, detail) {
    externalFailed = model.externalError(externalFailed, event, detail);
    sync();
  }

  function paneSend(id, pending = true) {
    if (!pending) {
      if (failedPaneSend.delete(id)) sync();
      return;
    }
    const pane = shared.find(id);
    const worker = pane && shared.workerAtPane(id, pane);
    if (worker && model.failed("pane", { status: shared.workerStatus(worker, pane), outcome: worker.last_turn_outcome })) {
      failedPaneSend.set(id, workerKey(worker));
      sync();
    }
  }

  function syncAside(form, hasError) {
    activeAsideForm = form || null;
    activeAsideError = Boolean(hasError);
    if (!form || !form.isConnected) return;
    const on = enabled();
    const actions = on ? model.composerActions("aside", model.failed("aside", { error: activeAsideError }), false) : [];
    const signature = actions.map((id) => `${id}:${model.label(id)}`).join("|");
    if (form.dataset.promptButtons === signature) return;
    form.dataset.promptButtons = signature;
    form.querySelector(".prompt-buttons-dock")?.remove();
    const cbox = form.querySelector(".cbox");
    if (actions.length && cbox) cbox.insertAdjacentHTML("afterbegin", model.buttons(actions, "dock"));
  }

  function dockActions(kind) {
    switch (kind) {
      case "super": {
        const entries = shared.chatEntries().filter((e) => !e.topic);
        return model.composerActions(kind, model.failed(kind, { entries, router: shared.sup?.router }));
      }
      case "topic":
        return shared.topicReaderName
          ? model.composerActions(kind, model.failed(kind, { entries: shared.topicReaderEntries })) : [];
      case "ext": {
        const ext = shared.ext.find((e) => e.id === shared.extCur);
        if (!ext?.can_send) return [];
        return model.composerActions(kind, externalFailed, devKinds.has(shared.shortKind(ext.kind)));
      }
      case "pane": {
        const pane = shared.find(shared.current);
        if (!pane?.is_agent || pane.can_send === false) return [];
        const worker = shared.workerAtPane(shared.current, pane);
        const status = worker && shared.workerStatus(worker, pane);
        const error = model.failed(kind, { status, outcome: worker?.last_turn_outcome });
        const key = workerKey(worker);
        const suppressed = failedPaneSend.get(shared.current);
        if (suppressed && (key !== suppressed || !error)) failedPaneSend.delete(shared.current);
        return model.composerActions(kind, error && !(suppressed && key === suppressed));
      }
      default: return [];
    }
  }

  function resyncMountedBars() {
    shared.syncChatQuoteBar?.();
    const codeHtml = model.buttons(model.codeActions(), "code");
    for (const bar of document.querySelectorAll(".md-code-acts")) {
      bar.querySelector(".prompt-buttons-code")?.remove();
      if (codeHtml) bar.insertAdjacentHTML("beforeend", codeHtml);
    }
    for (const threadId of ["super-thread", "run-thread", "thread", "x-thread"]) {
      const thread = document.getElementById(threadId);
      if (!thread) continue;
      const kind = threadId === "super-thread" ? "super"
        : threadId === "run-thread" ? (shared.topicReaderName ? "topic" : "super")
        : threadId === "thread" ? "pane" : "ext";
      for (const acts of thread.querySelectorAll(".msg-acts")) {
        const holder = acts.querySelector(".prompt-buttons-message");
        const isAssistant = acts.closest(".msg.assistant") || acts.closest(".ext-msg-wrap")?.querySelector(".msg.assistant");
        if (!isAssistant) continue;
        const src = messageSource(acts, thread, kind);
        const nextHtml = src.trim() ? model.buttons(model.messageActions(src), "message") : "";
        if (holder) {
          if (nextHtml) holder.outerHTML = nextHtml;
          else holder.remove();
        } else if (nextHtml) {
          const time = acts.querySelector(".t");
          if (time) time.insertAdjacentHTML("beforebegin", nextHtml);
          else acts.insertAdjacentHTML("beforeend", nextHtml);
        }
      }
    }
  }

  function sync(configChanged = false) {
    const on = enabled();
    document.documentElement.classList.toggle("prompt-buttons-off", !on);
    if (preview && (!on || !isCurrent(preview.context))) close();
    const kinds = [on && viewKind[shared.view], "topic"].filter(Boolean);
    for (const kind of kinds) {
      const form = formOf(kind);
      if (!form) continue;
      const actions = on ? dockActions(kind) : [];
      const signature = actions.map((id) => `${id}:${model.label(id)}:${model.item(id)?.icon || ""}:${model.item(id)?.tone || ""}`).join("|");
      if (!configChanged && form.dataset.promptButtons === signature) continue;
      form.dataset.promptButtons = signature;
      form.querySelector(".prompt-buttons-dock")?.remove();
      const cbox = form.querySelector(".cbox");
      if (actions.length && cbox) cbox.insertAdjacentHTML("afterbegin", model.buttons(actions, "dock"));
    }
    if (activeAsideForm?.isConnected) syncAside(activeAsideForm, activeAsideError);
    if (configChanged) resyncMountedBars();
  }

  function contextOf(kind) {
    kind ||= shared.topicReaderName ? "topic" : viewKind[shared.view];
    if (kind === "topic") return { kind, owner: shared.topicReaderName, view: shared.view };
    return { kind: kind || "super", owner: shared.asideOwner(), view: shared.view };
  }

  function isCurrent(ctx) {
    if (ctx.auth !== shared.signOutVersion || ctx.view !== shared.view) return false;
    return ctx.kind === "topic" ? !!ctx.owner && ctx.owner === shared.topicReaderName : ctx.owner === shared.asideOwner();
  }

  function destination(ctx) {
    if (!isCurrent(ctx)) return null;
    if (ctx.asideForm) return ctx.asideForm.isConnected ? { form: ctx.asideForm } : null;
    if (ctx.inbox) {
      const details = ctx.inbox.closest("details.wb-conv-watch-options");
      if (ctx.inbox.isConnected && (details || !ctx.inbox.closest("[hidden]"))) return { inbox: ctx.inbox };
      return null;
    }
    if (ctx.kind === "topic") return { form: formOf("topic") };
    const target = shared.asideCarryTarget(ctx);
    const pane = target.session === "pane" && shared.find(ctx.owner.slice("pane:".length));
    if (target.toDuomu || (pane && pane.can_send === false) || ctx.view !== viewFor(ctx.kind)) {
      return { form: formOf("super"), fallback: true };
    }
    return { form: formOf(ctx.kind) };
  }

  const viewFor = (kind) => kind === "super" ? "collie" : kind;

  const draftOwner = (form) => form?._optDraft?.() || form?._selectDraft?.();
  async function writeDraft(target, text, { fill, quote, title, dock, fields } = {}) {
    if (target.fallback) {
      if (shared.topicReaderName) shared.dismissRun();
      if (shared.view !== "collie") {
        location.hash = "#/collie";
        shared.route();
      }
    }
    if (target.inbox) {
      const details = target.inbox.closest("details.wb-conv-watch-options");
      if (details && !details.open) details.open = true;
    }
    const form = target.inbox?.closest(".cbox") || target.form;
    const input = target.inbox || form?.querySelector("textarea");
    if (!input) return false;
    const owner = draftOwner(form);
    await owner?.loading;
    if (input.disabled || input.readOnly || form.closest("[hidden]") || (owner && draftOwner(form) !== owner)) return false;
    const value = model.quoteDraft(text, quote);
    if (fill && duomuPromptLibrary.fields(text).length) {
      if (dock && !dock.getClientRects().length) return false;
      const fillDialog = shared.openBuiltinPromptFill(
        { form, input, owner },
        text,
        { title, quote, optionalLast: !fields?.length && title === model.label("plan"), fields },
      );
      if (dock && fillDialog) {
        const cbox = dock.parentElement;
        const observer = new MutationObserver(() => {
          const currentDock = cbox.querySelector(".prompt-buttons-dock");
          if (currentDock && getComputedStyle(currentDock).display === "none" && fillDialog.open) {
            fillDialog.close();
            input.focus({ preventScroll: true });
          }
        });
        observer.observe(cbox, { subtree: true, attributes: true, attributeFilter: ["hidden"] });
        fillDialog.addEventListener("close", () => observer.disconnect(), { once: true });
      }
    } else {
      input.value = duomuPromptLibrary.append(input.value, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.focus({ preventScroll: true });
    }
    return true;
  }

  async function launchPreview(context, id, quote, question) {
    if (!quote.trim()) return;
    close();
    preview = { context, quote, question, id, reply: "", engine: "", modelName: "", fallback: false };
    heading.textContent = model.label(id);
    metaBadge.hidden = true;
    metaBadge.textContent = "";
    const x = dialog.querySelector("[data-preview-action=close]");
    const closeLabel = tx("关闭", "Close");
    x.dataset.tip = closeLabel;
    x.removeAttribute("title");
    x.setAttribute("aria-label", closeLabel);
    dialog.showModal();
    shared.trackOverlay(dialog, null, close);
    await requestPreview(preview);
  }

  async function act(id, quote = "", kind, inbox = null, dock = null, asideForm = null, opts = {}) {
    if (!enabled()) return;
    const it = model.item(id);
    if (!it) return;
    const context = { ...contextOf(kind), auth: shared.signOutVersion, inbox, asideForm };
    const question = model.instruction(id, context.kind);
    const mode = model.modeOf(id);
    const fields = model.fieldsOf(id);
    const hasFields = duomuPromptLibrary.fields(question).length > 0;

    if (mode === "preview") {
      if (!quote.trim()) return;
      if (hasFields && fields.length && typeof shared.openBuiltinPromptFill === "function") {
        shared.openBuiltinPromptFill(
          { form: formOf(context.kind) || document.body, input: document.createElement("textarea") },
          question,
          {
            title: model.label(id),
            fields,
            confirmLabel: tx("生成预览", "Generate preview"),
            onConfirm: (resolvedQuestion) => {
              void launchPreview(context, id, quote, resolvedQuestion);
            },
          },
        );
        return;
      }
      await launchPreview(context, id, quote, question);
      return;
    }
    const target = destination(context);
    if (!target) return;
    if (mode === "send" && !hasFields && !opts.forceDraft && target.form?._sendText && !target.fallback && !target.inbox) {
      const value = model.quoteDraft(question, quote);
      try {
        await target.form._sendText(value, { includeReply: false });
      } catch (err) {
        shared.toast(err.message, "attn");
      }
      return;
    }
    await writeDraft(target, question, {
      fill: mode === "fill" || hasFields,
      quote,
      title: model.label(id),
      dock,
      fields,
    });
  }

  function renderReady(run) {
    window.duomuRichText.replaceThread(body, shared.md(run.reply, { rich: true, session: true }));
    if (run.engine === "small-model" && run.modelName) {
      metaBadge.textContent = `${tx("小模型", "Small model")} · ${run.modelName}`;
      metaBadge.hidden = false;
    } else if (run.fallback) {
      metaBadge.textContent = tx("已回退调度模型", "Fallback to router");
      metaBadge.hidden = false;
    } else {
      metaBadge.hidden = true;
    }
    const target = destination(run.context);
    const btn = (id, label, cls = "") => `<button type="button" class="btn small ${cls}" data-preview-action="${id}">${label}</button>`;
    footer.innerHTML = btn("copy", tx("复制", "Copy"))
      + (target ? btn("draft", target.fallback ? tx("塞回主会话", "Add to main chat") : tx("塞回输入框", "Add to composer")) : "")
      + (target?.form?._sendText && !target.fallback ? btn("send", tx("直接发送", "Send"), "primary") : "");
  }

  async function requestPreview(run) {
    const request = new AbortController();
    run.request = request;
    const deadline = setTimeout(() => request.abort(), 130_000);
    footer.replaceChildren();
    body.textContent = tx("正在生成…", "Generating…");
    body.setAttribute("aria-busy", "true");
    try {
      const payload = shared.asideRequestBody({ quote: run.quote, history: [] }, run.question);
      const res = await shared.api("/api/super/aside", { body: { ...payload, preview: true }, signal: request.signal, hub: false });
      if (preview !== run || !dialog.open || !isCurrent(run.context)) return;
      run.reply = res.reply;
      run.engine = res.engine || "";
      run.modelName = res.model || "";
      run.fallback = !!res.fallback;
      renderReady(run);
    } catch (err) {
      if (preview !== run || !dialog.open) return;
      body.textContent = request.signal.aborted ? tx("生成超时", "Preview timed out") : shared.asideErrorMessage(err);
      footer.innerHTML = `<button type="button" class="btn small" data-preview-action="retry">${tx("重试", "Retry")}</button>`;
    } finally {
      clearTimeout(deadline);
      if (preview === run) {
        run.request = null;
        body.removeAttribute("aria-busy");
      }
    }
  }

  dialog.addEventListener("click", async (event) => {
    const action = event.target.closest("[data-preview-action]")?.dataset.previewAction;
    const run = preview;
    if (event.target === dialog || action === "close") return close();
    if (!run || !action) return;
    if (action === "retry") return requestPreview(run);
    if (action === "copy") {
      const ok = await shared.copyText(run.reply, dialog);
      shared.toast(ok ? tx("已复制", "Copied") : tx("复制失败", "Copy failed"), ok ? "" : "attn");
      return;
    }
    const target = destination(run.context);
    if (!target) return close();
    close();
    if (action === "draft") await writeDraft(target, run.reply);
    else if (target.form?._sendText && !target.fallback) {
      try { await target.form._sendText(run.reply, { includeReply: false }); }
      catch (err) { shared.toast(err.message, "attn"); }
    }
  });

  function messageSource(node, thread, kind) {
    if (kind === "super" || kind === "topic") {
      const id = node.closest("[data-id]")?.dataset.id;
      const entries = kind === "topic" ? shared.topicReaderEntries : shared.chatEntries();
      return model.stripPlanMarker(entries.find((e) => e.id === id)?.text || "");
    }
    const msg = node.closest(".ext-msg-wrap")?.querySelector(".msg");
    if (!msg) return "";
    const id = msg.dataset.id;
    const text = shared.threadMsgs(thread).find((m) => shared.nonMainShare.virtualId(m) === id)?.text || "";
    return model.stripPlanMarker(text);
  }

  document.addEventListener("click", (event) => {
    const button = event.target.closest("[data-prompt-button]");
    if (!button || button.closest(".qbar")) return;
    const id = button.dataset.promptButton;
    if (!model.item(id)) return;
    const form = button.closest("form");
    const asideForm = form?.closest(".aside-sheet") ? form : null;
    const thread = button.closest("#super-thread, #run-thread, #thread, #x-thread");
    const runKind = shared.topicReaderName ? "topic" : "super";
    const kind = asideForm ? "aside"
      : Object.keys(forms).find((key) => form?.matches(forms[key]))
      || ({ "super-thread": "super", "run-thread": runKind, thread: "pane", "x-thread": "ext" })[thread?.id];
    const inbox = button.closest(".conv-cbox")?.querySelector("[data-conv-input], [data-gh-input]")
      || button.closest(".conv-dock-body")?.querySelector("[data-conv-input], [data-gh-input]");
    let quote = "";
    if (model.modeOf(id) === "preview") {
      const code = button.closest(".md-code")?.querySelector("code");
      const inboxCard = (inbox || button)?.closest(".conv-card");
      if (code) quote = code.textContent;
      else if (thread) quote = messageSource(button, thread, kind);
      else if (inboxCard) quote = [...inboxCard.querySelectorAll(".conv-bubble, .gh-body .msg, .gh-tl-body")]
        .slice(-12).map((node) => node.textContent.trim()).filter(Boolean).join("\n\n");
    }
    void act(id, quote, kind, inbox, button.closest(".prompt-buttons-dock"), asideForm, { forceDraft: event.metaKey || event.ctrlKey }).catch((err) => shared.toast(err.message, "attn"));
  });

  window.DuomuI18n?.onChange?.(() => sync(true));
  addEventListener("hashchange", () => requestAnimationFrame(() => sync()));
  sync();
});
