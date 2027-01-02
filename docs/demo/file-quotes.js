(() => {
  "use strict";

  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const { esc } = duomuMarkdown;
  const { headingOf, matchHTML, validSelection } = duomuHTMLSelection;
  const CHANNEL = "duomu-file-quotes";

  const lineLabel = (a, b) => a === b ? tx("qt.lineSingle", "第 {a} 行", { a }) : tx("qt.lineRange", "第 {a}–{b} 行", { a, b });
  // A Feishu document is quoted by its section; a Feishu sheet by its rows.
  const where = (q) => q.kind === "lark" && !q.sheet
    ? q.heading ? tx("qt.section", "「{heading}」一节", { heading: q.heading }) : tx("qt.larkBody", "正文")
    : q.a ? lineLabel(q.a, q.b) : tx("qt.section", "「{heading}」一节", { heading: q.heading || tx("qt.reportFallback", "报告") });
  const versionLabel = (q) => q.partial ? tx("qt.previewTag", "{ver}（预览）", { ver: q.version }) : q.version;
  // Wire format sent to agents and parsed back by renderSent stays canonical.
  const wireWhere = (q) => q.kind === "lark" && !q.sheet ? (q.heading ? `「${q.heading}」一节` : "正文")
    : q.a ? (q.a === q.b ? `第 ${q.a} 行` : `第 ${q.a}–${q.b} 行`) : `「${q.heading || "报告"}」一节`;
  const wireVersionLabel = (q) => q.partial ? `${q.version}（预览）` : q.version;
  const timeLabel = (() => {
    let fmt, fmtTz = "";
    return (at) => {
      const d = new Date(at);
      if (isNaN(d)) return "Invalid Date";
      const tz = globalThis.window?.duomuTime?.localTimeZone?.() ?? new Intl.DateTimeFormat().resolvedOptions?.()?.timeZone ?? "";
      if (!fmt || fmtTz !== tz) {
        fmtTz = tz;
        fmt = new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
      }
      return fmt.format(d);
    };
  })();
  const fileKey = (q) => JSON.stringify([q.machine, q.path]);
  const version = async (blob) => {
    if (!crypto.subtle) return "";
    const hash = await crypto.subtle.digest("SHA-256", await blob.arrayBuffer());
    return Array.from(new Uint8Array(hash).subarray(0, 4), (b) => b.toString(16).padStart(2, "0")).join("").slice(0, 7);
  };
  const format = (quotes, extra = "", { preserveExtra = false } = {}) => {
    if (!quotes.length) return extra;
    return quotes.map((q, i) =>
      (q.kind === "chat" ? `[引用 ${i + 1}] 聊天消息 ${q.entry} · ${q.who} · ${timeLabel(q.at)}\n` :
      q.kind === "lark" ? `[引用 ${i + 1}] ${q.node}《${q.title}》 · ${wireWhere(q)} · ${q.url}（${timeLabel(q.at)} 读取）\n` :
      `[引用 ${i + 1}] ${q.node}:${q.path} · ${wireWhere(q)} · 版本 ${wireVersionLabel(q)} · 机器 ${q.machine || "本机"}（${timeLabel(q.at)} 读取）\n`) +
      q.text.split("\n").map((l) => "> " + l).join("\n") + (q.note?.trim() ? "\n意见：" + q.note.trim() : "")
    ).concat(extra.trim() ? [preserveExtra ? extra : extra.trim()] : []).join("\n\n");
  };

  function parseSent(text) {
    const quotes = [];
    // Remote-hub machine ids carry the hub key tag ("node-a!hub-a", or "!hub-a"
    // for that hub's local machine); hub keys reject !/?#&@ and whitespace.
    const header = /^\[引用 \d+\] ([^\n]+) · (第 \d+(?:–\d+)? 行|「[^\n]+」一节) · 版本 ([0-9a-f]{7})(?:（预览）)?(?: · 机器 ([0-9a-z-]+(?:![^!\s/?#&@]+)?|![^!\s/?#&@]+|本机))?（[^\n]+ 读取）\n/;
    const chatHeader = /^\[引用 \d+\] 聊天消息 ([a-zA-Z0-9_-]+) · ([^\r\n]+) · ([^\r\n]+)\r?\n/;
    // Any Feishu kind label (no colon, unlike a file's "<node>:<path>"); the
    // title may itself contain 》, so it runs to the last 》 before the location.
    const larkHeader = /^\[引用 \d+\] ([^\n《:]+)《([^\n]*)》 · (第 \d+(?:–\d+)? 行|「[^\n]+」一节|正文) · (https:\/\/[^\s（]+)（[^\n]+ 读取）\r?\n/;
    while (text) {
      const chat = chatHeader.exec(text), lark = !chat && larkHeader.exec(text);
      const h = chat || lark || header.exec(text);
      if (!h) break;
      const raw = /^(?:> [^\n]*(?:\n|$))+/.exec(text.slice(h[0].length));
      if (!raw) break;
      const snippet = raw[0].replace(/\n$/, "").replace(/^> /gm, "");
      text = text.slice(h[0].length + raw[0].length);
      const note = /^意见：([^\n]*)(?:\n|$)/.exec(text);
      if (note) text = text.slice(note[0].length);
      text = text.replace(/^\n/, "");
      const label = chat ? h[2] : lark ? h[2] || h[1] : h[1].split("/").pop();
      quotes.push({
        kind: chat ? "chat" : lark ? "lark" : "file", label,
        location: chat ? h[3] : lark ? h[3] : h[2], snippet, note: note?.[1],
        entry: chat ? h[1] : "", url: lark ? h[4] : "",
        file: chat || lark ? null : { source: h[1], version: h[3], machine: h[4] },
      });
    }
    return { text, quotes };
  }

  // Read the same plain text the agent sees, before the attachment renderer runs.
  function renderSent(rawText) {
    const { text, quotes } = parseSent(rawText);
    // Wire header is "<node>:<path>"; machine resolution happens at click time,
    // the rendered link only carries what the text header can prove.
    const splitSource = (raw) => {
      const i = raw.indexOf(":");
      return i <= 0 ? { node: "", path: raw } : { node: raw.slice(0, i), path: raw.slice(i + 1) };
    };
    const html = quotes.map(({ kind, label, location, snippet, note, entry, url, file }) => {
      const locLabel = (raw) => {
        if (!globalThis.DuomuI18n?.isEn?.()) return raw;
        const lm = /^第 (\d+)(?:–(\d+))? 行$/.exec(raw);
        if (lm) return lm[2] ? lineLabel(lm[1], lm[2]) : lineLabel(lm[1], lm[1]);
        const sm = /^「([^\n]+)」一节$/.exec(raw);
        if (sm) return tx("qt.section", "「{heading}」一节", { heading: sm[1] });
        if (raw === "正文") return tx("qt.larkBody", "正文");
        return raw;
      };
      let source;
      if (kind === "lark") {
        source = `<a class="re-who" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${esc(label)} · ${esc(locLabel(location))}</a>`;
      } else if (kind === "chat") {
        const aria = tx("qt.viewOrigMsg", "查看 {who} {time} 的原消息", { who: label, time: location });
        source = `<a class="re-who" href="#" data-chat-source="${esc(entry)}" aria-label="${esc(aria)}">${esc(label)} · ${esc(location)}</a>`;
      } else {
        const src = splitSource(file.source);
        const lineMatch = /^第 (\d+)(?:–(\d+))? 行$/.exec(location);
        // Only the machine id field proves identity; a display name alone never does.
        const machineAttr = file.machine === undefined ? "" : ` data-cite-machine="${esc(file.machine === "本机" ? "" : file.machine)}"`;
        const cite = ` data-cite-node="${esc(src.node)}" data-cite-path="${esc(src.path)}" data-cite-version="${esc(file.version)}"`
          + machineAttr
          + (lineMatch ? ` data-cite-a="${lineMatch[1]}" data-cite-b="${lineMatch[2] || lineMatch[1]}"` : "")
          + ` data-cite-excerpt="${esc(snippet).replace(/\n/g, "&#10;")}"`;
        source = `<a class="re-who" href="#"${cite}>${esc(label)} · ${esc(locLabel(location))}</a>`;
      }
      const preview = `<span class="q-t">${source}<span class="q-excerpt">${esc(snippet.replace(/\s+/g, " "))}</span></span>`;
      const noteHTML = note === undefined ? "" : `<span class="q-r">${esc(note)}</span>`;
      return `<div class="re${kind === "chat" ? " chat-quote-sent" : ""}" title="${esc(snippet)}">${preview}${noteHTML}</div>`;
    }).join("");
    return { text, html: html ? `<div class="qs">${html}</div>` : "" };
  }

  // Text of every source row in rendered code order; the row-number gutter is
  // a sibling cell and never enters .fv-code-text.
  function codeLineTexts(root) {
    const rows = root?.querySelectorAll?.(".fv-line[data-source-line]");
    if (rows && rows.length) return Array.from(rows, (row) => row.querySelector(".fv-code-text")?.textContent ?? "");
    return (root?.textContent ?? "").split("\n");
  }

  const RICH_CHROME = ".md-code-bar, .md-code-fold, .md-table-tools, .md-table-scroll-hint, .rich-actions";
  const nodeEl = (node) => node?.nodeType === Node.ELEMENT_NODE ? node : node?.parentElement;
  function selectionIn(root, selection) {
    if (!root || !selection?.rangeCount || selection.isCollapsed) return null;
    const range = selection.getRangeAt(0);
    if (!root.contains(range.startContainer) || !root.contains(range.endContainer)) return null;
    if (nodeEl(range.startContainer)?.closest?.(RICH_CHROME) && nodeEl(range.endContainer)?.closest?.(RICH_CHROME)) return null;
    const lineAt = (node, offset, end) => {
      const el = nodeEl(node);
      const marked = el.closest("[data-source-line]");
      if (marked && root.contains(marked)) {
        const lineNo = +(end ? marked.dataset.sourceEnd || marked.dataset.sourceLine : marked.dataset.sourceLine);
        // Ending exactly at the start of a code row selects nothing on that
        // row (the boundary sits at the previous row's line break), so the
        // closing line is the row before it. Markdown rows keep sourceEnd.
        if (end && marked.classList?.contains?.("fv-line")) {
          const codeText = marked.querySelector?.(".fv-code-text");
          if (codeText && codeText.contains(node)) {
            // Validate the boundary against this container before probing: an
            // element endpoint can carry an offset past its child count.
            const maxOffset = node.nodeType === Node.TEXT_NODE ? node.data.length : node.childNodes.length;
            if (Number.isInteger(offset) && offset >= 0 && offset <= maxOffset) {
              const probe = document.createRange();
              probe.selectNodeContents(codeText);
              probe.setEnd(node, offset);
              if (probe.toString().length === 0) return Math.max(1, lineNo - 1);
            }
          }
        }
        return lineNo;
      }
      if (root.matches("pre, code")) {
        const prefix = document.createRange();
        prefix.selectNodeContents(root);
        prefix.setEnd(node, offset);
        const text = prefix.toString();
        return text.split("\n").length - (end && text.endsWith("\n") ? 1 : 0);
      }
      const child = el.childNodes[offset + (end ? -1 : 0)];
      if (child?.nodeType === Node.ELEMENT_NODE) {
        const hits = child.matches("[data-source-line]") ? [child] : child.querySelectorAll("[data-source-line]");
        const hit = end ? hits[hits.length - 1] : hits[0];
        if (hit) return +(end ? hit.dataset.sourceEnd || hit.dataset.sourceLine : hit.dataset.sourceLine);
      }
      return 0;
    };
    // Use the browser's selection formatting, including table and paragraph boundaries.
    const text = selection.toString();
    const a = lineAt(range.startContainer, range.startOffset, false);
    const b = lineAt(range.endContainer, range.endOffset, true);
    return text.trim() && a ? { a, b: Math.max(a, b), text, rect: range.getBoundingClientRect() } : null;
  }

  function bindSelection({ getView, current, copy, add, changed, icon, promptAction }) {
    const bar = document.createElement("div");
    bar.className = "qbar";
    bar.hidden = true;
    bar.setAttribute("role", "toolbar");
    bar.setAttribute("data-i18n-aria", "qt.toolbarAria");
    bar.setAttribute("aria-label", tx("qt.toolbarAria", "选中的原文"));
    bar.innerHTML = `<span class="q-where"></span><span class="q-sep"></span>
      <button type="button" data-quote-copy>${icon("copy")}<span data-i18n="common.copy">${tx("common.copy", "复制")}</span></button><button type="button" class="q-main">${icon("quote")}<span data-i18n="qt.quoteToInput">${tx("qt.quoteToInput", "引用到输入框")}</span></button>`;
    document.body.append(bar);
    let pending = null, gutter = null, timer, committing = false;
    const coarseMQ = typeof matchMedia === "function" ? matchMedia("(pointer: coarse)") : null;
    const hoverNoneMQ = typeof matchMedia === "function" ? matchMedia("(hover: none)") : null;
    let lastPointerType = "";
    const shouldDock = () => {
      if (lastPointerType === "touch") return true;
      if (lastPointerType === "mouse") return false;
      return !!(coarseMQ?.matches || hoverNoneMQ?.matches);
    };
    const hide = () => { pending?.band?.remove(); if (!pending) return; pending = null; bar.hidden = true; bar.classList.remove("is-docked"); changed(); };
    function show(sel, cur, band) {
      pending?.band?.remove();
      pending = { ...sel, cur, band, docked: shouldDock() };
      const shortcuts = window.duomuPromptButtons;
      bar.querySelector(".prompt-buttons-selection")?.remove();
      if (shortcuts && promptAction) bar.insertAdjacentHTML("beforeend",
        shortcuts.buttons(shortcuts.selectionActions(cur.kind === "lark" ? "doc" : "file"), "selection"));
      bar.querySelector(".q-where").textContent = where(sel) + (sel.html && sel.a ? tx("qt.matchedSource", "（按原文匹配）") : "");
      bar.hidden = false;
      changed();
      move();
    }
    function move() {
      if (!pending) return;
      const { rect, cur, band, html } = pending;
      const body = cur.body.getBoundingClientRect();
      const frame = html && cur.frame.getBoundingClientRect();
      const r = band?.getBoundingClientRect() || (frame ? {
        left: frame.left + rect.left, right: frame.left + rect.right,
        top: frame.top + rect.top, bottom: frame.top + rect.bottom,
      } : pending.range?.getBoundingClientRect() || rect);
      const clip = (cur.body.closest("#rv-scroller") || cur.body).getBoundingClientRect();
      if (r.bottom < Math.max(clip.top, 0) || r.top > Math.min(clip.bottom, innerHeight)) { bar.hidden = true; return; }
      bar.hidden = false;
      const docked = !!pending.docked;
      bar.classList.toggle("is-docked", docked);
      if (docked) {
        const left = Math.max(8, body.left + 8);
        const right = Math.min(innerWidth - 8, body.right - 8);
        bar.style.left = Math.round(left) + "px";
        bar.style.width = Math.max(120, Math.round(right - left)) + "px";
        bar.style.top = "";
        return;
      }
      bar.style.width = "";
      const x = (Math.max(r.left, body.left) + Math.min(r.right, body.right)) / 2;
      const left = Math.max(8, body.left + 8);
      const right = Math.min(innerWidth, body.right) - bar.offsetWidth - 8;
      bar.style.left = Math.max(8, Math.min(Math.max(left, x - bar.offsetWidth / 2), right)) + "px";
      const top = r.top - bar.offsetHeight - 8;
      bar.style.top = (top >= clip.top ? top : Math.min(r.bottom + 8, innerHeight - bar.offsetHeight - 8)) + "px";
    }
    const read = () => {
      if (bar.contains(document.activeElement) || document.activeElement?.closest(".qt-row, .qt-menu")) return;
      const cur = current();
      if (!cur?.version) return hide();
      const selection = getSelection();
      const picked = selectionIn(cur.root, selection);
      if (!picked) { if (!gutter && !pending?.html) hide(); return; }
      gutter = null;
      const isCode = cur.root.closest(".fv-code");
      if (isCode) {
        picked.copyText = picked.text;
        picked.text = cur.lines.slice(picked.a - 1, picked.b).join("\n");
      }
      picked.range = selection.getRangeAt(0);
      if (cur.kind === "lark") Object.assign(picked, cur.quoteAt(picked.a));
      show(picked, cur);
    };
    document.addEventListener("selectionchange", () => { clearTimeout(timer); timer = setTimeout(read, 90); });
    document.addEventListener("scroll", () => { if (!bar.hidden || pending) move(); }, { capture: true, passive: true });
    addEventListener("resize", move);
    document.addEventListener("pointerdown", (e) => {
      const cur = current();
      if (e.isPrimary && e.button === 0 && e.pointerType && cur?.body?.contains?.(e.target)) lastPointerType = e.pointerType;
      if (pending && !e.target.closest(".qbar, .qt-row, .qt-menu, .fv-ln")) { gutter = null; hide(); }
    });
    document.addEventListener("touchstart", (e) => {
      if (current()?.body?.contains?.(e.target)) lastPointerType = "touch";
    }, { capture: true, passive: true });
    document.addEventListener("click", (e) => {
      const button = e.target.closest(".fv-ln button");
      const cur = current();
      if (!cur?.version || !button || !cur.body.contains(button)) return;
      const previous = button.closest(".fv-code")?.querySelector('[tabindex="0"]');
      if (previous) previous.tabIndex = -1;
      button.tabIndex = 0;
      const n = +button.textContent;
      if (!e.shiftKey || gutter?.cur !== cur) gutter = { n, cur };
      const a = Math.min(n, gutter.n), b = Math.max(n, gutter.n);
      getSelection().removeAllRanges();
      const band = lineBand(cur, a, b);
      show({ a, b, text: cur.lines.slice(a - 1, b).join("\n"), rect: button.getBoundingClientRect() }, cur, band);
    });
    document.addEventListener("keydown", (e) => {
      const button = e.target.closest(".fv-ln button");
      if (!button || (e.key !== "ArrowDown" && e.key !== "ArrowUp")) return;
      const row = button.closest(".fv-line");
      const nextRow = e.key === "ArrowDown" ? row?.nextElementSibling : row?.previousElementSibling;
      const next = nextRow?.querySelector("button");
      if (!next) return;
      e.preventDefault();
      button.tabIndex = -1;
      next.tabIndex = 0;
      next.focus();
    });
    addEventListener("message", (e) => {
      const cur = current(), report = cur?.report;
      if (!report || e.source !== report.contentWindow || e.origin !== "null") return;
      if (cur.scopedHTML && e.data?.type === "collie-file-version" && /^[0-9a-f]{7}$/.test(e.data.version)) {
        cur.setVersion(e.data.version);
        changed();
        return;
      }
      if (!cur.version || e.data?.type !== "collie-file-selection") return;
      const s = e.data.selection;
      if (!s) { if (pending?.html) hide(); return; }
      if (!validSelection(s)) return;
      const heading = headingOf(s);
      const lines = cur.scopedHTML ? { a: s.a, b: s.b } : matchHTML(cur.source, s.text, heading);
      if (!Number.isInteger(lines.a) || !Number.isInteger(lines.b) || lines.a < 0 || lines.b < lines.a) return;
      show({ ...lines, text: s.text, heading, html: true, rect: s }, cur);
    });
    bar.addEventListener("mousedown", (e) => e.preventDefault());
    bar.addEventListener("click", async (e) => {
      if (!e.target.closest("button") || !pending || committing) return;
      committing = true;
      const { cur, text, a, b, heading, copyText, kind, url, sheet } = pending;
      try {
        const prompt = e.target.closest("[data-prompt-button]");
        const fileQuote = { a, b, heading, text, version: cur.version, partial: cur.partial, node: cur.node,
          path: cur.path, machine: cur.machine, at: cur.at, code: cur.code,
          ...(kind === "lark" && { kind, url, sheet, title: cur.title, label: cur.label }) };
        if (prompt) await promptAction(prompt.dataset.promptButton, text, fileQuote, getView());
        else if (e.target.closest("[data-quote-copy]")) await copy(copyText || text, tx("qt.copiedSelected", "已复制选中的文字"));
        else await add(fileQuote, getView());
        if (pending?.cur === cur && pending.text === text) {
          gutter = null;
          hide();
          getSelection().removeAllRanges();
        }
      } catch (err) {
        cur.onError(err);
      } finally { committing = false; }
    });
    return { clear: () => { gutter = null; hide(); }, pending: () => pending };
  }

  function lineBand(cur, a, b, done = false) {
    const rows = cur.body.querySelectorAll(".fv-line");
    const first = rows[a - 1], last = rows[b - 1];
    if (!first || !last) return null;
    const host = first.closest(".fv-code") || first.parentElement;
    const el = document.createElement("div");
    el.className = "q-band" + (done ? " done" : "");
    const start = first.getBoundingClientRect().top;
    el.style.top = start - host.getBoundingClientRect().top + "px";
    el.style.height = last.getBoundingClientRect().bottom - start + "px";
    host.append(el);
    return el;
  }

  const badgeHost = (el) => el.cells?.[0]
    || (el.matches?.(".rich-kpi > div") ? el.querySelector("dt") : null)
    || (el.matches?.(".rich-timeline > li") ? el.querySelector("strong") : null)
    || (el.matches?.("figure.rich-card") ? el.querySelector("figcaption > span") : null)
    || el;

  function mark(cur, quotes) {
    cur.body.querySelectorAll(".q-on").forEach((el) => el.classList.remove("q-on"));
    cur.body.querySelectorAll(".q-num, .q-band.done").forEach((el) => el.remove());
    quotes.forEach((q, i) => {
      if (fileKey(q) !== fileKey(cur) || q.version !== cur.version) return;
      if (cur.code) { lineBand(cur, q.a, q.b, true); return; }
      const hits = [...cur.body.querySelectorAll("[data-source-line]")].filter((el) =>
        +el.dataset.sourceLine <= q.b && +(el.dataset.sourceEnd || el.dataset.sourceLine) >= q.a);
      hits.forEach((el, j) => {
        el.classList.add("q-on");
        if (j) return;
        const badge = document.createElement("span");
        badge.className = "q-num";
        badge.dataset.number = i + 1;
        badge.setAttribute("aria-hidden", "true");
        badgeHost(el).prepend(badge);
      });
    });
  }

  function bindDraft(form, input, active, { name, changed, save, open, toast, narrowMQ }) {
    const box = document.createElement("div");
    box.className = "qd";
    box.hidden = true;
    const cbox = form.querySelector(".cbox");
    const anchor = cbox?.querySelector?.(".opt-link-bar") || cbox?.querySelector?.(".topic-draft");
    if (anchor?.after) anchor.after(box);
    else cbox.prepend(box);
    const mainChat = form.id === "super-composer";
    const quotePlaceholder = () => mainChat && narrowMQ.matches ? tx("qt.placeholderMobile", "整体还想说的（可不填）") : tx("qt.placeholderDesktop", "整体还想说的（可不填），Enter 发送");
    let placeholder = input.placeholder;
    let override = "";
    const syncPlaceholder = () => {
      if (input.placeholder !== override) placeholder = input.placeholder;
      override = box.hidden ? "" : quotePlaceholder();
      input.placeholder = override || placeholder;
    };
    let summaryOpen = false;
    const syncToggle = () => {
      if (!mainChat) return;
      box.classList.toggle("chat-quotes-open", summaryOpen);
      box.querySelector(".chat-quote-toggle")?.setAttribute("aria-expanded", String(summaryOpen));
    };
    const scrollWithinDraft = (target) => {
      const rows = target?.closest(".qd-rows");
      if (!mainChat || !rows) return;
      const scroll = narrowMQ.matches ? rows : box;
      const r = target.getBoundingClientRect(), clip = scroll.getBoundingClientRect();
      if (r.height >= clip.height || r.top < clip.top) scroll.scrollTop += r.top - clip.top;
      else if (r.bottom > clip.bottom) scroll.scrollTop += r.bottom - clip.bottom;
    };
    const reveal = (id) => {
      summaryOpen = true;
      syncToggle();
      const note = box.querySelector(`[data-id="${id}"]`);
      scrollWithinDraft(note?.closest(".qd-it"));
    };
    if (mainChat) {
      box.classList.add("chat-quotes-draft");
      narrowMQ.addEventListener("change", syncPlaceholder);
      window.visualViewport?.addEventListener("resize", () => requestAnimationFrame(() => {
        if (box.contains(document.activeElement)) scrollWithinDraft(document.activeElement);
      }));
      box.addEventListener("focusin", (e) => {
        if (e.target.matches(".qd-note")) requestAnimationFrame(() => scrollWithinDraft(e.target));
      });
    }
    function draw(draft) {
      const list = draft.quotes;
      const focused = box.contains(document.activeElement) && document.activeElement;
      const id = focused?.dataset?.id;
      const caret = focused?.tagName === "INPUT" ? [focused.selectionStart, focused.selectionEnd] : null;
      box.hidden = !list.length;
      if (!list.length) summaryOpen = false;
      const countText = tx("qt.count", "{n} 段引用", { n: list.length });
      const removeOneLabel = esc(tx("qt.removeOneAria", "移除这段引用"));
      box.innerHTML = list.length ? `<div class="qd-head"><b class="qd-count">${countText}</b>${mainChat ? `<button type="button" class="chat-quote-toggle" aria-controls="chat-quote-drafts">${countText} ${duomuIcons.svg("chevron-down")}</button>` : ""}<span class="qd-destination">${esc(tx("qt.dest", "· 发到「{name}」", { name: name() }))}</span><span class="spacer"></span><button type="button" data-q-remove>${tx("qt.removeAll", "全部移除")}</button></div><div class="qd-rows"${mainChat ? ' id="chat-quote-drafts"' : ""}>` + list.map((q, i) => `
        <div class="qd-it">
          <div class="qd-src"><span class="n">${i + 1}</span>${q.kind === "chat" ?
            `<a class="f chat-quote-source" href="#" data-chat-source="${esc(q.entry)}" aria-label="${esc(tx("qt.viewOrigMsg", "查看 {who} {time} 的原消息", { who: q.who, time: timeLabel(q.at) }))}">${esc(q.who)} · ${timeLabel(q.at)}</a>` :
            q.kind === "lark" ? `<span class="f">${esc(q.title || q.node)}</span><span class="m" title="${esc(q.url + " · " + timeLabel(q.at))}">${esc(where(q))} · ${esc(q.label || q.node)}</span>` :
            `<span class="f">${esc(q.path.split("/").pop())}</span><span class="m" title="${esc(q.node + " · " + q.path + " · " + versionLabel(q) + " · " + timeLabel(q.at))}">${esc(where(q))} · ${esc(q.node)} · ${esc(versionLabel(q))}</span>`}<span class="spacer"></span><button type="button" data-q-remove="${q.id}" aria-label="${removeOneLabel}" title="${removeOneLabel}">×</button></div>
          <div class="qd-q${q.code ? " mono-q" : ""}${list.length > 1 ? " one" : ""}">${esc(q.text)}</div>
          ${q.latest && q.latest !== q.version ? `<div class="qd-warn">${esc(tx("qt.staleWarn", "文件在你引用后更新了（{old} → {next}）。发出去的仍是你看到的那版原文。", { old: q.version, next: q.latest }))}<button type="button" data-q-open="${q.id}">${tx("qt.viewNewer", "看新版")}</button></div>` : ""}
          <input class="qd-note" data-id="${q.id}" placeholder="${esc(mainChat ? tx("qt.notePhMain", "写意见（可不填）") : tx("qt.notePhOther", "这段要改什么（可不填）"))}" value="${esc(q.note || "")}" aria-label="${esc(tx("qt.noteAria", "对第 {n} 段的意见", { n: i + 1 }))}">
        </div>`).join("") + "</div>" : "";
      syncToggle();
      syncPlaceholder();
      if (caret && id) {
        const note = box.querySelector(`[data-id="${id}"]`);
        note?.focus({ preventScroll: true });
        note?.setSelectionRange(...caret);
      }
    }
    box.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && e.target.matches(".qd-note") && !e.isComposing && e.keyCode !== 229) e.preventDefault();
    });
    box.addEventListener("input", (e) => {
      const owner = active();
      const q = owner.quotes.find((q) => q.id === e.target.dataset.id);
      if (q) { q.note = e.target.value; save(owner); }
    });
    box.addEventListener("click", (e) => {
      const owner = active(), btn = e.target.closest("button");
      if (!btn) return;
      if (mainChat && btn.matches(".chat-quote-toggle")) {
        summaryOpen = !summaryOpen;
        syncToggle();
        return;
      }
      if (btn.dataset.qOpen) {
        const q = owner.quotes.find((q) => q.id === btn.dataset.qOpen);
        if (q) open(q);
        return;
      }
      const id = btn.dataset.qRemove;
      if (id === undefined) return;
      const old = owner.quotes;
      owner.quotes = id ? old.filter((q) => q.id !== id) : [];
      save(owner);
      draw(owner);
      changed();
      if (!id) toast(tx("qt.removedToast", "已移除 {n} 段引用", { n: old.length }), "", { action: { label: tx("qt.undo", "撤销"), onClick: () => {
        owner.quotes = old.concat(owner.quotes);
        save(owner);
        if (active() === owner) draw(owner);
        changed();
      } } });
    });
    return { draw, reveal, focus: (id) => box.querySelector(`[data-id="${id}"]`)?.focus({ preventScroll: true }) };
  }

  const validQuote = (q) => q && /^[0-9a-f]{7}$/.test(q.version) &&
    ["node", "path", "machine", "at", "text"].every((k) => typeof q[k] === "string") &&
    Number.isInteger(q.a) && Number.isInteger(q.b) && q.a >= 0 && q.b >= q.a &&
    (q.heading === undefined || typeof q.heading === "string") && Number.isFinite(Date.parse(q.at));

  function relay(tab, receive) {
    if (!window.BroadcastChannel) return async () => false;
    const channel = new BroadcastChannel(CHANNEL);
    const waiting = new Map();
    channel.onmessage = async ({ data: m }) => {
      if (!m || typeof m.id !== "string") return;
      if (m.type === "add" && m.to === tab && Number.isFinite(m.until) && m.until >= Date.now()) {
        try {
          if (await receive(m.quote, m.target, m.until, m.meta)) channel.postMessage({ type: "received", id: m.id, from: tab });
        } catch (err) { console.warn("接收文件引用：", err); }
      }
      if (m.type === "received") {
        const request = waiting.get(m.id);
        if (request?.to === m.from) request.finish(true);
      }
    };
    return (to, target, quote, meta) => {
      if (!to || !target || to === tab) return Promise.resolve(false);
      return new Promise((resolve) => {
        const id = crypto.getRandomValues(new Uint32Array(4)).join("-"), ms = 800;
        const finish = (ok) => { clearTimeout(timer); waiting.delete(id); resolve(ok); };
        const timer = setTimeout(() => finish(false), ms);
        waiting.set(id, { to, finish });
        channel.postMessage({ type: "add", id, to, target, quote, meta, until: Date.now() + ms });
      });
    };
  }

  window.duomuFileQuotes = { bindDraft, bindSelection, codeLineTexts, fileKey, format, mark, parseSent, relay, renderSent, selectionIn, validQuote, version, versionLabel, where };
})();
