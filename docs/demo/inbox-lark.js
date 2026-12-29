// Lark inbox message actions and topic navigation.
(() => {
  const { svg: ico } = window.duomuIcons;
  const R = window.duomuInboxLarkRender;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const { LIKE, rawID, availableMessage, canRecall, canUrgent, summary, emojiCatalog, emojiLabel, emojiIcon, button, isRoot, commentsIn } = R;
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
    let topic = null, filter = "all", reply = null, publish = false, topicRequest = null, replyRequest = null;
    let menu = null, menuClosing = null, urgentState = null, urgentReqSeq = 0;
    let groupReceipts;
    const pending = new Set();
    // History can restore a forward/urgent form only until its submission is settled.
    const forwardForms = new Set();
    const urgentForms = new Set();
    const URGENT_USERS_MAX = 200;
    const urgentAvailable = (m, ch, targets) => ch === "app" ? true : (!targets?.restrictions_unknown && m?.sms_phone !== false);
    const urgentReadState = (m, targets) => {
      if (typeof m?.unread === "boolean") return m.unread ? "unread" : "read";
      if (targets?.read_state_known) {
        if (targets.read_ids?.includes(m?.id)) return "read";
        if (targets.unread_ids?.includes(m?.id)) return "unread";
      }
      return "unknown";
    };
    const urgentPeer = (targets) => targets?.peer || targets?.members?.[0] || null;
    const urgentSubmitText = (ch, isGroup) => {
      if (!isGroup) {
        return ch === "sms" ? tx("lark.urgentSendSms", "发送短信加急")
          : ch === "phone" ? tx("lark.urgentSendPhone", "发送电话加急")
          : tx("lark.urgentConfirm", "确认加急");
      }
      return ch === "sms" ? tx("lark.urgentSendSms", "发送短信加急")
        : ch === "phone" ? tx("lark.urgentSendPhone", "发送电话加急")
        : tx("lark.urgentSend", "发送加急");
    };
    const getDetail = () => hooks.detail();
    const isCurrent = () => !!convID && getDetail()?.conv?.id === convID;
    const allMessages = () => [...(topic?.msgs || []), ...(getDetail()?.msgs || [])];
    const getMessage = (id) => id && allMessages().find((m) => m.id === id || rawID(m) === id);
    const rootFor = () => topic && (getMessage(rawID(topic.root)) || topic.root);
    const replyFor = () => {
      if (!reply) return null;
      const fresh = getMessage(rawID(reply.message));
      return fresh ? { ...reply, message: fresh } : reply;
    };
    const focusInput = () => root.querySelector("#inbox-detail [data-conv-draft-text], #inbox-detail [data-conv-input]")?.focus({ preventScroll: true });
    const redraw = () => hooks.draw();
    const syncEmojiFade = () => {
      const scroller = dialog.querySelector?.(".lark-emoji-all");
      const wrap = scroller?.parentElement;
      if (!scroller || !wrap) return;
      const more = scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop > 2;
      wrap.dataset.moreBottom = more ? "true" : "false";
    };
    const repositionDialog = () => {
      if (!dialog.open || !trigger?.isConnected || menu?.kind === "forward-detail" || menu?.kind === "urgent") return;
      fixed(dialog, trigger.getBoundingClientRect());
      if (menu?.kind === "emoji") syncEmojiFade();
    };
    window.addEventListener?.("resize", repositionDialog);
    window.visualViewport?.addEventListener?.("resize", repositionDialog);
    const fixed = (d, rect) => {
      const vv = window.visualViewport;
      const cssVH = Number.parseFloat(document.documentElement?.style?.getPropertyValue?.("--vh"));
      const cssVTop = Number.parseFloat(document.documentElement?.style?.getPropertyValue?.("--vtop"));
      const vx = vv?.offsetLeft || 0;
      const vy = vv?.offsetTop || (Number.isFinite(cssVTop) && cssVTop >= 0 ? cssVTop : 0);
      const vw = vv?.width || window.innerWidth;
      let vh = vv?.height || window.innerHeight;
      if (Number.isFinite(cssVH) && cssVH > 0) vh = Math.min(vh, cssVH);
      const width = d.offsetWidth || 0, height = d.offsetHeight || 0;
      const x = Math.max(vx + 8, Math.min(rect.left, vx + vw - width - 8));
      const below = rect.bottom + 7;
      const desiredY = below + height <= vy + vh - 8 ? below : rect.top - height - 7;
      const y = Math.max(vy + 8, Math.min(desiredY, vy + vh - height - 8));
      d.style.setProperty("--lark-menu-x", `${x}px`);
      d.style.setProperty("--lark-menu-y", `${y}px`);
    };
    const clearHold = () => {
      if (down) clearTimeout(down.timer);
      down = null;
    };
    const close = () => {
      menu = menuClosing = urgentState = null;
      urgentReqSeq++;
      heldTouch = false;
      dialog.classList.toggle("lark-urgent-dialog", false);
      dialog.classList.toggle("lark-emoji-dialog", false);
      dialog.classList.toggle("dm", false);
      if (dialog.dataset) {
        delete dialog.dataset.convId;
        delete dialog.dataset.msgId;
      }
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
      globalThis.duomuInboxMention?.close?.();
      convID = id;
      topic = reply = topicRequest = replyRequest = null;
      filter = "all";
      publish = false;
      ignoreClick = 0;
    }
    function urgentRowHTML(m, ch, selected, targets) {
      const avail = urgentAvailable(m, ch, targets);
      const checked = avail && selected.has(m.id);
      const rs = urgentReadState(m, targets);
      const ava = `<span class="conv-ava u-ava" style="--avatar-bg:${R.avatarColor(m.id)}" aria-hidden="true">${esc((m.name || "?").slice(0, 1))}${m.avatar ? `<img class="inbox-pic" src="${esc(m.avatar)}" alt="" loading="lazy" decoding="async">` : ""}</span>`;
      const badges = [];
      if (!avail) {
        badges.push(`<span class="u-badge unavail">${esc(ch === "phone" ? tx("lark.urgentNoPhone", "不支持电话") : tx("lark.urgentNoSms", "不支持短信"))}</span>`);
      } else {
        if (m.mentioned) badges.push(`<span class="u-badge at">@</span>`);
        if (rs === "unread") badges.push(`<span class="u-badge unread">${esc(tx("lark.unread", "未读"))}</span>`);
        else if (rs === "read") badges.push(`<span class="u-badge read">${esc(tx("lark.read", "已读"))}</span>`);
      }
      return `<label class="urgent-row${checked ? " checked" : ""}${avail ? "" : " disabled"}" data-urgent-row="${esc(m.id)}">
        <input type="checkbox" data-urgent-uid="${esc(m.id)}" ${checked ? "checked" : ""} ${avail ? "" : "disabled"}>
        ${ava}<span class="u-name" title="${esc(m.name)}">${esc(m.name)}</span>
        <span class="u-badges">${badges.join("")}</span></label>`;
    }
    function renderUrgentBody() {
      if (!urgentState || menu?.kind !== "urgent") return;
      const st = urgentState, ch = st.channel, targets = st.targets;
      const warnEl = dialog.querySelector("[data-urgent-warn]");
      if (warnEl) {
        const warnText = ch !== "app" && targets?.restrictions_unknown
          ? tx("lark.urgentRestrictionsUnknown", "暂时无法核验短信/电话加急限制，请改用应用内加急或稍后重试。")
          : ch === "sms" ? tx("lark.urgentSmsWarn", "将发送手机短信强提醒，消耗企业加急额度。")
          : ch === "phone" ? tx("lark.urgentPhoneWarn", "将外呼接收人手机电话，消耗企业加急额度。") : "";
        warnEl.hidden = !warnText;
        warnEl.innerHTML = warnText ? `${ico("triangle-alert")}<span>${esc(warnText)}</span>` : "";
      }
      const listEl = dialog.querySelector("[data-urgent-list]");
      const quickEl = dialog.querySelector("[data-urgent-quick]");
      if (!listEl) return;
      if (st.loading) {
        if (quickEl) { quickEl.hidden = true; quickEl.innerHTML = ""; }
        listEl.innerHTML = `<p class="lark-urgent-empty">${esc(tx("lark.urgentLoading", "正在读取成员…"))}</p>`;
        return;
      }
      if (st.error) {
        if (quickEl) { quickEl.hidden = true; quickEl.innerHTML = ""; }
        listEl.innerHTML = `<p class="lark-urgent-empty">${esc(st.error)}</p>`;
        return;
      }
      const members = targets?.members || [];
      if (!st.isGroup) {
        if (quickEl) { quickEl.hidden = true; quickEl.innerHTML = ""; }
        const peer = urgentPeer(targets);
        if (!peer) {
          listEl.innerHTML = `<p class="lark-urgent-empty">${esc(tx("lark.urgentEmpty", "没有匹配的群成员"))}</p>`;
          return;
        }
        const avail = urgentAvailable(peer, ch, targets);
        const rs = urgentReadState(peer, targets);
        const ava = `<span class="conv-ava u-ava" style="--avatar-bg:${R.avatarColor(peer.id)}" aria-hidden="true">${esc((peer.name || "?").slice(0, 1))}${peer.avatar ? `<img class="inbox-pic" src="${esc(peer.avatar)}" alt="" loading="lazy" decoding="async">` : ""}</span>`;
        const badge = !avail
          ? `<span class="u-badge unavail">${esc(ch === "phone" ? tx("lark.urgentNoPhone", "不支持电话") : tx("lark.urgentNoSms", "不支持短信"))}</span>`
          : rs === "unread"
            ? `<span class="u-badge unread">${esc(tx("lark.unread", "未读"))}</span>`
            : rs === "read"
              ? `<span class="u-badge read">${esc(tx("lark.read", "已读"))}</span>`
              : "";
        listEl.innerHTML = `<div class="urgent-dm-peer${avail ? "" : " disabled"}">${ava}<span class="u-name" title="${esc(peer.name)}">${esc(peer.name)}</span>${badge ? `<span class="u-badges">${badge}</span>` : ""}</div>`;
        return;
      }
      const readKnown = targets?.read_state_known === true;
      if (quickEl) {
        const atSelectable = members.filter((m) => m.mentioned && urgentAvailable(m, ch, targets));
        const unreadSelectable = readKnown ? members.filter((m) => urgentReadState(m, targets) === "unread" && urgentAvailable(m, ch, targets)) : [];
        const btns = [];
        if (atSelectable.length) {
          btns.push(`<button type="button" class="conv-chip-btn" data-urgent-quick-at aria-pressed="false">${esc(tx("lark.urgentQuickAt", "被 @ 的人 ({n})", { n: atSelectable.length }))}</button>`);
        }
        if (readKnown) {
          if (unreadSelectable.length) {
            btns.push(`<button type="button" class="conv-chip-btn" data-urgent-quick-unread aria-pressed="false">${esc(tx("lark.urgentQuickUnread", "全选未读 ({n})", { n: unreadSelectable.length }))}</button>`);
          }
        } else {
          btns.push(`<button type="button" class="conv-chip-btn" data-urgent-quick-unread disabled>${esc(tx("lark.urgentQuickUnreadUnknown", "未读状态未知"))}</button>`);
        }
        quickEl.hidden = !btns.length;
        quickEl.innerHTML = btns.join("");
      }
      const q = st.query.trim().toLowerCase();
      const filtered = q ? members.filter((m) => `${m.name || ""} ${m.nickname || ""} ${m.pinyin || ""} ${m.id || ""}`.toLowerCase().includes(q)) : members;
      if (!filtered.length) {
        listEl.innerHTML = `<p class="lark-urgent-empty">${esc(tx("lark.urgentEmpty", "没有匹配的群成员"))}</p>`;
        return;
      }
      const atGroup = filtered.filter((m) => m.mentioned);
      const unreadOther = readKnown ? filtered.filter((m) => !m.mentioned && urgentReadState(m, targets) === "unread") : [];
      const unknownOther = filtered.filter((m) => !m.mentioned && urgentReadState(m, targets) === "unknown");
      const readOther = filtered.filter((m) => !m.mentioned && urgentReadState(m, targets) === "read");
      const parts = [];
      if (atGroup.length) {
        parts.push(`<div class="urgent-sec-title">${esc(tx("lark.urgentGroupAt", "消息中被 @"))}</div>`);
        parts.push(atGroup.map((m) => urgentRowHTML(m, ch, st.selected, targets)).join(""));
      }
      if (unreadOther.length) {
        parts.push(`<div class="urgent-sec-title">${esc(tx("lark.urgentGroupUnread", "其他未读"))}</div>`);
        parts.push(unreadOther.map((m) => urgentRowHTML(m, ch, st.selected, targets)).join(""));
      }
      if (unknownOther.length) {
        parts.push(`<div class="urgent-sec-title">${esc(tx("lark.urgentGroupOthers", "其他成员"))}</div>`);
        parts.push(unknownOther.map((m) => urgentRowHTML(m, ch, st.selected, targets)).join(""));
      }
      if (readOther.length) {
        const openAttr = st.readOpen || !!q ? " open" : "";
        parts.push(`<details class="urgent-read-group"${openAttr}><summary class="lark-urgent-read-summary">${ico("chevron-right")}<span>${esc(tx("lark.urgentGroupRead", "已读成员 ({n})", { n: readOther.length }))}</span></summary><div class="urgent-read-rows">${readOther.map((m) => urgentRowHTML(m, ch, st.selected, targets)).join("")}</div></details>`);
      }
      listEl.innerHTML = parts.join("");
    }
    // Sync checkboxes, quick toggles, count and submit in-place without rebuilding DOM (preserves keyboard focus).
    function syncUrgentSelectionUI() {
      if (!urgentState || menu?.kind !== "urgent") return;
      const st = urgentState, ch = st.channel, targets = st.targets;
      const members = targets?.members || [];
      for (const btn of (dialog.querySelectorAll?.("[data-urgent-type]") || [])) {
        const on = btn.dataset.urgentType === ch;
        btn.classList.toggle("on", on);
        btn.setAttribute("aria-checked", String(on));
      }
      for (const cb of (dialog.querySelectorAll?.("input[data-urgent-uid]") || [])) {
        const uid = cb.dataset.urgentUid;
        const checked = !cb.disabled && st.selected.has(uid);
        if (cb.checked !== checked) cb.checked = checked;
        cb.closest(".urgent-row")?.classList.toggle("checked", checked);
      }
      const atBtn = dialog.querySelector("[data-urgent-quick-at]");
      if (atBtn) {
        const atIds = members.filter((m) => m.mentioned && urgentAvailable(m, ch, targets)).map((m) => m.id);
        const allAt = atIds.length > 0 && atIds.every((id) => st.selected.has(id));
        atBtn.classList.toggle("on", allAt);
        atBtn.setAttribute("aria-pressed", String(allAt));
      }
      const unreadBtn = dialog.querySelector("[data-urgent-quick-unread]");
      if (unreadBtn && !unreadBtn.disabled) {
        const unreadIds = members.filter((m) => urgentReadState(m, targets) === "unread" && urgentAvailable(m, ch, targets)).map((m) => m.id);
        const allUnread = unreadIds.length > 0 && unreadIds.every((id) => st.selected.has(id));
        unreadBtn.classList.toggle("on", allUnread);
        unreadBtn.setAttribute("aria-pressed", String(allUnread));
      }
      const countEl = dialog.querySelector("[data-urgent-count]");
      if (countEl) {
        countEl.textContent = !st.isGroup ? ""
          : st.selected.size >= URGENT_USERS_MAX
            ? tx("lark.urgentSelectedMax", "已选 {n} / {max} 人", { n: st.selected.size, max: URGENT_USERS_MAX })
            : tx("lark.urgentSelectedCount", "已选 {n} 人", { n: st.selected.size });
      }
      const submitBtn = dialog.querySelector("[data-lark-urgent-confirm]");
      if (submitBtn) {
        submitBtn.disabled = st.loading || !!st.error || st.selected.size === 0 || st.selected.size > URGENT_USERS_MAX;
        submitBtn.textContent = urgentSubmitText(ch, st.isGroup);
      }
    }
    function mountUrgentDialog() {
      if (!urgentState || !target) return;
      const st = urgentState;
      const closeLabel = esc(tx("common.close", "关闭"));
      const clearLabel = esc(tx("common.clear", "清空"));
      const excerpt = [...summary(target)];
      const preview = excerpt.slice(0, 80).join("") + (excerpt.length > 80 ? "…" : "");
      const types = [
        ["app", "bell", tx("lark.urgentApp", "应用内")],
        ["sms", "message-square-text", tx("lark.urgentSms", "短信")],
        ["phone", "phone", tx("lark.urgentPhone", "电话")],
      ].map(([v, icon, text]) => `<button type="button" role="radio" data-urgent-type="${v}" class="${st.channel === v ? "on" : ""}" aria-checked="${st.channel === v}">${ico(icon)}<span>${esc(text)}</span></button>`).join("");
      dialog.setAttribute("aria-label", st.isGroup ? tx("lark.urgentPickAria", "选择加急对象") : tx("lark.urgentTitle", "消息加急"));
      dialog.innerHTML = `<div class="lark-menu-head"><b>${esc(tx("lark.urgentTitle", "消息加急"))}</b><button type="button" class="icon-btn" data-lark-menu-close aria-label="${closeLabel}" data-tip="${closeLabel}">${ico("x")}</button></div>
        <div class="lark-urgent-body">
          ${preview ? `<p class="lark-urgent-preview" title="${esc(preview)}">${esc(preview)}</p>` : ""}
          <div class="seg lark-urgent-type" role="radiogroup" aria-label="${esc(tx("lark.urgentTypeAria", "加急方式"))}">${types}</div>
          <div class="lark-urgent-warn" data-urgent-warn hidden></div>
          ${st.isGroup ? `<div class="input-group lark-urgent-search"><span class="ico-lead" aria-hidden="true">${ico("search")}</span><input type="search" data-urgent-search value="${esc(st.query)}" aria-label="${esc(tx("lark.urgentSearchAria", "搜索群成员（姓名、拼音或群昵称）"))}" placeholder="${esc(tx("lark.urgentSearchPh", "搜索群成员（姓名 / 拼音）…"))}" autocomplete="off"><button type="button" class="icon-btn" data-urgent-search-clear aria-label="${clearLabel}"${st.query ? "" : " hidden"}>${ico("x")}</button></div>
            <div class="lark-urgent-quick" data-urgent-quick hidden></div>` : ""}
          <div class="lark-urgent-list" data-urgent-list></div>
          <p class="form-error" role="alert" data-lark-urgent-error></p>
        </div>
        <div class="lark-forward-acts lark-urgent-foot">
          ${st.isGroup ? `<span class="lark-urgent-count" data-urgent-count></span>` : ""}
          <button type="button" class="btn ghost" data-lark-menu-close>${esc(tx("common.cancel", "取消"))}</button>
          <button type="button" class="btn primary" data-lark-urgent-confirm disabled>${esc(urgentSubmitText(st.channel, st.isGroup))}</button>
        </div>`;
      renderUrgentBody();
      syncUrgentSelectionUI();
    }
    async function loadUrgentTargets(st) {
      const seq = ++urgentReqSeq;
      try {
        const res = await hooks.action({ id: st.convID, action: "urgent_targets", message_id: rawID(target) });
        if (urgentState !== st || urgentReqSeq !== seq || !isCurrent()) return;
        const targets = res?.urgent_targets || { kind: st.isGroup ? "group" : "dm", members: [] };
        st.targets = targets;
        st.isGroup = targets.kind === "group";
        dialog.classList.toggle("dm", !st.isGroup);
        st.loading = false;
        st.error = "";
        st.selected.clear();
        const members = targets.members || [];
        if (st.isGroup) {
          if (targets.read_state_known === true) {
            for (const m of members) {
              if (st.selected.size >= URGENT_USERS_MAX) break;
              if (m.mentioned && urgentReadState(m, targets) === "unread" && urgentAvailable(m, st.channel, targets)) {
                st.selected.add(m.id);
              }
            }
          }
        } else {
          const peer = urgentPeer(targets);
          if (peer && urgentAvailable(peer, st.channel, targets)) st.selected.add(peer.id);
        }
        renderUrgentBody();
        syncUrgentSelectionUI();
      } catch (err) {
        if (urgentState !== st || urgentReqSeq !== seq || !isCurrent()) return;
        st.loading = false;
        st.error = err?.message || tx("lark.urgentLoadFail", "暂时无法读取加急成员列表");
        renderUrgentBody();
        syncUrgentSelectionUI();
      }
    }
    function show(kind, el = trigger, snapshot) {
      if (menuClosing || !target || !el || !isCurrent()) return;
      menu = snapshot || { conv: convID, id: target.id, kind, forwardThread: target.forwardThread || "" };
      if (!snapshot) {
        if (kind === "forward") {
          menu.form = crypto.getRandomValues(new Uint32Array(4)).join("-");
          forwardForms.add(menu.form);
        } else if (kind === "urgent") {
          menu.form = crypto.getRandomValues(new Uint32Array(4)).join("-");
          urgentForms.add(menu.form);
        }
        hooks.menuStep(menu, dialog.open);
      }
      const detail = kind === "forward-detail";
      dialog.classList.toggle("im-forward-dialog", detail);
      if (detail) {
        dialog.classList.toggle("forward", false);
        dialog.classList.toggle("lark-urgent-dialog", false);
        dialog.classList.toggle("lark-emoji-dialog", false);
        dialog.classList.toggle("dm", false);
        if (dialog.dataset) {
          dialog.dataset.convId = convID;
          dialog.dataset.msgId = target.id;
        }
        openForwardDialog(dialog, target.view, getDetail().lark);
        window.duomuLarkReader?.enhanceInline?.(dialog);
        trigger = el;
        return;
      }
      if (dialog.dataset) {
        delete dialog.dataset.convId;
        delete dialog.dataset.msgId;
      }
      const d = getDetail();
      if (kind === "urgent") {
        const isGroup = d.conv.kind === "group";
        dialog.classList.toggle("forward", true);
        dialog.classList.toggle("lark-urgent-dialog", true);
        dialog.classList.toggle("lark-emoji-dialog", false);
        dialog.classList.toggle("dm", !isGroup);
        urgentState = {
          convID, msgID: target.id, form: menu.form, isGroup,
          channel: "app", query: "", loading: true, error: "",
          targets: null, selected: new Set(), readOpen: false,
        };
        mountUrgentDialog();
        trigger = el;
        if (!dialog.open) dialog.showModal();
        dialog.querySelector(".lark-urgent-type button.on")?.focus({ preventScroll: true });
        void loadUrgentTargets(urgentState);
        return;
      }
      urgentState = null;
      urgentReqSeq++;
      dialog.classList.toggle("lark-urgent-dialog", false);
      dialog.classList.toggle("lark-emoji-dialog", kind === "emoji");
      dialog.classList.toggle("dm", false);
      const emojis = emojiCatalog(d.lark);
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
          ...(canUrgent(target) ? [["urgent", "zap", tx("lark.urgent", "加急")]] : []),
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
        const allGrid = emojis.size
          ? `<div class="lark-emoji-all-wrap"><div class="lark-emoji-all"><div class="lark-menu-grid">${[...emojis.keys()].map(pick).join("")}</div></div></div>`
          : `<p class="muted">${tx("lark.emojiUnavail", "暂时无法读取表情")}</p>`;
        dialog.innerHTML = `${heading(tx("lark.emojiTitle", "表情回应"))}${quick.length ? `<h3>${tx("lark.recentEmoji", "常用表情")}</h3><div class="lark-menu-grid lark-emoji-recent">${quick.map(pick).join("")}</div>` : ""}
          <h3>${tx("lark.allEmoji", "全部表情")}</h3>${allGrid}`;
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
      if (kind === "emoji") {
        dialog.querySelector?.(".lark-emoji-all")?.addEventListener?.("scroll", syncEmojiFade, { passive: true });
        syncEmojiFade();
      }
      dialog.querySelector("button:not([disabled])")?.focus({ preventScroll: true });
    }
    const consumedForward = (snapshot) => (snapshot?.kind === "forward" && !forwardForms.has(snapshot.form)) ||
      (snapshot?.kind === "urgent" && !urgentForms.has(snapshot.form));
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
          (next.kind === "recall" && !canRecall(msg)) ||
          (next.kind === "urgent" && !canUrgent(msg))) return;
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
    // Any fresh pointerdown inside the already-open dialog is a new gesture, never the releasing long-press finger.
    dialog.addEventListener("pointerdown", () => { heldTouch = false; ignoreClick = 0; });
    dialog.addEventListener("input", (e) => {
      if (!urgentState || !e.target.hasAttribute("data-urgent-search")) return;
      urgentState.query = e.target.value;
      const clr = dialog.querySelector("[data-urgent-search-clear]");
      if (clr) clr.hidden = !urgentState.query;
      renderUrgentBody();
      syncUrgentSelectionUI();
    });
    dialog.addEventListener("toggle", (e) => {
      if (urgentState && e.target.matches?.("details.urgent-read-group")) {
        urgentState.readOpen = e.target.open;
      }
    }, true);
    dialog.addEventListener("click", (e) => {
      if (menuClosing || heldTouch || performance.now() < ignoreClick) { e.preventDefault(); return; }
      if (e.target === dialog) { dismissMenu(); return; }
      const b = e.target.closest("button");
      if (!b || b.disabled) return;
      if (b.hasAttribute("data-lark-menu-close") || b.hasAttribute("data-lark-forward-close")) { dismissMenu(); return; }
      if (b.hasAttribute("data-lark-more")) { show("emoji"); return; }
      if (b.dataset.larkEmoji) { react(b, target, b.dataset.larkEmoji); return; }
      if (b.dataset.urgentType && urgentState) {
        const nextCh = b.dataset.urgentType;
        if (urgentState.channel !== nextCh) {
          urgentState.channel = nextCh;
          const members = urgentState.targets?.members || [];
          const byId = new Map(members.map((m) => [m.id, m]));
          for (const uid of [...urgentState.selected]) {
            if (!urgentAvailable(byId.get(uid), nextCh, urgentState.targets)) urgentState.selected.delete(uid);
          }
          if (!urgentState.isGroup) {
            const peer = urgentPeer(urgentState.targets);
            if (peer && urgentAvailable(peer, nextCh, urgentState.targets)) urgentState.selected.add(peer.id);
            else urgentState.selected.clear();
          }
          const errEl = dialog.querySelector("[data-lark-urgent-error]");
          if (errEl) errEl.textContent = "";
          renderUrgentBody();
          syncUrgentSelectionUI();
        }
        return;
      }
      if (b.hasAttribute("data-urgent-search-clear") && urgentState) {
        const inp = dialog.querySelector("[data-urgent-search]");
        urgentState.query = "";
        if (inp) { inp.value = ""; inp.focus({ preventScroll: true }); }
        b.hidden = true;
        renderUrgentBody();
        syncUrgentSelectionUI();
        return;
      }
      if (b.hasAttribute("data-urgent-quick-at") && urgentState) {
        const ids = (urgentState.targets?.members || [])
          .filter((m) => m.mentioned && urgentAvailable(m, urgentState.channel, urgentState.targets)).map((m) => m.id);
        const allOn = ids.length > 0 && ids.every((id) => urgentState.selected.has(id));
        let capped = false;
        for (const id of ids) {
          if (allOn) urgentState.selected.delete(id);
          else if (!urgentState.selected.has(id)) {
            if (urgentState.selected.size >= URGENT_USERS_MAX) { capped = true; break; }
            urgentState.selected.add(id);
          }
        }
        const errEl = dialog.querySelector("[data-lark-urgent-error]");
        if (errEl) errEl.textContent = capped ? tx("lark.urgentMaxCapped", "单次加急最多选择 {max} 人，已为你选中前 {max} 人", { max: URGENT_USERS_MAX }) : "";
        syncUrgentSelectionUI();
        return;
      }
      if (b.hasAttribute("data-urgent-quick-unread") && urgentState) {
        if (urgentState.targets?.read_state_known !== true) return;
        const ids = (urgentState.targets?.members || [])
          .filter((m) => urgentReadState(m, urgentState.targets) === "unread" && urgentAvailable(m, urgentState.channel, urgentState.targets)).map((m) => m.id);
        const allOn = ids.length > 0 && ids.every((id) => urgentState.selected.has(id));
        let capped = false;
        for (const id of ids) {
          if (allOn) urgentState.selected.delete(id);
          else if (!urgentState.selected.has(id)) {
            if (urgentState.selected.size >= URGENT_USERS_MAX) { capped = true; break; }
            urgentState.selected.add(id);
          }
        }
        const errEl = dialog.querySelector("[data-lark-urgent-error]");
        if (errEl) errEl.textContent = capped ? tx("lark.urgentMaxCapped", "单次加急最多选择 {max} 人，已为你选中前 {max} 人", { max: URGENT_USERS_MAX }) : "";
        syncUrgentSelectionUI();
        return;
      }
      if (b.hasAttribute("data-lark-urgent-confirm") && urgentState) {
        const msg = getMessage(target?.id);
        const ids = [...urgentState.selected];
        if (canUrgent(msg) && rawID(msg) === rawID(target) && ids.length) {
          write(b, msg, { action: "urgent", message_id: rawID(msg), urgent_type: urgentState.channel, user_ids: ids });
        }
        return;
      }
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
      } else if (e.target.hasAttribute("data-urgent-uid") && urgentState) {
        const uid = e.target.dataset.urgentUid;
        const errEl = dialog.querySelector("[data-lark-urgent-error]");
        if (e.target.checked) {
          if (!urgentState.selected.has(uid) && urgentState.selected.size >= URGENT_USERS_MAX) {
            e.target.checked = false;
            if (errEl) errEl.textContent = tx("lark.urgentMaxLimit", "单次加急最多选择 {max} 人", { max: URGENT_USERS_MAX });
            syncUrgentSelectionUI();
            return;
          }
          urgentState.selected.add(uid);
        } else {
          urgentState.selected.delete(uid);
        }
        if (errEl) errEl.textContent = "";
        syncUrgentSelectionUI();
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
    globalThis.DuomuI18n?.onChange?.(() => {
      if (!dialog.isConnected || !dialog.open || !menu || !isCurrent()) return;
      if (menu.kind === "urgent" && urgentState) {
        const focused = document.activeElement;
        const focusSearch = focused?.hasAttribute?.("data-urgent-search");
        const selStart = focusSearch ? focused.selectionStart : null;
        mountUrgentDialog();
        if (focusSearch) {
          const inp = dialog.querySelector("[data-urgent-search]");
          if (inp) { inp.focus({ preventScroll: true }); if (selStart != null) inp.setSelectionRange(selStart, selStart); }
        }
      } else if (["menu", "emoji", "forward", "recall"].includes(menu.kind)) {
        show(menu.kind, trigger, menu);
      }
    });
    async function dispatchMenu(action) {
      if (!action || !target || !isCurrent()) return;
      if (action === "forward") { show("forward"); return; }
      if (action === "urgent") { if (canUrgent(target)) show("urgent"); return; }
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
        reply = { message: msg, mode: action === "quote" && topic ? "comment" : action, lang: getDetail()?.inboxLang || topicLang() };
        replyRequest = null;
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
    async function refreshReply() {
      if (!reply || !isCurrent()) return;
      const targetReply = reply, id = convID, mid = rawID(targetReply.message);
      const lang = topicLang();
      const local = getMessage(mid);
      if (local) {
        targetReply.message = local;
        targetReply.lang = lang;
        return;
      }
      if (targetReply.lang === lang) return;
      if (replyRequest?.reply === targetReply && replyRequest.lang === lang) return replyRequest.promise;
      const request = { reply: targetReply, lang };
      replyRequest = request;
      const active = () => replyRequest === request && reply === targetReply && convID === id && isCurrent() && topicLang() === lang;
      request.promise = hooks.action({ id, action: "read_message", lang, message_id: mid })
        .then((res) => {
          if (!active()) return;
          const found = (res.msgs || []).find((m) => rawID(m) === mid);
          if (found) {
            targetReply.message = found;
            targetReply.lang = lang;
          }
        })
        .catch(() => {})
        .finally(() => { if (replyRequest === request) replyRequest = null; });
      return request.promise;
    }
    async function openTopic(msg, comment, fromHistory = false, opener = comment ? "comment" : "title") {
      if (!msg?.thread_id) return;
      if (topic?.root.thread_id !== msg.thread_id) {
        close();
        topic = { root: msg, msgs: commentsIn(getDetail().msgs || [], msg) };
        reply = replyRequest = null;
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
      reply = replyRequest = null;
      publish = false;
      if (changed) hooks.topicChanged(found.thread_id, fromHistory, found.id, "title");
      hooks.replyMode();
      redraw();
      syncMenu(hooks.menuSnapshot());
      return true;
    }
    async function readLinkedMessage(targetID, active) {
      const id = convID;
      let res, lang;
      do {
        lang = topicLang();
        res = await hooks.action({ id, action: "read_message", lang, message_id: targetID });
        if (id !== convID || !isCurrent() || !active()) return null;
      } while (lang !== topicLang());
      return (res.msgs || []).find((m) => rawID(m) === targetID) || null;
    }
    function openLinkedTarget(targetID, active) {
      if (!isCurrent()) return Promise.resolve(null);
      const stillActive = () => isCurrent() && active();
      return R.resolveLinkedTarget(targetID, {
        detail: getDetail(),
        active: stillActive,
        openTopic: async (rootID, target = null) => (await openLinkedTopic(rootID, stillActive, target)) ? (topic?.root.thread_id || "") : "",
        readMessage: (id) => readLinkedMessage(id, stillActive),
        quoteMessage: (msg, msgLang) => { topic = null; publish = false; replyRequest = null; reply = { message: msg, mode: "quote", lang: msgLang || topicLang() }; redraw(); },
      });
    }
    async function write(b, msg, body) {
      if (!msg || !isCurrent()) return;
      const id = convID, key = `${id}:${body.message_id || msg.id}:${body.action}:${body.key || ""}`;
      if (pending.has(key)) return;
      pending.add(key);
      const inMenu = dialog.open && dialog.contains(b);
      const recall = body.action === "recall", forward = body.action === "forward", urgent = body.action === "urgent";
      const form = (forward || urgent) ? menu?.form : undefined;
      const formOpen = () => dialog.open && ((forward || urgent) ? menu?.form === form : inMenu && dialog.contains(b));
      const formError = inMenu && (recall || forward || urgent) ? dialog.querySelector(`[data-lark-${body.action}-error]`) : null;
      if (formError) formError.textContent = "";
      hooks.busy(b);
      let sent = false;
      try {
        const res = await hooks.action({ id, message_id: msg.id, ...body });
        sent = true;
        if (forward) {
          forwardForms.delete(form);
          hooks.toast(tx("lark.forwarded", "已转发"));
        } else if (urgent) {
          urgentForms.delete(form);
          const ur = res?.urgent;
          const okCount = Array.isArray(ur?.chatter_ids) ? ur.chatter_ids.length : 0;
          const skipped = ur?.skipped_ids?.length || 0;
          const unconfirmed = ur?.unconfirmed_ids?.length || 0;
          if (ur?.status === "partial" || skipped > 0 || unconfirmed > 0) {
            if (skipped > 0 && unconfirmed > 0) {
              hooks.toast(tx("lark.urgentSentMixed", "已加急 {ok} 人（{skipped} 人未送达，{unconfirmed} 人未确认）", { ok: okCount, skipped, unconfirmed }), "attn");
            } else if (skipped > 0) {
              hooks.toast(tx("lark.urgentSentPartial", "已加急 {ok} 人（{skipped} 人未送达）", { ok: okCount, skipped }), "attn");
            } else {
              hooks.toast(tx("lark.urgentSentUnconfirmed", "已加急 {ok} 人（{unconfirmed} 人未确认）", { ok: okCount, unconfirmed }), "attn");
            }
          } else {
            const ch = body.urgent_type;
            hooks.toast(ch === "sms" ? tx("lark.urgentSentSms", "已发送短信加急")
              : ch === "phone" ? tx("lark.urgentSentPhone", "已发送电话加急")
              : tx("lark.urgentSentApp", "已发送应用内加急"));
          }
        }
        if (convID === id && isCurrent()) {
          if (formOpen()) await dismissMenu();
          if (convID !== id || !isCurrent()) return;
          topicRequest = null;
          await hooks.reload();
        }
      } catch (err) {
        const transportFailure = err instanceof TypeError && err.status == null;
        const uncertain = !sent && (forward || recall || urgent) && (err.code === "uncertain" || transportFailure);
        if (uncertain && forward) forwardForms.delete(form);
        if (uncertain && urgent) urgentForms.delete(form);
        if (uncertain && formOpen()) dismissMenu();
        const fallback = recall
          ? tx("lark.recallUncertain", "撤回结果不确定，请到飞书确认")
          : urgent
            ? tx("lark.urgentUncertain", "未收到加急回执，可能已发送，请到飞书确认")
            : tx("lark.forwardUncertain", "没有收到转发回执，消息可能已经转发，请到飞书确认");
        const message = uncertain && transportFailure ? fallback : err.message;
        if (!sent && !uncertain && formError && dialog.open && dialog.contains(b)) {
          formError.textContent = message;
          if (!urgent && trigger?.isConnected) fixed(dialog, trigger.getBoundingClientRect());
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
      topicRequest = replyRequest = null;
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
        reply = replyRequest = null;
        hooks.replyMode();
        redraw();
        focusInput();
      } else if (Object.hasOwn(data, "larkCancelReply")) {
        reply = replyRequest = null;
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
      if (reply?.message.id === opts.reply_to) reply = replyRequest = null;
      if (opts.reply_mode === "publish") publish = false;
      topicRequest = null;
    }
    const opts = () => isCurrent() ? { topicRoot: rootFor(), topicMsgs: topic?.msgs, topicFilter: filter, larkReply: replyFor(), larkPublish: publish } : {};
    return { reset, close, refreshTopic, refreshReply, click, sendOpts, sent, opts, syncTopic, syncMenu, consumedForward, openLinkedTopic, openLinkedTarget, interacting: () => dialog.open || !!root.querySelector(".inline-emoji-picker:popover-open") || !!down || groupReceipts?.interacting() || !!globalThis.duomuInboxMention?.interacting?.() };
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
