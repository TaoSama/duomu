// Worker turn controls use recorded tool results, so historical files and
// failures can be explored without touching the worktree.
(() => {
  "use strict";

  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const esc = (value) => window.duomuMarkdown.esc(value ?? "");
  const icon = (name, css = "") => window.duomuIcons.svg(name, css);
  const arrow = () => icon("chevron-right", "worker-turn-chevron");
  const initialFiles = 5;

  const pending = (m) => m.tool_running || (!m.tool_done && !m.error && !m.output);

  const RETRY_WORKER_RE = /^\[collie\] 继续 \([^()\s]+\)：你上一轮被模型 API 的错误打断了（不是任务本身的问题），接着做没做完的事。$/i;
  const RETRY_ROUTER_RE = /^\[collie\] your last turn stopped on an API error\. carry on with what you were doing; the events you had are still yours to handle\.?$/i;
  const RETRY_WATCHDOG_RE = /^\[collie\] your last turn stopped: nothing on your screen changed for \d+ min, so (?:duomu|collie) interrupted it\. carry on with what you were doing; the events you had are still yours to handle\.(?: a command that hangs is a job for a worker: hand it over\.?)?$/i;
  function retryKind(m) {
    if (!m || (m.kind !== "retry" && m.kind !== "user")) return "";
    const text = String(m.text || "").replace(/\s+/g, " ").trim();
    if (m.kind === "retry") return RETRY_WATCHDOG_RE.test(text) ? "watchdog" : "model";
    if (!/^\[collie\]/i.test(text)) return "";
    if (RETRY_WATCHDOG_RE.test(text)) return "watchdog";
    if (RETRY_WORKER_RE.test(text) || RETRY_ROUTER_RE.test(text)) return "model";
    return "";
  }
  function isRealUserTurn(m) {
    return !!m && m.kind === "user" && !retryKind(m);
  }
  function isTurnBoundary(m) {
    return isRealUserTurn(m) || m?.kind === "compaction" || m?.kind === "retry";
  }

  function collect(msgs, start, end) {
    const files = new Map(), failures = [];
    let steps = 0, current;
    const retry = new Map();
    for (let i = start; i < end; i++) {
      const m = msgs[i];
      if (m.kind !== "tool") continue;
      steps++;
      if (pending(m)) current = i;
      const key = m.input && JSON.stringify([m.name, m.input]);
      if (m.error) {
        const failure = { index: i, message: m };
        failures.push(failure);
        if (key) retry.set(key, failure);
      } else if (key && !pending(m) && retry.has(key)) {
        retry.get(key).recovered = true;
        retry.delete(key);
      }
      for (const change of m.tool_files || []) {
        let file = files.get(change.path);
        if (!file) {
          file = { path: change.path, added: 0, removed: 0, parts: [] };
          files.set(file.path, file);
        }
        file.added += change.added;
        file.removed += change.removed;
        file.unknown ||= change.unknown;
        file.parts.push({ ...change, step: m.tool_step || steps, name: m.name });
      }
    }
    return { files: [...files.values()], steps, failures, current, end };
  }

  function plan(msgs, status) {
    const turns = new Map(), receipts = new Map();
    let start = 0;
    const sending = msgs.findIndex((m) => m.kind === "user" && m.sending);
    const limit = sending < 0 ? msgs.length : sending;
    const working = status === "working";
    const waiting = status === "waiting" || status === "blocked";
    const active = working || waiting || status === "compacting" || status === "starting";
    const finish = (i, held = false) => {
      const m = msgs[i], ask = m.kind === "ask";
      const end = m.kind === "assistant" || ask ? i : i + 1;
      const foldEnd = ask && i > start && msgs[i - 1].kind === "assistant" ? i - 1 : end;
      if (foldEnd < start) return;
      const turn = collect(msgs, start, foldEnd);
      if (foldEnd > start) turns.set(start, { ...turn, active: held, ms: m.turn_ms });
      // A visible user message or preceding turn marker brings the whole turn into view.
      const summary = start === 0 ? m.turn_files : null;
      const files = summary?.files || turn.files;
      if (files.length && (!held || m.turn_done || m.turn_ms)) {
        receipts.set(ask && foldEnd < i ? i - 1 : i, { files, partial: summary?.partial });
      }
    };
    for (let i = 0; i < limit; i++) {
      const m = msgs[i];
      if (isTurnBoundary(m)) {
        if (i > start) finish(i - 1);
        start = i + 1;
        continue;
      }
      if (m.kind === "ask") {
        const held = m.name !== "recap" && !m.output && waiting && !msgs.slice(i + 1, limit).some(isRealUserTurn);
        finish(i, held);
      } else if (m.turn_ms || m.turn_done) {
        finish(i);
      } else {
        continue;
      }
      start = i + 1;
    }
    if (start < limit) {
      const turn = collect(msgs, start, limit);
      if (active && turn.steps) {
        turns.set(start, { ...turn, active: true, running: working });
      } else if (!active && (status === "done" || msgs[limit - 1].kind === "assistant")) {
        finish(limit - 1);
      }
    }
    return { turns, receipts };
  }

  function counts({ added, removed, unknown }) {
    const title = unknown ? ` data-unknown="1" title="${esc(tx("wt.unknownLinesTitle", "含行数未完整记录的编辑"))}"` : "";
    return `<span class="worker-turn-counts"${title}><span>+${added}</span><span>−${removed}</span>${unknown ? `<span data-unknown-mark aria-label="${esc(tx("wt.unknownLinesAria", "部分行数未知"))}">…</span>` : ""}</span>`;
  }

  function failureRows(turn) {
    return turn.failures.map(({ index, message: m, recovered }) => {
      const summary = m.tool_failure || m.output?.split("\n", 1)[0] || tx("wt.toolFailedFallback", "工具执行失败");
      return `<button type="button" class="worker-turn-failure" data-turn-failure="${index}">
        ${icon("circle-alert")}<span><strong>${esc(tx("wt.failedSuffix", "{name} 失败", { name: m.name }))}</strong> · ${esc(summary)}${recovered ? tx("wt.recovered", " → 重跑通过") : ""}</span>${arrow()}</button>`;
    });
  }

  function toolLinks(m, index) {
    const files = m.tool_files || [];
    return files.map((f, part) => `<button type="button" class="worker-turn-tool-link" aria-haspopup="dialog" data-turn-tool="${index}" data-turn-file="${part}">
      ${icon("file-text")}${tx("wt.toolDiff", "工具 Diff")}${files.length > 1 ? ` · ${esc(f.path)}` : ""}</button>`).join("");
  }

  function live(m, index, open) {
    const loc = m.loc ? ` data-loc-at="${esc(m.loc.at)}" data-loc-part="${esc(m.loc.part || 0)}"` : "";
    return `<details class="worker-turn-live" data-i="${index}"${loc} ${open ? "open" : ""}>
      <summary><i class="worker-turn-dot"></i><span><strong>${esc(tx("wt.runningTool", "正在运行 {name}", { name: m.name }))}</strong>
      ${m.input ? `<code>${esc(m.input)}</code>` : ""}</span><time data-turn-at="${Number(m.tool_at) || 0}" hidden></time>${arrow()}</summary>
      ${m.output ? `<pre>${esc(m.output)}</pre>` : '<pre data-turn-tail hidden></pre>'}</details>`;
  }

  function receipt(turn, index, open) {
    const total = turn.files.reduce((sum, f) => ({
      added: sum.added + f.added,
      removed: sum.removed + f.removed,
      unknown: sum.unknown || f.unknown,
    }), { added: 0, removed: 0 });
    const rows = turn.files.map((f, i) => {
      const split = f.path.lastIndexOf("/") + 1;
      return `<button type="button" class="worker-turn-file" aria-haspopup="dialog" data-turn-receipt="${index}" data-turn-file="${i}" title="${esc(f.path)}">
        ${icon("file-text")}<span class="worker-turn-path"><strong>${esc(f.path.slice(split))}</strong><small>${esc(f.path.slice(0, split))}</small></span>${counts(f)}${arrow()}</button>`;
    });
    const others = rows.slice(initialFiles);
    const moreId = `worker-turn-more-${index}`;
    return `<section class="worker-turn-receipt" aria-label="${esc(tx("wt.receiptAria", "本轮改动文件"))}">
      <header>${icon("file-text")}<strong>${tx("wt.receiptTitle", "本轮改动")}</strong><span>${tx("wt.fileCount", "{n} 个文件", { n: rows.length })}</span>${counts(total)}</header>
      ${rows.slice(0, initialFiles).join("")}
      ${turn.partial ? `<p class="worker-diff-note">${tx("wt.excerptNote", "本轮改动节选")}</p>` : ""}
      ${others.length ? `<div class="worker-turn-more" data-i="files${index}" data-list-fold-container${open ? ' data-open="1"' : ""}>
        <div class="worker-turn-more-rows" id="${moreId}"${open ? "" : " hidden"}>${others.join("")}</div>
        <button type="button" class="worker-turn-more-toggle" data-turn-files-toggle="files${index}" data-more-count="${others.length}" data-list-fold-toggle aria-expanded="${open ? "true" : "false"}" aria-controls="${moreId}">${arrow()}<span>${esc(open ? tx("common.collapse", "收起") : tx("wt.moreFiles", "其余 {n} 个文件", { n: others.length }))}</span></button>
      </div>` : ""}
      </section>`;
  }

  function diffLines(lines = []) {
    let oldLine, newLine;
    return lines.map((line) => {
      if (line.startsWith("@@")) {
        const hunk = line.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)/);
        oldLine = hunk ? Number(hunk[1]) : undefined;
        newLine = hunk ? Number(hunk[2]) : undefined;
        return `<div class="worker-diff-line hunk"><code>${esc(line)}</code></div>`;
      }
      const kind = line[0];
      const no = kind === "-" ? oldLine : newLine;
      if (oldLine !== undefined && kind !== "+" && kind !== "\\") oldLine++;
      if (newLine !== undefined && kind !== "-" && kind !== "\\") newLine++;
      const css = kind === "+" ? " add" : kind === "-" ? " del" : "";
      const hasNo = kind !== "\\" && no !== undefined;
      const lineAttr = hasNo ? ` data-line-no="${no}"` : "";
      return `<div class="worker-diff-line${css}"${lineAttr}><span aria-hidden="true">${hasNo ? no : ""}</span><code>${esc(line)}</code></div>`;
    }).join("");
  }

  function renderFileCode(file) {
    const parts = file.parts?.length ? file.parts : [file];
    return parts.map((part) => `
      ${parts.length > 1 ? `<div class="worker-diff-part" data-part-name="${esc(part.name)}" data-part-step="${esc(part.step)}">${esc(tx("wt.stepPart", "{name} · 步骤 {step}", { name: part.name, step: part.step }))}</div>` : ""}
      ${part.lines?.length ? diffLines(part.lines) : `<div class="worker-diff-note" data-diff-note="no-patch">${esc(tx("wt.noPatch", "没有记录可显示的补丁片段"))}</div>`}
      ${part.partial ? `<div class="worker-diff-note" data-diff-note="patch-excerpt">${esc(tx("wt.patchExcerpt", "补丁节选，后续行已省略"))}</div>` : ""}`).join("");
  }

  function renderFileCodeRegion(file) {
    const path = String(file.path || "");
    return `<div class="worker-diff-code" tabindex="0" role="region" aria-label="${esc(tx("wt.codeRegionAria", "代码变更片段"))}" data-diff-path="${esc(path)}">${renderFileCode(file)}</div>`;
  }

  function dialogHTML(files, index, tool, opts = {}) {
    const list = Array.isArray(files) ? files.filter(Boolean) : [];
    if (!list.length) return "";
    const initial = list[index] ? index : 0;
    const openFiles = opts?.openFiles && typeof opts.openFiles[Symbol.iterator] === "function"
      ? new Set(opts.openFiles)
      : new Set([initial]);
    const total = list.reduce((sum, f) => ({
      added: sum.added + (Number(f.added) || 0),
      removed: sum.removed + (Number(f.removed) || 0),
      unknown: sum.unknown || !!f.unknown,
    }), { added: 0, removed: 0, unknown: false });
    const allOpen = openFiles.size >= list.length;
    const toggleLabel = allOpen ? tx("wt.collapseAll", "全部收起") : tx("wt.expandAll", "全部展开");
    const closeLabel = tx("wt.closeDiff", "关闭 Diff");
    const rows = list.map((f, i) => {
      const isOpen = openFiles.has(i);
      const path = String(f.path || "");
      const split = path.lastIndexOf("/") + 1;
      return `<section class="worker-diff-file" role="listitem" data-diff-file-index="${i}"${isOpen ? ' data-open="1"' : ""}>
        <button type="button" class="worker-diff-file-head" data-diff-toggle="${i}" aria-expanded="${isOpen}" title="${esc(path)}">
          ${icon("chevron-right", "worker-diff-chev")}
          <span class="worker-turn-path"><strong>${esc(path.slice(split))}</strong><small>${esc(path.slice(0, split))}</small></span>
          ${counts(f)}
        </button>
        <div class="worker-diff-file-body"${isOpen ? "" : " hidden"}>
          ${isOpen ? renderFileCodeRegion(f) : ""}
        </div>
      </section>`;
    }).join("");
    return `<header class="worker-diff-title">
      ${icon("file-text")}
      <strong id="worker-diff-title">${esc(tool ? tx("wt.toolDiff", "工具 Diff") : tx("wt.turnFileDiff", "本轮文件 Diff"))}</strong>
      <span class="worker-diff-summary-pill">
        ${counts(total)}
        <span class="worker-diff-sep" aria-hidden="true">·</span>
        <span data-diff-file-count>${esc(tx("wt.fileCount", "{n} 个文件", { n: list.length }))}</span>
      </span>
      ${list.length > 1 ? `<button type="button" class="worker-diff-toggle-all" data-diff-action="toggle-all">${esc(toggleLabel)}</button>` : ""}
      <button type="button" class="worker-diff-button" aria-label="${esc(closeLabel)}" title="${esc(closeLabel)}" data-diff-action="close">${icon("x")}</button>
    </header>
    <div class="worker-diff-accordion" role="list" aria-label="${esc(tx("wt.filesListAria", "改动文件列表"))}">${rows}</div>
    <footer class="worker-diff-foot">
      <p class="worker-diff-note">${esc(tx("wt.fromTurnLog", "来自本轮工具记录"))}${total.unknown ? esc(tx("wt.unknownSuffix", " · 部分变更行数未知")) : ""}</p>
      <div class="worker-diff-qbar">
        <button type="button" class="worker-diff-qbtn" data-diff-action="quote-snippet">${icon("quote")}<span>${esc(tx("wt.quoteToInput", "引用到输入框"))}</span></button>
      </div>
    </footer>`;
  }

  function sliceCodeRange(range, codeNode) {
    if (!codeNode) return "";
    if (typeof document !== "undefined" && typeof document.createRange === "function" && typeof codeNode.nodeType === "number") {
      try {
        const clip = document.createRange();
        clip.selectNodeContents(codeNode);
        if (clip.comparePoint(range.endContainer, range.endOffset) < 0) return "";
        if (clip.comparePoint(range.startContainer, range.startOffset) > 0) return "";
        if (clip.comparePoint(range.startContainer, range.startOffset) === 0) {
          clip.setStart(range.startContainer, range.startOffset);
        }
        if (clip.comparePoint(range.endContainer, range.endOffset) === 0) {
          clip.setEnd(range.endContainer, range.endOffset);
        }
        return clip.toString();
      } catch {
        return "";
      }
    }
    const full = codeNode.textContent || "";
    if (!full) return "";
    const textNode = codeNode.firstChild || codeNode;
    const start = (range.startContainer === textNode || range.startContainer === codeNode) && Number.isInteger(range.startOffset)
      ? range.startOffset : 0;
    const end = (range.endContainer === textNode || range.endContainer === codeNode) && Number.isInteger(range.endOffset)
      ? range.endOffset : full.length;
    if (end <= start) return "";
    return full.slice(Math.max(0, start), Math.min(full.length, end));
  }

  function isCodeBlockVisible(codeEl) {
    if (!codeEl || codeEl.hidden) return false;
    const body = codeEl.closest?.(".worker-diff-file-body");
    if (body?.hidden) return false;
    const section = codeEl.closest?.(".worker-diff-file");
    if (section && section.dataset?.open !== "1") return false;
    if (codeEl.closest?.("[hidden]")) return false;
    return true;
  }

  function extractSelectionQuote(dialog, sel) {
    if (!dialog || !sel || sel.isCollapsed || sel.rangeCount <= 0) return null;
    const range = sel.getRangeAt(0);
    let codeBlocks = [];
    if (typeof dialog.querySelectorAll === "function") {
      codeBlocks = [...dialog.querySelectorAll(".worker-diff-code")].filter((el) => {
        if (!isCodeBlockVisible(el)) return false;
        try { return range.intersectsNode(el); } catch { return false; }
      });
    } else {
      const anchor = range.startContainer || sel.anchorNode;
      const anchorEl = anchor?.nodeType === 1 ? anchor : anchor?.parentElement;
      const codeEl = anchorEl?.closest?.(".worker-diff-code");
      if (codeEl && dialog.contains(codeEl) && isCodeBlockVisible(codeEl)) codeBlocks = [codeEl];
    }
    if (!codeBlocks.length) return null;
    const blocks = [];
    for (const codeEl of codeBlocks) {
      const path = codeEl.dataset?.diffPath || "";
      const rows = [...codeEl.querySelectorAll(".worker-diff-line")].filter((row) => {
        try { return range.intersectsNode(row); } catch { return false; }
      });
      const lines = [];
      const nums = [];
      for (const row of rows) {
        if (row.classList?.contains?.("hunk")) continue;
        const text = sliceCodeRange(range, row.querySelector("code"));
        if (!text) continue;
        lines.push(text);
        const n = Number(row.dataset?.lineNo || 0);
        if (n > 0) nums.push(n);
      }
      if (!lines.length) continue;
      const min = nums.length ? Math.min(...nums) : 0;
      const max = nums.length ? Math.max(...nums) : 0;
      const rangeTag = min ? `:${min}${max !== min ? "-" + max : ""}` : "";
      blocks.push({
        path,
        lines,
        formatted: `> ${path}${rangeTag}\n${lines.map((l) => "> " + l).join("\n")}\n`,
      });
    }
    if (!blocks.length) return null;
    if (blocks.length === 1) return blocks[0];
    return {
      path: blocks.map((b) => b.path).join(", "),
      paths: blocks.map((b) => b.path),
      lines: blocks.flatMap((b) => b.lines),
      formatted: blocks.map((b) => b.formatted).join("\n"),
    };
  }

  function extractQuote(dialog, files, openFiles) {
    const list = Array.isArray(files) ? files.filter(Boolean) : [];
    if (!list.length) return null;
    const fromSelection = extractSelectionQuote(dialog, globalThis.getSelection?.());
    if (fromSelection) return fromSelection;
    const openIdx = openFiles && typeof openFiles[Symbol.iterator] === "function"
      ? [...openFiles].filter((i) => Number.isInteger(i) && list[i]).sort((a, b) => a - b)[0]
      : undefined;
    const file = list[openIdx ?? 0] || list[0];
    if (!file) return null;
    const parts = file.parts?.length ? file.parts : [file];
    const sample = [];
    for (const part of parts) {
      for (const line of part.lines || []) {
        if (line.startsWith("@@")) continue;
        sample.push(line);
        if (sample.length >= 3) break;
      }
      if (sample.length >= 3) break;
    }
    const path = String(file.path || "");
    const formatted = sample.length
      ? `> ${path}\n${sample.map((l) => "> " + l).join("\n")}\n`
      : `> ${path}\n`;
    return { path, lines: sample, formatted };
  }

  function defaultQuoteInsert(picked) {
    if (!picked?.formatted || typeof document === "undefined") return false;
    const candidates = ["#input", "#x-input", "#run-input", "#super-input"];
    let input = null;
    for (const sel of candidates) {
      const node = document.querySelector(sel);
      if (!node || node.disabled || node.closest("[hidden]")) continue;
      input = node;
      break;
    }
    if (!input) return false;
    input.value = (input.value ? input.value.replace(/\n*$/, "\n") : "") + picked.formatted;
    input.dispatchEvent(new Event("input", { bubbles: true }));
    input.focus({ preventScroll: true });
    const end = input.value.length;
    try { input.setSelectionRange?.(end, end); } catch {}
    return true;
  }

  function focusablesIn(dialog) {
    return [...dialog.querySelectorAll('button:not([disabled]), [href], input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])')]
      .filter((node) => node.offsetParent !== null || node.getClientRects().length > 0);
  }

  function openDiff(files, index, tool, trigger, opts = {}) {
    const list = Array.isArray(files) ? files.filter(Boolean) : [];
    if (!list.length) return;
    const initial = list[index] ? index : 0;
    const openFiles = new Set([initial]);
    const hasUnknown = list.some((f) => !!f.unknown);
    let quoted = false;
    let pendingSelectionQuote = null;
    const dialog = document.createElement("dialog");
    dialog.className = "worker-diff";
    dialog.setAttribute("aria-labelledby", "worker-diff-title");

    const syncToggleAllLabel = () => {
      const btn = dialog.querySelector('[data-diff-action="toggle-all"]');
      if (!btn) return;
      btn.textContent = openFiles.size >= list.length
        ? tx("wt.collapseAll", "全部收起")
        : tx("wt.expandAll", "全部展开");
    };

    const setFileOpen = (idx, nextOpen) => {
      const section = dialog.querySelector(`[data-diff-file-index="${idx}"]`);
      if (!section) return;
      const head = section.querySelector("[data-diff-toggle]");
      const body = section.querySelector(".worker-diff-file-body");
      if (nextOpen) {
        openFiles.add(idx);
        section.setAttribute("data-open", "1");
        head?.setAttribute("aria-expanded", "true");
        if (body && !body.querySelector(".worker-diff-code")) {
          body.innerHTML = renderFileCodeRegion(list[idx]);
        }
        if (body) body.hidden = false;
      } else {
        openFiles.delete(idx);
        section.removeAttribute("data-open");
        head?.setAttribute("aria-expanded", "false");
        if (body) body.hidden = true;
      }
    };

    // Update localized copy and ARIA labels in place so keyboard focus (including
    // inside a diff code region), scroll position, and active text selection survive.
    const updateLangInPlace = () => {
      const titleEl = dialog.querySelector("#worker-diff-title");
      if (titleEl) titleEl.textContent = tool ? tx("wt.toolDiff", "工具 Diff") : tx("wt.turnFileDiff", "本轮文件 Diff");
      const countEl = dialog.querySelector("[data-diff-file-count]");
      if (countEl) countEl.textContent = tx("wt.fileCount", "{n} 个文件", { n: list.length });
      syncToggleAllLabel();
      const closeBtn = dialog.querySelector('[data-diff-action="close"]');
      if (closeBtn) {
        const closeLabel = tx("wt.closeDiff", "关闭 Diff");
        closeBtn.setAttribute("aria-label", closeLabel);
        closeBtn.setAttribute("title", closeLabel);
      }
      const acc = dialog.querySelector(".worker-diff-accordion");
      if (acc) acc.setAttribute("aria-label", tx("wt.filesListAria", "改动文件列表"));
      const codeAria = tx("wt.codeRegionAria", "代码变更片段");
      dialog.querySelectorAll(".worker-diff-code").forEach((node) => node.setAttribute("aria-label", codeAria));
      dialog.querySelectorAll(".worker-diff-part").forEach((node) => {
        node.textContent = tx("wt.stepPart", "{name} · 步骤 {step}", {
          name: node.dataset.partName || "",
          step: node.dataset.partStep || "",
        });
      });
      dialog.querySelectorAll('[data-diff-note="no-patch"]').forEach((node) => {
        node.textContent = tx("wt.noPatch", "没有记录可显示的补丁片段");
      });
      dialog.querySelectorAll('[data-diff-note="patch-excerpt"]').forEach((node) => {
        node.textContent = tx("wt.patchExcerpt", "补丁节选，后续行已省略");
      });
      const unknownTitle = tx("wt.unknownLinesTitle", "含行数未完整记录的编辑");
      const unknownAria = tx("wt.unknownLinesAria", "部分行数未知");
      dialog.querySelectorAll('.worker-turn-counts[data-unknown="1"]').forEach((node) => {
        node.setAttribute("title", unknownTitle);
        node.querySelector("[data-unknown-mark]")?.setAttribute("aria-label", unknownAria);
      });
      const footNote = dialog.querySelector(".worker-diff-foot .worker-diff-note");
      if (footNote) {
        footNote.textContent = tx("wt.fromTurnLog", "来自本轮工具记录")
          + (hasUnknown ? tx("wt.unknownSuffix", " · 部分变更行数未知") : "");
      }
      const quoteLabel = dialog.querySelector('[data-diff-action="quote-snippet"] > span');
      if (quoteLabel) quoteLabel.textContent = tx("wt.quoteToInput", "引用到输入框");
    };

    const captureSelectionQuote = () => extractSelectionQuote(dialog, globalThis.getSelection?.());

    dialog.addEventListener("pointerdown", (event) => {
      if (event.target.closest?.('button[data-diff-action="quote-snippet"]')) {
        pendingSelectionQuote = captureSelectionQuote();
      } else {
        pendingSelectionQuote = null;
      }
    });

    dialog.addEventListener("mousedown", (event) => {
      // Keep the browser from clearing an active diff text selection before click fires.
      if (event.target.closest?.('button[data-diff-action="quote-snippet"]')) {
        event.preventDefault();
      }
    });

    dialog.addEventListener("keydown", (event) => {
      if (event.key !== "Tab") return;
      const items = focusablesIn(dialog);
      if (!items.length) return;
      const first = items[0], last = items[items.length - 1];
      if (event.shiftKey && (document.activeElement === first || !dialog.contains(document.activeElement))) {
        event.preventDefault();
        last.focus({ preventScroll: true });
      } else if (!event.shiftKey && (document.activeElement === last || !dialog.contains(document.activeElement))) {
        event.preventDefault();
        first.focus({ preventScroll: true });
      }
    });

    dialog.addEventListener("click", (event) => {
      if (event.target === dialog && !inside(dialog, event)) {
        dialog.close();
        return;
      }
      const toggleBtn = event.target.closest("button[data-diff-toggle]");
      if (toggleBtn) {
        pendingSelectionQuote = null;
        const idx = Number(toggleBtn.dataset.diffToggle);
        setFileOpen(idx, !openFiles.has(idx));
        syncToggleAllLabel();
        toggleBtn.focus({ preventScroll: true });
        return;
      }
      const action = event.target.closest("button[data-diff-action]")?.dataset.diffAction;
      if (action === "close") {
        dialog.close();
      } else if (action === "toggle-all") {
        pendingSelectionQuote = null;
        const expand = openFiles.size < list.length;
        list.forEach((_, i) => setFileOpen(i, expand));
        syncToggleAllLabel();
        dialog.querySelector('[data-diff-action="toggle-all"]')?.focus({ preventScroll: true });
      } else if (action === "quote-snippet") {
        const picked = captureSelectionQuote() || pendingSelectionQuote || extractQuote(dialog, list, openFiles);
        pendingSelectionQuote = null;
        if (!picked) return;
        quoted = true;
        globalThis.getSelection?.()?.removeAllRanges?.();
        dialog.close();
        if (typeof opts.onQuote === "function") opts.onQuote(picked);
        else defaultQuoteInsert(picked);
      }
    });

    const unsubLang = globalThis.DuomuI18n?.onChange?.(() => {
      if (!dialog.open) return;
      updateLangInPlace();
    });

    const triggerHost = trigger?.closest?.("#thread, #x-thread") || null;
    const triggerSnap = trigger?.dataset ? {
      turnTool: trigger.dataset.turnTool,
      turnReceipt: trigger.dataset.turnReceipt,
      turnFile: trigger.dataset.turnFile,
      path: String(list[initial]?.path || trigger.getAttribute?.("title") || ""),
    } : null;

    const findFallbackTrigger = () => {
      if (typeof opts.resolveTrigger === "function") {
        const resolved = opts.resolveTrigger();
        if (resolved?.isConnected) return resolved;
      }
      if (!triggerHost?.isConnected || !triggerSnap) return null;
      if (triggerSnap.turnTool !== undefined && triggerSnap.turnFile !== undefined) {
        const exact = triggerHost.querySelector(`button[data-turn-tool="${triggerSnap.turnTool}"][data-turn-file="${triggerSnap.turnFile}"]`);
        if (exact) return exact;
      }
      if (triggerSnap.turnReceipt !== undefined && triggerSnap.turnFile !== undefined) {
        const exact = triggerHost.querySelector(`button[data-turn-receipt="${triggerSnap.turnReceipt}"][data-turn-file="${triggerSnap.turnFile}"]`);
        if (exact) return exact;
      }
      if (triggerSnap.path) {
        const byPath = [...triggerHost.querySelectorAll("button.worker-turn-file, button.worker-turn-tool-link")]
          .find((btn) => btn.getAttribute("title") === triggerSnap.path);
        if (byPath) return byPath;
      }
      if (triggerSnap.turnTool !== undefined) {
        return triggerHost.querySelector(`button[data-turn-tool="${triggerSnap.turnTool}"]`);
      }
      if (triggerSnap.turnReceipt !== undefined) {
        return triggerHost.querySelector(`button[data-turn-receipt="${triggerSnap.turnReceipt}"]`);
      }
      return null;
    };

    dialog.addEventListener("close", () => {
      unsubLang?.();
      dialog.remove();
      if (quoted) return;
      const target = trigger?.isConnected ? trigger : findFallbackTrigger();
      if (target?.isConnected) target.focus({ preventScroll: true });
    }, { once: true });

    dialog.innerHTML = dialogHTML(list, initial, tool, { openFiles });
    document.body.append(dialog);
    dialog.showModal();
    if (initial > 0) {
      dialog.querySelector(`[data-diff-file-index="${initial}"]`)?.scrollIntoView?.({ block: "nearest" });
    }
    dialog.querySelector('[data-diff-action="close"]')?.focus({ preventScroll: true });
  }

  function inside(dialog, { clientX, clientY }) {
    const r = dialog.getBoundingClientRect();
    return clientX >= r.left && clientX <= r.right && clientY >= r.top && clientY <= r.bottom;
  }

  function reveal(el, index) {
    const step = el.querySelector(`details.tool[data-i="${Number(index)}"]`);
    if (!step) return;
    for (let node = step; node && node !== el; node = node.parentElement) {
      if (node.tagName === "DETAILS") node.open = true;
    }
    step.querySelector("summary").focus({ preventScroll: true });
    step.scrollIntoView({ block: "nearest" });
  }

  function tick(clock) {
    const at = Number(clock.dataset.turnAt);
    if (!at) return;
    const elapsed = Math.max(0, Math.floor((Date.now() - at) / 1000));
    const label = [Math.floor(elapsed / 60), elapsed % 60].map((n) => String(n).padStart(2, "0")).join(":");
    if (clock.textContent !== label) clock.textContent = label;
    clock.hidden = false;
  }

  function collapseMore(el) {
    if (!el || typeof el.querySelectorAll !== "function") return;
    for (const wrap of el.querySelectorAll('.worker-turn-more[data-open="1"]')) {
      delete wrap.dataset.open;
      const rowsEl = wrap.querySelector(".worker-turn-more-rows");
      if (rowsEl) rowsEl.hidden = true;
      const btn = wrap.querySelector("[data-turn-files-toggle]");
      if (btn) {
        btn.setAttribute("aria-expanded", "false");
        btn.classList.remove("is-sticky", "is-stuck");
        const label = btn.querySelector("span");
        const moreCount = Number(btn.dataset?.moreCount) || rowsEl?.children?.length || 0;
        if (label) label.textContent = tx("wt.moreFiles", "其余 {n} 个文件", { n: moreCount });
      }
    }
  }

  function bind(el, msgs, receipts, options = {}) {
    el._workerTurn = { msgs, receipts, onQuote: options.onQuote };
    if (el._workerTurnBound) return;
    el._workerTurnBound = true;
    el.addEventListener("click", (event) => {
      const button = event.target.closest("button");
      const d = button?.dataset;
      if (!d) return;
      if (d.turnFilesToggle !== undefined) {
        const wrap = button.closest(".worker-turn-more");
        const rowsEl = wrap?.querySelector(".worker-turn-more-rows");
        if (!wrap || !rowsEl) return;
        const wasOpen = wrap.dataset.open === "1";
        const oldBtnTop = typeof button.getBoundingClientRect === "function" ? button.getBoundingClientRect().top : NaN;
        const nextOpen = !wasOpen;
        if (nextOpen) wrap.dataset.open = "1";
        else delete wrap.dataset.open;
        rowsEl.hidden = !nextOpen;
        button.setAttribute("aria-expanded", String(nextOpen));
        const label = button.querySelector("span");
        const moreCount = Number(d.moreCount) || rowsEl.children.length;
        if (label) {
          label.textContent = nextOpen
            ? tx("common.collapse", "收起")
            : tx("wt.moreFiles", "其余 {n} 个文件", { n: moreCount });
        }
        const scroller = globalThis.duomuListFold?.findScroller(button) || globalThis.duomuListFold?.findScroller(el);
        if (scroller) globalThis.duomuListFold.attach(scroller);
        if (!nextOpen && scroller) {
          globalThis.duomuListFold.alignCollapsedToggle(scroller, button, oldBtnTop, { focus: true });
        }
        return;
      }
      if (d.turnFailure !== undefined) reveal(el, d.turnFailure);
      if (d.turnFile === undefined) return;
      const state = el._workerTurn;
      const fileIndex = Number(d.turnFile);
      const isTool = d.turnTool !== undefined;
      const files = isTool ? state.msgs[Number(d.turnTool)]?.tool_files : state.receipts.get(Number(d.turnReceipt))?.files;
      if (!files) return;
      const path = String(files[fileIndex]?.path || "");
      const resolveTrigger = () => {
        if (!el.isConnected) return null;
        const exact = isTool
          ? el.querySelector(`button[data-turn-tool="${d.turnTool}"][data-turn-file="${d.turnFile}"]`)
          : el.querySelector(`button[data-turn-receipt="${d.turnReceipt}"][data-turn-file="${d.turnFile}"]`);
        if (exact) return exact;
        if (path) {
          const byPath = [...el.querySelectorAll("button.worker-turn-file, button.worker-turn-tool-link")]
            .find((btn) => btn.getAttribute("title") === path);
          if (byPath) return byPath;
        }
        return isTool
          ? el.querySelector(`button[data-turn-tool="${d.turnTool}"]`)
          : el.querySelector(`button[data-turn-receipt="${d.turnReceipt}"]`);
      };
      const openOpts = { resolveTrigger, ...(state.onQuote ? { onQuote: state.onQuote } : {}) };
      openDiff(files, fileIndex, isTool, button, openOpts);
    });
  }

  window.duomuWorkerTurns = { pending, retryKind, isRealUserTurn, isTurnBoundary, plan, receipt, failureRows, toolLinks, live, tick, collapseMore, bind, diffLines, dialogHTML, extractQuote, openDiff, reveal };
})();
