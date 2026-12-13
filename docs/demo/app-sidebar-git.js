collieApp.register(function* (shared) {
  "use strict";
  yield { get sessionGitHTML() { return sessionGitHTML; } };

  const prIcons = new Map([
    ["open", "git-pull-request"], ["merged", "git-merge"],
    ["closed", "git-pull-request-closed"], ["draft", "git-pull-request-draft"],
  ]);
  function sessionGitHTML(git) {
    const esc = shared.esc, highlight = shared.highlightSide;
    const tag = (cls, icon, label, title) =>
      `<span class="session-git-tag ${cls}" role="img" aria-label="${esc(title)}">${collieIcons.svg(icon)}${label ? `<span>${highlight(label)}</span>` : ""}</span>`;
    const main = git.branch === "main" || git.branch === "master";
    const same = !git.main_worktree && (git.branch === git.worktree || git.branch?.endsWith("/" + git.worktree));
    const wt = tag("git-wt" + (git.main_worktree ? " git-main" : "") + (same ? " git-wt-icon" : ""),
      git.main_worktree ? "folder-root" : "folder-git-2", same ? "" : git.worktree, "worktree " + git.worktree);
    const branch = git.detached
      ? tag("git-detached", "git-commit-horizontal", git.detached, "detached HEAD · " + git.detached)
      : tag("git-branch" + (main ? " git-main" : ""), main ? "git-commit-vertical" : "git-branch", git.branch, "branch " + git.branch);
    const prs = (git.prs || []).filter((pr) => prIcons.has(pr.state) &&
      /^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/[1-9]\d*$/.test(pr.url));
    const icon = (pr) => `<span class="git-pr-${pr.state}">${collieIcons.svg(prIcons.get(pr.state))}</span>`;
    const label = (pr) => `#${pr.number} · ${pr.state}`;
    const link = (pr, menu = false) => {
      const title = esc(pr.url.split("/").slice(3, 5).join("/") + " " + label(pr) + (pr.title ? " · " + pr.title : ""));
      return `<a class="session-pr git-pr-${pr.state}" href="${esc(pr.url)}" target="_blank" rel="noopener" title="${title}" aria-label="${title}">${icon(pr)}#${esc(pr.number)}${menu ? ` <span>${pr.state}</span>` : ""}</a>`;
    };
    const prHTML = prs.length === 1 ? link(prs[0]) : prs.length > 1
      ? `<details class="session-prs"><summary class="session-pr" title="${esc(prs.map(label).join(" · "))}" aria-label="${prs.length} PRs">${[...new Map(prs.map((pr) => [pr.state, pr])).values()].map(icon).join("")}${prs.length}</summary><div class="session-pr-list">${prs.map((pr) => link(pr, true)).join("")}</div></details>`
      : "";
    return `<div class="session-git">${wt}${branch}${prHTML}</div>`;
  }
});
