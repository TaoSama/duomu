// Lark inbox message actions and topic navigation.
(() => {
  const { svg: ico } = window.duomuIcons;
  const R = window.duomuInboxLarkRender;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const { LIKE, rawID, availableMessage, canRecall, summary, emojiCatalog, emojiLabel, emojiIcon, button, isRoot, commentsIn } = R;
  const HOLD_MS = 470;
  const HOLD_SLOP = 10;
  let esc;

  function openForwardDialog(dialog, view, lark) {
    dialog.setAttribute("aria-label", view.forward.type === "topic" ? tx("lark.topicDetailAria", "话题详情") : tx("lark.forwardDetailAria", "合并转发详情"));
    dialog.innerHTML = duomuInboxMessage.forwardView(view, true, lark);
    if (!dialog.open) dialog.showModal();
    dialog.scrollTop = 0;
  }

  function showArchivedForward(view, trigger, row) {
    const dialog = document.createElement("dialog");
    dialog.className = "lark-inbox-menu im-forward-dialog";
    dialog.addEventListener("click", (event) => {
      if (event.target === dialog || event.target.closest("[data-lark-forward-close]")) dialog.close();
    });
    dialog.addEventListener("close", () => {
      dialog.remove();
      trigger.focus({ preventScroll: true });
    }, { once: true });
    dialog.dataset.convId = row.dataset.convId;
    dialog.dataset.msgId = row.dataset.msgId;
    if (row.dataset.kbReaderLinks) dialog.dataset.kbReaderLinks = row.dataset.kbReaderLinks;
    document.body.append(dialog);
    openForwardDialog(dialog, view);
    window.duomuLarkReader?.enhanceInline(dialog);
  }

  function bind(root, hooks) {
    const dialog = document.createElement("dialog");
    dialog.className = "lark-inbox-menu";
    dialog.setAttribute("aria-label", tx("lark.msgActionsAria", "消息操作"));
    document.body.append(dialog);

    let convID = "", target = null, trigger = null, down = null, heldTouch = false, ignoreClick = 0;
    let topic = null, filter = "all", reply = null, publish = false, topicRequest = null;
    let menu = null, menuClosing = null;
    let groupReceipts;
    const pending = new Set();
    // History can restore a forward form only until its submission is settled.
    const forwardForms = new Set();
    const getDetail = () => hooks.detail();
    const isCurrent = () => !!convID && getDetail()?.conv?.id === convID;
    const allMessages = () => [...(topic?.msgs || []), ...(getDetail()?.msgs || [])];
    const getMessage = (id) => id && allMessages().find((m) => m.id === id || rawID(m) === id);
    const rootFor = () => topic && (getMessage(rawID(topic.root)) || topic.root);
    const focusInput = () => root.querySelector("#inbox-detail [data-conv-input]")?.focus({ preventScroll: true });
    const redraw = () => hooks.draw();
    const fixed = (d, rect) => {
      const width = d.offsetWidth, height = d.offsetHeight;
      const x = Math.min(Math.max(8, rect.left), window.innerWidth - width - 8);
      const below = rect.bottom + 7;
      const y = below + height <= window.innerHeight - 8 ? below : Math.max(8, rect.top - height - 7);
      d.style.setProperty("--lark-menu-x", `${x}px`);
      d.style.setProperty("--lark-menu-y", `${y}px`);
    };
    const clearHold = () => {
      if (down) clearTimeout(down.timer);
      down = null;
    };
    const close = () => {
      menu = menuClosing = null;
      if (dialog.open) dialog.close();
      groupReceipts?.close();
    };
    function dismissMenu() {
      if (!dialog.open || menuClosing) return menuClosing;
      const back = hooks.menuBack();
      close();
      menuClosing = back;
      return back;
    }
    function reset(id = "") {
      close();
      clearHold();
      convID = id;
      topic = reply = topicRequest = null;
      filter = "all";
      publish = false;
      ignoreClick = 0;
    }
    function show(kind, el = trigger, snapshot) {
      if (menuClosing || !target || !el || !isCurrent()) return;
      menu = snapshot || { conv: convID, id: target.id, kind, forwardThread: target.forwardThread || "" };
      if (!snapshot) {
        if (kind === "forward") {
          menu.form = crypto.getRandomValues(new Uint32Array(4)).join("-");
          forwardForms.add(menu.form);
        }
        hooks.menuStep(menu, dialog.open);
      }
      const detail = kind === "forward-detail";
      dialog.classList.toggle("im-forward-dialog", detail);
      if (detail) {
        dialog.classList.toggle("forward", false);
        openForwardDialog(dialog, target.view, getDetail().lark);
        trigger = el;
        return;
      }
      const d = getDetail(), emojis = emojiCatalog(d.lark);
      const quick = [...new Set([...(d.lark.recent_emoji || []), ...emojis.keys()])].filter((key) => emojis.has(key)).slice(0, 6);
      const pick = (key) => {
        const label = esc(emojiLabel(emojis.get(key), key));
        return `<button type="button" data-lark-emoji="${esc(key)}" aria-label="${label}" data-tip="${label}" aria-pressed="${!!target.reactions?.some((r) => r.key === key && r.mine)}">${emojiIcon(emojis.get(key), key)}</button>`;
      };
      const closeLabel = esc(tx("common.close", "关闭"));
      const heading = (text) => `<div class="lark-menu-head"><b>${text}</b><button type="button" class="icon-btn" data-lark-menu-close aria-label="${closeLabel}" data-tip="${closeLabel}">${ico("x")}</button></div>`;
      const forwardTitle = target.forwardThread ? tx("lark.forwardTopicTitle", "转发话题") : tx("lark.forwardMsgTitle", "转发消息");
      const recall = kind === "recall";
      dialog.classList.toggle("forward", kind === "forward" || recall);
      dialog.setAttribute("aria-label", kind === "menu" ? tx("lark.msgActionsAria", "消息操作") : kind === "emoji" ? tx("lark.emojiTitle", "表情回应") : recall ? tx("lark.recallTitle", "撤回消息") : forwardTitle);
      if (kind === "menu") {
        const topicHome = d.lark.topic_mode && !topic;
        const actions = [
          ["quote", "message-square-reply", tx("inbox.replyTitle", "回复")],
          ["forward", "forward", tx("lark.forward", "转发")],
          ["create_topic", "file-text", tx("lark.createTopic", "创建话题")],
          ["copy", "copy", tx("common.copy", "复制")],
          ...(target.inbox_position?.proof ? [["read_through", "check-check", tx("lark.readThrough", "读到这里")]] : []),
          ...(canRecall(target) ? [["recall", "undo-2", tx("lark.recall", "撤回")]] : []),
        ].map(([action, icon, text]) => {
          const disabled = (action === "create_topic" && (d.conv.kind !== "group" || d.lark.topic_mode || target.thread_id)) ||
            (action === "quote" && topicHome && !isRoot(target));
          return button(`data-lark-menu-action="${action}"`, icon, text, disabled ? "disabled" : "");
        }).join("");
        const moreLabel = esc(tx("lark.moreEmoji", "更多表情"));
        dialog.innerHTML = `<div class="lark-menu-quick">${quick.map(pick).join("")}
          <button type="button" data-lark-more aria-label="${moreLabel}" data-tip="${moreLabel}">${ico("ellipsis")}</button></div>
          <div class="lark-menu-actions">${actions}</div>`;
      } else if (kind === "emoji") {
        dialog.innerHTML = `${heading(tx("lark.emojiTitle", "表情回应"))}${quick.length ? `<h3>${tx("lark.recentEmoji", "常用表情")}</h3><div class="lark-menu-grid">${quick.map(pick).join("")}</div>` : ""}
          <h3>${tx("lark.allEmoji", "全部表情")}</h3><div class="lark-menu-grid">${[...emojis.keys()].map(pick).join("")}</div>
          ${emojis.size ? "" : `<p class="muted">${tx("lark.emojiUnavail", "暂时无法读取表情")}</p>`}`;
      } else if (recall) {
        const excerpt = [...summary(target)];
        const preview = excerpt.slice(0, 100).join("") + (excerpt.length > 100 ? "…" : "");
        dialog.innerHTML = `${heading(tx("lark.recallTitle", "撤回消息"))}
          <p class="lark-recall-preview"><b>${esc(d.conv.name || d.conv.chat)}</b><br>${esc(preview)}</p>
          <p class="form-error" role="alert" data-lark-recall-error></p>
          <div class="lark-forward-acts"><button type="button" class="btn ghost" data-lark-menu-close>${tx("common.cancel", "取消")}</button>
          <button type="button" class="btn danger" data-lark-recall-confirm>${tx("lark.confirmRecall", "确认撤回")}</button></div>`;
      } else {
        const items = hooks.convs().filter((c) => c.ext === "larkx" && c.kind !== "doc" && c.send_as !== "none");
        dialog.innerHTML = `${heading(forwardTitle)}
          <label for="lark-forward-target">${tx("lark.forwardTo", "转发到")}</label>
          <select id="lark-forward-target" data-lark-forward-target><option value="">${tx("lark.pickChat", "选择飞书会话")}</option>
          ${items.map((c) => `<option value="${esc(c.id)}">${esc(c.name || c.chat)}</option>`).join("")}</select>
          <p class="form-error" role="alert" data-lark-forward-error></p>
          <div class="lark-forward-acts"><button type="button" class="btn ghost" data-lark-menu-close>${tx("common.cancel", "取消")}</button>
          <button type="button" class="btn primary" data-lark-forward-confirm disabled>${tx("lark.confirmForward", "确认转发")}</button></div>`;
      }
      trigger = el;
      if (!dialog.open) dialog.showModal();
      fixed(dialog, el.getBoundingClientRect());
      dialog.querySelector("button:not([disabled])")?.focus({ preventScroll: true });
    }
    const consumedForward = (snapshot) => snapshot?.kind === "forward" && !forwardForms.has(snapshot.form);
    function syncMenu(next) {
      if (!next || next.conv !== convID || !isCurrent() || consumedForward(next)) {
        if (dialog.open || menuClosing) close();
        return;
      }
      if (dialog.open && menu?.id === next.id && menu.kind === next.kind && menu.forwardThread === next.forwardThread && menu.form === next.form) return;
      if (dialog.open || menuClosing) close();
      const msg = getMessage(next.id);
      const row = root.querySelector(`[data-msg-id="${CSS.escape(next.id)}"]`);
      const selector = next.kind === "forward-detail" ? "[data-lark-forward-view]"
        : next.forwardThread ? "[data-lark-topic-forward]" : "[data-lark-message]";
      const el = row?.querySelector(selector);
      if (!availableMessage(msg) || !el || (next.kind === "forward-detail" && !msg.view?.forward) ||
          (next.kind === "recall" && !canRecall(msg))) return;
      target = next.forwardThread ? { ...msg, forwardThread: next.forwardThread } : msg;
      show(next.kind, el, next);
    }
    function openMessage(el) {
      const msg = getMessage(el.closest("[data-msg-id]")?.dataset.msgId);
      if (!availableMessage(msg) || !getDetail()?.lark) return;
      target = msg;
      show("menu", el);
      return dialog.open;
    }
    function openHeldMessage(el) {
      if (!openMessage(el)) return;
      heldTouch = true;
      ignoreClick = performance.now() + 350;
    }
    const topicCardAt = (el) => !el.closest(".lark-topic-acts, .conv-ava, a, button:not(h3 button), input, select, textarea, [contenteditable], [role=button], [role=link]") &&
      el.closest(".lark-topic-feed .lark-topic-card");
    const selectionIn = (el) => { const s = window.getSelection(); return s && !s.isCollapsed && s.containsNode(el, true); };
    const openCard = (card, opener) => openTopic(getMessage(card.dataset.msgId), false, false, opener);
    let topicTap;
    root.addEventListener("click", (e) => {
      const card = topicCardAt(e.target), headingBtn = e.target.closest("button");
      if (!isCurrent() || !card) return;
      if (e.detail && (heldTouch || performance.now() < ignoreClick || topicTap?.moved || (!headingBtn && selectionIn(card)))) {
        e.stopImmediatePropagation();
        return;
      }
      if (!headingBtn) openCard(card);
    });
    function findBubble(e) {
      if (!e.target.closest || !getDetail()?.lark ||
          e.target.closest("a, button:not([data-lark-forward-view]), select, input, textarea, [contenteditable]")) return null;
      const bubble = e.target.closest("[data-lark-message]");
      return bubble && !selectionIn(topicCardAt(e.target) || bubble) ? bubble : null;
    }
    root.addEventListener("contextmenu", (e) => {
      const el = findBubble(e);
      if (!el) return;
      e.preventDefault();
      if (!dialog.open) {
        const isTouch = !!down;
        clearHold();
        if (isTouch) openHeldMessage(el);
        else if (openMessage(el) && e.pointerType === "touch") ignoreClick = performance.now() + 350;
      }
    });
    root.addEventListener("keydown", (e) => {
      if (e.key !== "ContextMenu" && !(e.key === "F10" && e.shiftKey) && e.key !== "Enter") return;
      const el = findBubble(e);
      if (!el || e.target !== el) return;
      e.preventDefault();
      const card = e.key === "Enter" && topicCardAt(el);
      if (card) openCard(card, "body");
      else openMessage(el);
    });
    root.addEventListener("pointerdown", (e) => {
      if (!e.isPrimary) return;
      if (!heldTouch) ignoreClick = 0;
      topicTap = e.pointerType === "touch" && topicCardAt(e.target) ? { x: e.clientX, y: e.clientY } : null;
      if (e.pointerType !== "touch") return;
      const el = findBubble(e);
      if (!el) return;
      clearHold();
      heldTouch = false;
      down = { x: e.clientX, y: e.clientY, timer: setTimeout(() => {
        if (el.isConnected) openHeldMessage(el);
      }, HOLD_MS) };
    }, { passive: true });
    root.addEventListener("pointermove", (e) => {
      if (topicTap && Math.hypot(e.clientX - topicTap.x, e.clientY - topicTap.y) > HOLD_SLOP) topicTap.moved = true;
      if (down && Math.hypot(e.clientX - down.x, e.clientY - down.y) > HOLD_SLOP) clearHold();
    }, { passive: true });
    root.addEventListener("scroll", clearHold, { capture: true, passive: true });
    for (const type of ["pointerup", "pointercancel"]) document.addEventListener(type, clearHold, { passive: true });
    document.addEventListener("touchend", (e) => {
      if (!heldTouch) return;
      e.preventDefault();
      heldTouch = false;
      ignoreClick = performance.now() + 350;
    }, { capture: true, passive: false });
    document.addEventListener("touchcancel", () => { heldTouch = false; }, { capture: true, passive: true });
    dialog.addEventListener("pointerdown", () => { if (!heldTouch) ignoreClick = 0; });
    dialog.addEventListener("click", (e) => {
      if (menuClosing || heldTouch || performance.now() < ignoreClick) { e.preventDefault(); return; }
      if (e.target === dialog) { dismissMenu(); return; }
      const b = e.target.closest("button");
      if (!b || b.disabled) return;
      if (b.hasAttribute("data-lark-menu-close") || b.hasAttribute("data-lark-forward-close")) { dismissMenu(); return; }
      if (b.hasAttribute("data-lark-more")) { show("emoji"); return; }
      if (b.dataset.larkEmoji) { react(b, target, b.dataset.larkEmoji); return; }
      if (b.hasAttribute("data-lark-forward-confirm")) {
        const dest = dialog.querySelector("[data-lark-forward-target]")?.value;
        if (dest) write(b, target, { action: "forward", target: dest, thread_id: target.forwardThread || undefined });
        return;
      }
      if (b.hasAttribute("data-lark-recall-confirm")) {
        const msg = getMessage(target?.id);
        if (canRecall(msg) && rawID(msg) === rawID(target)) {
          write(b, msg, { action: "recall", message_id: rawID(msg) });
        } else {
          dismissMenu();
          hooks.toast(tx("lark.cannotRecall", "这条消息暂不可撤回"), "attn");
        }
        return;
      }
      dispatchMenu(b.dataset.larkMenuAction);
    });
    dialog.addEventListener("cancel", (e) => { e.preventDefault(); dismissMenu(); });
    dialog.addEventListener("change", (e) => {
      if (e.target.hasAttribute("data-lark-forward-target")) {
        dialog.querySelector("[data-lark-forward-confirm]").disabled = !e.target.value;
        dialog.querySelector("[data-lark-forward-error]").textContent = "";
      }
    });
    dialog.addEventListener("close", () => {
      if (dialog.open || !isCurrent()) return;
      redraw();
      if (trigger?.isConnected && document.activeElement === document.body) trigger.focus({ preventScroll: true });
    });
    document.addEventListener("error", (e) => {
      if (e.target.matches?.(".lark-inbox-emoji > img")) e.target.classList.add("failed");
    }, true);
    async function dispatchMenu(action) {
      if (!action || !target || !isCurrent()) return;
      if (action === "forward") { show("forward"); return; }
      if (action === "recall") { if (canRecall(target)) show("recall"); return; }
      const msg = target, id = convID, back = dismissMenu();
      if (action === "copy") {
        const text = duomuInboxMessage.legacyPreview(msg.text) || trigger?.textContent?.trim() || "";
        if (!text) { hooks.toast(tx("lark.nothingToCopy", "没有可以复制的文字"), "attn"); return; }
        const ok = await hooks.copy(text);
        hooks.toast(ok ? tx("common.copied", "已复制") : tx("common.copyFailed", "复制失败"), ok ? "" : "attn");
        return;
      }
      // A reply can push a topic entry. Wait for the menu step to be popped first.
      await back;
      if (convID !== id || !isCurrent()) return;
      if (action === "read_through") await hooks.readThrough(msg);
      else if (action === "quote" && getDetail()?.lark?.topic_mode && !topic) {
        if (isRoot(msg)) await openTopic(msg, true);
      } else {
        reply = { message: msg, mode: action === "quote" && topic ? "comment" : action };
        publish = false;
        hooks.replyMode();
        redraw();
        focusInput();
      }
    }
    const topicLang = () => globalThis.DuomuI18n?.getLang?.() ?? "zh";
    async function refreshTopic(notify = false) {
      if (!topic || !isCurrent()) return;
      const lang = topicLang();
      if (topicRequest?.topic === topic && topicRequest.lang === lang) return topicRequest.promise;
      const query = topic, id = convID;
      const request = { topic: query, lang };
      topicRequest = request;
      const active = () => topicRequest === request && topic === query && isCurrent() && topicLang() === lang;
      request.promise = hooks.action({ id, action: "topic", lang, thread_id: query.root.thread_id, message_id: query.root.id,
        ...(query.commentID && { comment_id: query.commentID }) })
        .then((res) => { if (active()) query.msgs = res.msgs || []; })
        .catch((err) => { if (notify && active()) hooks.toast(err.message, "attn"); })
        .finally(() => { if (topicRequest === request) topicRequest = null; });
      return request.promise;
    }
    async function openTopic(msg, comment, fromHistory = false, opener = comment ? "comment" : "title") {
      if (!msg?.thread_id) return;
      if (topic?.root.thread_id !== msg.thread_id) {
        close();
        topic = { root: msg, msgs: commentsIn(getDetail().msgs || [], msg) };
        reply = null;
        publish = false;
        hooks.topicChanged(msg.thread_id, fromHistory, msg.id, opener);
      }
      if (comment) hooks.replyMode();
      const wanted = topic;
      redraw();
      if (comment) focusInput();
      await refreshTopic(true);
      if (topic !== wanted || !isCurrent()) return;
      redraw();
      if (fromHistory) syncMenu(hooks.menuSnapshot());
      if (comment) focusInput();
    }
    async function openLinkedTopic(rootID, active, target = null, fromHistory = true) {
      if (!isCurrent() || !getDetail().lark || !active()) return false;
      const matches = (m) => isRoot(m) && rawID(m) === rootID;
      const known = getDetail().msgs?.find(matches);
      const id = convID;
      let res, lang;
      do {
        lang = topicLang();
        res = await hooks.action({
          id, action: "topic", lang, message_id: rootID,
          ...(target ? { thread_id: target.thread_id, comment_id: target.message_id } : known && { thread_id: known.thread_id }),
        });
        if (id !== convID || !isCurrent() || !active()) return false;
      } while (lang !== topicLang());
      const msgs = res.msgs || [];
      const found = msgs.find(matches);
      if (!found) return false;
      const changed = topic?.root.thread_id !== found.thread_id;
      topic = { root: found, msgs, commentID: target?.message_id };
      reply = null;
      publish = false;
      if (changed) hooks.topicChanged(found.thread_id, fromHistory, found.id, "title");
      hooks.replyMode();
      redraw();
      syncMenu(hooks.menuSnapshot());
      return true;
    }
    async function write(b, msg, body) {
      if (!msg || !isCurrent()) return;
      const id = convID, key = `${id}:${body.message_id || msg.id}:${body.action}:${body.key || ""}`;
      if (pending.has(key)) return;
      pending.add(key);
      const inMenu = dialog.open && dialog.contains(b);
      const recall = body.action === "recall", forward = body.action === "forward";
      const form = forward ? menu.form : undefined;
      const formOpen = () => dialog.open && (forward ? menu?.form === form : inMenu && dialog.contains(b));
      const formError = inMenu && (recall || forward) ? dialog.querySelector(`[data-lark-${body.action}-error]`) : null;
      if (formError) formError.textContent = "";
      hooks.busy(b);
      let sent = false;
      try {
        await hooks.action({ id, message_id: msg.id, ...body });
        sent = true;
        if (forward) {
          forwardForms.delete(form);
          hooks.toast(tx("lark.forwarded", "已转发"));
        }
        if (convID === id && isCurrent()) {
          if (formOpen()) await dismissMenu();
          if (convID !== id || !isCurrent()) return;
          topicRequest = null;
          await hooks.reload();
        }
      } catch (err) {
        const transportFailure = err instanceof TypeError && err.status == null;
        const uncertain = !sent && (forward || recall) && (err.code === "uncertain" || transportFailure);
        if (uncertain && forward) forwardForms.delete(form);
        if (uncertain && formOpen()) dismissMenu();
        const fallback = recall
          ? tx("lark.recallUncertain", "撤回结果不确定，请到飞书确认")
          : tx("lark.forwardUncertain", "没有收到转发回执，消息可能已经转发，请到飞书确认");
        const message = uncertain && transportFailure ? fallback : err.message;
        if (!sent && !uncertain && formError && dialog.open && dialog.contains(b)) {
          formError.textContent = message;
          if (trigger?.isConnected) fixed(dialog, trigger.getBoundingClientRect());
        } else {
          hooks.toast(message, "attn");
        }
      } finally {
        pending.delete(key);
        hooks.busy(b, false);
      }
    }
    function react(b, msg, key) {
      return write(b, msg, { action: "reaction", key, active: !msg?.reactions?.some((r) => r.key === key && r.mine) });
    }
    function leaveTopic() {
      close();
      clearHold();
      topic = reply = null;
      topicRequest = null;
      hooks.topicChanged("", true);
      redraw();
    }
    function syncTopic(threadID) {
      if (!isCurrent() || threadID === (topic?.root.thread_id || "")) return;
      if (!threadID) { leaveTopic(); return; }
      const m = getDetail().msgs?.find((m) => isRoot(m) && m.thread_id === threadID);
      if (m) openTopic(m, false, true);
      else {
        const target = getDetail().conv.latest_topic;
        const current = topic;
        if (target?.thread_id === threadID) {
          void openLinkedTopic(target.root_id, () => topic === current && history.state?.inboxTopic === threadID, target)
            .catch((err) => hooks.toast(err.message, "attn"));
        }
      }
    }
    function click(b, event) {
      if (!isCurrent()) return false;
      if (Object.hasOwn(b.dataset, "inlineEmoji") && !b.closest(".doc-card")) {
        return window.duomuInboxEmoji.click(b, getDetail().lark, b.closest(".conv-cbox")?.querySelector("[data-conv-input], [data-conv-draft-text]"), event);
      }
      const data = b.dataset;
      const msg = getMessage(b.closest("[data-msg-id]")?.dataset.msgId);
      if (msg?.group_read && Object.hasOwn(data, "larkReaders")) {
        groupReceipts ??= window.duomuInboxGroupReceipts.bind({ ...hooks, esc });
        void groupReceipts.open(b, convID, msg);
      } else if (data.larkFilter) {
        if (filter !== data.larkFilter) {
          hooks.topicScroll(filter, data.larkFilter);
          filter = data.larkFilter;
          redraw();
        }
      } else if (Object.hasOwn(data, "larkBack")) {
        if (!hooks.topicBack(topic?.root.thread_id)) leaveTopic();
      } else if (Object.hasOwn(data, "larkPublish")) {
        publish = true;
        reply = null;
        hooks.replyMode();
        redraw();
        focusInput();
      } else if (Object.hasOwn(data, "larkCancelReply")) {
        reply = null;
        publish = false;
        redraw();
        focusInput();
      } else if (msg && Object.hasOwn(data, "larkOpenTopic")) {
        openTopic(msg, Object.hasOwn(data, "larkComment"));
      } else if (msg?.view?.forward && Object.hasOwn(data, "larkForwardView")) {
        if (!heldTouch && performance.now() >= ignoreClick) {
          target = msg;
          show("forward-detail", b);
        }
      } else if (msg && Object.hasOwn(data, "larkForward")) {
        target = { ...msg, forwardThread: Object.hasOwn(data, "larkTopicForward") ? msg.thread_id : "" };
        show("forward", b);
      } else if (msg && Object.hasOwn(data, "larkSubscribe")) {
        write(b, msg, { action: "subscribe", thread_id: msg.thread_id, active: !msg.subscribed });
      } else if (msg && Object.hasOwn(data, "larkLike")) {
        react(b, msg, LIKE);
      } else if (msg && data.larkReaction) {
        react(b, msg, data.larkReaction);
      } else return false;
      return true;
    }
    function sendOpts() {
      if (!isCurrent()) return null;
      if (reply) return { reply_to: reply.message.id, reply_mode: reply.mode };
      if (topic) return { reply_to: topic.root.id, reply_mode: "comment" };
      return getDetail()?.lark?.topic_mode ? { reply_mode: "publish" } : null;
    }
    function sent(opts) {
      if (!opts || !isCurrent()) return;
      if (reply?.message.id === opts.reply_to) reply = null;
      if (opts.reply_mode === "publish") publish = false;
      topicRequest = null;
    }
    const opts = () => isCurrent() ? { topicRoot: rootFor(), topicMsgs: topic?.msgs, topicFilter: filter, larkReply: reply, larkPublish: publish } : {};
    return { reset, close, refreshTopic, click, sendOpts, sent, opts, syncTopic, syncMenu, consumedForward, openLinkedTopic, interacting: () => dialog.open || !!root.querySelector(".inline-emoji-picker:popover-open") || !!down || groupReceipts?.interacting() };
  }

  window.duomuInboxLark = {
    showArchivedForward,
    init: (escape) => { esc = escape; R.init(escape); },
    bind,
    reactionRenderer: R.reactionRenderer, messageAttrs: R.messageAttrs, openButton: R.openButton,
    isRoot: R.isRoot, isComment: R.isComment, commentSummaries: R.commentSummaries, topicFeed: R.topicFeed, topicDetail: R.topicDetail, messageIndex: R.messageIndex,
    messageQuote: R.messageQuote, messageReceipt: R.messageReceipt, quoteHTML: R.quoteHTML,
    title: R.title, subscribeButton: R.subscribeButton,
  };
})();
