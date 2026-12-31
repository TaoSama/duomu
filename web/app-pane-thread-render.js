duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get ICON_MORE() { return ICON_MORE; },
    get drawThread() { return drawThread; },
    get drawWorkerPlan() { return drawWorkerPlan; },
    get drawFallback() { return drawFallback; },
    get drawLive() { return drawLive; },
    get redrawLive() { return redrawLive; },
    get readDialog() { return readDialog; },
    get refreshChatAsk() { return refreshChatAsk; },
    get FILE_RE() { return FILE_RE; },
    get detectCodeLang() { return detectCodeLang; },
    get highlightCode() { return highlightCode; },
    get splitHighlightedLines() { return splitHighlightedLines; },
    get HL_MAX_BYTES() { return HL_MAX_BYTES; },
    get HL_MAX_LINES() { return HL_MAX_LINES; },
  };

  const AUTO_HISTORY_PAGES = 3, MIN_HISTORY_MESSAGES = 5;
  const ICON_STEPS = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3.5l8.5 4.5-8.5 4.5L3.5 8z"/><path d="M3.5 12l8.5 4.5 8.5-4.5"/><path d="M3.5 16l8.5 4.5 8.5-4.5"/></svg>`;
  const ICON_MORE = `<svg class="chev" viewBox="0 0 24 24" aria-hidden="true"><path d="M9 6l6 6-6 6"/></svg>`;
  const retryNoticeKind = (m) => window.duomuWorkerTurns.retryKind(m);
  const isRealUserTurn = (m) => window.duomuWorkerTurns.isRealUserTurn(m);
  const isTurnBoundary = (m) => window.duomuWorkerTurns.isTurnBoundary(m);
  function insertComposerSnippet(form, input, snippet) {
    if (!input || input.disabled) return false;
    input.value = (input.value ? input.value.replace(/\n*$/, "\n") : "") + snippet;
    form?._saveDraft?.();
    if (typeof shared.grow === "function") (0, shared.grow)(input);
    else input.dispatchEvent?.(new Event("input", { bubbles: true }));
    return true;
  }
  function focusComposerEnd(input) {
    if (!input) return;
    input.focus?.({ preventScroll: true });
    const end = input.value.length;
    try { input.setSelectionRange?.(end, end); } catch {}
  }
  function quoteDiffIntoComposer(el, picked) {
    if (!picked?.formatted) return;
    const isVisible = (form, input) => !!form && !!input && !input.disabled && !form.hidden && !form.closest?.("[hidden]");
    const primary = el?.id === "x-thread"
      ? ["#x-composer", "#x-input"]
      : el?.id === "thread"
        ? ["#composer", "#input"]
        : ["#super-composer", "#super-input"];
    const form = (0, shared.$)(primary[0]);
    const input = (0, shared.$)(primary[1]);
    if (isVisible(form, input) && insertComposerSnippet(form, input, picked.formatted)) {
      focusComposerEnd(input);
      shared.toast?.(globalThis.DuomuI18n?.t("wt.quotedToInput", { path: picked.path }) ?? `已引用 ${picked.path} 到输入框`);
      return;
    }
    // Read-only or historical sessions cannot receive input directly: carry the
    // diff quote into Duomu's main composer and offer a one-click jump.
    const superForm = (0, shared.$)("#super-composer");
    const superInput = (0, shared.$)("#super-input");
    if (!insertComposerSnippet(superForm, superInput, picked.formatted)) return;
    if (isVisible(superForm, superInput)) {
      focusComposerEnd(superInput);
      shared.toast?.(globalThis.DuomuI18n?.t("wt.quotedToInput", { path: picked.path }) ?? `已引用 ${picked.path} 到输入框`);
      return;
    }
    const msg = globalThis.DuomuI18n?.t("wt.quotedToMain", { path: picked.path }) ?? `已引用 ${picked.path} 到主会话输入框`;
    shared.toast?.(msg, "", typeof shared.gotoDuomu === "function" ? {
      action: {
        label: globalThis.DuomuI18n?.t("msg.quotedToMainGo") ?? "前往 →",
        onClick: () => {
          (0, shared.gotoDuomu)();
          if (typeof shared.grow === "function") (0, shared.grow)(superInput);
          focusComposerEnd(superInput);
        },
      },
    } : undefined);
  }
  function retryNoticeHTML(m, kind) {
    const full = String(m.text || "").replace(/\s+/g, " ").trim();
    const label = kind === "watchdog"
      ? (globalThis.DuomuI18n?.t("pane.retryWatchdog") ?? "长时间无响应，已自动打断并续跑")
      : (globalThis.DuomuI18n?.t("pane.retryResume") ?? "模型临时中断，已自动续跑");
    return `<div class="retry-note" role="note" title="${(0, shared.esc)(full)}"><span class="retry-note-icon" aria-hidden="true">${duomuIcons.svg("refresh-cw")}</span><span class="retry-note-text">${(0, shared.esc)(label)}</span></div>`;
  }
  function drawWorkerPlan(el, reset = false) {
    const panel = (0, shared.$)(el.id === "thread" ? "#pane-plan" : "#x-plan");
    const worker = el.id === "thread" ? (0, shared.workerAtPane)(shared.current) : el._historyWorker;
    const steps = worker ? el._plan : null;
    panel.hidden = !steps?.length;
    const html = steps?.length ? planHTML(steps) : "";
    if (reset || (!panel._html && html)) panel.open = !!steps?.some((step) => step.status === "in_progress");
    if (html === panel._html) return;
    panel.innerHTML = panel._html = html;
  }

  function planHTML(steps) {
    const marks = {
      pending: ["○", globalThis.DuomuI18n?.t("pane.plan.pending") ?? "待开始"],
      in_progress: ["◉", globalThis.DuomuI18n?.t("pane.plan.in_progress") ?? "进行中"],
      completed: ["✓", globalThis.DuomuI18n?.t("pane.plan.completed") ?? "已完成"],
      skipped: ["–", globalThis.DuomuI18n?.t("pane.plan.skipped") ?? "已跳过"],
      failed: ["!", globalThis.DuomuI18n?.t("pane.plan.failed") ?? "失败"],
    };
    const done = steps.filter((step) => step.status === "completed").length;
    const active = steps.find((step) => step.status === "in_progress");
    const items = steps.map(({ text, status }) => {
      const [mark, label] = marks[status] || marks.pending;
      return `<li class="${(0, shared.esc)(status)}"><span aria-label="${(0, shared.esc)(label)}" role="img" title="${(0, shared.esc)(label)}">${mark}</span>${(0, shared.esc)(text)}</li>`;
    });
    return `<summary>${ICON_MORE}<strong>${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.planTitle") ?? "计划")}</strong><span class="worker-plan-count">${done} / ${steps.length}</span>${active ? `<span class="worker-plan-current">${(0, shared.esc)(active.text)}</span>` : ""}</summary><ol>${items.join("")}</ol>`;
  }

  function drawThread(msgs, el = (0, shared.$)("#thread"), empty = globalThis.DuomuI18n?.t("pane.emptyThread") ?? "还没有对话。发一条消息开始吧。") {
    // Keep a live transcript redraw from replacing the DOM under an active
    // selection or a press; the quote module flushes it once that ends.
    if (typeof shared.selectionWithin === "function" && (0, shared.selectionWithin)(el) ||
        el._renderedMsgs && typeof shared.pressedOn === "function" && (0, shared.pressedOn)(el)) {
      el._deferredThreadDraw = true;
      return;
    }
    el._deferredThreadDraw = false;
    el._anchored = false;
    const rest = el._restore;
    // Just opened: start at the latest message, unless restoring a scroll position.
    const was = rest ? !!rest.atBottom : (el._fresh || (0, shared.nearBottom)(el) || !el.childElementCount);
    if (msgs.length) el._fresh = false;
    const w = el.id === "thread" && (0, shared.workerAtPane)(shared.current);
    const worker = (w || el._historyWorker) && window.duomuWorkerTurns;
    const shift = el._renderedMsgs ? messageShift(el._renderedMsgs, msgs) : 0;
    const open = new Set((0, shared.$$)('details[data-i][open], .worker-turn-more[data-i][data-open="1"]', el).map((d) =>
      shift ? d.dataset.i.replace(/\d+$/, (i) => +i + shift) : d.dataset.i));
    const isHistory = el.id === "x-thread" && (el._historyWorker || (typeof shared.extCur === "string" && shared.extCur.startsWith("h:")));
    const extItem = el.id === "x-thread" && !isHistory
      && typeof shared.extCur === "string"
      && typeof shared.ext !== "undefined" && Array.isArray(shared.ext)
      ? shared.ext.find((x) => x.id === shared.extCur) : null;
    const paneStatus = el.id === "thread"
      ? (el._workerStatus || (typeof shared.find === "function" ? (0, shared.find)(shared.current)?.status : "") || (w && w.status) || "")
      : "";
    const extStatus = isHistory ? "" : (el._extGone ? "gone" : (extItem ? (extItem.live ? extItem.status || "" : "") : (el._extStatus || "")));
    const status = el._historyWorker ? "done" : (el.id === "x-thread" ? extStatus : paneStatus);
    const sessionActive = status === "working" || status === "waiting" || status === "compacting" || status === "starting" || status === "blocked";
    const toolPending = worker?.pending || ((t) => !!t.tool_running || (!t.tool_done && !t.error && !t.output));
    const assistantActionable = (idx, isTop) => {
      const item = msgs[idx];
      if (!isTop) return false;
      if (item.phase === "commentary") return false;
      if (item.phase === "final_answer" || item.turn_done || item.turn_ms) return true;
      let turnClosed = false;
      for (let k = idx + 1; k < msgs.length; k++) {
        const next = msgs[k];
        if (isRealUserTurn(next) || next.kind === "ask") {
          turnClosed = true;
          break;
        }
        if (next.kind === "compaction") continue;
        if (next.kind === "tool" || next.kind === "assistant" || retryNoticeKind(next)) {
          return false;
        }
      }
      if (turnClosed) return true;
      if (sessionActive) return false;
      for (let k = idx - 1; k >= 0; k--) {
        const prev = msgs[k];
        if (isRealUserTurn(prev) || prev.kind === "compaction" || prev.turn_done || prev.turn_ms) break;
        if (prev.kind === "tool" && toolPending(prev)) return false;
      }
      return true;
    };
    const turnsApi = typeof window !== "undefined" ? window.duomuWorkerTurns : null;
    const hasFileChanges = !worker && !!turnsApi && msgs.some((m) => m && (m.tool_files?.length || m.turn_files?.files?.length));
    const fileTurns = worker || (hasFileChanges ? turnsApi : null);
    const plan = worker ? worker.plan(msgs, status) : null;
    const fileReceipts = plan ? plan.receipts : (hasFileChanges ? turnsApi.plan(msgs, status).receipts : null);
    if (fileTurns) {
      fileTurns.bind(el, msgs, fileReceipts, {
        onQuote: (picked) => quoteDiffIntoComposer(el, picked),
      });
    }
    if (el.id === "thread" || el.id === "x-thread") drawWorkerPlan(el);
    if (!msgs.length) {
      el.innerHTML = `<div class="thread-empty" role="status">${empty}</div>`;
      el._sig = ""; el._blocks = el._renderedMsgs = el._blockMessages = null;
      return;
    }
    // A finished turn (the agent says when) folds what came before its answer,
    // what it said on the way and the tools it ran, into one line with the
    // time it took: first step → [end, ms].
    const turns = new Map();
    for (let j = 0, s = 0; !worker && j < msgs.length; j++) {
      if (isTurnBoundary(msgs[j])) s = j + 1;
      if (!msgs[j].turn_ms) continue;
      const kind = msgs[j].kind;
      let end = kind === "assistant" || kind === "ask" ? j : j + 1;
      if (kind === "ask" && end > s && msgs[end - 1].kind === "assistant") end--;
      if (end > s) turns.set(s, [end, msgs[j].turn_ms]);
      s = j + 1;
    }
    let html = "", i = 0;
    const blockMessages = [];
    // The messages up to to, as blocks; a finished turn's steps (only at the
    // top level) become one block.
    function walk(to, top, skip) {
      const blocks = [];
      let index;
      const cut = (at = index) => {
        if (html) {
          blocks.push(html);
          if (top && worker) blockMessages.push(msgs[at]);
        }
        html = "";
      };
      const appendReceipt = (index) => {
        const receipt = top && fileReceipts?.get(index);
        if (receipt) { html += fileTurns.receipt(receipt, index, open.has("files" + index)); cut(index); }
      };
      while (i < to) {
        if (i === skip) { i++; continue; }
        index = i;
        const m = msgs[i];
        const group = top && plan?.turns.get(i);
        if (group) {
          const key = "turn" + group.end;
          const runningStep = group.running && group.current !== undefined;
          const body = walk(group.end, false, runningStep ? group.current : undefined).join("");
          if (body) {
            if (group.active) {
              html += `<div class="worker-turn worker-turn-active"><div class="turn-body">${body}</div></div>`;
            } else {
              const label = group.ms ? (globalThis.DuomuI18n?.t("pane.workedFor", { dur: (0, shared.took)(group.ms) }) ?? `已工作 ${(0, shared.took)(group.ms)}`) : (globalThis.DuomuI18n?.t("pane.worked") ?? "已工作");
              const count = group.steps ? ` · ${globalThis.DuomuI18n?.t("pane.stepsCount", { n: group.steps }) ?? `${group.steps} 个步骤`}` : "";
              const failures = group.failures.length ? ` · ${globalThis.DuomuI18n?.t("pane.failuresCount", { n: group.failures.length }) ?? `${group.failures.length} 个失败`}` : "";
              html += `<details class="turn worker-turn" data-i="${key}" ${open.has(key) ? "open" : ""}><summary>${ICON_STEPS}<span>${(0, shared.esc)(label + count + failures)}</span>${ICON_MORE}</summary><div class="turn-body">${body}</div></details>`;
            }
            cut();
          }
          if (group.active) {
            for (const row of worker.failureRows(group)) { html += row; cut(); }
          }
          if (runningStep) {
            html += worker.live(msgs[group.current], group.current, open.has(String(group.current)));
            cut(group.current);
          } else {
            // Tool-only turns place their file list below the folded steps.
            appendReceipt(i - 1);
          }
          continue;
        }
        const turn = top && turns.get(i);
        if (turn) {
          const key = "turn" + i, body = walk(turn[0], false).join("");
          html += `<details class="turn" data-i="${key}" ${open.has(key) ? "open" : ""}><summary>${ICON_STEPS}<span class="n">${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.workedFor", { dur: (0, shared.took)(turn[1]) }) ?? `已工作 ${(0, shared.took)(turn[1])}`)}</span>${ICON_MORE}</summary>
            <div class="turn-body">${body}</div></details>`;
          cut();
          if (!worker) appendReceipt(i - 1);
          continue;
        }
        const retryKind = retryNoticeKind(m);
        if (retryKind) {
          html += retryNoticeHTML(m, retryKind);
          cut();
          i++;
          continue;
        }
        if (m.kind === "compaction") {
          const key = "compact" + i;
          html += `<details class="turn compaction" data-i="${key}" ${open.has(key) ? "open" : ""}><summary>${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.compacted") ?? "上下文已压缩 · 查看摘要")}${ICON_MORE}</summary>
            <div class="turn-body"><div class="msg assistant session-markdown">${(0, shared.md)(m.text, { session: true, rich: true })}</div></div></details>`;
          cut();
          i++;
          continue;
        }
        if (m.kind === "tool") {
          // Keep the current work or a failure visible when the run folds.
          const start = i;
          i++;
          while (i < to && msgs[i].kind === "tool" && i !== skip && !(top && (turns.has(i) || plan?.turns.has(i)))) i++;
          const run = msgs.slice(start, i);
          // Existing nodes only report output and errors.
          const pending = worker?.pending || ((t) => !t.tool_done && !t.error && !t.output);
          const row = (t, k) => {
            const cls = t.error ? "err" : (pending(t) ? "pending" : "");
            const locAttr = t.loc ? ` data-loc-at="${t.loc.at}" data-loc-part="${t.loc.part || 0}"` : "";
            return `<details class="tool ${cls}" data-i="${k}"${locAttr} ${open.has(String(k)) ? "open" : ""}>`
              + `<summary><span class="tname">${(0, shared.esc)(t.name)}</span><span class="targ">${(0, shared.esc)(t.input)}</span>${worker && t.error ? `<span class="worker-tool-error">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.wstate.failed") ?? "失败")}</span>` : ""}</summary>`
              + (t.output ? `<pre>${(0, shared.esc)(t.output)}</pre>` : "") + (fileTurns ? fileTurns.toolLinks(t, k) : "") + `</details>`;
          };
          // The adjacent running step already has its own visible live card.
          const live = i === skip;
          if (run.length + Number(live) <= 3 || !shared.prefs.fold()) {
            html += `<div class="tools">${run.map((t, k) => row(t, start + k)).join("")}</div>`;
            cut();
            if (!worker && top) appendReceipt(i - 1);
            continue;
          }
          if (live) run.push(msgs[i]);
          const key = "run" + start;
          const names = [...new Set(run.map((t) => t.name))].slice(0, 4).join(globalThis.DuomuI18n?.isEn?.() ? ", " : "、");
          let runningIndex, failureIndex, errs = 0;
          run.forEach((t, k) => {
            if (pending(t)) runningIndex = k;
            if (t.error) { failureIndex = k; errs++; }
          });
          const featured = runningIndex ?? failureIndex ?? run.length - 1;
          html += `<div class="tools"><details class="toolrun" data-i="${key}" ${open.has(key) ? "open" : ""}>
            <summary><span class="n">${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.stepsCount", { n: run.length }) ?? `${run.length} 个步骤`)}</span><span class="targ">${(0, shared.esc)(names)}${errs ? ` · <b class="errs">${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.errsCount", { n: errs }) ?? `${errs} 个出错`)}</b>` : ""}</span></summary>
            <div class="toolrun-body">${run.map((t, k) => k === featured ? "" : row(t, start + k)).join("")}</div>
          </details>${live ? "" : row(run[featured], start + featured)}</div>`;
          cut();
          if (!worker && top) appendReceipt(i - 1);
          continue;
        }
        if (m.kind === "ask" && m.name === "recap") {
          html += `<div class="recap-note">${(0, shared.esc)(m.input)}</div>`;
          cut();
          appendReceipt(i);
          i++;
          continue;
        }
        if (m.kind === "ask") {
          // A question to you: AskUserQuestion is answered in the app it runs
          // in; the Claude app's end-of-turn buttons just send their label.
          const later = msgs.slice(i + 1).some(isRealUserTurn);
          const box = m.name === "wrap_up";
          const open = box ? !later : !m.output;
          const opts = (m.options || []).map((o) => box && open
            ? `<button type="button" class="btn small" data-act="ask-reply" data-text="${(0, shared.esc)(o)}">${(0, shared.esc)(o)}</button>`
            : `<span class="opt">${(0, shared.esc)(o)}</span>`).join("");
          const loc = m.loc ? ` data-loc-at="${m.loc.at}" data-loc-part="${m.loc.part || 0}"` : "";
          html += `<div class="ask-card ${open ? "open" : ""}"${loc}>`
            + (m.input ? `<div class="recap">${(0, shared.esc)(m.input)}</div>` : "")
            + `<div class="q"><span class="dot ${open ? "blocked" : "unknown"}"></span>${(0, shared.esc)(m.text)}</div>`
            + (opts ? `<div class="opts">${opts}</div>` : "")
            + (m.output ? `<div class="answer">${(0, shared.esc)(m.output)}</div>`
              : open && !box ? (el.id === "x-thread" && /^cd-/.test(shared.extCur || "")
                ? `<div class="where"><button type="button" class="btn small" data-act="ask-reveal">${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.askRevealBtn") ?? "去 Claude 桌面版回答")}</button><span>${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.askRevealNote") ?? "这个对话框只能在电脑上答")}</span></div>`
                : el.id === "thread" ? "" : `<div class="where">${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.askOnComputer") ?? "在电脑上的会话里回答")}</div>`) : "")
            + `</div>`;
          cut();
          appendReceipt(i);
          i++;
          continue;
        }
        const instruction = top && worker && m.kind === "user" && window.duomuWorkerInstructions?.parse(m.text);
        if (instruction) {
          const key = "instruction" + i;
          html += window.duomuWorkerInstructions.html(instruction, key, open.has(key));
          cut();
          i++;
          continue;
        }
        const heartbeat = m.kind === "assistant" && typeof window !== "undefined" && window.duomuHeartbeat?.parse(m.text);
        if (heartbeat) {
          const key = "hb" + i;
          const renderMarkdown = (text) => (0, shared.md)(text, { session: top, rich: true });
          const finalAnswer = top && worker && (m.turn_ms || m.turn_done || plan.receipts.has(i)) ? " worker-turn-answer" : "";
          html += `<div class="msg assistant${top ? " session-markdown" : ""}${finalAnswer}">${window.duomuHeartbeat.html(heartbeat, key, open.has(key), renderMarkdown)}</div>`;
          cut();
          appendReceipt(i);
          i++;
          continue;
        }
        const className = m.kind === "user"
          ? `msg user${m.sending ? " sending" : ""}`
          : `msg assistant${top ? " session-markdown" : ""}${top && worker && (m.turn_ms || m.turn_done || plan.receipts.has(i)) ? " worker-turn-answer" : ""}`;
        const hasNonMain = typeof shared.nonMainShare === "object" && shared.nonMainShare !== null;
        const virtualId = hasNonMain && !m.sending ? (0, shared.nonMainShare.virtualId)(m) : "";
        const showActs = !!virtualId && String(m.text || "").trim().length > 0
          && (m.kind === "user" || (m.kind === "assistant" && assistantActionable(i, top)));
        const liveMarkdown = el._markdownStream?.message === m
          ? { stream: el.id, streamId: el._markdownStream.id } : null;
        const body = m.kind === "user"
          ? (0, shared.userText)(m.text)
          : (0, shared.md)(m.text, { session: top, rich: true, shareBlocks: !!virtualId, ...liveMarkdown });
        if (typeof shared.extMessageRow === "function") {
          html += (0, shared.extMessageRow)(m, i, className, body, virtualId, { ext: el.id === "x-thread", actions: showActs });
        } else {
          const dataId = virtualId ? ` data-id="${(0, shared.esc)(virtualId)}"` : "";
          const locAttr = m.loc ? ` data-loc-at="${m.loc.at}" data-loc-part="${m.loc.part || 0}"` : "";
          const shareAction = showActs && m.kind === "assistant" ? (0, shared.nonMainShare.shareActHTML)(m) : "";
          html += `<div class="${className}"${dataId}${locAttr}>${body}${shareAction ? `<div class="msg-acts" title="">${shareAction}</div>` : ""}</div>`;
        }
        cut();
        appendReceipt(i);
        i++;
      }
      return blocks;
    }
    const blocks = walk(msgs.length, true);
    const earlier = el._earlier;
    if (earlier?.loading) {
      blocks.unshift(`<div class="earlier-row">${(0, shared.esc)(globalThis.DuomuI18n?.t("common.loading") ?? "加载中…")}</div>`);
      blockMessages.unshift(null);
    } else if (earlier?.url && (earlier.failed || earlier.autoPages >= AUTO_HISTORY_PAGES) && (0, shared.earlierCursor)(el) > 0) {
      const key = earlier.failed ? "chat.loadOlderFail" : "chat.loadOlder";
      const label = globalThis.DuomuI18n?.t(key) ?? (earlier.failed ? "加载历史失败，重试" : "加载更早消息");
      blocks.unshift(`<div class="earlier-row"><button type="button" class="btn small" data-thread-older>${(0, shared.esc)(label)}</button></div>`);
      blockMessages.unshift(null);
    }
    const sig = blocks.join("");
    const anchor = worker && !was && !rest ? workerScrollAnchor(el, blockMessages) : null;
    el._renderedMsgs = msgs;
    el._blockMessages = worker ? blockMessages : null;
    if (sig === el._sig) {
      fillShortHistory(el, earlier);
      return;
    }
    el._sig = sig;
    const old = el._blocks;
    if (old && el.children.length === old.length && el.lastElementChild === el._last) {
      patchBlocks(el, old, blocks, shift);
    } else {
      el.innerHTML = sig;
    }
    el._blocks = blocks; el._last = el.lastElementChild;
    if (typeof shared.syncExpandedMsgActs === "function") (0, shared.syncExpandedMsgActs)(el, { msgs, shift });
    if (worker) syncWorkerStep(el.querySelector(".worker-turn-live"), el._workerLive);
    if (rest && !rest.atBottom) {
      (0, shared.restoreSimpleScroll)((0, shared.scroller)(el), rest);
      if (msgs.length && !el.querySelector(".thread-skel")) el._restore = null;
    } else if (anchor) {
      const [scroll, index, top] = anchor;
      scroll.scrollTop += el.children[index].getBoundingClientRect().top - top;
      el._anchored = true;
    } else {
      (0, shared.stick)(el, was);
    }
    if (el.querySelector?.('.worker-turn-more[data-open="1"]')) {
      const scroller = globalThis.duomuListFold?.findScroller(el);
      if (scroller) globalThis.duomuListFold.attach(scroller);
    }
    fillShortHistory(el, earlier);
  }

  // Keep what did not change (and its open/closed state) at both ends; redraw
  // what lies between. Rows whose messages only moved down when a page was put
  // before them keep their nodes too and take their new positions.
  const ROW_INDEX_RE = /( data-(?:i|x-msg)="[^"\d]*)(\d+)(?=")/g;
  function patchBlocks(el, old, blocks, shift) {
    const moved = shift ? old.map((html) => html.replace(ROW_INDEX_RE, (_, lead, i) => lead + (+i + shift))) : old;
    const both = Math.min(old.length, blocks.length);
    let head = 0, tail = 0;
    while (head < both && old[head] === blocks[head]) head++;
    while (tail < both - head && moved[old.length - 1 - tail] === blocks[blocks.length - 1 - tail]) tail++;
    const rows = [...el.children], kept = rows.slice(old.length - tail);
    for (const row of rows.slice(head, old.length - tail)) row.remove();
    const html = blocks.slice(head, blocks.length - tail).join("");
    if (kept.length) kept[0].insertAdjacentHTML("beforebegin", html);
    else el.insertAdjacentHTML("beforeend", html);
    if (!shift) return;
    kept.forEach((row, i) => {
      if (old[old.length - tail + i] === moved[old.length - tail + i]) return;
      for (const node of [row, ...row.querySelectorAll("[data-i], [data-x-msg]")]) {
        for (const name of ["data-i", "data-x-msg"]) {
          if (node.hasAttribute(name)) node.setAttribute(name, node.getAttribute(name).replace(/\d+$/, (n) => +n + shift));
        }
      }
    });
  }

  // A page can collapse into the same folded block as the previous page.
  // Continue from the new cursor even if the rendered markup did not change.
  function fillShortHistory(el, earlier) {
    if (!earlier?.url || earlier.loading || earlier.failed || earlier.fillTimer ||
        earlier.autoPages >= AUTO_HISTORY_PAGES) return;
    const cursor = (0, shared.earlierCursor)(el);
    if (!cursor) return;
    const scroll = (0, shared.scroller)(el);
    const needsPage = () => scroll.clientHeight > 0 && (scroll.scrollHeight <= scroll.clientHeight + 100 ||
      el.querySelectorAll(":scope > .msg, :scope > .ext-msg-wrap > .msg").length < MIN_HISTORY_MESSAGES);
    if (!needsPage()) return;
    earlier.fillTimer = setTimeout(() => {
      earlier.fillTimer = 0;
      if (earlier === el._earlier && (0, shared.earlierCursor)(el) === cursor && needsPage()) {
        earlier.autoPages = (earlier.autoPages || 0) + 1;
        (0, shared.loadEarlier)(el, earlier);
      }
    });
  }

  // Retain the reader's current message when pages are prepended or a
  // live turn folds. Message objects in the unchanged part of the view are reused.
  function workerScrollAnchor(el, next) {
    if (!el._blockMessages) return null;
    const scroll = (0, shared.scroller)(el), top = scroll.getBoundingClientRect().top;
    for (const [i, msg] of el._blockMessages.entries()) {
      const rect = el.children[i]?.getBoundingClientRect();
      if (!msg || !rect || rect.bottom <= top) continue;
      let index = next.indexOf(msg);
      for (let j = 0; index >= 0 && j < i; j++) {
        if (el._blockMessages[j] === msg) index = next.indexOf(msg, index + 1);
      }
      if (index >= 0) return [scroll, index, rect.top];
    }
    return null;
  }

  function messageShift(previous, msgs) {
    const first = msgs.indexOf(previous[0]);
    if (first >= 0) return first;
    const positions = new Map(msgs.map((msg, i) => [msg, i]));
    const i = previous.findIndex((msg) => positions.has(msg));
    return i < 0 ? 0 : positions.get(previous[i]) - i;
  }

  function drawFallback(text) {
    const el = (0, shared.$)("#thread");
    const was = (0, shared.nearBottom)(el) || !el.childElementCount;
    const v = (0, shared.find)(shared.current);
    const note = v && v.is_agent ? (0, shared.esc)(globalThis.DuomuI18n?.t("pane.fallbackAgent", { kind: shared.KIND_LABEL[v.kind] || v.kind }) ?? `${shared.KIND_LABEL[v.kind] || v.kind} 还没有可读取的会话记录，先显示终端输出`) : (0, shared.esc)(globalThis.DuomuI18n?.t("pane.fallbackShell") ?? "普通终端，这里显示终端输出");
    el.innerHTML = `<div class="fallback-note">${note}</div><pre class="termcard">${(0, shared.esc)((0, shared.cleanLog)(text))}</pre>`;
    (0, shared.stick)(el, was);
  }

  function syncWorkerStep(step, live) {
    const clock = step?.querySelector("[data-turn-at]");
    if (clock) window.duomuWorkerTurns.tick(clock);
    const tail = step?.querySelector("[data-turn-tail]");
    const text = live?.status === "working" ? live.tail || "" : "";
    if (tail) {
      if (tail.textContent !== text) tail.textContent = text;
      tail.hidden = !text;
    }
  }

  let lastLive = null;
  let lastLivePane = "";
  const liveAskSending = new Set();
  function redrawLive() {
    const cur = typeof shared.current !== "undefined" ? (shared.current || "") : "";
    if (lastLive && cur && lastLivePane === cur) drawLive(lastLive);
  }
  function syncLiveAskBusy(box, pane) {
    const card = box?.querySelector?.(".ask");
    if (!card) return;
    const busy = !!pane && liveAskSending.has(pane);
    if (busy) {
      card.dataset.busy = "1";
      card.style.opacity = ".5";
      card.querySelectorAll?.("button:not([data-raw])").forEach((x) => { x.disabled = true; });
    } else {
      delete card.dataset.busy;
      card.style.opacity = "";
      card.querySelectorAll?.("button:not([data-raw])").forEach((x) => { x.disabled = false; });
    }
  }
  function drawLive(l) {
    lastLive = l;
    lastLivePane = typeof shared.current !== "undefined" ? (shared.current || "") : "";
    const box = (0, shared.$)("#live");
    const th = (0, shared.$)("#thread");
    const was = (0, shared.nearBottom)(th);
    th._workerLive = l;
    th.classList.toggle("asking", l.status === "blocked" && !!l.approval);
    let html = "";
    const step = th.querySelector(".worker-turn-live");
    syncWorkerStep(step, l);
    const working = l.status === "working" && !step;
    const workingMarkup = working ? `<div class="live-working"><span class="dot working"></span><pre></pre><span class="meta"></span></div>` : "";
    html = workingMarkup;
    if (!working && l.status === "blocked" && l.approval) {
      const v = (0, shared.find)(shared.current);
      html = askHTML(l.approval, v ? (0, shared.title)(v) : "agent", l.approval_sig);
    }
    for (const text of l.queued || []) {
      html += `<div class="queued-message"><div class="msg user sending">${(0, shared.userText)(text)}</div>${window.duomuDeliveryReceipts.status("queued")}</div>`;
    }
    // Live updates arrive every second (the agent's clock ticks); redrawing
    // an unchanged card would make it jump. One that changes (the cursor
    // moved, the next question) is redrawn "still", without a second entrance.
    const htmlChanged = html !== box._html;
    if (htmlChanged) {
      box._html = html;
      const running = working && box.querySelector(".live-working");
      const had = !!box.querySelector(".ask");
      if (running) {
        while (running.nextElementSibling) running.nextElementSibling.remove();
        running.insertAdjacentHTML("afterend", html.slice(workingMarkup.length));
      } else {
        box.innerHTML = html;
      }
      if (had) box.querySelector(".ask")?.classList.add("still");
    }
    if (typeof syncLiveAskBusy === "function" && typeof shared.current !== "undefined") syncLiveAskBusy(box, shared.current);
    if (working) {
      const tail = box.querySelector(".live-working pre");
      const text = l.tail?.trim() ? l.tail : globalThis.DuomuI18n?.t("status.working") ?? "工作中";
      if (tail && tail.textContent !== text) tail.textContent = text;
    }
    // The counters tick every second: only their text changes.
    const meta = box.querySelector(".live-working .meta");
    if (meta && meta.textContent !== (l.meta || "")) meta.textContent = l.meta || "";
    box.hidden = !html;
    if (htmlChanged && typeof shared.syncApprovalContexts === "function") (0, shared.syncApprovalContexts)(box);
    (0, shared.stick)(th, was);
    (0, shared.flashAsk)();
  }

  // Terminal dialogs arrive hard-wrapped at the terminal's width. Rebuild the
  // paragraphs so the card can use its own width, and find the real question.
  const CJK = /[　-鿿＀-￯]/;
  const DIALOG_TAB_LINE_RE = /^\s*(?:(?:←\s*)?[☐☒]\s|←\s*✔\s|✔\s+Submit(?:\s|$)|✔\s+.*[☐☒✔]\s)/;
  const DIALOG_TOOL_LEAD_RE = /^\s*[●⏺]\s+(?:[A-Z][A-Za-z0-9 _.-]{0,40}\(|(?:Stop\s+Task|Monitor|Read|Explored|Edited|Wrote|Created|Deleted|Ran|Searched|Listed|Updated|Called|Fetched|Checked|Bash|Task|Agent|Skill|Grep|Glob|Edit|Write|WebFetch|WebSearch|NotebookEdit|TodoWrite|Subagent)\b)/;
  const DIALOG_TOOL_SUMMARY_RE = /^\s*(?:[●⏺•]\s+)?(?:Read|Explored|Edited|Wrote|Created|Deleted|Ran|Searched|Listed|Updated|Checked|Fetched)\s+\d+\s+(?:files?|commands?|matches?|patterns?|lines?|tools?|tasks?|searches?)\b/i;
  const DIALOG_TOOL_EXPAND_RE = /\(ctrl\+o\s+to\s+expand\)\s*$/i;
  const DIALOG_TOOL_RESULT_RE = /^\s*⎿/;
  const DIALOG_TOOL_GLYPH_RE = /^\s*[●⏺⎿]\s/;
  function isDialogToolOutputLine(line) {
    return DIALOG_TOOL_RESULT_RE.test(line) || DIALOG_TOOL_LEAD_RE.test(line) || DIALOG_TOOL_SUMMARY_RE.test(line) || DIALOG_TOOL_EXPAND_RE.test(line);
  }
  function isDialogToolOutputBlock(block) {
    const text = String(block?.text || "").trim();
    return !!text && (DIALOG_TOOL_GLYPH_RE.test(text) || isDialogToolOutputLine(text));
  }
  function readDialog(text) {
    let raw = (text || "").split("\n");
    const ind = (l) => l.match(/^ */)[0].length;
    // Remove prior terminal activity before deriving the dialog's indentation
    // or headline; either can otherwise turn ordinary prose into a code block.
    let tabIdx = -1;
    for (let i = raw.length - 1; i >= 0; i--) {
      if (DIALOG_TAB_LINE_RE.test(raw[i])) { tabIdx = i; break; }
    }
    if (tabIdx >= 0) {
      raw = raw.slice(tabIdx + 1).some((l) => l.trim()) ? raw.slice(tabIdx + 1) : raw.slice(tabIdx);
    } else {
      let lastTool = -1;
      for (let i = raw.length - 1; i >= 0; i--) {
        if (isDialogToolOutputLine(raw[i])) { lastTool = i; break; }
      }
      if (lastTool >= 0) {
        let cut = lastTool + 1;
        if (DIALOG_TOOL_RESULT_RE.test(raw[lastTool])) {
          const resultIndent = ind(raw[lastTool]);
          while (cut < raw.length && raw[cut].trim() && !DIALOG_TAB_LINE_RE.test(raw[cut]) &&
            !/[?？]\s*$/.test(raw[cut]) && ind(raw[cut]) > resultIndent && raw.slice(cut + 1).some((l) => l.trim())) {
            cut++;
          }
        }
        if (raw.slice(cut).some((l) => l.trim())) raw = raw.slice(cut);
      }
    }
    const filled = raw.filter((l) => l.trim());
    const base = filled.length ? Math.min(...filled.map(ind)) : 0;
    const paras = [];
    let cur = [];
    for (const l of raw) {
      if (l.trim()) cur.push(l);
      else if (cur.length) { paras.push(cur); cur = []; }
    }
    if (cur.length) paras.push(cur);
    // A line that ends mid-word and is followed by a capitalised line is a real
    // line break ("This command requires approval" / "Do you want…"), not a wrap.
    // So is one after a line the next word would still have fitted on.
    const widest = Math.max(0, ...filled.map((l) => l.trimEnd().length));
    const broke = (prev, next) => prev.trimEnd().length + 1 + next.trim().split(/\s/)[0].length <= widest;
    const split = [];
    for (const p of paras) {
      let part = [p[0]];
      for (let k = 1; k < p.length; k++) {
        const prev = p[k - 1].trim(), next = p[k].trim();
        if (ind(p[k]) === ind(p[k - 1]) && /[A-Za-z0-9]$/.test(prev) && /^[A-Z]/.test(next) ||
          (ind(p[k]) === base ? ind(p[k - 1]) > base : ind(p[k - 1]) === base && broke(p[k - 1], p[k]))) { split.push(part); part = []; }
        part.push(p[k]);
      }
      split.push(part);
    }
    let blocks = split.map((p) => {
      const t0 = p[0].trim();
      // Indented deeper than the dialog's text, or a lone path: show as-is.
      if (p.every((l) => ind(l) > base) || (p.length === 1 && /^[~/.][^\s]*$/.test(t0))) {
        const cut = Math.min(...p.map(ind));
        return { code: true, text: p.map((l) => l.slice(cut)).join("\n") };
      }
      let t = "";
      p.forEach((line, k) => {
        const l = line.trim();
        t += !k ? l : (broke(p[k - 1], line) ? "\n" : CJK.test(t.slice(-1)) && CJK.test(l[0]) ? "" : " ") + l;
      });
      return { code: false, text: t };
    });
    // Terminal chrome that means nothing in a card.
    // Claude's question box heads itself with tabs ("☐ Color  ✔ Submit").
    blocks = blocks.filter((b) => !/^(←\s*)?[☐☒✔]\s/.test(b.text.trim()));
    blocks = blocks.filter((b, i) => b.code || !(/^tip:/i.test(b.text) ||
      (i === blocks.length - 1 && b.text.split(/\s+/).length <= 3 && !/[.:?？。：]/.test(b.text))));
    // The question is the last sentence ending in "?"; it becomes the title.
    for (let i = blocks.length - 1; i >= 0; i--) {
      const b = blocks[i];
      if (b.code || isDialogToolOutputBlock(b)) continue;
      const ms = [...b.text.matchAll(/[^.!?。！？\n]*[?？]/g)];
      if (!ms.length) continue;
      const m = ms[ms.length - 1];
      const rest = (b.text.slice(0, m.index) + b.text.slice(m.index + m[0].length)).trim();
      const out = blocks.slice();
      if (rest) out[i] = { code: false, text: rest }; else out.splice(i, 1);
      // "Quick safety check: Is this…" → the label adds nothing to a title.
      const q = m[0].trim().replace(/^[^:：?？]{1,24}[:：]\s*(?=\S)/, "");
      return { q, blocks: out };
    }
    // No question: a dialog heads itself with its title ("Update available").
    const head = blocks.findIndex((b) => !b.code && !isDialogToolOutputBlock(b));
    if (head < 0) return { q: globalThis.DuomuI18n?.t("pane.askDefaultQ") ?? "要继续吗？", blocks };
    return { q: blocks[head].text, blocks: blocks.filter((_, k) => k !== head) };
  }

  // A calm decision sheet: the question as the title, the dialog's text
  // reflowed under it, the choices as a list.
  function askHTML(a, who, sig) {
    const curPane = shared.current;
    const curAgent = typeof shared.state !== "undefined" ? shared.state?.agents?.find?.((x) => x.pane_id === curPane) : null;
    const { q, blocks } = typeof shared.approvalDialogDisplay === "function"
      ? (0, shared.approvalDialogDisplay)(a, curAgent)
      : readDialog(a.question);
    const choices = sig ? (a.choices || []) : [];
    const needsSignature = !sig && a.choices?.length;
    const body = (0, shared.approvalBlocksHTML)(blocks, (0, shared.approvalContextHTML)(a, shared.current));
    const markLabel = String(a?.mark?.label || "");
    const isRouterLogin = Boolean(
      (markLabel.startsWith("登录 ·") || markLabel === "条款确认 · 数据使用") &&
      ((curAgent && curAgent.is_router && !curAgent.hub) || (typeof shared.sup !== "undefined" && shared.sup?.router?.pane_id && curPane && curPane === shared.sup.router.pane_id))
    );
    const cancelBtn = `<button type="button" class="danger" data-cancel-router-startup>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.cancelStartup") ?? "取消启动")}</button>`;
    const escBtn = `<button type="button" data-k="esc">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askEsc") ?? "Esc 取消")}</button>`;
    const footerHTML = a.terminal_only
      ? (isRouterLogin ? `<div class="ask-keys">${cancelBtn}</div>` : "")
      : a.truncated ? (0, shared.askCutHTML)(a, choices)
      : choices.length
        ? (0, shared.approvalChoicesHTML)(a, choices) + `<div class="ask-keys">${isRouterLogin ? cancelBtn : escBtn}</div>`
        : needsSignature
          ? `<div class="ask-keys" role="status">${isRouterLogin ? cancelBtn : ""}<span>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askChecking") ?? "正在核对选项…")}</span></div>`
          : `<div class="ask-keys"><button type="button" data-k="up">↑</button><button type="button" data-k="down">↓</button>${isRouterLogin ? cancelBtn : `<button type="button" data-k="esc">Esc</button>`}<button type="button" class="go" data-k="enter">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askEnter") ?? "确认 ↵")}</button></div>`;
    const rawToggleHTML = a.screen
      ? `<button type="button" data-raw>${(0, shared.esc)(shared.showRaw ? (globalThis.DuomuI18n?.t("pane.hideTerm") ?? "收起终端") : (globalThis.DuomuI18n?.t("chat.viewTerm") ?? "查看终端"))}</button>`
      : "";
    return `<div class="ask" data-sig="${(0, shared.esc)(sig || "")}">
      <div class="ask-head"><span class="dot blocked"></span><span class="who">${(0, shared.esc)(who)}</span><span>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.askNeedsYou") ?? "需要你确认")}</span><span class="spacer"></span>
        ${rawToggleHTML}</div>
      <div class="ask-q"><div class="q">${(0, shared.esc)(q)}</div>${(0, shared.approvalMarkHTML)(a.mark)}${body ? `<div class="ctx">${body}</div>` : ""}</div>
      ${(0, shared.approvalBoundaryHTML)(a)}
      ${(0, shared.approvalPreviewHTML)(a)}
      ${shared.showRaw && a.screen ? `<pre class="ask-raw">${(0, shared.esc)(a.screen)}</pre>` : ""}
      ${footerHTML}
    </div>`;
  }

  async function refreshChatAsk(pane) {
    const es = shared.stream?.es, live = lastLive;
    try {
      const r = await (0, shared.api)((0, shared.paneURL)(pane, "ask"));
      if (pane !== shared.current || es !== shared.stream?.es || live !== lastLive || shared.view !== "pane" || (0, shared.curMode)() !== "chat") return;
      drawLive({ status: "blocked", queued: lastLive?.queued, ...(r.asking ? { approval: r.approval, approval_sig: r.sig } : {}) });
    } catch (err) {
      console.warn("reading the dialog:", err);
    }
  }

  (0, shared.$)("#live").addEventListener("mousedown", (e) => { if (e.target.closest(".ask button")) e.preventDefault(); });
  (0, shared.$)("#live").addEventListener("click", async (e) => {
    const b = e.target.closest("button"), pane = shared.current;
    if (!b || !pane) return;
    if (b.hasAttribute("data-raw")) { shared.showRaw = !shared.showRaw; if (lastLive) drawLive(lastLive); return; }
    const card = b.closest(".ask"), choice = b.dataset.label, key = b.dataset.k;
    const cancelStartup = b.hasAttribute("data-cancel-router-startup");
    const sendingSet = typeof liveAskSending !== "undefined" ? liveAskSending : null;
    if (!card || card.dataset.busy || sendingSet?.has(pane) || (choice == null && !key && !cancelStartup)) return;
    sendingSet?.add(pane);
    if (typeof syncLiveAskBusy === "function") syncLiveAskBusy((0, shared.$)("#live"), pane);
    else {
      card.dataset.busy = "1";
      card.style.opacity = ".5";
      card.querySelectorAll?.("button:not([data-raw])").forEach((x) => { x.disabled = true; });
    }
    if (cancelStartup) (0, shared.busy)?.(b, true);
    let cancelled = false;
    try {
      if (cancelStartup) {
        await (0, shared.api)("/api/super/router/cancel-startup", { method: "POST", body: { pane_id: pane } });
        cancelled = true;
        location.hash = duomuMainRoute.home;
      } else if (choice != null) await (0, shared.answerCard)(pane, card.dataset.sig, choice, () => refreshChatAsk(pane));
      else await (0, shared.sendKeys)([key]);
    } catch (err) {
      const msg = globalThis.DuomuI18n?.localizeServerError?.(err) ?? globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message;
      (0, shared.toast)(msg, "attn", err.toastOpts);
    } finally {
      sendingSet?.delete(pane);
      if (!cancelled) {
        if (cancelStartup) (0, shared.busy)?.(b, false);
        if (typeof syncLiveAskBusy === "function") {
          if (shared.current === pane) syncLiveAskBusy((0, shared.$)("#live"), pane);
        } else {
          delete card.dataset.busy;
          card.style.opacity = "";
          card.querySelectorAll?.("button:not([data-raw])").forEach((x) => { x.disabled = false; });
        }
      }
    }
  });

  (0, shared.$)("#kbd-toggle").addEventListener("click", () => {
    const on = (0, shared.$)("#keys").classList.toggle("open");
    (0, shared.$)("#kbd-toggle").classList.toggle("on", on);
  });

  // A local path in a message: a file extension or a trailing directory slash.
  // It runs on escaped text, so it never meets a raw quote or tag.
  const FILE_RE = /(^|[\s`(（：，、；>;])((?:~|\/)[\w.\-+@%~\/]*\/[\w.\-+@%~]+\.[A-Za-z0-9]{1,8}(?![\w\/])|(?:~\/|\/(?!\/)(?=[\w.\-+@%~]))(?:[\w.\-+@%~]+\/)*(?![\w.\-+@%~\/]))/g;

  const { detectCodeLang, highlightCode, splitHighlightedLines, HL_MAX_BYTES, HL_MAX_LINES } = window.duomuHighlight.createHighlighter(shared.esc);

});
