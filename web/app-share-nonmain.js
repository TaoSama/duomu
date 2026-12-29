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
  // An update brings a new object for a message that goes on. It keeps the id,
  // and with it its buttons, only if it is certainly the same message: a press
  // must never end up on another one that took its place.
  const continues = (prev, next) => prev.kind === next.kind && prev.at === next.at &&
    prev.loc?.at === next.loc?.at && prev.loc?.part === next.loc?.part &&
    !!prev.text && String(next.text || "").startsWith(prev.text);
  const carryIds = (previous, msgs, shift = 0) => {
    previous.forEach((prev, i) => {
      const next = msgs[i + shift];
      if (next && next !== prev && idByMsg.has(prev) && !idByMsg.has(next) && continues(prev, next)) idByMsg.set(next, idByMsg.get(prev));
    });
  };
  const shareable = (msg) => !!msg && !msg.sending && (msg.kind === "user" || msg.kind === "assistant");
  const toEntry = (msg) => ({
    id: virtualId(msg),
    role: msg.kind === "user" ? "user" : "collie",
    text: String(msg.text || ""),
    ...(msg.at ? { at: typeof msg.at === "number" ? new Date(msg.at).toISOString() : msg.at } : {}),
  });
  const virtualEntries = (msgs) => msgs.filter(shareable).map(toEntry);
  const isVirtualId = (id) => typeof id === "string" && id.startsWith(VIRTUAL_PREFIX);

  // Same glyph as the main chat action row; sized by the shared .msg-acts rules.
  const ICON_SHARE_CARD = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12v8a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-8"/><polyline points="16 6 12 2 8 6"/><line x1="12" y1="2" x2="12" y2="15"/></svg>`;

  const baseName = (path) => String(path || "").replace(/\/+$/, "").split("/").pop() || "";
  const ASSISTANT_NAMES = { claude: "Duomu", codex: "Codex", agy: "Antigravity", antigravity: "Antigravity" };
  const assistantNameFor = (kind) => ASSISTANT_NAMES[kind] || "Duomu";
  function historyRecord(cur) {
    if (!cur?.startsWith("h:")) return null;
    const id = cur.slice(2);
    return shared.historyEntry?.(id) || shared.hist?.find?.((x) => "h:" + x.id === cur) || null;
  }
  function threadTopic(threadEl) {
    if (threadEl?.id === "x-thread") {
      const cur = shared.extCur;
      const item = shared.ext?.find?.((x) => x.id === cur);
      if (item) return item.title || baseName(item.cwd) || shared.KIND_LABEL?.[item.kind] || item.kind || "";
      const h = historyRecord(cur);
      if (h) return shared.histName?.(h) || h.title || h.name || baseName(h.cwd) || h.session || "";
      return "";
    }
    const v = shared.find?.(shared.current);
    return v ? shared.title?.(v) || "" : "";
  }
  function sessionInfoFor(threadEl) {
    if (threadEl?.id === "x-thread") {
      const cur = shared.extCur || "";
      if (cur.startsWith("h:")) {
        const id = cur.slice(2);
        const h = historyRecord(cur);
        const name = h
          ? (shared.histName?.(h) || shared.extName?.(h) || h.title || h.name || baseName(h.cwd) || "")
          : (globalThis.DuomuI18n?.t("hist.endedTitle") ?? "已结束的会话");
        return { kind: "history", id, name, machine: h?.machine || "" };
      }
      const item = shared.ext?.find?.((x) => x.id === cur);
      const name = item
        ? (shared.extName?.(item) || item.title || baseName(item.cwd) || shared.KIND_LABEL?.[item.kind] || item.kind || "")
        : "";
      return { kind: "external", id: cur, name, machine: item?.machine || "" };
    }
    const v = shared.find?.(shared.current);
    const w = shared.workerAtPane?.(shared.current);
    const name = (v ? shared.title?.(v) : "") || w?.name || v?.name || shared.KIND_LABEL?.[v?.kind] || v?.kind || "";
    return { kind: "pane", id: shared.current || "", name, machine: v?.machine || w?.machine || "" };
  }
  function messageFor(id, el) {
    const threadEl = el?.closest?.(".thread") || null;
    const msgs = threadEl?._renderedMsgs;
    if (!Array.isArray(msgs)) return null;
    let index = 0;
    for (const msg of msgs) {
      if (!shareable(msg)) continue;
      index++;
      if (virtualId(msg) === id) {
        return { msg, index, threadEl, session: sessionInfoFor(threadEl) };
      }
    }
    return null;
  }
  function threadAssistantName(threadEl) {
    if (threadEl?.id === "x-thread") {
      const cur = shared.extCur;
      const item = shared.ext?.find?.((x) => x.id === cur);
      if (item?.kind) return assistantNameFor(item.kind);
      const h = historyRecord(cur);
      if (h?.kind) return assistantNameFor(h.kind);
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
    const id = virtualId(msg);
    if (typeof shared.shareCardAct === "function") return (0, shared.shareCardAct)({ id });
    const label = globalThis.DuomuI18n?.t("shareCard.btnTitle") ?? "生成分享图";
    return `<button type="button" class="share-card-btn" data-share-card="${id}" data-tip="${label}" aria-label="${label}">${ICON_SHARE_CARD}</button>`;
  }

  function sessionSourceLabels(rawName) {
    const clean = (typeof shared.plainLine === "function" ? (0, shared.plainLine)(rawName || "") : String(rawName || ""))
      .replace(/[：:]/g, " ")
      .replace(/\s+/g, " ")
      .trim();
    const name = clean.length > 40 ? clean.slice(0, 39) + "…" : clean;
    const tx = (key, params, fallback) => globalThis.DuomuI18n?.t(key, params) ?? fallback;
    if (!name) {
      return {
        label: tx("msg.quoteFromSessionGeneric", null, "来自其他会话"),
        who: tx("msg.quoteSessionWhoGeneric", null, "其他会话"),
      };
    }
    const hasSuffix = /会话$|session$/i.test(name);
    return {
      label: hasSuffix
        ? tx("msg.quoteFromSessionPlain", { name }, `来自 ${name}`)
        : tx("msg.quoteFromSession", { name }, `来自 ${name} 会话`),
      who: hasSuffix
        ? name
        : tx("msg.quoteSessionWho", { name }, `${name} 会话`),
    };
  }

  const nonMainShare = { virtualId, carryIds, isVirtualId, virtualEntries, contextFor, shareActHTML, sessionInfoFor, messageFor, sessionSourceLabels };
});
