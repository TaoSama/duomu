// Keep the scrolling element and unchanged messages mounted across inbox refreshes.
(() => {
  const DETAIL_CACHE_SIZE = 20, DETAIL_TTL_MS = 5 * 60_000;
  function documentDetails() {
    // Mounted cards keep their state until release. Closed cards share the inbox detail limits.
    const details = new Map();
    let expiry;
    function prune() {
      clearTimeout(expiry);
      const now = Date.now();
      let next = Infinity;
      for (const [id, state] of details) {
        if (!state.until) continue;
        if (state.until <= now || details.size > DETAIL_CACHE_SIZE) details.delete(id);
        else next = Math.min(next, state.until);
      }
      if (next < Infinity) expiry = setTimeout(prune, next - now);
    }
    return {
      peek: (id) => details.get(id),
      use(id, create) {
        const old = details.get(id), now = Date.now();
        const state = old && (!old.until || old.until > now) ? old : create();
        if (!old || old.until) state.until = now + DETAIL_TTL_MS;
        details.delete(id);
        details.set(id, state);
        prune();
        return state;
      },
      open(state) {
        state.until = 0;
        prune();
      },
      close(state) {
        state.until = Date.now() + DETAIL_TTL_MS;
        prune();
      },
      clear() {
        details.clear();
        clearTimeout(expiry);
      },
    };
  }

  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const escDoc = (text) => window.duomuMarkdown.esc(text);
  function docAISwitch(field, label, checked, disabled, description = "") {
    return `<button type="button" class="switch" role="switch" aria-checked="${!!checked}" aria-label="${label}"${description ? ` aria-describedby="${description}"` : ""} data-doc-action="ai-toggle"${field ? ` data-doc-setting="${field}"` : ""}${disabled ? " disabled" : ""}></button>`;
  }

  function docAIHeader(state) {
    const ai = state.detail.doc?.ai;
    if (!ai?.available) return "";
    const cfgLabel = escDoc(tx("inbox.chatSettings", "会话设置"));
    return `<div class="conv-ai-pill" title="${escDoc(tx("doc.aiHandleDoc", "处理这个文档"))}">
      <span class="conv-ai-lab">AI</span>${docAISwitch("", escDoc(tx("doc.aiAutoAria", "自动回评文档评论")), ai.enabled, state.busy)}
    </div><button type="button" class="icon-btn conv-cfg-btn${state.settingsOpen ? " on" : ""}" aria-expanded="${!!state.settingsOpen}" aria-label="${cfgLabel}" data-tip="${cfgLabel}" data-doc-action="ai-panel">${window.duomuIcons.svg("sliders-horizontal")}</button>`;
  }

  function docAISettings(state) {
    const ai = state.detail.doc?.ai;
    if (!state.settingsOpen || !ai?.available) return "";
    const trigger = escDoc(ai.trigger || "/ai"), fullLabel = tx("doc.aiFullTrigger", "忽略 {trigger} 开头（全量触发）", { trigger });
    const seg = (field, current, items) => `<div class="seg">${items.map(([value, label]) =>
      `<button type="button" data-doc-action="ai-toggle" data-doc-setting="${field}" data-doc-value="${value}" aria-pressed="${value === current}" class="${value === current ? "on" : ""}">${label}</button>`).join("")}</div>`;
    return `<div class="form conv-settings">
      <div class="conv-rule set-row set-row-flush">
        <div class="set-row-main">
          <b class="set-row-title">${tx("doc.aiHandleDoc", "处理这个文档")}</b>
          <div class="set-row-ctrl">${docAISwitch("on", escDoc(tx("doc.aiHandleDoc", "处理这个文档")), ai.enabled, state.busy)}</div>
        </div>
        <small class="set-row-desc">${tx("doc.aiHandleDesc", "监控新评论与回复，自动处理并保存文档上下文")}</small>
      </div>
      ${ai.enabled ? `
        <div class="conv-rule set-row set-row-flush">
          <div class="set-row-main">
            <b class="set-row-title">${fullLabel}</b>
            <div class="set-row-ctrl">${docAISwitch("all", escDoc(fullLabel), ai.all, state.busy, "doc-ai-all-desc")}</div>
          </div>
          <small class="set-row-desc" id="doc-ai-all-desc">${tx("doc.aiFullDesc", "打开后，符合「谁能唤起」的新评论和回复会直接交办。仍可用 {trigger} &lt;alias&gt; 指定专属 agent，AI 自己的回复会被过滤。", { trigger })}</small>
        </div>
        <div class="conv-rule set-row set-row-flush set-row-has-seg">
          <div class="set-row-main">
            <span class="set-row-title">${tx("inbox.whoTriggers", "谁能唤起")}</span>
            <div class="set-row-ctrl">${seg("anyone", !!ai.anyone, [[false, tx("inbox.onlyMe", "只有我")], [true, tx("inbox.anyone", "任何人")]])}</div>
          </div>
        </div>
        ${ai.anyone ? `<div class="conv-rule set-row set-row-flush">
            <div class="set-row-main">
              <span class="set-row-title conv-danger-label">${tx("inbox.allowDanger", "允许危险操作")}</span>
              <div class="set-row-ctrl">${docAISwitch("allow_dangerous", escDoc(tx("inbox.allowDanger", "允许危险操作")), ai.allow_dangerous, state.busy, "doc-ai-danger-desc")}</div>
            </div>
            <p class="ext-warn" id="doc-ai-danger-desc">${tx("inbox.dangerDesc", "关时，其他成员唤起的 Agent 不读私人资料、不执行高风险操作。<br>这是模型行为限制。开启后，本会话的任何成员都可以提出此类请求。")}</p>
          </div>` : ""}
        <div class="conv-rule set-row set-row-flush set-row-has-seg">
          <div class="set-row-main">
            <span class="set-row-title">${tx("inbox.routeTo", "交给")}</span>
            <div class="set-row-ctrl">${seg("handler", ai.handler || "agent", [["collie", "Duomu"], ["agent", tx("inbox.dedicatedAgent", "专属 agent")]])}</div>
          </div>
          <small class="set-row-desc">${ai.handler === "collie" ? tx("doc.aiDuomuDesc", "由 Duomu 处理并回复原评论串") : escDoc(ai.worker || tx("inbox.startOnFirst", "第一次唤起时启动"))}</small>
        </div>` : ""}
      ${state.error ? `<p class="ext-warn" role="status">${escDoc(state.error)}</p>` : ""}
    </div>`;
  }

  function docAIStatus(state) {
    return (state.detail.doc?.ai?.threads?.[state.thread] || []).map(({ state: status, reason, text, message_id }) => {
      const [tone, label] = status === "sent" ? ["ok", tx("doc.aiSent", "AI 已回发")] : status === "uncertain" ? ["attn", tx("doc.aiUncertain", "AI 回评待确认")]
        : ["failed", "expired"].includes(status) ? ["bad", tx("doc.aiFailed", "AI 回评失败")] : ["info", tx("doc.aiPending", "AI 回评进行中")];
      const receipt = text && !state.threads.get(state.thread)?.replies?.some((reply) => reply.id === message_id);
      return `<div class="doc-status"><span class="pill ${tone}">${label}</span>${reason ? ` <span>${escDoc(reason)}</span>` : ""}
        ${receipt ? `<details class="doc-context"><summary>${tx("doc.aiViewReply", "查看 AI 答复")}</summary><p>${escDoc(text)}</p></details>` : ""}</div>`;
    }).join("");
  }

  function refreshDocAI(ask) {
    return async (card, state) => {
      if (document.visibilityState !== "visible" || state.aiLoading || state.busy) return;
      state.aiLoading = true;
      try {
        const ai = await ask(state, "ai_status");
        if (!card.isConnected || state.busy || JSON.stringify(ai) === JSON.stringify(state.detail.doc.ai)) return;
        const status = card.querySelector("[data-doc-ai-status]");
        if (status && status._markup === undefined) status._markup = docAIStatus(state);
        const oldPanel = docAISettings(state);
        state.detail.doc.ai = ai;
        card.querySelector(".conv-ai-pill .switch")?.setAttribute("aria-checked", String(!!ai.enabled));
        const panel = docAISettings(state), controls = card.querySelector("[data-doc-ai-settings]");
        if (controls && panel !== oldPanel) controls.innerHTML = panel;
        const html = docAIStatus(state);
        if (status && status._markup !== html) { status.innerHTML = html; status._markup = html; }
      } catch (err) {
        console.debug("document AI status:", err.message);
      } finally {
        state.aiLoading = false;
      }
    };
  }

  const parse = (html) => {
    const template = document.createElement("template");
    template.innerHTML = html;
    return template.content;
  };

  function replaceAround(parent, keep, nextKeep, sides = ["previous", "next"], stops = []) {
    const active = document.activeElement;
    const focusSel = active && !keep.contains(active)
      ? (globalThis.duomuViewState?.captureFocus(parent, ["data-conv-mode", ["data-conv-set", "data-conv-val"], "data-conv-set", "data-conv-cfg", "data-conv-on", "data-conv-danger"]) || "")
      : "";
    let replaced = false;
    for (const side of sides) {
      const sibling = side + "Sibling";
      const old = [], fresh = [];
      for (let n = keep[sibling]; n && !stops.includes(n); n = n[sibling]) old.push(n);
      for (let n = nextKeep[sibling]; n && !stops.includes(n); n = n[sibling]) fresh.push(n);
      if (old.length === fresh.length && old.every((n, i) => n.isEqualNode(fresh[i]))) continue;
      replaced = true;
      old.forEach((n) => n.remove());
      if (side === "previous") fresh.reverse();
      parent.insertBefore(documentFragment(fresh), side === "previous" ? keep : null);
    }
    if (replaced && focusSel) parent.querySelector(focusSel)?.focus({ preventScroll: true });
  }
  function documentFragment(nodes) {
    const fragment = document.createDocumentFragment();
    fragment.append(...nodes);
    return fragment;
  }

  function patchDocumentCard(previous, next) {
    if (previous?.dataset.docCard !== next?.dataset.docCard || !previous?.dataset.docCard) return false;
    const focused = document.activeElement;
    const docAttrs = previous.contains(focused) ? [...focused.attributes].filter((attr) => attr.name.startsWith("data-doc-")) : [];
    const selector = docAttrs.map((attr) => `[${attr.name}="${CSS.escape(attr.value)}"]`).join("");
    const selection = focused instanceof HTMLTextAreaElement ? [focused.selectionStart, focused.selectionEnd] : null;
    const open = previous.querySelector(".doc-context[open]");
    if (open) next.querySelector(".doc-context")?.setAttribute("open", "");
    replaceDocumentCard(previous, next);
    const same = selector && next.querySelector(selector);
    if (same) {
      same.focus({ preventScroll: true });
      if (selection && same instanceof HTMLTextAreaElement) same.setSelectionRange(...selection);
    }
    return true;
  }

  function replaceDocumentCard(previous, next) {
    const threadList = next.querySelector(".doc-threads");
    const threadScroll = previous.querySelector(".doc-threads")?.scrollLeft || 0;
    const docs = window.duomuInboxDocs;
    docs.release(previous);
    previous.replaceWith(next);
    if (threadList) threadList.scrollLeft = threadScroll;
    docs.mount(next);
  }

  function replaceContents(root, next) {
    const docs = window.duomuInboxDocs;
    docs?.release(root.querySelector(".doc-card"));
    root.replaceChildren(next);
    docs?.mount(root.querySelector(".doc-card"));
  }

  function patchList(body, html, keepPosition) {
    const old = body.querySelector(".inbox-split"), detail = old?.querySelector("#inbox-detail");
    const next = parse(html), split = next.querySelector(".inbox-split"), nextDetail = split?.querySelector("#inbox-detail");
    if (!detail || !nextDetail) {
      replaceContents(body, next);
      return false;
    }
    old.className = split.className;
    const list = old.querySelector(".inbox-list"), nextList = split.querySelector(".inbox-list");
    const rows = list?.querySelector("#inbox-rows"), nextRows = nextList?.querySelector("#inbox-rows");
    if (rows && nextRows) {
      const col = list.parentElement, nextCol = nextList.parentElement;
      patchConversationRows(list, rows, nextRows, keepPosition);
      replaceAround(col, list, nextList);
      const channelScroll = keepPosition && old.querySelector(".inbox-chs")?.scrollLeft;
      replaceAround(old, col, nextCol, ["previous"]);
      const channels = channelScroll && old.querySelector(".inbox-chs");
      if (channels && channels.scrollLeft !== channelScroll) channels.scrollLeft = channelScroll;
    } else replaceAround(old, detail, nextDetail);
    replaceAround(body, old, split);
    return true;
  }

  const conversationKey = (row) => row.querySelector("[data-conv]")?.dataset.conv ?? row.dataset?.inboxGap ?? "";

  function conversationAnchor(list, rows, nextKeys) {
    if (!list.scrollTop || !list.clientHeight) return null;
    const top = list.getBoundingClientRect().top;
    const children = Array.from(rows.children);
    let low = 0, high = children.length;
    while (low < high) {
      const mid = (low + high) >>> 1;
      if (children[mid].getBoundingClientRect().bottom > top) high = mid;
      else low = mid + 1;
    }
    // If the first row was filtered out, keep the nearest surviving row. A gap
    // is resized as rows mount beside it, so it marks no place.
    const survives = (row) => !row.dataset?.inboxGap && nextKeys.has(conversationKey(row));
    const anchor = children.slice(low).find(survives) || children.slice(0, low).findLast(survives);
    return anchor ? { key: conversationKey(anchor), offset: anchor.getBoundingClientRect().top - top } : null;
  }

  function patchConversationRows(list, current, next, keepPosition) {
    const existing = new Map(Array.from(current.children, (row) => [conversationKey(row), row]));
    const desired = new Map(Array.from(next.children, (row) => {
      const key = conversationKey(row), old = existing.get(key);
      // A row pushed down by a new one is still the same row.
      if (old) for (const name of ["aria-setsize", "aria-posinset"]) {
        if (row.hasAttribute(name) && old.getAttribute(name) !== row.getAttribute(name)) old.setAttribute(name, row.getAttribute(name));
      }
      if (old?.classList.contains("held")) row.classList.add("held"); // app-inbox-window.js
      return [key, old?.isEqualNode(row) ? old : row];
    }));
    placeConversationRows(list, current, desired, keepPosition);
  }

  function placeConversationRows(list, current, desired, keepPosition) {
    const rows = [...desired.values()];
    if (rows.length !== current.children.length || rows.some((row, i) => row !== current.children[i])) {
      const anchor = keepPosition && conversationAnchor(list, current, desired);
      reconcileRows(current, rows);
      if (anchor) {
        const offset = desired.get(anchor.key).getBoundingClientRect().top - list.getBoundingClientRect().top;
        if (Math.abs(offset - anchor.offset) > 0.5) list.scrollTop += offset - anchor.offset;
      }
    }
    if (!keepPosition && list.scrollTop) list.scrollTop = 0;
  }

  // Move the mounted part of a long list. html has only the rows that were not
  // mounted yet, and the gaps; keys is every row and gap wanted, in order.
  function slideConversationRows(list, current, html, keys) {
    const rows = new Map([...current.children, ...parse(html).children].map((row) => [conversationKey(row), row]));
    const desired = new Map(keys.filter((key) => rows.has(key)).map((key) => [key, rows.get(key)]));
    placeConversationRows(list, current, desired, true);
  }

  function patchConversationSearchRows(current, html) {
    patchConversationRows(current.closest(".inbox-list"), current, parse(html), true);
  }

  function keyedRows(list) {
    let following = "";
    return Array.from(list.children).reverse().map((row) => {
      const id = row.dataset.msgId;
      if (id) following = id;
      const key = id ? "message:" + id : row.className + ":" + following;
      return { row, key, markup: row.outerHTML };
    }).reverse();
  }

  function patchRows(list, next) {
    const existing = new Map(keyedRows(list).map(({ key, row, markup }) => [key, { row, markup: row._inboxMarkup ?? markup }]));
    const rows = keyedRows(next).map(({ key, row, markup }) => {
      const old = existing.get(key);
      if (old?.markup === markup) {
        old.row._inboxMarkup = markup;
        return old.row;
      }
      row._inboxMarkup = markup;
      return row;
    });
    reconcileRows(list, rows);
  }

  function reconcileRows(list, rows) {
    const keep = new Set(rows);
    for (const child of Array.from(list.children)) if (!keep.has(child)) child.remove();
    let nextSibling = list.firstElementChild;
    for (const row of rows) {
      if (row === nextSibling) nextSibling = nextSibling.nextElementSibling;
      else list.insertBefore(row, nextSibling);
    }
  }

  // The box being typed in stays: a new one would drop the caret, the keys that
  // follow and a half-composed word. Everything around it is brought up to date.
  function replaceAroundInput(card, stage, nextStage, input, nextInput) {
    const box = input.closest(".conv-cbox"), nextBox = nextInput.closest(".conv-cbox");
    for (const bound of [".files", 'input[type="file"]', ".attach"]) { // bindFiles holds on to these, and adds file inputs
      const kept = box.querySelectorAll(bound);
      if (kept.length) nextBox.querySelector(bound)?.replaceWith(...kept);
    }
    if (input.value !== nextInput.value) {
      input.value = nextInput.value;
      input.style.height = "";
    }
    let keep = input, nextKeep = nextInput;
    for (;; keep = keep.parentElement, nextKeep = nextKeep.parentElement) {
      for (const { name, value } of nextKeep.attributes) if (keep.getAttribute(name) !== value) keep.setAttribute(name, value);
      if (keep.parentElement === card) break;
      replaceAround(keep.parentElement, keep, nextKeep);
    }
    replaceAround(card, keep, nextKeep, ["previous", "next"], [stage, nextStage]);
    replaceAround(card, stage, nextStage, ["previous"]);
  }

  function patchDetail(detail, html, preserve) {
    const next = parse(html), stage = detail.querySelector(".conv-stage"), nextStage = next.querySelector(".conv-stage");
    const documentCard = detail.querySelector(".doc-card");
    if (preserve && patchDocumentCard(documentCard, next.querySelector(".doc-card"))) return;
    const list = stage?.querySelector(".conv-msgs"), nextList = nextStage?.querySelector(".conv-msgs");
    if (!preserve || !list || !nextList || list.className !== nextList.className ||
        list.getAttribute("aria-label") !== nextList.getAttribute("aria-label")) {
      replaceContents(detail, next);
      return;
    }
    const card = stage.parentElement, nextCard = nextStage.parentElement;
    const prevInput = card.querySelector?.("[data-conv-input], [data-conv-draft-text]");
    const prevSel = prevInput ? {
      attr: prevInput.hasAttribute("data-conv-draft-text") ? "[data-conv-draft-text]" : "[data-conv-input]",
      value: prevInput.value,
      start: prevInput.selectionStart,
      end: prevInput.selectionEnd,
    } : null;
    card.className = nextCard.className;
    patchRows(list, nextList);
    replaceAround(stage, list, nextList);
    const dock = prevInput?.closest(".conv-dock"), nextDock = nextCard.querySelector(".conv-dock");
    const typedIn = prevInput && prevInput === document.activeElement && dock?.dataset.mode === nextDock?.dataset.mode
      && nextDock.querySelector(prevSel.attr);
    if (typedIn) {
      replaceAroundInput(card, stage, nextStage, prevInput, typedIn);
      return;
    }
    replaceAround(card, stage, nextStage);
    if (prevSel && prevSel.start != null) {
      const nextInput = card.querySelector?.(prevSel.attr);
      if (nextInput && nextInput.value === prevSel.value) {
        nextInput.selectionStart = prevSel.start;
        nextInput.selectionEnd = prevSel.end;
      }
    }
  }

  function merge(older, recent) {
    const rows = [...older, ...recent];
    const outboxKey = (m) => m.ref ? "out:" + m.ref : m.id?.startsWith("out:") ? m.id : "";
    const sourceAliases = new Map();
    for (const m of rows) {
      const key = outboxKey(m);
      if (key && m.source_id) sourceAliases.set(m.source_id, key);
    }
    const messages = new Map();
    for (const m of rows) {
      const local = outboxKey(m), native = m.source_id || m.id;
      const key = local || sourceAliases.get(native) || native;
      if (!key) continue;
      const previous = messages.get(key);
      // Keep the source alias when the raw send rolls out of the newest window.
      if (local && previous?.source_id && !m.source_id) messages.set(key, { ...m, source_id: previous.source_id });
      else if (local || !outboxKey(previous || {})) messages.set(key, m);
    }
    return [...messages.values()].sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  }

  function applyReceipts(messages, history) {
    const { peer_reads: peers, group_reads: groups } = history || {};
    if (!peers && !groups) return messages;
    return messages.map((m) => {
      const id = m.source_id || m.id;
      const peer = peers && Object.hasOwn(peers, id) ? peers[id] ?? undefined : m.peer_read;
      const group = groups && Object.hasOwn(groups, id) ? groups[id] ?? undefined : m.group_read;
      if (m.peer_read === peer && m.group_read?.read === group?.read && m.group_read?.unread === group?.unread) return m;
      return { ...m, peer_read: peer, group_read: group };
    });
  }

  function firstUnread(detail, opened) {
    const boundary = detail.conv?.read_source || detail.history?.read;
    if (!boundary) return "";
    const through = detail.conv?.read_through;
    const base = through?.stream === boundary.stream ? Math.max(0, through.badge - boundary.badge) : opened.base || 0;
    if (base > 0 && !through && opened.appUnread !== boundary.last_badge - boundary.badge) return "";
    const badge = boundary.badge + base + 1;
    if (badge > boundary.last_badge) return "";
    const candidates = (detail.msgs || []).filter((m) => {
      const p = m.inbox_position;
      return p?.stream === boundary.stream && p.position > boundary.position && p.badge === badge &&
        (p.badged || (!base && p.position === boundary.position + 1));
    });
    return candidates.length === 1 ? candidates[0].id : "";
  }

  function unreadMention(detail, opened, before) {
    if (!opened.count || opened.mentionVisited || detail.history_unavailable || detail.conv?.ext !== "larkx") return {};
    const messages = detail.msgs || [];
    const start = messages.findIndex((m) => m.id === opened.anchorId);
    const mentions = (m) => m.at_me && !m.mine && m.view?.kind !== "recalled";
    if (start < 0) {
      const boundary = detail.history && (detail.conv.read_source || detail.history.read);
      if (!opened.atMe || !boundary) return { more: false };
      const inStream = (m) => m.inbox_position?.stream === boundary.stream;
      if (!messages.some((m) => inStream(m) && m.inbox_position.position <= boundary.position)) {
        return { more: !!before };
      }
      const through = detail.conv.read_through;
      const hasLocalPosition = through?.stream === boundary.stream;
      if (opened.base && !hasLocalPosition) return { more: false };
      const position = hasLocalPosition ? Math.max(boundary.position, through.position) : boundary.position;
      const first = messages.find((m) => inStream(m) && m.inbox_position.position > position && mentions(m));
      return { id: first?.id, more: false };
    }
    if (!detail.history && !opened.atMe) return {};
    const stream = detail.history && messages[start].inbox_position?.stream;
    const first = messages.slice(start).find((m) => (!stream || m.inbox_position?.stream === stream) &&
      mentions(m) &&
      (stream || !detail.lark?.topic_mode || window.duomuInboxLark.isRoot(m)));
    return { id: first?.id };
  }

  window.duomuInboxHistory = { DETAIL_CACHE_SIZE, DETAIL_TTL_MS, documentDetails, docAIHeader, docAISettings, docAIStatus, refreshDocAI, replaceDocumentCard, patchList, slideConversationRows, patchConversationSearchRows, patchDetail, merge, applyReceipts, firstUnread, unreadMention };
})();
