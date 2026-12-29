duomuApp.register(function* (shared) {
  "use strict";
  yield { bindMention, mentionWord };

  const MAX_WORD = 64, FILE_LOAD_DELAY = 200;

  function mentionWord(input) {
    if (typeof input?.value !== "string") return null;
    const value = input.value, pos = input.selectionStart;
    if (!Number.isInteger(pos) || pos !== input.selectionEnd) return null;
    const hit = typeof shared.mentionTokenAt === "function" ? (0, shared.mentionTokenAt)(value, pos) : null;
    if (!hit) return null;
    const raw = value.slice(hit.start + 1, pos), token = "@" + raw;
    if (raw.length > MAX_WORD) return null;
    if (raw && pos === hit.end && !raw.endsWith("/") && shared.mentionCommittedToken?.(token)) return null;
    const slash = raw.lastIndexOf("/");
    return { start: hit.start, end: hit.end, raw, dir: slash >= 0 ? raw.slice(0, slash) : "", q: slash >= 0 ? raw.slice(slash + 1) : raw };
  }
  const keyOf = (item) => item.kind === "file" ? "f:" + item.path : "s:" + (item.external || item.pane_id || item.session || item.name);
  const highlight = (text, ranges) => {
    let html = "", at = 0;
    for (const [start, end] of ranges || []) {
      html += (0, shared.esc)(text.slice(at, start)) + "<mark>" + (0, shared.esc)(text.slice(start, end)) + "</mark>";
      at = end;
    }
    return html + (0, shared.esc)(text.slice(at));
  };
  const fmtSize = (size) => typeof size === "number" ? (0, shared.fmtSize)(size) : "";

  function bindMention(input) {
    if (!input) return;
    const pop = document.createElement("div");
    // Suggestions belong to the text being typed, so Back leaves the page as it
    // would without them: a step here would come and go with every keystroke.
    pop.className = "pick-pop slash-pop mention-pop";
    pop.id = "mention-pop";
    pop.hidden = true;
    pop.setAttribute("role", "listbox");
    pop.setAttribute("aria-label", globalThis.DuomuI18n?.t("mention.choices") ?? "@ 引用候选");
    let state = null, request = 0, tab = "all", blurTimer = 0, loadTimer = 0;

    function close() {
      request++;
      clearTimeout(loadTimer);
      state = null;
      pop.hidden = true;
      pop.innerHTML = "";
      input.removeAttribute("aria-activedescendant");
      input.setAttribute("aria-expanded", "false");
    }
    function itemRef(item, data) {
      if (item.kind === "session") return item;
      return { ...item, kind: "file", machine: shared.sup?.router?.machine || "", root: data.root };
    }
    async function load(current) {
      const id = ++request;
      current.fileState = "loading";
      current.files = [];
      current.fileData = { root: "", display: "" };
      render();
      try {
        const data = await (0, shared.mentionQueryFiles)(current.dir, current.q);
        if (id !== request || state !== current) return;
        current.fileData = data;
        current.files = data.legacy && current.q ? [] : (data.items || []).map((item) => itemRef(item, data));
        current.fileState = data.legacy ? "legacy" : "ready";
      } catch (err) {
        if (id !== request || state !== current) return;
        current.fileState = "error";
        current.error = err.message;
      }
      if (id === request && state === current) {
        current.items = [];
        current.active = 0;
        render();
      }
    }
    function update() {
      const word = mentionWord(input);
      if (!word) { close(); return; }
      const current = { ...word, tab, files: [], fileData: { root: "", display: "" },
        fileState: "loading", items: [], active: 0, error: "" };
      state = current;
      render();
      clearTimeout(loadTimer);
      loadTimer = setTimeout(() => { if (state === current) load(current); }, FILE_LOAD_DELAY);
    }
    function sessions() {
      return (0, shared.mentionSessionCandidates)().map((item, index) => {
        const title = (0, shared.mentionFuzzy)(item.title || item.name, state.raw), name = (0, shared.mentionFuzzy)(item.name, state.raw), host = (0, shared.mentionFuzzy)(`${item.machine} ${item.model}`, state.raw);
        const match = title || name || host, primary = title || name;
        return match ? { ...item, display: title ? item.title || item.name : item.name, ranges: primary?.ranges || [], score: (primary?.score || 0) + 50 + (host?.score || 0) - shared.mentionStatusRank[item.category] * 4, index } : null;
      }).filter(Boolean).sort((a, b) => b.score - a.score || a.index - b.index);
    }
    function visibleItems() {
      const allSessions = sessions(), allFiles = state.files, pathHint = state.raw.includes("/") || state.raw.includes(".");
      let files = allFiles, sess = allSessions;
      if (state.tab === "files") { files = files.slice(0, 10); sess = []; }
      else if (state.tab === "sessions") { files = []; sess = sess.slice(0, 10); }
      else { files = files.slice(0, pathHint ? 6 : 4); sess = sess.slice(0, pathHint ? 2 : 3); }
      return { files, sess, flat: [...files, ...sess], fileCount: allFiles.length, sessionCount: allSessions.length };
    }
    function row(item, index, active) {
      if (item.kind === "session") {
        return `<button type="button" id="mention-row-${index}" class="mp-row${active ? " act" : ""}" role="option" aria-selected="${active}" data-k="${index}" tabindex="-1">
          <span class="mp-ico is-session">${(0, shared.ico)("messages-square")}<span class="mp-sdot ${item.category}" title="${(0, shared.esc)(item.statusLabel)}"></span></span>
          <span class="mp-main"><span class="mp-sess-line"><span class="mp-sess-title">${highlight(item.display || item.title || item.name, item.ranges)}</span><span class="mp-sess-sep">|</span><span class="mp-sess-model">${(0, shared.esc)(item.model || item.kind)}</span></span>
          <span class="mp-sess-sub-mobile">${(0, shared.esc)(item.model || item.kind)} · ${(0, shared.esc)(item.statusLabel)}</span></span>
          <span class="mp-right"><span class="mp-machine">${(0, shared.esc)((0, shared.machineName)(item.machine || ""))}</span></span></button>`;
      }
      const directory = item.path.endsWith("/"), display = state.dir && item.path.startsWith(state.dir + "/") ? item.path.slice(state.dir.length + 1) : item.path;
      const ranges = state.q ? (0, shared.mentionFuzzy)(display, state.q)?.ranges : [];
      return `<button type="button" id="mention-row-${index}" class="mp-row${active ? " act" : ""}" role="option" aria-selected="${active}" data-k="${index}" tabindex="-1">
        <span class="mp-ico${directory ? " is-dir" : ""}">${(0, shared.ico)((0, shared.mentionFileIcon)(item.path, directory))}</span>
        <span class="mp-main"><span class="mp-line"><span class="mp-file-name">${highlight(display, ranges)}</span></span></span>
        <span class="mp-right">${directory ? `${active ? '<span class="mp-kbd">Tab 展开</span>' : ""}${(0, shared.ico)("chevron-right", "mp-chev")}` : `<span>${(0, shared.esc)(fmtSize(item.size))}</span>`}</span></button>`;
    }
    function render() {
      if (!state) { pop.hidden = true; return; }
      tab = state.tab;
      const view = visibleItems(), previous = state.items?.[state.active], previousKey = previous ? keyOf(previous) : "", active = Math.max(0, view.flat.findIndex((item) => keyOf(item) === previousKey));
      state.items = view.flat;
      state.active = previous ? active : 0;
      const scope = state.tab === "sessions" ? "全部机器" : `${(0, shared.machineName)(shared.sup?.router?.machine || "")} · ${state.fileData.display || shared.tilde?.(state.fileData.root) || "主会话目录"}`;
      let html = `<div class="mp-head${state.tab === "all" ? " is-all" : ""}"><div class="mp-tabs" role="tablist" aria-label="引用分类">
        ${[["all", "全部", view.fileCount + view.sessionCount], ["files", "文件", view.fileCount], ["sessions", "会话", view.sessionCount]].map(([key, label, count]) => `<button type="button" class="mp-tab${state.tab === key ? " on" : ""}" data-tab="${key}" role="tab" aria-selected="${state.tab === key}">${label} <span class="cnt">${count}${state.fileData.truncated && key !== "sessions" ? "+" : ""}</span></button>`).join("")}</div>
        <span class="mp-scope">${(0, shared.ico)(state.tab === "sessions" ? "messages-square" : "server")}<span class="mp-path">${(0, shared.esc)(scope)}</span></span></div>`;
      if (state.dir && state.tab !== "sessions") html += `<div class="mp-crumb"><button type="button" class="mp-crumb-back" data-dir-up>${(0, shared.ico)("chevron-left")}上级</button><span class="mp-crumb-dir">${(0, shared.esc)(state.fileData.display || state.dir)}</span><button type="button" class="mp-crumb-ref" data-ref-dir>引用此目录</button></div>`;
      html += '<div class="mp-list">';
      if (state.tab !== "sessions" && (view.files.length || state.fileState === "loading" || state.fileState === "legacy" || state.fileState === "error")) {
        if (state.tab === "all") html += `<div class="mp-sec"><span>文件</span><span class="mp-sec-sub">${(0, shared.esc)(state.fileData.display || "主会话目录")}</span></div>`;
        if (state.fileState === "loading") html += `<div class="mp-loading">${(0, shared.ico)("loader-circle")}<span>正在读取主会话文件…</span></div>`;
        if (state.fileState === "legacy") html += '<div class="mp-note">这台电脑的组件版本较旧，仅支持目录浏览；升级后可引用文件和模糊搜索。</div>';
        if (state.fileState === "error") html += `<div class="mp-note">读取文件失败：${(0, shared.esc)(state.error)}</div>`;
        let offset = 0;
        for (const item of view.files) html += row(item, offset++, offset - 1 === state.active);
      }
      if (state.tab !== "files" && view.sess.length) {
        if (state.tab === "all") html += '<div class="mp-sec"><span>会话</span><span class="mp-sec-sub">全部机器</span></div>';
        for (const item of view.sess) {
          const index = view.flat.indexOf(item);
          html += row(item, index, index === state.active);
        }
      }
      if (!view.flat.length && state.fileState !== "loading") html += `<div class="mp-empty">${(0, shared.ico)(state.tab === "sessions" ? "messages-square" : "search")}<p>没有匹配「${(0, shared.esc)(state.raw)}」的${state.tab === "files" ? "文件" : state.tab === "sessions" ? "会话" : "文件或会话"}</p><small>试试更短的关键词，按 Esc 关闭</small></div>`;
      html += '</div><div class="mp-foot"><span><kbd>↑</kbd><kbd>↓</kbd>选择　<kbd>Tab</kbd><kbd>Enter</kbd>进目录 / 引用　<kbd>Esc</kbd>关闭</span><span><kbd>←</kbd><kbd>→</kbd>切分组</span></div>';
      pop.innerHTML = html;
      const box = input.closest(".cbox");
      if (pop.parentNode !== box) box.append(pop);
      pop.hidden = false;
      input.setAttribute("aria-controls", pop.id);
      input.setAttribute("aria-expanded", "true");
      input.setAttribute("aria-activedescendant", `mention-row-${state.active}`);
      pop.querySelector(".mp-row.act")?.scrollIntoView({ block: "nearest" });
    }
    function replaceToken(text) {
      if (!state) return;
      const value = input.value;
      const rest = value.slice(state.end).replace(/^ /, "");
      input.value = value.slice(0, state.start) + text + rest;
      const caret = state.start + text.length;
      input.focus();
      input.setSelectionRange(caret, caret);
      input.dispatchEvent(new Event("input"));
    }
    function pick(index, directory = false) {
      if (!state) return;
      const item = directory ? { kind: "file", path: state.dir + "/", root: state.fileData.root, machine: shared.sup?.router?.machine || "" } : state.items[index];
      if (!item) return;
      if (item.kind === "file" && item.path.endsWith("/") && !directory) { replaceToken("@" + item.path); return; }
      const token = item.kind === "session" ? item.token : "@" + item.path;
      (0, shared.mentionRegisterFile)(token, item);
      replaceToken(token + " ");
      close();
    }
    function stepUp() {
      if (!state?.dir) return;
      const parts = state.dir.split("/");
      parts.pop();
      replaceToken(parts.length ? "@" + parts.join("/") + "/" : "@");
    }
    pop.addEventListener("mousedown", (event) => event.preventDefault());
    pop.addEventListener("click", (event) => {
      const tabButton = event.target.closest("[data-tab]");
      if (tabButton && state) { state.tab = tabButton.dataset.tab; render(); return; }
      if (event.target.closest("[data-dir-up]")) { stepUp(); return; }
      if (event.target.closest("[data-ref-dir]")) { pick(0, true); return; }
      const button = event.target.closest(".mp-row[data-k]");
      if (button) pick(Number(button.dataset.k));
    });
    input.addEventListener("focus", update);
    input.addEventListener("input", update);
    input.addEventListener("click", update);
    input.addEventListener("keyup", (event) => { if (/^(Arrow(Left|Right)|Home|End)$/.test(event.key)) update(); });
    input.addEventListener("blur", () => {
      clearTimeout(blurTimer);
      blurTimer = setTimeout(() => { if (document.activeElement !== input) close(); }, 150);
    });
    input.addEventListener("keydown", (event) => {
      if ((0, shared.composing)(event)) return;
      if (state) {
        const count = state.items.length;
        if ((event.key === "ArrowDown" || event.key === "ArrowUp") && count) {
          state.active = (state.active + (event.key === "ArrowDown" ? 1 : -1) + count) % count;
          render();
        } else if ((event.key === "ArrowLeft" || event.key === "ArrowRight") && !state.raw) {
          const tabs = ["all", "files", "sessions"], at = tabs.indexOf(state.tab);
          state.tab = tabs[(at + (event.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length];
          render();
        } else if (event.key === "Tab" && count) pick(state.active);
        else if (event.key === "Enter" && !event.shiftKey && !event.metaKey && !event.ctrlKey && count) pick(state.active);
        else if (event.key === "Backspace" && state.dir && state.raw === state.dir + "/") stepUp();
        else if (event.key === "Escape") close();
        else return;
        event.preventDefault(); event.stopImmediatePropagation();
        return;
      }
      if (event.key !== "Backspace" || event.altKey || event.ctrlKey || event.metaKey) return;
      const pos = input.selectionStart;
      if (pos !== input.selectionEnd || pos <= 0) return;
      const hit = (0, shared.mentionTokens)(input.value).find((token) => token.end === pos);
      if (!hit) return;
      event.preventDefault(); event.stopImmediatePropagation();
      input.focus();
      input.setSelectionRange(hit.start, hit.end);
      let deleted = false;
      try { deleted = !!document.execCommand?.("delete"); } catch (err) { console.warn("native mention deletion:", err); }
      if (!deleted) input.setRangeText("", hit.start, hit.end, "start");
      input.setSelectionRange(hit.start, hit.start);
      input.dispatchEvent(new Event("input"));
    });
    input.setAttribute("aria-autocomplete", "list");
    input.setAttribute("aria-expanded", "false");
  }
});
