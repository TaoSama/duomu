// Copy a chat message with both the original Markdown and rendered HTML.
// The plain-text flavour keeps the source readable everywhere; the HTML
// flavour carries headings, lists, code blocks and tables into rich editors.
(() => {
  "use strict";

  const MIME_PLAIN = "text/plain";
  const MIME_HTML = "text/html";
  // Rich editors expect an explicit character encoding on the HTML fragment,
  // otherwise non-ASCII text can be decoded with the wrong legacy charset.
  const HTML_PREFIX = '<meta charset="utf-8">';

  // Interactive controls and duplicate preview copies are rendering chrome for
  // the page, not message content. Removing them keeps the pasted fragment a
  // single clean copy of the message.
  const CLIPBOARD_STRIP_SELECTORS = [
    ".md-code-acts",
    ".md-code-fold",
    ".md-table-tools",
    ".rich-actions",
    ".rich-source",
    ".md-table-scroll-hint",
    "[data-code-preview]",
  ];
  const CODE_FULL_SELECTOR = "[data-code-full]";

  // The copied fragment is a fresh re-render rather than the hydrated page DOM,
  // so a rich card's canvas is still empty and its diagram definition only
  // lives in .rich-source. Before that source node is removed, leave a visible
  // plain <pre> with the definition inside the canvas for unhydrated cards.
  // Cards that already carry a rendered graphic keep it and lose only chrome.
  function preserveRichCardSources(rootEl) {
    if (!rootEl || typeof rootEl.querySelectorAll !== "function") return;
    const cards = rootEl.querySelectorAll(".rich-card");
    for (const card of cards) {
      if (!card || typeof card.querySelector !== "function") continue;
      const canvas = card.querySelector(".rich-canvas");
      const source = card.querySelector(".rich-source");
      if (!canvas || !source) continue;
      const graphic = canvas.querySelector?.("svg,img,iframe,canvas");
      const hasRenderedContent = Boolean(graphic) || String(canvas.textContent ?? "").trim() !== "";
      if (hasRenderedContent) continue;
      const sourceText = String(source.textContent ?? "");
      if (!sourceText.trim()) continue;
      const doc = rootEl.ownerDocument || globalThis.document;
      if (!doc || typeof doc.createElement !== "function") continue;
      const pre = doc.createElement("pre");
      // textContent assignment escapes the diagram source; never concatenate HTML.
      pre.textContent = sourceText;
      canvas.appendChild?.(pre);
    }
  }

  // Post-process a parsed fragment root in place. A long code block renders
  // the full code inside a hidden until-found <pre> next to a short preview;
  // the preview is stripped above and the full copy is unlocked here so the
  // clipboard carries exactly one complete code block.
  function stripForClipboard(rootEl) {
    if (!rootEl || typeof rootEl.querySelectorAll !== "function") return rootEl;
    // Must run before any removal: the source fallback reads .rich-source.
    preserveRichCardSources(rootEl);
    const stripSelector = CLIPBOARD_STRIP_SELECTORS.join(",");
    for (const el of rootEl.querySelectorAll(stripSelector)) {
      el.remove?.();
    }
    for (const el of rootEl.querySelectorAll(CODE_FULL_SELECTOR)) {
      el.removeAttribute?.("hidden");
    }
    return rootEl;
  }

  // Parse the rendered HTML into a detached document and strip it there, so the
  // live page DOM is never touched. Anything unexpected (missing DOMParser,
  // parse failure) falls back to the original fragment instead of breaking copy.
  function cleanRichHtml(html) {
    const source = String(html ?? "");
    const ParserCtor = globalThis.DOMParser;
    if (typeof ParserCtor !== "function") return source;
    try {
      const parsed = new ParserCtor().parseFromString(source, "text/html");
      const body = parsed?.body;
      if (!body) return source;
      stripForClipboard(body);
      return body.innerHTML;
    } catch (err) {
      globalThis.console?.warn?.("clean rich html failed:", err);
      return source;
    }
  }

  // The mime -> string map is DOM-free so it can be asserted directly.
  function richMimeMap(text, html) {
    return {
      [MIME_PLAIN]: String(text ?? ""),
      [MIME_HTML]: HTML_PREFIX + String(html ?? ""),
    };
  }

  function buildClipboardPayload(text, html) {
    const BlobCtor = globalThis.Blob;
    const map = richMimeMap(text, html);
    const payload = {};
    for (const mime of [MIME_PLAIN, MIME_HTML]) {
      payload[mime] = new BlobCtor([map[mime]], { type: mime });
    }
    return payload;
  }

  // Legacy path for non-secure contexts and browsers without ClipboardItem.
  // A copy event handler supplies both flavours explicitly: without it the
  // browser would derive plain text from the HTML and drop Markdown syntax.
  // The temporary selection is restored afterwards.
  function copyHtmlViaSelection(text, html) {
    const doc = globalThis.document;
    if (!doc || typeof doc.createElement !== "function" || !doc.body) return false;
    const selection = typeof doc.getSelection === "function" ? doc.getSelection() : null;
    const range = typeof doc.createRange === "function" ? doc.createRange() : null;
    if (!selection || !range) return false;
    const saved = selection.rangeCount ? selection.getRangeAt(0).cloneRange?.() : null;

    const box = doc.createElement("div");
    box.setAttribute("contenteditable", "true");
    box.contentEditable = "true";
    box.style.cssText = "position:fixed;inset-block-start:0;opacity:0;";
    box.innerHTML = String(html ?? "");
    doc.body.appendChild(box);

    let copyHandler = null;
    try {
      box.focus?.();
      range.selectNodeContents(box);
      selection.removeAllRanges();
      selection.addRange(range);
      copyHandler = (ev) => {
        const data = ev.clipboardData;
        if (!data || typeof data.setData !== "function") return;
        const map = richMimeMap(text, html);
        data.setData(MIME_PLAIN, map[MIME_PLAIN]);
        data.setData(MIME_HTML, map[MIME_HTML]);
        ev.preventDefault?.();
      };
      doc.addEventListener?.("copy", copyHandler);
      return typeof doc.execCommand === "function" && Boolean(doc.execCommand("copy"));
    } finally {
      if (copyHandler) doc.removeEventListener?.("copy", copyHandler);
      box.remove?.();
      try {
        selection.removeAllRanges();
        if (saved) selection.addRange(saved);
      } catch (err) {
        globalThis.console?.warn?.("restore clipboard selection failed:", err);
      }
    }
  }

  // Last resort: plain text through the same hidden-textarea sequence used by
  // the Markdown-only copy path.
  function copyPlainText(text) {
    const doc = globalThis.document;
    if (!doc || typeof doc.createElement !== "function" || !doc.body) return false;
    const ta = doc.createElement("textarea");
    ta.value = String(text ?? "");
    ta.setAttribute("readonly", "");
    ta.style.cssText = "position:fixed;inset-block-start:0;opacity:0;";
    doc.body.appendChild(ta);
    try {
      ta.select?.();
      return typeof doc.execCommand === "function" && Boolean(doc.execCommand("copy"));
    } finally {
      ta.remove?.();
    }
  }

  async function copyRich(text, html) {
    const g = globalThis;
    // Clean once before any payload is built so every fallback tier shares the
    // same single, control-free fragment. Plain text stays the raw Markdown.
    const clean = cleanRichHtml(html);
    const nav = g.navigator;
    const win = g.window;
    if (nav?.clipboard?.write && win?.isSecureContext && g.ClipboardItem && g.Blob) {
      try {
        const payload = buildClipboardPayload(text, clean);
        await nav.clipboard.write([new g.ClipboardItem(payload)]);
        return true;
      } catch (err) {
        g.console?.warn?.("rich clipboard write failed:", err);
      }
    }
    try {
      if (copyHtmlViaSelection(text, clean)) return true;
    } catch (err) {
      g.console?.warn?.("rich selection copy failed:", err);
    }
    try {
      return copyPlainText(text);
    } catch (err) {
      g.console?.warn?.("plain clipboard copy failed:", err);
      return false;
    }
  }

  const api = {
    richMimeMap,
    buildClipboardPayload,
    copyRich,
    CLIPBOARD_STRIP_SELECTORS,
    stripForClipboard,
    cleanRichHtml,
  };
  globalThis.duomuClipboard = api;
  if (globalThis.window && globalThis.window !== globalThis) {
    globalThis.window.duomuClipboard = api;
  }
})();
