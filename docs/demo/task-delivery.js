(() => {
  "use strict";
  const tx = (k, zh, v) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const svg = window.duomuIcons.svg;
  let markdown;
  const { home, entryLink, deliveryLink, deliveryPrefix } = duomuMainRoute;
  const chatRoute = () => location.hash === home || entryLink.test(location.hash) || deliveryLink.test(location.hash);
  function deliveryPath(hash) {
    const value = hash.slice(deliveryPrefix.length);
    if (value.includes("&")) return "";
    let path;
    try { path = decodeURIComponent(value); } catch { return ""; }
    return path.startsWith("tasks/") && !/[\p{Cc}\\]/u.test(path) && !path.split("/").includes("..") ? path : "";
  }


  function action() {
    return `<button type="button" class="chip tp-chip" data-task-delivery aria-haspopup="dialog" aria-controls="task-delivery">${tx("task.viewDelivery", "查看交付")}</button>`;
  }

  const diffEndpoint = (path) => "/api/super/task/delivery/diff?" + new URLSearchParams({ path });
  const artifactMachine = (file, machine) => file.machine ?? (file.snapshot ? "" : machine || "");

  function artifactsForHead(artifacts, head, machine) {
    if (!head || !artifacts) return artifacts;
    const origin = (file) => JSON.stringify([artifactMachine(file, machine), file.path]);
    const newest = new Map();
    artifacts.forEach((file, index) => {
      if (file.version && file.version !== head) return;
      const key = origin(file), previous = newest.get(key), older = artifacts[previous];
      const captured = Date.parse(file.captured) || 0, before = Date.parse(older?.captured) || 0;
      if (!older || !file.version || (older.version && (captured > before || (captured === before && older.old)))) {
        newest.set(key, index);
      }
    });
    return artifacts.map((file, index) => file.version
      ? { ...file, old: file.version !== head || newest.get(origin(file)) !== index } : file);
  }

  function deliveryTargetHead(result) {
    return String(result?.pr?.head || result?.head || result?.change?.head || result?.branch?.sha || "").trim();
  }

  function classifyDeliveryArtifact(file, targetHead) {
    return file && !file.old && file.version && targetHead && file.version === targetHead ? "verifiable" : "stale_or_unknown";
  }

  function classifyDeliveryChange(change, targetHead) {
    if (!change) return "";
    return targetHead && (!change.head || change.head === targetHead) ? "verifiable" : "stale_or_unknown";
  }

  function summarizeDeliveryBasis(result, meta) {
    const targetHead = deliveryTargetHead(result);
    const reportText = String(meta?.reportText || "").trim();
    const artifacts = Array.isArray(result?.artifacts) ? result.artifacts : [];
    const external = Array.isArray(result?.external_artifacts) ? result.external_artifacts : [];
    const { change, pr, branch } = result || {};
    const changeBasis = classifyDeliveryChange(change, targetHead);
    const hasRemoteCode = (pr?.status !== "unavailable" && pr?.head) || branch?.sha;
    const staleItems = [], unknownItems = [];
    let verifiable = 0;
    function count(basis, name, version, old) {
      if (basis === "verifiable") verifiable++;
      else if (old || (version && targetHead && version !== targetHead)) staleItems.push({ name, reason: "old" });
      else unknownItems.push({ name, reason: "unknown" });
    }
    if (change) count(changeBasis, change.title || tx("deliv.codeChanges", "代码改动"), change.head, change.old);
    // A current local diff and its remote revision represent one code delivery.
    if (hasRemoteCode && changeBasis !== "verifiable") verifiable++;
    for (const file of artifacts) count(classifyDeliveryArtifact(file, targetHead), file?.name, file?.version, file?.old);
    for (const a of external) count(classifyDeliveryArtifact(a, targetHead),
      a?.name || a?.canonical_url || tx("deliv.larkArtifacts", "飞书产物"), a?.version, a?.old);
    const staleOrUnknown = staleItems.length + unknownItems.length;
    const reportOnly = !verifiable && (reportText || (!artifacts.length && !external.length && !change)) ? 1 : 0;
    return { verifiable, reportOnly, staleOrUnknown, hasGaps: reportOnly > 0 || staleOrUnknown > 0,
      targetHead, reportText, staleItems, unknownItems };
  }

  function snippet(text, limit) {
    const chars = Array.from(text.trim().replace(/\s*[\r\n]+\s*/g, " "));
    return chars.length > limit ? chars.slice(0, limit).join("").trimEnd() + "…" : chars.join("");
  }

  function buildGapDraftText({ title, summary, filter = "all" }) {
    const lines = [];
    if ((filter === "all" || filter === "report_only") && summary.reportOnly) {
      lines.push(summary.reportText
        ? tx("deliv.draftReportOnlyDetail", "- 只有汇报（缺本版可核对材料）：「{snippet}」", { snippet: snippet(summary.reportText, 80) })
        : tx("deliv.draftReportOnly", "- 当前只有汇报陈述，缺少本版可核对材料。"));
    }
    if ((filter === "all" || filter === "stale_or_unknown") && summary.staleOrUnknown) {
      const all = [...summary.staleItems, ...summary.unknownItems];
      const items = all.slice(0, 4).map(({ name, reason }) => {
        const tag = reason === "old" ? tx("deliv.draftOldTag", "旧版") : tx("deliv.draftUnknownTag", "版本未知");
        return (name || tx("deliv.kind.file", "文件")) + " (" + tag + ")";
      });
      if (all.length > 4) items.push(tx("deliv.draftMoreItems", "等 {n} 项", { n: all.length - 4 }));
      lines.push(tx("deliv.draftStaleOrUnknown", "- 旧版或版本未知的材料：{items}。", { items: items.join(", ") }));
    }
    if (!lines.length) return "";
    return [tx("deliv.draftHeader", "关于「{title}」的交付依据核对：", { title: title?.trim() || tx("collie.deliveryTitle", "交付") }),
      ...lines, tx("deliv.draftFooter", "请补充当前目标版本对应的可核对材料或说明依据。")].join("\n").trim();
  }

  function basisLabel(kind) {
    if (kind === "verifiable") return tx("deliv.basis.verifiable", "本版可核对");
    if (kind === "report_only") return tx("deliv.basis.reportOnly", "只有汇报");
    return tx("deliv.basis.staleOrUnknown", "旧版或版本未知");
  }

  const basisIcons = { verifiable: "link", report_only: "message-square-text", stale_or_unknown: "history" };

  function basisBadge(kind, esc) {
    const aria = kind === "verifiable" ? tx("deliv.basis.verifiableAria", "已绑定当前版本，可定位核对（内容准确性仍需核实）")
      : kind === "report_only" ? tx("deliv.basis.reportOnlyAria", "仅有文字汇报陈述，缺少本版可核对材料")
      : tx("deliv.basis.staleOrUnknownAria", "材料属于旧版本、未绑定版本或与当前目标版本不一致");
    return `<span class="task-delivery-basis is-${kind}" aria-label="${esc(aria)}" title="${esc(aria)}">${svg(basisIcons[kind])}<span>${esc(basisLabel(kind))}</span></span>`;
  }

  function basisOverview(summary, esc) {
    const ask = tx("deliv.askGapsAria", "将缺口放入主会话草稿，不会自动发送");
    function count(kind, n, label = basisLabel(kind)) {
      const caption = esc(label + " " + n);
      if (!n || kind === "verifiable") return `<span class="task-delivery-count is-${n ? "verifiable" : "muted"}">${caption}</span>`;
      return `<button type="button" class="task-delivery-gap-chip is-${kind}" data-delivery-ask-gap="${kind}" title="${esc(ask)}" aria-label="${esc(label + " " + n + " — " + ask)}">${svg(basisIcons[kind])}<span>${caption}</span></button>`;
    }
    const counts = [count("verifiable", summary.verifiable), count("report_only", summary.reportOnly),
      count("stale_or_unknown", summary.staleOrUnknown, tx("deliv.basis.staleShort", "旧版/未知"))];
    return `<div class="task-delivery-overview" role="group" aria-label="${esc(tx("deliv.overviewAria", "交付依据概览"))}">
      <div class="task-delivery-overview-counts">${counts.join('<span class="task-delivery-sep" aria-hidden="true">·</span>')}</div>
      ${summary.hasGaps ? `<button type="button" class="btn small" data-delivery-ask-gaps aria-label="${esc(ask)}">${esc(tx("deliv.askGaps", "补问缺口"))}</button>` : ""}</div>`;
  }

  function larkAnchorLabel(raw, location) {
    return window.duomuLarkCore?.anchorLabel(raw, location) || "";
  }

  function externalArtifactsSection(external, esc, targetHead) {
    if (!Array.isArray(external) || !external.length) return "";
    const kindLabel = (a) => window.duomuLarkCore?.kindLabel(a.kind || a.external_type, tx)
      || a.name || tx("deliv.larkArtifacts", "飞书产物");
    const items = external.map((a) => {
      // The same Feishu artwork as the inbox, the chat's cards and the reader.
      const kind = String(a.kind || a.external_type || "");
      const icon = window.duomuLarkDocIcons?.svg(kind) || svg(/sheet|bitable/.test(kind) ? "table-2" : "file-text");
      const shares = (a.shares || []).map((s) => {
        const anchor = larkAnchorLabel(s.url, null);
        const label = anchor || tx("deliv.larkRead", "阅读正文");
        return `<button type="button" class="chip tp-chip lk-delivery-share" data-delivery-lark
            data-tab-url="${esc(s.browser_url || s.url || "")}" data-lark-artifact="${esc(a.id)}" data-lark-share="${esc(s.id)}" title="${esc(s.url || "")}">
            ${icon}<span>${esc(label)}</span>${svg("chevron-right")}</button>`;
      }).join("");
      return `<li class="lk-delivery-artifact">
        <div class="lk-delivery-head">${icon}<span><small>${esc(kindLabel(a))}</small>
          <strong>${esc(a.name || a.canonical_url || "")}</strong></span>${basisBadge(classifyDeliveryArtifact(a, targetHead), esc)}</div>
        <div class="lk-delivery-shares">${shares}</div>
      </li>`;
    }).join("");
    return `<section class="task-delivery-artifacts lk-delivery" aria-labelledby="task-delivery-lark">
      <h4 id="task-delivery-lark">${esc(tx("deliv.larkArtifacts", "飞书产物"))}</h4>
      <ul>${items}</ul>
    </section>`;
  }

  function create(panel, { api, busy, esc, openPR, openDiff, openArtifact, fileHref, reopenPanel, draftGap }) {
    const sheet = document.querySelector("#task-delivery");
    const close = sheet.querySelector("[data-delivery-close]");
    const contents = sheet.querySelector(".task-delivery-body");
    const app = document.querySelector("#app");
    let active = null, reading = null, closingForDraft = false;
    const reader = new MutationObserver(() => {
      if (app.classList.contains("has-file")) return;
      reader.disconnect();
      const opened = reading;
      reading = null;
      if (!active || !chatRoute()) { reset(); return; }
      sheet.showModal();
      opened?.focus({ preventScroll: true });
    });
    const endpoint = (path) => "/api/super/task/delivery?" + new URLSearchParams({ path });

    function draw(result) {
      active.result = result;
      active.version = result?.version ?? 0;
      const glyph = (name = "git-pull-request", off = false) => {
        const icon = svg(name);
        return `<span class="task-delivery-glyph">${off ? icon.replace("</svg>",
          '<path class="task-delivery-slash-bg" d="m3 3 18 18"/><path d="m3 3 18 18"/></svg>') : icon}</span>`;
      };
      const bind = (off = false, unavailable = false) => {
        const label = unavailable ? tx("deliv.rebindPR", "重新绑定 GitHub PR") : off ? tx("deliv.noBranchPR", "当前分支无 PR，点击可手动绑定") : tx("deliv.noPR", "暂无关联 PR，点击可手动绑定");
        return `<button type="button" class="task-delivery-state" data-delivery-link aria-controls="task-delivery-link" aria-expanded="false">${glyph("git-pull-request", off)}<span>${esc(label)}</span></button>
          <form id="task-delivery-link" class="task-delivery-link" hidden>
            <label class="input-hit"><input type="url" id="task-delivery-url" aria-label="${esc(tx("deliv.prUrlAria", "GitHub PR 链接"))}" placeholder="${esc(tx("deliv.prUrlPlaceholder", "PR 链接"))}" value="${esc(result?.candidate || "")}" required></label>
            <button class="btn small" type="submit">${esc(tx("deliv.bind", "绑定"))}</button>
            <p class="form-error" role="alert" hidden></p>
          </form>`;
      };
      if (!result) {
        contents.innerHTML = `<p class="task-delivery-state muted" role="status">${esc(tx("deliv.loading", "正在读取交付…"))}</p>`;
        return;
      }
      if (result.status === "error") {
        contents.innerHTML = `<p class="task-delivery-state" role="alert">${esc(tx("deliv.err", "无法读取交付，请重试。"))}</p><button type="button" class="btn small" data-delivery-retry>${esc(tx("common.retry", "重试"))}</button>`;
        return;
      }
      const { pr, branch, change, artifacts = [], external_artifacts = [] } = result;
      const summary = summarizeDeliveryBasis(result, active.meta);
      let prSummary = "";
      if (pr) {
        const title = pr.title || "GitHub PR";
        // Keep the last title word and the PR number together on a wrap.
        const split = title.lastIndexOf(" ") + 1;
        const tail = split || title.length - Array.from(title).at(-1).length;
        prSummary = `<button type="button" class="task-delivery-row" data-delivery-pr data-tab-url="${esc(pr.url || "")}">
          ${glyph()}<span><strong>${esc(title.slice(0, tail))}</strong><span class="task-delivery-pr-tail"><strong>${esc(title.slice(tail))}</strong>&nbsp;<small>·&nbsp;${esc(pr.repository)}&nbsp;#${pr.number}</small></span></span>
          ${svg("chevron-right")}</button>${pr.status === "unavailable" ? bind(false, true) : ""}`;
      } else {
        prSummary = branch ? `<div class="task-delivery-branch">
          ${glyph("git-branch")}<div><div class="task-delivery-branch-head"><strong>${esc(branch.name)}</strong>
          <small class="task-delivery-branch-status">${esc(branch.merged ? tx("deliv.mergedInto", "已合入 {branch}", { branch: branch.merged }) : tx("deliv.pushed", "已推送"))}</small></div>
          <div class="task-delivery-commit"><code title="${esc(branch.sha)}">${esc(branch.sha.slice(0, 7))}</code><span>${esc(branch.title)}</span></div></div>
        </div>` : "";
        prSummary += bind(result.status === "none");
      }
      const kinds = {
        html: [tx("deliv.kind.html", "交互稿"), "presentation"], image: [tx("deliv.kind.image", "图片"), "smartphone"],
        document: [tx("deliv.kind.document", "文档"), "file-text"], file: [tx("deliv.kind.file", "文件"), "file"], change: [tx("deliv.kind.change", "改动"), "file-text"],
        report: [tx("deliv.kind.report", "验收报告"), "list-checks"], screenshot: [tx("deliv.kind.screenshot", "截图"), "smartphone"],
      };
      function row(file, attr, basis) {
        const [kind, icon] = kinds[file.kind] || kinds.file;
        const name = file.version ? file.name.replace(/\.[^.]+$/, "") : file.name;
        const version = file.version ? `<code title="${esc(file.version)}">${esc(file.version.slice(0, 7))}</code>` : "";
        return `<li><button type="button" class="task-delivery-row task-delivery-artifact" ${attr} title="${esc(file.path || file.name)}">
          ${glyph(icon)}<span><small>${esc(kind)}</small><span class="task-delivery-artifact-title"><strong>${esc(name)}</strong>
          ${version}${file.old ? `<span class="task-delivery-old">${esc(tx("deliv.old", "旧"))}</span>` : ""}${basisBadge(basis, esc)}</span></span>${svg("chevron-right")}
        </button></li>`;
      }
      const current = [], evidence = [], previous = [];
      artifacts.forEach((file, index) => {
        const group = file.old ? previous : file.version ? evidence : current;
        group.unshift(row(file, `data-delivery-file="${index}" data-tab-url="${esc(fileHref?.(file.snapshot || file.path, artifactMachine(file, result.machine)) || "")}"`, classifyDeliveryArtifact(file, summary.targetHead)));
      });
      if (change) current.unshift(row({ kind: "change", name: change.title || tx("deliv.codeChanges", "代码改动") }, "data-delivery-diff", classifyDeliveryChange(change, summary.targetHead)));
      const rows = [...current, ...evidence].join("");
      const old = previous.length ? `<details class="task-delivery-history"><summary>${esc(tx("deliv.oldEvidence", "旧版证据"))} <span class="muted">${esc(tx("deliv.countItems", "{n} 项", { n: previous.length }))}</span></summary>
        <ul>${previous.join("")}</ul></details>` : "";
      const lark = externalArtifactsSection(external_artifacts, esc, summary.targetHead);
      const regular = rows || old ? `<section class="task-delivery-artifacts" aria-labelledby="task-delivery-files">
        <h4 id="task-delivery-files">${esc(tx("deliv.latestArtifacts", "最新成果"))}</h4>${rows ? `<ul>${rows}</ul>` : ""}
        ${old}
      </section>` : "";
      const empty = !regular && !lark ? `<p class="task-delivery-artifacts task-delivery-empty">${esc(tx("deliv.empty", "本轮暂无可打开的成果"))}</p>` : "";
      const reportHeading = esc(tx("deliv.reportHeading", "当前汇报"));
      const report = summary.reportOnly && summary.reportText ? `<section class="task-delivery-report" aria-label="${reportHeading}">
        <div class="task-delivery-report-head">${basisBadge("report_only", esc)}<strong>${reportHeading}</strong></div>
        <p>${esc(snippet(summary.reportText, 180))}</p></section>` : "";
      contents.innerHTML = basisOverview(summary, esc) + prSummary + report + regular + lark + empty;
      // An explicit empty array is the hub's disabled/uninstalled gate: drop
      // any reader body and labels immediately; null/omitted means no report.
      if (Array.isArray(result.external_artifacts)) {
        window.duomuLarkReader?.applyExternalArtifacts?.(result.external_artifacts);
      }
    }

    async function open(path, title, panelState, onClose, meta) {
      active?.abort.abort();
      const entry = { path, title, panelState, onClose, meta, abort: new AbortController() };
      closingForDraft = false;
      active = entry;
      sheet.querySelector(".sheet-note").textContent = title;
      draw();
      if (!sheet.open) sheet.showModal();
      try {
        const result = await api(endpoint(path), { hub: false, signal: entry.abort.signal });
        if (active !== entry || !sheet.open) return;
        draw(result);
      } catch (err) {
        if (active !== entry || !sheet.open) return;
        if (onClose && !panelState) {
          reset();
          onClose(err);
        } else draw({ status: "error" });
      }
    }

    function reset() {
      closingForDraft = false;
      reader.disconnect();
      reading = null;
      active?.abort.abort();
      active = null;
      if (sheet.open) sheet.close();
    }

    close.addEventListener("click", () => sheet.close());
    if (!("closedBy" in sheet)) {
      const onBackdrop = (e) => {
        if (e.target !== sheet) return false;
        const { left, right, top, bottom } = sheet.getBoundingClientRect();
        return e.clientX < left || e.clientX > right || e.clientY < top || e.clientY > bottom;
      };
      let pressedBackdrop = false;
      sheet.addEventListener("pointerdown", (e) => { pressedBackdrop = e.button === 0 && onBackdrop(e); });
      sheet.addEventListener("click", (e) => {
        if (pressedBackdrop && onBackdrop(e)) sheet.close();
        pressedBackdrop = false;
      });
    }
    sheet.addEventListener("keydown", (e) => { if (e.key === "Escape") e.stopPropagation(); });
    sheet.addEventListener("close", () => {
      if (!active || sheet.open) return;
      if (closingForDraft) {
        const { onClose } = active;
        reset();
        onClose?.(undefined, { forDraft: true });
        return;
      }
      if (reading) return;
      const { path, panelState, onClose } = active;
      reset();
      if (!chatRoute()) return;
      if (panel.hidden) reopenPanel(panelState);
      panel.querySelector(`[data-task="${CSS.escape(path)}"] [data-task-delivery]`)?.focus({ preventScroll: true });
      onClose?.();
    });

    contents.addEventListener("click", (e) => {
      const gapBtn = e.target.closest("[data-delivery-ask-gaps], [data-delivery-ask-gap]");
      if (gapBtn) {
        const entry = active;
        if (!entry?.result || !draftGap) return;
        const filter = gapBtn.dataset.deliveryAskGap || "all";
        const summary = summarizeDeliveryBasis(entry.result, entry.meta);
        const text = buildGapDraftText({ title: entry.title, summary, filter });
        if (!text) return;
        const closeForDraft = () => {
          if (active !== entry || closingForDraft || reading) return false;
          if (sheet.open) {
            closingForDraft = true;
            sheet.close();
          } else {
            reset();
            entry.onClose?.(undefined, { forDraft: true });
          }
          return true;
        };
        return draftGap(text, { path: entry.path, title: entry.title, filter, closeForDraft });
      }
      if (active && e.target.closest("[data-delivery-retry]")) {
        const { path, title, panelState, onClose, meta } = active;
        return open(path, title, panelState, onClose, meta);
      }
      const link = e.target.closest("[data-delivery-link]");
      if (link) {
        const form = contents.querySelector("form");
        form.hidden = !form.hidden;
        link.setAttribute("aria-expanded", String(!form.hidden));
        if (!form.hidden) form.querySelector("input").focus();
      }
      if (!active?.result) return;
      const larkBtn = e.target.closest("[data-delivery-lark]");
      if (larkBtn) {
        const external = active.result.external_artifacts || [];
        const artifact = external.find((a) => a.id === larkBtn.dataset.larkArtifact);
        const share = artifact?.shares?.find((s) => s.id === larkBtn.dataset.larkShare);
        if (!artifact || !share) return;
        const taskPath = active.path;
        // Capture the source task row before the dialog hides, so closing the
        // reader can fill only the gap that brings it back into view.
        const taskRow = panel.querySelector(`[data-task="${CSS.escape(taskPath)}"] [data-task-delivery]`);
        // Close the delivery dialog first so its close handler restores focus
        // to the task list; the reader then opens beside the conversation.
        sheet.close();
        window.duomuLarkReader?.openTask({
          task: taskPath, artifact: artifact.id, share: share.id, shareMeta: share,
          opener: taskRow || larkBtn,
        });
        return;
      }
      const { pr, change, artifacts = [], machine } = active.result;
      const prRow = e.target.closest("[data-delivery-pr]");
      const fileRow = e.target.closest("[data-delivery-file]");
      const diffRow = e.target.closest("[data-delivery-diff]");
      const file = artifacts[fileRow?.dataset.deliveryFile];
      if (!(prRow && pr) && !(diffRow && change) && !file) return;
      reading = prRow || diffRow || fileRow;
      sheet.close();
      reader.observe(app, { attributes: true, attributeFilter: ["class"] });
      if (prRow) openPR(active.path, pr);
      else if (diffRow) openDiff(active.path, change);
      else openArtifact(file.snapshot || file.path, artifactMachine(file, machine));
    });

    contents.addEventListener("submit", async (e) => {
      e.preventDefault();
      const form = e.target, entry = active;
      const submit = form.querySelector("button"), error = form.querySelector(".form-error");
      if (!entry || submit.disabled) return;
      error.hidden = true;
      submit.disabled = true;
      busy(submit);
      try {
        const url = form.querySelector("input").value.trim();
        const result = await api(endpoint(entry.path), { hub: false, body: { url, version: entry.version }, signal: entry.abort.signal });
        if (active !== entry || !sheet.open) return;
        const head = result.pr?.head;
        const artifacts = artifactsForHead(entry.result?.artifacts, head, entry.result?.machine);
        draw({ external_artifacts: entry.result?.external_artifacts, ...result, artifacts, machine: entry.result?.machine, change: entry.result?.change });
        globalThis.duomuSheetGuard?.resetSheetEdits(sheet);
        contents.querySelector("[data-delivery-pr]")?.focus();
      } catch (err) {
        if (active === entry && sheet.open) {
          error.textContent = err.message;
          error.hidden = false;
        }
      } finally {
        submit.disabled = false;
        busy(submit, false);
      }
    });

    return { open, reset, endpoint };
  }

  function prHTML(pr, esc, dark) {
    const statusMap = {
      open: tx("deliv.pr.open", "开放中"),
      closed: tx("deliv.pr.closed", "已关闭"),
      merged: tx("deliv.pr.merged", "已合并"),
      draft: tx("deliv.pr.draft", "草稿"),
    };
    const status = statusMap[pr.status] || "";
    const docLang = globalThis.DuomuI18n?.isEn?.() ? "en" : "zh-CN";
    const descLbl = esc(tx("deliv.pr.desc", "说明"));
    markdown ||= window.duomuMarkdown.createRenderer({ externalContent: true, detectCodeLang: () => null });
    const body = pr.body && markdown(pr.body.replace(/<!--[^]*?-->/g, ""))
      .replace(/<li>\[([ xX])\]\s*/g, (_, mark) => `<li class="task"><input type="checkbox" disabled${mark.trim() ? " checked" : ""}> `);
    return `<!doctype html><html lang="${docLang}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><style>
      :root { color-scheme: ${dark ? "dark" : "light"}; color: CanvasText; background: Canvas; font: 14px/1.6 system-ui, sans-serif; }
      body { padding: 16px; overflow-wrap: anywhere; }
      h1 { font-size: 1.35em; line-height: 1.3; margin: 0 0 10px; }
      .status { display: inline-block; border-radius: 999px; background: color-mix(in srgb, CanvasText 9%, Canvas); padding: 2px 9px; font-size: .9em; }
      .meta { margin: 10px 0; }
      code { padding: 2px 4px; border-radius: 4px; background: color-mix(in srgb, CanvasText 7%, Canvas); }
      pre { padding: 10px; overflow: auto; background: color-mix(in srgb, CanvasText 7%, Canvas); }
      pre code { padding: 0; background: none; }
      hr { border: 0; border-top: 1px solid color-mix(in srgb, CanvasText 16%, Canvas); }
      .description > h2 { font-size: 1.12em; }
      .description .task { list-style: none; }
      table { display: block; max-width: 100%; overflow: auto; border-collapse: collapse; }
      td, th { padding: 4px 8px; border: 1px solid color-mix(in srgb, CanvasText 16%, Canvas); }
      </style></head><body><h1>${esc(pr.title || "GitHub PR")}</h1>
      ${status ? `<span class="status">${esc(status)}</span>` : ""}
      <p class="meta">${esc(tx("deliv.pr.branch", "分支"))} <code>${esc(pr.base)}</code> ← <code>${esc(pr.head_ref)}</code></p>
      <p class="meta">${esc(tx("deliv.pr.commit", "提交"))} <code>${esc(pr.head?.slice(0, 7))}</code></p>
      <p>${esc(tx("deliv.pr.files", "{n} 个文件", { n: pr.files }))} · +${esc(pr.additions)} −${esc(pr.deletions)}</p>
      ${body ? `<hr><section class="description" aria-label="${descLbl}"><h2>${descLbl}</h2>${body}</section>` : ""}</body></html>`;
  }

  window.duomuTaskDelivery = { action, create, deliveryLink, deliveryPath, diffEndpoint, prHTML, artifactsForHead,
    deliveryTargetHead, classifyDeliveryArtifact, classifyDeliveryChange, summarizeDeliveryBasis, buildGapDraftText };
})();
