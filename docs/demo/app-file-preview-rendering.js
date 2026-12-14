collieApp.register(function* (shared) {
  "use strict";
  yield {
    get fileUrl() { return fileUrl; }, set fileUrl(value) { fileUrl = value; },
    get wideFileUrl() { return wideFileUrl; }, set wideFileUrl(value) { wideFileUrl = value; },
    get fileSeq() { return fileSeq; }, set fileSeq(value) { fileSeq = value; },
    get wideSeq() { return wideSeq; }, set wideSeq(value) { wideSeq = value; },
    get fvCur() { return fvCur; }, set fvCur(value) { fvCur = value; },
    get rvCur() { return rvCur; }, set rvCur(value) { rvCur = value; },
    get fileImageZoom() { return fileImageZoom; }, set fileImageZoom(value) { fileImageZoom = value; },
    get FILE_DL_MAX() { return FILE_DL_MAX; },
    get FILE_COPY_MAX() { return FILE_COPY_MAX; },
    get relativeFilePath() { return relativeFilePath; },
    get renderFileMarkdown() { return renderFileMarkdown; },
    get wideFileHash() { return wideFileHash; },
    get baseFileName() { return baseFileName; },
    get downloadCurFile() { return downloadCurFile; },
    get fetchFullTextForCopy() { return fetchFullTextForCopy; },
    get syncFileBar() { return syncFileBar; },
    get wrapPreference() { return wrapPreference; },
    get paintWrapClass() { return paintWrapClass; },
    get paintWrapButton() { return paintWrapButton; },
    get syncWrapToggle() { return syncWrapToggle; },
    get toggleWrap() { return toggleWrap; },
    get renderCodeBody() { return renderCodeBody; },
    get gutterDigits() { return gutterDigits; },
    get renderHTMLFile() { return renderHTMLFile; },
    get openDeliveryPR() { return openDeliveryPR; },
    get openDeliveryDiff() { return openDeliveryDiff; },
    get openFile() { return openFile; },
    get abortFileLoad() { return abortFileLoad; },
    get abortWideFileLoad() { return abortWideFileLoad; },
    get startWideFileLoad() { return startWideFileLoad; },
    get clearWideFileLoad() { return clearWideFileLoad; },
  };

  let fileUrl = "", wideFileUrl = "", fileSeq = 0, wideSeq = 0;
  let fvCur = null, rvCur = null, fileImageZoom = null;
  let fileAbort = null, wideAbort = null;
  function abortFileLoad() {
    fileAbort?.abort();
    fileAbort = null;
  }
  function abortWideFileLoad() {
    wideAbort?.abort();
    wideAbort = null;
  }
  function startWideFileLoad() {
    abortWideFileLoad();
    return wideAbort = new AbortController();
  }
  function clearWideFileLoad(ctl) {
    if (wideAbort === ctl) wideAbort = null;
  }
  const FILE_DL_MAX = 100 * (1 << 20), FILE_COPY_MAX = 20 * (1 << 20);
  function relativeFilePath(source, path) {
    const parts = source.split("/");
    parts.pop();
    const root = parts.shift();
    for (const part of path.split("/")) {
      if (!part || part === ".") continue;
      if (part === ".." && parts.length && parts.at(-1) !== "..") parts.pop();
      else if (part !== ".." || root === "~") parts.push(part);
    }
    return root + "/" + parts.join("/");
  }
  function renderFileMarkdown(text, file) {
    return (0, shared.md)(text, { sourceLines: true, relativeFiles: true,
      fileImage: { machine: file.machine, resolve: (path) => relativeFilePath(file.path, path) } });
  }
  const wideFileHash = (path, machine, handoff = null, sameMachine = false, fallback = false) => {
    const q = new URLSearchParams({ path });
    if (machine || (machine === "" && (sameMachine || handoff || shared.HTML_EXT.test(path)))) q.set("machine", machine);
    if (handoff) {
      q.set("from", handoff.from);
      q.set("feedback", handoff.target);
    }
    if (fallback) q.set("fallback", "1");
    else if (sameMachine) q.set("same", "1");
    return "#/file?" + q.toString();
  };
  const baseFileName = (raw) => {
    const s = String(raw || "").split(/[?#]/)[0].replace(/\/+$/, "");
    const n = s.split("/").pop() || "";
    try { return decodeURIComponent(n) || "download"; } catch { return n || "download"; }
  };
  function triggerBlobDownload(blob, fileName) {
    const u = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = u;
    a.download = fileName;
    a.style.display = "none";
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(u), 60000);
  }
  async function downloadCurFile(cur) {
    if (!cur?.reqPath) return;
    if (cur.size > FILE_DL_MAX) {
      (0, shared.toast)(globalThis.CollieI18n?.t("reader.dlTooLarge") ?? "文件超过 100 MB，无法通过网页直接下载", "attn");
      return;
    }
    const fileName = baseFileName(cur.path || cur.reqPath);
    const machine = cur.machine || "";
    const path = cur.sameMachine ? (0, shared.fileRequestPath)(cur.reqPath) : cur.reqPath;
    if (window.__collieDemo && !cur.truncated && cur.blob) {
      triggerBlobDownload(cur.blob, fileName);
      return;
    }
    let r;
    try {
      r = (0, shared.fileReadRoute)(`path=${encodeURIComponent(path)}&download=1`, machine, cur.sameMachine || cur.kind === "html");
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      return;
    }
    if (window.__collieDemo || r.hub) {
      try {
        const res = await fetch(r.url, {
          headers: r.hub ? { Authorization: "Bearer " + r.hub.token } : {},
          credentials: r.hub ? "omit" : "same-origin",
        });
        if (!res.ok) {
          let e = {};
          try { e = await res.json(); } catch {}
          throw new Error(e.error || (globalThis.CollieI18n?.t("reader.dlFail") ?? "下载失败"));
        }
        triggerBlobDownload(await res.blob(), fileName);
      } catch (err) {
        (0, shared.toast)(err.message || (globalThis.CollieI18n?.t("reader.dlFail") ?? "下载失败"), "attn");
      }
      return;
    }
    const a = document.createElement("a");
    a.href = r.url;
    a.download = fileName;
    a.style.display = "none";
    document.body.append(a);
    a.click();
    a.remove();
  }
  async function fetchFullTextForCopy(cur) {
    const path = cur.sameMachine ? (0, shared.fileRequestPath)(cur.reqPath) : cur.reqPath;
    const r = (0, shared.fileReadRoute)(`path=${encodeURIComponent(path)}&download=1`, cur.machine, cur.sameMachine);
    const res = await fetch(r.url, {
      headers: r.hub ? { Authorization: "Bearer " + r.hub.token } : {},
      credentials: r.hub ? "omit" : "same-origin",
    });
    if (!res.ok) {
      let e = {};
      try { e = await res.json(); } catch {}
      throw new Error(e.error || (globalThis.CollieI18n?.t("reader.copyFetchFail") ?? "拉取完整原文失败"));
    }
    const full = await res.text();
    cur.rawText = full;
    cur.truncated = false;
    return full;
  }
  // Soft wrap is a per-browser preference, off by default: code keeps its
  // horizontal scroll and grid gutter until the reader asks for wrapping.
  const WRAP_STORE_KEY = "code-wrap";
  function wrapPreference(prefStore) {
    const s = prefStore ?? shared.store;
    return s.get(WRAP_STORE_KEY, false) === true;
  }
  function persistWrapPreference(on, prefStore) {
    const s = prefStore ?? shared.store;
    s.set(WRAP_STORE_KEY, !!on);
  }
  function paintWrapClass(bodies, on) {
    for (const body of bodies || []) body?.classList?.toggle?.("wrap-on", on);
  }
  function paintWrapButton(btn, { on, available }) {
    if (!btn) return;
    btn.hidden = !available;
    btn.setAttribute?.("aria-pressed", on ? "true" : "false");
  }
  // Which surfaces currently show raw code; Markdown, images and HTML hide it.
  const wrapAvailable = { fv: false, rv: false };
  function syncWrapToggle() {
    const on = wrapPreference();
    paintWrapClass([(0, shared.$)("#fv-body"), (0, shared.$)("#rv-body")], on);
    paintWrapButton((0, shared.$)("#fv-wrap"), { on, available: wrapAvailable.fv });
    paintWrapButton((0, shared.$)("#rv-wrap"), { on, available: wrapAvailable.rv });
  }
  function toggleWrap() {
    const on = !wrapPreference();
    persistWrapPreference(on);
    syncWrapToggle();
    return on;
  }
  function syncFileBar(prefix, { langLabel = "", copyable = false, copyTitle = globalThis.CollieI18n?.t("reader.copyAll") ?? "复制全文", downloadable = false, wideHref = "", wideTitle = globalThis.CollieI18n?.t("reader.openWide") ?? "宽屏阅读", wrapable = false } = {}) {
    const lEl = (0, shared.$)("#" + prefix + "-lang"), cWrap = (0, shared.$)("#" + prefix + "-copy-wrap"), cBtn = (0, shared.$)("#" + prefix + "-copy");
    const dlBtn = (0, shared.$)("#" + prefix + "-dl"), wideBtn = prefix === "fv" ? (0, shared.$)("#fv-wide") : null;
    wrapAvailable[prefix] = !!wrapable;
    if (lEl) { lEl.hidden = !langLabel; lEl.textContent = langLabel; }
    if (dlBtn) dlBtn.hidden = !downloadable;
    if (cWrap) cWrap.hidden = !copyable;
    if (cBtn) {
      cBtn.title = copyTitle;
      cBtn.setAttribute("aria-label", copyTitle);
      cBtn.removeAttribute("data-copied");
      cBtn.removeAttribute("data-failed");
      if (cBtn.nextElementSibling) cBtn.nextElementSibling.textContent = "";
    }
    if (wideBtn) {
      wideBtn.hidden = !wideHref;
      if (wideHref) {
        wideBtn.href = wideHref;
        wideBtn.title = wideTitle;
        wideBtn.setAttribute("aria-label", wideTitle);
      }
    }
    syncWrapToggle();
  }
  // All rows share one gutter width driven by the total line count, so the
  // code column never steps when the row number gains a digit.
  function gutterDigits(lineCount) {
    return String(Math.max(1, lineCount)).length;
  }
  function renderCodeBody(body, path, text, cut, srcId, wrapCard = false) {
    const lang = (0, shared.detectCodeLang)(path, true);
    const norm = text.replace(/\r\n/g, "\n").replace(/\n$/, "");
    let lines = 1;
    for (let i = 0; i < norm.length && lines <= shared.HL_MAX_LINES + 1; i++) if (norm.charCodeAt(i) === 10) lines++;
    let inner = "";
    if (lang && norm.length <= shared.HL_MAX_BYTES && lines <= shared.HL_MAX_LINES) {
      const groupAria = globalThis.CollieI18n?.t("reader.selectLinesAria") ?? "选择代码行";
      const lineRows = shared.splitHighlightedLines(shared.highlightCode(norm, lang.id))
        .map((lineHtml, i) => {
          const n = i + 1;
          const lineLabel = globalThis.CollieI18n?.t("reader.lineAria", { n }) ?? `第 ${n} 行`;
          const tabIndex = i === 0 ? "0" : "-1";
          return `<span class="fv-line" data-source-line="${n}"><span class="fv-ln"><button type="button" tabindex="${tabIndex}" aria-label="${lineLabel}">${n}</button></span><span class="fv-code-text">${lineHtml}</span></span>`;
        }).join("");
      body.classList.add("is-code");
      inner = `<div class="fv-code" style="--fv-ln-digits:${gutterDigits(lines)}"><pre class="fv-pre"><code id="${srcId}" role="group" aria-label="${groupAria}">${lineRows}</code></pre></div>`;
    } else if (lang) {
      body.classList.add("is-code");
      inner = `<pre class="fv-pre fv-large" id="${srcId}">${(0, shared.esc)(norm)}</pre>`;
    } else if (wrapCard) {
      body.classList.add("is-code");
      inner = `<pre class="fv-pre fv-large" id="${srcId}">${(0, shared.esc)(text)}</pre>`;
    } else {
      inner = `<pre class="fv-pre" id="${srcId}">${(0, shared.esc)(text)}</pre>`;
    }
    body.innerHTML = wrapCard ? `<div class="rv-code-card">${inner}</div>${cut}` : `${inner}${cut}`;
    return lang;
  }
  function renderHTMLFile(body, text, cur, previewURL) {
    const frame = document.createElement("iframe");
    frame.className = "fv-html-sandbox";
    frame.title = globalThis.CollieI18n?.t("reader.htmlReportTitle") ?? "HTML 报告";
    const pane = body.id === "fv-body";
    if (pane) frame.name = "collie-file-pane";
    cur.frame = frame;
    if (previewURL) {
      cur.report = frame;
      cur.scopedHTML = true;
      frame.setAttribute("sandbox", "allow-scripts");
      frame.src = previewURL;
      body.replaceChildren(frame);
      return;
    }
    // The demo and legacy reader can only view a self-contained report.
    frame.addEventListener("load", () => {
      if (frame.parentNode !== body) return;
      const report = frame.contentDocument?.querySelector('iframe[sandbox="allow-scripts"]');
      if (report) {
        cur.report = report;
        report.srcdoc = collieHTMLSelection.reportDocument(text, collieHTMLSelection.bridge(true, pane, Boolean(cur.version)));
      } else body.innerHTML = `<p class="fv-note">${globalThis.CollieI18n?.t("reader.htmlViewerFail") ?? "无法加载 HTML 阅读器"}</p>`;
    }, { once: true });
    frame.src = "html-viewer.html";
    body.replaceChildren(frame);
  }
  async function openDeliveryPR(task, pr, fromHistory = false) {
    const body = (0, shared.$)("#fv-body"), seq = ++fileSeq;
    abortFileLoad();
    fileImageZoom = null;
    shared.quoteSelection.clear();
    (0, shared.closeFeedbackMenu)();
    fvCur = null;
    body.classList.remove("is-code");
    syncFileBar("fv", {});
    (0, shared.$)("#fv-name").textContent = pr?.title || "GitHub PR";
    (0, shared.$)("#fv-path").textContent = "";
    body.innerHTML = `<p class="fv-note muted">${globalThis.CollieI18n?.t("reader.loading") ?? "读取中…"}</p>`;
    (0, shared.showFilePane)(task, fromHistory, { deliveryTask: task });
    try {
      pr ||= (await (0, shared.api)(shared.taskDelivery.endpoint(task), { hub: false })).pr;
      if (seq !== fileSeq) return;
      if (!pr) throw new Error(globalThis.CollieI18n?.t("reader.prCantRead") ?? "暂时无法读取此 PR");
      (0, shared.$)("#fv-name").textContent = pr.title || "GitHub PR";
      (0, shared.$)("#fv-path").textContent = `${pr.repository} #${pr.number}`;
      syncFileBar("fv", { langLabel: "PR", wideHref: pr.url, wideTitle: globalThis.CollieI18n?.t("reader.openOnGitHub") ?? "在 GitHub 上打开" });
      if (pr.status === "unavailable") {
        body.innerHTML = `<p class="fv-note">${globalThis.CollieI18n?.t("reader.prUnavailable") ?? "暂时无法读取此 PR。可在 GitHub 上打开，或返回交付重新绑定。"}</p>`;
        return;
      }
      renderHTMLFile(body, collieTaskDelivery.prHTML(pr, shared.esc, document.documentElement.dataset.theme === "dark"), {});
    } catch (err) {
      if (seq === fileSeq) body.innerHTML = `<p class="fv-note">${(0, shared.esc)(err.message)}</p>`;
    }
  }
  async function openDeliveryDiff(task, change, fromHistory = false) {
    const body = (0, shared.$)("#fv-body"), seq = ++fileSeq;
    if (typeof abortFileLoad === "function") abortFileLoad();
    fileImageZoom = null;
    shared.quoteSelection.clear();
    (0, shared.closeFeedbackMenu)();
    fvCur = null;
    body.classList.remove("is-code");
    syncFileBar("fv", {});
    (0, shared.$)("#fv-name").textContent = change?.title || (globalThis.CollieI18n?.t("reader.codeChanges") ?? "代码改动");
    (0, shared.$)("#fv-path").textContent = "";
    body.innerHTML = `<p class="fv-note muted">${globalThis.CollieI18n?.t("reader.loading") ?? "读取中…"}</p>`;
    (0, shared.showFilePane)(task, fromHistory, { deliveryTask: task, deliveryDiff: true, inPane: true });
    try {
      const { change: actual, patch, truncated } = await (0, shared.api)(collieTaskDelivery.diffEndpoint(task), { hub: false });
      if (seq !== fileSeq) return;
      (0, shared.$)("#fv-name").textContent = actual.title || (globalThis.CollieI18n?.t("reader.codeChanges") ?? "代码改动");
      (0, shared.$)("#fv-path").textContent = `${actual.base.slice(0, 7)} → ${actual.head.slice(0, 7)}`;
      syncFileBar("fv", { langLabel: "Diff", copyable: !!patch, copyTitle: globalThis.CollieI18n?.t("reader.copyDiff") ?? "复制改动", wrapable: true });
      if (!patch) {
        body.innerHTML = `<p class="fv-note">${globalThis.CollieI18n?.t("reader.noDiffChanges") ?? "当前提交范围没有文件改动。"}</p>`;
        return;
      }
      body.classList.add("is-code");
      const lines = patch.split("\n").map((line) => {
        const role = line.startsWith("@@") || /^(diff |index |--- |\+\+\+ )/.test(line) ? "meta" :
          line.startsWith("+") ? "add" : line.startsWith("-") ? "remove" : "";
        return role ? `<span class="fv-diff-${role}">${(0, shared.esc)(line)}</span>` : (0, shared.esc)(line);
      });
      body.innerHTML = `<pre class="fv-pre fv-large" id="fv-code-src">${lines.join("\n")}</pre>` +
        (truncated ? `<p class="fv-note muted">${globalThis.CollieI18n?.t("reader.diffTruncated") ?? "改动较长，仅显示前 1 MB。"}</p>` : "");
    } catch (err) {
      if (seq === fileSeq) body.innerHTML = `<p class="fv-note">${(0, shared.esc)(err.message)}</p>`;
    }
  }
  function locateFileLine(body, line) {
    locateFileRange(body, line, line);
  }
  // Mark every rendered row of the quoted span. Code and source-mapped
  // Markdown carry line nodes; plain text only scrolls to the first line.
  function locateFileRange(body, a, b) {
    const lineNo = Number(a) || 0, endNo = Number(b) || lineNo;
    const codeRows = [...body.querySelectorAll(".fv-code .fv-line[data-source-line]")];
    const inCode = codeRows.some((el) => +el.dataset.sourceLine === lineNo);
    let mapped;
    if (inCode) {
      codeRows.filter((el) => {
        const n = +el.dataset.sourceLine;
        return n >= lineNo && n <= endNo;
      }).forEach((el) => el.setAttribute("data-located-line", ""));
      mapped = codeRows.find((el) => +el.dataset.sourceLine === lineNo);
    } else {
      const nodes = [...body.querySelectorAll("[data-source-line]")];
      nodes.filter((el) => +el.dataset.sourceLine <= endNo &&
        +(el.dataset.sourceEnd || el.dataset.sourceLine) >= lineNo).forEach((el) => el.setAttribute("data-located-line", ""));
      mapped = nodes.find((el) => +(el.dataset.sourceEnd || el.dataset.sourceLine) >= lineNo);
    }
    let top;
    if (mapped) {
      top = mapped.getBoundingClientRect().top;
    } else {
      // Plain text and larger previews have no gutter. Use the rendered text
      // position so wrapped lines still land where the file displays them.
      const pre = body.querySelector(".fv-pre");
      if (!pre) return;
      let line = lineNo;
      const nodes = document.createTreeWalker(pre, NodeFilter.SHOW_TEXT);
      for (let node; (node = nodes.nextNode()) && top === undefined;) {
        const text = node.textContent;
        let start = 0;
        while (line > 1 && start >= 0) {
          start = text.indexOf("\n", start);
          if (start >= 0) { start++; line--; }
        }
        if (line !== 1 || start < 0 || start === text.length) continue;
        const range = document.createRange();
        range.setStart(node, start);
        range.setEnd(node, start + 1);
        top = range.getBoundingClientRect().top;
      }
    }
    if (top !== undefined) body.scrollTop += top - body.getBoundingClientRect().top - body.clientHeight / 3;
  }
  // Quote fallback state: keep the excerpt the message already carries, retire
  // the file tools and offer no action except "open current" on a proven change.
  function renderCiteStale(path, machine, cite, variant) {
    const body = (0, shared.$)("#fv-body");
    syncFileBar("fv", {});
    body.classList.remove("is-code");
    body.classList.add("plain");
    (0, shared.$)("#fv-name").textContent = baseFileName(path);
    // The source computer stays visible even for the local machine; an
    // unresolved quote only proves the raw header name, never a current machine.
    const machineLabel = variant === "unresolved" ? (cite.node || "") : (0, shared.machineName)(machine || "");
    (0, shared.$)("#fv-path").textContent = (machineLabel ? machineLabel + " · " : "") + path;
    const t = (k, zh, vars) => globalThis.CollieI18n?.t(k, vars, zh) ?? zh;
    const title = variant === "updated" ? t("cite.updatedTitle", "文件已更新") : t("cite.goneTitle", "暂时读不到原文");
    const bodyText = variant === "updated"
      ? t("cite.updatedBody", "这个文件在你引用后换了版本，下面是当时引用的片段。打开当前文件只展示最新内容，不会套用旧行号。")
      : variant === "lost" ? t("cite.lostBody", "在这台电脑上都没找到这个文件，下面保留你当时引用的片段。")
      : variant === "offline" ? t("cite.offlineBody", "{name} 当前不在线，无法核对版本；下面保留你当时引用的片段，稍后再试。", { name: (0, shared.machineName)(machine) })
      : variant === "unresolved" ? t("cite.unresolved", "无法确认引用来自哪台电脑，已保留当时引用的片段。")
      : t("cite.genericBody", "暂时读不到原文，无法核对版本；下面保留你当时引用的片段。");
    const note = cite.note?.trim() ? `<div class="note">${(0, shared.esc)(t("cite.note", "意见：{note}", { note: cite.note.trim() }))}</div>` : "";
    body.innerHTML = `<div class="stale-wrap">
      <div class="stale-notice"><h3>${(0, shared.esc)(title)}</h3><p>${(0, shared.esc)(bodyText)}</p></div>
      <div class="stale-excerpt"><pre>${(0, shared.esc)(cite.excerpt || "")}</pre>${note}</div>
      ${variant === "updated" ? `<button type="button" class="open-current" data-tab-url="${(0, shared.esc)(wideFileHash(path, machine, null, machine !== undefined))}">${collieIcons.svg("external-link")}${(0, shared.esc)(t("cite.openCurrent", "打开当前文件"))}</button>` : ""}
    </div>`;
    body.querySelector(".open-current")?.addEventListener("click", () => {
      // Keep the stale excerpt in the previous history step; back returns to it.
      (0, shared.openFile)(path, false, { machine, newStep: true });
    });
  }
  async function openFile(path, fromHistory = false, options = {}) {
    const { machine, fallback = false, origin, relative = false, inPane = false, scrollTop, imageURL = "", alt = "", line = 0,
      directory = path.endsWith("/"), directoryRoot, cite = null, offline = false, unresolved = false, newStep = false } = options;
    if (!(0, shared.startReaderFile)(path, options, fromHistory)) return;
    const sameMachine = machine !== undefined;
    if (!cite && !relative && !inPane && shared.IMG_EXT.test(path)) { (0, shared.openLightbox)([{ path, machine, fallback }], 0); return; }
    const body = (0, shared.$)("#fv-body"), seq = ++fileSeq;
    abortFileLoad();
    fileImageZoom = null;
    shared.quoteSelection.clear();
    fvCur = null;
    (0, shared.closeFeedbackMenu)();
    const context = origin || (0, shared.feedbackContext)();
    if (shared.feedbackOrigin !== context) shared.feedbackTarget = context;
    shared.feedbackOrigin = context;
    (0, shared.loadTargetDefault)();
    body.classList.remove("is-code");
    body.classList.remove("plain");
    const isHTML = shared.HTML_EXT.test(path), initMachine = machine ?? (0, shared.fileContextMachine)();
    syncFileBar("fv", { wideHref: isHTML ? "" : wideFileHash(path, initMachine, null, sameMachine, fallback) });
    (0, shared.$)("#fv-name").textContent = alt || (directoryRoot ? path.split("/").at(-1) : baseFileName(path));
    (0, shared.$)("#fv-path").textContent = path;
    body.innerHTML = `<p class="fv-note muted">${globalThis.CollieI18n?.t("reader.loading") ?? "读取中…"}</p>`;
    (0, shared.showFilePane)(path, fromHistory, { machine, fallback, origin, relative, inPane, imageURL, alt, line, directory, directoryRoot, cite, offline, unresolved, newStep });
    if (cite && unresolved) {
      renderCiteStale(path, "", cite, "unresolved");
      return;
    }
    if (cite && directory) {
      renderCiteStale(path, initMachine, cite, "generic");
      return;
    }
    if (directory && (directoryRoot || (sameMachine && !fallback))) {
      if (fileUrl) URL.revokeObjectURL(fileUrl), fileUrl = "";
      (0, shared.openFileDirectory)(path, initMachine ?? "", directoryRoot, fromHistory);
      return;
    }
    if (directoryRoot) (0, shared.renderDirectoryPath)(path, initMachine, directoryRoot, { directory: false });
    if (imageURL) {
      syncFileBar("fv", {});
      (0, shared.showFileImage)(imageURL, alt || baseFileName(path), /\.svg(?:$|[?#])/i.test(imageURL));
      return;
    }
    const fixed = !fallback && (sameMachine || (isHTML && initMachine != null));
    const tries = fixed ? [initMachine] : (0, shared.fileTries)(fallback ? initMachine : undefined);
    const ctl = fileAbort = new AbortController();
    let f = null;
    try {
      f = await (0, shared.findFile)(path, tries, { sameMachine, preferFirst: fallback, singleHTML: line > 0,
        reader: true, cacheReader: !cite, searchOffline: !fixed, signal: ctl.signal });
    } catch (e) {
      if (seq !== fileSeq || ctl.signal.aborted) return;
      if (cite) {
        renderCiteStale(path, initMachine, cite, offline ? "offline" : "generic");
        return;
      }
      syncFileBar("fv", {});
      if (directory) (0, shared.openFileDirectory)(path, initMachine ?? "", directoryRoot, fromHistory);
      else body.innerHTML = `<p class="fv-note">${(0, shared.esc)(e.message)}</p>`;
      return;
    } finally {
      if (fileAbort === ctl) fileAbort = null;
    }
    if (seq !== fileSeq) return;
    if (!f && directory) {
      if (cite) {
        renderCiteStale(path, initMachine, cite, "lost");
        return;
      }
      (0, shared.openFileDirectory)(path, initMachine ?? "", directoryRoot, fromHistory);
      return;
    }
    if (!f) {
      if (cite) {
        renderCiteStale(path, initMachine, cite, offline ? "offline" : "lost");
        return;
      }
      syncFileBar("fv", {}); body.innerHTML = `<p class="fv-note">${tries.length > 1 ? (globalThis.CollieI18n?.t("reader.notFoundMulti") ?? "在各台电脑上都没找到这个文件。") : (globalThis.CollieI18n?.t("reader.notFoundSingle") ?? "在这台电脑上都没找到这个文件。")}</p>`; return;
    }
    if (f.kind === "directory") {
      if (cite) {
        renderCiteStale(path, f.machine ?? "", cite, "generic");
        return;
      }
      if (fileUrl) URL.revokeObjectURL(fileUrl), fileUrl = "";
      (0, shared.openFileDirectory)(path, f.machine ?? "", directoryRoot, fromHistory);
      return;
    }
    const where = (shared.state.machines || []).length > 1 || f.machine ? (0, shared.machineName)(f.machine) + " · " : "";
    if (directoryRoot) {
      (0, shared.renderDirectoryPath)(f.path, f.machine, directoryRoot, { directory: false, size: f.size, cached: f.cached });
      (0, shared.$)("#fv-name").focus({ preventScroll: true });
    } else (0, shared.$)("#fv-path").textContent = (f.cached ? (globalThis.CollieI18n?.t("reader.cachedPrefix") ?? "缓存内容 · ") : "") + where + f.path + (f.size == null ? "" : " · " + (0, shared.fmtSize)(f.size));
    if (fileUrl) URL.revokeObjectURL(fileUrl), fileUrl = "";
    const canDl = f.size == null || f.size <= FILE_DL_MAX;
    const wHref = (0, shared.feedbackFileLink)(path, f.machine || "", sameMachine);
    fvCur = { reqPath: path, path: f.path, machine: f.machine || "", kind: f.kind, size: f.size, blob: f.blob, rawText: "", truncated: false, sameMachine };
    if (f.oversized) {
      if (cite) {
        renderCiteStale(path, fvCur.machine, cite, "generic");
        return;
      }
      syncFileBar("fv", { langLabel: "HTML", downloadable: canDl });
      body.innerHTML = `<p class="fv-note">${globalThis.CollieI18n?.t("reader.htmlTooLarge") ?? "HTML 文件超过 20 MB，无法预览。"}</p>`;
      return;
    }
    if (isHTML && !line) {
      if (cite) {
        renderCiteStale(path, fvCur.machine, cite, "generic");
        return;
      }
      const cur = fvCur, { text, version } = await (0, shared.readQuoteFile)(f);
      if (seq !== fileSeq) return;
      (0, shared.initQuoteFile)(cur, f, body, text, version, "fv");
      syncFileBar("fv", { langLabel: "HTML", downloadable: canDl, wideHref: wHref, wideTitle: globalThis.CollieI18n?.t("reader.openInBrowser") ?? "在浏览器中打开" });
      renderHTMLFile(body, text, cur, f.previewURL);
      (0, shared.drawFeedback)();
      return;
    }
    if (f.kind === "image") {
      if (cite) {
        renderCiteStale(path, fvCur.machine, cite, "generic");
        return;
      }
      syncFileBar("fv", { downloadable: canDl, wideHref: wHref });
      fileUrl = URL.createObjectURL(new Blob([f.blob], { type: (0, shared.imgMime)(path) }));
      (0, shared.showFileImage)(fileUrl, baseFileName(path), (0, shared.imgMime)(path) === "image/svg+xml");
      return;
    }
    if (f.kind !== "text" && !(line && f.kind === "html")) {
      if (cite) {
        renderCiteStale(path, fvCur.machine, cite, "generic");
        return;
      }
      syncFileBar("fv", { downloadable: canDl });
      const tooBig = f.size > 20 << 20 ? (globalThis.CollieI18n?.t("reader.tooBigPart") ?? "，也太大了") : "";
      const canDlPart = canDl ? (globalThis.CollieI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）") : "";
      body.innerHTML = `<p class="fv-note">${globalThis.CollieI18n?.t("reader.notText", { tooBig, canDl: canDlPart }) ?? `这个文件不是文本${tooBig}，没法在这里预览${canDlPart}。`}</p>`;
      return;
    }
    const cur = fvCur, { text, version } = await (0, shared.readQuoteFile)(f);
    if (seq !== fileSeq) return;
    if (cite) {
      if (!version) {
        renderCiteStale(path, cur.machine, cite, "generic");
        return;
      }
      if (version !== cite.version) {
        renderCiteStale(path, cur.machine, cite, "updated");
        return;
      }
    }
    (0, shared.initQuoteFile)(cur, f, body, text, version, "fv");
    const truncated = f.size > f.blob.size;
    fvCur.rawText = text;
    fvCur.truncated = truncated;
    const outOfRange = !!cite && truncated && cite.a > 0 && cite.a > text.replace(/\r\n/g, "\n").split("\n").length;
    const cut = truncated ? `<p class="fv-note muted">${globalThis.CollieI18n?.t("reader.previewTruncated", { size: (0, shared.fmtSize)(f.size) }) ?? `文件有 ${(0, shared.fmtSize)(f.size)}，这里只预览前 1 MB（点右上角下载可获取完整原件）。`}</p>` : "";
    if (shared.MD_EXT.test(path)) {
      syncFileBar("fv", { langLabel: "Markdown", copyable: true, copyTitle: globalThis.CollieI18n?.t("reader.copyMd") ?? "复制 Markdown 源码", downloadable: canDl, wideHref: wHref });
      body.innerHTML = `<div class="msg assistant fv-md" id="fv-code-src">${renderFileMarkdown(text, cur)}</div>${cut}`;
    } else {
      const lang = renderCodeBody(body, path, text, cut, "fv-code-src", false);
      syncFileBar("fv", { langLabel: lang ? lang.label : "", copyable: true, copyTitle: globalThis.CollieI18n?.t("reader.copyAll") ?? "复制全文", downloadable: canDl, wideHref: wHref, wrapable: true });
    }
    (0, shared.bindQuoteRoot)(cur, "fv");
    body.scrollLeft = 0;
    if (cite && cite.a && outOfRange) {
      // The notice sits above the preview so it is visible without scrolling
      // past a long truncated body; the quoted rows cannot be marked anyway.
      body.scrollTop = scrollTop ?? 0;
      body.insertAdjacentHTML("afterbegin", `<p class="fv-note cite-out-of-range">${(0, shared.esc)(globalThis.CollieI18n?.t("cite.outOfRange") ?? "引用位置不在预览范围内")}</p>`);
    } else if (cite && cite.a) {
      // Marking always runs, even when a saved scroll position drives the scroll.
      locateFileRange(body, cite.a, cite.b);
      if (scrollTop !== undefined) body.scrollTop = scrollTop;
    } else {
      if (line) locateFileLine(body, line);
      if (scrollTop !== undefined) body.scrollTop = scrollTop;
      else if (!line) body.scrollTop = 0;
    }
  }

  (0, shared.$)("#fv-wrap")?.addEventListener("click", toggleWrap);
  (0, shared.$)("#rv-wrap")?.addEventListener("click", toggleWrap);
  syncWrapToggle();
});
