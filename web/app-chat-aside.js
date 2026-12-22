/* Side chat about a selected passage. One read-only question at a time goes
   to the Router's model (POST /api/super/aside); the original session never
   sees it. Each session keeps its latest side chat in this browser, and the
   answer can be carried back into that session's composer as a quote. When
   the window has room the panel docks beside the conversation; otherwise it
   is a modal sheet, a bottom sheet on a phone. */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openAside() { return openAside; },
    get asideOwner() { return asideOwner; },
    get asideRequestBody() { return asideRequestBody; },
    get asideErrorMessage() { return asideErrorMessage; },
    get asideCarryTarget() { return carryTarget; },
    get syncAsideEntries() { return syncEntries; },
  };

  const tx = shared.tx;
  const STORE_PREFIX = "aside.v1.";
  const MAX_HISTORY = 12; // turns sent back as context; the server caps the same
  const REPLY_TIMEOUT_MS = 130_000; // the server gives the model two minutes
  const THREAD_OF = { super: "#super-thread", pane: "#thread", ext: "#x-thread" };
  const VIEW_OF = { collie: "super", pane: "pane", ext: "ext" };
  const DOCK_WIDTH = 400; // the docked panel's width when the window has room

  // The session a side chat belongs to: the main chat, a pane or an external
  // or history session. "" when no conversation is open.
  function asideOwner(view = shared.view, current = shared.current, extCur = shared.extCur) {
    if (view === "collie") return "collie";
    if (view === "pane" && current) return "pane:" + current;
    if (view === "ext" && extCur) return "ext:" + extCur;
    return "";
  }

  function asideRequestBody(chat, question) {
    return { quote: chat.quote, history: chat.history.slice(-MAX_HISTORY), question };
  }

  function asideErrorMessage(err) {
    return err.code === "aside_unsupported_engine"
      ? tx("aside.unsupportedEngine", "侧边聊天只支持 Codex、Claude 或 Antigravity 调度")
      : err.message;
  }

  const load = (owner) => {
    const chat = owner && shared.store.get(STORE_PREFIX + owner);
    return chat && typeof chat.quote === "string" && Array.isArray(chat.history) ? chat : null;
  };
  const save = (chat) => {
    const { owner, kind, quote, history, draft, model } = chat;
    if (!shared.store.set(STORE_PREFIX + owner, { owner, kind, quote, history, draft, model })) {
      shared.toast(tx("aside.storageFull", "本机存储空间不足，刷新后这段侧边聊天会丢失"), "attn");
    }
  };

  let active = null; // { dlg, chat, close }

  function sourceName(kind) {
    if (kind === "super") return "Duomu";
    const cur = shared.extCur || "";
    const row = kind === "pane" ? shared.find(shared.current)
      : cur.startsWith("h:") ? shared.historyEntry?.(cur.slice(2)) : shared.ext.find((x) => x.id === cur);
    return shared.AGENT_LABEL[shared.shortKind(row?.kind || "")] || tx("aside.thisSession", "这个会话");
  }
  // Where an answer goes back to, decided from the session itself rather than
  // from what its thread has drawn: live panes take input, external
  // sessions only when they accept messages, history never.
  function carryTarget(chat) {
    if (chat.kind === "super") return { main: true };
    // A pane that has since exited no longer takes input.
    if (chat.kind === "pane") return shared.find(chat.owner.slice("pane:".length)) ? { session: "pane" } : { toDuomu: true };
    const id = chat.owner.slice("ext:".length);
    const row = !id.startsWith("h:") && shared.ext.find((x) => x.id === id);
    return row?.can_send ? { session: "ext" } : { toDuomu: true };
  }
  // The Router's model as its header shows it, resolved the same way.
  async function routerModel() {
    const r = shared.sup?.router || {};
    if (r.model) return r.model;
    if (r.alias) return shared.aliasRuns(await shared.aliasNamed(r.machine, r.alias));
    return r.kind ? (await shared.modelsFor(shared.shortKind(r.kind), r.machine || "")).default : "";
  }

  // Opens the side chat for a fresh selection ({ text, kind }) or resumes chat.
  function openAside(selection, chat) {
    const owner = asideOwner();
    const kind = selection?.kind || VIEW_OF[shared.view];
    if (!owner || !THREAD_OF[kind]) return;
    // A new selection starts over; each session keeps only its latest side chat.
    chat ||= { owner, kind, quote: selection.text, history: [], draft: "" };
    if (chat.owner !== owner) return;
    active?.close();
    const auth = shared.signOutVersion;
    const name = sourceName(kind);
    const dlg = document.createElement("dialog");
    dlg.className = "sheet aside-sheet";
    dlg.setAttribute("aria-label", tx("aside.title", "侧边聊天"));
    dlg.innerHTML = `<header class="sheet-head">
        <h3>${shared.esc(tx("aside.title", "侧边聊天"))}</h3><span class="aside-meta"></span>
        <button type="button" class="icon-btn" data-aside-close title="${shared.esc(tx("aside.close", "收起"))}" aria-label="${shared.esc(tx("aside.close", "收起"))}">${shared.ico("chevron-down")}</button>
      </header>
      <div class="sheet-body">
        <div class="msg assistant aside-quote"><blockquote title="${shared.esc(tx("aside.expandQuote", "点击展开或收起原文"))}"></blockquote>
          <small>${shared.esc(tx("aside.quoteFrom", "选自 {name} 的回复", { name }))}</small></div>
        <div class="aside-log" role="log"></div>
        <p class="aside-status" role="status"></p>
      </div>
      <form class="composer"><div class="cbox">
        <div class="composer-editor"><textarea rows="1" maxlength="4000" placeholder="${shared.esc(tx("aside.placeholder", "围绕选中的文字提问，不会发给 {name}", { name }))}"></textarea></div>
        <div class="cbar"><span class="spacer"></span><button class="send" type="submit" title="${shared.esc(tx("common.send", "发送"))}" aria-label="${shared.esc(tx("common.send", "发送"))}">${shared.ico("arrow-up")}</button></div>
      </div></form>`;
    const quote = dlg.querySelector("blockquote");
    quote.textContent = chat.quote;
    quote.onclick = () => quote.parentElement.classList.toggle("is-open");
    const body = dlg.querySelector(".sheet-body");
    const log = dlg.querySelector(".aside-log");
    const status = dlg.querySelector(".aside-status");
    const input = dlg.querySelector("textarea");
    const send = dlg.querySelector(".send");
    input.value = chat.draft || "";
    let routerModelName = "";
    routerModel().then((m) => { routerModelName = m || ""; if (dlg.isConnected) renderMeta(); })
      .catch((err) => console.warn("aside: router model", err));

    function renderMeta() {
      const model = chat.model || routerModelName;
      dlg.querySelector(".aside-meta").textContent = tx("aside.meta", "{model} · 只读，不写入会话", {
        model: model ? shared.modelName(model) : tx("aside.router", "调度模型"),
      });
    }
    function render() {
      renderMeta();
      const target = carryTarget(chat);
      log.replaceChildren();
      for (const turn of chat.history) {
        const row = document.createElement("div");
        row.className = "msg " + turn.role;
        if (turn.role !== "assistant") {
          row.textContent = turn.text;
          log.append(row);
          continue;
        }
        row.innerHTML = shared.md(turn.text);
        const acts = document.createElement("div");
        acts.className = "aside-acts";
        acts.innerHTML = `<button type="button" class="btn small ghost" data-aside-copy>${shared.ico("copy")}${shared.esc(tx("common.copy", "复制"))}</button>
          <button type="button" class="btn small" data-aside-carry>${shared.ico("forward")}${shared.esc(target.toDuomu ? tx("aside.carryMain", "带回 Duomu 主会话") : tx("aside.carry", "带回对话"))}</button>`;
        acts.querySelector("[data-aside-copy]").onclick = async () => {
          const ok = await shared.copyText(turn.text);
          shared.toast(ok ? tx("aside.copied", "已复制") : tx("chat.copyFailed", "复制失败"), ok ? "" : "attn");
        };
        acts.querySelector("[data-aside-carry]").onclick = () => carryBack(turn.text, chat);
        row.append(acts);
        log.append(row);
      }
      // The question being answered stays visible until its answer lands.
      if (chat.request) {
        const row = document.createElement("div");
        row.className = "msg user aside-pending";
        row.textContent = chat.question;
        log.append(row);
      }
      status.replaceChildren();
      if (chat.request) {
        status.append(tx("aside.thinking", "正在回答…"), " ");
        const stop = document.createElement("button");
        stop.type = "button";
        stop.className = "btn small ghost";
        stop.textContent = tx("aside.stop", "停止");
        stop.onclick = () => stopRequest(tx("aside.stopped", "已停止，问题已放回输入框"));
        status.append(stop);
      } else if (chat.error) status.textContent = chat.error;
      send.disabled = !!chat.request || !input.value.trim();
      input.readOnly = !!chat.request;
      shared.syncAsidePromptButtons?.(dlg.querySelector("form"), !!chat.error);
      // A long answer starts at its question, not at the bottom.
      const lastQ = [...log.querySelectorAll(".msg.user")].pop();
      body.scrollTop = lastQ ? Math.max(0, lastQ.offsetTop - body.offsetTop - 12) : 0;
    }

    function stopRequest(reason) {
      const ctl = chat.request;
      if (!ctl) return;
      chat.request = null;
      ctl.abort();
      input.value = chat.question;
      chat.draft = chat.question;
      chat.error = reason;
      if (auth === shared.signOutVersion) save(chat);
      render();
    }

    function close() {
      // Folding away mid-answer cancels it; the question goes back to the draft.
      chat.draft = chat.request ? chat.question : input.value;
      if (auth === shared.signOutVersion && (chat.history.length || chat.draft.trim())) save(chat);
      fit.disconnect();
      if (dlg.open) dlg.close();
    }
    active = { dlg, chat, close };
    dlg.addEventListener("close", () => {
      // Switching between docked and modal reopens the dialog at once.
      if (dlg.open) return;
      fit.disconnect();
      chat.request?.abort();
      chat.request = null;
      // The close event comes after a new side chat may have opened: only
      // the open one owns the docking state.
      if (active?.dlg === dlg) {
        active = null;
        shared.syncAsidePromptButtons?.(null, false);
        document.body.classList.remove("aside-docked");
        document.body.style.removeProperty("--aside-dock-width");
      }
      dlg.remove();
      syncEntries();
    });
    dlg.addEventListener("cancel", (e) => { e.preventDefault(); close(); });
    dlg.addEventListener("keydown", (e) => { if (e.key === "Escape") { e.preventDefault(); close(); } });
    dlg.querySelector("[data-aside-close]").onclick = close;
    input.addEventListener("input", () => {
      shared.grow?.(input);
      chat.error = "";
      shared.syncAsidePromptButtons?.(dlg.querySelector("form"), false);
      send.disabled = !!chat.request || !input.value.trim();
    });
    input.addEventListener("keydown", (e) => {
      if (e.key !== "Enter" || e.shiftKey || shared.composing(e) || shared.touchMQ.matches) return;
      e.preventDefault();
      dlg.querySelector("form").requestSubmit();
    });
    dlg.querySelector("form").onsubmit = async (e) => {
      e.preventDefault();
      const question = input.value.trim();
      if (!question || chat.request) return;
      const ctl = new AbortController();
      Object.assign(chat, { request: ctl, question, error: "", draft: "" });
      input.value = "";
      render();
      const timer = setTimeout(() => { if (chat.request === ctl) stopRequest(tx("aside.timeout", "等待回答超时，问题已放回输入框")); }, REPLY_TIMEOUT_MS);
      try {
        const res = await shared.api("/api/super/aside", { body: asideRequestBody(chat, question), signal: ctl.signal, hub: false });
        if (chat.request !== ctl || auth !== shared.signOutVersion) return;
        chat.history.push({ role: "user", text: question }, { role: "assistant", text: res.reply });
        chat.model = res.model || chat.model;
        chat.question = "";
      } catch (err) {
        if (chat.request !== ctl) return;
        chat.error = asideErrorMessage(err);
        input.value = question;
        chat.draft = question;
      } finally {
        clearTimeout(timer);
        if (chat.request === ctl) {
          chat.request = null;
          if (auth === shared.signOutVersion) save(chat);
          if (dlg.isConnected) render();
        }
      }
    };

    // Docks beside the conversation while the task dock's measure leaves the
    // chat its minimum width, otherwise floats as a modal sheet; the mode
    // follows the window and the session list as they resize.
    function place() {
      const view = document.querySelector(":is(#detail, #v-ext, #v-duomu):not([hidden])");
      if (active?.dlg !== dlg || !view) return;
      const space = shared.taskDock.dockSpace(view.getBoundingClientRect());
      const docked = space > 0;
      document.body.classList.toggle("aside-docked", docked);
      document.body.style.setProperty("--aside-dock-width", Math.min(DOCK_WIDTH, space) + "px");
      if (dlg.open && dlg.matches(":modal") !== docked) return;
      const focused = dlg.contains(document.activeElement) && document.activeElement;
      if (dlg.open) dlg.close();
      if (docked) dlg.show(); else dlg.showModal();
      if (focused) focused.focus({ preventScroll: true });
    }
    const fit = new ResizeObserver(place);

    document.body.append(dlg);
    place();
    for (const view of views) fit.observe(view, { box: "border-box" });
    render();
    if (!shared.touchMQ.matches) input.focus({ preventScroll: true });
    syncEntries();
  }

  // The answer goes back as a quote into the session it came from, never sent.
  function carryBack(text, chat) {
    if (asideOwner() !== chat.owner) return active?.close();
    const target = carryTarget(chat);
    active?.close();
    const who = tx("aside.title", "侧边聊天");
    if (target.main) return shared.setReply({ who, text });
    if (target.toDuomu) {
      shared.quoteSelectionToDuomu(text, who);
      shared.toast(tx("aside.carriedMain", "这个会话只读，结论已放进 Duomu 主会话的输入框"));
      return;
    }
    shared.quoteIntoSession(target.session, { who, text });
  }

  // "Continue side chat" in each conversation header, shown once it has one.
  const entries = [];
  for (const slots of document.querySelectorAll(".d-head > [data-hdr-slots]")) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "icon-btn";
    btn.dataset.asideResume = "";
    btn.title = tx("aside.resume", "继续侧边聊天");
    btn.setAttribute("aria-label", btn.title);
    btn.setAttribute("aria-haspopup", "dialog");
    btn.innerHTML = shared.ico("message-circle");
    btn.hidden = true;
    btn.onclick = () => {
      const chat = load(asideOwner());
      if (chat) openAside(null, chat);
    };
    slots.after(btn);
    entries.push(btn);
  }
  function syncEntries() {
    const owner = asideOwner();
    // Leaving the session folds its side chat away; it resumes from the header.
    if (active && active.chat.owner !== owner) active.close();
    const has = !!load(owner);
    for (const btn of entries) btn.hidden = !has || !!btn.parentElement?.closest("[hidden]");
  }
  // Navigation calls syncEntries from route(), which also covers popstate and
  // replaceHash()+route() switches that raise no hashchange.
  const views = document.querySelectorAll("#v-duomu, #detail, #v-ext");
  const viewWatch = new MutationObserver(() => syncEntries());
  for (const view of views) viewWatch.observe(view, { attributes: true, attributeFilter: ["hidden"] });
  syncEntries();
});
