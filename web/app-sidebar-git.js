collieApp.register(function* (shared) {
  "use strict";
  yield { get sessionGitHTML() { return sessionGitHTML; }, get sessionWorktreeHTML() { return sessionWorktreeHTML; } };

  const prIcons = new Map([
    ["open", "git-pull-request"], ["merged", "git-merge"],
    ["closed", "git-pull-request-closed"], ["draft", "git-pull-request-draft"],
  ]);
  const tag = (cls, icon, label, title) =>
    `<span class="session-git-tag ${cls}" role="img" aria-label="${shared.esc(title)}">${collieIcons.svg(icon)}${label ? `<span>${shared.highlightSide(label)}</span>` : ""}</span>`;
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
    return `<div class="session-git">${worktreeInSub(git) ? "" : wt}${branch}${prHTML}</div>`;
  }
});
