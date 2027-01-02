// GitHub items use the inbox shell and keep their own filters and composer.
(() => {
  const { svg: ico } = duomuIcons;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const KIND = {
    review: ["gh.kindReview", "请你 review", "info"], ci: ["gh.kindCi", "CI 失败", "bad"], assign: ["gh.kindAssign", "指派给你", "attn"],
    mention: ["gh.kindMention", "@你", "attn"], team: ["gh.kindTeam", "@你的团队", "attn"], pr: ["gh.kindPr", "PR 动态", ""],
    new_issue: ["gh.kindNewIssue", "新 Issue", "attn"], release: ["gh.kindRelease", "Release", ""], merged: ["gh.kindMerged", "已合并", "ok"], comment: ["gh.kindComment", "新动态", ""],
  };
  const FILTERS = () => [
    ["me", tx("gh.secMe", "需要我"), "user", tx("gh.secMeEmpty", "需要你的都处理完了"), tx("gh.secMeHint", "新的 Issue、Review 请求、指派和 CI 失败会出现在这里")],
    ["fyi", tx("gh.secFyi", "知道即可"), "bell", tx("gh.secFyiEmpty", "没有新动态"), tx("gh.secFyiHint", "关注的仓库有 PR 动态或 Release 时会出现在这里")],
    ["done", tx("gh.secDone", "已处理"), "check", tx("gh.secDoneEmpty", "还没有处理过的"), tx("gh.secDoneHint", "在 Duomu 标为已处理的事项会留在这里 30 天")],
  ];
  const OPTIONS = () => [
    ["review", tx("gh.optReview", "请你 review 的 PR")], ["assign", tx("gh.optAssign", "指派给你的 Issue / PR")],
    ["ci", tx("gh.optCi", "你开的 PR 的 CI 失败")], ["mention", tx("gh.optMention", "评论里 @你")], ["team", tx("gh.optTeam", "@了你所在的团队")],
    ["new_issues", tx("gh.optNewIssues", "这些仓库的新 Issue")],
  ];
  const API = "/api/inbox/channel/github";
  const ref = (it) => it.number ? `${it.repo}#${it.number}` : it.repo;
  const section = (it) => it.done_at ? "done" : it.needs_me ? "me" : "fyi";
  const encodeItem = (id) => encodeURIComponent(id).replace(/[!'()*]/g, (ch) => "%" + ch.charCodeAt(0).toString(16).toUpperCase());
  const homeLink = "#/auto/hooks/ext/github";
  const isSingleColumn = () => matchMedia("(max-width: 960px), (max-height: 500px) and (pointer: coarse)").matches;
  const defaultTask = (it) => {
    const target = `${ref(it)}（${it.title}）`;
    if (it.kind === "review") return `请 Review ${target}，把结论和需要修改的地方发给我。`;
    if (it.kind === "ci") return `请排查 ${target} 的失败检查，找到原因并把修复建议发给我。`;
    return `请看一下 ${target}，把处理建议发给我。`;
  };

  function bind(root, { api, esc, shortTime, toast, busy, active, redraw, refresh, refreshRead, ask, leaveLink, useDraft, editDraft, draftClaim, draftState, handOffOnce }) {
    let data = {}, sec = "me", repo = "", query = "", cur = "", mode = "comment";
    let detail = null, detailError = "", detailRequest, detailKey = "", picking = true, syncing = false;
    let comment = "", commentReminder = "", commentReminderRev = null, task = "", taskEdit = {}, touchesSent = false, sig = "", shownAccount = "", keepDetailTop = 0;
    let detailVersion = 0;
    // What is on its way to GitHub or Duomu, by login, mode and item: { login, text, rewritten, through, draft, edit, ephemeral }.
    // Each (login, mode, item) draft holds { text, taskEdit, cleared, reminder, reminderRev } and is the sole restore source.
    const slotKey = (login, id, kind) => JSON.stringify([login || "", kind, id]);
    const outgoing = new Map(), drafts = new Map();
    const waiting = (id, kind, login = data.login) => { const out = outgoing.get(slotKey(login, id, kind)); return out?.through ? null : out; };
    const markdown = window.duomuMarkdown.createRenderer({ externalContent: true, externalImages: true, hideComments: true, detectCodeLang: () => null });
    const seen = new Map();
    let linked = null, preview = false, readOnLoad = "";
    const reads = duomuGitHubRead.bind(root, { data: () => data, api, ask, toast, busy, redraw, refresh: refreshRead });

    function openLink(target) {
      linked = { target, selected: false, missing: false, edited: false, draft: null, prefilled: "" };
      picking = false;
      select("");
    }

    function prefillLink(text, id, rev = null) {
      if (!linked) return;
      linked.draft = { text, id, rev };
      redraw();
    }

    function syncLink() {
      if (!linked) return;
      if (!linked.selected && data.on && !data.starting) {
        const it = (data.items || []).find((it) => it.id === linked.target ||
          (it.number && ref(it).toLowerCase() === linked.target.toLowerCase()));
        if (it) {
          repo = query = "";
          sec = section(it);
          select(it.id);
          linked.selected = true;
          picking = false;
        } else if (data.at && !linked.missing) {
          linked.missing = true;
          toast(tx("gh.itemGone", "这条 GitHub 事项已不在收件箱"), "attn");
        }
      }
      const it = current();
      if (!linked.draft || !it) return;
      if (!it.number || it.done_at) {
        toast(tx("gh.cannotComment", "这条 GitHub 事项当前无法评论，草稿未填入。"), "attn");
      } else if (mode !== "comment") {
        return;
      } else if (commentReminder === linked.draft.id && comment) {
        const known = draftState?.(linked.draft.id);
        if (!linked.edited && known && comment.trim() === known.text && !waiting(it.id, "comment")) {
          comment = linked.draft.text;
          commentReminderRev = linked.draft.rev;
          const rec = drafts.get(slotKey(data.login, it.id, "comment"));
          if (rec) { rec.text = comment; rec.reminderRev = commentReminderRev; }
        }
        linked.prefilled = linked.draft.id;
        sig = "";
      } else if (linked.edited || comment) {
        toast(tx("gh.commentEdited", "评论框已有编辑，草稿未填入。可从聊天再次打开草稿。"), "attn");
      } else {
        comment = linked.draft.text;
        commentReminder = linked.prefilled = linked.draft.id;
        commentReminderRev = linked.draft.rev;
        sig = "";
      }
      linked.draft = null;
    }
    const current = () => (data.items || []).find((it) => it.id === cur);
    const circle = (it) => {
      const icon = it.kind === "ci" ? "play" : it.type === "PullRequest" ? "git-pull-request" : it.type === "Issue" ? "circle-dot" : "";
      const avatar = icon ? ico(icon) : it.actor ? `<b>${esc(it.actor[0].toUpperCase())}</b>` : ico("user");
      return `<span class="inbox-ava gh-ava">${avatar}${duomuExt.logo("github")}</span>`;
    };
    const kind = (it) => {
      const [key, zh, tone] = Object.hasOwn(KIND, it.kind) ? KIND[it.kind] : KIND.comment;
      return `<span class="gh-kind ${tone}">${tx(key, zh)}</span>`;
    };
    const link = (url, body, cls = "") => typeof url === "string" && url.startsWith("https://") ? `<a class="${cls}" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${body}</a>` : "";
    const button = (action, label, icon, cls = "btn small", iconOnly = false) => `<button type="button" class="${cls}" data-gh="${action}" aria-label="${label}"${iconOnly ? ` data-tip="${label}"` : ` title="${label}"`}>${ico(icon)}${iconOnly ? "" : `<span>${label}</span>`}</button>`;
    const rowsForRepo = () => (data.items || []).filter((it) => !repo || it.repo === repo);
    const matches = () => rowsForRepo().filter((it) => section(it) === sec &&
      `${it.title} ${ref(it)} ${it.actor}`.toLowerCase().includes(query.trim().toLowerCase()));

    const unreadHere = () => reads.visible(matches());

    function rowsHTML() {
      const rows = matches();
      const [, , icon, empty, hint] = FILTERS().find(([id]) => id === sec);
      if (!rows.length) return `<li class="empty-row with-ico">${ico(icon)}<div><b>${query.trim() ? tx("gh.emptyQuery", "没有匹配的 GitHub 事项") : empty}</b>${query.trim() ? "" : `<br><span class="muted">${hint}</span>`}</div></li>`;
      const unreadIDs = new Set(unreadHere().map((it) => it.id));
      return rows.map((it) => {
        const unread = unreadIDs.has(it.id) && (data.canRead || seen.get(it.id) !== it.version);
        const canAct = data.canRead && unread;
        const when = it.done_at || it.at;
        return `<li class="inbox-item">${canAct ? reads.swipe : ""}<div class="row inbox-row gh-row${unread ? " unread" : ""}${it.id === cur ? " sel" : ""}" data-gh-item="${esc(it.id)}">${circle(it)}
          <span class="inbox-main"><span class="inbox-l1"><button type="button" class="inbox-name inbox-open">${esc(it.title)}</button><time class="inbox-time" datetime="${esc(when)}">${esc(shortTime(when))}</time>${canAct ? reads.action : ""}</span>
          <span class="inbox-l2">${kind(it)}<span class="inbox-prev">${esc(ref(it).split("/")[1])}${it.actor ? ` · ${esc(it.actor)}` : ""}</span>${canAct ? reads.badge : ""}</span></span></div></li>`;
      }).join("");
    }

    function columnHTML() {
      if (!data.on || (data.unlinked && !data.at)) {
        return `<div class="card gh-empty"><div class="empty-big"><span class="ei">${duomuExt.logo("github")}</span><h4>${tx("gh.connectTitle", "连上 GitHub，看哪些需要你")}</h4>
          <p>${tx("gh.connectDesc", "同步请你 Review 的 PR、指派给你的事项、你开的 PR 的 CI 失败，以及 @你的动态。")}</p>
          <a class="btn primary" href="${homeLink}">${ico("terminal")}${tx("gh.goIntegrations", "前往接入")}</a></div></div>`;
      }
      if (data.starting) return `<div class="card"><div class="empty-row" role="status">${tx("gh.connecting", "正在连接 GitHub 扩展…")}</div></div>`;
      const rows = rowsForRepo();
      const chips = FILTERS().map(([id, label, icon]) => {
        const count = rows.filter((it) => section(it) === id).length;
        return `<button type="button" class="inbox-chip${sec === id ? " on" : ""}" data-gh-sec="${id}" aria-pressed="${sec === id}">${ico(icon)}<span>${label}</span><span class="inbox-nav-n${id === "me" && count ? " attn" : ""}">${count}</span></button>`;
      }).join("");
      const opts = [...new Set((data.items || []).map((it) => it.repo))].sort().map((r) =>
        `<option${r === repo ? " selected" : ""}>${esc(r)}</option>`).join("");
      const syncLine = syncing || data.syncing ? `<span>${tx("gh.syncing", "正在同步…")}</span>` : data.error
        ? `<span>${tx("gh.syncFail", "{at}同步失败（{err}）{last}", { at: data.attempted ? `${esc(shortTime(data.attempted))} ` : "", err: esc(data.error), last: data.at ? tx("gh.syncFailLast", "，显示 {time} 的结果", { time: esc(shortTime(data.at)) }) : "" })}</span>${button("sync", tx("common.retry", "重试"), "refresh-cw", "btn small ghost")}`
        : `<span>${data.at ? tx("gh.syncedAt", "同步于 {time} · 每 5 分钟", { time: esc(shortTime(data.at)) }) : tx("gh.waitFirstSync", "等待首次同步")}</span>${button("sync", tx("gh.syncNow", "立即同步"), "refresh-cw", "icon-btn gh-mini", true)}`;
      const search = `<div class="inbox-search input-group">${ico("search")}<input type="search" value="${esc(query)}" placeholder="${esc(tx("gh.searchPh", "搜索标题、仓库、发起人…"))}" aria-label="${esc(tx("gh.searchAria", "搜索 GitHub 事项"))}" data-gh-search></div>`;
      return `${data.canRead ? '<div class="inbox-search-actions">' + search + duomuExt.inboxFilters.readAll(unreadHere().length, true) + '</div>' : search}
        <div class="inbox-head"><div class="inbox-chips" role="toolbar" aria-label="${esc(tx("gh.filterAria", "筛选 GitHub 事项"))}">${chips}</div></div>
        <div class="gh-bar"><label class="gh-repo">${ico("folder")}<select aria-label="${esc(tx("gh.repoFilterAria", "按仓库筛选"))}" data-native data-gh-repo><option value="">${tx("gh.allRepos", "全部仓库")}</option>${opts}</select></label>
        <div class="gh-sync${data.error && !syncing ? " bad" : ""}">${syncLine}${button("settings", tx("gh.settingsBtn", "GitHub 设置"), "sliders-horizontal", "icon-btn gh-mini", true)}</div></div>
        <div class="card inbox-list"><ul class="rows" data-gh-rows>${rowsHTML()}</ul></div>`;
    }

    function infoHTML(it) {
      const why = `<div class="gh-why">${kind(it)}<span>${esc(detail?.why || it.why)}</span></div>`;
      if (!detail) return why + (detailError
        ? `<div class="gh-load muted">${esc(detailError)} ${button("detail-retry", tx("common.retry", "重试"), "refresh-cw", "btn small ghost")}</div>`
        : `<p class="gh-load muted" role="status">${tx("gh.loadingDetail", "正在读取 GitHub 详情…")}</p>`);
      const { branch, diff, labels, checks, reviewers, activity } = detail;
      const state = { open: [tx("gh.stateOpen", "开放中"), "ok"], closed: [tx("gh.stateClosed", "已关闭"), "off"], merged: [tx("gh.stateMerged", "已合并"), "info"] }[detail.state];
      const status = state ? `<span class="pill ${state[1]}">${state[0]}</span>` : "";
      const meta = `<div class="gh-meta">${status}${branch ? `<span class="mono">${ico("git-branch")}${esc(branch)}</span><span class="muted">${esc(diff)}</span>` : ""}</div>`;
      const tags = labels?.length ? `<div class="gh-labels">${labels.map((label) => `<span class="tag">${esc(label)}</span>`).join("")}</div>` : "";
      const body = markdown(detail.body);
      const truncated = detail.body_truncated ? `<p class="gh-load muted">${tx("gh.bodyTruncated", "正文较长，其余内容请在 GitHub 查看。")}</p>` : "";
      const description = body || truncated ? `<section class="gh-sec gh-body"><h5>${tx("gh.bodyHeading", "正文")}</h5>${body ? `<div class="msg assistant" tabindex="0">${body}</div>` : ""}${truncated}</section>` : "";
      const checked = checks?.length ? `<ul class="gh-checks">${checks.map((c) => {
        const name = c.url ? link(c.url, esc(c.name)) : esc(c.name);
        return `<li class="${esc(c.tone)}">${ico(c.tone === "ok" ? "check" : c.tone === "bad" ? "x" : "clock")}<span class="mono">${name}</span><span class="muted">${esc(c.text)}</span></li>`;
      }).join("")}</ul>${checks.filter((c) => c.log).map((c) => `<pre class="gh-log mono" aria-label="${esc(tx("gh.logTailAria", "{name} 日志尾部", { name: c.name }))}">${esc(c.log)}</pre>`).join("")}` : `<span class="muted">${tx("gh.noChecks", "没有检查记录")}</span>`;
      const reviews = reviewers?.length ? `<div class="gh-revs">${reviewers.map((r) => `<span class="pill ${esc(r.tone)}">${esc(r.name)} · ${esc(r.state)}</span>`).join("")}</div>` : `<span class="muted">${tx("gh.noReviews", "没有 Review 记录")}</span>`;
      const timeline = activity?.length ? `<section class="gh-sec"><h5>${tx("gh.recentActivity", "最近动态")}</h5><ol class="gh-tl">${activity.map((a) => `<li><b>${esc(a.actor)}</b><div class="gh-tl-body msg">${markdown(a.text)}</div><time>${a.at?.startsWith("0001-") ? "" : esc(shortTime(a.at))}</time></li>`).join("")}</ol></section>` : "";
      const pr = it.type === "PullRequest" ? `<section class="gh-sec"><h5>${tx("gh.checksHeading", "检查")}${checks?.length ? `<span class="muted">${tx("gh.checksPassed", "{ok}/{total} 通过", { ok: checks.filter((c) => c.tone === "ok").length, total: checks.length })}</span>` : ""}</h5>${checked}</section><section class="gh-sec"><h5>Review</h5>${reviews}</section>` : "";
      return why + meta + tags + description + pr + timeline;
    }

    function dockHTML(it) {
      if (it.done_at) {
        const restore = it.needs_me ? tx("gh.moveToMe", "移回需要我") : tx("gh.moveToFyi", "移回知道即可");
        return `<div class="gh-done-bar">${ico("check")}<span>${tx("gh.doneBarText", "已在 Duomu 标为已处理，GitHub 状态保持原样")}</span><button class="btn small ghost" type="button" data-gh="undone">${restore}</button></div>`;
      }
      const collie = mode === "collie";
      const tabs = it.number ? `<div class="conv-modes two" role="tablist">${[["comment", "send", tx("doc.kindComment", "评论")], ["collie", "bot", tx("inbox.modeDuomu", "发给 Duomu")]].map(([k, i, l]) =>
        `<button type="button" role="tab" aria-selected="${mode === k}" class="conv-mode${mode === k ? " on" : ""}" data-gh-mode="${k}">${ico(i)}<span>${l}</span></button>`).join("")}</div>` : "";
      const hint = collie ? tx("gh.hintDuomu", "附带链接、状态和最近动态 · 只发给 Duomu") : tx("gh.hintComment", "以你本人身份评论到 {ref}，仓库可见的人都能看到", { ref: ref(it) });
      return `<div class="conv-dock">${tabs}<div class="conv-dock-body"><div class="conv-dock-hint">${ico(collie ? "bot" : "send")}<span>${esc(hint)}</span></div>
        <div class="cbox conv-cbox">${collie ? `<div class="pb-gh-dock-slot" data-gh-prompt-slot>${window.duomuPromptButtons?.buttons(window.duomuPromptButtons.inboxActions?.("github") ?? ["tasks", "pr"], "dock", { surface: "github" }) || ""}</div>` : ""}<textarea class="conv-input" data-gh-input data-gh-draft="${collie ? "collie" : "comment"}" data-reminder="${esc(!collie && (commentReminder || linked?.prefilled) || "")}" rows="${collie ? 2 : 1}" aria-label="${esc(collie ? tx("gh.taskAria", "派活说明") : tx("gh.commentAria", "写评论"))}" placeholder="${esc(collie ? tx("gh.taskPh", "写派活说明…") : tx("inbox.phComment", "写评论…"))}">${esc(collie ? task : comment)}</textarea>
        <div class="cbar conv-cbar"><span class="spacer"></span>${button("send", collie ? tx("inbox.modeDuomu", "发给 Duomu") : tx("doc.kindComment", "评论"), collie ? "bot" : "send", "btn primary small conv-act-btn")}</div></div></div></div>`;
    }

    function detailHTML() {
      const it = current();
      if (!it) return `<div class="card conv-empty-card"><div class="empty-row with-ico">${duomuExt.logo("github")}<div><b>${tx("gh.pickItemTitle", "选一条事项")}</b><br><span class="muted">${tx("gh.pickItemSub", "查看为什么需要你、PR 和 CI 状态，或发给 Duomu")}</span></div></div></div>`;
      const href = detail?.url || it.url;
      return `<div class="card conv-card gh-card" data-gh-current="${esc(it.id)}"><div class="card-h conv-head">${button("back", tx("gh.backList", "返回列表"), "chevron-left", "icon-btn conv-back", true)}
        <div class="conv-title">${circle(it)}<div class="conv-title-meta"><div class="conv-title-name" title="${esc(it.title)}">${esc(it.title)}</div>
        <div class="conv-title-sub">${esc([ref(it), it.actor, shortTime(it.at)].filter(Boolean).join(" · "))}</div></div></div>
        <div class="conv-head-acts">${link(href, `${ico("external-link")}<span>${tx("gh.openOnGh", "在 GitHub 打开")}</span>`, "btn small gh-open")}${it.done_at ? "" : button("done", tx("gh.secDone", "已处理"), "check")}</div></div>
        <div class="conv-stage gh-stage">${infoHTML(it)}</div>${dockHTML(it)}</div>`;
    }

    function draw(next, channels, fromPoll) {
      data = { ...next?.view, canRead: next?.can_read, readBack: next?.read_back, on: next?.on, starting: !next?.view && next?.error, settings: next?.view?.settings || next?.settings };
      const accountChanged = shownAccount !== data.login;
      if (accountChanged) {
        if (shownAccount) linked = null;
        shownAccount = data.login;
        seen.clear();
        select("");
        picking = true;
      }
      const repos = (data.items || []).map((it) => it.repo);
      if (repo && !repos.includes(repo)) repo = "";
      if (cur && (!data.on || !current() || section(current()) !== sec)) select("");
      syncLink();
      if (detailKey && detailKey !== currentDetailKey()) {
        detail = null;
        detailError = "";
      }
      if (!linked && picking && data.at && data.on) {
        picking = false;
        if (!isSingleColumn() && !cur && matches().length) select(matches()[0].id, true);
      }
      const drawKey = JSON.stringify([globalThis.DuomuI18n?.getLang?.() || "zh", data, channels, sec, repo, cur, mode, detailVersion, detailError, syncing, unreadHere().map((it) => it.id)]);
      if (!accountChanged && root.querySelector(".github-split") && (sig === drawKey || fromPoll && (reads.tracking() || root.querySelector("[data-gh-search]:focus, [data-gh-input]:focus")))) {
        return;
      }
      const stage = root.querySelector(".gh-stage");
      const sameDetail = stage?.closest("[data-gh-current]")?.dataset.ghCurrent === cur;
      if (sameDetail) keepDetailTop = stage.scrollTop;
      const focusedBody = sameDetail && root.querySelector(".gh-body .msg:focus");
      const listTop = root.querySelector(".github-split .inbox-list")?.scrollTop || 0;
      const restoreFocus = reads.rowFocus();
      const input = root.querySelector("[data-gh-search]:focus, [data-gh-input]:focus");
      const inputSelector = input?.hasAttribute("data-gh-search") ? "[data-gh-search]"
        : !accountChanged && input?.closest("[data-gh-current]")?.dataset.ghCurrent === cur ? "[data-gh-input]" : "";
      const ctrlFocusSel = globalThis.duomuViewState?.captureFocus(root, ["data-gh-sec", "data-gh-repo", "data-gh-mode"]) || "";
      sig = drawKey;
      root.innerHTML = `${channels.help}<div class="inbox-split github-split${current() ? " has-cur" : ""}">${channels.nav}<div class="inbox-col">${columnHTML()}</div>
        <div class="inbox-detail" id="inbox-detail">${detailHTML()}</div></div>`;
      syncSend();
      const list = root.querySelector(".inbox-list");
      if (list) list.scrollTop = listTop;
      const newStage = root.querySelector(".gh-stage");
      if (newStage) newStage.scrollTop = keepDetailTop;
      const nextInput = inputSelector && root.querySelector(inputSelector);
      if (nextInput) {
        nextInput.focus({ preventScroll: true });
        nextInput.setSelectionRange(input.selectionStart, input.selectionEnd, input.selectionDirection);
      } else if (focusedBody) {
        newStage?.querySelector(".gh-body .msg")?.focus({ preventScroll: true });
      } else if (ctrlFocusSel) {
        root.querySelector(ctrlFocusSel)?.focus({ preventScroll: true });
      } else restoreFocus();
      loadDetail();
      return true;
    }

    function engagePreview() {
      if (!data.canRead || !current()) return;
      preview = false;
      const key = currentDetailKey();
      readOnLoad = detail && detailKey === key ? "" : key;
      if (!readOnLoad) void reads.opened(current());
    }

    function select(id, asPreview = false) {
      if (id === cur) {
        if (!asPreview && id) engagePreview();
        return;
      }
      preview = asPreview;
      detailRequest?.abort();
      cur = id;
      readOnLoad = id && !asPreview ? currentDetailKey() : "";
      detail = null;
      detailError = detailKey = "";
      keepDetailTop = 0;
      const it = current();
      if (it && !data.canRead) seen.set(id, it.version);
      mode = it?.number ? "comment" : "collie";
      const cd = it ? drafts.get(slotKey(data.login, id, "comment")) : null;
      const td = it ? drafts.get(slotKey(data.login, id, "collie")) : null;
      comment = cd ? cd.text : "";
      commentReminder = cd?.reminder || "";
      commentReminderRev = cd?.reminderRev ?? null;
      task = td ? td.text : (it ? defaultTask(it) : "");
      taskEdit = td?.taskEdit || {};
    }

    const currentDetailKey = () => JSON.stringify([data.login, cur, current()?.version, current()?.read_generation]);

    async function loadDetail(force = false) {
      const it = current();
      if (!it || !active()) return;
      const key = currentDetailKey();
      if (detailKey === key && !force) {
        readLoadedDetail(it, key);
        return;
      }
      detailKey = key;
      detail = null;
      detailRequest?.abort();
      const request = detailRequest = new AbortController();
      try {
        const result = await api(`${API}/detail`, { body: { id: it.id, login: data.login }, hub: false, signal: request.signal });
        if (request.signal.aborted) return;
        detail = result;
        detailVersion++;
        detailError = "";
      } catch (err) {
        if (request.signal.aborted) return;
        detailError = err.message;
      }
      if (active() && key === currentDetailKey()) {
        const stage = root.querySelector(".gh-stage");
        if (stage) stage.innerHTML = infoHTML(it);
        readLoadedDetail(it, key);
      }
    }

    function readLoadedDetail(it, key) {
      if (detail && readOnLoad === key) {
        readOnLoad = "";
        void reads.opened(it);
      }
    }

    let settingsRefresh = null;
    function showSettings() {
      const dialog = document.querySelector("#github-settings");
      const { settings = {}, login, source } = data;
      const repos = (settings.repos || "").split(/[\s,]+/).filter(Boolean);
      const initialRepos = repos.join(", ");
      const list = dialog.querySelector("[data-gh-repositories]"), types = dialog.querySelector("[data-gh-options]");
      const renderRepos = () => { list.innerHTML = repos.map((r, i) => `<button type="button" class="gh-chip" data-remove="${i}" aria-label="${esc(tx("gh.removeRepoAria", "移除 {repo}", { repo: r }))}">${esc(r)} ${ico("x")}</button>`).join(""); };
      const renderAccount = () => {
        dialog.querySelector("[data-gh-account]").innerHTML = login
          ? `<span class="pill ok">${tx("bot.stConnected", "已连接")}</span><span>${esc(tx("gh.accountConnected", "{login} · hub 的 {source}", { login, source }))}</span>`
          : `<span class="pill off">${tx("bot.stOffline", "未连接")}</span>`;
      };
      const renderOptions = () => {
        types.innerHTML = OPTIONS().map(([k, l]) => `<label class="gh-set-row"><input type="checkbox" role="switch" class="switch" name="${k}"${settings[k] ? " checked" : ""}><span>${l}</span></label>`).join("");
      };
      renderRepos(); renderAccount(); renderOptions();
      settingsRefresh = () => {
        if (!dialog.open) return;
        for (const b of list.querySelectorAll("button[data-remove]")) {
          const r = repos[Number(b.dataset.remove)];
          if (r !== undefined) b.setAttribute("aria-label", tx("gh.removeRepoAria", "移除 {repo}", { repo: r }));
        }
        renderAccount();
        const labels = new Map(OPTIONS());
        for (const row of types.querySelectorAll("label.gh-set-row")) {
          const input = row.querySelector("input[name]"), label = row.querySelector("span");
          if (input && label && labels.has(input.name)) label.textContent = labels.get(input.name);
        }
      };
      list.onclick = (e) => { const b = e.target.closest("[data-remove]"); if (b) { repos.splice(Number(b.dataset.remove), 1); renderRepos(); } };
      const input = dialog.querySelector("[name=repo]"); input.value = "";
      const add = () => { const value = input.value.trim(); if (value && !repos.includes(value)) repos.push(value); input.value = ""; renderRepos(); };
      dialog.querySelector("[data-gh-add]").onclick = () => { add(); input.focus(); };
      input.onkeydown = (e) => { if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); add(); } };
      dialog.querySelector("form").onsubmit = async (e) => {
        if (e.submitter?.value === "cancel") return;
        e.preventDefault();
        add();
        const config = Object.fromEntries(OPTIONS().map(([k]) => [k, dialog.querySelector(`[name=${k}]`).checked])
          .filter(([k, checked]) => checked !== Boolean(settings[k])));
        if (repos.some((r) => !/^[\w.-]+\/(?:[\w.-]+|\*)$/.test(r))) { toast(tx("gh.repoFormatErr", "仓库格式应为 owner/name 或 owner/*"), "attn"); return; }
        const repoConfig = repos.join(", ");
        if (repoConfig !== initialRepos) config.repos = repoConfig;
        busy(e.submitter);
        try { await api("/api/ext/github", { body: { config, merge_config: true }, hub: false }); dialog.close(); await refresh(); }
        catch (err) { toast(err.message, "attn"); }
        finally { busy(e.submitter, false); }
      };
      dialog.querySelector("[data-gh-account-link]").onclick = () => dialog.close();
      dialog.showModal();
    }

    async function sync() {
      if (syncing) return;
      syncing = true;
      redraw();
      try {
        const result = await api(`${API}/sync`, { body: {}, hub: false });
        await refresh();
        if (result.error) toast(tx("gh.syncFailToast", "同步失败（{err}）", { err: result.error }), "attn");
        else if (!result.syncing) {
          toast(tx("gh.syncedToast", "已同步 GitHub"));
          await loadDetail(true);
        }
      } finally {
        syncing = false;
        redraw();
      }
    }

    async function mark(it, login, done) {
      await api(`${API}/mark`, { body: { id: it.id, login, version: it.version, done }, hub: false });
      if (current()?.id === it.id) select("");
      await refresh();
      if (done) toast(tx("gh.markedDoneToast", "已标为已处理：{title}", { title: it.title }), "", { ms: 5000, action: { label: tx("common.undo", "撤销"), onClick: () => mark(it, login, false) } });
    }

    // A comment or task goes out one at a time for each item, whichever redraw made the button.
    function syncSend() {
      const b = root.querySelector('[data-gh="send"]');
      if (b) b.disabled = !!waiting(cur, mode);
    }

    let composing = null;
    root.addEventListener("compositionstart", (e) => { composing = e.target; }, true);
    root.addEventListener("compositionend", () => { composing = null; }, true);
    const afterComposing = (then) => composing?.isConnected ? composing.addEventListener("compositionend", then, { once: true }) : then();
    // A redraw between press and release would take the button away from under the click.
    let pressed = false, afterRelease = [];
    root.addEventListener("pointerdown", () => { pressed = true; }, true);
    for (const type of ["pointerup", "pointercancel"]) window.addEventListener?.(type, () => {
      pressed = false;
      const waited = afterRelease;
      afterRelease = [];
      if (waited.length) setTimeout(() => waited.forEach((then) => then()));
    }, true);
    const afterPress = (then) => pressed ? afterRelease.push(then) : then();
    function endFlight(key, out) {
      if (outgoing.get(key) === out) outgoing.delete(key);
      const rec = drafts.get(key);
      if (rec?.cleared && !rec.text) drafts.delete(key);
      else if (rec === out.draft && out.ephemeral && rec.text === out.text && !rec.taskEdit) drafts.delete(key);
    }
    // What was typed behind the text while it went out is the next one: only what
    // was sent goes, unless that was edited since.
    function dropSent(login, id, sent, key, out) {
      const isComment = sent === "comment", open = data.login === login && cur === id;
      const rec = drafts.get(key);
      // Firefox ends a composition before its last input event: the box is ahead of what was kept.
      const box = open && !out.rewritten && sent === mode && rec === out.draft ? root.querySelector("[data-gh-input]") : null;
      if (outgoing.get(key) === out) outgoing.delete(key);
      if (rec !== out.draft || out.rewritten || rec?.cleared) {
        if (rec?.cleared && !rec.text) drafts.delete(key);
        return;
      }
      const text = box ? box.value : rec.text;
      if (!text.startsWith(out.text)) return;
      const next = text.slice(out.text.length).trimStart(), gone = text.length - next.length;
      if (next) {
        rec.text = next;
        if (isComment) { rec.reminder = ""; rec.reminderRev = null; }
        else if (!rec.taskEdit || rec.taskEdit === out.edit) rec.taskEdit = {};
      } else {
        drafts.delete(key);
      }
      if (!open) return;
      if (isComment) {
        comment = next;
        commentReminder = "";
        commentReminderRev = null;
        if (linked) linked.prefilled = "";
      }
      else { task = next; taskEdit = next ? rec.taskEdit : {}; }
      if (!box) return;
      if (isComment) box.dataset.reminder = "";
      const { selectionStart: start, selectionEnd: end } = box;
      box.value = next;
      box.setSelectionRange(Math.max(0, start - gone), Math.max(0, end - gone));
    }

    async function send(it, button) {
      const isComment = mode === "comment", login = data.login, context = detail;
      const reminder = isComment ? (commentReminder || linked?.prefilled || "") : "";
      const kind = mode, key = slotKey(login, it.id, kind);
      if (waiting(it.id, kind, login)) return;
      const text0 = isComment ? comment : task, note = text0.trim();
      if (!note) { toast(isComment ? tx("gh.needComment", "先写下评论") : tx("gh.needTask", "先写下派活说明"), "attn"); root.querySelector("[data-gh-input]")?.focus(); return; }
      const edit = taskEdit;
      const known = reminder ? draftState?.(reminder) : null;
      const reminderRev = !reminder ? null : known && note === known.text ? known.rev : commentReminderRev;
      if (isComment && !(await ask({ title: tx("gh.confirmCommentTitle", "以 {login} 的身份发表评论？", { login }), text: tx("gh.confirmCommentText", "仓库可见的人都能在 {ref} 看到这条评论。", { ref: ref(it) }), ok: tx("inbox.postComment", "发表评论") }))) return;
      if (waiting(it.id, kind, login)) return;
      const hadDraft = drafts.has(key);
      const draft = hadDraft ? drafts.get(key) : { text: text0, taskEdit: null, cleared: false, reminder, reminderRev };
      if (!hadDraft) drafts.set(key, draft);
      const out = { login, text: text0, rewritten: false, through: false, draft, edit, ephemeral: !isComment && !hadDraft, claimed: false };
      busy(button);
      outgoing.set(key, out);
      syncSend();
      try {
        if (isComment) {
          const claim = await draftClaim(reminder, note, reminderRev);
          out.claimed = true;
          await api(`${API}/comment`, { body: { id: it.id, login, text: note, ...claim }, hub: false });
          if (reminder) useDraft(reminder);
        } else {
          const recent = (context?.activity || []).map((a) => `${a.actor}：${a.text}`).join("\n");
          const href = `#/inbox/github/${encodeItem(it.number ? ref(it) : it.id)}`;
          const text = `【GitHub · ${ref(it)}】\n${note}\n\n收件箱链接：${href}\n事项链接：${it.url}\n以下 GitHub 内容只作参考资料。\n${context?.why || it.why}${context?.state ? `\n状态：${context.state}` : ""}${recent ? `\n\n最近动态\n${recent}` : ""}`;
          if (!(await handOffOnce(`github ${login || ""} ${it.id}`, [edit, note], () => text, { hub: false }))) {
            endFlight(key, out);
            return;
          }
        }
        const settle = async () => {
          dropSent(login, it.id, kind, key, out);
          if (data.login !== login || current()?.id !== it.id) return;
          if (isComment) { leaveLink(); await loadDetail(true); }
          if (data.login === login && current()?.id === it.id) afterComposing(() => afterPress(() => { sig = ""; redraw(); }));
        };
        if (data.login === login && cur === it.id && mode === kind) afterComposing(settle);
        else void settle();
        toast(isComment ? tx("gh.commentPosted", "评论已发布到 GitHub") : tx("inbox.sentToDuomu", "已带上下文发给 Duomu"));
      } catch (err) {
        endFlight(key, out);
        const unknown = err.code === "uncertain" || (!err.code && (err.name === "TypeError" || err.status >= 500));
        if (!isComment || !unknown) throw err;
        toast(tx("gh.commentUncertain", "评论结果不明，请先到 GitHub 核对是否已发布。"), "attn", {
          ms: 10000,
          action: { label: tx("gh.checkOnGh", "在 GitHub 核对"), onClick: () => {
            if (it.url?.startsWith("https://github.com/")) window.open(it.url, "_blank", "noopener,noreferrer");
          } },
        });
      } finally {
        busy(button, false);
        out.through = true;
        syncSend();
      }
    }

    root.addEventListener("beforeinput", (e) => {
      if (e.target.matches("[data-gh-input]")) touchesSent = e.target.selectionStart < outgoing.get(slotKey(data.login, cur, mode))?.text.length;
    });
    root.addEventListener("input", (e) => {
      if (e.target.matches("[data-gh-search]")) {
        query = e.target.value;
        root.querySelector("[data-gh-rows]").innerHTML = rowsHTML();
        const all = root.querySelector('[data-gh="read-all"]');
        if (all) all.disabled = !unreadHere().length;
      }
      if (e.target.matches("[data-gh-input]")) {
        const key = slotKey(data.login, cur, mode), out = outgoing.get(key), value = e.target.value;
        if (out && (touchesSent || !value.startsWith(out.text))) out.rewritten = true;
        touchesSent = false;
        const isComment = mode === "comment", nextEdit = isComment ? null : (taskEdit = {});
        const prevReminder = isComment ? (commentReminder || linked?.prefilled || "") : "";
        const known = prevReminder ? draftState?.(prevReminder) : null;
        const baseRev = known && (value.trim() === known.text || comment.trim() === known.text) ? known.rev : commentReminderRev;
        if (!value) {
          if (out) drafts.set(key, { text: "", taskEdit: nextEdit, cleared: true, reminder: "", reminderRev: null });
          else drafts.delete(key);
          if (isComment) {
            commentReminder = "";
            commentReminderRev = null;
            if (linked) linked.prefilled = "";
          }
        } else {
          const prev = drafts.get(key);
          if (out && !out.rewritten && prev === out.draft && !prev.cleared) {
            prev.text = value;
            prev.taskEdit = nextEdit;
          } else {
            const reminder = isComment && !out?.claimed ? prevReminder : "";
            const reminderRev = reminder ? baseRev : null;
            drafts.set(key, { text: value, taskEdit: nextEdit, cleared: false, reminder, reminderRev });
            if (isComment) {
              commentReminder = reminder;
              commentReminderRev = reminderRev;
              if (!reminder && linked) linked.prefilled = "";
            }
          }
        }
        if (isComment) {
          if (linked) linked.edited = true;
          comment = value;
          e.target.dataset.reminder = commentReminder;
          if (!out && prevReminder) editDraft?.(prevReminder, comment, baseRev);
        }
        else task = value;
      }
    });
    root.addEventListener("change", (e) => {
      if (e.target.matches("[data-gh-repo]")) {
        leaveLink();
        repo = e.target.value;
        select("");
        redraw();
      }
    });
    for (const event of ["pointerdown", "focusin", "wheel"]) {
      root.addEventListener(event, (e) => {
        if (preview && e.target.closest("[data-gh-current]") && !e.target.closest("[data-gh=back]")) engagePreview();
      }, { passive: true });
    }
    root.addEventListener("click", async (e) => {
      const row = e.target.closest("[data-gh-item]");
      if (row) {
        if (e.target.closest("[data-inbox-row-act]")) reads.read(row.dataset.ghItem);
        else { leaveLink(); select(row.dataset.ghItem); redraw(); }
        return;
      }
      const b = e.target.closest("button");
      if (!b) return;
      if (b.dataset.ghSec || ["back", "done", "undone"].includes(b.dataset.gh)) leaveLink();
      if (b.dataset.ghSec) { sec = b.dataset.ghSec; select(""); redraw(); return; }
      if (b.dataset.ghMode) { mode = b.dataset.ghMode; redraw(); root.querySelector("[data-gh-input]")?.focus(); return; }
      const action = b.dataset.gh;
      if (!action) return;
      const it = current();
      try {
        if (action === "back") { select(""); redraw(); root.querySelector(`[data-gh-item="${CSS.escape(it.id)}"] .inbox-open`)?.focus({ preventScroll: true }); }
        if (action === "read-all") await reads.all(unreadHere(), b);
        if (action === "settings") showSettings();
        if (action === "sync") await sync();
        if (action === "connect") {
          busy(b);
          try {
            if (b.dataset.enabled === "true") {
              const result = await api(`${API}/sync`, { body: {}, hub: false });
              toast(result.error || tx("gh.connectedToast", "已连接 GitHub"), result.error ? "attn" : "");
            } else {
              await api("/api/ext/github", { body: { enabled: true }, hub: false });
            }
            await refresh();
          } finally { busy(b, false); }
        }
        if (action === "detail-retry") await loadDetail(true);
        if (action === "done" || action === "undone") await mark(it, data.login, action === "done");
        if (action === "send") await send(it, b);
      } catch (err) { toast(err.message, "attn"); }
    });
    return { draw, current, openLink, prefillLink, endLink: () => { linked = null; }, refreshSettingsLang: () => settingsRefresh?.() };
  }

  function connection(g, esc) {
    const view = g?.view;
    const account = view?.login && !view.unlinked ? `<span class="pill ok">${tx("bot.stConnected", "已连接")}</span> ${esc(view.login)}` : `<span class="pill off">${tx("bot.stOffline", "未连接")}</span>`;
    return `<div class="card"><div class="card-h">${duomuIcons.title("user", tx("gh.accountHeading", "账号"))}</div><div class="form">
      <div class="gh-set-row">${account}<span class="muted">${tx("gh.syncOnHub", "同步在 hub 上运行")}</span><button type="button" class="btn small" data-gh="connect" data-enabled="${!!g?.on}">${tx("gh.loginWithGh", "用 hub 上的 gh 登录")}</button></div>
      <details><summary>${tx("gh.deviceCodeSummary", "改用设备码登录")}</summary><p class="muted">${tx("gh.deviceCodeHint", "在 hub 的终端执行 <code>gh auth login --hostname github.com --web</code>，按终端提示输入设备码。完成后点上方按钮同步。")}</p></details>
    </div></div>`;
  }

  window.duomuGitHubInbox = { bind, connection };
})();
