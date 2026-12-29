duomuApp.register(function* (shared) {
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
    get toggleWrap() { return toggleWrap; },
    get renderCodeBody() { return renderCodeBody; },
    get gutterDigits() { return gutterDigits; },
    get parseUnifiedPatch() { return parseUnifiedPatch; },
    get renderInlineDiffBody() { return renderInlineDiffBody; },
    get probeFileDiff() { return probeFileDiff; },
    get toggleFileDiff() { return toggleFileDiff; },
    get refreshFileDiffI18n() { return refreshFileDiffI18n; },
    get renderHTMLFile() { return renderHTMLFile; },
    get renderStructuredFile() { return renderStructuredFile; },
    get stopFileMedia() { return stopFileMedia; },
    get openDeliveryPR() { return openDeliveryPR; },
    get openDeliveryDiff() { return openDeliveryDiff; },
    get openInboxFile() { return openInboxFile; },
    get openFile() { return openFile; },
    get abortFileLoad() { return abortFileLoad; },
    get abortWideFileLoad() { return abortWideFileLoad; },
    get startWideFileLoad() { return startWideFileLoad; },
    get clearWideFileLoad() { return clearWideFileLoad; },
  };

  let fileUrl = "", wideFileUrl = "", fileSeq = 0, wideSeq = 0;
  let fvCur = null, rvCur = null, fileImageZoom = null;
  let fileAbort = null, wideAbort = null, fileDiffAbort = null, wideDiffAbort = null;
  function abortFileDiff() {
    fileDiffAbort?.abort();
    fileDiffAbort = null;
  }
  function abortWideFileDiff() {
    wideDiffAbort?.abort();
    wideDiffAbort = null;
  }
  function abortFileLoad() {
    fileAbort?.abort();
    fileAbort = null;
    abortFileDiff();
  }
  function abortWideFileLoad() {
    wideAbort?.abort();
    wideAbort = null;
    abortWideFileDiff();
  }
  function startWideFileLoad() {
    abortWideFileLoad();
    return wideAbort = new AbortController();
  }
  function clearWideFileLoad(ctl) {
    if (wideAbort === ctl) wideAbort = null;
  }
  const FILE_DL_MAX = Infinity, FILE_COPY_MAX = 20 * (1 << 20);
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
    return (0, shared.md)(text, {
      rich: true, copyCode: true, sourceLines: true, relativeFiles: true,
      fileImage: { machine: file.machine, resolve: (path) => relativeFilePath(file.path, path) },
    });
  }
  const wideFileHash = (path, machine, handoff = null, sameMachine = false, fallback = false, diff = false) => {
    const q = new URLSearchParams({ path });
    if (machine || (machine === "" && (sameMachine || handoff || shared.HTML_EXT.test(path)))) q.set("machine", machine);
    if (handoff) {
      q.set("from", handoff.from);
      q.set("feedback", handoff.target);
    }
    if (fallback) q.set("fallback", "1");
    else if (sameMachine) q.set("same", "1");
    if (diff) q.set("diff", "1");
    return "#/file?" + q.toString();
  };
  const baseFileName = (raw) => {
    const s = String(raw || "").split(/[?#]/)[0].replace(/\/+$/, "");
    const n = s.split("/").pop() || "";
    try { return decodeURIComponent(n) || "download"; } catch { return n || "download"; }
  };
  function triggerURLDownload(url, fileName) {
    const a = document.createElement("a");
    a.href = url;
    a.download = fileName;
    a.style.display = "none";
    document.body.append(a);
    a.click();
    a.remove();
  }
  function triggerBlobDownload(blob, fileName) {
    const u = URL.createObjectURL(blob);
    triggerURLDownload(u, fileName);
    setTimeout(() => URL.revokeObjectURL(u), 60000);
  }
  function triggerTicketPostDownload(url, proof) {
    const form = document.createElement("form");
    form.method = "POST";
    form.action = url;
    form.style.display = "none";
    const input = document.createElement("input");
    input.type = "hidden";
    input.name = "proof";
    input.value = proof;
    form.append(input);
    document.body.append(form);
    form.submit();
    form.remove();
  }
  async function downloadCurFile(cur) {
    if (!cur) return;
    if (cur.inbox) {
      const fileName = cur.name || "飞书附件";
      if (cur.blob) {
        triggerBlobDownload(cur.blob, fileName);
        return;
      }
      if (!cur.dlURL) return;
      triggerURLDownload(cur.dlURL, fileName);
      return;
    }
    if (!cur.reqPath) return;
    if (cur.size > FILE_DL_MAX) {
      (0, shared.toast)(globalThis.DuomuI18n?.t("reader.dlTooLarge") ?? "文件超过 100 MB，无法通过网页直接下载", "attn");
      return;
    }
    const fileName = baseFileName(cur.path || cur.reqPath);
    const machine = cur.machine || "";
    const path = cur.sameMachine ? (0, shared.fileRequestPath)(cur.reqPath) : cur.reqPath;
    if (window.__duomuDemo && !cur.truncated && cur.blob) {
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
    if (window.__duomuDemo) {
      try {
        const res = await fetch(r.url, { credentials: "same-origin" });
        if (!res.ok) {
          let e = {};
          try { e = await res.json(); } catch {}
          throw new Error(e.error || (globalThis.DuomuI18n?.t("reader.dlFail") ?? "下载失败"));
        }
        triggerBlobDownload(await res.blob(), fileName);
      } catch (err) {
        (0, shared.toast)(err.message || (globalThis.DuomuI18n?.t("reader.dlFail") ?? "下载失败"), "attn");
      }
      return;
    }
    const isFv = cur === fvCur, isRv = cur === rvCur;
    const dlBtn = isFv ? (0, shared.$)("#fv-dl") : isRv ? (0, shared.$)("#rv-dl") : null;
    const metaEl = isFv ? (0, shared.$)("#fv-path") : isRv ? (0, shared.$)("#rv-path") : null;
    if (dlBtn?.getAttribute("aria-busy") === "true") return;
    if (globalThis.duomuXfer?.downloadFile) {
      const needsChunked = Boolean(r.hub || cur.size == null || cur.size > globalThis.duomuXfer.CHUNK_SIZE);
      if (!needsChunked) {
        triggerURLDownload(r.url, fileName);
        return;
      }
      const origTip = globalThis.DuomuI18n?.t("reader.downloadOrig") ?? "下载完整原件";
      let progressEl = null;
      const setProgressText = (tip) => {
        if (!metaEl || !((isFv && shared.fvCur === cur) || (isRv && shared.rvCur === cur))) return;
        if (!progressEl) {
          progressEl = document.createElement("span");
          progressEl.className = "fv-dl-progress";
          metaEl.prepend(progressEl);
        }
        progressEl.textContent = tip + " · ";
      };
      const mintTicket = r.hub ? async () => {
        const targetMachine = (0, shared.untag)(machine, r.hub);
        const ticketRes = await fetch(r.hub.url + "/api/file/download-ticket", {
          method: "POST",
          headers: { "Content-Type": "application/json", Authorization: "Bearer " + r.hub.token },
          credentials: "omit",
          body: JSON.stringify({ path, machine: targetMachine }),
        });
        if (ticketRes.status === 404 || ticketRes.status === 405) return "";
        const td = await ticketRes.json().catch(() => ({}));
        if (!ticketRes.ok || !td?.url) throw new Error(td?.error || (globalThis.DuomuI18n?.t("reader.dlFail") ?? "下载失败"));
        const fullURL = r.hub.url + td.url;
        if (td.ticket && globalThis.duomuXfer?.sha256Bytes) {
          const proofBytes = new TextEncoder().encode(`duomu-dl:${td.ticket}:${r.hub.token}`);
          const proof = await globalThis.duomuXfer.sha256Bytes(proofBytes);
          return { url: fullURL, proof };
        }
        return fullURL;
      } : null;
      if (dlBtn) (0, shared.busy)(dlBtn, true);
      try {
        await globalThis.duomuXfer.downloadFile(r.url, fileName, {
          size: cur.size,
          principal: shared.sessionPrincipal || "",
          scope: r.hub ? `hub-${r.hub.key}` : "local",
          headers: r.hub ? { Authorization: "Bearer " + r.hub.token } : {},
          credentials: r.hub ? "omit" : "same-origin",
          mintTicket,
          triggerURL: triggerURLDownload,
          triggerTicketPost: triggerTicketPostDownload,
          triggerBlob: triggerBlobDownload,
          onProgress: ({ percent, retrying }) => {
            const tip = retrying
              ? (globalThis.DuomuI18n?.t("reader.downloadResuming") ?? "断网续传中…")
              : (globalThis.DuomuI18n?.t("reader.downloading", { pct: percent }) ?? `下载中 ${percent}%`);
            if (dlBtn) {
              dlBtn.dataset.tip = tip;
              dlBtn.setAttribute("aria-label", tip);
            }
            setProgressText(tip);
          },
        });
      } catch (err) {
        (0, shared.toast)(err.message || (globalThis.DuomuI18n?.t("reader.dlFail") ?? "下载失败"), "attn");
      } finally {
        if (dlBtn) {
          (0, shared.busy)(dlBtn, false);
          dlBtn.dataset.tip = origTip;
          dlBtn.setAttribute("aria-label", origTip);
        }
        progressEl?.remove();
      }
      return;
    }
    if (r.hub) {
      try {
        const res = await fetch(r.url, {
          headers: { Authorization: "Bearer " + r.hub.token },
          credentials: "omit",
        });
        if (!res.ok) {
          let e = {};
          try { e = await res.json(); } catch {}
          throw new Error(e.error || (globalThis.DuomuI18n?.t("reader.dlFail") ?? "下载失败"));
        }
        triggerBlobDownload(await res.blob(), fileName);
      } catch (err) {
        (0, shared.toast)(err.message || (globalThis.DuomuI18n?.t("reader.dlFail") ?? "下载失败"), "attn");
      }
      return;
    }
    triggerURLDownload(r.url, fileName);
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
      throw new Error(e.error || (globalThis.DuomuI18n?.t("reader.copyFetchFail") ?? "拉取完整原文失败"));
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
  function paintDiffButton(btn, { available = false, on = false, dirty = false } = {}) {
    if (!btn) return;
    const active = !!available && !!on;
    const key = active ? "reader.backFull" : "reader.viewDiff";
    const label = active
      ? (globalThis.DuomuI18n?.t("reader.backFull") ?? "返回全文预览")
      : (globalThis.DuomuI18n?.t("reader.viewDiff") ?? "查看 Git 改动");
    btn.hidden = !available;
    btn.setAttribute?.("aria-pressed", active ? "true" : "false");
    if (btn.dataset) {
      btn.dataset.dirty = dirty ? "true" : "false";
      btn.dataset.tip = label;
      btn.dataset.i18nTip = key;
      btn.dataset.i18nAria = key;
    } else {
      btn.setAttribute?.("data-dirty", dirty ? "true" : "false");
      btn.setAttribute?.("data-tip", label);
    }
    btn.removeAttribute?.("title");
    btn.setAttribute?.("aria-label", label);
  }
  function syncInlineDiffPathMeta(prefix, diff, activeDiff) {
    const pathEl = (0, shared.$)("#" + prefix + "-path");
    if (!pathEl) return;
    pathEl.querySelector?.(".fv-diff-meta-wrap")?.remove?.();
    const show = !!activeDiff && !!diff && (diff.status === "modified" || diff.status === "untracked" || diff.status === "clean");
    pathEl.classList?.toggle?.("fv-has-diff-meta", show);
    if (!show || typeof document === "undefined") return;
    const wrap = document.createElement("span");
    wrap.className = "fv-diff-meta-wrap";
    const inline = document.createElement("span");
    inline.className = "fv-diff-meta-inline";
    const scopeEl = document.createElement("span");
    scopeEl.className = "fv-diff-scope";
    const isUntracked = diff.status === "untracked";
    scopeEl.textContent = isUntracked
      ? (globalThis.DuomuI18n?.t("reader.untrackedBadge") ?? "未跟踪")
      : (diff.base || "HEAD");
    inline.append(scopeEl);
    if (diff.status === "modified" || diff.status === "untracked") {
      const added = Number(diff.added) || 0;
      const removed = Number(diff.removed) || 0;
      if (added > 0 || removed > 0) {
        const counts = document.createElement("span");
        counts.className = "fv-diff-counts";
        if (added > 0) {
          const addEl = document.createElement("span");
          addEl.className = "add";
          addEl.textContent = `+${added}`;
          counts.append(addEl);
        }
        if (removed > 0) {
          const delEl = document.createElement("span");
          delEl.className = "del";
          delEl.textContent = `−${removed}`;
          counts.append(delEl);
        }
        inline.append(counts);
      }
    }
    wrap.append(" · ", inline);
    pathEl.append(wrap);
  }
  function syncFileBar(prefix, { langLabel = "", copyable = false, copyTitle = globalThis.DuomuI18n?.t("reader.copyAll") ?? "复制全文", copyKey = "", downloadable = false, wideHref = "", wideTitle = globalThis.DuomuI18n?.t("reader.openWide") ?? "宽屏阅读", wideKey = wideTitle === (globalThis.DuomuI18n?.t("reader.openWide") ?? "宽屏阅读") ? "reader.openWide" : "", wrapable = false, diffAvailable = false, diffOn = false, diffDirty = false } = {}) {
    const lEl = (0, shared.$)("#" + prefix + "-lang"), cWrap = (0, shared.$)("#" + prefix + "-copy-wrap"), cBtn = (0, shared.$)("#" + prefix + "-copy");
    const dlBtn = (0, shared.$)("#" + prefix + "-dl"), wideBtn = prefix === "fv" ? (0, shared.$)("#fv-wide") : null;
    const diffBtn = (0, shared.$)("#" + prefix + "-diff");
    wrapAvailable[prefix] = !!wrapable;
    if (lEl) { lEl.hidden = !langLabel; lEl.textContent = langLabel; }
    if (dlBtn) dlBtn.hidden = !downloadable;
    if (cWrap) cWrap.hidden = !copyable;
    if (cBtn) {
      if (cBtn.dataset) {
        cBtn.dataset.tip = copyTitle;
        if (copyKey) {
          cBtn.dataset.i18nTip = copyKey;
          cBtn.dataset.i18nAria = copyKey;
        } else {
          delete cBtn.dataset.i18nTip;
          delete cBtn.dataset.i18nAria;
        }
      } else {
        cBtn.setAttribute?.("data-tip", copyTitle);
        if (copyKey) {
          cBtn.setAttribute?.("data-i18n-tip", copyKey);
          cBtn.setAttribute?.("data-i18n-aria", copyKey);
        } else {
          cBtn.removeAttribute?.("data-i18n-tip");
          cBtn.removeAttribute?.("data-i18n-aria");
        }
      }
      cBtn.removeAttribute?.("title");
      cBtn.setAttribute("aria-label", copyTitle);
      cBtn.removeAttribute("data-copied");
      cBtn.removeAttribute("data-failed");
      if (cBtn.nextElementSibling) cBtn.nextElementSibling.textContent = "";
    }
    if (wideBtn) {
      wideBtn.hidden = !wideHref;
      if (wideHref) {
        wideBtn.href = wideHref;
        if (wideBtn.dataset) {
          wideBtn.dataset.tip = wideTitle;
          if (wideKey) {
            wideBtn.dataset.i18nTip = wideKey;
            wideBtn.dataset.i18nAria = wideKey;
          } else {
            delete wideBtn.dataset.i18nTip;
            delete wideBtn.dataset.i18nAria;
          }
        } else {
          wideBtn.setAttribute?.("data-tip", wideTitle);
          if (wideKey) {
            wideBtn.setAttribute?.("data-i18n-tip", wideKey);
            wideBtn.setAttribute?.("data-i18n-aria", wideKey);
          } else {
            wideBtn.removeAttribute?.("data-i18n-tip");
            wideBtn.removeAttribute?.("data-i18n-aria");
          }
        }
        wideBtn.removeAttribute?.("title");
        wideBtn.setAttribute("aria-label", wideTitle);
      }
    }
    paintDiffButton(diffBtn, { available: diffAvailable, on: diffOn, dirty: diffDirty });
    if (!diffAvailable || !diffOn) syncInlineDiffPathMeta(prefix, null, false);
    syncWrapToggle();
  }
  function parseUnifiedPatch(patch) {
    const rows = [];
    let maxLine = 1;
    if (!patch) return { rows, maxLine };
    const rawLines = String(patch).replace(/\r\n/g, "\n").split("\n");
    if (rawLines.length && rawLines[rawLines.length - 1] === "") rawLines.pop();
    let oldNo = 0, newNo = 0, inHunk = false;
    for (const line of rawLines) {
      const hm = line.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
      if (hm) {
        inHunk = true;
        oldNo = Number(hm[1]) || 0;
        newNo = Number(hm[2]) || 0;
        rows.push({ kind: "hunk", text: line });
        continue;
      }
      if (!inHunk) continue;
      if (line.startsWith("+")) {
        const nw = newNo++;
        if (nw > maxLine) maxLine = nw;
        rows.push({ kind: "add", old: null, nw, text: line.slice(1) });
      } else if (line.startsWith("-")) {
        const old = oldNo++;
        if (old > maxLine) maxLine = old;
        rows.push({ kind: "del", old, nw: null, text: line.slice(1) });
      } else if (line.startsWith("\\")) {
        rows.push({ kind: "meta", text: line });
      } else {
        const old = oldNo++;
        const nw = newNo++;
        if (old > maxLine) maxLine = old;
        if (nw > maxLine) maxLine = nw;
        rows.push({ kind: "ctx", old, nw, text: line.startsWith(" ") ? line.slice(1) : line });
      }
    }
    return { rows, maxLine };
  }
  function diffDigitClass(maxLine) {
    const digits = Math.max(2, Math.min(6, String(Math.max(1, Number(maxLine) || 1)).length));
    return `fv-ln-d${digits}`;
  }
  function renderEmptyDiffState(body, titleKey, titleFallback) {
    body.classList.remove("is-code");
    const title = globalThis.DuomuI18n?.t(titleKey) ?? titleFallback;
    const btnText = globalThis.DuomuI18n?.t("reader.backFullBtn") ?? "返回全文";
    body.innerHTML = `<div class="fv-diff-empty"><h4>${(0, shared.esc)(title)}</h4><button type="button" class="btn small" data-fv-diff-back>${(0, shared.esc)(btnText)}</button></div>`;
    return { empty: true, large: false };
  }
  function renderLargeDiffHtml(patch) {
    const rawLines = patch.replace(/\r\n/g, "\n").split("\n");
    if (rawLines.length && rawLines[rawLines.length - 1] === "") rawLines.pop();
    const firstHunk = rawLines.findIndex((line) => line.startsWith("@@"));
    const lines = firstHunk >= 0 ? rawLines.slice(firstHunk) : rawLines;
    if (!lines.length) return { html: "", count: 0 };
    const chunks = [];
    let curRole = null, buf = [];
    const flush = () => {
      if (!buf.length) return;
      const joined = (0, shared.esc)(buf.join("\n"));
      chunks.push(curRole ? `<span class="fv-diff-${curRole}">${joined}</span>` : joined);
      buf = [];
    };
    for (const line of lines) {
      const role = line.startsWith("@@") || (firstHunk < 0 && /^(diff |index |--- |\+\+\+ )/.test(line)) ? "meta"
        : line.startsWith("\\") ? "no-nl"
        : line.startsWith("+") ? "add"
        : line.startsWith("-") ? "remove"
        : "";
      if (role !== curRole) {
        flush();
        curRole = role;
      }
      buf.push(line);
    }
    flush();
    return { html: chunks.join("\n"), count: lines.length };
  }
  function renderInlineDiffBody(body, diff, srcId, wrapCard = false, allRows = false) {
    if (!diff || diff.status === "clean") {
      return renderEmptyDiffState(body, "reader.noUncommitted", "没有未提交的改动");
    }
    const patch = String(diff.patch || "");
    const regionAria = globalThis.DuomuI18n?.t("reader.diffRegion") ?? "Git 改动内容";
    const cut = diff.truncated
      ? `<p class="fv-note muted">${(0, shared.esc)(globalThis.DuomuI18n?.t("reader.diffTruncated") ?? "改动较长，仅显示前 1 MB。")}</p>`
      : "";
    const maxBytes = Number(shared.HL_MAX_BYTES) || 200 * 1024;
    const maxLines = Number(shared.HL_MAX_LINES) || 5000;
    let rawLineCount = 0;
    for (let i = 0; i < patch.length && rawLineCount <= maxLines + 2; i++) {
      if (patch.charCodeAt(i) === 10) rawLineCount++;
    }
    if (patch.length > maxBytes || rawLineCount > maxLines) {
      const { html, count } = renderLargeDiffHtml(patch);
      if (count === 0 && !diff.truncated) {
        return renderEmptyDiffState(body, "reader.emptyFileDiff", "空文件，没有文本改动");
      }
      body.classList.add("is-code");
      const inner = `<pre class="fv-pre fv-large fv-diff-large" id="${srcId}" role="region" aria-label="${(0, shared.esc)(regionAria)}">${html}</pre>`;
      body.innerHTML = wrapCard ? `<div class="rv-code-card">${inner}</div>${cut}` : `${inner}${cut}`;
      return { empty: false, large: true };
    }
    const { rows, maxLine } = parseUnifiedPatch(patch);
    if (rows.length === 0 && !diff.truncated) {
      return renderEmptyDiffState(body, "reader.emptyFileDiff", "空文件，没有文本改动");
    }
    const addSr = globalThis.DuomuI18n?.t("reader.diffAddedSr") ?? "新增行：";
    const delSr = globalThis.DuomuI18n?.t("reader.diffRemovedSr") ?? "删除行：";
    const rowList = rows.map((r) => {
      if (r.kind === "hunk" || r.kind === "meta") {
        return `<span class="fv-diff-row is-${r.kind}"><span class="fv-diff-hunk-text">${(0, shared.esc)(r.text)}</span></span>`;
      }
      const cls = r.kind === "add" ? "is-add" : r.kind === "del" ? "is-del" : "is-ctx";
      const sign = r.kind === "add" ? "+" : r.kind === "del" ? "−" : " ";
      const sr = r.kind === "add"
        ? `<span class="sr-only">${(0, shared.esc)(addSr)}</span>`
        : r.kind === "del"
          ? `<span class="sr-only">${(0, shared.esc)(delSr)}</span>`
          : "";
      const oldNo = r.old == null ? "" : String(r.old);
      const newNo = r.nw == null ? "" : String(r.nw);
      return `<span class="fv-diff-row ${cls}">`
        + `<span class="fv-diff-ln old" aria-hidden="true">${oldNo}</span>`
        + `<span class="fv-diff-ln new" aria-hidden="true" data-del-ln="${r.kind === "del" ? oldNo : ""}">${newNo}</span>`
        + `<span class="fv-diff-sign" aria-hidden="true">${sign}</span>`
        + `<span class="fv-diff-text">${sr}${(0, shared.esc)(r.text)}</span>`
        + `</span>`;
    });
    const shown = shared.firstFileRows(rowList, allRows);
    body.classList.add("is-code");
    const inner = `<div class="fv-code fv-diff ${diffDigitClass(maxLine)}"><pre class="fv-pre"><code id="${srcId}" role="region" aria-label="${(0, shared.esc)(regionAria)}">${rowList.slice(0, shown).join("")}</code></pre></div>`;
    body.innerHTML = wrapCard ? `<div class="rv-code-card">${inner}</div>${cut}` : `${inner}${cut}`;
    shared.fillFileRows(body, body.querySelector("#" + srcId), rowList, shown);
    return { empty: false, large: false };
  }
  function diffScroller(prefix) {
    return prefix === "rv" ? (0, shared.$)("#rv-scroller") : (0, shared.$)("#fv-body");
  }
  function diffHScroller(prefix, body) {
    if (prefix === "rv") return body?.querySelector?.(".rv-code-card") || diffScroller(prefix);
    return diffScroller(prefix);
  }
  function captureInnerScrolls(body) {
    if (!body || typeof body.querySelectorAll !== "function") return [];
    return [...body.querySelectorAll(".msg pre, .md-table")].map((el) => ({
      left: Number(el.scrollLeft) || 0,
      top: Number(el.scrollTop) || 0,
    }));
  }
  function restoreInnerScrolls(body, saved) {
    if (!body || !Array.isArray(saved) || !saved.length || typeof body.querySelectorAll !== "function") return;
    const nodes = [...body.querySelectorAll(".msg pre, .md-table")];
    const count = Math.min(nodes.length, saved.length);
    for (let i = 0; i < count; i++) {
      if (saved[i].left) nodes[i].scrollLeft = saved[i].left;
      if (saved[i].top) nodes[i].scrollTop = saved[i].top;
    }
  }
  function normalizeDiffScroll(entry) {
    if (typeof entry === "number") return { top: entry, left: 0, inner: [] };
    return {
      top: Number(entry?.top) || 0,
      left: Number(entry?.left) || 0,
      inner: Array.isArray(entry?.inner) ? entry.inner : [],
    };
  }
  function isDiffEligibleStatus(status) {
    return status === "modified" || status === "untracked" || status === "clean";
  }
  // The quote tools read every row, so bind them again once the last one is in.
  function rebindQuotes(cur, prefix) {
    if (cur === (prefix === "rv" ? rvCur : fvCur) && cur.root?.isConnected) (0, shared.bindQuoteRoot)(cur, prefix);
  }
  function applyFileDiffMode(prefix, cur, { trackScroll = false, preserveScroll = false } = {}) {
    if (!cur) return;
    const body = (0, shared.$)("#" + prefix + "-body");
    const scroller = diffScroller(prefix);
    const prevHScroller = diffHScroller(prefix, body);
    if (!body) return;
    const diff = cur.diffState;
    const available = !!(diff && isDiffEligibleStatus(diff.status));
    const activeDiff = available && !!cur.diffOn;
    const dirty = available && (diff.status === "modified" || diff.status === "untracked");
    const prevKey = cur._lastRenderMode;
    const nextKey = activeDiff ? "diff" : "full";
    const savedTop = scroller ? scroller.scrollTop : 0;
    const savedLeft = prevHScroller ? prevHScroller.scrollLeft : 0;
    const savedInner = captureInnerScrolls(body);
    if (trackScroll && prevKey && prevKey !== nextKey) {
      cur.diffScroll ||= { full: { top: 0, left: 0, inner: [] }, diff: { top: 0, left: 0, inner: [] } };
      cur.diffScroll[prevKey] = { top: savedTop, left: savedLeft, inner: savedInner };
    }
    const srcId = prefix + "-code-src";
    const wideHref = prefix === "fv" && typeof shared.feedbackFileLink === "function"
      ? (0, shared.feedbackFileLink)(cur.reqPath, cur.machine, cur.sameMachine, activeDiff)
      : "";
    const syncTextBar = (extra) => syncFileBar(prefix, {
      downloadable: !!cur.canDl, wideHref, diffAvailable: available, diffOn: activeDiff, diffDirty: dirty, ...extra,
    });
    const target = preserveScroll
      ? { top: savedTop, left: savedLeft, inner: savedInner }
      : normalizeDiffScroll(cur.diffScroll?.[nextKey]);
    const allRows = ((preserveScroll || trackScroll) && (target.top > 0 || target.left > 0)) || (!activeDiff && cur.locatedLine > 0);
    if (activeDiff) {
      shared.quoteSelection?.clear?.();
      cur.root = null;
      const rendered = renderInlineDiffBody(body, diff, srcId, prefix === "rv", allRows);
      syncTextBar({
        langLabel: cur.langLabel || "",
        copyable: !rendered?.empty && Boolean(diff.patch) && !diff.truncated,
        copyTitle: globalThis.DuomuI18n?.t("reader.copyDiff") ?? "复制改动",
        copyKey: "reader.copyDiff",
        wrapable: !rendered?.empty,
      });
      syncInlineDiffPathMeta(prefix, diff, true);
    } else {
      const cutKey = prefix === "rv" ? "reader.wideTruncated" : "reader.previewTruncated";
      const cutFallback = prefix === "rv"
        ? `文件有 ${(0, shared.fmtSize)(cur.size)}，这里只显示前 1 MB（点右上角下载可获取完整原件）。`
        : `文件有 ${(0, shared.fmtSize)(cur.size)}，这里只预览前 1 MB（点右上角下载可获取完整原件）。`;
      const cut = cur.truncated
        ? `<p class="fv-note muted">${globalThis.DuomuI18n?.t(cutKey, { size: (0, shared.fmtSize)(cur.size) }) ?? cutFallback}</p>`
        : "";
      if (cur.isMarkdown) {
        body.classList.remove("is-code");
        const tag = prefix === "rv" ? "article" : "div";
        const cls = prefix === "rv" ? "msg assistant rv-md" : "msg assistant fv-md";
        shared.drawDocument(body, (html) => `<${tag} class="${cls}" id="${srcId}">${html}</${tag}>${cut}`, renderFileMarkdown(cur.rawText, cur), srcId,
          { allRows, onFull: () => rebindQuotes(cur, prefix) });
        syncTextBar({
          langLabel: "Markdown",
          copyable: true,
          copyTitle: globalThis.DuomuI18n?.t("reader.copyMd") ?? "复制 Markdown 源码",
          copyKey: "reader.copyMd",
        });
      } else {
        const lang = renderCodeBody(body, cur.reqPath, cur.rawText, cut, srcId, prefix === "rv", { allRows, onFull: () => rebindQuotes(cur, prefix) });
        const canWrap = true;
        syncTextBar({
          langLabel: lang ? lang.label : (cur.langLabel || ""),
          copyable: true,
          copyTitle: globalThis.DuomuI18n?.t("reader.copyAll") ?? "复制全文",
          copyKey: "reader.copyAll",
          wrapable: canWrap,
        });
      }
      if (typeof shared.bindQuoteRoot === "function") (0, shared.bindQuoteRoot)(cur, prefix);
      if (cur.locatedLine > 0) markLocatedRange(body, cur.locatedLine, cur.locatedLine);
    }
    cur._lastRenderMode = nextKey;
    if (preserveScroll || trackScroll) {
      const nextHScroller = diffHScroller(prefix, body);
      if (scroller) scroller.scrollTop = target.top;
      if (nextHScroller) nextHScroller.scrollLeft = target.left;
      restoreInnerScrolls(body, target.inner);
    }
  }
  function isFileSurfaceVisible(prefix) {
    if (prefix === "rv") return shared.view === "file";
    if (shared.view === "file") return false;
    const paneEl = (0, shared.$)("#file-view");
    if (paneEl && paneEl.hidden) return false;
    const appEl = (0, shared.$)("#app");
    if (appEl?.classList) return appEl.classList.contains("has-file");
    return true;
  }
  function probeFileDiff(prefix, cur, seq, { autoOpen = false, restore = null } = {}) {
    if (!cur || !cur.reqPath || typeof shared.fetchFileDiff !== "function") return;
    if (prefix === "rv") abortWideFileDiff();
    else abortFileDiff();
    const ctl = new AbortController();
    if (prefix === "rv") wideDiffAbort = ctl;
    else fileDiffAbort = ctl;
    cur.diffScroll ||= { full: { top: 0, left: 0 }, diff: { top: 0, left: 0 } };
    cur._lastRenderMode = "full";
    (0, shared.fetchFileDiff)(cur.reqPath, cur.machine, ctl.signal).then((data) => {
      if (ctl.signal.aborted) return;
      if (prefix === "rv") {
        if (seq !== wideSeq || shared.view !== "file" || rvCur !== cur) return;
      } else {
        if (seq !== fileSeq || fvCur !== cur) return;
      }
      if (!data || !isDiffEligibleStatus(data.status)) {
        cur.diffState = null;
        paintDiffButton((0, shared.$)("#" + prefix + "-diff"), { available: false, on: false, dirty: false });
        return;
      }
      cur.diffState = data;
      const dirty = data.status === "modified" || data.status === "untracked";
      if (autoOpen) {
        cur.diffOn = true;
        if (restore && typeof shared.restoreSimpleScroll === "function") {
          applyFileDiffMode(prefix, cur, { trackScroll: false });
          (0, shared.restoreSimpleScroll)(diffScroller(prefix), restore);
        } else {
          applyFileDiffMode(prefix, cur, { trackScroll: true });
        }
      } else {
        paintDiffButton((0, shared.$)("#" + prefix + "-diff"), { available: true, on: !!cur.diffOn, dirty });
      }
    }).catch(() => {}).finally(() => {
      if (prefix === "rv" && wideDiffAbort === ctl) wideDiffAbort = null;
      if (prefix !== "rv" && fileDiffAbort === ctl) fileDiffAbort = null;
    });
  }
  function toggleFileDiff(prefix) {
    const cur = prefix === "rv" ? rvCur : fvCur;
    if (!cur?.diffState || !isDiffEligibleStatus(cur.diffState.status)) return;
    cur.diffOn = !cur.diffOn;
    applyFileDiffMode(prefix, cur, { trackScroll: true });
  }
  function refreshFileDiffI18n() {
    for (const [prefix, cur] of [["fv", fvCur], ["rv", rvCur]]) {
      if (!cur?.diffState || !isDiffEligibleStatus(cur.diffState.status)) continue;
      const dirty = cur.diffState.status === "modified" || cur.diffState.status === "untracked";
      paintDiffButton((0, shared.$)("#" + prefix + "-diff"), { available: true, on: !!cur.diffOn, dirty });
      if (cur.diffOn && isFileSurfaceVisible(prefix)) {
        applyFileDiffMode(prefix, cur, { preserveScroll: true });
      }
    }
  }
  // All rows share one gutter width driven by the total line count, so the
  // code column never steps when the row number gains a digit.
  function gutterDigits(lineCount) {
    return String(Math.max(1, lineCount)).length;
  }
  function renderCodeBody(body, path, text, cut, srcId, wrapCard = false, { allRows = false, onFull } = {}) {
    const lang = (0, shared.detectCodeLang)(path, true);
    const norm = text.replace(/\r\n/g, "\n").replace(/\n$/, "");
    let lines = 1;
    for (let i = 0; i < norm.length && lines <= shared.HL_MAX_LINES + 1; i++) if (norm.charCodeAt(i) === 10) lines++;
    let inner = "", rowList = [], shown = 0;
    if (lang && norm.length <= shared.HL_MAX_BYTES && lines <= shared.HL_MAX_LINES) {
      const groupAria = globalThis.DuomuI18n?.t("reader.selectLinesAria") ?? "选择代码行";
      rowList = shared.splitHighlightedLines(shared.highlightCode(norm, lang.id))
        .map((lineHtml, i) => {
          const n = i + 1;
          const lineLabel = globalThis.DuomuI18n?.t("reader.lineAria", { n }) ?? `第 ${n} 行`;
          const tabIndex = i === 0 ? "0" : "-1";
          return `<span class="fv-line" data-source-line="${n}"><span class="fv-ln"><button type="button" tabindex="${tabIndex}" aria-label="${lineLabel}">${n}</button></span><span class="fv-code-text">${lineHtml}</span></span>`;
        });
      shown = shared.firstFileRows(rowList, allRows);
      body.classList.add("is-code");
      inner = `<div class="fv-code" style="--fv-ln-digits:${gutterDigits(lines)}"><pre class="fv-pre"><code id="${srcId}" role="group" aria-label="${groupAria}">${rowList.slice(0, shown).join("")}</code></pre></div>`;
    } else if (lang || wrapCard) {
      body.classList.add("is-code");
      inner = `<pre class="fv-pre fv-large" id="${srcId}">${(0, shared.esc)(lang ? norm : text)}</pre>`;
    } else {
      body.classList.remove("is-code");
      inner = `<pre class="fv-pre" id="${srcId}">${(0, shared.esc)(text)}</pre>`;
    }
    body.innerHTML = wrapCard ? `<div class="rv-code-card">${inner}</div>${cut}` : `${inner}${cut}`;
    shared.fillFileRows(body, body.querySelector("#" + srcId), rowList, shown, onFull);
    return lang;
  }
  function renderHTMLFile(body, text, cur, previewURL) {
    const frame = document.createElement("iframe");
    frame.className = "fv-html-sandbox";
    frame.title = globalThis.DuomuI18n?.t("reader.htmlReportTitle") ?? "HTML 报告";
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
        report.srcdoc = duomuHTMLSelection.reportDocument(text, duomuHTMLSelection.bridge(true, pane, Boolean(cur.version)));
      } else body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.htmlViewerFail") ?? "无法加载 HTML 阅读器"}</p>`;
    }, { once: true });
    frame.src = "html-viewer.html";
    body.replaceChildren(frame);
  }
  function stopFileMedia() {
    for (const el of (0, shared.$)("#fv-body")?.querySelectorAll?.("video, audio") || []) {
      try { el.pause(); el.removeAttribute("src"); el.load(); } catch {}
    }
  }
  function fmtMediaDuration(ms) {
    const sec = Math.round((Number(ms) || 0) / 1000);
    if (!Number.isFinite(sec) || sec <= 0) return "";
    const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
    const pad = (n) => String(n).padStart(2, "0");
    return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
  }
  function renderVideoFile(body, src, { name = "", poster = "", fallbackURL = "" } = {}) {
    body.innerHTML = `<div class="fv-media fv-video-wrap">
      <video class="fv-video" controls playsinline preload="metadata" aria-label="${(0, shared.esc)(name || (globalThis.DuomuI18n?.t("reader.videoAlt") ?? "视频预览"))}"></video>
      <p class="fv-note" hidden></p>
    </div>`;
    const video = body.querySelector("video"), note = body.querySelector(".fv-note");
    if (poster && poster.startsWith("/api/inbox/media?") && !window.duomuInboxMessage?.isPosterFailed?.(poster)) video.poster = poster;
    let triedFallback = false;
    video.addEventListener("error", () => {
      if (!triedFallback && fallbackURL && fallbackURL !== video.getAttribute("src")) {
        triedFallback = true;
        video.src = fallbackURL;
        return;
      }
      video.hidden = true;
      note.hidden = false;
      note.textContent = globalThis.DuomuI18n?.t("reader.videoPlayFail") ?? "当前浏览器无法解码播放这个视频，可点右上角下载原件。";
    });
    video.src = src;
  }
  function renderAudioFile(body, src, { name = "", duration = 0, transcript = "" } = {}) {
    const dur = fmtMediaDuration(duration);
    const title = name || (globalThis.DuomuI18n?.t("reader.audioAlt") ?? "音频预览");
    body.innerHTML = `<div class="fv-media fv-audio-wrap">
      <div class="fv-audio-card">
        <div class="fv-audio-head">${window.duomuIcons?.svg("volume-2") || ""}<strong class="fv-audio-title">${(0, shared.esc)(title)}</strong>${dur ? `<span class="fv-audio-dur">${(0, shared.esc)(dur)}</span>` : ""}</div>
        <audio class="fv-audio" controls preload="metadata" aria-label="${(0, shared.esc)(title)}"></audio>
        <p class="fv-note" hidden></p>
        ${transcript ? `<p class="fv-audio-transcript">${(0, shared.esc)(transcript)}</p>` : ""}
      </div>
    </div>`;
    const audio = body.querySelector("audio"), note = body.querySelector(".fv-note");
    audio.addEventListener("error", () => {
      audio.hidden = true;
      note.hidden = false;
      note.textContent = globalThis.DuomuI18n?.t("reader.audioPlayFail") ?? "当前浏览器无法播放这个音频格式，可点右上角下载原件。";
    });
    audio.src = src;
  }
  function renderPDFFile(body, src, { name = "", openURL = "" } = {}) {
    body.innerHTML = `<div class="fv-pdf-wrap">
      <iframe class="fv-pdf" title="${(0, shared.esc)(name || "PDF")}"></iframe>
      ${openURL ? `<p class="fv-pdf-mobile-hint muted">${globalThis.DuomuI18n?.t("reader.pdfMobileHint") ?? "若移动端仅显示首页，可点右上角「在浏览器中打开」或下载原件。"}</p>` : ""}
    </div>`;
    body.querySelector("iframe").src = src;
  }
  function renderStructuredFile(body, data, { name = "" } = {}) {
    const t = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? zh;
    if (!data || typeof data !== "object") {
      body.innerHTML = `<p class="fv-note">${(0, shared.esc)(t("reader.cantOpen", "打不开这个文件"))}</p>`;
      return;
    }
    if (data.kind === "sheet") {
      const sheets = Array.isArray(data.sheets) ? data.sheets : [];
      if (!sheets.length) {
        body.innerHTML = `<p class="fv-note muted">${(0, shared.esc)(t("reader.sheetEmpty", "表格内容为空。"))}</p>`;
        return;
      }
      const grid = globalThis.duomuSheetGrid;
      const tabItems = sheets.map((item, idx) => ({ id: String(idx), title: item.name || `Sheet ${idx + 1}` }));
      let active = 0;
      const draw = () => {
        const hadSheetFocus = !!grid?.hasSheetTabFocus(body);
        const s = sheets[active] || sheets[0];
        const tabs = grid.sheetTabsHTML(tabItems, String(active), { ariaLabel: t("reader.sheetsAria", "工作表"), esc: shared.esc });
        const meta = t("reader.sheetSummary", "共 {rows} 行 · {cols} 列", { rows: s.total_rows ?? (s.rows?.length || 0), cols: s.total_cols ?? 0 });
        const trunc = (s.truncated || data.sheets_truncated)
          ? `<p class="lk-truncated">${(0, shared.esc)(t("reader.sheetTruncated", "表格较大，仅预览前 20 个工作表、每表前 500 行 × 50 列，完整内容请点右上角下载原件。"))}</p>`
          : "";
        body.innerHTML = `<div class="fv-structured fv-sheet-view">
          <div class="lk-sheet">
            <div class="lk-sheet-name"><span>${(0, shared.esc)(s.name || name)}</span><small>${(0, shared.esc)(meta)}</small></div>
            ${tabs}
            ${grid.plainSheetGridHTML(s, { emptyNote: t("reader.sheetEmpty", "这个工作表没有内容。"), esc: shared.esc })}
          </div>
          ${trunc}
        </div>`;
        grid.bindSheetTabs(body, (nextId) => {
          const next = Number(nextId);
          if (Number.isInteger(next) && next >= 0 && next < sheets.length && next !== active) {
            active = next;
            draw();
          }
        });
        grid.restoreSheetTabFocus(body, hadSheetFocus);
      };
      draw();
      body.scrollTop = 0;
      body.scrollLeft = 0;
      return;
    }
    if (data.kind === "archive") {
      const entries = Array.isArray(data.entries) ? data.entries : [];
      const hasCompressed = entries.some((e) => (e.compressed || 0) > 0);
      const summary = t("reader.archiveSummary", "共 {n} 项", { n: data.total || entries.length });
      const rows = entries.map((e) => {
        const icon = window.duomuIcons?.svg(e.dir ? "folder" : "file-text") || "";
        const size = e.dir ? "—" : (0, shared.fmtSize)(e.size || 0);
        const comp = hasCompressed ? `<td class="fv-arch-num">${e.dir ? "—" : (0, shared.fmtSize)(e.compressed || 0)}</td>` : "";
        return `<tr><td class="fv-arch-name">${icon}<span>${(0, shared.esc)(e.path || "")}</span></td><td class="fv-arch-num">${(0, shared.esc)(size)}</td>${comp}</tr>`;
      }).join("");
      const trunc = data.truncated
        ? `<p class="lk-truncated">${(0, shared.esc)(t("reader.archiveTruncated", "压缩包条目较多，仅显示前 500 项（共 {total} 项），完整内容请点右上角下载原件。", { total: data.total || entries.length }))}</p>`
        : "";
      body.innerHTML = `<div class="fv-structured fv-archive-view">
        <p class="fv-structured-meta muted">${(0, shared.esc)(summary)}</p>
        ${entries.length ? `<div class="fv-table-scroll"><table class="fv-archive-table">
          <thead><tr><th>${(0, shared.esc)(t("dir.colName", "名称"))}</th><th class="fv-arch-num">${(0, shared.esc)(t("dir.colSize", "大小"))}</th>${hasCompressed ? `<th class="fv-arch-num">${(0, shared.esc)(t("reader.compressedCol", "压缩后"))}</th>` : ""}</tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : `<p class="fv-note muted">${(0, shared.esc)(t("dir.empty", "这个文件夹是空的"))}</p>`}
        ${trunc}
      </div>`;
      body.scrollTop = 0;
      return;
    }
    if (data.kind === "docx") {
      const blocks = Array.isArray(data.blocks) ? data.blocks : [];
      const html = blocks.map((b) => {
        if (b.type === "heading") {
          const lvl = Math.min(4, Math.max(2, (Number(b.level) || 1) + 1));
          return `<h${lvl}>${(0, shared.esc)(b.text || "")}</h${lvl}>`;
        }
        if (b.type === "table") {
          const tRows = Array.isArray(b.rows) ? b.rows : [];
          if (!tRows.length) return "";
          const head = tRows[0].map((c) => `<th>${(0, shared.esc)(c || "")}</th>`).join("");
          const bodyRows = tRows.slice(1).map((r) => `<tr>${r.map((c) => `<td>${(0, shared.esc)(c || "")}</td>`).join("")}</tr>`).join("");
          return `<div class="fv-table-scroll"><table class="md-table"><thead><tr>${head}</tr></thead>${bodyRows ? `<tbody>${bodyRows}</tbody>` : ""}</table></div>`;
        }
        return `<p>${(0, shared.esc)(b.text || "")}</p>`;
      }).join("");
      const trunc = data.truncated
        ? `<p class="lk-truncated">${(0, shared.esc)(t("reader.docTruncated", "文档较长，仅预览前 1 MB 文本，完整内容请点右上角下载原件。"))}</p>`
        : "";
      body.innerHTML = `<div class="fv-structured fv-doc">${html || `<p class="fv-note muted">${(0, shared.esc)(t("reader.docEmpty", "文档内容为空。"))}</p>`}${trunc}</div>`;
      body.scrollTop = 0;
      return;
    }
    if (data.kind === "pptx") {
      const slides = Array.isArray(data.slides) ? data.slides : [];
      const html = slides.map((s) => {
        const lines = (Array.isArray(s.lines) ? s.lines : []).map((l) => `<p>${(0, shared.esc)(l)}</p>`).join("");
        return `<section class="fv-slide"><header class="fv-slide-head">${(0, shared.esc)(t("reader.slideIndex", "第 {n} 页", { n: s.index || 1 }))}</header><div class="fv-slide-body">${lines || `<p class="muted">${(0, shared.esc)(t("reader.slideEmpty", "（无文本）"))}</p>`}</div></section>`;
      }).join("");
      const trunc = data.truncated
        ? `<p class="lk-truncated">${(0, shared.esc)(t("reader.slideTruncated", "演示文稿较长，仅预览前 1 MB 文本，完整内容请点右上角下载原件。"))}</p>`
        : "";
      body.innerHTML = `<div class="fv-structured fv-slides">${html || `<p class="fv-note muted">${(0, shared.esc)(t("reader.docEmpty", "文档内容为空。"))}</p>`}${trunc}</div>`;
      body.scrollTop = 0;
      return;
    }
    body.innerHTML = `<p class="fv-note">${(0, shared.esc)(t("reader.cantOpen", "打不开这个文件"))}</p>`;
  }
  function showInboxNotTextNotice(body) {
    syncFileBar("fv", { downloadable: true });
    const canDlPart = globalThis.DuomuI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）";
    body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.notText", { tooBig: "", canDl: canDlPart }) ?? `这个文件不是文本，没法在这里预览${canDlPart}。`}</p>`;
  }

  function inboxStatusMessage(status) {
    const t = (k, zh) => globalThis.DuomuI18n?.t(k, undefined, zh) ?? zh;
    if (status === 403) return t("reader.inboxForbidden", "当前飞书账号没有此资源的访问权限");
    if (status === 410) return t("reader.inboxUnavailable", "飞书资源已失效或已被移除");
    if (status === 413) return t("reader.inboxTooLarge", "飞书附件超过 100 MB 大小上限");
    if (status === 503) return t("reader.inboxExtOffline", "飞书扩展暂不可用");
    return t("reader.cantOpen", "打不开这个文件");
  }
  function inboxMediaURLWith(base, param) {
    return `${base}${base.includes("?") ? "&" : "?"}${param}`;
  }
  function beginFileRead() {
    const body = (0, shared.$)("#fv-body"), seq = ++fileSeq;
    stopFileMedia();
    abortFileLoad();
    fileImageZoom = null;
    shared.quoteSelection.clear();
    (0, shared.closeFeedbackMenu)();
    return { body, seq };
  }
  async function openInboxFile(meta, fromHistory = false) {
    if (!meta || typeof meta.url !== "string" || !meta.url.startsWith("/api/inbox/media?")) return;
    const { url, name = "", kind = "file", size = 0, mime = "", duration = 0, poster = "", transcript = "", source } = meta;
    const displayName = name || (kind === "video" ? (globalThis.DuomuI18n?.t("im.videoAlt") ?? "飞书视频")
      : kind === "audio" ? (globalThis.DuomuI18n?.t("im.audioAlt") ?? "语音消息")
        : (globalThis.DuomuI18n?.t("im.fileAlt") ?? "飞书文件"));
    const inlineURL = inboxMediaURLWith(url, "inline=1");
    const dlURL = inboxMediaURLWith(url, "download=1");
    if (!fromHistory && (kind === "image" || (kind === "file" && shared.IMG_EXT.test(displayName)))) {
      (0, shared.openLightbox)([{ url: kind === "image" ? url : inlineURL, alt: displayName }], 0);
      return;
    }
    const { body, seq } = beginFileRead();
    if (fileUrl) URL.revokeObjectURL(fileUrl), fileUrl = "";
    const cur = fvCur = {
      inbox: true, url, inlineURL, dlURL, name: displayName, kind, size: Number(size) || 0, mime,
      blob: null, rawText: "", truncated: false,
    };
    body.classList.remove("is-code", "plain");
    syncFileBar("fv", { downloadable: true });
    (0, shared.$)("#fv-name").textContent = displayName;
    const dur = fmtMediaDuration(duration);
    const updatePath = (sz) => {
      const parts = [globalThis.DuomuI18n?.t("im.attachmentSource") ?? "飞书附件"];
      if (sz > 0) parts.push((0, shared.fmtSize)(sz));
      if (dur) parts.push(dur);
      (0, shared.$)("#fv-path").textContent = parts.join(" · ");
    };
    updatePath(cur.size);
    body.innerHTML = `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.loading") ?? "读取中…"}</p>`;
    (0, shared.showFilePane)("inbox:" + displayName, fromHistory, {
      inboxFile: { url, name: displayName, kind, size: cur.size, mime, duration: Number(duration) || 0, poster, transcript },
      source,
    });
    const openBrowserTitle = globalThis.DuomuI18n?.t("reader.openInBrowser") ?? "在浏览器中打开";
    const renderInboxMedia = (cat, ct, blob) => {
      const media = cat === "video" || ct.startsWith("video/") ? "video"
        : cat === "audio" || ct.startsWith("audio/") ? "audio"
        : cat === "pdf" || ct === "application/pdf" ? "pdf" : "";
      if (!media) return false;
      const src = blob
        ? (fileUrl = URL.createObjectURL(media === "pdf" ? new Blob([blob], { type: "application/pdf" }) : blob))
        : inlineURL;
      syncFileBar("fv", { langLabel: media.toUpperCase(), downloadable: true, wideHref: inlineURL, wideTitle: openBrowserTitle, wideKey: "reader.openInBrowser" });
      if (media === "video") renderVideoFile(body, src, { name: displayName, poster, ...(blob ? { fallbackURL: inlineURL } : {}) });
      else if (media === "audio") renderAudioFile(body, src, { name: displayName, duration, transcript });
      else renderPDFFile(body, src, { name: displayName, openURL: inlineURL });
      return true;
    };
    const ctl = fileAbort = new AbortController();
    const isStructuredCandidate = kind === "file" && shared.STRUCTURED_EXT.test(displayName);
    let res;
    try {
      if (isStructuredCandidate) {
        const sRes = await fetch(inboxMediaURLWith(url, "structured=1"), { credentials: "same-origin", signal: ctl.signal });
        if (seq !== fileSeq) return;
        const sSize = Number(sRes.headers.get("X-File-Size")) || cur.size;
        if (sSize > 0) { cur.size = sSize; updatePath(sSize); }
        if (sRes.ok && sRes.headers.get("Content-Type")?.startsWith("application/json")) {
          const data = await sRes.json();
          if (seq !== fileSeq) return;
          syncFileBar("fv", { langLabel: (data.format || "").toUpperCase(), downloadable: true });
          renderStructuredFile(body, data, { name: displayName });
          return;
        }
        if (sRes.status === 413) {
          let errObj = {};
          try { errObj = await sRes.json(); } catch {}
          if (seq !== fileSeq) return;
          syncFileBar("fv", { downloadable: true });
          body.innerHTML = `<p class="fv-note">${(0, shared.esc)(errObj.error || (globalThis.DuomuI18n?.t("reader.structuredTooLarge", { canDl: globalThis.DuomuI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）" }) ?? "文件超过 20 MB，暂不支持在线结构化预览（可点右上角下载原件）。"))}</p>`;
          return;
        }
        if (sRes.status === 403 || sRes.status === 410 || sRes.status === 503) {
          const msg = (await sRes.text().catch(() => "")).trim();
          if (seq !== fileSeq) return;
          syncFileBar("fv", { downloadable: sRes.status === 503 });
          body.innerHTML = `<p class="fv-note">${(0, shared.esc)(msg || inboxStatusMessage(sRes.status))}</p>`;
          return;
        }
        if (sRes.status === 415 && !/\.(csv|tsv)$/i.test(displayName)) {
          let errObj = {};
          try { errObj = await sRes.json(); } catch {}
          if (seq !== fileSeq) return;
          syncFileBar("fv", { downloadable: true });
          body.innerHTML = `<p class="fv-note">${(0, shared.esc)(errObj.error || (globalThis.DuomuI18n?.t("reader.notText", { tooBig: "", canDl: globalThis.DuomuI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）" }) ?? "这个文件没法在这里预览（可点右上角下载原件）。"))}</p>`;
          return;
        }
      }
      // HEAD preflight validates access, populates the hub disk cache once, and
      // avoids downloading unpreviewable binaries (or 100 MB media) into JS RAM.
      const head = await fetch(inlineURL, { method: "HEAD", credentials: "same-origin", signal: ctl.signal });
      if (seq !== fileSeq) return;
      if (!head.ok) {
        const canDownload = head.status !== 403 && head.status !== 410 && head.status !== 413;
        syncFileBar("fv", { downloadable: canDownload });
        body.innerHTML = `<p class="fv-note">${(0, shared.esc)(inboxStatusMessage(head.status))}</p>`;
        return;
      }
      const hSize = Number(head.headers.get("X-File-Size")) || cur.size;
      if (hSize > 0) { cur.size = hSize; updatePath(hSize); }
      const hCat = head.headers.get("X-File-Kind") || "";
      const hCT = (head.headers.get("Content-Type") || "").split(";")[0].trim().toLowerCase();
      if (renderInboxMedia(hCat, hCT, null)) return;
      if (hCat === "binary") {
        showInboxNotTextNotice(body);
        return;
      }
      res = await fetch(inlineURL, { credentials: "same-origin", signal: ctl.signal });
    } catch (err) {
      if (seq !== fileSeq || ctl.signal.aborted) return;
      syncFileBar("fv", { downloadable: true });
      body.innerHTML = `<p class="fv-note">${(0, shared.esc)(err.message || (globalThis.DuomuI18n?.t("reader.cantOpen") ?? "打不开这个文件"))}</p>`;
      return;
    } finally {
      if (fileAbort === ctl) fileAbort = null;
    }
    if (seq !== fileSeq) return;
    if (!res.ok) {
      const msg = (await res.text().catch(() => "")).trim();
      if (seq !== fileSeq) return;
      const canDownload = res.status !== 403 && res.status !== 410 && res.status !== 413;
      syncFileBar("fv", { downloadable: canDownload });
      body.innerHTML = `<p class="fv-note">${(0, shared.esc)(msg || (globalThis.DuomuI18n?.t("reader.cantOpen") ?? "打不开这个文件"))}</p>`;
      return;
    }
    const blob = await res.blob();
    if (seq !== fileSeq) return;
    cur.blob = blob;
    const actualSize = Number(res.headers.get("X-File-Size")) || blob.size || cur.size;
    cur.size = actualSize;
    updatePath(actualSize);
    const category = res.headers.get("X-File-Kind") || "";
    const ct = (res.headers.get("Content-Type") || blob.type || "").split(";")[0].trim().toLowerCase();
    if (renderInboxMedia(category, ct, blob)) return;
    if (category === "image" || ct.startsWith("image/")) {
      fileUrl = URL.createObjectURL(blob);
      syncFileBar("fv", { downloadable: true, wideHref: inlineURL, wideTitle: openBrowserTitle, wideKey: "reader.openInBrowser" });
      (0, shared.showFileImage)(fileUrl, displayName, ct === "image/svg+xml");
      return;
    }
    if (category === "html") {
      const text = await blob.text();
      if (seq !== fileSeq) return;
      cur.rawText = text;
      syncFileBar("fv", { langLabel: "HTML", downloadable: true, copyable: true, copyTitle: globalThis.DuomuI18n?.t("reader.copyAll") ?? "复制全文", copyKey: "reader.copyAll" });
      renderHTMLFile(body, text, cur);
      return;
    }
    if (category === "text") {
      const text = await blob.text();
      if (seq !== fileSeq) return;
      cur.rawText = text;
      if (shared.MD_EXT.test(displayName)) {
        syncFileBar("fv", { langLabel: "Markdown", copyable: true, copyTitle: globalThis.DuomuI18n?.t("reader.copyMd") ?? "复制 Markdown 源码", copyKey: "reader.copyMd", downloadable: true });
        body.innerHTML = `<div class="msg assistant fv-md" id="fv-code-src">${(0, shared.md)(text, { rich: true, copyCode: true })}</div>`;
      } else {
        const lang = renderCodeBody(body, displayName, text, "", "fv-code-src", false);
        syncFileBar("fv", { langLabel: lang ? lang.label : "", copyable: true, copyTitle: globalThis.DuomuI18n?.t("reader.copyAll") ?? "复制全文", copyKey: "reader.copyAll", downloadable: true, wrapable: true });
      }
      body.scrollTop = 0;
      body.scrollLeft = 0;
      return;
    }
    showInboxNotTextNotice(body);
  }

  async function openDeliveryPR(task, pr, fromHistory = false) {
    const { body, seq } = beginFileRead();
    fvCur = null;
    body.classList.remove("is-code");
    syncFileBar("fv", {});
    (0, shared.$)("#fv-name").textContent = pr?.title || "GitHub PR";
    (0, shared.$)("#fv-path").textContent = "";
    body.innerHTML = `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.loading") ?? "读取中…"}</p>`;
    (0, shared.showFilePane)(task, fromHistory, { deliveryTask: task });
    try {
      pr ||= (await (0, shared.api)(shared.taskDelivery.endpoint(task), { hub: false })).pr;
      if (seq !== fileSeq) return;
      if (!pr) throw new Error(globalThis.DuomuI18n?.t("reader.prCantRead") ?? "暂时无法读取此 PR");
      (0, shared.$)("#fv-name").textContent = pr.title || "GitHub PR";
      (0, shared.$)("#fv-path").textContent = `${pr.repository} #${pr.number}`;
      syncFileBar("fv", { langLabel: "PR", wideHref: pr.url, wideTitle: globalThis.DuomuI18n?.t("reader.openOnGitHub") ?? "在 GitHub 上打开", wideKey: "reader.openOnGitHub" });
      if (pr.status === "unavailable") {
        body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.prUnavailable") ?? "暂时无法读取此 PR。可在 GitHub 上打开，或返回交付重新绑定。"}</p>`;
        return;
      }
      renderHTMLFile(body, duomuTaskDelivery.prHTML(pr, shared.esc, document.documentElement.dataset.theme === "dark"), {});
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
    (0, shared.$)("#fv-name").textContent = change?.title || (globalThis.DuomuI18n?.t("reader.codeChanges") ?? "代码改动");
    (0, shared.$)("#fv-path").textContent = "";
    body.innerHTML = `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.loading") ?? "读取中…"}</p>`;
    (0, shared.showFilePane)(task, fromHistory, { deliveryTask: task, deliveryDiff: true, inPane: true });
    try {
      const { change: actual, patch, truncated } = await (0, shared.api)(duomuTaskDelivery.diffEndpoint(task), { hub: false });
      if (seq !== fileSeq) return;
      (0, shared.$)("#fv-name").textContent = actual.title || (globalThis.DuomuI18n?.t("reader.codeChanges") ?? "代码改动");
      (0, shared.$)("#fv-path").textContent = `${actual.base.slice(0, 7)} → ${actual.head.slice(0, 7)}`;
      syncFileBar("fv", { langLabel: "Diff", copyable: !!patch, copyTitle: globalThis.DuomuI18n?.t("reader.copyDiff") ?? "复制改动", copyKey: "reader.copyDiff", wrapable: true });
      if (!patch) {
        body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.noDiffChanges") ?? "当前提交范围没有文件改动。"}</p>`;
        return;
      }
      body.classList.add("is-code");
      const lines = patch.split("\n").map((line) => {
        const role = line.startsWith("@@") || /^(diff |index |--- |\+\+\+ )/.test(line) ? "meta" :
          line.startsWith("+") ? "add" : line.startsWith("-") ? "remove" : "";
        return role ? `<span class="fv-diff-${role}">${(0, shared.esc)(line)}</span>` : (0, shared.esc)(line);
      });
      body.innerHTML = `<pre class="fv-pre fv-large" id="fv-code-src">${lines.join("\n")}</pre>` +
        (truncated ? `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.diffTruncated") ?? "改动较长，仅显示前 1 MB。"}</p>` : "");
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
    const mapped = markLocatedRange(body, lineNo, endNo);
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
  function markLocatedRange(body, a, b) {
    const lineNo = Number(a) || 0, endNo = Number(b) || lineNo;
    if (!body || lineNo <= 0 || typeof body.querySelectorAll !== "function") return null;
    const codeRows = [...body.querySelectorAll(".fv-code .fv-line[data-source-line]")];
    const inCode = codeRows.some((el) => +el.dataset.sourceLine === lineNo);
    if (inCode) {
      codeRows.filter((el) => {
        const n = +el.dataset.sourceLine;
        return n >= lineNo && n <= endNo;
      }).forEach((el) => el.setAttribute("data-located-line", ""));
      return codeRows.find((el) => +el.dataset.sourceLine === lineNo) || null;
    }
    const nodes = [...body.querySelectorAll("[data-source-line]")];
    nodes.filter((el) => +el.dataset.sourceLine <= endNo &&
      +(el.dataset.sourceEnd || el.dataset.sourceLine) >= lineNo).forEach((el) => el.setAttribute("data-located-line", ""));
    return nodes.find((el) => +(el.dataset.sourceEnd || el.dataset.sourceLine) >= lineNo) || null;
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
    const t = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? zh;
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
      ${variant === "updated" ? `<button type="button" class="open-current" data-tab-url="${(0, shared.esc)(wideFileHash(path, machine, null, machine !== undefined))}">${duomuIcons.svg("external-link")}${(0, shared.esc)(t("cite.openCurrent", "打开当前文件"))}</button>` : ""}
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
    const { body, seq } = beginFileRead();
    fvCur = null;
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
    body.innerHTML = `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.loading") ?? "读取中…"}</p>`;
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
        reader: true, cacheReader: !cite, structured: !cite && !line, searchOffline: !fixed, signal: ctl.signal });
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
      (0, shared.openFileDirectory)(path, initMachine ?? "", directoryRoot, fromHistory);
      return;
    }
    if (!f) {
      if (cite) {
        renderCiteStale(path, initMachine, cite, offline ? "offline" : "lost");
        return;
      }
      syncFileBar("fv", {}); body.innerHTML = `<p class="fv-note">${tries.length > 1 ? (globalThis.DuomuI18n?.t("reader.notFoundMulti") ?? "在各台电脑上都没找到这个文件。") : (globalThis.DuomuI18n?.t("reader.notFoundSingle") ?? "在这台电脑上都没找到这个文件。")}</p>`; return;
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
    } else (0, shared.$)("#fv-path").textContent = (f.cached ? (globalThis.DuomuI18n?.t("reader.cachedPrefix") ?? "缓存内容 · ") : "") + where + f.path + (f.size == null ? "" : " · " + (0, shared.fmtSize)(f.size));
    if (fileUrl) URL.revokeObjectURL(fileUrl), fileUrl = "";
    const canDl = f.size == null || f.size <= FILE_DL_MAX;
    const wHref = (0, shared.feedbackFileLink)(path, f.machine || "", sameMachine);
    fvCur = { reqPath: path, path: f.path, machine: f.machine || "", kind: f.kind, size: f.size, blob: f.blob, rawText: "", truncated: false, sameMachine };
    if (cite && (f.oversized || (isHTML && !line) || f.oversizedStructured || f.oversizedMedia || (f.kind !== "text" && !(line && f.kind === "html")))) {
      renderCiteStale(path, fvCur.machine, cite, "generic");
      return;
    }
    if (f.oversized) {
      syncFileBar("fv", { langLabel: "HTML", downloadable: canDl });
      body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.htmlTooLarge") ?? "HTML 文件超过 20 MB，无法预览。"}</p>`;
      return;
    }
    if (isHTML && !line) {
      const cur = fvCur, { text, version } = await (0, shared.readQuoteFile)(f);
      if (seq !== fileSeq) return;
      (0, shared.initQuoteFile)(cur, f, body, text, version, "fv");
      syncFileBar("fv", { langLabel: "HTML", downloadable: canDl, wideHref: wHref, wideTitle: globalThis.DuomuI18n?.t("reader.openInBrowser") ?? "在浏览器中打开", wideKey: "reader.openInBrowser" });
      renderHTMLFile(body, text, cur, f.previewURL);
      (0, shared.drawFeedback)();
      return;
    }
    if (f.kind === "image") {
      syncFileBar("fv", { downloadable: canDl, wideHref: wHref });
      fileUrl = URL.createObjectURL(new Blob([f.blob], { type: (0, shared.imgMime)(path) }));
      (0, shared.showFileImage)(fileUrl, baseFileName(path), (0, shared.imgMime)(path) === "image/svg+xml");
      return;
    }
    if (f.kind === "structured") {
      syncFileBar("fv", { langLabel: (f.structured?.format || "").toUpperCase(), downloadable: canDl, wideHref: wHref });
      renderStructuredFile(body, f.structured, { name: baseFileName(path) });
      return;
    }
    if (f.kind === "video" || f.kind === "audio" || f.kind === "pdf") {
      const openBrowserTitle = globalThis.DuomuI18n?.t("reader.openInBrowser") ?? "在浏览器中打开";
      const src = f.mediaURL ? f.mediaURL : (fileUrl = URL.createObjectURL(
        f.kind === "pdf" ? new Blob([f.blob], { type: "application/pdf" }) : f.blob,
      ));
      const langLabel = f.kind === "video" ? "VIDEO" : f.kind === "audio" ? "AUDIO" : "PDF";
      syncFileBar("fv", { langLabel, downloadable: canDl, wideHref: f.mediaURL || "", wideTitle: openBrowserTitle, wideKey: "reader.openInBrowser" });
      if (f.kind === "video") renderVideoFile(body, src, { name: baseFileName(path), fallbackURL: f.mediaURL || "" });
      else if (f.kind === "audio") renderAudioFile(body, src, { name: baseFileName(path) });
      else renderPDFFile(body, src, { name: baseFileName(path), openURL: f.mediaURL || "" });
      return;
    }
    if (f.oversizedStructured) {
      syncFileBar("fv", { downloadable: canDl });
      const canDlPart = canDl ? (globalThis.DuomuI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）") : "";
      body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.structuredTooLarge", { canDl: canDlPart }) ?? `文件超过 20 MB，暂不支持在线结构化预览${canDlPart}。`}</p>`;
      return;
    }
    if (f.oversizedMedia) {
      syncFileBar("fv", { downloadable: canDl });
      const canDlPart = canDl ? (globalThis.DuomuI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）") : "";
      body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.mediaTooLarge", { canDl: canDlPart }) ?? `媒体文件超过当前预览大小上限${canDlPart}。`}</p>`;
      return;
    }
    if (f.kind !== "text" && !(line && f.kind === "html")) {
      syncFileBar("fv", { downloadable: canDl });
      const tooBig = f.size > 20 << 20 ? (globalThis.DuomuI18n?.t("reader.tooBigPart") ?? "，也太大了") : "";
      const canDlPart = canDl ? (globalThis.DuomuI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）") : "";
      body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.notText", { tooBig, canDl: canDlPart }) ?? `这个文件不是文本${tooBig}，没法在这里预览${canDlPart}。`}</p>`;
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
    fvCur.canDl = canDl;
    fvCur.isMarkdown = shared.MD_EXT.test(path);
    const outOfRange = !!cite && truncated && cite.a > 0 && cite.a > text.replace(/\r\n/g, "\n").split("\n").length;
    const cut = truncated ? `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.previewTruncated", { size: (0, shared.fmtSize)(f.size) }) ?? `文件有 ${(0, shared.fmtSize)(f.size)}，这里只预览前 1 MB（点右上角下载可获取完整原件）。`}</p>` : "";
    const allRows = line > 0 || !!cite || scrollTop > 0;
    if (fvCur.isMarkdown) {
      fvCur.langLabel = "Markdown";
      syncFileBar("fv", { langLabel: "Markdown", copyable: true, copyTitle: globalThis.DuomuI18n?.t("reader.copyMd") ?? "复制 Markdown 源码", copyKey: "reader.copyMd", downloadable: canDl, wideHref: wHref });
      shared.drawDocument(body, (html) => `<div class="msg assistant fv-md" id="fv-code-src">${html}</div>${cut}`, renderFileMarkdown(text, cur), "fv-code-src",
        { allRows, onFull: () => rebindQuotes(cur, "fv") });
    } else {
      const lang = renderCodeBody(body, path, text, cut, "fv-code-src", false, { allRows, onFull: () => rebindQuotes(cur, "fv") });
      fvCur.langLabel = lang ? lang.label : "";
      syncFileBar("fv", { langLabel: fvCur.langLabel, copyable: true, copyTitle: globalThis.DuomuI18n?.t("reader.copyAll") ?? "复制全文", copyKey: "reader.copyAll", downloadable: canDl, wideHref: wHref, wrapable: true });
    }
    (0, shared.bindQuoteRoot)(cur, "fv");
    body.scrollLeft = 0;
    if (cite && cite.a && outOfRange) {
      // The notice sits above the preview so it is visible without scrolling
      // past a long truncated body; the quoted rows cannot be marked anyway.
      body.scrollTop = scrollTop ?? 0;
      body.insertAdjacentHTML("afterbegin", `<p class="fv-note cite-out-of-range">${(0, shared.esc)(globalThis.DuomuI18n?.t("cite.outOfRange") ?? "引用位置不在预览范围内")}</p>`);
    } else if (cite && cite.a) {
      // Marking always runs, even when a saved scroll position drives the scroll.
      locateFileRange(body, cite.a, cite.b);
      if (scrollTop !== undefined) body.scrollTop = scrollTop;
    } else {
      fvCur.locatedLine = Number(line) || 0;
      if (line) locateFileLine(body, line);
      if (scrollTop !== undefined) body.scrollTop = scrollTop;
      else if (!line) body.scrollTop = 0;
    }
    if (!f.cached && !cite) probeFileDiff("fv", cur, seq);
  }

  (0, shared.$)("#fv-wrap")?.addEventListener("click", toggleWrap);
  (0, shared.$)("#rv-wrap")?.addEventListener("click", toggleWrap);
  (0, shared.$)("#fv-diff")?.addEventListener("click", () => toggleFileDiff("fv"));
  (0, shared.$)("#rv-diff")?.addEventListener("click", () => toggleFileDiff("rv"));
  for (const prefix of ["fv", "rv"]) {
    (0, shared.$)("#" + prefix + "-body")?.addEventListener?.("click", (e) => {
      const back = e.target?.closest?.("[data-fv-diff-back]");
      if (!back) return;
      const cur = prefix === "rv" ? rvCur : fvCur;
      if (!cur?.diffOn) return;
      cur.diffOn = false;
      applyFileDiffMode(prefix, cur, { trackScroll: true });
      const btn = (0, shared.$)("#" + prefix + "-diff");
      if (btn && !btn.hidden) btn.focus?.({ preventScroll: true });
    });
  }
  globalThis.DuomuI18n?.onChange?.(refreshFileDiffI18n);
  syncWrapToggle();
});
