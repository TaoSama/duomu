/* Read-only context preview for search hits. */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openContextHit() { return openContextHit; },
    get closeTranscriptReader() { return closeTranscriptReader; },
    get searchPreviewLoc() { return searchPreviewLoc; },
    get searchRoleLabel() { return roleDisplayLabel; },
    get searchTurnTime() { return formatTurnTime; },
  };

  const model = globalThis.duomuTranscriptSearchModel;
  const $ = (s, el) => (0, shared.$)(s, el);
  const $$ = (s, el) => (0, shared.$$)(s, el);
  const esc = (s) => (0, shared.esc)(s);
  const ico = (name) => (0, shared.ico)(name);
  const tx = (key, fallback, vars) => shared.tx(key, fallback, vars);

  const readerEl = $("#search-preview");
  if (!model || !readerEl) return;
  readerEl.innerHTML = `
      <div class="tr-inner">
        <header class="tr-head">
          <button type="button" class="icon-btn fv-back" id="tr-back" data-i18n-aria="tsearch.readerBack" data-i18n-title="tsearch.readerBack" aria-label="${esc(tx("tsearch.readerBack", "返回结果"))}" title="${esc(tx("tsearch.readerBack", "返回结果"))}">${ico("chevron-left")}</button>
          <div class="tr-head-title">
            <div class="tr-head-name"><h3 id="tr-title" tabindex="-1"></h3><span class="fv-lang" id="tr-engine" hidden></span></div>
            <div class="tr-head-meta mono" id="tr-meta"></div>
          </div>
          <div class="tr-step" id="tr-step" hidden>
            <button type="button" class="icon-btn fv-act-btn" id="tr-prev" data-i18n-aria="tsearch.readerPrev" data-i18n-title="tsearch.readerPrev" aria-label="${esc(tx("tsearch.readerPrev", "上一条命中"))}" title="${esc(tx("tsearch.readerPrev", "上一条命中"))}">${ico("chevron-up")}</button>
            <span class="tr-step-pos" id="tr-step-pos"></span>
            <button type="button" class="icon-btn fv-act-btn" id="tr-next" data-i18n-aria="tsearch.readerNext" data-i18n-title="tsearch.readerNext" aria-label="${esc(tx("tsearch.readerNext", "下一条命中"))}" title="${esc(tx("tsearch.readerNext", "下一条命中"))}">${ico("chevron-down")}</button>
          </div>
        </header>
        <div class="tr-subbar" id="tr-subbar">
          <span class="tr-subbar-meta" id="tr-subbar-meta"></span>
          <button type="button" class="btn small ghost" id="tr-raw-toggle" aria-pressed="false"></button>
        </div>
        <div class="tr-body" id="tr-body" tabindex="-1"></div>
        <footer class="tr-foot">
          <span class="search-copy-status" role="status"></span>
          <div class="tr-foot-acts">
            <button type="button" class="btn small" id="tr-copy-btn" data-i18n="tsearch.copyExcerpt">${esc(tx("tsearch.copyExcerpt", "复制摘录"))}</button>
            <button type="button" class="btn small ghost" id="tr-quote-btn" data-i18n="search.quote">${esc(tx("search.quote", "引用"))}</button>
            <button type="button" class="btn small primary" id="tr-locate-btn">${esc(tx("tsearch.locateInSession", "在原会话定位"))}</button>
          </div>
        </footer>
      </div>
  `;

  const trTitle = $("#tr-title"), trEngine = $("#tr-engine"), trMeta = $("#tr-meta");
  const trStep = $("#tr-step"), trPrev = $("#tr-prev"), trNext = $("#tr-next"), trStepPos = $("#tr-step-pos");
  const trSubMeta = $("#tr-subbar-meta"), trRawToggle = $("#tr-raw-toggle");
  const trBody = $("#tr-body"), trCopyBtn = $("#tr-copy-btn"), trLocateBtn = $("#tr-locate-btn");
  const trQuoteBtn = $("#tr-quote-btn");

  const readerState = { seq: 0 };

  function searchPreviewLoc(hit) {
    return readerState.hitMeta?.key === hit.key ? readerState.loc : null;
  }

  function closeTranscriptReader() {
    readerState.abort?.abort();
    readerState.hitMeta = readerState.response = null;
    trBody.replaceChildren();
    renderContextReader();
  }

  function roleDisplayLabel(role, toolName) {
    if (role === "user") return tx("tsearch.badgeUser", "提问");
    if (role === "tool") {
      const base = tx("tsearch.badgeTool", "工具");
      return toolName ? `${base} · ${toolName}` : base;
    }
    return tx("tsearch.badgeAssistant", "回答");
  }

  const fallbackTime = (() => {
    let fmt, fmtTz = "";
    return (n) => {
      const d = new Date(n);
      if (isNaN(d)) return "Invalid Date";
      const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
      if (!fmt || fmtTz !== tz) {
        fmtTz = tz;
        fmt = new Intl.DateTimeFormat([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
      }
      return fmt.format(d);
    };
  })();
  function formatTurnTime(ms) {
    const n = Number(ms || 0);
    if (!n) return "";
    return typeof shared.sepTime === "function" ? (0, shared.sepTime)(n) : fallbackTime(n);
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

  function syncStep() {
    const hasHits = readerState.hits.length > 0 && readerState.hitIdx >= 0;
    trStep.hidden = !hasHits;
    if (hasHits) {
      const hasQuery = !!String(readerState.query || "").trim();
      trStepPos.textContent = hasQuery ? `${readerState.hitIdx + 1} / ${readerState.hits.length}` : "";
      trStepPos.hidden = !hasQuery;
      trPrev.disabled = readerState.hitIdx <= 0;
      trNext.disabled = readerState.hitIdx >= readerState.hits.length - 1;
    }

  }

  function syncReaderActions(target) {
    trRawToggle.setAttribute("aria-pressed", String(readerState.rawMode));
    trRawToggle.textContent = readerState.rawMode
      ? tx("tsearch.viewFormatted", "查看排版")
      : tx("tsearch.viewRaw", "查看原文");

    const sameSession = shared.viewingSearchSession(target);
    trLocateBtn.textContent = sameSession || !target.sessionRef
      ? tx("tsearch.locateInSession", "在原会话定位")
      : tx("tsearch.openSession", "打开该会话");
  }

  function renderContextReader({ preserveScroll = false } = {}) {
    readerEl.classList.toggle("has-hit", !!readerState.hitMeta);
    if (!readerState.hitMeta) return;
    const target = readerState.target || {};
    const engName = target.kind ? model.engineDisplayName(target.kind) : "";
    trTitle.textContent = target.title || tx("tsearch.readerTitle", "原文上下文");
    trEngine.textContent = engName;
    trEngine.hidden = !target.kind;

    const metaParts = [];
    if (target.cwd) metaParts.push(target.cwd);
    if (target.machine) metaParts.push((0, shared.machineName)?.(target.machine) || target.machine);
    trMeta.textContent = metaParts.filter(Boolean).join(" · ");

    syncStep();

    syncReaderActions(target);
    trLocateBtn.disabled = !!target.sessionRef && !readerState.loc;
    trQuoteBtn.disabled = true;
    trRawToggle.disabled = !readerState.response?.items?.length;

    if (readerState.loading && !readerState.response) {
      trSubMeta.textContent = "";
      trBody.innerHTML = `<div class="ts-loading-row"><span class="spinner" aria-hidden="true"></span><span>${esc(tx("tsearch.contextLoading", "正在读取原文上下文…"))}</span></div>`;
      trCopyBtn.disabled = true;
      return;
    }

    const data = readerState.response;
    if (!data || !Array.isArray(data.items) || !data.items.length) {
      trSubMeta.textContent = "";
      trCopyBtn.disabled = true;
      trBody.textContent = tx("search.contextEmpty", "没有可预览的正文");
      return;
    }

    const targetItem = data.items.find((it) => it.target) || data.items[0];
    trCopyBtn.disabled = !targetItem;
    trQuoteBtn.disabled = !targetItem;
    const turnStr = targetItem?.turn ? tx("tsearch.turnLabel", "第 {n} 轮", { n: targetItem.turn }) : "";
    const roleStr = roleDisplayLabel(targetItem?.role, targetItem?.tool_name);
    trSubMeta.textContent = [turnStr, targetItem?.who || roleStr].filter(Boolean).join(" · ");

    const parts = [];
    if (data.more_before) {
      parts.push(`<button type="button" class="btn small tr-edge-btn" data-tr-more="before">${esc(tx("tsearch.loadBefore", "阅读前文"))}</button>`);
    }

    const hasQuery = !!String(readerState.query || "").trim();
    for (const item of data.items) {
      const isTarget = !!item.target;
      const who = item.who || (item.role === "user"
        ? tx("tsearch.you", "你")
        : item.role === "tool"
          ? tx("tsearch.toolHeading", "工具调用 · {name}", { name: item.tool_name || "Tool" })
          : engName);
      const tLabel = item.turn ? tx("tsearch.turnLabel", "第 {n} 轮", { n: item.turn }) : "";
      const timeStr = formatTurnTime(item.at);
      const metaLine = [tLabel, timeStr].filter(Boolean).join(" · ");
      const hitBadge = isTarget && hasQuery ? `<span class="tr-turn-hit-pill">${esc(tx("tsearch.hitBadge", "命中原文"))}</span>` : "";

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
        const text = window.duomuMemoryCite?.strip ? window.duomuMemoryCite.strip(item.text) : (item.text || "");
        bodyHTML = `<div class="tr-turn-text is-user">${model.highlightTermsHTML(text, readerState.query, readerState.caseSensitive, esc)}</div>`;
      } else {
        const text = window.duomuMemoryCite?.strip ? window.duomuMemoryCite.strip(item.text) : (item.text || "");
        const rendered = typeof shared.md === "function" ? (0, shared.md)(text, { session: true, rich: false }) : esc(text);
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

    const previousTop = trBody.scrollTop;
    trBody.innerHTML = parts.join("");
    for (const mdNode of $$("[data-tr-md]", trBody)) {
      highlightRenderedNode(mdNode, readerState.query, readerState.caseSensitive);
    }

    if (preserveScroll) {
      trBody.scrollTop = previousTop;
      return;
    }
    // Scroll target turn (or exact matched tool output line) into comfortable view.
    requestAnimationFrame(() => {
      if (readerState.response !== data || !readerEl.offsetWidth) return;
      const hitLine = trBody.querySelector(".tr-turn.is-target .tr-code-line.is-hit");
      const targetNode = hitLine || trBody.querySelector(".tr-turn.is-target");
      if (targetNode) trBody.scrollTop += targetNode.getBoundingClientRect().top - trBody.getBoundingClientRect().top - 16;
    });
  }

  async function fetchContext(opts = {}) {
    const target = readerState.target;
    const loc = readerState.loc;
    const endpoint = model.buildSearchEndpoint(target);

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
      if (!readerState.load && !endpoint) throw new Error(tx("tsearch.contextFailed", "读取原文上下文失败"));
      const data = readerState.load
        ? await readerState.load(readerState.contextBefore, readerState.contextAfter, ctrl.signal)
        : await (0, shared.api)(endpoint, { body, signal: ctrl.signal });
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
              readerState.hitMeta = { ...relocated, key: readerState.hitMeta.key };
              return fetchContext({ ...opts, reconfirmedGen: true });
            }
          } catch {
            if (ctrl.signal.aborted || seq !== readerState.seq) return;
          }
        }
        const staleMsg = tx("tsearch.contextStale", "会话记录已更新，未能重新定位到原命中，请刷新搜索结果");
        trSubMeta.textContent = "";
        trQuoteBtn.disabled = true;
        trCopyBtn.disabled = true;
        trBody.innerHTML = `<div class="ts-empty">${ico("triangle-alert")}<p class="ts-empty-title" data-i18n="tsearch.contextStale">${esc(staleMsg)}</p><div class="ts-empty-acts"><button type="button" class="btn small" data-tr-recheck data-i18n="tsearch.refresh">${esc(tx("tsearch.refresh", "刷新"))}</button></div></div>`;
        return;
      }
      const msg = err?.status === 503
        ? tx("tsearch.offlineNode", "该电脑当前离线，无法读取会话全文")
        : (err?.message || tx("tsearch.contextFailed", "读取原文上下文失败"));
      trSubMeta.textContent = "";
      trCopyBtn.disabled = true;
      trQuoteBtn.disabled = true;
      trBody.innerHTML = `<div class="ts-empty">${ico("triangle-alert")}<p class="ts-empty-title">${esc(msg)}</p></div>`;
    } finally {
      if (readerState.abort === ctrl) readerState.abort = null;
    }
  }

  function openContextHit(hit, target, context = {}) {
    if (!hit || !target) {
      closeTranscriptReader();
      return;
    }
    const same = readerState.hitMeta?.key === hit.key && readerState.query === (context.query || "")
      && readerState.caseSensitive === !!context.caseSensitive;
    readerState.hits = context.hits;
    readerState.hitIdx = context.hitIdx;
    if (same) {
      syncStep();
      return;
    }
    $(".search-copy-status", readerEl).textContent = "";
    readerState.load = context.load;
    readerState.rawMode = false;
    readerState.target = { ...target };
    readerState.loc = hit.loc ? { ...hit.loc } : null;
    readerState.hitMeta = { ...hit };
    readerState.query = context.query ?? "";
    readerState.caseSensitive = !!context.caseSensitive;
    readerState.contextBefore = 3;
    readerState.contextAfter = 3;
    readerState.chunkStart = null;
    readerState.controller = context.controller || null;
    void fetchContext();
  }

  globalThis.DuomuI18n?.onChange(() => {
    if (!readerState.hitMeta) return;
    if ($(".ts-empty-title", trBody)) syncReaderActions(readerState.target);
    else renderContextReader({ preserveScroll: true });
  });

  $("#tr-back").addEventListener("click", () => shared.backSearchPreview());
  trPrev.addEventListener("click", () => shared.stepSearchHit(-1));
  trNext.addEventListener("click", () => shared.stepSearchHit(1));
  trRawToggle?.addEventListener("click", () => {
    readerState.rawMode = !readerState.rawMode;
    renderContextReader();
  });
  trBody?.addEventListener("click", (e) => {
    if (e.target.closest("[data-tr-recheck]")) {
      readerState.controller?.refreshSearch?.();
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

  const targetItem = () => readerState.response?.items?.find((item) => item.target);
  trCopyBtn.addEventListener("click", async () => {
    const item = targetItem();
    if (!item) return;
    const key = readerState.hitMeta.key;
    const text = model.buildExcerptCopyText(item, {
      title: readerState.target.title,
      engineLabel: readerState.target.kind ? model.engineDisplayName(readerState.target.kind) : "",
    });
    const dialog = readerEl.closest("dialog");
    const copied = await (0, shared.copyText)(text, dialog);
    if (!dialog.open || readerState.hitMeta?.key !== key) return;
    $(".search-copy-status", readerEl).textContent = copied
      ? tx("tsearch.copiedExcerpt", "已复制摘录")
      : tx("tsearch.copyFallback", "未能自动写入剪贴板，请手动选中原文复制");
    trCopyBtn.focus({ preventScroll: true });
  });
  trQuoteBtn.addEventListener("click", () => {
    const item = targetItem();
    if (!item) return;
    const text = item.role === "tool" ? item.tool_output || item.tool_input : item.text;
    if (!text) return;
    const who = readerState.target.title;
    shared.closeGlobalSearch();
    shared.quoteSearchHit(who, text);
  });
  trLocateBtn.addEventListener("click", () => shared.jumpSearchHit(readerState.loc));
});
