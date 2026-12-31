// Feishu group @ mention picker and explicit span tracking for direct reply & AI draft composers.
(() => {
  const esc = (value) => window.duomuMarkdown?.esc ? window.duomuMarkdown.esc(value) : String(value ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const ico = (name) => window.duomuIcons?.svg ? window.duomuIcons.svg(name) : "";
  const BOUNDARY_RE = /^[\s，。！？、；：,.;:!?)\]）】"'\n\r]?$/;
  const TRIGGER_RE = /(?:^|[\s，。！？、；：([{"'（【])@([^\s@]{0,24})$/;
  const MEMBERS_TTL_MS = 60_000;

  const memberCache = new Map(); // convID -> { at, members, canAtAll, inflight }
  const editorStates = new Map(); // `${convID}:${editorKey}` -> { value, selStart, selEnd, spans }

  let picker = null;
  let active = null; // { convID, editorKey, input, trigger, atIndex, query, activeIdx, list, loading, error, actionFn }
  let composing = false;

  function stateKey(convID, editorKey) {
    return `${convID || ""}:${editorKey || "reply"}`;
  }

  function getEditorState(convID, editorKey, currentVal = "") {
    const k = stateKey(convID, editorKey);
    let st = editorStates.get(k);
    if (!st) {
      st = { value: currentVal, selStart: currentVal.length, selEnd: currentVal.length, spans: [] };
      editorStates.set(k, st);
    }
    return st;
  }

  function avatarColor(seed) {
    return globalThis.duomuInboxLarkRender?.avatarColor?.(seed) || "var(--bg-3)";
  }

  function escapeAtName(name) {
    return String(name ?? "")
      .replace(/[\r\n]+/g, " ")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/@/g, "&#64;");
  }

  // Exact edit-range span reconciliation (fixes R2 P1-4 duplicate-name deletion bug).
  function reconcileSpans(spans, prevVal, nextVal, prevSelStart, prevSelEnd, nextSelStart) {
    if (!spans?.length) return [];
    if (prevVal === nextVal) return spans;
    const prevLen = prevVal.length;
    const nextLen = nextVal.length;
    const delta = nextLen - prevLen;

    const validRange = (s, eo, en) =>
      s >= 0 && eo >= s && en >= s && eo <= prevLen && en <= nextLen
      && (en - eo) === delta
      && prevVal.slice(0, s) === nextVal.slice(0, s)
      && prevVal.slice(eo) === nextVal.slice(en);

    let editStart = -1, editEndOld = -1, editEndNew = -1;
    const hasSel = typeof prevSelStart === "number" && typeof prevSelEnd === "number";
    const hasNextSel = typeof nextSelStart === "number";

    if (hasSel && prevSelStart !== prevSelEnd) {
      // Selected range deleted or replaced
      const s = prevSelStart, eo = prevSelEnd, en = eo + delta;
      if (validRange(s, eo, en)) { editStart = s; editEndOld = eo; editEndNew = en; }
    }
    if (editStart < 0 && hasSel && hasNextSel && prevSelStart === prevSelEnd) {
      if (delta < 0 && nextSelStart === prevSelStart + delta && validRange(nextSelStart, prevSelStart, nextSelStart)) {
        // Backspace deletion
        editStart = nextSelStart; editEndOld = prevSelStart; editEndNew = nextSelStart;
      } else if (delta < 0 && nextSelStart === prevSelStart && validRange(prevSelStart, prevSelStart - delta, prevSelStart)) {
        // Forward Delete
        editStart = prevSelStart; editEndOld = prevSelStart - delta; editEndNew = prevSelStart;
      } else if (delta > 0 && nextSelStart === prevSelStart + delta && validRange(prevSelStart, prevSelStart, nextSelStart)) {
        // Insertion at caret
        editStart = prevSelStart; editEndOld = prevSelStart; editEndNew = nextSelStart;
      }
    }
    if (editStart < 0) {
      // Fallback for IME / programmatic edits
      let p = 0;
      const minLen = Math.min(prevLen, nextLen);
      while (p < minLen && prevVal[p] === nextVal[p]) p++;
      let eo = prevLen, en = nextLen;
      while (eo > p && en > p && prevVal[eo - 1] === nextVal[en - 1]) { eo--; en--; }
      editStart = p; editEndOld = eo; editEndNew = en;
    }

    const inserted = nextVal.slice(editStart, editEndNew);
    const out = [];
    for (const sp of spans) {
      if (sp.end <= editStart) {
        if (sp.end === editStart && inserted.length > 0 && !BOUNDARY_RE.test(inserted[0])) continue;
        if (nextVal.slice(sp.start, sp.end) === "@" + sp.name) out.push(sp);
        continue;
      }
      if (sp.start >= editEndOld) {
        const ns = sp.start + delta, ne = sp.end + delta;
        if (ns >= 0 && ne <= nextLen && nextVal.slice(ns, ne) === "@" + sp.name) {
          out.push({ ...sp, start: ns, end: ne });
        }
        continue;
      }
      // Edit overlapped [sp.start, sp.end) -> drop binding
    }
    return out;
  }

  function serialize(convID, editorKey, rawText) {
    const raw = String(rawText ?? "");
    const trimmed = raw.trim();
    if (!trimmed) return "";
    const st = editorStates.get(stateKey(convID, editorKey));
    if (!st?.spans?.length) return trimmed;
    const spans = st.value === raw ? st.spans : reconcileSpans(st.spans, st.value, raw);
    const leadTrim = raw.length - raw.trimStart().length;
    const valid = spans
      .map((s) => ({ ...s, start: s.start - leadTrim, end: s.end - leadTrim }))
      .filter((s) => s.start >= 0 && s.end <= trimmed.length && trimmed.slice(s.start, s.end) === "@" + s.name)
      .sort((a, b) => b.start - a.start);
    let wire = trimmed;
    for (const s of valid) {
      if (wire.slice(s.start, s.end) === "@" + s.name) {
        wire = wire.slice(0, s.start) + `<at user_id="${s.id}">${escapeAtName(s.name)}</at>` + wire.slice(s.end);
      }
    }
    return wire;
  }

  function snapshot(convID) {
    if (!convID) return null;
    const prefix = convID + ":";
    let out = null;
    for (const [k, st] of editorStates.entries()) {
      if (!k.startsWith(prefix) || !st?.spans?.length) continue;
      const editorKey = k.slice(prefix.length);
      if (!out) out = {};
      out[editorKey] = {
        value: st.value,
        selStart: st.selStart,
        selEnd: st.selEnd,
        spans: st.spans.map((sp) => ({ ...sp })),
      };
    }
    return out;
  }

  // The first n characters of raw are gone. saved is a snapshot to change instead of the open editor.
  function dropHead(convID, editorKey, raw, n, saved) {
    const st = saved ? saved[editorKey] : editorStates.get(stateKey(convID, editorKey));
    if (!st) return;
    const value = raw.slice(n);
    st.spans = reconcileSpans(reconcileSpans(st.spans, st.value, raw), raw, value, 0, n, 0);
    st.value = value;
    st.selStart = Math.max(0, st.selStart - n);
    st.selEnd = Math.max(0, st.selEnd - n);
  }

  function restore(convID, snap) {
    if (!convID) return;
    clear(convID);
    if (!snap || typeof snap !== "object") return;
    for (const [editorKey, st] of Object.entries(snap)) {
      if (!st?.spans?.length) continue;
      editorStates.set(stateKey(convID, editorKey), {
        value: String(st.value ?? ""),
        selStart: typeof st.selStart === "number" ? st.selStart : 0,
        selEnd: typeof st.selEnd === "number" ? st.selEnd : 0,
        spans: st.spans.map((sp) => ({ ...sp })),
      });
    }
  }

  function clear(convID, editorKey) {
    if (!convID) {
      editorStates.clear();
      close();
      return;
    }
    if (editorKey) {
      editorStates.delete(stateKey(convID, editorKey));
    } else {
      for (const k of [...editorStates.keys()]) {
        if (k.startsWith(convID + ":")) editorStates.delete(k);
      }
    }
    if (active && active.convID === convID && (!editorKey || active.editorKey === editorKey)) close();
  }

  function button(conv, editorKey = "reply", disabled = false) {
    if (!conv || conv.ext !== "larkx" || conv.kind !== "group") return "";
    const label = esc(tx("lark.mentionBtn", "提及成员"));
    return `<button type="button" class="icon-btn" data-inline-mention="${esc(editorKey)}" aria-label="${label}" data-tip="${label}" aria-haspopup="listbox" aria-expanded="false"${disabled ? " disabled" : ""}>${ico("at-sign")}</button>`;
  }

  function pruneSpansForText(st, text) {
    if (!st?.spans?.length) return [];
    const raw = String(text ?? "");
    const valid = st.spans.filter((sp) =>
      sp && sp.start >= 0 && sp.end <= raw.length && raw.slice(sp.start, sp.end) === "@" + sp.name,
    );
    if (valid.length !== st.spans.length) {
      st.spans = valid;
      st.value = raw;
      if (!valid.length) st.selStart = st.selEnd = raw.length;
    }
    return valid;
  }

  function pillsInnerHTML(convID, editorKey, text) {
    const st = editorStates.get(stateKey(convID, editorKey));
    if (!st?.spans?.length) return "";
    const spans = pruneSpansForText(st, text === undefined ? st.value : text);
    if (!spans.length) return "";
    return spans.map((sp, idx) => {
      const remLabel = esc(tx("lark.mentionRemoveAria", "移除 @{name}", { name: sp.name }));
      return `<span class="conv-mention-pill"><span>@${esc(sp.name)}</span><button type="button" data-remove-mention="${esc(editorKey)}" data-mention-idx="${idx}" aria-label="${remLabel}">${ico("x")}</button></span>`;
    }).join("");
  }

  function pillsHTML(conv, editorKey = "reply", text) {
    if (!conv || conv.ext !== "larkx" || conv.kind !== "group") return "";
    const inner = pillsInnerHTML(conv.id, editorKey, text);
    return `<div class="conv-mention-pills" data-mention-pills="${esc(editorKey)}"${inner ? "" : " hidden"}>${inner}</div>`;
  }

  function syncPills(input, convID, editorKey) {
    const host = input?.closest(".conv-cbox")?.querySelector(`[data-mention-pills="${editorKey}"]`);
    if (!host) return;
    const html = pillsInnerHTML(convID, editorKey, input?.value);
    host.hidden = !html;
    host.innerHTML = html;
  }

  function ensurePicker() {
    if (picker?.isConnected) return picker;
    picker = document.createElement("div");
    picker.className = "lark-mention-picker";
    picker.setAttribute("popover", "auto");
    picker.setAttribute("role", "listbox");
    picker.setAttribute("aria-label", tx("lark.mentionAria", "选择要 @ 的成员"));
    document.body.append(picker);
    picker.addEventListener("toggle", (event) => {
      if (event.newState === "closed" && active) {
        if (active.trigger?.isConnected) active.trigger.setAttribute("aria-expanded", "false");
        active = null;
      }
    });
    picker.addEventListener("pointerdown", (event) => {
      if (event.target.closest("[data-pick-mention]")) event.preventDefault();
    });
    picker.addEventListener("click", (event) => {
      const item = event.target.closest("[data-pick-mention]");
      if (item && active) pickCandidate(item.dataset.pickMention);
    });
    return picker;
  }

  function placePicker() {
    if (!active || !picker?.isConnected) return;
    const cbox = active.input?.closest(".conv-cbox") || active.input;
    if (!cbox?.isConnected) { close(); return; }
    const rect = cbox.getBoundingClientRect();
    const vv = window.visualViewport;
    const vx = vv?.offsetLeft || 0, vy = vv?.offsetTop || 0;
    const vw = vv?.width || window.innerWidth, vh = vv?.height || window.innerHeight;
    const above = rect.top - vy - 12;
    const below = vy + vh - rect.bottom - 12;
    const openAbove = above >= Math.min(240, below);
    const maxH = Math.max(120, Math.min(276, openAbove ? above : below));
    picker.style.maxHeight = `${maxH}px`;
    const w = picker.offsetWidth || Math.min(312, vw - 16);
    const h = picker.offsetHeight || Math.min(240, maxH);
    const left = Math.max(vx + 8, Math.min(rect.left, vx + vw - w - 8));
    const top = openAbove ? Math.max(vy + 8, rect.top - h - 8) : Math.min(vy + vh - h - 8, rect.bottom + 8);
    picker.style.left = `${left}px`;
    picker.style.top = `${top}px`;
  }

  function close() {
    if (active?.trigger?.isConnected) active.trigger.setAttribute("aria-expanded", "false");
    active = null;
    if (picker?.isConnected) {
      try {
        if (picker.matches(":popover-open")) picker.hidePopover();
      } catch {
        picker.hidden = true;
      }
    }
  }

  function filterCandidates(cached, query) {
    const q = String(query || "").trim().toLowerCase();
    const out = [];
    if (cached.canAtAll) {
      const allName = tx("lark.mentionAll", "所有人");
      if (!q || allName.toLowerCase().includes(q) || "all".includes(q) || "suoyouren".includes(q) || "everyone".includes(q) || "所有人".includes(q)) {
        out.push({
          id: "all",
          name: allName,
          meta: tx("lark.mentionAllDesc", "提醒群内全部成员"),
          isAll: true,
        });
      }
    }
    for (const m of cached.members || []) {
      const hay = `${m.name || ""} ${m.nickname || ""} ${m.pinyin || ""} ${m.id || ""}`.toLowerCase();
      if (!q || hay.includes(q)) {
        out.push({
          id: m.id,
          name: m.name,
          avatar: m.avatar || "",
          meta: m.recent ? tx("lark.mentionRecent", "近期发言") : (m.nickname && m.nickname !== m.name ? m.nickname : ""),
          isAll: false,
        });
      }
    }
    return out;
  }

  function renderPicker() {
    if (!active) return;
    const el = ensurePicker();
    el.setAttribute("aria-label", tx("lark.mentionAria", "选择要 @ 的成员"));
    const qText = active.query ? `@${active.query}` : "";
    let bodyHTML;
    if (active.loading) {
      bodyHTML = `<li class="lark-mention-empty">${esc(tx("lark.mentionLoading", "正在加载群成员…"))}</li>`;
    } else if (active.error) {
      bodyHTML = `<li class="lark-mention-empty">${esc(active.error)}</li>`;
    } else if (!active.list.length) {
      bodyHTML = `<li class="lark-mention-empty">${esc(tx("lark.mentionEmpty", "没有匹配的成员"))}</li>`;
    } else {
      bodyHTML = active.list.map((item, idx) => {
        const on = idx === active.activeIdx;
        const ava = item.isAll
          ? `<span class="conv-ava m-ava all" aria-hidden="true">${ico("users")}</span>`
          : `<span class="conv-ava m-ava" style="--avatar-bg:${avatarColor(item.id)}" aria-hidden="true">${esc((item.name || "?").slice(0, 1))}${item.avatar ? `<img class="inbox-pic" src="${esc(item.avatar)}" alt="" loading="lazy" decoding="async">` : ""}</span>`;
        return `<li><button type="button" class="lark-mention-item${on ? " active" : ""}" role="option" aria-selected="${on}" data-pick-mention="${esc(item.id)}">
          ${ava}<span class="m-name" title="${esc(item.name)}">${esc(item.name)}</span>
          ${item.meta ? `<span class="m-meta">${esc(item.meta)}</span>` : ""}
        </button></li>`;
      }).join("");
    }
    el.innerHTML = `<div class="lark-mention-head"><span>${esc(tx("lark.mentionTitle", "选择群成员"))}</span><span class="q">${esc(qText)}</span></div>
      <ul class="lark-mention-list">${bodyHTML}</ul>`;
    try {
      if (!el.matches(":popover-open")) el.showPopover();
    } catch {
      el.hidden = false;
    }
    if (active.trigger?.isConnected) active.trigger.setAttribute("aria-expanded", "true");
    placePicker();
    el.querySelector(".lark-mention-item.active")?.scrollIntoView?.({ block: "nearest" });
  }

  async function loadMembers(convID, actionFn) {
    const cached = memberCache.get(convID);
    if (cached && cached.members && Date.now() - cached.at < MEMBERS_TTL_MS) return cached;
    if (cached?.inflight) return cached.inflight;
    const promise = Promise.resolve(actionFn({ id: convID, action: "members" })).then((res) => {
      const entry = { at: Date.now(), members: res?.members || [], canAtAll: !!res?.can_at_all };
      memberCache.set(convID, entry);
      return entry;
    }).catch((err) => {
      memberCache.delete(convID);
      throw err;
    });
    memberCache.set(convID, { inflight: promise });
    return promise;
  }

  function open(convID, editorKey, input, trigger, atIndex, query, actionFn) {
    const cached = memberCache.get(convID);
    const hasFresh = cached?.members && Date.now() - cached.at < MEMBERS_TTL_MS;
    const list = hasFresh ? filterCandidates(cached, query) : [];
    active = {
      convID, editorKey, input, trigger, atIndex, query,
      activeIdx: 0, list, loading: !hasFresh, error: "", actionFn,
    };
    renderPicker();
    if (!hasFresh) {
      void loadMembers(convID, actionFn).then((entry) => {
        if (!active || active.convID !== convID || active.editorKey !== editorKey) return;
        active.loading = false;
        active.error = "";
        active.list = filterCandidates(entry, active.query);
        active.activeIdx = 0;
        renderPicker();
      }).catch((err) => {
        if (!active || active.convID !== convID || active.editorKey !== editorKey) return;
        active.loading = false;
        active.error = err?.message || tx("lark.mentionFail", "暂时无法加载群成员");
        active.list = [];
        renderPicker();
      });
    }
  }

  function pickCandidate(memberId) {
    if (!active) return;
    const item = active.list.find((x) => x.id === memberId);
    const { convID, editorKey, input, atIndex } = active;
    if (!item || !input?.isConnected) { close(); return; }

    const st = getEditorState(convID, editorKey, input.value);
    const prevVal = input.value;
    const caret = input.selectionStart ?? prevVal.length;
    const start = atIndex >= 0 && atIndex <= caret ? atIndex : caret;
    const token = `@${item.name}`;
    const insert = `${token} `;
    const nextVal = prevVal.slice(0, start) + insert + prevVal.slice(caret);
    const nextPos = start + insert.length;

    st.spans = reconcileSpans(st.spans, prevVal, nextVal, start, caret, nextPos);
    st.spans.push({ id: item.id, name: item.name, start, end: start + token.length });
    st.spans.sort((a, b) => a.start - b.start);
    st.value = nextVal;
    st.selStart = nextPos;
    st.selEnd = nextPos;

    input.value = nextVal;
    input.setSelectionRange(nextPos, nextPos);
    input.focus({ preventScroll: true });
    syncPills(input, convID, editorKey);
    close();
    input.dispatchEvent(new Event("input", { bubbles: true }));
  }

  function detectTrigger(conv, editorKey, input, actionFn) {
    if (!conv || conv.ext !== "larkx" || conv.kind !== "group") { close(); return; }
    const val = input.value;
    const caret = input.selectionStart ?? val.length;
    if (caret !== (input.selectionEnd ?? caret)) { close(); return; }
    const before = val.slice(0, caret);
    const match = before.match(TRIGGER_RE);
    if (match) {
      const atIndex = before.length - match[1].length - 1;
      const trigger = input.closest(".conv-cbox")?.querySelector(`[data-inline-mention="${editorKey}"]`) || null;
      open(conv.id, editorKey, input, trigger, atIndex, match[1], actionFn);
    } else if (active && active.input === input) {
      close();
    }
  }

  function attach(root, hooks) {
    if (!root || root._duomuMentionBound) return;
    root._duomuMentionBound = true;

    const resolve = (el) => {
      const detail = hooks.detail?.();
      const conv = detail?.conv;
      if (!conv || conv.ext !== "larkx" || conv.kind !== "group") return null;
      const ta = el?.matches?.("[data-conv-input], [data-conv-draft-text]")
        ? el
        : el?.closest?.(".conv-cbox")?.querySelector("[data-conv-input], [data-conv-draft-text]");
      if (!ta) return null;
      const editorKey = ta.hasAttribute("data-conv-draft-text") ? "aiDraft" : "reply";
      return { conv, ta, editorKey };
    };

    const recordSelection = (e) => {
      const ctx = resolve(e.target);
      if (!ctx) return;
      const st = getEditorState(ctx.conv.id, ctx.editorKey, ctx.ta.value);
      if (st.value === ctx.ta.value) {
        st.selStart = ctx.ta.selectionStart ?? ctx.ta.value.length;
        st.selEnd = ctx.ta.selectionEnd ?? st.selStart;
      }
    };

    for (const ev of ["beforeinput", "keydown", "keyup", "mouseup", "select", "focus"]) {
      root.addEventListener(ev, recordSelection, true);
    }

    root.addEventListener("compositionstart", (e) => {
      if (resolve(e.target)) composing = true;
    }, true);

    function reconcileEditor(ctx) {
      const st = getEditorState(ctx.conv.id, ctx.editorKey, "");
      const prevVal = st.value;
      const nextVal = ctx.ta.value;
      const nextSel = ctx.ta.selectionStart ?? nextVal.length;
      if (prevVal !== nextVal) {
        st.spans = reconcileSpans(st.spans, prevVal, nextVal, st.selStart, st.selEnd, nextSel);
        st.value = nextVal;
      }
      st.selStart = nextSel;
      st.selEnd = ctx.ta.selectionEnd ?? nextSel;
      syncPills(ctx.ta, ctx.conv.id, ctx.editorKey);
      detectTrigger(ctx.conv, ctx.editorKey, ctx.ta, hooks.action);
    }

    root.addEventListener("compositionend", (e) => {
      composing = false;
      const ctx = resolve(e.target);
      if (ctx) reconcileEditor(ctx);
    }, true);

    // Capture phase keydown so Enter/Esc/Arrows are handled BEFORE app-inbox-search-settings.js send key.
    root.addEventListener("keydown", (e) => {
      if (!active || e.target !== active.input) return;
      if (composing || e.isComposing || e.keyCode === 229) return;
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopImmediatePropagation();
        close();
        return;
      }
      if (e.key === "ArrowDown") {
        e.preventDefault();
        e.stopImmediatePropagation();
        if (active.list.length) {
          active.activeIdx = (active.activeIdx + 1) % active.list.length;
          renderPicker();
        }
        return;
      }
      if (e.key === "ArrowUp") {
        e.preventDefault();
        e.stopImmediatePropagation();
        if (active.list.length) {
          active.activeIdx = (active.activeIdx - 1 + active.list.length) % active.list.length;
          renderPicker();
        }
        return;
      }
      if (e.key === "Enter" || e.key === "Tab") {
        // Keep draft intact and NEVER send even when list is empty (R1 P1-4)
        e.preventDefault();
        e.stopImmediatePropagation();
        if (active.list.length) pickCandidate(active.list[active.activeIdx].id);
      }
    }, true);

    root.addEventListener("input", (e) => {
      const ctx = resolve(e.target);
      if (!ctx || composing || e.isComposing) return;
      reconcileEditor(ctx);
    }, true);

    root.addEventListener("click", (e) => {
      const trig = e.target.closest("[data-inline-mention]");
      if (trig) {
        e.preventDefault();
        const ctx = resolve(trig);
        if (!ctx || ctx.ta.disabled) return;
        if (active && active.input === ctx.ta) { close(); return; }
        const st = getEditorState(ctx.conv.id, ctx.editorKey, ctx.ta.value);
        const prevVal = ctx.ta.value;
        const pos = ctx.ta.selectionStart ?? prevVal.length;
        const endPos = ctx.ta.selectionEnd ?? pos;
        const prefix = pos > 0 && !/\s/.test(prevVal[pos - 1]) ? " @" : "@";
        const nextVal = prevVal.slice(0, pos) + prefix + prevVal.slice(endPos);
        const nextPos = pos + prefix.length;
        st.spans = reconcileSpans(st.spans, prevVal, nextVal, pos, endPos, nextPos);
        st.value = nextVal;
        st.selStart = nextPos;
        st.selEnd = nextPos;
        ctx.ta.value = nextVal;
        ctx.ta.setSelectionRange(nextPos, nextPos);
        ctx.ta.focus({ preventScroll: true });
        syncPills(ctx.ta, ctx.conv.id, ctx.editorKey);
        ctx.ta.dispatchEvent(new Event("input", { bubbles: true }));
        open(ctx.conv.id, ctx.editorKey, ctx.ta, trig, nextPos - 1, "", hooks.action);
        return;
      }
      const rem = e.target.closest("[data-remove-mention]");
      if (rem) {
        e.preventDefault();
        const ctx = resolve(rem);
        if (!ctx || ctx.ta.disabled) return;
        const idx = Number(rem.dataset.mentionIdx);
        const prevVal = ctx.ta.value;
        const st = getEditorState(ctx.conv.id, ctx.editorKey, prevVal);
        const sp = st.spans[idx];
        if (!sp) {
          syncPills(ctx.ta, ctx.conv.id, ctx.editorKey);
          return;
        }
        if (sp.start < 0 || sp.end > prevVal.length || prevVal.slice(sp.start, sp.end) !== "@" + sp.name) {
          st.spans.splice(idx, 1);
          pruneSpansForText(st, prevVal);
          st.value = prevVal;
          ctx.ta.focus({ preventScroll: true });
          syncPills(ctx.ta, ctx.conv.id, ctx.editorKey);
          ctx.ta.dispatchEvent(new Event("input", { bubbles: true }));
          return;
        }
        const eatSpace = prevVal[sp.end] === " " ? 1 : 0;
        const delEnd = sp.end + eatSpace;
        const nextVal = prevVal.slice(0, sp.start) + prevVal.slice(delEnd);
        st.spans = reconcileSpans(st.spans, prevVal, nextVal, sp.start, delEnd, sp.start);
        st.value = nextVal;
        st.selStart = sp.start;
        st.selEnd = sp.start;
        ctx.ta.value = nextVal;
        ctx.ta.setSelectionRange(sp.start, sp.start);
        ctx.ta.focus({ preventScroll: true });
        syncPills(ctx.ta, ctx.conv.id, ctx.editorKey);
        ctx.ta.dispatchEvent(new Event("input", { bubbles: true }));
      }
    });
  }

  window.addEventListener("resize", placePicker);
  window.visualViewport?.addEventListener("resize", placePicker);
  window.visualViewport?.addEventListener("scroll", placePicker);
  globalThis.DuomuI18n?.onChange?.(() => {
    if (active) {
      const cached = memberCache.get(active.convID);
      if (cached?.members) active.list = filterCandidates(cached, active.query);
      renderPicker();
    }
  });

  const api = {
    button,
    pillsHTML,
    attach,
    serialize,
    snapshot,
    restore,
    dropHead,
    clear,
    close,
    reconcileSpans,
    interacting: () => !!active || !!picker?.matches?.(":popover-open"),
    invalidateCache: (convID) => { if (convID) memberCache.delete(convID); else memberCache.clear(); },
  };
  globalThis.duomuInboxMention = api;
  if (typeof window !== "undefined") window.duomuInboxMention = api;
})();
