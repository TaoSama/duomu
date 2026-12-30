// Watched-group picker for message rules: selected groups sit first as compact
// chips, then a search box whose dropdown lists every candidate group.
(() => {
  const tx = (key, vars, zh) => globalThis.DuomuI18n?.t(key, vars, zh)
    ?? String(zh ?? key).replace(/\{(\w+)\}/g, (_, k) => (vars?.[k] ?? `{${k}}`));
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  const isOn = (chats, g) => chats.includes(g.id) || (!!g.name && chats.includes(g.name));
  // Feishu group chat IDs; only text in this shape is added by Enter, so a
  // half-typed search word never lands in filter.chats as a fake group.
  const CHAT_ID_PATTERN = /^oc_[0-9a-z]+$/i;
  const hay = (g) => `${g.name || ""}\n${g.id}`.toLowerCase();
  const matches = (g, q) => !q || hay(g).includes(q);

  // Candidate groups honor the bot/muted opt-ins, keep every selected entry
  // (including hand-typed IDs), and list selected groups first. While the
  // dropdown is open, `order` pins the rows so a toggled row does not jump.
  function candidates(d, groups, order = null) {
    const chats = d.chats || [];
    const items = groups.filter((g) => {
      if (isOn(chats, g)) return true;
      if (g.bot && !d.include_bot) return false;
      if (g.muted && !d.include_muted) return false;
      return true;
    });
    for (const cid of chats) {
      if (!items.some((g) => g.id === cid || g.name === cid)) {
        items.push(groups.find((g) => g.id === cid || g.name === cid) || { id: cid, name: cid });
      }
    }
    const pos = order ? new Map(order.map((id, i) => [id, i])) : null;
    const rank = (g) => (pos ? (pos.get(g.id) ?? pos.size) : (isOn(chats, g) ? 0 : 1));
    return items.map((g, i) => ({ g, i })).sort((a, b) => rank(a.g) - rank(b.g) || a.i - b.i).map((x) => x.g);
  }

  function optionsHTML(items, chats, q) {
    let active = !!q;
    return items.map((g) => {
      const on = isOn(chats, g);
      const hit = matches(g, q);
      const act = active && hit;
      if (act) active = false;
      return `<button type="button" role="option" aria-selected="${on}" class="mt-msel-opt${on ? " on" : ""}${act ? " act" : ""}" data-mt-chat="${esc(g.id)}" data-mt-chat-text="${esc(hay(g))}"${hit ? "" : " hidden"}>
        <span class="mt-msel-box" aria-hidden="true">${on ? "✓" : ""}</span>
        <span class="mt-msel-name">${esc(g.name || g.id)}</span>
      </button>`;
    }).join("");
  }

  // Shows the "add as custom ID" row only for text that no candidate already names.
  function addRowState(items, rawQuery) {
    const q = String(rawQuery || "").trim();
    const exact = !!q && items.some((g) => g.id === q || g.name === q);
    return { q, show: !!q && !exact };
  }

  function pickerHTML(d, state) {
    const groups = state.groups || [];
    const chats = d.chats || [];
    const open = !!state.chatPickOpen;
    const query = String(state.chatPickQuery || "");
    const q = query.trim().toLowerCase();
    const items = candidates(d, groups, open ? state.chatPickOrder : null);
    const selected = items.filter((g) => isOn(chats, g));
    const add = addRowState(items, query);
    const visible = items.filter((g) => matches(g, q)).length;
    const searchPh = tx("mt.groupsSearchPh", { n: items.length }, `搜索 ${items.length} 个群聊，或输入群 ID 添加`);
    const chips = selected.map((g) => `<span class="mt-chat-chip" title="${esc(g.name || g.id)}">
        <span class="mt-chat-chip-name">${esc(g.name || g.id)}</span>
        <button type="button" class="mt-chat-chip-x" data-mt-chat-rm="${esc(g.id)}" aria-label="${esc(tx("mt.groupRemoveAria", { name: g.name || g.id }, `移除 ${g.name || g.id}`))}">×</button>
      </span>`).join("");
    return `<div class="mt-chat-pick" data-mt-chat-pick>
      <div class="mt-step-hint mt-chat-pick-hint">${esc(tx("mt.groupsPickHint", null, "选择监听的群聊（仅选中的群进入判别）："))}</div>
      ${chips ? `<div class="mt-chip-list mt-chat-chips">${chips}</div>` : ""}
      <div class="mt-msel">
        <label class="input-hit"><input class="mt-chat-q" data-mt-chat-q role="combobox" aria-label="${esc(searchPh)}" aria-expanded="${open}" aria-controls="mt-chat-pop" aria-autocomplete="list" autocomplete="off" spellcheck="false" value="${esc(query)}" placeholder="${esc(searchPh)}"></label>
        <div class="mt-msel-pop" id="mt-chat-pop" data-mt-chat-pop role="listbox" aria-multiselectable="true"${open ? "" : " hidden"}>
          <div class="mt-chat-pop-head mt-num" data-mt-chat-count>${esc(tx("mt.groupsSelectedCount", { n: selected.length, total: items.length }, `已选 ${selected.length} / 共 ${items.length}`))}</div>
          <div class="mt-msel-list">
            ${optionsHTML(items, chats, q)}
            <button type="button" class="mt-msel-opt mt-chat-add" data-mt-chat-add${add.show ? "" : " hidden"}>${esc(tx("mt.groupsAddCustom", { q: add.q }, `添加「${add.q}」`))}</button>
            <div class="mt-msel-empty" data-mt-chat-empty${visible || add.show ? " hidden" : ""}>${esc(items.length ? tx("mt.groupsNoMatch", null, "没有匹配的群聊") : tx("mt.groupsEmptyHint", null, "收件箱中暂无飞书群聊，可输入群 ID（oc_ 开头）后回车添加。"))}</div>
          </div>
        </div>
      </div>
    </div>`;
  }

  // Filters the open dropdown in place so typing never redraws the sheet.
  function filterInPlace(root, d, state) {
    const pop = root?.querySelector?.("[data-mt-chat-pop]");
    if (!pop) return;
    const query = String(state.chatPickQuery || "");
    const q = query.trim().toLowerCase();
    let visible = 0;
    for (const opt of pop.querySelectorAll("[data-mt-chat]")) {
      const hit = !q || (opt.dataset.mtChatText || "").includes(q);
      opt.hidden = !hit;
      opt.classList.toggle("act", !!q && hit && visible === 0);
      if (hit) visible++;
    }
    const add = addRowState(candidates(d, state.groups || []), query);
    const addEl = pop.querySelector("[data-mt-chat-add]");
    if (addEl) {
      addEl.hidden = !add.show;
      addEl.textContent = tx("mt.groupsAddCustom", { q: add.q }, `添加「${add.q}」`);
    }
    const empty = pop.querySelector("[data-mt-chat-empty]");
    if (empty) empty.hidden = !!(visible || add.show);
  }

  function orderSnapshot(d, state) {
    return candidates(d, state.groups || []).map((g) => g.id);
  }

  function reset(state) {
    state.chatPickOpen = false;
    state.chatPickQuery = "";
    state.chatPickOrder = null;
  }

  // Wires the picker inside the controller host. `api` supplies the
  // controller state, its sheet root, draft sync, dirty marking and redraw.
  function wire(el, api) {
    const { state } = api;
    const pickerOf = (node) => node?.closest?.("[data-mt-chat-pick]");
    const pickEl = () => api.root()?.querySelector?.("[data-mt-chat-pick]");
    const setOpen = (open) => {
      const picker = pickEl();
      const pop = picker?.querySelector("[data-mt-chat-pop]");
      if (pop) pop.hidden = !open;
      picker?.querySelector("[data-mt-chat-q]")?.setAttribute("aria-expanded", String(open));
      api.invalidate();
    };
    let quietFocus = false;
    const open = () => {
      if (state.chatPickOpen || !state.draft || quietFocus) return;
      state.chatPickOpen = true;
      state.chatPickOrder = orderSnapshot(state.draft, state);
      const shown = [...(pickEl()?.querySelectorAll("[data-mt-chat]") || [])].map((b) => b.dataset.mtChat);
      if (shown.join("\n") === state.chatPickOrder.join("\n")) {
        setOpen(true);
        return;
      }
      // Selections changed since the last render: redraw so selected groups lead.
      const had = document.activeElement?.matches?.("[data-mt-chat-q]");
      api.draw();
      if (had) {
        const q = pickEl()?.querySelector("[data-mt-chat-q]");
        quietFocus = true;
        q?.focus({ preventScroll: true });
        quietFocus = false;
        q?.setSelectionRange?.(q.value.length, q.value.length);
      }
    };
    const close = () => {
      if (!state.chatPickOpen) return;
      state.chatPickOpen = false;
      state.chatPickOrder = null;
      setOpen(false);
    };
    const focusables = () => [...(pickEl()?.querySelectorAll("[data-mt-chat], [data-mt-chat-add]") || [])].filter((b) => !b.hidden);

    // A selection change redraws the sheet; keep the list scroll and the
    // focused row (or the search box) so clicking several groups in a row works.
    const commit = (mutate, focusSel) => {
      api.sync();
      mutate(state.draft);
      api.changed();
      const list = pickEl()?.querySelector(".mt-msel-list");
      const scroll = list ? list.scrollTop : 0;
      api.draw();
      const picker = pickEl();
      const nextList = picker?.querySelector(".mt-msel-list");
      if (nextList) nextList.scrollTop = scroll;
      const target = (focusSel && picker?.querySelector(focusSel)) || (state.chatPickOpen ? picker?.querySelector("[data-mt-chat-q]") : null);
      target?.focus?.({ preventScroll: true });
      if (target?.matches?.("[data-mt-chat-q]")) target.setSelectionRange?.(target.value.length, target.value.length);
    };
    const cssId = (v) => (globalThis.CSS?.escape ? CSS.escape(v) : String(v).replace(/["\\]/g, "\\$&"));
    const toggle = (id) => commit((d) => {
      const chats = d.chats || [];
      const g = (state.groups || []).find((x) => x.id === id);
      const has = isOn(chats, g || { id });
      d.chats = has ? chats.filter((x) => x !== id && x !== g?.name) : [...chats, id];
    }, state.chatPickOpen ? `[data-mt-chat="${cssId(id)}"]` : null);
    const addCustom = () => {
      const v = String(state.chatPickQuery || "").trim();
      if (!v) return;
      state.chatPickQuery = "";
      if (state.chatPickOrder && !state.chatPickOrder.includes(v)) state.chatPickOrder.unshift(v);
      commit((d) => { if (!(d.chats || []).includes(v)) d.chats = [...(d.chats || []), v]; });
    };

    el.addEventListener("focusin", (e) => {
      if (e.target.matches?.("[data-mt-chat-q]")) open();
    });
    el.addEventListener("focusout", (e) => {
      // Only a real move elsewhere closes; a redraw removes the node with no relatedTarget.
      if (state.chatPickOpen && pickerOf(e.target) && e.relatedTarget && !pickerOf(e.relatedTarget)) close();
    });
    el.addEventListener("input", (e) => {
      if (!e.target.matches?.("[data-mt-chat-q]")) return;
      state.chatPickQuery = e.target.value || "";
      open();
      filterInPlace(api.root(), state.draft || {}, state);
      api.invalidate();
    });
    el.addEventListener("click", (e) => {
      const btn = e.target.closest?.("button");
      if (e.target.matches?.("[data-mt-chat-q]")) { open(); return; }
      if (!btn || !pickerOf(btn) || !state.draft) return;
      if (btn.dataset.mtChat) toggle(btn.dataset.mtChat);
      else if (btn.dataset.mtChatRm) toggle(btn.dataset.mtChatRm);
      else if (btn.hasAttribute("data-mt-chat-add")) addCustom();
    });
    el.addEventListener("keydown", (e) => {
      if (!pickerOf(e.target)) return;
      const isQ = e.target.matches?.("[data-mt-chat-q]");
      if (e.key === "Escape" && state.chatPickOpen) {
        // Close the dropdown only; the sheet dialog stays open.
        e.preventDefault();
        e.stopPropagation();
        close();
        if (!isQ) {
          // Hand focus back to the box without reopening the list.
          quietFocus = true;
          pickEl()?.querySelector("[data-mt-chat-q]")?.focus({ preventScroll: true });
          quietFocus = false;
        }
        return;
      }
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        if (!focusables().length) return;
        e.preventDefault();
        open();
        const rows = focusables();
        if (isQ) { (e.key === "ArrowDown" ? rows[0] : rows[rows.length - 1]).focus(); return; }
        const i = rows.indexOf(e.target);
        if (i < 0) return;
        if (e.key === "ArrowUp" && i === 0) pickEl()?.querySelector("[data-mt-chat-q]")?.focus();
        else rows[Math.min(rows.length - 1, Math.max(0, i + (e.key === "ArrowDown" ? 1 : -1)))].focus();
        return;
      }
      if (!isQ || e.isComposing) return;
      if (e.key === "Enter") {
        e.preventDefault();
        // Enter picks the highlighted (first matching) group; with no match it
        // adds the text only when it is shaped like a group ID.
        const q = String(state.chatPickQuery || "").trim();
        const first = focusables().find((b) => b.dataset.mtChat);
        if (q && first) toggle(first.dataset.mtChat);
        else if (CHAT_ID_PATTERN.test(q)) addCustom();
        return;
      }
      if (e.key === "Backspace" && !e.target.value && state.draft?.chats?.length) {
        e.preventDefault();
        const shown = candidates(state.draft, state.groups || [], state.chatPickOpen ? state.chatPickOrder : null)
          .filter((g) => isOn(state.draft.chats, g));
        const last = shown[shown.length - 1];
        if (last) commit((d) => { d.chats = d.chats.filter((x) => x !== last.id && x !== last.name); });
      }
    });
    // The rule sheet is a modal <dialog> inside the host, so host-level
    // mousedown sees every outside press without a document listener.
    el.addEventListener("mousedown", (e) => {
      if (state.chatPickOpen && !pickerOf(e.target)) close();
    });
  }

  window.duomuMsgTriggerChats = { candidates, pickerHTML, reset, wire };
})();
