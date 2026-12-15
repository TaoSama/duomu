collieApp.register(function* (shared) {
  "use strict";
  yield {
    get leaderCardHTML() { return cardHTML; },
    get leaderTaskItems() { return taskItems; },
    get leaderListHTML() { return listHTML; },
    get leaderDetailHTML() { return detailHTML; },
    get setLeaderDetail() { return setDetail; },
  };

  const { esc, ico } = shared;
  const expanded = new Set();
  const runs = () => shared.sup.leaders || [];
  const find = (id) => runs().find((run) => run.id === id);
  const entryURL = (id) => "#/collie?entry=" + encodeURIComponent(id);
  const status = {
    creating: ["leader.st.creating", "正在启动", "work", "working"], booting: ["leader.st.booting", "正在启动", "work", "working"],
    ready: ["leader.st.ready", "等待会话就绪", "work", "working"], activating: ["leader.st.activating", "正在核对", "work", "working"],
    running: ["leader.st.running", "在做", "work", "working"], uncertain: ["leader.st.uncertain", "待核实", "wait", "blocked"],
    failed: ["leader.st.failed", "启动失败", "fail", "error"], stopping: ["leader.st.stopping", "停止中", "work", "working"],
    stopped: ["leader.st.stopped", "已停止", "", "idle"], cleanup: ["leader.st.cleanup", "正在关闭会话", "work", "working"], waiting_human: ["leader.st.waiting_human", "等你", "wait", "blocked"],
    completed: ["leader.st.completed", "已完成", "done", "done"],
  };
  const mark = (run) => {
    const [key, zh, tone, dot] = status[run.state] || status.running;
    return `<span class="tp-st ${tone}"><span class="dot ${dot}"></span>${esc(globalThis.CollieI18n?.t(key) ?? zh)}</span>`;
  };
  const routeHTML = (run) => {
    const cmd = run.primitive ? `<span class="leader-cmd">${esc(run.primitive)}</span>` : "";
    const target = [run.machine_name, run.alias].filter(Boolean).map(esc).join(" · ");
    return `${cmd}${target ? `<span class="leader-target" title="${target}">${cmd ? "· " : ""}${target}</span>` : ""}`;
  };
  const session = (run) => run.pane ? `<a class="btn small" href="#/p/${encodeURIComponent(run.pane)}">${esc(globalThis.CollieI18n?.t("leader.viewSession") ?? "查看会话")}</a>` : "";
  const stoppable = (run) => !["failed", "completed", "stopped", "stopping", "cleanup"].includes(run.state);
  const stop = (run) => stoppable(run) ? `<button type="button" class="btn small danger" data-leader-stop="${esc(run.id)}">${esc(globalThis.CollieI18n?.t("leader.stopTask") ?? "停止任务")}</button>` : "";
  const attentionTone = (run) => run.state === "failed" ? "bad" : ["uncertain", "waiting_human"].includes(run.state) ? "attn" : "";
  const evidenceParts = (run) => [run.note, run.evidence].filter(Boolean);
  const evidence = (run) => {
    const tone = attentionTone(run);
    return evidenceParts(run).map((text) => `<p class="leader-evidence${tone ? ` ${tone}` : ""}">${esc(text)}</p>`).join("");
  };
  const attentionSummary = (run) => {
    const tone = attentionTone(run), text = evidenceParts(run).join(" · ");
    return tone && text ? `<span class="leader-summary ${tone}">${esc(text)}</span>` : "";
  };
  const childrenOf = (run) => runs().filter((child) => child.parent === run.id);
  const childProgress = (run) => {
    const items = childrenOf(run);
    const { completed, total } = run.child_counts || { completed: items.filter((child) => child.state === "completed").length, total: items.length };
    return total ? (globalThis.CollieI18n?.t("leader.childProgress", { done: completed, total }) ?? `${completed} / ${total} 个子会话已完成`) : "";
  };
  function childRows(run) {
    const items = childrenOf(run);
    if (!items.length) return "";
    return `<div class="leader-steps">${items.map((child) => {
      const tag = child.pane ? "a" : "div";
      const link = child.pane ? ` href="#/p/${encodeURIComponent(child.pane)}"` : "";
      return `<${tag} class="leader-step"${link}><span class="leader-step-info">
        <strong>${esc(child.title)}</strong><small>${esc(child.machine_name)}</small></span>${mark(child)}
        ${child.pane ? ico("chevron-right") : ""}</${tag}>`;
    }).join("")}</div>`;
  }
  function workflowRows(run) {
    if (run.primitive !== "/ultracode") return "";
    const progress = run.progress || {};
    const rows = (progress.runs || []).map((step, i) => {
      const counts = Number.isInteger(step.total) ? (globalThis.CollieI18n?.t("leader.wfCounts", { done: step.completed, total: step.total }) ?? `${step.completed} / ${step.total} 项已完成`)
        : (globalThis.CollieI18n?.t("leader.wfCountsOpen", { done: step.completed, started: step.started }) ?? `已完成 ${step.completed} 项 · 已启动 ${step.started} 项`);
      const state = { completed: "completed", failed: "failed", cancelled: "stopped", canceled: "stopped" }[step.state] || "running";
      return `<div class="leader-step"><span class="leader-step-info"><strong>${esc(globalThis.CollieI18n?.t("leader.wfTitle", { n: i + 1 }) ?? `工作流 ${i + 1}`)}</strong>
        <small>${esc(counts)}${step.failed ? esc(globalThis.CollieI18n?.t("leader.wfFailed", { n: step.failed }) ?? ` · ${step.failed} 项失败`) : ""}</small></span>${mark({ state })}</div>`;
    }).join("");
    const msgKey = { waiting: ["leader.wf.waiting", "等待原生工作流"], binding: ["leader.wf.binding", "正在核对工作流归属"], unavailable: ["leader.wf.unavailable", "原生进度暂不可读"], gone: ["leader.wf.gone", "原会话已关闭"] }[progress.state];
    const message = msgKey ? (globalThis.CollieI18n?.t(msgKey[0]) ?? msgKey[1]) : "";
    const observed = progress.state === "unavailable" && progress.observed_at && !progress.observed_at.startsWith("0001") ? (globalThis.CollieI18n?.t("leader.wfObserved", { t: shared.hhmm(progress.observed_at) }) ?? ` · 上次确认 ${shared.hhmm(progress.observed_at)}`) : "";
    return (message ? `<p class="leader-evidence">${esc(message)}${esc(observed)}</p>` : "") +
      (rows ? `<div class="leader-steps">${rows}</div>` : "");
  }
  const viewChat = (run) => `<a class="btn small${run.decision ? " primary" : ""}" href="${entryURL(run.decision || run.card)}">${esc(run.decision ? (globalThis.CollieI18n?.t("leader.goConfirm") ?? "去对话确认") : (globalThis.CollieI18n?.t("leader.viewChat") ?? "查看对话"))}</a>`;
  let detail = "";

  function cardHTML(entry) {
    if (entry.tone === "leader-off") {
      const text = entry.text === "实验性「Leader 模式」未开启。"
        ? (globalThis.CollieI18n?.t("leader.offNotice") ?? entry.text)
        : entry.text;
      return `<div class="event leader-off" data-id="${esc(entry.id)}"><div class="leader-off-card"><div class="leader-off-copy"><span>${esc(text)}</span></div><div class="tp-actions"><button type="button" class="btn small primary" data-leader-guide="${esc(entry.ref)}">${esc(globalThis.CollieI18n?.t("leader.enableSettings") ?? "前往设置开启")}</button></div></div></div>`;
    }
    const run = entry.tone === "leader" && find(entry.ref);
    if (!run) return "";
    const count = childProgress(run);
    const meta = routeHTML(run);
    const pinned = shared.leaderCardPinned?.(entry.id) || false;
    const pinLabel = globalThis.CollieI18n?.t(pinned ? "msg.unpin" : "msg.pin") ?? (pinned ? "取消钉住" : "钉住");
    const pinBadge = pinned ? `<span class="pin-ind">${ico("pin")}<span>${esc(globalThis.CollieI18n?.t("msg.pinned") ?? "已钉住")}</span></span>` : "";
    const pinButton = `<button type="button" class="leader-pin${pinned ? " on" : ""}" data-leader-pin="${esc(entry.id)}" aria-pressed="${pinned}" title="${esc(pinLabel)}" aria-label="${esc(pinLabel)}">${ico("pin")}</button>`;
    return `<div class="leader-message event" data-id="${esc(entry.id)}"><details class="leader-progress" data-leader-card="${esc(run.id)}" data-state="${esc(run.state || "running")}" data-pinned="${pinned}"${expanded.has(run.id) ? " open" : ""}>
      <summary>
        ${pinBadge}
        <span class="leader-head">
          <span class="leader-route">${meta}</span>
          <span class="leader-tail">${count ? `<small class="leader-count">${esc(count)}</small>` : ""}${pinButton}${mark(run)}<span class="leader-chev">${ico("chevron-right")}</span></span>
        </span>
        <strong class="leader-title">${esc(run.title)}</strong>
        ${attentionSummary(run)}
      </summary>
      <div class="leader-progress-body">${evidence(run)}${childRows(run)}${workflowRows(run)}<div class="tp-actions">
        ${run.decision ? viewChat(run) : ""}${session(run)}<button type="button" class="btn small" data-leader-open="${esc(run.id)}">${esc(globalThis.CollieI18n?.t("leader.viewTask") ?? "查看任务")}</button>
      </div></div></details></div>`;
  }

  const TERMINAL_STATES = new Set(["stopped", "failed", "completed"]);
  const isTerminal = (run) => TERMINAL_STATES.has(run.state);
  const terminalAt = (run) => run.finished_at || run.created || "";

  function taskItems(tab = "active", now = new Date()) {
    if (tab !== "active" && tab !== "done") return [];
    const history = tab === "done";
    return runs().filter((run) => {
      if (run.parent || isTerminal(run) !== history) return false;
      return !history || window.collieTasks.inLocalDay(terminalAt(run), now);
    });
  }

  function listHTML(history = false, items = null) {
    const tab = typeof history === "string" ? history : history ? "done" : "active";
    const shown = Array.isArray(items) ? items : taskItems(tab);
    if (!shown.length) return "";
    const isHistory = tab === "done";
    return `<section class="tp-group leader-task-list">
      <div class="tp-group-head">${esc(isHistory ? (globalThis.CollieI18n?.t("leader.modeHistory") ?? "Leader 模式历史") : (globalThis.CollieI18n?.t("leader.modeTitle") ?? "Leader 模式"))} <small>${shown.length}</small></div>
      ${shown.map((run) => {
        const count = childProgress(run);
        return `<div class="tp-item">
        <div class="tp-top"><button type="button" class="tp-name" data-leader-open="${esc(run.id)}">${esc(run.title)}</button>${mark(run)}</div>
        <div class="leader-meta">${routeHTML(run)}${count ? `<span class="leader-count">${esc(count)}</span>` : ""}</div>
      </div>`;
      }).join("")}</section>`;
  }

  function detailHTML(controls, pinHint) {
    const run = find(detail);
    if (!run) return "";
    const count = childProgress(run);
    return `<section aria-labelledby="leader-detail-title">
      <header class="tp-header leader-detail-head">
        <div class="leader-detail-controls">
          <button type="button" class="icon-btn" data-leader-back aria-label="${esc(globalThis.CollieI18n?.t("leader.backToList") ?? "返回任务列表")}">${ico("chevron-left")}</button>
          ${controls}
        </div>
        <div class="leader-detail-heading"><h3 id="leader-detail-title" tabindex="-1">${esc(run.title)}</h3>${mark(run)}</div>
        ${pinHint}
      </header>
      <div class="leader-detail-body"><div class="leader-meta">${routeHTML(run)}${count ? `<span class="leader-count">${esc(count)}</span>` : ""}</div>${evidence(run)}${childRows(run)}${workflowRows(run)}
        <div class="tp-actions">${viewChat(run)}${session(run)}${stop(run)}</div>
      </div></section>`;
  }

  function setDetail(id = "") {
    const changed = detail !== id;
    detail = id;
    return changed;
  }

  document.addEventListener("toggle", (event) => {
    const id = event.target.dataset?.leaderCard;
    if (!id) return;
    if (event.target.open) expanded.add(id);
    else expanded.delete(id);
  }, true);

  document.addEventListener("click", async (event) => {
    const chat = event.target.closest('a[href^="#/collie?entry="]');
    if (chat && chat.closest("#task-panel") && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
      event.preventDefault();
      event.stopPropagation();
      shared.openLeaderChat(chat.getAttribute("href"));
      return;
    }
    const button = event.target.closest("button");
    if (!button) return;
    if (button.dataset.leaderPin) {
      event.preventDefault();
      event.stopPropagation();
      const pressed = button.getAttribute("aria-pressed") === "true";
      await shared.leaderPinIntent?.(button.dataset.leaderPin, !pressed);
    } else if (button.dataset.leaderOpen) {
      event.stopPropagation();
      shared.openTaskLeader(button.dataset.leaderOpen);
      shared.$("#leader-detail-title")?.focus({ preventScroll: true });
    } else if (button.hasAttribute("data-leader-back")) {
      event.stopPropagation();
      const id = detail;
      if (history.state?.taskPanel?.leader === id) { history.back(); return; }
      setDetail();
      shared.renderTaskPanel();
      shared.taskPanel.querySelector(`[data-leader-open="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });
    } else if (button.dataset.leaderStop) {
      const run = find(button.dataset.leaderStop);
      if (!run || !await shared.ask({ title: globalThis.CollieI18n?.t("leader.stopConfirm") ?? "停止任务？", text: run.title, ok: globalThis.CollieI18n?.t("leader.stopTask") ?? "停止任务", warn: true })) return;
      try {
        await shared.api("/api/super/leaders/" + encodeURIComponent(run.id) + "/stop", { body: {} });
      } catch (err) { shared.toast(err.message, "attn"); }
    }
  }, true);
});
