duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get superAsks() { return superAsks; },
    get pruneSuperAsks() { return pruneSuperAsks; },
    get loadSuperAsk() { return loadSuperAsk; },
    get approvalMarkHTML() { return approvalMarkHTML; },
    get approvalBlocksHTML() { return approvalBlocksHTML; },
    get approvalChoiceHTML() { return approvalChoiceHTML; },
    get approvalChoicesHTML() { return approvalChoicesHTML; },
    get approvalContextHTML() { return approvalContextHTML; },
    get approvalBoundaryHTML() { return approvalBoundaryHTML; },
    get approvalPreviewHTML() { return approvalPreviewHTML; },
    get syncApprovalContexts() { return syncApprovalContexts; },
    get contextCut() { return contextCut; },
    get approvalDialogDisplay() { return approvalDialogDisplay; },
    get askCutHTML() { return askCutHTML; },
    get superAskHTML() { return superAskHTML; },
    get dialogCard() { return dialogCard; },
  };

  // The dialogs agents are stuck on, read from their screens (pane → {at, a}).
  const superAsks = new Map();
  const ASK_POLL_MS = 4000, ASK_FRESH_MS = 3 * ASK_POLL_MS;
  function pruneSuperAsks(agents) {
    const blocked = new Set();
    for (const a of agents || []) {
      if (a && a.status === "blocked" && !a.quiet_ask && a.pane_id) blocked.add(a.pane_id);
    }
    for (const [pane, entry] of superAsks) {
      if (!blocked.has(pane) && !entry?.sending) superAsks.delete(pane);
    }
  }
  async function loadSuperAsk(pane, force) {
    const prev = superAsks.get(pane);
    if ((prev?.loading || prev?.sending) && !force) return;
    const request = { ...prev, at: Date.now(), loading: true, sending: false };
    superAsks.set(pane, request);
    let a = null, sig = "", missed = false, seenAt = 0;
    try {
      const r = await (0, shared.api)((0, shared.paneURL)(pane, "ask"));
      if (r.asking) { a = r.approval; sig = r.sig; seenAt = Date.now(); }
    } catch (err) {
      console.warn("reading the dialog:", err);
      if (!force) { a = prev?.a || null; sig = prev?.sig; missed = !!prev?.missed; }
    }
    if (superAsks.get(pane) !== request) return;
    // One read that finds no dialog while the agent still waits (its screen
    // mid-redraw) keeps the card; it goes once a second read agrees.
    if (!a && !force && prev?.a && !prev.missed) { a = prev.a; sig = prev.sig; missed = true; }
    superAsks.set(pane, { at: Date.now(), a, sig, missed, seenAt });
    if (!(force || shownFresh.has(pane) && shownFresh.get(pane) !== !!seenAt || prev?.a === undefined || sig !== prev?.sig || JSON.stringify(a) !== JSON.stringify(prev?.a ?? null))) return;
    if (shared.view === "wb") shared.workbench?.refreshAgenda();
    if (shared.view === "collie" || shared.tabShell?.isParked("chat")) {
      if (force && shared.view === "collie") (0, shared.renderSuper)({ force: true });
      else (0, shared.renderBackgroundChat)();
    }
  }
  // The same card elsewhere: a dialog is only answered next to what it asks,
  // and only while the last read still found it there.
  let dialogPane = "";
  const shownFresh = new Map(); // pane → whether its card was drawn answerable
  const askFresh = (read) => !!read?.seenAt && Date.now() - read.seenAt < ASK_FRESH_MS;
  function dialogCard(pane) {
    const agent = shared.state.agents.find((a) => a.pane_id === pane);
    dialogPane = agent ? pane : "";
    if (!agent) return { missing: true };
    const read = superAsks.get(pane);
    const fresh = askFresh(read);
    shownFresh.clear();
    shownFresh.set(pane, fresh);
    if (!fresh && !(read && Date.now() - read.at < ASK_POLL_MS)) loadSuperAsk(pane);
    if (read?.a) return { html: superAskHTML(read.a, agent, fresh ? read.sig : "") };
    return read?.a === null ? { missing: true } : { loading: true };
  }
  setInterval(() => {
    if (shared.view === "wb" && dialogPane && shared.current?.startsWith("_/item/")) {
      if (shownFresh.get(dialogPane) && !askFresh(superAsks.get(dialogPane))) shared.workbench?.refreshAgenda();
      loadSuperAsk(dialogPane);
    }
    if (shared.view !== "collie") return;
    for (const agent of shared.state.agents) {
      if (agent.status === "blocked" && !agent.quiet_ask && !agent.ask_muted && !shared.mutedAsksLocal?.has(agent.pane_id)) {
        loadSuperAsk(agent.pane_id);
      }
    }
  }, ASK_POLL_MS);
  function approvalMarkHTML(mark) {
    const { label, tone } = mark || { label: globalThis.DuomuI18n?.t("chat.approvalUnknown") ?? "需要确认 · 类型不明", tone: "attn" };
    return `<span class="pill approval-mark ${(0, shared.esc)(tone === "danger" ? "bad" : tone)}">${(0, shared.esc)(mark ? (globalThis.DuomuI18n?.localizeServerText?.(label) ?? label) : label)}</span>`;
  }

  function approvalBlocksHTML(blocks, context) {
    let html = "", placed = false;
    for (const b of blocks) {
      if (b.code && !placed) { html += context; placed = true; }
      html += b.code ? `<pre class="ctx-code">${(0, shared.esc)(b.text)}</pre>` : `<p>${(0, shared.esc)(b.text)}</p>`;
    }
    return html + (placed ? "" : context);
  }

  function approvalChoiceHTML(c, i, renumber) {
    const family = String(c.family || ""), domain = family.replace(/^lark-cli:/, "");
    const label = family ? (globalThis.DuomuI18n?.t("chat.familyAllow", { domain }) ?? `允许，以后 lark-cli ${domain} 命令不再问`) : c.label;
    const desc = family ? (globalThis.DuomuI18n?.t("chat.familyAllowDesc") ?? "可识别的非外发命令跨会话有效；其余仍会询问") : c.desc;
    return `<button type="button" class="choice ${c.current ? "current" : ""}" data-choice="${i}" data-label="${(0, shared.esc)(c.label)}">
      <span class="n">${(0, shared.esc)(renumber ? i + 1 : c.text || i + 1)}</span><span class="l">${(0, shared.esc)(label)}${desc ? `<span class="d">${(0, shared.esc)(desc)}</span>` : ""}</span></button>`;
  }

  function approvalChoicesHTML(a, choices) {
    const renumber = !!a.command_boundary || choices.some((c) => c.family);
    return `<div class="choices">${choices.map((c, i) => approvalChoiceHTML(c, i, renumber)).join("")}</div>`;
  }

  function approvalContextHTML(a, pane) {
    const origin = a.origin || {}, text = String(origin.text || "").trim();
    if (!text) return "";
    const label = globalThis.DuomuI18n?.t("chat.approvalContext") ?? "触发背景";
    const sourceText = globalThis.DuomuI18n?.t("chat.approvalSource") ?? "查看来源消息";
    const expandText = globalThis.DuomuI18n?.t("common.expand") ?? "展开";
    // Tagged pane IDs belong to another hub; its Entry ID is not a local URL.
    const source = origin.entry && !shared.hubSuffix(pane) ? `<a class="btn small ghost approval-context-source" href="${duomuMainRoute.entry(origin.entry)}">${(0, shared.esc)(sourceText)}</a>` : "";
    return `<section class="approval-context" aria-label="${(0, shared.esc)(label)}">
      <div class="approval-context-label">${(0, shared.esc)(label)}</div>
      <div class="approval-context-text">${(0, shared.esc)(text)}</div>
      <div class="approval-context-actions" hidden>${source}<button type="button" class="btn small ghost" data-context-toggle aria-expanded="false" hidden>${(0, shared.esc)(expandText)}</button></div>
    </section>`;
  }

  function approvalBoundaryHTML(a) {
    const outbound = a.command_boundary === "outbound";
    if (!outbound && a.command_boundary !== "unknown") return "";
    const text = outbound ? (globalThis.DuomuI18n?.t("chat.approvalOutbound") ?? "这是外发操作，每次都需要确认，不会保存授权。")
      : (globalThis.DuomuI18n?.t("chat.approvalUnknownCommand") ?? "无法确认命令范围，每次都需要确认，不会保存授权。");
    return `<p class="approval-command-boundary">${(0, shared.esc)(text)}</p>`;
  }

  // The real message of one static send/reply: who it reaches, who it mentions
  // and the full body with its line breaks. A card without message_preview, or
  // one whose call cannot be parsed unambiguously, draws exactly as before.
  function approvalPreviewHTML(a) {
    const p = a.message_preview;
    if (!p) return "";
    const target = String(p.target_name || p.target_id || "").trim();
    const body = String(p.body || "");
    if (!target && !body.trim()) return "";
    const rows = [];
    if (target) {
      const label = p.target_kind === "reply"
        ? (globalThis.DuomuI18n?.t("chat.approvalPreviewReply") ?? "回复")
        : (globalThis.DuomuI18n?.t("chat.approvalPreviewTo") ?? "发给");
      rows.push(`<p class="approval-preview-target" data-message-preview-target="${(0, shared.esc)(p.target_kind || "")}"><span class="k">${(0, shared.esc)(label)}</span><span class="v">${(0, shared.esc)(target)}</span></p>`);
    }
    const mentions = (p.mentions || []).map((m) => String(m).trim()).filter(Boolean);
    if (mentions.length) {
      const label = globalThis.DuomuI18n?.t("chat.approvalPreviewMentions") ?? "提及";
      const chips = mentions.map((m) => `<span class="approval-preview-mention">@${(0, shared.esc)(m)}</span>`).join("");
      rows.push(`<p class="approval-preview-mentions"><span class="k">${(0, shared.esc)(label)}</span>${chips}</p>`);
    }
    if (body.trim()) {
      const label = globalThis.DuomuI18n?.t("chat.approvalPreviewBody") ?? "消息正文";
      rows.push(`<div class="approval-preview-body" role="group" aria-label="${(0, shared.esc)(label)}">${(0, shared.esc)(body)}</div>`);
    }
    if (p.truncated === true) {
      const text = globalThis.DuomuI18n?.t("chat.approvalPreviewTruncated") ?? "内容已截断，仅显示前面部分";
      rows.push(`<p class="approval-preview-truncated">${(0, shared.esc)(text)}</p>`);
    }
    return `<section class="approval-preview" data-message-preview="">${rows.join("")}</section>`;
  }

  // Whether part of a card's text is hidden behind 展开.
  const contextCut = (body) => body.scrollHeight > body.clientHeight + 1;
  function syncApprovalContexts(root) {
    const blocks = root.matches?.(".approval-context") ? [root] : root.querySelectorAll?.(".approval-context") || [];
    for (const block of blocks) {
      const body = block.querySelector(".approval-context-text"), toggle = block.querySelector("[data-context-toggle]");
      const actions = block.querySelector(".approval-context-actions"), source = block.querySelector(".approval-context-source");
      if (!body || !toggle || !actions) continue;
      const expanded = block.classList.contains("expanded");
      toggle.hidden = !expanded && !contextCut(body);
      actions.hidden = !source && toggle.hidden;
    }
  }
  document.addEventListener("click", (event) => {
    const toggle = event.target.closest("[data-context-toggle]");
    if (!toggle) return;
    event.preventDefault();
    const block = toggle.closest(".approval-context");
    const expanded = block.classList.toggle("expanded");
    toggle.setAttribute("aria-expanded", String(expanded));
    toggle.textContent = globalThis.DuomuI18n?.t(expanded ? "common.collapse" : "common.expand") ?? (expanded ? "收起" : "展开");
    syncApprovalContexts(block);
  });
  let approvalContextResize = 0;
  addEventListener("resize", () => {
    cancelAnimationFrame(approvalContextResize);
    approvalContextResize = requestAnimationFrame(() => syncApprovalContexts(document));
  });

  function authCLILabel(a, agent) {
    const raw = String(a?.auth_cli || agent?.kind || "").trim().toLowerCase();
    if (raw === "claude" || raw === "claude-code") return "Claude";
    if (raw === "codex") return "Codex";
    if (raw === "agy" || raw === "antigravity") return "Antigravity";
    const t = String(a?.title || "");
    if (t.startsWith("Claude")) return "Claude";
    if (t.startsWith("Codex")) return "Codex";
    if (t.startsWith("Antigravity")) return "Antigravity";
    return "";
  }

  function approvalDialogDisplay(a, agent) {
    const title = String(a?.title || "");
    const markLabel = String(a?.mark?.label || "");
    const isTerms = title === "Terms of Service & Data Use" || markLabel === "条款确认 · 数据使用";
    const isTerminalLogin = Boolean(
      a?.terminal_only && !isTerms && (
        Boolean(a?.auth_cli) ||
        title === "Codex · Sign-in" || title === "Claude · Sign-in" || title === "Antigravity · Sign-in" ||
        markLabel.startsWith("登录 ·")
      )
    );
    if (isTerminalLogin) {
      const cli = authCLILabel(a, agent);
      const q = cli
        ? (globalThis.DuomuI18n?.t("chat.authSignInTitle", { cli }) ?? `${cli} · 登录`)
        : (globalThis.DuomuI18n?.t("chat.authSignInTitleGeneric") ?? "登录");
      const desc = globalThis.DuomuI18n?.t("chat.authCompleteInTerminal") ?? "在终端完成登录";
      return { q, blocks: [{ code: false, text: desc }] };
    }
    return (0, shared.readDialog)(a.question);
  }

  // Part of what it asks is missing, so it is answered in the terminal.
  // The server marks the option that is safe without it.
  const askCutHTML = (a, choices, link = "") => {
    const rejects = choices.filter((c) => c.reject);
    return `${rejects.length ? (0, shared.approvalChoicesHTML)(a, rejects) : ""}<div class="ask-keys" role="status"><span>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askCut") ?? "内容没有显示完整，请在终端里确认")}</span>${link}</div>`;
  };

  function superAskHTML(a, agent, sig) {
    const { q, blocks } = typeof shared.approvalDialogDisplay === "function"
      ? (0, shared.approvalDialogDisplay)(a, agent)
      : (0, shared.readDialog)(a.question);
    const body = (0, shared.approvalBlocksHTML)(blocks, (0, shared.approvalContextHTML)(a, agent.pane_id));
    const choices = sig ? (a.choices || []) : [];
    const needsSignature = !sig && a.choices?.length;
    const markLabel = String(a?.mark?.label || "");
    const isRouterLogin = Boolean(
      (markLabel.startsWith("登录 ·") || markLabel === "条款确认 · 数据使用") &&
      agent && ((agent.is_router && !agent.hub) || (typeof shared.sup !== "undefined" && shared.sup?.router?.pane_id && agent.pane_id === shared.sup.router.pane_id))
    );
    const cancelBtn = `<button type="button" class="danger" data-cancel-router-startup>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.cancelStartup") ?? "取消启动")}</button>`;
    const escBtn = `<button type="button" data-k="esc">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askEsc") ?? "Esc 取消")}</button>`;
    const footerHTML = a.terminal_only
      ? (isRouterLogin ? `<div class="ask-keys">${cancelBtn}</div>` : "")
      : a.truncated ? askCutHTML(a, choices, `<a class="btn small" href="#/p/${encodeURIComponent(agent.pane_id)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("wb.triageOpenSession") ?? "去会话里看")}</a>`)
      : choices.length
        ? (0, shared.approvalChoicesHTML)(a, choices) + `<div class="ask-keys">${isRouterLogin ? cancelBtn : escBtn}</div>`
        : needsSignature
          ? `<div class="ask-keys" role="status">${isRouterLogin ? cancelBtn : ""}<span>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askChecking") ?? "正在核对选项…")}</span></div>`
          : `<div class="ask-keys"><button type="button" data-k="up">↑</button><button type="button" data-k="down">↓</button>${isRouterLogin ? cancelBtn : `<button type="button" data-k="esc">Esc</button>`}<button type="button" class="go" data-k="enter">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askEnter") ?? "确认 ↵")}</button></div>`;
    return `<div class="ask" data-pane="${(0, shared.esc)(agent.pane_id)}" data-sig="${(0, shared.esc)(sig || "")}">
      <div class="ask-head"><span class="dot blocked"></span><span class="who">${(0, shared.esc)((0, shared.title)(agent))}</span><span>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askNeedsYou") ?? "需要你确认")}</span><span class="spacer"></span>
        <a href="#/p/${encodeURIComponent(agent.pane_id)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askOpen") ?? "打开 →")}</a></div>
      <div class="ask-q"><div class="q">${(0, shared.esc)(q)}</div>${approvalMarkHTML(a.mark)}${body ? `<div class="ctx">${body}</div>` : ""}</div>
      ${(0, shared.approvalBoundaryHTML)(a)}
      ${(0, shared.approvalPreviewHTML)(a)}
      ${footerHTML}
    </div>`;
  }

  for (const root of ["#super-thread", "#v-wb"]) {
    (0, shared.$)(root).addEventListener("mousedown", (e) => { if (e.target.closest(".ask button")) e.preventDefault(); });
    (0, shared.$)(root).addEventListener("click", answerAsk);
  }
  (0, shared.$)("#super-thread").addEventListener("click", async (e) => {
    if (e.target.closest("[data-load-older]")) return (0, shared.loadOlder)();
    if (e.target.closest("[data-load-newer]")) return (0, shared.loadNewer)(true);
    const idea = e.target.closest("[data-idea]")?.dataset.idea;
    if (idea) { (0, shared.$)("#super-input").value = idea; (0, shared.$)("#super-composer")._saveDraft(); (0, shared.grow)((0, shared.$)("#super-input")); (0, shared.$)("#super-input").focus(); }
    const unmuteBtn = e.target.closest("[data-unmute-ask]");
    if (unmuteBtn) { e.preventDefault(); if (typeof shared.unmuteAsk === "function") (0, shared.unmuteAsk)(unmuteBtn.dataset.unmuteAsk); return; }
  });

  // Answering a stuck agent from its card.
  async function answerAsk(e) {
    const b = e.target.closest("button"), card = b?.closest(".ask[data-pane]");
    if (!card || card.dataset.busy) return;
    const pane = card.dataset.pane, choice = b.dataset.label, key = b.dataset.k;
    const cancelStartup = b.hasAttribute("data-cancel-router-startup");
    if (choice == null && !key && !cancelStartup) return;
    const previous = superAsks.get(pane);
    if (previous?.sending) return;
    const sending = { ...previous, sending: true, loading: false };
    superAsks.set(pane, sending);
    card.dataset.busy = "1";
    card.style.opacity = ".5";
    card.querySelectorAll?.("button").forEach((x) => { x.disabled = true; });
    if (cancelStartup) (0, shared.busy)?.(b, true);
    let cancelled = false;
    try {
      if (cancelStartup) {
        await (0, shared.api)("/api/super/router/cancel-startup", { method: "POST", body: { pane_id: pane } });
        cancelled = true;
        superAsks.delete(pane);
        (0, shared.renderSuper)?.({ force: true });
      } else if (choice != null) {
        await (0, shared.answerCard)(pane, card.dataset.sig, choice, () => loadSuperAsk(pane, true));
      } else {
        await (0, shared.postPaneChecked)(pane, (0, shared.paneURL)(pane, "keys"), { keys: [key] }, "sent");
        await (0, shared.sleep)(350);
        await loadSuperAsk(pane, true);
      }
    } catch (err) {
      const msg = globalThis.DuomuI18n?.localizeServerError?.(err) ?? globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message;
      (0, shared.toast)(msg, "attn", err.toastOpts);
    } finally {
      if (superAsks.get(pane) === sending) sending.sending = false;
      if (!cancelled) {
        if (cancelStartup) (0, shared.busy)?.(b, false);
        delete card.dataset.busy;
        card.style.opacity = "";
        card.querySelectorAll?.("button").forEach((x) => { x.disabled = false; });
      }
    }
  }

});
