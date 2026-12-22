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
    const title = unknown ? ` title="${esc(tx("wt.unknownLinesTitle", "含行数未完整记录的编辑"))}"` : "";
    return `<span class="worker-turn-counts"${title}><span>+${added}</span><span>−${removed}</span>${unknown ? `<span aria-label="${esc(tx("wt.unknownLinesAria", "部分行数未知"))}">…</span>` : ""}</span>`;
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
    return `<section class="worker-turn-receipt" aria-label="${esc(tx("wt.receiptAria", "本轮改动文件"))}">
      <header>${icon("file-text")}<strong>${tx("wt.receiptTitle", "本轮改动")}</strong><span>${tx("wt.fileCount", "{n} 个文件", { n: rows.length })}</span>${counts(total)}</header>
      ${rows.slice(0, initialFiles).join("")}
      ${turn.partial ? `<p class="worker-diff-note">${tx("wt.excerptNote", "本轮改动节选")}</p>` : ""}
      ${others.length ? `<details class="worker-turn-more" data-i="files${index}" ${open ? "open" : ""}><summary>${arrow()}${tx("wt.moreFiles", "其余 {n} 个文件", { n: others.length })}</summary>${others.join("")}</details>` : ""}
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
      const css = kind === "+" ? "add" : kind === "-" ? "del" : "";
      return `<div class="worker-diff-line ${css}"><span aria-hidden="true">${kind === "\\" ? "" : no ?? ""}</span><code>${esc(line)}</code></div>`;
    }).join("");
  }

  function dialogHTML(files, index, tool) {
    const f = files[index];
    const button = (label, glyph, action, disabled = false) =>
      `<button type="button" class="worker-diff-button" aria-label="${label}" title="${label}" data-diff-action="${action}" ${disabled ? "disabled" : ""}>${icon(glyph)}</button>`;
    const parts = f.parts?.length ? f.parts : [f];
    const code = parts.map((part) => `
      ${parts.length > 1 ? `<div class="worker-diff-part">${esc(tx("wt.stepPart", "{name} · 步骤 {step}", { name: part.name, step: part.step }))}</div>` : ""}
      ${part.lines?.length ? diffLines(part.lines) : `<div class="worker-diff-note">${tx("wt.noPatch", "没有记录可显示的补丁片段")}</div>`}
      ${part.partial ? `<div class="worker-diff-note">${tx("wt.patchExcerpt", "补丁节选，后续行已省略")}</div>` : ""}`).join("");
    return `<header class="worker-diff-title">${icon("file-text")}<strong id="worker-diff-title">${tool ? tx("wt.toolDiff", "工具 Diff") : tx("wt.turnFileDiff", "本轮文件 Diff")}</strong>
      ${button(tx("wt.closeDiff", "关闭 Diff"), "x", "close")}</header>
      ${!tool || files.length > 1 ? `<div class="worker-diff-toolbar"><select data-native aria-label="${esc(tx("wt.switchFile", "切换文件"))}">
        ${files.map((file, i) => `<option value="${i}" ${i === index ? "selected" : ""}>${esc(file.path)}</option>`).join("")}</select>
        ${button(tx("wt.prevFile", "上一个文件"), "chevron-left", "previous", index === 0)}${button(tx("wt.nextFile", "下一个文件"), "chevron-right", "next", index === files.length - 1)}</div>` : ""}
      <div class="worker-diff-info"><code>${esc(f.path)}</code>${counts(f)}</div>
      <div class="worker-diff-code" tabindex="0" role="region" aria-label="${esc(tx("wt.codeRegionAria", "代码变更片段"))}">${code}</div>
      <p class="worker-diff-note">${tx("wt.fromTurnLog", "来自本轮工具记录")}${f.unknown ? tx("wt.unknownSuffix", " · 部分变更行数未知") : ""}</p>`;
  }

  function openDiff(files, index, tool, trigger) {
    if (!files?.[index]) return;
    const dialog = document.createElement("dialog");
    dialog.className = "worker-diff";
    dialog.setAttribute("aria-labelledby", "worker-diff-title");
    const render = () => { dialog.innerHTML = dialogHTML(files, index, tool); };
    function select(next, action) {
      if (!files[next]) return;
      index = next;
      render();
      const target = action && dialog.querySelector(`[data-diff-action="${action}"]:not([disabled])`);
      (target || dialog.querySelector("select")).focus({ preventScroll: true });
    }
    dialog.addEventListener("change", (event) => select(Number(event.target.value)));
    dialog.addEventListener("click", (event) => {
      const action = event.target.closest("button")?.dataset.diffAction;
      if (action === "close" || (event.target === dialog && !inside(dialog, event))) dialog.close();
      if (action === "previous") select(index - 1, action);
      if (action === "next") select(index + 1, action);
    });
    dialog.addEventListener("close", () => {
      dialog.remove();
      if (trigger.isConnected) trigger.focus({ preventScroll: true });
    }, { once: true });
    render();
    document.body.append(dialog);
    dialog.showModal();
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

  function bind(el, msgs, receipts) {
    el._workerTurn = { msgs, receipts };
    if (el._workerTurnBound) return;
    el._workerTurnBound = true;
    el.addEventListener("click", (event) => {
      const button = event.target.closest("button");
      const d = button?.dataset;
      if (!d) return;
      if (d.turnFailure !== undefined) reveal(el, d.turnFailure);
      if (d.turnFile === undefined) return;
      const state = el._workerTurn;
      if (d.turnTool !== undefined) {
        openDiff(state.msgs[Number(d.turnTool)]?.tool_files, Number(d.turnFile), true, button);
      } else {
        const receipt = state.receipts.get(Number(d.turnReceipt));
        if (!receipt) return;
        openDiff(receipt.files, Number(d.turnFile), false, button);
      }
    });
  }

  window.duomuWorkerTurns = { pending, retryKind, isRealUserTurn, isTurnBoundary, plan, receipt, failureRows, toolLinks, live, tick, bind, diffLines, dialogHTML, reveal };
})();
