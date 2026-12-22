duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get promptAction() { return act; },
    get promptButtonsOn() { return enabled; },
    get syncPromptButtons() { return sync; },
    get setPromptButtonsEnabled() { return setEnabled; },
    get promptExternalEvent() { return externalEvent; },
    get promptPaneSend() { return paneSend; },
  };

  const model = window.duomuPromptButtons;
  if (!model) return;
  const forms = {
    super: "#super-composer", topic: "#run-composer", pane: "#composer", ext: "#x-composer",
  };
  const viewKind = { collie: "super", pane: "pane", ext: "ext" };
  const devKinds = new Set(["claude", "codex", "agy", "antigravity", "gemini", "opencode"]);
  let externalFailed = false;
  const failedPaneSend = new Map();
  let enabledOverride;
  const enabled = () => enabledOverride ?? (shared.sup?.prompt_buttons !== false);
  const tx = (zh, en) => window.DuomuI18n?.isEn?.() ? en : zh;
  const formOf = (kind) => document.querySelector(forms[kind]);

  const dialog = document.createElement("dialog");
  dialog.className = "sheet prompt-result-sheet";
  dialog.setAttribute("aria-labelledby", "prompt-result-sheet-title");
  dialog.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><h3 id="prompt-result-sheet-title"></h3>
      <button type="button" class="icon-btn" data-preview-action="close">${shared.ico("x")}</button></header>
    <div class="sheet-body session-markdown msg" aria-live="polite"></div>
    <footer class="sheet-foot"></footer>`;
  document.body.append(dialog);
  const heading = dialog.querySelector("h3"), body = dialog.querySelector(".sheet-body");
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
    if (worker && model.failed("pane", { status: shared.workerStatus(worker, pane) })) {
      failedPaneSend.set(id, worker);
      sync();
    }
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
        const error = model.failed(kind, { status });
        const suppressed = failedPaneSend.get(shared.current);
        if (suppressed && (worker !== suppressed || !error)) failedPaneSend.delete(shared.current);
        return model.composerActions(kind, error && !(suppressed && worker === suppressed));
      }
      default: return [];
    }
  }

  function sync() {
    const on = enabled();
    document.documentElement.classList.toggle("prompt-buttons-off", !on);
    if (preview && (!on || !isCurrent(preview.context))) close();
    const kinds = [on && viewKind[shared.view], "topic"].filter(Boolean);
    for (const kind of kinds) {
      const form = formOf(kind);
      const actions = on ? dockActions(kind) : [];
      const signature = actions.map((id) => model.label(id)).join("|");
      if (form.dataset.promptButtons === signature) continue;
      form.dataset.promptButtons = signature;
      form.querySelector(".prompt-buttons-dock")?.remove();
      if (actions.length) form.querySelector(".cbox").insertAdjacentHTML("afterbegin", model.buttons(actions, "dock"));
    }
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
    if (ctx.inbox) return ctx.inbox.isConnected && !ctx.inbox.closest("[hidden]") ? { inbox: ctx.inbox } : null;
    if (ctx.kind === "topic") return { form: formOf("topic") };
    const target = shared.asideCarryTarget(ctx);
    const pane = target.session === "pane" && shared.find(ctx.owner.slice("pane:".length));
    if (target.toDuomu || (pane && pane.can_send === false) || ctx.view !== viewFor(ctx.kind)) {
      return { form: formOf("super"), fallback: true };
    }
    return { form: formOf(ctx.kind) };
  }

  const viewFor = (kind) => kind === "super" ? "collie" : kind;

  const draftOwner = (form) => form._optDraft?.() || form._selectDraft?.();
  async function writeDraft(target, text, { fill, quote, title, dock } = {}) {
    if (target.fallback) {
      if (shared.topicReaderName) shared.dismissRun();
      if (shared.view !== "collie") {
        location.hash = "#/collie";
        shared.route();
      }
    }
    const form = target.inbox?.closest(".cbox") || target.form;
    const input = target.inbox || form.querySelector("textarea");
    const owner = draftOwner(form);
    await owner?.loading;
    if (input.disabled || input.readOnly || form.closest("[hidden]") || (owner && draftOwner(form) !== owner)) return false;
    const value = model.quoteDraft(text, quote);
    if (fill) {
      if (dock && !dock.getClientRects().length) return false;
      const fillDialog = shared.openBuiltinPromptFill({ form, input, owner }, text, { title, quote, optionalLast: title === model.label("plan") });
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

  async function act(id, quote = "", kind, inbox = null, dock = null) {
    if (!enabled()) return;
    const context = { ...contextOf(kind), auth: shared.signOutVersion, inbox };
    const question = model.instruction(id, context.kind);
    const { mode } = model.presets[id];
    if (mode === "preview") {
      if (!quote.trim()) return;
      close();
      preview = { context, quote, question, id, reply: "" };
      heading.textContent = model.label(id);
      const x = dialog.querySelector("[data-preview-action=close]");
      const closeLabel = tx("关闭", "Close");
      x.dataset.tip = closeLabel;
      x.removeAttribute("title");
      x.setAttribute("aria-label", closeLabel);
      dialog.showModal();
      shared.trackOverlay(dialog, null, close);
      await requestPreview(preview);
      return;
    }
    const target = destination(context);
    if (target) await writeDraft(target, question, { fill: mode === "fill", quote, title: model.label(id), dock });
  }

  function renderReady(run) {
    window.duomuRichText.replaceThread(body, shared.md(run.reply, { rich: true, session: true }));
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
      const { reply } = await shared.api("/api/super/aside", { body: { ...payload, preview: true }, signal: request.signal, hub: false });
      if (preview !== run || !dialog.open || !isCurrent(run.context)) return;
      run.reply = reply;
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

  function messageSource(button, thread, kind) {
    if (kind === "super" || kind === "topic") {
      const id = button.closest("[data-id]")?.dataset.id;
      const entries = kind === "topic" ? shared.topicReaderEntries : shared.chatEntries();
      return model.stripPlanMarker(entries.find((e) => e.id === id)?.text || "");
    }
    const msg = button.closest(".ext-msg-wrap")?.querySelector(".msg");
    if (!msg) return "";
    const id = msg.dataset.id;
    const text = shared.threadMsgs(thread).find((m) => shared.nonMainShare.virtualId(m) === id)?.text || "";
    return model.stripPlanMarker(text);
  }

  document.addEventListener("click", (event) => {
    const button = event.target.closest("[data-prompt-button]");
    if (!button || button.closest(".qbar")) return;
    const id = button.dataset.promptButton;
    const form = button.closest("form");
    const thread = button.closest("#super-thread, #run-thread, #thread, #x-thread");
    const runKind = shared.topicReaderName ? "topic" : "super";
    const kind = Object.keys(forms).find((key) => form?.matches(forms[key]))
      || ({ "super-thread": "super", "run-thread": runKind, thread: "pane", "x-thread": "ext" })[thread?.id];
    const inbox = button.closest(".conv-cbox")?.querySelector("[data-conv-input], [data-gh-input]");
    let quote = "";
    if (model.presets[id].mode === "preview") {
      const code = button.closest(".md-code")?.querySelector("code");
      const inboxCard = inbox?.closest(".conv-card");
      if (code) quote = code.textContent;
      else if (thread) quote = messageSource(button, thread, kind);
      else if (inboxCard) quote = [...inboxCard.querySelectorAll(".conv-bubble, .gh-body .msg, .gh-tl-body")]
        .slice(-12).map((node) => node.textContent.trim()).filter(Boolean).join("\n\n");
    }
    void act(id, quote, kind, inbox, button.closest(".prompt-buttons-dock")).catch((err) => shared.toast(err.message, "attn"));
  });

  window.DuomuI18n?.onChange?.(sync);
  addEventListener("hashchange", () => requestAnimationFrame(sync));
  sync();
});
