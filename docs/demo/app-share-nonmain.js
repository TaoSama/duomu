duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get nonMainShare() { return nonMainShare; },
  };

  // Pane and external sessions render backend Messages ({kind, text}), which
  // carry no stable id. The share card takes entries keyed by id, so virtual
  // ids are assigned per message object; the objects are reused across
  // redraws, so a WeakMap keeps the mapping stable and lets old threads go.
  const VIRTUAL_PREFIX = "nm:";
  const idByMsg = new WeakMap();
  let seq = 0;
  const virtualId = (msg) => {
    let id = idByMsg.get(msg);
    if (!id) { id = `${VIRTUAL_PREFIX}${++seq}`; idByMsg.set(msg, id); }
    return id;
  };
  const shareable = (msg) => !!msg && !msg.sending && (msg.kind === "user" || msg.kind === "assistant");
  const toEntry = (msg) => ({
    id: virtualId(msg),
    role: msg.kind === "user" ? "user" : "collie",
    text: String(msg.text || ""),
  });
  const virtualEntries = (msgs) => msgs.filter(shareable).map(toEntry);
  const isVirtualId = (id) => typeof id === "string" && id.startsWith(VIRTUAL_PREFIX);

  // Same glyph as the main chat action row; sized by the shared .msg-acts rules.
  const ICON_SHARE_CARD = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12v8a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-8"/><polyline points="16 6 12 2 8 6"/><line x1="12" y1="2" x2="12" y2="15"/></svg>`;

  const baseName = (path) => String(path || "").replace(/\/+$/, "").split("/").pop() || "";
  const ASSISTANT_NAMES = { claude: "Duomu", codex: "Codex", agy: "Antigravity", antigravity: "Antigravity" };
  const assistantNameFor = (kind) => ASSISTANT_NAMES[kind] || "Duomu";
  function threadTopic(threadEl) {
    if (threadEl?.id === "x-thread") {
      const cur = shared.extCur;
      const item = shared.ext?.find?.((x) => x.id === cur);
      if (item) return item.title || baseName(item.cwd) || shared.KIND_LABEL?.[item.kind] || item.kind || "";
      if (cur?.startsWith("h:")) {
        const h = shared.hist?.find?.((x) => "h:" + x.id === cur);
        if (h) return h.title || h.name || baseName(h.cwd) || h.session || "";
      }
      return "";
    }
    const v = shared.find?.(shared.current);
    return v ? shared.title?.(v) || "" : "";
  }
  function threadAssistantName(threadEl) {
    if (threadEl?.id === "x-thread") {
      const cur = shared.extCur;
      const item = shared.ext?.find?.((x) => x.id === cur);
      if (item?.kind) return assistantNameFor(item.kind);
      if (cur?.startsWith("h:")) {
        const h = shared.hist?.find?.((x) => "h:" + x.id === cur);
        if (h?.kind) return assistantNameFor(h.kind);
      }
      return "Duomu";
    }
    return assistantNameFor(shared.find?.(shared.current)?.kind);
  }

  function contextFor(id, msgEl) {
    const threadEl = msgEl?.closest?.(".thread") || null;
    const msgs = threadEl?._renderedMsgs;
    if (!Array.isArray(msgs)) return null;
    const entries = virtualEntries(msgs);
    const target = entries.find((e) => e.id === id);
    if (!target) return null;
    return {
      target,
      entries,
      thread: null,
      topic: threadTopic(threadEl),
      assistantName: threadAssistantName(threadEl),
      userLabel: globalThis.DuomuI18n?.t("shareCard.userSelf") ?? "我",
      msgEl: msgEl || null,
    };
  }

  function shareActHTML(msg) {
    const label = globalThis.DuomuI18n?.t("shareCard.btnTitle") ?? "生成分享图";
    return `<button type="button" class="share-card-btn" data-share-card="${virtualId(msg)}" title="${label}" aria-label="${label}">${ICON_SHARE_CARD}</button>`;
  }

  // Touch devices have no hover: mirror the main chat's tap-to-reveal row.
  if (typeof matchMedia === "function") {
    document.addEventListener("click", (ev) => {
      if (ev.defaultPrevented || !matchMedia("(hover: none)").matches) return;
      if (window.getSelection?.()?.toString()) return;
      const target = ev.target;
      if (!target?.closest) return;
      const msg = target.closest("#thread .msg, #x-thread .msg");
      if (!msg || target.closest(".msg-acts")) return;
      for (const old of document.querySelectorAll("#thread .msg.show-time, #x-thread .msg.show-time")) {
        if (old !== msg) old.classList.remove("show-time");
      }
      msg.classList.toggle("show-time");
    }, true);
  }

  const nonMainShare = { virtualId, isVirtualId, virtualEntries, contextFor, shareActHTML };
});
