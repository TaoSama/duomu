duomuApp.register(function* (shared) {
  "use strict";
  const { esc, unesc } = window.duomuMarkdown;
  const icon = (name) => window.duomuIcons?.svg(name) || "";
  const tx = (key, zh, vars) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(key, vars, zh)
    : vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : zh;
  const OPEN = "&lt;oai-mem-citation&gt;", CLOSE = "&lt;/oai-mem-citation&gt;";
  const ENTRIES_OPEN = "&lt;citation_entries&gt;", ENTRIES_CLOSE = "&lt;/citation_entries&gt;";
  const OPEN_RE = /&lt;oai-mem-citation&gt;/gi, CLOSE_RE = /&lt;\/oai-mem-citation&gt;/gi;
  const ENTRIES_OPEN_RE = /&lt;citation_entries&gt;/gi, ENTRIES_CLOSE_RE = /&lt;\/citation_entries&gt;/gi;
  const TRACKING_RE = /&lt;(?:rollout_ids|thread_ids)&gt;/i;
  function find(text, pattern, start = 0) {
    pattern.lastIndex = start;
    const match = pattern.exec(text);
    return match ? match.index : -1;
  }
  const MAX_PATH_LENGTH = 240, MAX_NOTE_LENGTH = 600, MAX_DETAIL_CACHE = 100, HOVER_CLOSE_DELAY = 140;
  const SIMPLE = /&lt;oai-mem-citation&gt;[ \t]*\[memory:([^\]\n]+?)\][ \t]*&lt;\/oai-mem-citation&gt;/gi;
  const NOTED = /&lt;oai-mem-citation&gt;\[memory-cite:([^\]\n]*)\]&lt;\/oai-mem-citation&gt;/gi;
  function isEscaped(text, index) {
    let slashes = 0;
    for (let i = index - 1; i >= 0 && text[i] === "\\"; i--) slashes++;
    return slashes % 2 === 1;
  }
  function clip(text) {
    const chars = [...String(text || "").trim()];
    return chars.length > MAX_NOTE_LENGTH ? chars.slice(0, MAX_NOTE_LENGTH - 1).join("") + "…" : chars.join("");
  }
  function makeCitation(path, start = 0, end = 0, note = "") {
    path = String(path || "").trim();
    if (!path || path.length > MAX_PATH_LENGTH || !/\.md$/i.test(path) || /^[~\\/]/.test(path) || /^[A-Za-z]:/.test(path) || /[\x00-\x1f\\<>"'`]/.test(path)) return null;
    if (path.split("/").some((part) => !part || part === "." || part === "..")) return null;
    start = start ? Number(start) : 0;
    end = end ? Number(end) : start;
    if (!Number.isSafeInteger(start) || !Number.isSafeInteger(end) || start < 0 || end < start || (start === 0 && end !== 0)) return null;
    note = clip(note);
    return { path, start, end, note };
  }
  function parseSimple(raw) {
    const match = /^(.+?)(?:#L([1-9]\d*)(?:-L?([1-9]\d*))?)?$/i.exec(raw.trim());
    return match ? makeCitation(match[1], match[2], match[3]) : null;
  }
  function parseEntry(line) {
    line = line.trim();
    const parsed = /^(.+)\|note=\[([\s\S]*)\]$/i.exec(line);
    if (!parsed) return null;
    const location = parsed[1].trim();
    const note = parsed[2].trim();
    const colon = location.lastIndexOf(":");
    if (colon < 1) return null;
    const range = /^([1-9]\d*)(?:-([1-9]\d*))?$/.exec(location.slice(colon + 1).trim());
    if (!range) return null;
    return makeCitation(location.slice(0, colon), range[1], range[2], note);
  }
  function key(citation) {
    return citation.path + (citation.start ? `#L${citation.start}${citation.end !== citation.start ? `-L${citation.end}` : ""}` : "");
  }
  function baseTitle(citation) {
    const name = citation.path.split("/").pop().replace(/\.md$/i, "");
    return name.replace(/[-_]+/g, " ").trim() || name;
  }
  function detail(citation) {
    const fixtures = window.__duomuDemoCitations;
    const fixture = fixtures && Object.hasOwn(fixtures, key(citation)) ? fixtures[key(citation)] : null;
    const text = (value, fallback = "") => typeof value === "string" ? value : fallback;
    const title = text(fixture?.title, baseTitle(citation));
    const lines = citation.start ? `L${citation.start}${citation.end !== citation.start ? `-${citation.end}` : ""}` : "";
    return {
      title,
      label: text(fixture?.label, `${tx("memCite.label", "记忆")} · ${title}`),
      source: text(fixture?.path, `memory/${citation.path}${lines ? ` · ${lines}` : ""}`),
      updated: text(fixture?.updated),
      summary: text(fixture?.excerpt, citation.note),
    };
  }
  function html(citation) {
    const d = detail(citation);
    const start = citation.start ? ` data-mem-cite-start="${citation.start}"` : "";
    const end = citation.end ? ` data-mem-cite-end="${citation.end}"` : "";
    return `<button type="button" class="mem-cite" data-mem-cite-file="${esc(citation.path)}"${start}${end} data-mem-cite-note="${esc(citation.note)}" aria-haspopup="dialog" aria-expanded="false" title="${esc(d.title)}">${icon("book-open")}<span>${esc(d.label)}</span></button>`;
  }
  function fromButton(button) {
    return makeCitation(button.dataset.memCiteFile, button.dataset.memCiteStart, button.dataset.memCiteEnd, button.dataset.memCiteNote);
  }
  function inline(text, keep) {
    if (!/oai-mem-citation/i.test(text)) return text;
    return text.replace(NOTED, (match, payload) => {
      try {
        const fields = JSON.parse(decodeURIComponent(payload));
        if (!Array.isArray(fields) || fields.length !== 4) return match;
        const citation = makeCitation(...fields);
        return citation ? keep(html(citation)) : match;
      } catch (error) {
        if (error instanceof URIError || error instanceof SyntaxError) return match;
        throw error;
      }
    }).replace(SIMPLE, (match, raw) => {
      const citation = parseSimple(unesc(raw));
      return citation ? keep(html(citation)) : match;
    });
  }
  function realEntries(payload) {
    if (/\n[ \t]+\S/.test(payload)) return null;
    const entriesAt = find(payload, ENTRIES_OPEN_RE);
    const tracked = TRACKING_RE.test(payload);
    if (entriesAt < 0) return tracked ? [] : null;
    const entriesEnd = find(payload, ENTRIES_CLOSE_RE, entriesAt + ENTRIES_OPEN.length);
    if (entriesEnd < 0) return null;
    const body = unesc(payload.slice(entriesAt + ENTRIES_OPEN.length, entriesEnd));
    const lines = body.split("\n").filter((line) => line.trim());
    if (!lines.length) return null;
    const citations = lines.map(parseEntry);
    return citations.every(Boolean) ? citations : null;
  }
  function notedMarker(citation) {
    return `${OPEN}[memory-cite:${encodeURIComponent(JSON.stringify([citation.path, citation.start, citation.end, citation.note]))}]${CLOSE}`;
  }
  function rewrite(text) {
    let openAt = find(text, OPEN_RE, 0);
    if (openAt < 0) return text;
    let out = "", i = 0;
    while (i < text.length) {
      if (openAt < i) openAt = find(text, OPEN_RE, i);
      if (openAt < 0) { out += text.slice(i); break; }
      const tick = text.indexOf("`", i);
      if (tick >= 0 && tick < openAt) {
        let ticks = 1;
        while (text[tick + ticks] === "`") ticks++;
        let close = -1;
        const lineEnd = text.indexOf("\n", tick + ticks);
        const searchEnd = lineEnd < 0 ? text.length : lineEnd;
        if (!isEscaped(text, tick)) {
          for (let j = tick + ticks; j < searchEnd; j++) {
            if (text[j] !== "`") continue;
            let count = 1;
            while (text[j + count] === "`") count++;
            if (count === ticks) { close = j; break; }
            j += count - 1;
          }
        }
        if (close >= 0) {
          out += text.slice(i, close + ticks);
          i = close + ticks;
        } else {
          out += text.slice(i, tick + ticks);
          i = tick + ticks;
        }
        continue;
      }
      out += text.slice(i, openAt);
      const closeAt = find(text, CLOSE_RE, openAt + OPEN.length);
      if (closeAt < 0) { out += text.slice(openAt); break; }
      const citations = realEntries(text.slice(openAt + OPEN.length, closeAt));
      if (citations === null) {
        out += text.slice(openAt, openAt + OPEN.length);
        i = openAt + OPEN.length;
      } else {
        const markers = citations.map(notedMarker).join(" ");
        if (markers && out && !/\s$/.test(out)) out += " ";
        out += markers;
        i = closeAt + CLOSE.length;
        if (markers && i < text.length && !/^\s/.test(text[i])) out += " ";
      }
    }
    return out;
  }
  function memoryDetail(citation, file, formatTime) {
    if (!file || typeof file.text !== "string") return null;
    const lines = file.text.replace(/\r\n?/g, "\n").split("\n");
    const selected = citation.start ? lines.slice(citation.start - 1, citation.end) : lines.filter((line) => line.trim() && !/^\s*#{1,4}\s/.test(line));
    const summary = clip(selected.join("\n"));
    if (!summary) return null;
    let heading = "";
    for (const line of lines) {
      const match = /^\s*#{1,4}\s+(.+?)\s*$/.exec(line);
      if (match) { heading = match[1]; break; }
    }
    return { title: heading || baseTitle(citation), summary, updated: formatTime(file.mod) };
  }
  function place(rect, width, height, viewportWidth, viewportHeight) {
    const left = Math.max(12, Math.min(rect.left, viewportWidth - width - 12));
    const below = Math.max(0, viewportHeight - rect.bottom - 24);
    const above = Math.max(0, rect.top - 20);
    const maxHeight = height <= below || below >= above ? below : above;
    const shownHeight = Math.min(height, maxHeight);
    let top = rect.bottom + 8;
    if (top + shownHeight > viewportHeight - 16) top = Math.max(12, rect.top - shownHeight - 8);
    return { left: Math.round(left), top: Math.round(top), maxHeight };
  }
  const strip = (text) => String(text || "").replace(/<oai-mem-citation>[\s\S]*?<\/oai-mem-citation>/gi, "").trimEnd();
  window.duomuMemoryCite = { inline, rewrite, strip, detail, memoryDetail, place };
  yield;

  const pop = document.createElement("div");
  pop.id = "mem-cite-pop";
  pop.className = "mem-cite-pop";
  pop.setAttribute("role", "dialog");
  pop.setAttribute("aria-label", tx("memCite.detailAria", "记忆引用详情"));
  pop.tabIndex = -1;
  pop.hidden = true;
  const scroll = document.createElement("div");
  scroll.id = "mem-cite-pop-scroll";
  scroll.className = "mem-cite-pop-scroll";
  scroll.tabIndex = 0;
  scroll.setAttribute("role", "region");
  scroll.setAttribute("aria-label", tx("memCite.detailAria", "记忆引用详情"));
  pop.append(scroll);
  const sheet = document.createElement("dialog");
  sheet.id = "mem-cite-sheet";
  sheet.className = "sheet mem-cite-sheet";
  sheet.setAttribute("aria-labelledby", "mem-cite-sheet-title");
  sheet.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><h3 id="mem-cite-sheet-title"></h3><button type="button" class="icon-btn" data-mem-cite-close aria-label="${esc(tx("common.close", "关闭"))}" title="${esc(tx("common.close", "关闭"))}">${icon("x")}</button></header>
    <div class="sheet-body"><div class="mem-cite-pop-path"></div><p class="mem-cite-pop-excerpt"></p></div>`;
  document.body.append(pop, sheet);
  let active = null, activeAutoEntryId = "", mode = "", pinned = false, sheetButton = null, closeTimer = 0, positionFrame = 0;
  function cancelClose() {
    clearTimeout(closeTimer);
    closeTimer = 0;
  }
  function cancelPosition() {
    if (positionFrame) cancelAnimationFrame(positionFrame);
    positionFrame = 0;
  }
  const excerpt = (d) => d.summary ? `<p class="mem-cite-pop-excerpt">${esc(d.summary)}</p>` : "";
  const header = (d) => `<div class="mem-cite-pop-head"><span class="mem-cite-pop-src">${icon("book-open")}<span>${esc(d.title)}</span></span>${d.updated ? `<span class="mem-cite-pop-time">${esc(d.updated)}</span>` : ""}</div>`;
  const source = (d) => `<div class="mem-cite-pop-path" title="${esc(d.source)}">${esc(d.source)}</div>`;
  const detailCache = new Map();
  let memoryListPromise = null;
  function memoryFiles() {
    if (!memoryListPromise) {
      const request = shared.autoData?.memory
        ? Promise.resolve(shared.autoData.memory)
        : (0, shared.fetchAuto)("memory");
      memoryListPromise = request.then((data) => Array.isArray(data.files) ? data.files : []).catch((error) => {
        memoryListPromise = null;
        throw error;
      });
    }
    return memoryListPromise;
  }
  const currentDetail = (citation) => ({ ...detail(citation), ...detailCache.get(key(citation)) });
  function renderPop(citation) {
    const d = currentDetail(citation);
    scroll.innerHTML = `${header(d)}${source(d)}${excerpt(d)}<div class="mem-cite-pop-foot"><span>${esc(tx("memCite.fragment", "Codex 记忆片段"))}</span><button type="button" class="mem-cite-pop-link" data-mem-cite-open data-tab-url="${esc((0, shared.memoryHash)(citation.path))}"><span>${esc(tx("memCite.openFull", "查看完整记忆"))}</span>${icon("arrow-up-right")}</button></div>`;
  }
  function fillSheet(d) {
    sheet.querySelector("h3").textContent = d.title;
    const path = sheet.querySelector(".mem-cite-pop-path");
    path.textContent = d.source + (d.updated ? ` · ${d.updated}` : "");
    path.title = path.textContent;
    const body = sheet.querySelector(".mem-cite-pop-excerpt");
    body.textContent = d.summary;
    body.hidden = !d.summary;
  }
  async function loadDetail(citation, button) {
    const cacheKey = key(citation);
    if (detail(citation).summary || detailCache.has(cacheKey)) return;
    try {
      const files = await memoryFiles();
      const file = files.find((item) => item?.name === citation.path);
      const loaded = memoryDetail(citation, file, (0, shared.when));
      if (detailCache.size >= MAX_DETAIL_CACHE) detailCache.delete(detailCache.keys().next().value);
      detailCache.set(cacheKey, loaded || {});
    } catch (error) {
      console.warn(tx("memCite.summaryFailed", "读取记忆摘要失败"), error);
    }
    if (active !== button) return;
    if (mode === "pop") { renderPop(citation); position(); }
    else if (mode === "sheet") fillSheet(currentDetail(citation));
  }
  function deactivate(button) {
    if (!button) return;
    button.setAttribute("aria-expanded", "false");
    button.removeAttribute("aria-controls");
  }
  function position() {
    cancelPosition();
    if (mode !== "pop" || !active) return;
    if (!active.isConnected) { closePop(); return; }
    const rect = active.getBoundingClientRect();
    if (rect.bottom < 0 || rect.top > innerHeight) { closePop(); return; }
    scroll.style.maxHeight = "";
    const point = place(rect, pop.offsetWidth || 320, pop.offsetHeight || 150, innerWidth, innerHeight);
    scroll.style.maxHeight = point.maxHeight + "px";
    pop.style.left = point.left + "px";
    pop.style.top = point.top + "px";
  }
  function schedulePosition() {
    if (mode !== "pop" || positionFrame) return;
    positionFrame = requestAnimationFrame(position);
  }
  function renderAutoRecallPop(details) {
    const hitsHTML = (details.hits || []).map((h) => `<li class="mem-cite-hit"><span class="mem-cite-hit-path" title="memory/${esc(h.path)}">memory/${esc(h.path)}</span><span class="mem-cite-hit-tag">${esc(h.tag)}</span></li>`).join("");
    const cfgBtn = details.project
      ? `<button type="button" class="mem-cite-pop-link" data-auto-recall-config="${esc(details.project)}"><span>${esc(tx("memCite.projectConfig", "项目配置"))}</span>${icon("arrow-up-right")}</button>`
      : "";
    const openBtn = details.firstPath
      ? `<button type="button" class="mem-cite-pop-link" data-auto-recall-open="${esc(details.firstPath)}"><span>${esc(tx("memCite.openFull", "查看完整记忆"))}</span>${icon("arrow-up-right")}</button>`
      : "";
    scroll.innerHTML = `<div class="mem-cite-pop-head"><span class="mem-cite-pop-src">${icon("book-open")}<span>${esc(details.title)}</span></span></div>
      <div class="mem-cite-pop-path" title="${esc(details.scopeLine)}">${esc(details.scopeLine)}</div>
      ${hitsHTML ? `<ul class="mem-cite-hits">${hitsHTML}</ul>` : ""}
      ${details.excerpt ? `<p class="mem-cite-pop-excerpt">${esc(details.excerpt)}</p>` : ""}
      <div class="mem-cite-pop-foot"><span class="mem-cite-pop-foot-acts">${cfgBtn}${openBtn}</span></div>`;
  }
  function fillAutoRecallSheet(details) {
    sheet.querySelector("h3").textContent = details.title;
    const body = sheet.querySelector(".sheet-body");
    const hitsHTML = (details.hits || []).map((h) => `<li class="mem-cite-hit"><span class="mem-cite-hit-path">memory/${esc(h.path)}</span><span class="mem-cite-hit-tag">${esc(h.tag)}</span></li>`).join("");
    const cfgBtn = details.project
      ? `<button type="button" class="btn small" data-auto-recall-config="${esc(details.project)}">${esc(tx("memCite.projectConfig", "项目配置"))}</button>`
      : "";
    const openBtn = details.firstPath
      ? `<button type="button" class="btn small ghost" data-auto-recall-open="${esc(details.firstPath)}">${esc(tx("memCite.openFull", "查看完整记忆"))}</button>`
      : "";
    body.innerHTML = `<div class="mem-cite-pop-path" title="${esc(details.scopeLine)}">${esc(details.scopeLine)}</div>
      ${hitsHTML ? `<ul class="mem-cite-hits">${hitsHTML}</ul>` : ""}
      ${details.excerpt ? `<p class="mem-cite-pop-excerpt">${esc(details.excerpt)}</p>` : ""}
      ${(cfgBtn || openBtn) ? `<div class="mem-cite-pop-foot"><span class="mem-cite-pop-foot-acts">${cfgBtn}${openBtn}</span></div>` : ""}`;
  }
  function openPop(button, pin, focus = false) {
    const autoId = button.dataset?.autoRecallEntry;
    if (autoId) {
      const details = shared.autoRecallDetailsForEntry?.(autoId);
      if (!details) return;
      if (mode === "sheet") closeSheet();
      if (active && active !== button) closePop();
      active = button; activeAutoEntryId = autoId; mode = "pop"; pinned = pin;
      button.setAttribute("aria-expanded", "true");
      button.setAttribute("aria-controls", pop.id);
      renderAutoRecallPop(details);
      pop.hidden = false;
      shared.syncBackLayer?.(pop, true, () => closePop(true));
      position();
      if (focus) pop.focus({ preventScroll: true });
      return;
    }
    activeAutoEntryId = "";
    const citation = fromButton(button);
    if (!citation) return;
    if (mode === "sheet") closeSheet();
    if (active && active !== button) closePop();
    active = button; mode = "pop"; pinned = pin;
    button.setAttribute("aria-expanded", "true");
    button.setAttribute("aria-controls", pop.id);
    renderPop(citation);
    pop.hidden = false;
    shared.syncBackLayer?.(pop, true, () => closePop(true));
    position();
    void loadDetail(citation, button);
    if (focus) pop.focus({ preventScroll: true });
  }
  function closePop(refocus = false) {
    cancelClose();
    cancelPosition();
    if (mode !== "pop" || !active) return;
    const button = active;
    active = null; activeAutoEntryId = ""; mode = ""; pinned = false;
    pop.hidden = true;
    shared.syncBackLayer?.(pop, false);
    deactivate(button);
    if (refocus && button.isConnected) button.focus({ preventScroll: true });
  }
  function finishSheet() {
    const button = sheetButton;
    sheetButton = null;
    deactivate(button);
    if (button && active === button) { active = null; activeAutoEntryId = ""; mode = ""; pinned = false; }
  }
  function closeSheet(refocus = false) {
    if (!sheet.open) return;
    const button = sheetButton;
    finishSheet();
    sheet.close();
    if (refocus && button?.isConnected) button.focus({ preventScroll: true });
  }
  function openSheet(button) {
    const autoId = button.dataset?.autoRecallEntry;
    if (autoId) {
      const details = shared.autoRecallDetailsForEntry?.(autoId);
      if (!details) return;
      closePop();
      if (sheet.open) closeSheet();
      sheetButton = button; active = button; activeAutoEntryId = autoId; mode = "sheet"; pinned = true;
      button.setAttribute("aria-expanded", "true");
      button.setAttribute("aria-controls", sheet.id);
      fillAutoRecallSheet(details);
      sheet.showModal();
      return;
    }
    activeAutoEntryId = "";
    const citation = fromButton(button);
    if (!citation) return;
    closePop();
    if (sheet.open) closeSheet();
    const d = currentDetail(citation);
    sheetButton = button; active = button; mode = "sheet"; pinned = true;
    button.setAttribute("aria-expanded", "true");
    button.setAttribute("aria-controls", sheet.id);
    sheet.querySelector(".sheet-body").innerHTML = `<div class="mem-cite-pop-path"></div><p class="mem-cite-pop-excerpt"></p>`;
    fillSheet(d);
    sheet.showModal();
    void loadDetail(citation, button);
  }
  document.addEventListener("click", (event) => {
    const autoCfg = event.target.closest?.("[data-auto-recall-config]");
    if (autoCfg) {
      const proj = autoCfg.dataset.autoRecallConfig;
      const opener = active;
      closePop();
      closeSheet();
      if (proj) shared.openScopeSheet?.(`project:${proj.toLowerCase()}`, opener);
      return;
    }
    const autoOpen = event.target.closest?.("[data-auto-recall-open]");
    if (autoOpen) {
      const rel = autoOpen.dataset.autoRecallOpen;
      closePop();
      closeSheet();
      if (rel) (0, shared.openTaskFile)(rel);
      return;
    }
    const button = event.target.closest?.(".mem-cite");
    if (button) {
      event.preventDefault();
      if ((0, shared.narrow)()) { openSheet(button); return; }
      if (mode === "pop" && active === button && pinned) closePop(true);
      else openPop(button, true, true);
      return;
    }
    if (mode === "pop" && event.target.closest?.("[data-mem-cite-open]")) {
      const citation = active && fromButton(active);
      closePop();
      if (citation) (0, shared.openTaskFile)(citation.path);
      return;
    }
    if (mode === "pop" && !pop.contains(event.target)) closePop();
  });
  document.addEventListener("mouseover", (event) => {
    if ((0, shared.narrow)()) return;
    const button = event.target.closest?.(".mem-cite");
    if (button === active || pop.contains(event.target)) cancelClose();
    if (button && !pinned && (mode !== "pop" || active !== button)) openPop(button, false);
  });
  document.addEventListener("mouseout", (event) => {
    if ((0, shared.narrow)() || pinned || mode !== "pop") return;
    const from = event.target.closest?.(".mem-cite, #mem-cite-pop");
    if (!from) return;
    const to = event.relatedTarget;
    if (to && (to.closest?.(".mem-cite") === active || pop.contains(to))) return;
    cancelClose();
    closeTimer = setTimeout(() => { closeTimer = 0; closePop(); }, HOVER_CLOSE_DELAY);
  });
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && mode === "pop") {
      event.preventDefault();
      closePop(true);
    }
  });
  sheet.querySelector("[data-mem-cite-close]").addEventListener("click", () => closeSheet(true));
  sheet.addEventListener("close", finishSheet);
  sheet.addEventListener("click", (event) => {
    if (event.target !== sheet) return;
    const rect = sheet.getBoundingClientRect();
    if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) closeSheet();
  });
  addEventListener("resize", () => {
    if (mode === "pop") (0, shared.narrow)() ? closePop() : schedulePosition();
    else if (mode === "sheet" && !(0, shared.narrow)()) closeSheet();
  });
  const closeForNavigation = () => { closePop(); closeSheet(); };
  addEventListener("hashchange", closeForNavigation);
  addEventListener("popstate", closeForNavigation);
  document.addEventListener("scroll", (event) => {
    if (mode === "pop" && !pop.contains(event.target)) schedulePosition();
  }, { capture: true, passive: true });
  function rebindAutoRecallTrigger() {
    if (!activeAutoEntryId) return null;
    const escapedId = globalThis.CSS?.escape
      ? globalThis.CSS.escape(activeAutoEntryId)
      : String(activeAutoEntryId).replace(/["\\]/g, "\\$&");
    const nextBtn = document.querySelector(`#super-thread .mem-cite[data-auto-recall-entry="${escapedId}"]`);
    if (nextBtn && nextBtn.isConnected && !nextBtn.closest("[hidden]")) {
      active = nextBtn;
      if (mode === "sheet") sheetButton = nextBtn;
      nextBtn.setAttribute("aria-expanded", "true");
      nextBtn.setAttribute("aria-controls", mode === "sheet" ? sheet.id : pop.id);
      return nextBtn;
    }
    return null;
  }
  function refreshOpenAutoRecallForLang() {
    pop.setAttribute("aria-label", tx("memCite.detailAria", "记忆引用详情"));
    scroll.setAttribute("aria-label", tx("memCite.detailAria", "记忆引用详情"));
    const closeBtn = sheet.querySelector("[data-mem-cite-close]");
    if (closeBtn) {
      const closeLabel = tx("common.close", "关闭");
      closeBtn.setAttribute("aria-label", closeLabel);
      closeBtn.setAttribute("title", closeLabel);
    }
    if (!activeAutoEntryId || (mode !== "pop" && mode !== "sheet")) return;
    const btn = (active && active.isConnected && !active.closest("[hidden]")) ? active : rebindAutoRecallTrigger();
    if (!btn) return;
    const details = shared.autoRecallDetailsForEntry?.(activeAutoEntryId);
    if (!details) {
      mode === "sheet" ? closeSheet() : closePop();
      return;
    }
    if (mode === "pop") {
      renderAutoRecallPop(details);
      position();
    } else if (mode === "sheet") {
      fillAutoRecallSheet(details);
    }
  }
  globalThis.DuomuI18n?.onChange?.(() => {
    refreshOpenAutoRecallForLang();
    requestAnimationFrame(refreshOpenAutoRecallForLang);
  });
  new MutationObserver(() => {
    if (!active) return;
    if (!active.isConnected || active.closest("[hidden]")) {
      if (activeAutoEntryId && rebindAutoRecallTrigger()) {
        refreshOpenAutoRecallForLang();
        return;
      }
      mode === "sheet" ? closeSheet() : closePop();
    }
  }).observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ["hidden"] });
});
