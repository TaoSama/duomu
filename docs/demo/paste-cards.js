// Collapses long plain-text pastes in composers into compact preview/edit cards,
// while preserving and sending the full verbatim text on submit.
(() => {
  "use strict";

  const MIN_LINES = 10;
  const MIN_CHARS = 800;

  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;

  const esc = (s) => String(s ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");

  const icon = (name) => globalThis.duomuIcons?.svg ? globalThis.duomuIcons.svg(name) : "";

  const normalize = (raw) => (typeof raw === "string" ? raw.replace(/\r\n?/g, "\n") : "");

  function countLines(text) {
    const s = normalize(text);
    if (!s) return 0;
    return (s.endsWith("\n") ? s.slice(0, -1) : s).split("\n").length;
  }

  function shouldCollapse(text) {
    const s = normalize(text);
    if (!s.trim()) return false;
    return countLines(s) >= MIN_LINES || s.length >= MIN_CHARS;
  }

  function formatCount(n) {
    if (n < 1000) return String(n);
    const k = n / 1000;
    return (k >= 100 ? Math.round(k) : Number(k.toFixed(1))) + "K";
  }

  function previewLine(text) {
    const lines = normalize(text).split("\n");
    const first = lines.find((line) => line.trim()) || "";
    const clean = first.trim().replace(/\s+/g, " ");
    if (!clean) return tx("paste.emptyPreview", "（空文本）");
    return clean.length > 160 ? clean.slice(0, 160) : clean;
  }

  function metaLabel(text) {
    const s = normalize(text);
    const lines = countLines(s);
    const chars = formatCount(s.length);
    return lines === 1
      ? tx("paste.metaOneLine", "粘贴文本 · 1 行 / {chars} 字", { chars })
      : tx("paste.meta", "粘贴文本 · {lines} 行 / {chars} 字", { lines, chars });
  }

  function hasClipboardFiles(clipboardData) {
    if (!clipboardData) return false;
    if (clipboardData.files && clipboardData.files.length > 0) return true;
    if (clipboardData.items && clipboardData.items.length > 0) {
      for (const item of clipboardData.items) {
        if (item && item.kind === "file") return true;
      }
    }
    return false;
  }

  function format(pastes, text = "") {
    const list = Array.isArray(pastes)
      ? pastes.map((p) => (typeof p?.text === "string" ? p.text : "")).filter((s) => s.length > 0)
      : [];
    if (!list.length) return text;
    const extra = typeof text === "string" ? text : "";
    return extra.trim() ? [...list, extra].join("\n\n") : list.join("\n\n");
  }

  function inlineText(current, pasted) {
    const cur = typeof current === "string" ? current : "";
    const add = typeof pasted === "string" ? pasted : "";
    if (!add) return cur;
    return cur.trim() ? cur + "\n\n" + add : add;
  }

  function bindDraft(form, input, active, { save, saveEdit = save, grow, newID } = {}) {
    const box = document.createElement("div");
    box.className = "pastes";
    box.hidden = true;
    const cbox = form.querySelector(".cbox");
    const editorWrap = form.querySelector(".composer-editor");
    if (editorWrap && editorWrap.parentNode && typeof editorWrap.parentNode.insertBefore === "function") {
      editorWrap.parentNode.insertBefore(box, editorWrap);
    } else if (cbox && typeof cbox.append === "function") {
      cbox.append(box);
    }

    const makeID = () => (typeof newID === "function"
      ? newID()
      : "p-" + Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 8));

    let expandedId = null;

    function draw(draft) {
      const list = Array.isArray(draft?.pastes) ? draft.pastes : [];
      if (expandedId && !list.some((p) => p.id === expandedId)) expandedId = null;
      const focused = typeof document !== "undefined" && box.contains?.(document.activeElement) && document.activeElement;
      const focusEditId = focused?.dataset?.pasteEdit || "";
      const caret = focusEditId && focused?.tagName === "TEXTAREA"
        ? [focused.selectionStart, focused.selectionEnd]
        : null;

      box.hidden = !list.length;
      if (!list.length) {
        box.innerHTML = "";
        return;
      }

      const expandAria = tx("paste.expandAria", "展开查看或编辑粘贴文本");
      const collapseAria = tx("paste.collapseAria", "收起粘贴文本");
      const removeAria = tx("paste.removeAria", "移除这段粘贴文本");
      const inlineLabel = tx("paste.inline", "还原为正文");
      const inlineTitle = tx("paste.inlineTitle", "将这段文本放回输入框正文");
      const collapseLabel = tx("paste.collapse", "收起");
      const editorAria = tx("paste.editorAria", "编辑粘贴文本");

      box.innerHTML = list.map((p) => {
        const open = p.id === expandedId;
        return `<div class="paste-card${open ? " expanded" : ""}" data-paste-id="${esc(p.id)}">
          <div class="paste-head">
            <button type="button" class="paste-toggle" data-paste-toggle="${esc(p.id)}" aria-expanded="${open}" aria-label="${esc(open ? collapseAria : expandAria)}">
              <span class="paste-ico">${icon("file-text")}</span>
              <span class="paste-summary">
                <span class="paste-meta">${esc(metaLabel(p.text))}</span>
                <span class="paste-preview">${esc(previewLine(p.text))}</span>
              </span>
              <span class="paste-chev" aria-hidden="true">${icon("chevron-down")}</span>
            </button>
            <button type="button" class="paste-rm" data-paste-rm="${esc(p.id)}" aria-label="${esc(removeAria)}" title="${esc(removeAria)}">×</button>
          </div>
          ${open ? `<div class="paste-body">
            <textarea class="paste-editor" data-paste-edit="${esc(p.id)}" aria-label="${esc(editorAria)}" spellcheck="false"></textarea>
            <div class="paste-foot">
              <button type="button" class="paste-act" data-paste-inline="${esc(p.id)}" title="${esc(inlineTitle)}">${esc(inlineLabel)}</button>
              <span class="spacer"></span>
              <button type="button" class="paste-act" data-paste-toggle="${esc(p.id)}">${esc(collapseLabel)}</button>
            </div>
          </div>` : ""}
        </div>`;
      }).join("");

      if (expandedId) {
        const expandedCard = list.find((p) => p.id === expandedId);
        const ed = box.querySelector?.(".paste-editor");
        if (ed && expandedCard) {
          // Assign .value directly so HTML textarea parsing never strips a leading newline.
          ed.value = expandedCard.text;
          if (caret && focusEditId === expandedId) {
            ed.focus?.({ preventScroll: true });
            ed.setSelectionRange?.(...caret);
          }
        }
      }
    }

    box.addEventListener("input", (e) => {
      const id = e.target?.dataset?.pasteEdit;
      if (!id) return;
      const owner = active();
      const card = owner?.pastes?.find((p) => p.id === id);
      if (!card) return;
      card.text = normalize(e.target.value);
      const cardEl = e.target.closest?.(".paste-card");
      if (cardEl) {
        const metaEl = cardEl.querySelector(".paste-meta");
        const previewEl = cardEl.querySelector(".paste-preview");
        if (metaEl) metaEl.textContent = metaLabel(card.text);
        if (previewEl) previewEl.textContent = previewLine(card.text);
      }
      saveEdit?.(owner);
    });

    box.addEventListener("keydown", (e) => {
      const id = e.target?.dataset?.pasteEdit;
      if (!id) return;
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        expandedId = null;
        const owner = active();
        draw(owner);
        box.querySelector?.(`[data-paste-toggle="${CSS.escape ? CSS.escape(id) : id}"]`)?.focus?.({ preventScroll: true });
        return;
      }
      if ((e.metaKey || e.ctrlKey) && e.key === "Enter" && !e.shiftKey && !e.isComposing && e.keyCode !== 229) {
        e.preventDefault();
        form.requestSubmit?.();
      }
    });

    box.addEventListener("click", (e) => {
      const btn = e.target?.closest?.("button");
      if (!btn) return;
      const owner = active();
      if (!owner) return;
      owner.pastes ||= [];

      const rmId = btn.dataset?.pasteRm;
      if (rmId) {
        owner.pastes = owner.pastes.filter((p) => p.id !== rmId);
        if (expandedId === rmId) expandedId = null;
        save?.(owner);
        draw(owner);
        return;
      }

      const inlineId = btn.dataset?.pasteInline;
      if (inlineId) {
        const idx = owner.pastes.findIndex((p) => p.id === inlineId);
        if (idx < 0) return;
        const [card] = owner.pastes.splice(idx, 1);
        if (expandedId === inlineId) expandedId = null;
        const nextVal = inlineText(input.value, card.text);
        input.value = nextVal;
        owner.text = nextVal;
        save?.(owner);
        draw(owner);
        grow?.(input);
        input.focus?.({ preventScroll: true });
        input.setSelectionRange?.(nextVal.length, nextVal.length);
        return;
      }

      const toggleId = btn.dataset?.pasteToggle;
      if (toggleId) {
        const opening = expandedId !== toggleId;
        expandedId = opening ? toggleId : null;
        draw(owner);
        if (opening) {
          const ed = box.querySelector?.(".paste-editor");
          ed?.focus?.({ preventScroll: true });
        }
      }
    });

    input.addEventListener("paste", (e) => {
      if (e.defaultPrevented || form._isOptLinked?.()) return;
      const cd = e.clipboardData;
      if (hasClipboardFiles(cd)) return;
      const raw = cd?.getData?.("text/plain");
      if (typeof raw !== "string") return;
      const text = normalize(raw);
      if (!shouldCollapse(text)) return;
      e.preventDefault();
      const owner = active();
      if (!owner) return;
      if (Number.isInteger(input.selectionStart) && Number.isInteger(input.selectionEnd) && input.selectionStart !== input.selectionEnd) {
        const start = input.selectionStart, end = input.selectionEnd;
        const nextVal = input.value.slice(0, start) + input.value.slice(end);
        input.value = nextVal;
        owner.text = nextVal;
        input.setSelectionRange?.(start, start);
        grow?.(input);
      }
      owner.pastes ||= [];
      owner.pastes.push({ id: makeID(), text });
      save?.(owner);
      draw(owner);
    });

    globalThis.DuomuI18n?.onChange?.(() => {
      const owner = active();
      if (owner?.pastes?.length) draw(owner);
    });

    return {
      box,
      draw,
      resetExpanded() { expandedId = null; },
    };
  }

  globalThis.duomuPasteCards = {
    MIN_LINES,
    MIN_CHARS,
    normalize,
    countLines,
    shouldCollapse,
    formatCount,
    previewLine,
    metaLabel,
    hasClipboardFiles,
    format,
    inlineText,
    bindDraft,
  };
})();
