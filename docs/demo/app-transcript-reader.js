/* Agent session full-text search (single-session + cross-session) and
   side-by-side / mobile bottom-sheet read-only context reader. */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openTranscriptSearch() { return openTranscriptSearch; },
    get openCrossSessionSearch() { return openCrossSessionSearch; },
    get closeTranscriptReader() { return closeTranscriptReader; },
    get closeTranscriptSearch() { return closeAllSearchBars; },
  };

  const model = globalThis.duomuTranscriptSearchModel;
  if (!model || typeof document === "undefined") return;

  const $ = (s, el) => (0, shared.$)(s, el);
  const $$ = (s, el) => (0, shared.$$)(s, el);
  const esc = (s) => (0, shared.esc)(s);
  const ico = (name) => (0, shared.ico)(name);
  const tx = (key, fallback, vars) => shared.tx(key, fallback, vars);
  const isMac = /Mac|iPhone|iPad/.test(navigator.platform || "");
  const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

  const isDuomuMainView = () => {
    const el = $("#v-duomu");
    return !!(el && !el.hidden);
  };
  const mainChatHref = () => $("#nav-duomu")?.getAttribute("href") || "#/";
  const readerModalMQ = matchMedia("(max-width: 1000px)");
  const shouldUseModalReader = () => readerModalMQ.matches || !!(0, shared.narrow)?.();

  // ───────────────────────────── Context Reader DOM (<dialog class="sheet transcriptpane">)
  const appEl = $("#app");
  const fileView = $("#file-view");
  let readerEl = $("#transcript-view");
  if (appEl && !readerEl) {
    const html = `<dialog class="sheet transcriptpane" id="transcript-view" aria-labelledby="tr-title">
      <div class="fv-grip" id="tr-grip" title="${esc(tx("common.dragResize", "拖动调整宽度"))}"></div>
      <div class="tr-inner">
        <header class="tr-head">
          <button type="button" class="icon-btn fv-back" id="tr-back" aria-label="${esc(tx("tsearch.readerBack", "返回结果"))}" title="${esc(tx("tsearch.readerBack", "返回结果"))}">${ico("chevron-left")}</button>
          <div class="tr-head-title">
            <div class="tr-head-name"><h3 id="tr-title" tabindex="-1"></h3><span class="fv-lang" id="tr-engine" hidden></span></div>
            <div class="tr-head-meta mono" id="tr-meta"></div>
          </div>
          <div class="tr-step" id="tr-step" hidden>
            <button type="button" class="icon-btn fv-act-btn" id="tr-prev" aria-label="${esc(tx("tsearch.readerPrev", "上一条命中"))}" title="${esc(tx("tsearch.readerPrev", "上一条命中"))}">${ico("chevron-up")}</button>
            <span class="tr-step-pos" id="tr-step-pos"></span>
            <button type="button" class="icon-btn fv-act-btn" id="tr-next" aria-label="${esc(tx("tsearch.readerNext", "下一条命中"))}" title="${esc(tx("tsearch.readerNext", "下一条命中"))}">${ico("chevron-down")}</button>
          </div>
          <button type="button" class="icon-btn fv-act-btn" id="tr-close" aria-label="${esc(tx("common.close", "关闭"))}" title="${esc(tx("common.close", "关闭"))}">${ico("x")}</button>
        </header>
        <div class="tr-subbar" id="tr-subbar">
          <span class="tr-subbar-meta" id="tr-subbar-meta"></span>
          <button type="button" class="btn small ghost" id="tr-raw-toggle" aria-pressed="false"></button>
        </div>
        <div class="tr-body" id="tr-body" tabindex="-1"></div>
        <footer class="tr-foot">
          <span class="tr-foot-hint" id="tr-foot-hint">${esc(tx("tsearch.readerFootHint", "只读原文窗口 · 保留左侧阅读位置"))}</span>
          <div class="tr-foot-acts">
            <button type="button" class="btn small" id="tr-copy-btn">${esc(tx("tsearch.copyExcerpt", "复制摘录"))}</button>
            <button type="button" class="btn small primary" id="tr-locate-btn">${esc(tx("tsearch.locateInSession", "在原会话定位"))}</button>
          </div>
        </footer>
      </div>
    </dialog>`;
    if (fileView && fileView.parentElement === appEl) fileView.insertAdjacentHTML("afterend", html);
    else appEl.insertAdjacentHTML("beforeend", html);
    readerEl = $("#transcript-view");
  }

  const trTitle = $("#tr-title"), trEngine = $("#tr-engine"), trMeta = $("#tr-meta");
  const trStep = $("#tr-step"), trPrev = $("#tr-prev"), trNext = $("#tr-next"), trStepPos = $("#tr-step-pos");
  const trSubMeta = $("#tr-subbar-meta"), trRawToggle = $("#tr-raw-toggle");
  const trBody = $("#tr-body"), trCopyBtn = $("#tr-copy-btn"), trLocateBtn = $("#tr-locate-btn");
  const trBackBtn = $("#tr-back"), trCloseBtn = $("#tr-close"), trGrip = $("#tr-grip");

  const readerState = {
    open: false,
    rawMode: false,
    loading: false,
    abort: null,
    seq: 0,
    target: null,       // { sourceType, paneId, extId, historyId, kind, session, cwd, machine, title, sessionRef, generation }
    loc: null,          // { at, part, slot }
    query: "",
    caseSensitive: false,
    contextBefore: 3,
    contextAfter: 3,
    chunkStart: null,
    response: null,
    hits: [],
    hitIdx: -1,
    hitMeta: null,      // original hit metadata for 409 re-confirmation
    controller: null,   // originating search bar controller
    returnFocus: null,
  };

  const TR_MIN = 360, TR_MAX = 640, TR_DEFAULT = 460;
  function setTranscriptW(w) {
    const sideW = $(".side")?.offsetWidth || 260;
    const maxW = Math.max(TR_MIN, Math.min(TR_MAX, innerWidth - sideW - 420));
    const width = Math.round(Math.max(TR_MIN, Math.min(w || TR_DEFAULT, maxW)));
    document.documentElement.style.setProperty("--transcript-w", width + "px");
    return width;
  }
  if (trGrip && typeof shared.dragGrip === "function") {
    let dragW = TR_DEFAULT;
    shared.dragGrip(trGrip, {
      onStart: () => (0, shared.narrow)() || !shared.wideMQ?.matches ? null : true,
      onMove: (x) => { dragW = setTranscriptW(innerWidth - x); },
      onEnd: () => { shared.store.set("transcriptW", dragW); (0, shared.fitTerm)?.(); },
    });
    trGrip.addEventListener("dblclick", () => {
      shared.store.set("transcriptW", TR_DEFAULT);
      setTranscriptW(TR_DEFAULT);
      (0, shared.fitTerm)?.();
    });
  }

  function placeTranscriptReader() {
    if (!readerEl || !readerState.open) return;
    const modal = shouldUseModalReader();
    const isModal = readerEl.open && readerEl.matches(":modal");
    if (readerEl.open && isModal === modal) {
      if (!readerEl.contains(document.activeElement)) trTitle?.focus({ preventScroll: true });
      return;
    }
    const focused = readerEl.contains(document.activeElement) ? document.activeElement : null;
    if (readerEl.open) readerEl.close();
    if (modal) readerEl.showModal();
    else readerEl.show();
    if (focused) focused.focus({ preventScroll: true });
    else trTitle?.focus({ preventScroll: true });
  }
  readerModalMQ.addEventListener("change", placeTranscriptReader);

  function closeTranscriptReader(silent = false) {
    readerState.abort?.abort();
    readerState.abort = null;
    const wasOpen = readerState.open;
    const retFocus = readerState.returnFocus;
    const ctrl = readerState.controller;
    const hitIdx = readerState.hitIdx;
    readerState.open = false;
    readerState.loading = false;
    readerState.returnFocus = null;
    if (readerEl?.open) readerEl.close();
    appEl?.classList.remove("has-transcript");
    if (wasOpen && !silent) {
      if (retFocus?.isConnected) {
        retFocus.focus({ preventScroll: true });
      } else {
        ctrl?.restoreFocus?.(hitIdx);
      }
    }
    if (!silent) (0, shared.fitTerm)?.();
  }

  function showTranscriptReaderShell() {
    if (!readerEl || !appEl) return;
    if (!readerState.open && document.activeElement instanceof HTMLElement && !readerEl.contains(document.activeElement)) {
      readerState.returnFocus = document.activeElement;
    }
    // Mutually exclusive with #file-view (and yield #run-view when space is tight).
    // Close the column in place so a history traversal cannot interrupt the reader.
    if (appEl.classList.contains("has-file")) (0, shared.closeFilePane)();
    if (!shouldUseModalReader() && typeof shared.roomFor === "function" && !(0, shared.roomFor)("transcript") && typeof shared.closeRun === "function") {
      (0, shared.closeRun)();
    }
    setTranscriptW(shared.store.get("transcriptW", TR_DEFAULT));
    appEl.classList.add("has-transcript");
    readerState.open = true;
    placeTranscriptReader();
    (0, shared.fitTerm)?.();
  }

  function roleDisplayLabel(role, toolName) {
    if (role === "user") return tx("tsearch.badgeUser", "提问");
    if (role === "tool") {
      const base = tx("tsearch.badgeTool", "工具");
      return toolName ? `${base} · ${toolName}` : base;
    }
    return tx("tsearch.badgeAssistant", "回答");
  }

  function formatTurnTime(ms) {
    const n = Number(ms || 0);
    if (!n) return "";
    return typeof shared.sepTime === "function" ? (0, shared.sepTime)(n) : new Date(n).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  }

  // Highlight text nodes inside a rendered Markdown container without breaking HTML tags.
  function highlightRenderedNode(container, query, caseSensitive) {
    const terms = model.splitTerms(query, caseSensitive);
    if (!container || !terms.length) return;
    const reEsc = (s) => String(s || "").replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const re = new RegExp("(" + terms.map(reEsc).join("|") + ")", caseSensitive ? "g" : "gi");
    const walker = document.createTreeWalker(container, NodeFilter.SHOW_TEXT, {
      acceptNode(node) {
        if (!node.nodeValue || !node.nodeValue.trim()) return NodeFilter.FILTER_REJECT;
        const p = node.parentElement;
        if (!p || p.closest("mark, script, style, .katex")) return NodeFilter.FILTER_REJECT;
        return NodeFilter.FILTER_ACCEPT;
      },
    });
    const nodes = [];
    let cur;
    while ((cur = walker.nextNode())) nodes.push(cur);
    for (const textNode of nodes) {
      const src = textNode.nodeValue;
      re.lastIndex = 0;
      if (!re.test(src)) continue;
      re.lastIndex = 0;
      const frag = document.createDocumentFragment();
      let pos = 0;
      for (const m of src.matchAll(re)) {
        if (m.index > pos) frag.append(document.createTextNode(src.slice(pos, m.index)));
        if (!m[0]) continue;
        const mark = document.createElement("mark");
        mark.textContent = m[0];
        frag.append(mark);
        pos = m.index + m[0].length;
      }
      if (pos < src.length) frag.append(document.createTextNode(src.slice(pos)));
      textNode.replaceWith(frag);
    }
  }

  function isViewingCurrentSession(target) {
    if (!target) return false;
    if (shared.view === "pane" && target.sourceType === "pane" && target.paneId === shared.current) return true;
    if (shared.view === "ext") {
      if (target.sourceType === "external" && target.extId === shared.extCur) return true;
      if (target.sourceType === "history" && target.historyId && shared.extCur === "h:" + target.historyId) return true;
    }
    return false;
  }

  function renderContextReader() {
    if (!readerEl) return;
    const target = readerState.target || {};
    const engName = model.engineDisplayName(target.kind);
    trTitle.textContent = target.title || tx("tsearch.readerTitle", "原文上下文");
    trEngine.textContent = engName;
    trEngine.hidden = !target.kind;

    const metaParts = [engName];
    if (target.cwd) metaParts.push(target.cwd);
    if (target.machine) metaParts.push((0, shared.machineName)?.(target.machine) || target.machine);
    trMeta.textContent = metaParts.filter(Boolean).join(" · ");

    const hasHits = readerState.hits.length > 0 && readerState.hitIdx >= 0;
    trStep.hidden = !hasHits;
    if (hasHits) {
      trStepPos.textContent = `${readerState.hitIdx + 1} / ${readerState.hits.length}`;
      trPrev.disabled = readerState.hitIdx <= 0;
      trNext.disabled = readerState.hitIdx >= readerState.hits.length - 1;
    }

    trRawToggle.setAttribute("aria-pressed", String(readerState.rawMode));
    trRawToggle.textContent = readerState.rawMode
      ? tx("tsearch.viewFormatted", "查看排版")
      : tx("tsearch.viewRaw", "查看原文");

    const sameSession = isViewingCurrentSession(target);
    trLocateBtn.textContent = sameSession
      ? tx("tsearch.locateInSession", "在原会话定位")
      : tx("tsearch.openSession", "打开该会话");
    trLocateBtn.disabled = !sameSession && !target.sessionRef;

    if (readerState.loading && !readerState.response) {
      trSubMeta.textContent = tx("tsearch.contextLoading", "正在读取原文上下文…");
      trBody.innerHTML = `<div class="ts-loading-row"><span class="spinner" aria-hidden="true"></span><span>${esc(tx("tsearch.contextLoading", "正在读取原文上下文…"))}</span></div>`;
      trCopyBtn.disabled = true;
      return;
    }

    const data = readerState.response;
    if (!data || !Array.isArray(data.items) || !data.items.length) {
      trSubMeta.textContent = "";
      trCopyBtn.disabled = true;
      return;
    }

    const targetItem = data.items.find((it) => it.target) || data.items[0];
    trCopyBtn.disabled = !targetItem;
    const turnStr = targetItem?.turn ? tx("tsearch.turnLabel", "第 {n} 轮", { n: targetItem.turn }) : "";
    const roleStr = roleDisplayLabel(targetItem?.role, targetItem?.tool_name);
    trSubMeta.textContent = tx("tsearch.readerLocateMeta", "命中定位：{turn} · {role}", { turn: turnStr, role: roleStr });

    const parts = [];
    if (data.more_before) {
      parts.push(`<button type="button" class="btn small tr-edge-btn" data-tr-more="before">${esc(tx("tsearch.loadBefore", "阅读前文"))}</button>`);
    }

    for (const item of data.items) {
      const isTarget = !!item.target;
      const who = item.role === "user"
        ? tx("tsearch.you", "你")
        : item.role === "tool"
          ? tx("tsearch.toolHeading", "工具调用 · {name}", { name: item.tool_name || "Tool" })
          : engName;
      const tLabel = item.turn ? tx("tsearch.turnLabel", "第 {n} 轮", { n: item.turn }) : "";
      const timeStr = formatTurnTime(item.at);
      const metaLine = [tLabel, timeStr].filter(Boolean).join(" · ");
      const hitBadge = isTarget ? `<span class="tr-turn-hit-pill">${esc(tx("tsearch.hitBadge", "命中原文"))}</span>` : "";

      let bodyHTML = "";
      if (item.role === "tool") {
        const cmdText = model.highlightTermsHTML(item.tool_input || item.tool_name || "", readerState.query, readerState.caseSensitive, esc);
        const outText = item.tool_output || "";
        const outHTML = readerState.rawMode
          ? `<pre class="tr-raw-pre">${model.highlightTermsHTML(outText, readerState.query, readerState.caseSensitive, esc)}</pre>`
          : (outText ? `<div class="tr-code-lines">${model.formatToolOutputLines(outText, readerState.query, readerState.caseSensitive, item.match_line || 0, esc, item.chunk?.start_line || 1)}</div>` : "");
        const openAttr = isTarget ? " open" : "";
        bodyHTML = `<details class="tr-tool-box"${openAttr}>
          <summary>${ico("terminal")}<span>${cmdText || esc(item.tool_name || "Tool")}</span></summary>
          ${outHTML}
        </details>`;
      } else if (readerState.rawMode) {
        bodyHTML = `<pre class="tr-raw-pre">${model.highlightTermsHTML(item.text || "", readerState.query, readerState.caseSensitive, esc)}</pre>`;
      } else if (item.role === "user") {
        bodyHTML = `<div class="tr-turn-text is-user">${model.highlightTermsHTML(item.text || "", readerState.query, readerState.caseSensitive, esc)}</div>`;
      } else {
        const rendered = typeof shared.md === "function" ? (0, shared.md)(item.text || "", { session: true, rich: false }) : esc(item.text || "");
        const safe = model.sanitizeContextMarkdownHTML(rendered, (alt) => tx("tsearch.remoteImageBlocked", "[外部图片已隐藏：{alt}]", { alt }));
        bodyHTML = `<div class="tr-turn-text session-markdown" data-tr-md="1">${safe}</div>`;
      }

      let chunkHTML = "";
      if (isTarget && item.chunk) {
        const c = item.chunk;
        chunkHTML = `<div class="tr-chunk-bar">
          <span>${esc(tx("tsearch.chunkInfo", "超长内容分段显示（{start}–{end} / {total} 字节）", { start: c.start, end: c.end, total: c.length }))}</span>
          <span class="tr-chunk-acts">
            <button type="button" class="btn small ghost" data-tr-chunk="${c.prev_start}"${c.has_prev ? "" : " disabled"}>${esc(tx("tsearch.chunkPrev", "前一段"))}</button>
            <button type="button" class="btn small ghost" data-tr-chunk="${c.next_start}"${c.has_next ? "" : " disabled"}>${esc(tx("tsearch.chunkNext", "下一段"))}</button>
          </span>
        </div>`;
      }

      parts.push(`<article class="tr-turn${isTarget ? " is-target" : ""}"${isTarget ? ' aria-current="location" data-tr-target="1"' : ""}>
        <header class="tr-turn-head">
          <span class="tr-turn-who">${esc(who)}</span>
          ${metaLine ? `<span class="tr-turn-meta">${esc(metaLine)}</span>` : ""}
          ${hitBadge}
        </header>
        ${bodyHTML}
        ${chunkHTML}
      </article>`);
    }

    if (data.more_after) {
      parts.push(`<button type="button" class="btn small tr-edge-btn is-after" data-tr-more="after">${esc(tx("tsearch.loadAfter", "继续阅读"))}</button>`);
    }

    trBody.innerHTML = parts.join("");
    for (const mdNode of $$("[data-tr-md]", trBody)) {
      highlightRenderedNode(mdNode, readerState.query, readerState.caseSensitive);
    }

    // Scroll target turn (or exact matched tool output line) into comfortable view.
    requestAnimationFrame(() => {
      const hitLine = trBody.querySelector(".tr-turn.is-target .tr-code-line.is-hit");
      const targetNode = hitLine || trBody.querySelector(".tr-turn.is-target");
      targetNode?.scrollIntoView({ block: "center", behavior: reduced() ? "auto" : "smooth" });
    });
  }

  async function fetchContext(opts = {}) {
    const target = readerState.target;
    const loc = readerState.loc;
    const endpoint = model.buildSearchEndpoint(target);
    if (!endpoint || !loc) return;
    readerState.abort?.abort();
    const ctrl = new AbortController();
    readerState.abort = ctrl;
    const seq = ++readerState.seq;
    readerState.loading = true;
    if (!opts.keepBody) readerState.response = null;
    renderContextReader();

    const body = {
      around: loc,
      query: readerState.query || "",
      case_sensitive: !!readerState.caseSensitive,
      context_before: readerState.contextBefore,
      context_after: readerState.contextAfter,
    };
    if (target.generation) body.generation = target.generation;
    if (readerState.chunkStart != null) body.start = readerState.chunkStart;

    try {
      const data = await (0, shared.api)(endpoint, { body, signal: ctrl.signal });
      if (seq !== readerState.seq || ctrl.signal.aborted) return;
      readerState.loading = false;
      readerState.response = data;
      if (data.generation && readerState.target) readerState.target.generation = data.generation;
      renderContextReader();
    } catch (err) {
      if (ctrl.signal.aborted || seq !== readerState.seq) return;
      readerState.loading = false;
      // On 409 generation conflict, never retry the old byte offset without
      // generation; re-run search to obtain fresh coordinates and verify the
      // hit still exists before loading context.
      if (err?.status === 409) {
        readerState.controller?.markStaleGeneration?.();
        if (!opts.reconfirmedGen && readerState.query) {
          try {
            const roleHint = readerState.hitMeta?.role;
            const searchBody = {
              query: readerState.query,
              roles: roleHint ? [roleHint] : ["user", "assistant", "tool"],
              case_sensitive: !!readerState.caseSensitive,
              limit: 100,
            };
            const refreshed = await (0, shared.api)(endpoint, { body: searchBody, signal: ctrl.signal });
            if (seq !== readerState.seq || ctrl.signal.aborted) return;
            const freshHits = Array.isArray(refreshed?.hits) ? refreshed.hits : [];
            const relocated = model.matchRelocatedHit(readerState.hitMeta, freshHits, {
              hasMore: !!refreshed?.has_more,
            });
            if (relocated?.loc && refreshed?.generation) {
              readerState.target.generation = refreshed.generation;
              readerState.loc = { ...relocated.loc };
              readerState.hitMeta = { ...relocated };
              return fetchContext({ ...opts, reconfirmedGen: true });
            }
          } catch (reErr) {
            if (ctrl.signal.aborted || seq !== readerState.seq) return;
          }
        }
        const staleMsg = tx("tsearch.contextStale", "会话记录已更新，未能重新定位到原命中，请刷新搜索结果");
        trSubMeta.textContent = staleMsg;
        trCopyBtn.disabled = true;
        trBody.innerHTML = `<div class="ts-empty">${ico("triangle-alert")}<p class="ts-empty-title">${esc(staleMsg)}</p><div class="ts-empty-acts"><button type="button" class="btn small" data-tr-recheck>${esc(tx("tsearch.refresh", "刷新"))}</button></div></div>`;
        return;
      }
      const msg = err?.status === 503
        ? tx("tsearch.offlineNode", "该电脑当前离线，无法读取会话全文")
        : (err?.message || tx("tsearch.contextFailed", "读取原文上下文失败"));
      trSubMeta.textContent = msg;
      trBody.innerHTML = `<div class="ts-empty">${ico("triangle-alert")}<p class="ts-empty-title">${esc(msg)}</p></div>`;
    } finally {
      if (readerState.abort === ctrl) readerState.abort = null;
    }
  }

  function openContextHit(hit, target, context = {}) {
    if (!hit || !target) return;
    readerState.target = { ...target };
    readerState.loc = hit.loc ? { ...hit.loc } : null;
    readerState.hitMeta = { ...hit };
    readerState.query = context.query ?? "";
    readerState.caseSensitive = !!context.caseSensitive;
    readerState.contextBefore = 3;
    readerState.contextAfter = 3;
    readerState.chunkStart = null;
    readerState.hits = Array.isArray(context.hits) ? context.hits : [];
    readerState.hitIdx = typeof context.hitIdx === "number" ? context.hitIdx : -1;
    readerState.controller = context.controller || null;
    showTranscriptReaderShell();
    void fetchContext();
  }

  function stepReaderHit(delta) {
    const nextIdx = readerState.hitIdx + delta;
    if (nextIdx < 0 || nextIdx >= readerState.hits.length) return;
    const hit = readerState.hits[nextIdx];
    const target = readerState.controller?.targetForHit?.(hit) || readerState.target;
    readerState.hitIdx = nextIdx;
    readerState.controller?.setActiveHit?.(nextIdx);
    readerState.target = { ...target };
    readerState.loc = { ...hit.loc };
    readerState.hitMeta = { ...hit };
    readerState.contextBefore = 3;
    readerState.contextAfter = 3;
    readerState.chunkStart = null;
    void fetchContext();
  }

  // Locate a TranscriptLoc inside the currently open pane/external thread.
  let pendingLocate = null;
  function findLocNodeInThread(thread, loc) {
    if (!thread || !loc) return null;
    const exact = thread.querySelector(`[data-loc-at="${loc.at}"][data-loc-part="${loc.part || 0}"]`);
    if (exact) return exact;
    return thread.querySelector(`[data-loc-at="${loc.at}"]`);
  }

  function revealLocNode(node, viewKind) {
    if (!node) return false;
    let p = node.parentElement;
    while (p && p !== document.body) {
      if (p.tagName === "DETAILS") p.open = true;
      p = p.parentElement;
    }
    if (node.tagName === "DETAILS") node.open = true;
    const sc = typeof shared.viewScroller === "function" ? (0, shared.viewScroller)(viewKind) : node.closest(".chat, .viewer");
    if (sc) {
      const sr = sc.getBoundingClientRect();
      const tr = node.getBoundingClientRect();
      sc.scrollTo({ top: Math.max(0, sc.scrollTop + tr.top - sr.top - 24), behavior: reduced() ? "auto" : "smooth" });
    } else {
      node.scrollIntoView({ block: "center", behavior: reduced() ? "auto" : "smooth" });
    }
    shared.replayClass?.(node, "flash");
    return true;
  }

  async function locateInActiveThread(loc) {
    const viewKind = shared.view === "pane" ? "pane" : shared.view === "ext" ? "ext" : "";
    if (!viewKind) return false;
    const thread = $(viewKind === "pane" ? "#thread" : "#x-thread");
    if (!thread) return false;
    if (viewKind === "pane" && typeof shared.curMode === "function" && (0, shared.curMode)() !== "chat") {
      $("#mode-seg [data-mode='chat']")?.click();
    }
    let node = findLocNodeInThread(thread, loc);
    if (node) return revealLocNode(node, viewKind);

    const opening = thread._earlier;
    if (!opening?.url || typeof shared.loadEarlier !== "function") return false;
    (0, shared.toast)?.(tx("tsearch.locating", "正在定位到原会话位置…"));
    for (let guard = 0; guard < 50 && thread._earlier === opening; guard++) {
      node = findLocNodeInThread(thread, loc);
      if (node) return revealLocNode(node, viewKind);
      const cursor = typeof shared.earlierCursor === "function" ? (0, shared.earlierCursor)(thread) : 0;
      if (!cursor || opening.failed) break;
      if (opening.loading) {
        await new Promise((r) => setTimeout(r, 60));
        continue;
      }
      const before = cursor;
      await (0, shared.loadEarlier)(thread, opening);
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      node = findLocNodeInThread(thread, loc);
      if (node) return revealLocNode(node, viewKind);
      if ((0, shared.earlierCursor)(thread) === before && !opening.loading) break;
    }
    return false;
  }

  // Reader button wiring & native dialog modal interactions
  trCloseBtn?.addEventListener("click", () => closeTranscriptReader());
  trBackBtn?.addEventListener("click", () => closeTranscriptReader());
  readerEl?.addEventListener("cancel", (e) => {
    e.preventDefault();
    closeTranscriptReader();
  });
  readerEl?.addEventListener("click", (e) => {
    if (e.target === readerEl && readerEl.matches(":modal")) closeTranscriptReader();
  });
  readerEl?.addEventListener("keydown", (e) => {
    if (e.key !== "Tab" || !readerEl.open) return;
    const focusables = [...readerEl.querySelectorAll('button:not([disabled]):not([hidden]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex]:not([tabindex="-1"])')]
      .filter((el) => el.offsetParent !== null);
    if (!focusables.length) return;
    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus({ preventScroll: true });
    } else if (e.shiftKey && (document.activeElement === first || document.activeElement === readerEl || document.activeElement === trTitle)) {
      e.preventDefault();
      last.focus({ preventScroll: true });
    }
  });
  trPrev?.addEventListener("click", () => stepReaderHit(-1));
  trNext?.addEventListener("click", () => stepReaderHit(1));
  trRawToggle?.addEventListener("click", () => {
    readerState.rawMode = !readerState.rawMode;
    renderContextReader();
  });
  trBody?.addEventListener("click", (e) => {
    if (e.target.closest("[data-tr-recheck]")) {
      readerState.controller?.refreshSearch?.();
      closeTranscriptReader();
      return;
    }
    const moreBtn = e.target.closest("[data-tr-more]");
    if (moreBtn) {
      if (moreBtn.dataset.trMore === "before") readerState.contextBefore = Math.min(20, readerState.contextBefore + 3);
      else readerState.contextAfter = Math.min(20, readerState.contextAfter + 3);
      void fetchContext({ keepBody: true });
      return;
    }
    const chunkBtn = e.target.closest("[data-tr-chunk]");
    if (chunkBtn && !chunkBtn.disabled) {
      readerState.chunkStart = Number(chunkBtn.dataset.trChunk || 0);
      void fetchContext({ keepBody: true });
    }
  });
  trCopyBtn?.addEventListener("click", async () => {
    const targetItem = readerState.response?.items?.find((it) => it.target) || readerState.response?.items?.[0];
    if (!targetItem) return;
    const text = model.buildExcerptCopyText(targetItem, {
      title: readerState.target?.title || "",
      engineLabel: model.engineDisplayName(readerState.target?.kind),
    });
    const ok = typeof shared.copyText === "function" ? await (0, shared.copyText)(text) : false;
    if (ok) {
      (0, shared.toast)?.(tx("tsearch.copiedExcerpt", "已复制摘录"));
    } else {
      (0, shared.toast)?.(tx("tsearch.copyFallback", "未能自动写入剪贴板，请手动选中原文复制"), "attn");
    }
  });
  trLocateBtn?.addEventListener("click", async () => {
    const target = readerState.target;
    const loc = readerState.loc;
    if (!target || !loc) return;
    if (isViewingCurrentSession(target)) {
      if ((0, shared.narrow)()) closeTranscriptReader();
      const found = await locateInActiveThread(loc);
      (0, shared.toast)?.(
        found
          ? tx("tsearch.located", "已定位到原会话对应位置")
          : tx("tsearch.locateNotFound", "未能直接在对话流中展开该位置，已在原文窗口保留上下文"),
        found ? "" : "attn",
      );
      return;
    }
    if (target.sessionRef) {
      const ref = model.normalizeSessionRef(target.sessionRef);
      pendingLocate = { sessionRef: ref, loc: { ...loc }, at: Date.now() };
      if ((0, shared.narrow)()) closeTranscriptReader();
      (0, shared.followHash)?.(ref);
      setTimeout(() => {
        if (!pendingLocate || Date.now() - pendingLocate.at > 12000) return;
        const job = pendingLocate;
        pendingLocate = null;
        void locateInActiveThread(job.loc);
      }, 450);
    }
  });

  // ───────────────────────────── Active session target helpers
  function activeSessionTarget(viewKind) {
    if (viewKind === "pane" && shared.current) {
      const a = typeof shared.find === "function" ? (0, shared.find)(shared.current) : null;
      const thread = $("#thread");
      return {
        sourceType: "pane",
        paneId: shared.current,
        kind: a?.kind || "",
        cwd: a?.cwd || "",
        machine: a?.machine || "",
        title: $("#d-name")?.textContent?.trim() || a?.topic || a?.name || "",
        sessionRef: "#/p/" + encodeURIComponent(shared.current),
        generation: thread?._generation || "",
      };
    }
    if (viewKind === "ext" && shared.extCur) {
      const thread = $("#x-thread");
      if (shared.extCur.startsWith("h:")) {
        const hid = shared.extCur.slice(2);
        const h = (0, shared.historyEntry)(hid);
        if (!h) return null;
        return {
          sourceType: "history",
          historyId: hid,
          kind: h.kind || "claude",
          session: h.session || "",
          cwd: h.cwd || "",
          machine: h.machine || "",
          title: $("#x-name")?.textContent?.trim() || h.title || h.name || "",
          sessionRef: "#/h/" + encodeURIComponent(hid),
          generation: thread?._generation || "",
        };
      }
      const e = (shared.ext || []).find((x) => x.id === shared.extCur);
      return {
        sourceType: "external",
        extId: shared.extCur,
        kind: e?.kind || "",
        session: e?.session || "",
        cwd: e?.cwd || "",
        machine: e?.machine || "",
        title: $("#x-name")?.textContent?.trim() || e?.title || "",
        sessionRef: "#/x/" + encodeURIComponent(shared.extCur),
        generation: thread?._generation || "",
      };
    }
    return null;
  }

  // ───────────────────────────── Inline Search Bar Controller (pane / ext / duomu)
  const controllers = new Map();
  const sidebarSearchAnchor = $(".side-tools");

  function createSearchController(viewKind, viewSel, anchorSel, headerSel) {
    const viewEl = $(viewSel);
    const anchorEl = $(anchorSel);
    const headerEl = headerSel ? $(headerSel) : null;
    if (!viewEl || !anchorEl) return null;

    const supportsCurrent = viewKind === "pane" || viewKind === "ext";
    const prefix = viewKind;
    let triggerBtn = null;
    if (headerEl) {
      triggerBtn = Object.assign(document.createElement("button"), {
        type: "button",
        className: "icon-btn ts-trigger-btn",
        id: `${prefix}-search-btn`,
        innerHTML: ico("search"),
      });
      const updateBtnTitle = () => {
        const key = isMac ? "⌘F" : "Ctrl+F";
        const label = matchMedia("(pointer: fine)").matches
          ? tx("tsearch.openShortcut", "全文搜索会话内容 ({key})", { key })
          : tx("tsearch.openTitle", "全文搜索会话内容");
        triggerBtn.title = label;
        triggerBtn.setAttribute("aria-label", label);
      };
      updateBtnTitle();
      globalThis.DuomuI18n?.onChange?.(updateBtnTitle);
      triggerBtn.setAttribute("aria-expanded", "false");
      triggerBtn.setAttribute("aria-controls", `${prefix}-tsearch`);
      const before = headerEl.querySelector("#mode-seg, #x-mode-seg, .menu-wrap");
      if (before?.parentElement === headerEl) headerEl.insertBefore(triggerBtn, before);
      else headerEl.append(triggerBtn);
    }

    const wrap = Object.assign(document.createElement("search"), {
      className: "ts-wrap",
      id: `${prefix}-tsearch`,
      hidden: true,
    });
    wrap.innerHTML = `
      <div class="ts-bar">
        ${supportsCurrent ? `<div class="seg ts-scope" role="tablist" aria-label="${esc(tx("tsearch.scopeCurrent", "当前会话"))}">
          <button type="button" role="tab" data-ts-scope="current" class="on" aria-selected="true">${esc(tx("tsearch.scopeCurrent", "当前会话"))}</button>
          <button type="button" role="tab" data-ts-scope="all" aria-selected="false">${esc(tx("tsearch.scopeAll", "全部会话"))}</button>
        </div>` : ""}
        <div class="ts-field input-group">
          <label class="ss-ico" for="${prefix}-ts-input">${ico("search")}</label>
          <input id="${prefix}-ts-input" type="search" autocomplete="off" autocorrect="off" autocapitalize="none" spellcheck="false" enterkeyhint="search" placeholder="${esc(supportsCurrent ? tx("tsearch.placeholderCurrent", "搜索当前会话的提问、回答与工具输出…") : tx("tsearch.placeholderAll", "跨所有 Agent 会话搜索正文与工具输出…"))}">
          <span class="ts-meta" data-ts-meta hidden></span>
          <button type="button" class="ts-clear" data-ts-clear title="${esc(tx("common.clearInput", "清空输入"))}" aria-label="${esc(tx("common.clearInput", "清空输入"))}" hidden>${ico("x")}</button>
        </div>
        <button type="button" class="ts-case-btn" data-ts-case aria-pressed="false" title="${esc(tx("tsearch.caseSensitive", "区分大小写"))}" aria-label="${esc(tx("tsearch.caseSensitive", "区分大小写"))}">Aa</button>
        <button type="button" class="icon-btn ts-close" data-ts-close title="${esc(tx("common.close", "关闭"))}" aria-label="${esc(tx("common.close", "关闭"))}">${ico("x")}</button>
      </div>
      <div class="ts-filters">
        <div class="ts-role-chips" role="group">
          <button type="button" class="ts-chip on" data-ts-role="">${esc(tx("tsearch.roleAll", "全部内容"))}</button>
          <button type="button" class="ts-chip" data-ts-role="user">${esc(tx("tsearch.roleUser", "提问"))}</button>
          <button type="button" class="ts-chip" data-ts-role="assistant">${esc(tx("tsearch.roleAssistant", "回答"))}</button>
          <button type="button" class="ts-chip" data-ts-role="tool">${esc(tx("tsearch.roleTool", "工具输出"))}</button>
        </div>
        <div class="ts-cross-filters" data-ts-cross${supportsCurrent ? " hidden" : ""}>
          <select class="ts-select" data-ts-engine aria-label="${esc(tx("tsearch.engineAll", "全部引擎"))}">
            <option value="">${esc(tx("tsearch.engineAll", "全部引擎"))}</option>
            <option value="claude">Claude Code</option>
            <option value="codex">Codex</option>
            <option value="agy">Antigravity</option>
          </select>
          <select class="ts-select" data-ts-since aria-label="${esc(tx("tsearch.sinceAll", "全部时间"))}">
            <option value="all">${esc(tx("tsearch.sinceAll", "全部时间"))}</option>
            <option value="today">${esc(tx("tsearch.sinceToday", "今天"))}</option>
            <option value="7d">${esc(tx("tsearch.since7d", "近 7 天"))}</option>
            <option value="30d">${esc(tx("tsearch.since30d", "近 30 天"))}</option>
          </select>
          <select class="ts-select" data-ts-session aria-label="${esc(tx("tsearch.sessionAllEmpty", "全部会话"))}">
            <option value="">${esc(tx("tsearch.sessionAllEmpty", "全部会话"))}</option>
          </select>
        </div>
      </div>
      <div class="ts-notice" data-ts-notice hidden>
        <span data-ts-notice-text></span>
        <button type="button" class="btn small" data-ts-refresh>${esc(tx("tsearch.refresh", "刷新"))}</button>
      </div>
      <div class="ts-results" data-ts-results hidden>
        <div class="ts-res-head" data-ts-head></div>
        <div class="ts-res-list" data-ts-list role="listbox"></div>
      </div>`;
    anchorEl.insertAdjacentElement("afterend", wrap);

    const input = $(`#${prefix}-ts-input`, wrap);
    const metaEl = $("[data-ts-meta]", wrap);
    const caseBtn = $("[data-ts-case]", wrap);
    const clearBtn = $("[data-ts-clear]", wrap);
    const closeBtn = $("[data-ts-close]", wrap);
    const crossBox = $("[data-ts-cross]", wrap);
    const engineSel = $("[data-ts-engine]", wrap);
    const sinceSel = $("[data-ts-since]", wrap);
    const sessionSel = $("[data-ts-session]", wrap);
    const noticeEl = $("[data-ts-notice]", wrap);
    const noticeText = $("[data-ts-notice-text]", wrap);
    const refreshBtn = $("[data-ts-refresh]", wrap);
    const resultsBox = $("[data-ts-results]", wrap);
    const headEl = $("[data-ts-head]", wrap);
    const listEl = $("[data-ts-list]", wrap);

    const st = {
      open: false,
      scope: supportsCurrent ? "current" : "all",
      query: "",
      role: "",
      engine: "",
      since: "all",
      session: "",
      caseSensitive: false,
      hits: [],
      sessions: [],
      total: 0,
      totalCapped: false,
      hasMore: false,
      nextCursor: "",
      coverage: null,
      activeIdx: -1,
      loading: false,
      slowLoading: false,
      failed: "",
      staleGen: false,
      abort: null,
      debounce: 0,
      slowTimer: 0,
      seq: 0,
    };

    let inSidebar = false;
    const isViewActive = () => {
      if (inSidebar) return !shared.view && shared.narrow();
      if (viewKind === "duomu") return isDuomuMainView();
      return shared.view === viewKind && !viewEl.hidden;
    };

    function syncScopeUI() {
      for (const b of $$("[data-ts-scope]", wrap)) {
        const on = b.dataset.tsScope === st.scope;
        b.classList.toggle("on", on);
        b.setAttribute("aria-selected", String(on));
      }
      if (crossBox) crossBox.hidden = st.scope !== "all";
      input.placeholder = st.scope === "all"
        ? tx("tsearch.placeholderAll", "跨所有 Agent 会话搜索正文与工具输出…")
        : tx("tsearch.placeholderCurrent", "搜索当前会话的提问、回答与工具输出…");
      syncSidebarSearch();
    }

    function syncSessionSelect() {
      if (!sessionSel) return;
      const list = st.sessions || [];
      const curVal = st.session;
      const allLabel = list.length
        ? tx("tsearch.sessionAll", "全部会话 ({n})", { n: list.length })
        : tx("tsearch.sessionAllEmpty", "全部会话");
      const opts = [`<option value="">${esc(allLabel)}</option>`];
      for (const s of list) {
        const label = `${s.title || model.engineDisplayName(s.kind)} (${model.engineDisplayName(s.kind)})`;
        opts.push(`<option value="${esc(s.session_key)}">${esc(label)}</option>`);
      }
      sessionSel.innerHTML = opts.join("");
      sessionSel.value = list.some((s) => s.session_key === curVal) ? curVal : "";
      if (sessionSel.value !== curVal) st.session = "";
      shared.syncPick?.(sessionSel);
    }

    function hasActiveFilters() {
      return !!(st.role || (st.scope === "all" && (st.engine || st.since !== "all" || st.session)));
    }

    function targetForHit(hit) {
      if (st.scope === "current") {
        return activeSessionTarget(viewKind);
      }
      return {
        sourceType: hit.source_type || (hit.pane_id ? "pane" : hit.ext_id ? "external" : "history"),
        paneId: hit.pane_id || "",
        extId: hit.ext_id || "",
        historyId: hit.history_id || "",
        kind: hit.kind || "claude",
        session: hit.session || "",
        cwd: hit.cwd || "",
        machine: hit.machine || "",
        title: hit.title || "",
        sessionRef: model.normalizeSessionRef(hit.session_ref),
        generation: hit.generation || "",
      };
    }

    function setActiveHit(idx) {
      st.activeIdx = idx;
      $$(".ts-hit", listEl).forEach((el, i) => {
        const on = i === idx;
        el.classList.toggle("active", on);
        el.setAttribute("aria-selected", String(on));
        if (on) el.scrollIntoView({ block: "nearest" });
      });
    }

    function renderResults() {
      noticeEl.hidden = !st.staleGen;
      if (st.staleGen) noticeText.textContent = tx("tsearch.genChanged", "会话记录已更新，点此刷新搜索结果");

      const q = st.query.trim();
      clearBtn.hidden = !input.value.length;
      if (!q) {
        metaEl.hidden = true;
        resultsBox.hidden = true;
        listEl.innerHTML = "";
        return;
      }
      resultsBox.hidden = false;

      if (st.loading && !st.hits.length) {
        metaEl.hidden = true;
        headEl.innerHTML = `<span>${esc(tx("tsearch.loading", "正在搜索会话原文…"))}</span>`;
        listEl.innerHTML = `<div class="ts-loading-row"><span class="spinner" aria-hidden="true"></span><span>${esc(tx("tsearch.loading", "正在搜索会话原文…"))}</span>${st.slowLoading ? `<button type="button" class="btn small ghost" data-ts-cancel>${esc(tx("tsearch.cancelSearch", "取消"))}</button>` : ""}</div>`;
        return;
      }

      if (st.failed) {
        metaEl.hidden = true;
        headEl.innerHTML = `<span>${esc(st.failed)}</span>`;
        listEl.innerHTML = `<div class="ts-empty">${ico("triangle-alert")}<p class="ts-empty-title">${esc(st.failed)}</p></div>`;
        return;
      }

      metaEl.hidden = false;
      const totalDisplay = st.totalCapped ? `${st.total}+` : st.total;
      metaEl.textContent = st.hasMore
        ? tx("tsearch.countMore", "{shown}/{total} 条", { shown: st.hits.length, total: totalDisplay })
        : tx("tsearch.count", "{n} 条", { n: totalDisplay });

      if (!st.hits.length) {
        headEl.innerHTML = "";
        headEl.hidden = true;
        const filtered = hasActiveFilters();
        const hint = filtered
          ? tx("tsearch.emptyHintFiltered", "当前已开启内容、引擎或时间筛选，清除筛选条件或切换范围可扩大搜索。")
          : st.scope === "current"
            ? tx("tsearch.emptyHintCurrent", "可切换至「全部会话」跨所有 Agent 会话继续检索。")
            : tx("tsearch.emptyHintAll", "尝试更短的关键词，或确认目标会话所在电脑在线。");
        const acts = [];
        if (filtered) acts.push(`<button type="button" class="btn small" data-ts-clear-filters>${esc(tx("tsearch.clearFilters", "清除筛选"))}</button>`);
        if (supportsCurrent && st.scope === "current") acts.push(`<button type="button" class="btn small" data-ts-switch-all>${esc(tx("tsearch.switchAll", "搜全部会话"))}</button>`);
        listEl.innerHTML = `<div class="ts-empty">
          ${ico("search")}
          <p class="ts-empty-title">${esc(tx("tsearch.emptyTitle", "没有找到包含「{q}」的记录", { q }))}</p>
          <p class="ts-empty-desc">${esc(hint)}</p>
          ${acts.length ? `<div class="ts-empty-acts">${acts.join("")}</div>` : ""}
        </div>`;
        return;
      }

      headEl.hidden = false;
      const headSummary = st.scope === "all"
        ? model.formatCoverageSummary(st.coverage, st.total, tx, { totalCapped: st.totalCapped })
        : tx("tsearch.headCurrent", "当前会话找到 {total} 条命中（含历史与工具输出）", { total: st.total });
      headEl.innerHTML = `<span>${esc(headSummary)}</span><span class="ts-res-head-hint">${esc(tx("tsearch.headHint", "点选查看原文上下文"))}</span>`;

      const itemsHTML = st.hits.map((h, i) => {
        const isTool = h.role === "tool";
        const badgeCls = `ts-hit-role${isTool ? " is-tool" : ""}${h.tool_error ? " is-err" : ""}`;
        const badgeText = roleDisplayLabel(h.role, h.tool_name);
        const turnText = h.turn ? tx("tsearch.turnLabel", "第 {n} 轮", { n: h.turn }) : "";
        const timeStr = formatTurnTime(h.at);
        const titlePart = st.scope === "all"
          ? `<span class="ts-hit-title">${esc(h.title || model.engineDisplayName(h.kind))}</span><span class="ts-hit-meta">${esc(model.engineDisplayName(h.kind))}</span>`
          : `<span class="ts-hit-meta">${esc(turnText)}</span>`;
        const rightMeta = timeStr || (st.scope === "all" ? turnText : "");
        return `<button type="button" class="ts-hit${i === st.activeIdx ? " active" : ""}" role="option" aria-selected="${i === st.activeIdx}" data-ts-idx="${i}">
          <div class="ts-hit-top">
            <span class="ts-hit-lead"><span class="${badgeCls}">${esc(badgeText)}</span>${titlePart}</span>
            <span class="ts-hit-meta">${esc(rightMeta)}</span>
          </div>
          <div class="ts-hit-snip">${model.highlightTermsHTML(h.snippet || "", q, st.caseSensitive, esc)}</div>
        </button>`;
      }).join("");

      const moreHTML = st.hasMore
        ? `<div class="ts-load-more"><button type="button" class="btn small ghost" data-ts-load-more>${esc(tx("tsearch.loadMore", "加载更早的命中"))}</button></div>`
        : "";
      listEl.innerHTML = itemsHTML + moreHTML;
    }

    function cancelPending() {
      clearTimeout(st.debounce);
      st.debounce = 0;
      clearTimeout(st.slowTimer);
      st.slowTimer = 0;
      st.abort?.abort();
      st.abort = null;
      return ++st.seq;
    }

    async function runSearch({ append = false, refreshGen = false } = {}) {
      const q = input.value.trim();
      st.query = q;
      const seq = cancelPending();
      st.failed = "";
      st.staleGen = false;
      if (!append) {
        st.hits = [];
        st.total = 0;
        st.totalCapped = false;
        st.hasMore = false;
        st.nextCursor = "";
        st.activeIdx = -1;
      }
      if (!q) {
        st.loading = false;
        renderResults();
        // Still refresh available indexed sessions list in cross-session mode when empty.
        if (st.scope === "all" && !st.sessions.length) {
          try {
            const meta = await (0, shared.api)("/api/search/sessions", { body: { query: "" } });
            if (Array.isArray(meta.sessions)) {
              st.sessions = meta.sessions;
              syncSessionSelect();
            }
          } catch {}
        }
        return;
      }

      st.loading = true;
      st.slowLoading = false;
      st.slowTimer = setTimeout(() => {
        if (st.loading && seq === st.seq) {
          st.slowLoading = true;
          renderResults();
        }
      }, 350);
      renderResults();

      const ctrl = new AbortController();
      st.abort = ctrl;

      try {
        if (st.scope === "current") {
          const target = activeSessionTarget(viewKind);
          const endpoint = model.buildSearchEndpoint(target);
          if (!endpoint) throw new Error(tx("tsearch.failed", "搜索失败，请重试"));
          const body = {
            query: q,
            roles: st.role ? [st.role] : ["user", "assistant", "tool"],
            case_sensitive: st.caseSensitive,
            limit: 40,
          };
          if (!refreshGen && target.generation) body.generation = target.generation;
          if (append && st.hits.length) body.before = st.hits[st.hits.length - 1].loc;

          const data = await (0, shared.api)(endpoint, { body, signal: ctrl.signal });
          if (seq !== st.seq || ctrl.signal.aborted) return;
          clearTimeout(st.slowTimer);
          st.loading = false;
          st.slowLoading = false;
          if (data.generation) {
            const thread = $(viewKind === "pane" ? "#thread" : "#x-thread");
            if (thread && !thread._generation) thread._generation = data.generation;
          }
          const incoming = Array.isArray(data.hits) ? data.hits : [];
          st.hits = append ? [...st.hits, ...incoming] : incoming;
          if (!append) st.total = Number(data.total || incoming.length);
          st.hasMore = !!data.has_more;
          renderResults();
        } else {
          const body = {
            query: q,
            engine: st.engine,
            role: st.role,
            since: st.since,
            session: st.session,
            case_sensitive: st.caseSensitive,
            limit: 40,
          };
          if (append && st.nextCursor) body.cursor = st.nextCursor;
          const data = await (0, shared.api)("/api/search/sessions", { body, signal: ctrl.signal });
          if (seq !== st.seq || ctrl.signal.aborted) return;
          clearTimeout(st.slowTimer);
          st.loading = false;
          st.slowLoading = false;
          if (Array.isArray(data.sessions)) {
            st.sessions = data.sessions;
            syncSessionSelect();
          }
          const incoming = Array.isArray(data.results) ? data.results : [];
          st.hits = append ? [...st.hits, ...incoming] : incoming;
          st.total = Number(data.total || st.hits.length);
          st.totalCapped = !!data.total_capped;
          st.hasMore = !!data.has_more;
          st.nextCursor = data.next_cursor || "";
          st.coverage = data.coverage || null;
          renderResults();
        }
      } catch (err) {
        if (ctrl.signal.aborted || seq !== st.seq) return;
        clearTimeout(st.slowTimer);
        st.loading = false;
        st.slowLoading = false;
        if (err?.status === 409) {
          st.staleGen = true;
          st.failed = "";
        } else if (err?.status === 429) {
          st.failed = tx("tsearch.rateLimited", "当前检索任务较多，请稍后再试");
        } else if (err?.status === 503) {
          st.failed = tx("tsearch.offlineNode", "该电脑当前离线，无法读取会话全文");
        } else {
          st.failed = err?.message || tx("tsearch.failed", "搜索失败，请重试");
        }
        renderResults();
      } finally {
        if (st.abort === ctrl) st.abort = null;
      }
    }

    function open({ scope, query, selectExisting = false, sidebar = false } = {}) {
      if (inSidebar !== sidebar) {
        (sidebar ? sidebarSearchAnchor : anchorEl).insertAdjacentElement("afterend", wrap);
        inSidebar = sidebar;
      }
      if (scope && (scope === "all" || supportsCurrent)) st.scope = scope;
      if (typeof query === "string") input.value = query;
      st.open = true;
      wrap.hidden = false;
      triggerBtn?.classList.add("on");
      triggerBtn?.setAttribute("aria-expanded", "true");
      syncScopeUI();
      input.focus({ preventScroll: true });
      if (selectExisting && input.value) input.select();
      if (input.value.trim() || st.scope === "all") void runSearch();
    }

    function close(refocus = false) {
      cancelPending();
      st.open = false;
      wrap.hidden = true;
      const returnFocus = inSidebar ? ftBtn : triggerBtn;
      if (inSidebar) {
        anchorEl.insertAdjacentElement("afterend", wrap);
        inSidebar = false;
      }
      triggerBtn?.classList.remove("on");
      triggerBtn?.setAttribute("aria-expanded", "false");
      syncSidebarSearch();
      if (readerState.controller === api) closeTranscriptReader();
      if (refocus) returnFocus?.focus({ preventScroll: true });
    }

    triggerBtn?.addEventListener("click", (e) => {
      e.preventDefault();
      if (st.open) close(true);
      else open({ scope: "current" });
    });
    closeBtn?.addEventListener("click", () => close(true));
    clearBtn?.addEventListener("click", () => {
      input.value = "";
      void runSearch();
      input.focus({ preventScroll: true });
    });
    caseBtn?.addEventListener("click", () => {
      st.caseSensitive = !st.caseSensitive;
      caseBtn.setAttribute("aria-pressed", String(st.caseSensitive));
      if (input.value.trim()) void runSearch();
    });
    refreshBtn?.addEventListener("click", () => void runSearch({ refreshGen: true }));

    wrap.addEventListener("click", (e) => {
      const scopeBtn = e.target.closest("[data-ts-scope]");
      if (scopeBtn) {
        const next = scopeBtn.dataset.tsScope;
        if (next && next !== st.scope) {
          st.scope = next;
          syncScopeUI();
          void runSearch();
        }
        return;
      }
      const roleBtn = e.target.closest("[data-ts-role]");
      if (roleBtn) {
        st.role = roleBtn.dataset.tsRole || "";
        for (const b of $$("[data-ts-role]", wrap)) b.classList.toggle("on", (b.dataset.tsRole || "") === st.role);
        if (input.value.trim()) void runSearch();
        return;
      }
      const hitBtn = e.target.closest("[data-ts-idx]");
      if (hitBtn) {
        const idx = Number(hitBtn.dataset.tsIdx);
        const hit = st.hits[idx];
        if (!hit) return;
        setActiveHit(idx);
        openContextHit(hit, targetForHit(hit), {
          query: st.query,
          caseSensitive: st.caseSensitive,
          hits: st.hits,
          hitIdx: idx,
          controller: api,
        });
        return;
      }
      if (e.target.closest("[data-ts-load-more]")) {
        void runSearch({ append: true });
        return;
      }
      if (e.target.closest("[data-ts-cancel]")) {
        cancelPending();
        st.loading = false;
        st.slowLoading = false;
        renderResults();
        return;
      }
      if (e.target.closest("[data-ts-clear-filters]")) {
        st.role = "";
        st.engine = "";
        st.since = "all";
        st.session = "";
        for (const b of $$("[data-ts-role]", wrap)) b.classList.toggle("on", !b.dataset.tsRole);
        if (engineSel) { engineSel.value = ""; shared.syncPick?.(engineSel); }
        if (sinceSel) { sinceSel.value = "all"; shared.syncPick?.(sinceSel); }
        if (sessionSel) { sessionSel.value = ""; shared.syncPick?.(sessionSel); }
        void runSearch();
        return;
      }
      if (e.target.closest("[data-ts-switch-all]")) {
        st.scope = "all";
        syncScopeUI();
        void runSearch();
      }
    });

    engineSel?.addEventListener("change", () => { st.engine = engineSel.value; if (input.value.trim()) void runSearch(); });
    sinceSel?.addEventListener("change", () => { st.since = sinceSel.value; if (input.value.trim()) void runSearch(); });
    sessionSel?.addEventListener("change", () => { st.session = sessionSel.value; if (input.value.trim()) void runSearch(); });

    const onInput = (ev) => {
      if (ev.isComposing) return;
      clearBtn.hidden = !input.value.length;
      clearTimeout(st.debounce);
      st.debounce = setTimeout(() => { st.debounce = 0; void runSearch(); }, 200);
    };
    input?.addEventListener("input", onInput);
    input?.addEventListener("compositionend", onInput);
    input?.addEventListener("keydown", (e) => {
      if ((0, shared.composing)(e)) return;
      if (e.key === "ArrowDown" && st.hits.length) {
        e.preventDefault();
        setActiveHit((st.activeIdx + 1) % st.hits.length);
      } else if (e.key === "ArrowUp" && st.hits.length) {
        e.preventDefault();
        setActiveHit((st.activeIdx - 1 + st.hits.length) % st.hits.length);
      } else if (e.key === "Enter") {
        e.preventDefault();
        if (st.hits.length && input.value.trim() === st.query && !st.loading) {
          const idx = Math.max(0, st.activeIdx);
          const hit = st.hits[idx];
          if (hit) {
            setActiveHit(idx);
            openContextHit(hit, targetForHit(hit), {
              query: st.query,
              caseSensitive: st.caseSensitive,
              hits: st.hits,
              hitIdx: idx,
              controller: api,
            });
            return;
          }
        }
        void runSearch();
      }
    });

    const api = {
      viewKind,
      open,
      close,
      isOpen: () => st.open,
      isCrossSessionOpen: () => st.open && st.scope === "all",
      isInputFocused: () => document.activeElement === input,
      isViewActive,
      targetForHit,
      setActiveHit,
      markStaleGeneration() {
        st.staleGen = true;
        renderResults();
      },
      restoreFocus(hitIdx) {
        if (st.open) {
          if (typeof hitIdx === "number" && hitIdx >= 0) {
            const rebuiltHit = listEl.querySelector(`[data-ts-idx="${hitIdx}"]`);
            if (rebuiltHit?.isConnected) {
              rebuiltHit.focus({ preventScroll: true });
              return true;
            }
          }
          const activeHit = listEl.querySelector(".ts-hit.active");
          if (activeHit?.isConnected) {
            activeHit.focus({ preventScroll: true });
            return true;
          }
          if (input?.isConnected) {
            input.focus({ preventScroll: true });
            return true;
          }
        }
        if (triggerBtn?.isConnected) {
          triggerBtn.focus({ preventScroll: true });
          return true;
        }
        return false;
      },
      refreshSearch() {
        if (st.open && st.query) void runSearch({ refreshGen: true });
      },
      resetForSessionChange() {
        if (st.open && st.scope === "current") {
          st.staleGen = false;
          if (st.query) void runSearch({ refreshGen: true });
        }
      },
    };
    controllers.set(viewKind, api);
    return api;
  }

  const paneCtrl = createSearchController("pane", "#detail", "#detail > .d-head", "#detail > .d-head");
  const extCtrl = createSearchController("ext", "#v-ext", "#v-ext > .d-head", "#v-ext > .d-head");
  const duomuCtrl = createSearchController("duomu", "#v-duomu", "#super-search", null);

  let crossSearchTimer = 0;

  function closeAllSearchBars() {
    clearTimeout(crossSearchTimer);
    crossSearchTimer = 0;
    for (const c of controllers.values()) c.close(false);
    closeTranscriptReader(true);
  }

  function openTranscriptSearch(opts = {}) {
    if (shared.view === "pane" && paneCtrl) { paneCtrl.open(opts); return; }
    if (shared.view === "ext" && extCtrl) { extCtrl.open(opts); return; }
    openCrossSessionSearch(opts.query || "");
  }

  function openCrossSessionSearch(initialQuery = "") {
    clearTimeout(crossSearchTimer);
    crossSearchTimer = 0;
    const opts = { scope: "all", query: typeof initialQuery === "string" ? initialQuery : "", selectExisting: true };
    if (shared.view === "pane" && paneCtrl) { paneCtrl.open(opts); return; }
    if (shared.view === "ext" && extCtrl) { extCtrl.open(opts); return; }
    if (isDuomuMainView()) { duomuCtrl?.open(opts); return; }
    (0, shared.followHash)?.(mainChatHref());
    crossSearchTimer = setTimeout(() => {
      crossSearchTimer = 0;
      if (isDuomuMainView()) duomuCtrl?.open(opts);
    }, 80);
  }

  // ───────────────────────────── Sidebar "搜全文" trigger & zero-match fallback
  const sideInput = $("#side-search-input");
  const ftBtn = $("#side-search-fulltext");
  const ftTipLabel = $("#side-search-fulltext-tip strong");

  function activeCrossSessionSearch() {
    return [...controllers.values()].find((ctrl) => ctrl.isViewActive() && ctrl.isCrossSessionOpen());
  }

  function syncSidebarSearch() {
    if (!ftBtn) return;
    const ctrl = activeCrossSessionSearch();
    const expanded = String(!!ctrl);
    const label = ctrl ? tx("tsearch.sideFulltextClose", "关闭全文搜索") : tx("tsearch.sideFulltext", "搜全文");
    ftBtn.setAttribute("aria-expanded", expanded);
    ftBtn.setAttribute("aria-pressed", expanded);
    ftBtn.setAttribute("aria-label", label);
    ftTipLabel.textContent = label;
  }

  if (ftBtn) {
    ftBtn.innerHTML = ico("text-search");
    $("#side-search-fulltext-tip .tip-sub").textContent = isMac ? "⇧⌘F" : "Ctrl+Shift+F";
    ftBtn.setAttribute("aria-keyshortcuts", isMac ? "Meta+Shift+F" : "Control+Shift+F");
    syncSidebarSearch();
    globalThis.DuomuI18n?.onChange?.(syncSidebarSearch);
    ftBtn.addEventListener("click", () => {
      if (activeCrossSessionSearch() || crossSearchTimer) {
        closeAllSearchBars();
        ftBtn.focus({ preventScroll: true });
      } else {
        const query = sideInput.value.trim();
        if (duomuCtrl && sidebarSearchAnchor && shared.narrow() && !shared.view) {
          duomuCtrl.open({ scope: "all", query, selectExisting: true, sidebar: true });
        } else {
          openCrossSessionSearch(query);
        }
      }
    });
  }

  // Click delegation for sidebar zero-match fallback button ("在所有会话正文中搜索").
  $("#side-groups")?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-side-fulltext]");
    if (!btn) return;
    e.preventDefault();
    openCrossSessionSearch(btn.dataset.sideFulltext || sideInput?.value?.trim() || "");
  });

  // Main chat #super-search scope switcher ("对话与任务" | "Agent 会话").
  const ssBar = $("#super-search .ss-bar");
  const ssInput = $("#super-search-input");
  if (ssBar && !$("#super-search-scope")) {
    const scopeSeg = Object.assign(document.createElement("div"), {
      className: "seg ss-scope-seg",
      id: "super-search-scope",
      role: "tablist",
    });
    scopeSeg.innerHTML = `<button type="button" role="tab" data-ss-mode="main" class="on" aria-selected="true">${esc(tx("tsearch.scopeMainChat", "对话与任务"))}</button><button type="button" role="tab" data-ss-mode="sessions" aria-selected="false">${esc(tx("tsearch.scopeAgentSessions", "Agent 会话"))}</button>`;
    ssBar.insertBefore(scopeSeg, ssBar.firstChild);
    scopeSeg.addEventListener("click", (e) => {
      const btn = e.target.closest("[data-ss-mode]");
      if (!btn || btn.dataset.ssMode !== "sessions") return;
      e.preventDefault();
      const q = ssInput?.value?.trim() || "";
      $("#super-search-close")?.click();
      openCrossSessionSearch(q);
    });
  }

  // ───────────────────────────── Global keyboard shortcuts
  document.addEventListener("keydown", (e) => {
    if (document.querySelector("dialog[open]:not(#transcript-view)")) return;
    const mod = (e.metaKey || e.ctrlKey) && !e.altKey;
    const key = e.key.toLowerCase();

    // Shift+Cmd/Ctrl+F -> cross-session full-text search from anywhere.
    if (mod && e.shiftKey && key === "f") {
      e.preventDefault();
      openCrossSessionSearch(sideInput?.value?.trim() || "");
      return;
    }

    // Cmd/Ctrl+F inside Agent session -> session full-text search;
    // pressing Cmd/Ctrl+F again while focused in search input lets native find run.
    if (mod && !e.shiftKey && key === "f") {
      const ctrl = shared.view === "pane" ? paneCtrl : shared.view === "ext" ? extCtrl : null;
      if (!ctrl || !ctrl.isViewActive()) return;
      if (ctrl.isOpen() && ctrl.isInputFocused()) return; // allow browser native find on second press
      e.preventDefault();
      ctrl.open({ scope: "current", selectExisting: true });
      return;
    }

    // Escape: close context reader first, then open search bar.
    if (e.key === "Escape" && !(0, shared.composing)(e)) {
      if (readerState.open) {
        e.preventDefault();
        closeTranscriptReader();
        return;
      }
      for (const ctrl of controllers.values()) {
        if (ctrl.isOpen() && ctrl.isViewActive()) {
          e.preventDefault();
          ctrl.close(true);
          return;
        }
      }
    }
  });

  function closeInactiveDuomuSearch() {
    if (duomuCtrl?.isOpen() && !duomuCtrl.isViewActive()) duomuCtrl.close(false);
  }

  shared.narrowMQ.addEventListener("change", closeInactiveDuomuSearch);

  // Watch hash / session switches to refresh single-session results or close stale reader on narrow screens.
  addEventListener("hashchange", () => {
    if (shouldUseModalReader() && readerState.open) closeTranscriptReader(true);
    setTimeout(() => {
      paneCtrl?.resetForSessionChange();
      extCtrl?.resetForSessionChange();
      closeInactiveDuomuSearch();
      syncSidebarSearch();
    }, 60);
  });
});
