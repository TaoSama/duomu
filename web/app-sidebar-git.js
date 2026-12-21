duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get sessionGitHTML() { return sessionGitHTML; },
    get sessionWorktreeHTML() { return sessionWorktreeHTML; },
    get formatPRCI() { return formatPRCI; },
    get pickPrimaryPR() { return pickPrimaryPR; },
    get workerEngMeta() { return workerEngMeta; },
    get summarizeTaskEng() { return summarizeTaskEng; },
  };

  const prIcons = new Map([
    ["open", "git-pull-request"], ["merged", "git-merge"],
    ["closed", "git-pull-request-closed"], ["draft", "git-pull-request-draft"],
  ]);
  const PR_URL_RE = /^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/[1-9]\d*$/;
  const CI_PRIORITY = { fail: 4, unknown: 3, running: 2, ok: 1 };
  const PR_STATE_PRIORITY = { open: 3, draft: 2, merged: 1, closed: 0 };

  const tx = (key, fallback, vars) => globalThis.DuomuI18n?.t?.(key, vars) ?? fallback.replace(/\{(\w+)\}/g, (_, k) => vars?.[k] ?? "");

  function validPRs(git) {
    return (git?.prs || []).filter((pr) => prIcons.has(pr.state) && PR_URL_RE.test(pr.url));
  }

  function formatPRCI(ci) {
    if (!ci || !ci.state) return null;
    const stale = !!ci.stale;
    const wrap = (state, label) => stale
      ? { state, stale: true, label: tx("pr.ciStale", "{label}（未刷新）", { label }) }
      : { state, label };
    if (ci.state === "fail") {
      const n = Number(ci.failed) > 0 ? Number(ci.failed) : 1;
      return wrap("fail", tx("pr.ciFail", "CI {n} 失败", { n }));
    }
    if (ci.state === "running") {
      const total = Number(ci.total) || 0;
      if (total <= 0) return null;
      return wrap("running", tx("pr.ciRunning", "CI {passed}/{total}", { passed: Number(ci.passed) || 0, total }));
    }
    if (ci.state === "ok") {
      const total = Number(ci.total) || 0;
      if (total <= 0) return null;
      return wrap("ok", tx("pr.ciOk", "CI {passed}/{total}", { passed: Number(ci.passed) || total, total }));
    }
    if (ci.state === "unknown") {
      return { state: "unknown", label: tx("pr.ciUnknown", "CI 未取到") };
    }
    return null;
  }

  function formatDiffText(pr) {
    const add = Number(pr?.additions) || 0;
    const del = Number(pr?.deletions) || 0;
    if (add <= 0 && del <= 0) return "";
    return `+${add} -${del}`;
  }

  function ciPriority(fmt) {
    if (!fmt) return 0;
    if (fmt.stale && fmt.state === "ok") return CI_PRIORITY.unknown;
    return CI_PRIORITY[fmt.state] || 0;
  }

  function worstCIState(prs) {
    let best = null;
    let bestRank = 0;
    for (const pr of prs) {
      const fmt = formatPRCI(pr.ci);
      if (!fmt) continue;
      const rank = ciPriority(fmt);
      if (rank > bestRank) {
        bestRank = rank;
        best = fmt;
      }
    }
    return best;
  }

  function pickPrimaryPR(prs) {
    if (!Array.isArray(prs) || !prs.length) return null;
    let chosen = prs[0];
    const score = (pr) => {
      const st = PR_STATE_PRIORITY[pr.state] ?? 0;
      const ci = ciPriority(formatPRCI(pr.ci));
      return st * 10 + ci;
    };
    let bestScore = score(chosen);
    for (let i = 1; i < prs.length; i++) {
      const s = score(prs[i]);
      if (s > bestScore) {
        bestScore = s;
        chosen = prs[i];
      }
    }
    return chosen;
  }

  function resolveMachineInfo(machineId) {
    const id = machineId || "";
    const list = shared.state?.machines || [];
    const found = list.find((m) => (m.id || "") === id);
    if (found) {
      const isMac = /^darwin\b/i.test(found.os || "");
      return {
        name: found.name || id || (globalThis.DuomuI18n?.t("side.localMachine") ?? "本机"),
        icon: isMac ? "laptop" : "server",
      };
    }
    if (id) return { name: id, icon: "server" };
    return null;
  }

  function workerEngMeta(w) {
    if (!w) return null;
    const pane = shared.liveWorkerPane?.(w) || null;
    const hist = !pane ? (shared.workerHist?.(w.name, w.created_at) || null) : null;
    const git = pane?.git || hist?.git || w.git || null;
    const hasMachineField = pane?.machine !== undefined || hist?.machine !== undefined || w.machine !== undefined;
    const machineId = pane?.machine ?? hist?.machine ?? w.machine ?? "";
    const machine = hasMachineField ? resolveMachineInfo(machineId) : null;
    const prs = validPRs(git);
    const pr = pickPrimaryPR(prs);
    const ci = pr ? formatPRCI(pr.ci) : null;
    const add = Number(pr?.additions) || 0;
    const del = Number(pr?.deletions) || 0;
    const hasDiff = add > 0 || del > 0;
    if (!machine && !pr) return null;
    return {
      machine: machine?.name || "",
      machIcon: machine?.icon || "server",
      pr: pr ? { number: pr.number, state: pr.state, url: pr.url, title: pr.title || "", icon: prIcons.get(pr.state) || "git-pull-request" } : null,
      ci,
      add: hasDiff ? add : 0,
      del: hasDiff ? del : 0,
      hasDiff,
      blocked: (shared.workerStatus?.(w) || w.status) === "blocked",
    };
  }

  function summarizeTaskEng(ws) {
    if (!Array.isArray(ws) || !ws.length) return null;
    const metas = [];
    for (const w of ws) {
      const m = workerEngMeta(w);
      if (m) metas.push(m);
    }
    if (!metas.length) return null;
    // Priority: CI fail > blocked / CI unknown / stale ok > CI running > CI ok > PR > machine
    const urgency = (m) => {
      if (m.ci?.state === "fail") return 50;
      if (m.blocked || m.ci?.state === "unknown" || (m.ci?.stale && m.ci.state === "ok")) return 40;
      if (m.ci?.state === "running") return 30;
      if (m.ci?.state === "ok") return 20;
      if (m.pr) return 10;
      return 1;
    };
    let best = metas[0];
    let bestRank = urgency(best);
    for (let i = 1; i < metas.length; i++) {
      const r = urgency(metas[i]);
      if (r > bestRank) {
        bestRank = r;
        best = metas[i];
      }
    }
    return { ...best, extra: metas.length - 1 };
  }

  const tag = (cls, icon, label, title) =>
    `<span class="session-git-tag ${cls}" role="img" aria-label="${shared.esc(title)}">${duomuIcons.svg(icon)}${label ? `<span>${shared.highlightSide(label)}</span>` : ""}</span>`;
  // A worktree named like its branch shows only its icon before the branch.
  const namedLikeBranch = (git) => git.branch === git.worktree || !!git.branch?.endsWith("/" + git.worktree);
  // Any other linked worktree is named at the start of the subtitle, so the
  // badge line keeps its width for the branch.
  const worktreeInSub = (git) => !git.main_worktree && !!git.worktree && !namedLikeBranch(git);
  function sessionWorktreeHTML(git) {
    return worktreeInSub(git) ? tag("git-wt sub-wt", "folder-git-2", git.worktree, "worktree " + git.worktree) : "";
  }
  function sessionGitHTML(git) {
    const esc = shared.esc;
    const main = git.branch === "main" || git.branch === "master";
    const same = !git.main_worktree && namedLikeBranch(git);
    const wt = tag("git-wt" + (git.main_worktree ? " git-main" : "") + (same ? " git-wt-icon" : ""),
      git.main_worktree ? "folder-root" : "folder-git-2", same ? "" : git.worktree, "worktree " + git.worktree);
    const branch = git.detached
      ? tag("git-detached", "git-commit-horizontal", git.detached, "detached HEAD · " + git.detached)
      : tag("git-branch" + (main ? " git-main" : ""), main ? "git-commit-vertical" : "git-branch", git.branch, "branch " + git.branch);
    const prs = validPRs(git);
    const icon = (pr) => `<span class="git-pr-${pr.state}">${duomuIcons.svg(prIcons.get(pr.state))}</span>`;
    const label = (pr) => {
      const parts = [`#${pr.number} · ${pr.state}`];
      const ci = formatPRCI(pr.ci);
      if (ci) parts.push(ci.label);
      const diff = formatDiffText(pr);
      if (diff) parts.push(diff);
      return parts.join(" · ");
    };
    const ciCls = (ci) => `${esc(ci.state)}${ci.stale ? " is-stale" : ""}`;
    const link = (pr, menu = false) => {
      const ci = formatPRCI(pr.ci);
      const diff = formatDiffText(pr);
      const title = esc(pr.url.split("/").slice(3, 5).join("/") + " " + label(pr) + (pr.title ? " · " + pr.title : ""));
      const failCls = !menu && ci?.state === "fail" ? " has-ci-fail" : "";
      const ciDot = !menu && ci ? `<span class="pr-ci-dot ${ciCls(ci)}" aria-hidden="true"></span>` : "";
      const listMeta = menu
        ? ` <span>${esc(pr.state)}</span>${ci ? `<span class="pr-list-ci ${ciCls(ci)}">${esc(ci.label)}</span>` : ""}${diff ? `<span class="pr-list-diff"><span class="add">+${Number(pr.additions) || 0}</span><span class="del">-${Number(pr.deletions) || 0}</span></span>` : ""}`
        : "";
      return `<a class="session-pr git-pr-${pr.state}${failCls}" href="${esc(pr.url)}" target="_blank" rel="noopener" title="${title}" aria-label="${title}">${icon(pr)}#${esc(pr.number)}${ciDot}${listMeta}</a>`;
    };
    const worstCI = prs.length > 1 ? worstCIState(prs) : null;
    const prHTML = prs.length === 1 ? link(prs[0]) : prs.length > 1
      ? `<details class="session-prs"><summary class="session-pr" title="${esc(prs.map(label).join(" · "))}" aria-label="${prs.length} PRs">${[...new Map(prs.map((pr) => [pr.state, pr])).values()].map(icon).join("")}${prs.length}${worstCI ? `<span class="pr-ci-dot ${ciCls(worstCI)}" aria-hidden="true"></span>` : ""}</summary><div class="session-pr-list">${prs.map((pr) => link(pr, true)).join("")}</div></details>`
      : "";
    return `<div class="session-git">${worktreeInSub(git) ? "" : wt}${branch}${prHTML}</div>`;
  }
});
