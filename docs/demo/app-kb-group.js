duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get kbGroupCardHTML() { return kbGroupCardHTML; },
    get hydrateKBGroupCard() { return hydrateKBGroupCard; },
    get stopKBGroupPoll() { return stopKBGroupPoll; },
  };

  const { esc, ico } = shared;
  const PATH = "/api/super/kb/group";
  const INSPECT_PATH = "/api/super/kb/group/inspect";
  const DEPARTMENTS = "/api/super/asker-departments";
  const POLL_MS = 3000;
  const LIST_PAGE = 200;
  const tt = (key, fallback, vars) => globalThis.DuomuI18n?.t(key, vars, fallback) ?? fallback;
  const splitLines = (text) => String(text ?? "").split("\n").map((line) => line.trim()).filter(Boolean);
  const uniq = (arr) => [...new Set(arr)];
  const NUM_FMT = new Intl.NumberFormat();
  const ISO_DAY = new Intl.DateTimeFormat("sv-SE");
  const fmtNum = (n) => NUM_FMT.format(Number(n));
  const fmtDay = (when) => {
    const d = new Date(when);
    return Number.isNaN(d.getTime()) ? "" : ISO_DAY.format(d);
  };

  const CHAT_ID_RE = /^[1-9][0-9]{14,19}(?:\s|$)/;
  const DOC_LINK_RE = /^https?:\/\/[^\s/]+/i;

  function blockItemKind(text) {
    if (CHAT_ID_RE.test(text)) return "chat";
    if (DOC_LINK_RE.test(text)) return "doc";
    return "name";
  }

  function normDepts(list) {
    return uniq((list || []).map((s) => String(s ?? "").trim()).filter(Boolean)).sort();
  }

  function sameDepts(a, b) {
    const na = normDepts(a);
    const nb = normDepts(b);
    return na.length === nb.length && na.every((v, i) => v === nb[i]);
  }

  function normBlock(mentions, names) {
    const seen = new Set();
    const out = [];
    for (const raw of mentions || []) {
      const text = String(raw ?? "").trim();
      if (!text) continue;
      const key = "m:" + text;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push({ text, mention: true });
    }
    for (const raw of names || []) {
      const text = String(raw ?? "").trim();
      if (!text) continue;
      const key = "n:" + text;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push({ text });
    }
    return out;
  }

  function sameBlock(a, b) {
    const ka = new Set((a || []).map((x) => (x.mention ? "m:" : "n:") + String(x.text ?? "").trim()).filter((k) => k.length > 2));
    const kb = new Set((b || []).map((x) => (x.mention ? "m:" : "n:") + String(x.text ?? "").trim()).filter((k) => k.length > 2));
    if (ka.size !== kb.size) return false;
    for (const k of ka) if (!kb.has(k)) return false;
    return true;
  }

  function sameTextSet(a, b) {
    const sa = new Set((a || []).map((s) => String(s ?? "").trim()).filter(Boolean));
    const sb = new Set((b || []).map((s) => String(s ?? "").trim()).filter(Boolean));
    if (sa.size !== sb.size) return false;
    for (const v of sa) if (!sb.has(v)) return false;
    return true;
  }

  function diffCount(before, after) {
    const sb = new Set(before);
    const sa = new Set(after);
    let n = 0;
    for (const v of sa) if (!sb.has(v)) n++;
    for (const v of sb) if (!sa.has(v)) n++;
    return n;
  }

  // Re-apply only the human's own additions and removals onto the latest server list.
  function mergeList(base, draft, latest) {
    const baseSet = new Set(base);
    const draftSet = new Set(draft);
    const added = draft.filter((x) => !baseSet.has(x));
    const removed = new Set(base.filter((x) => !draftSet.has(x)));
    const kept = latest.filter((x) => !removed.has(x));
    const keptSet = new Set(kept);
    const freshAdded = added.filter((x) => !keptSet.has(x));
    return [...freshAdded, ...kept];
  }

  const problems = new Map([
    ["damaged", ["kb.groupProblemDamaged", "名单有误，现在搜什么都不给。改好后保存，保存后搜索会关闭，判完后再手动开启"]],
    ["takeover", ["kb.groupProblemTakeover", "主备切换过，两份名单都可能不是最新的，现在搜什么都不给。核对后保存，保存后搜索会关闭，判完后再手动开启"]],
  ]);
  const departmentProblems = new Map([
    ["damaged", ["kb.groupDepartmentsDamaged", "部门名单读不出来，现在谁都不放行"]],
    ["none", ["kb.groupDepartmentsNone", "还没有部门名单，现在谁都不放行"]],
  ]);
  const errors = new Map([
    ["changed", ["kb.groupErrorChanged", "名单刚在别处改过，已保留你编辑的内容。核对后再点保存"]],
    ["pending", ["kb.groupErrorPending", "还有条目没判完，等全部判完再开启"]],
    ["empty_list", ["kb.groupErrorEmpty", "先填不给的名单，再打开"]],
    ["too_many_lines", ["kb.groupErrorTooMany", "不给的名单最多 500 行"]],
    ["line_too_long", ["kb.groupErrorLong", "「{line}」太长，最多 300 个字"]],
    ["line_too_short", ["kb.groupErrorShort", "「{line}」太短，写完整一点"]],
    ["line_link", ["kb.groupErrorLink", "「{line}」里的链接认不出。飞书文档链接写在「只挡此名」的行首，后面空一格再写说明"]],
    ["line_chat", ["kb.groupErrorChat", "「{line}」里的群 ID 认不出。群 ID 写在「只挡此名」的行首，后面空一格再写说明"]],
    ["line_unusable", ["kb.groupErrorUnusable", "「{line}」没法用来查找，换个写法"]],
    ["empty_departments", ["kb.groupErrorEmptyDepts", "至少填 1 个可提问部门"]],
    ["too_many_departments", ["kb.groupErrorTooManyDepts", "部门名单最多 1000 个"]],
    ["department_name_invalid", ["kb.groupErrorDeptInvalid", "「{line}」不是有效的部门名（最多 200 字，不含控制字符）"]],
  ]);

  const say = (known, vars) => tt(known[0], known[1].replace("{line}", vars?.line ?? ""), vars);
  const clipLine = (text) => (text.length > 20 ? text.slice(0, 20) + "…" : text);

  function isOfflineError(err) {
    if (!err) return false;
    if (err.status === 0) return true;
    if (err.status != null) return false;
    if (globalThis.navigator?.onLine === false) return true;
    return err instanceof TypeError || /network|fetch|offline|failed to fetch|load failed/i.test(String(err.message || ""));
  }

  function failureText(err, sentLines, otherwise) {
    if (isOfflineError(err)) {
      return tt("kb.groupErrorOffline", "网络已断开，未保存；已保留你输入的内容，恢复连接后重试");
    }
    const code = err?.code || err?.data?.code || (err?.status === 409 ? "changed" : "");
    const known = errors.get(code);
    if (!known) return otherwise;
    const idx = (err?.data?.line ?? 0) - 1;
    const raw = sentLines?.[idx];
    const text = typeof raw === "string" ? raw : raw?.text ?? "";
    return say(known, { line: clipLine(text) });
  }

  const loadFailed = () => tt("kb.groupLoadFailed", "读不到设置，稍后再打开看看");
  const saveFailed = () => tt("kb.groupSaveFailed", "没保存上，已保留你输入的内容，稍后再试");

  function kbGroupCardHTML() {
    return `<section class="card set-sec kb-grp-card" id="kb-group-card">
      <div class="kb-grp-head set-row-field">
        <div class="kb-grp-head-left">
          <h4>${ico("users")}${esc(tt("kb.groupTitle", "同事搜知识库"))}</h4>
          <span class="pill off">${esc(tt("kb.groupStatusOff", "未开启"))}</span>
        </div>
        <div class="kb-grp-head-ctrl">
          <span class="kb-grp-switch-lab">${esc(tt("kb.groupEnabled", "允许搜索"))}</span>
          <button type="button" id="kb-group-enabled" class="switch" role="switch" aria-checked="false" disabled
            aria-label="${esc(tt("kb.groupTitle", "同事搜知识库"))}"></button>
        </div>
      </div>
    </section>`;
  }

  // Single shared view + one local request counter across all requests and mounts.
  const state = {
    cfg: null,
    deptView: null,
    cfgLoadErr: null,
    deptLoadErr: null,
    cardErr: null,
    busy: false,
    reqSeq: 0,
    entryReq: 0,
    cfgReq: 0,
    cfgWriteReq: 0,
    deptReq: 0,
    deptWriteReq: 0,
  };
  let activeMount = null;
  let activeSheet = null;
  const sheetState = { kind: null, deptDraft: null, blockDraft: null, whyState: null };

  const live = () => Boolean(activeMount && activeMount.pollCtrl.active && activeMount.root.isConnected);
  const currentRoot = () => activeMount?.root || null;

  function compareCfgVersion(a, b) {
    const ta = Number(a?.takeover || 0);
    const tb = Number(b?.takeover || 0);
    if (ta !== tb) return ta - tb;
    return Number(a?.version || 0) - Number(b?.version || 0);
  }

  // Every GET, poll, switch, and save response enters through this single apply function.
  function applyResponse(kind, incoming, req, source) {
    if (!incoming || req < state.entryReq) return false;
    if (kind === "cfg") {
      if (req < state.cfgWriteReq) return false;
      if (state.cfg) {
        const cmp = compareCfgVersion(incoming, state.cfg);
        if (cmp < 0) return false;
        if (cmp === 0 && req < state.cfgReq) return false;
      }
      if (source === "poll" && sheetState.blockDraft) {
        // Polling may only update counts for the same version while a draft is open;
        // never silently advance cfg/draft past another device's edit.
        if (!state.cfg || compareCfgVersion(incoming, state.cfg) !== 0) return false;
        state.cfg = {
          ...state.cfg,
          allowed: incoming.allowed,
          blocked: incoming.blocked,
          pending: incoming.pending,
        };
      } else {
        state.cfg = incoming;
      }
      state.cfgReq = Math.max(state.cfgReq, req);
      if (source === "write") state.cfgWriteReq = Math.max(state.cfgWriteReq, req);
      state.cfgLoadErr = null;
      return true;
    }
    if (kind === "dept") {
      if (req < state.deptWriteReq || req < state.deptReq) return false;
      state.deptView = incoming;
      state.deptReq = Math.max(state.deptReq, req);
      if (source === "write") state.deptWriteReq = Math.max(state.deptWriteReq, req);
      state.deptLoadErr = null;
      return true;
    }
    return false;
  }

  function onSettingsRoute() {
    if (typeof location === "undefined" || !location.hash) return true;
    return location.hash.startsWith("#/auto/hooks/ext/kb");
  }

  function destroySheet() {
    if (sheetState.whyState) clearTimeout(sheetState.whyState.timer);
    sheetState.kind = null;
    sheetState.deptDraft = null;
    sheetState.blockDraft = null;
    sheetState.whyState = null;
    const dlg = activeSheet;
    activeSheet = null;
    if (!dlg) return;
    shared.resetSheetEdits?.(dlg);
    if (dlg.open && typeof dlg.close === "function") {
      try { dlg.close(); } catch {}
    }
    dlg.remove?.();
  }

  function leavePage() {
    state.entryReq = ++state.reqSeq;
    state.busy = false;
    destroySheet();
  }

  function stopKBGroupPoll() {
    if (activeMount) {
      activeMount.pollCtrl.stop();
      activeMount = null;
    }
    // Keep the open sheet and its draft when re-mounting in place (language switch).
    if (!onSettingsRoute()) leavePage();
  }

  globalThis.addEventListener?.("hashchange", () => {
    if (!onSettingsRoute()) leavePage();
  });
  globalThis.DuomuI18n?.onChange?.(() => {
    if (live()) drawCard();
    if (activeSheet && sheetState.kind) renderSheet(activeSheet);
  });

  const savedMentions = () => (state.cfg?.block || []).filter((b) => Boolean(b.mention)).map((b) => b.text);
  const savedNames = () => (state.cfg?.block || []).filter((b) => !b.mention).map((b) => b.text);
  const savedDepts = () => Array.isArray(state.deptView?.departments) ? state.deptView.departments : [];
  const nonNegInt = (v) => (typeof v === "number" && Number.isFinite(v) && v >= 0 ? Math.trunc(v) : null);
  const pendingCount = () => nonNegInt(state.cfg?.pending);
  const allowedCount = () => nonNegInt(state.cfg?.allowed);
  const blockedCount = () => nonNegInt(state.cfg?.blocked);
  const hasBlockList = () => Boolean(state.cfg?.block?.length);
  const isUncounted = () => hasBlockList() && pendingCount() === null;
  const isChecking = () => hasBlockList() && (pendingCount() === null || pendingCount() > 0);
  const pendingIsRealZero = () => hasBlockList() && pendingCount() === 0;

  function schedulePoll() {
    const mount = activeMount;
    if (!mount) return;
    const pollCtrl = mount.pollCtrl;
    clearTimeout(pollCtrl.timer);
    if (!live() || !isChecking()) return;
    pollCtrl.timer = setTimeout(async () => {
      if (activeMount?.pollCtrl !== pollCtrl || !live() || !isChecking()) return;
      const req = ++state.reqSeq;
      try {
        const fresh = await shared.api(PATH);
        if (activeMount?.pollCtrl !== pollCtrl || !live()) return;
        if (applyResponse("cfg", fresh, req, "poll")) drawCard();
      } catch {
        // Keep last known counts; retry next tick while checking.
      }
      if (activeMount?.pollCtrl === pollCtrl && live()) schedulePoll();
    }, POLL_MS);
  }

  function statusPillHTML() {
    const hasProblem = Boolean(state.cfg?.problem) || state.deptView?.problem === "damaged" || (state.cfg?.enabled && state.deptView?.problem === "none");
    if (hasProblem) return `<span class="pill attn">${esc(tt("kb.groupStatusReview", "需核对"))}</span>`;
    if (state.deptView?.proposed) return `<span class="pill attn">${esc(tt("kb.groupStatusProposed", "有新名单"))}</span>`;
    if (isUncounted()) return `<span class="pill info busy">${esc(tt("kb.groupStatusCounting", "统计中"))}</span>`;
    if (isChecking()) return `<span class="pill info busy">${esc(tt("kb.groupStatusChecking", "重判中"))}</span>`;
    if (state.cfg?.enabled) return `<span class="pill ok">${esc(tt("kb.groupStatusOn", "已开启"))}</span>`;
    return `<span class="pill off">${esc(tt("kb.groupStatusOff", "未开启"))}</span>`;
  }

  function progressHTML() {
    if (!isChecking()) return "";
    const allowed = allowedCount();
    const blocked = blockedCount();
    const pending = pendingCount();
    const hasTotals = allowed !== null && blocked !== null && pending !== null;
    const done = hasTotals ? allowed + blocked : 0;
    const total = hasTotals ? done + pending : 0;
    const pct = total > 0 ? Math.min(100, Math.round((done / total) * 100)) : 0;
    const heading = pending === null
      ? tt("kb.groupCountingTitle", "名单已保存，正在统计待判条目")
      : tt("kb.groupCheckingTitle", "名单已保存，正在重新判断");
    const right = pending === null
      ? tt("kb.groupNotCounted", "未统计")
      : hasTotals && total > 0
        ? `${tt("kb.groupCheckingCount", "{done} / {total}", { done: fmtNum(done), total: fmtNum(total) })} · ${pct}%`
        : tt("kb.groupCheckingPendingOnly", "待判 {n}", { n: fmtNum(pending) });
    const note = pending === null
      ? tt("kb.groupUncounted", "还没数清有多少条要检查，判完前暂不可开启")
      : tt("kb.groupPending", "未判完的 {n} 条暂不给，判完后才可开启", { n: fmtNum(pending) });
    const barWidth = hasTotals && total > 0 ? pct : 18;
    return `<div class="kb-grp-prog" role="status">
      <div class="kb-grp-prog-top">
        <strong>${esc(heading)}</strong>
        <span class="muted tnum">${esc(right)}</span>
      </div>
      <div class="kb-grp-prog-track"><div class="kb-grp-prog-fill" style="width:${barWidth}%"></div></div>
      <div class="kb-grp-prog-note">${esc(note)}</div>
    </div>`;
  }

  function cardAlertHTML() {
    const parts = [];
    if (state.cardErr) parts.push(state.cardErr());
    if (state.cfgLoadErr) parts.push(state.cfgLoadErr());
    if (state.cfg?.problem && problems.has(state.cfg.problem)) parts.push(say(problems.get(state.cfg.problem)));
    if (state.deptLoadErr) parts.push(tt("kb.groupDepartmentsUnread", "部门名单没读到，现在不能保存，稍后再打开看看"));
    else if (state.deptView?.problem && departmentProblems.has(state.deptView.problem) && (state.cfg?.enabled || state.deptView.problem === "damaged")) {
      parts.push(say(departmentProblems.get(state.deptView.problem)));
    }
    if (parts.length) {
      const isErr = Boolean(state.cardErr || state.cfgLoadErr || state.deptLoadErr || state.cfg?.problem === "damaged" || state.deptView?.problem === "damaged");
      const retryBtn = (state.cfgLoadErr || state.deptLoadErr)
        ? `<button type="button" class="btn small" data-kb-grp-act="reload">${esc(tt("kb.retry", "重试"))}</button>`
        : state.cfg?.problem
          ? `<button type="button" class="btn small" data-kb-grp-open="block">${esc(tt("kb.groupDepartmentsReview", "去核对"))}</button>`
          : "";
      return `<div class="kb-grp-alert${isErr ? " is-err" : ""}" role="alert">
        <div class="kb-grp-alert-main">${ico("triangle-alert")}<span class="kb-grp-alert-text">${esc(parts.join(tt("kb.groupAnd", "。")))}</span></div>
        ${retryBtn}
      </div>`;
    }
    if (state.deptView?.proposed) {
      const p = state.deptView.proposed;
      return `<div class="kb-grp-alert" role="status">
        <div class="kb-grp-alert-main">${ico("triangle-alert")}<span class="kb-grp-alert-text">${esc(tt("kb.groupDepartmentsProposedShort",
          "新部门名单待确认（共 {count} 个，+{add} / -{rem}）",
          { count: p.count, add: p.added?.length ?? 0, rem: p.removed?.length ?? 0 }))}</span></div>
        <button type="button" class="btn small" data-kb-grp-open="depts">${esc(tt("kb.groupDepartmentsReview", "去核对"))}</button>
      </div>`;
    }
    return "";
  }

  function deptPreview() {
    const list = savedDepts();
    if (!list.length) return tt("kb.groupDepartmentsEmptySub", "尚未添加可提问部门");
    if (list.length === 1) return list[0];
    return tt("kb.groupDepartmentsMore", "{first} 等", { first: list[0] });
  }

  function blockPreview() {
    const all = [...savedMentions(), ...savedNames()];
    if (!all.length) return tt("kb.groupBlockEmptySub", "尚未添加屏蔽项");
    const head = all.slice(0, 3).join(tt("kb.groupAnd", "。") === "。" ? "、" : ", ");
    return all.length > 3 ? tt("kb.groupDepartmentsMore", "{first} 等", { first: head }) : head;
  }

  function statsHTML() {
    const hasBlock = hasBlockList();
    const allowed = allowedCount();
    const blocked = blockedCount();
    const pending = pendingCount();
    let nums = "";
    if (!hasBlock) {
      nums = `<span class="kb-grp-stat">${esc(tt("kb.groupStatsEmpty", "未填不给名单"))}</span>`;
    } else if (pending === null) {
      nums = `<span class="kb-grp-stat is-info"><span>${esc(tt("kb.groupStatPending", "待判"))}</span><strong>${esc(tt("kb.groupNotCounted", "未统计"))}</strong></span>`;
    } else if (allowed !== null && blocked !== null) {
      nums = `<span class="kb-grp-stat is-ok"><span>${esc(tt("kb.groupStatAllowed", "可给"))}</span><strong>${esc(fmtNum(allowed))}</strong></span>
        <span class="kb-grp-stat"><span>${esc(tt("kb.groupStatBlocked", "已挡"))}</span><strong>${esc(fmtNum(blocked))}</strong></span>
        <span class="kb-grp-stat${pending > 0 ? " is-info" : ""}"><span>${esc(tt("kb.groupStatPending", "待判"))}</span><strong>${esc(fmtNum(pending))}</strong></span>`;
    } else {
      nums = `<span class="kb-grp-stat${pending > 0 ? " is-info" : ""}"><span>${esc(tt("kb.groupStatPending", "待判"))}</span><strong>${esc(fmtNum(pending))}</strong></span>`;
    }
    return `<div class="kb-grp-stats">
      <div class="kb-grp-stat-nums">${nums}</div>
      <button type="button" class="btn ghost small" id="kb-group-inspect" data-kb-grp-open="why"${hasBlock ? "" : " disabled"}>${ico("search")}<span>${esc(tt("kb.groupInspect", "查原因"))}</span></button>
    </div>`;
  }

  function drawCard() {
    const root = currentRoot();
    if (!live() || !root) return;
    const title = tt("kb.groupTitle", "同事搜知识库");
    const deptCount = state.deptView ? (state.deptView.count ?? savedDepts().length) : 0;
    const deptAttn = Boolean(state.deptView?.problem === "damaged" || state.deptView?.proposed || (state.cfg?.enabled && state.deptView?.problem === "none"));
    const mCount = savedMentions().length;
    const eCount = savedNames().length;
    const unseen = !state.deptView;
    // Turning on requires no problem and a real pending=0.
    // Turning off stays available whenever the server can accept it (not damaged).
    const canTurnOff = Boolean(state.cfg?.enabled) && state.cfg.problem !== "damaged";
    const canTurnOn = !state.cfg?.enabled && !state.cfg?.problem && pendingIsRealZero();
    const toggleDisabled = state.busy || !state.cfg || unseen || !(canTurnOff || canTurnOn);

    root.innerHTML = `<div class="kb-grp-head set-row-field">
        <div class="kb-grp-head-left">
          <h4>${ico("users")}${esc(title)}</h4>
          ${statusPillHTML()}
        </div>
        <div class="kb-grp-head-ctrl">
          <span class="kb-grp-switch-lab">${esc(tt("kb.groupEnabled", "允许搜索"))}</span>
          <button type="button" id="kb-group-enabled" class="switch" role="switch"
            aria-checked="${state.cfg?.enabled === true}"${toggleDisabled ? " disabled" : ""}
            aria-label="${esc(title)}"></button>
        </div>
      </div>
      ${progressHTML()}
      ${cardAlertHTML()}
      <div class="kb-grp-nav-list">
        <button type="button" class="kb-grp-nav-row${deptAttn ? " is-attn" : ""}" id="kb-group-open-depts" data-kb-grp-open="depts"${state.deptView ? "" : " disabled"}>
          <span class="kb-grp-nav-l">
            <span class="kb-grp-nav-title">${esc(tt("kb.groupDepartments", "可提问部门"))}</span>
            <span class="kb-grp-nav-sub">${esc(state.deptView ? deptPreview() : tt("kb.groupDepartmentsLoading", "正在读部门名单，读到后才能保存"))}</span>
          </span>
          <span class="kb-grp-nav-r${deptAttn ? " is-attn" : ""}">
            <span>${esc(deptCount > 0 ? tt("kb.groupDepartmentsCount", "{n} 个", { n: deptCount }) : tt("kb.groupDepartmentsCountEmpty", "未设置"))}</span>
            ${ico("chevron-right")}
          </span>
        </button>
        <button type="button" class="kb-grp-nav-row${state.cfg?.problem ? " is-attn" : ""}" id="kb-group-open-block" data-kb-grp-open="block"${state.cfg ? "" : " disabled"}>
          <span class="kb-grp-nav-l">
            <span class="kb-grp-nav-title">${esc(tt("kb.groupBlockTitle", "不给的内容"))}</span>
            <span class="kb-grp-nav-sub">${esc(state.cfg ? blockPreview() : "")}</span>
          </span>
          <span class="kb-grp-nav-r${state.cfg?.problem ? " is-attn" : ""}">
            <span>${esc(tt("kb.groupBlockCount", "提到 {m} · 按名 {e}", { m: mCount, e: eCount }))}</span>
            ${ico("chevron-right")}
          </span>
        </button>
      </div>
      ${statsHTML()}`;

    const shownEnabled = state.cfg?.enabled === true;
    root.querySelector("#kb-group-enabled")?.addEventListener("click", () => void toggleEnabled(!shownEnabled));
    root.querySelector('[data-kb-grp-act="reload"]')?.addEventListener("click", () => void loadAll());
    for (const btn of root.querySelectorAll("[data-kb-grp-open]")) {
      btn.addEventListener("click", () => openSheet(btn.dataset.kbGrpOpen));
    }
  }

  async function toggleEnabled(targetEnabled) {
    if (state.busy || !state.cfg || !state.deptView) return;
    const wantEnabled = Boolean(targetEnabled);
    if (wantEnabled ? (state.cfg.problem || !pendingIsRealZero()) : state.cfg.problem === "damaged") return;
    const req = ++state.reqSeq;
    const next = { enabled: wantEnabled, block: state.cfg.block };
    const body = { ...next, version: state.cfg.version, takeover: state.cfg.takeover, departments: state.deptView.digest ?? "" };
    state.busy = true;
    state.cardErr = null;
    drawCard();
    try {
      const savedCfg = await shared.api(PATH, { body });
      const applied = applyResponse("cfg", savedCfg, req, "write");
      if (req < state.entryReq) {
        if (live() && (!state.cfg || compareCfgVersion(savedCfg, state.cfg) > 0)) void loadAll();
        return;
      }
      if (applied) shared.toast?.(tt("kb.saved", "已保存"));
    } catch (err) {
      if (req < state.entryReq) return;
      state.cardErr = () => failureText(err, next.block, saveFailed());
      if (err?.status === 409) {
        const refreshReq = ++state.reqSeq;
        await Promise.all([
          shared.api(PATH).then((fresh) => applyResponse("cfg", fresh, refreshReq, "get")).catch(() => {}),
          shared.api(DEPARTMENTS).then((fresh) => applyResponse("dept", fresh, refreshReq, "get")).catch(() => {}),
        ]);
        if (refreshReq < state.entryReq) return;
      }
    }
    if (req < state.entryReq) return;
    state.busy = false;
    drawCard();
    schedulePoll();
  }

  // === Sheet Lifecycle ===
  function ensureDialog() {
    if (activeSheet && activeSheet.isConnected) return activeSheet;
    const dlg = document.createElement("dialog");
    dlg.className = "sheet kb-grp-sheet";
    dlg.id = "kb-grp-sheet";
    dlg.addEventListener("click", (ev) => {
      if (ev.target === dlg) closeSheet();
    });
    dlg.addEventListener("close", () => {
      if (sheetState.whyState) clearTimeout(sheetState.whyState.timer);
      sheetState.kind = null;
      sheetState.deptDraft = null;
      sheetState.blockDraft = null;
      sheetState.whyState = null;
      if (activeSheet === dlg) activeSheet = null;
      dlg.remove();
    });
    document.body.append(dlg);
    activeSheet = dlg;
    return dlg;
  }

  function closeSheet() {
    destroySheet();
  }

  function openSheet(kind) {
    if (kind === "depts" && !state.deptView) return;
    if ((kind === "block" || kind === "why") && !state.cfg) return;
    sheetState.kind = kind;
    if (kind === "depts") {
      const items = [...savedDepts()];
      sheetState.deptDraft = {
        baseDigest: state.deptView.digest ?? "",
        baseItems: [...items],
        baseProblem: state.deptView.problem || "",
        items,
        filter: "",
        pasteOpen: items.length === 0,
        pasteDraft: "",
        limit: LIST_PAGE,
        saving: false,
        error: null,
      };
    } else if (kind === "block") {
      const mentions = savedMentions();
      const names = savedNames();
      sheetState.blockDraft = {
        baseVersion: state.cfg.version,
        baseTakeover: state.cfg.takeover,
        baseEnabled: Boolean(state.cfg.enabled),
        baseProblem: state.cfg.problem || "",
        baseDeptDigest: state.deptView?.digest ?? "",
        hasDeptDigest: Boolean(state.deptView),
        baseBlock: (state.cfg.block || []).map((b) => (b.mention ? { text: b.text, mention: true } : { text: b.text })),
        baseMentions: [...mentions],
        baseNames: [...names],
        mentions,
        names,
        tab: "mentions",
        filter: "",
        pasteOpen: mentions.length === 0 && names.length === 0,
        pasteDraft: "",
        limit: LIST_PAGE,
        saving: false,
        error: null,
      };
    } else if (kind === "why") {
      sheetState.whyState = { query: "", loading: true, items: [], allowed: allowedCount(), blocked: blockedCount(), pending: pendingCount(), error: null, seq: 0, timer: 0 };
    }
    const dlg = ensureDialog();
    renderSheet(dlg);
    if (!dlg.open && typeof dlg.showModal === "function") dlg.showModal();
    if (kind === "why") void runInspect("");
  }

  // === Departments Sheet ===
  function deptListInnerHTML() {
    const deptDraft = sheetState.deptDraft;
    const q = deptDraft.filter.trim().toLowerCase();
    const filtered = [];
    for (let i = 0; i < deptDraft.items.length; i++) {
      const name = deptDraft.items[i];
      if (!q || name.toLowerCase().includes(q)) filtered.push({ name, idx: i });
    }
    const shown = filtered.slice(0, deptDraft.limit);
    const more = filtered.length - shown.length;
    const rows = shown.length
      ? shown.map((it) => `<div class="kb-grp-item">
          <span class="kb-grp-item-name" title="${esc(it.name)}">${esc(it.name)}</span>
          <span class="kb-grp-item-acts">
            <button type="button" class="icon-btn kb-grp-rm" data-kb-grp-rm-dept="${it.idx}" aria-label="${esc(tt("kb.remove", "移除"))}"${deptDraft.saving ? " disabled" : ""}>${ico("x")}</button>
          </span>
        </div>`).join("")
      : `<div class="kb-grp-list-empty">${esc(q ? tt("kb.groupFilterEmpty", "没有匹配项") : tt("kb.groupListEmpty", "暂无条目"))}</div>`;
    return `<div class="kb-grp-list-scroll${deptDraft.pasteOpen ? " has-paste" : ""}">${rows}</div>
      <div class="kb-grp-list-foot">
        <span>${esc(tt("kb.groupShowing", "显示 {shown} / {total}", { shown: shown.length, total: filtered.length }))}</span>
        ${more > 0 ? `<button type="button" class="btn ghost small" data-kb-grp-act="dept-more"${deptDraft.saving ? " disabled" : ""}>${esc(tt("kb.groupShowMore", "再显示 {n} 条", { n: Math.min(LIST_PAGE, more) }))}</button>` : ""}
      </div>`;
  }

  function deptDirty(draft = sheetState.deptDraft) {
    return Boolean(draft) && !sameDepts(draft.items, draft.baseItems);
  }

  function proposalBannerHTML() {
    const deptDraft = sheetState.deptDraft;
    const p = state.deptView?.proposed;
    if (!p) return "";
    const nameList = (title, list) => list?.length
      ? `<details class="kb-grp-changes"><summary>${esc(title)}</summary><ul>${list.map((name) => `<li>${esc(name)}</li>`).join("")}</ul></details>`
      : "";
    const disableConfirm = deptDraft.saving || deptDirty(deptDraft) || splitLines(deptDraft.pasteDraft).length > 0;
    return `<div class="kb-grp-proposal">
      <div>${esc(tt("kb.groupDepartmentsProposed", "有一份新名单等你确认：共 {count} 个部门，{day} 提交。确认后替换现在的。", { count: p.count, day: fmtDay(p.at) }))}</div>
      ${nameList(tt("kb.groupDepartmentsAdded", "新增 {n} 个", { n: p.added?.length ?? 0 }), p.added)}
      ${nameList(tt("kb.groupDepartmentsRemoved", "去掉 {n} 个", { n: p.removed?.length ?? 0 }), p.removed)}
      <div><button type="button" class="btn small primary" id="kb-group-departments-confirm"${disableConfirm ? " disabled" : ""}>${esc(tt("kb.groupDepartmentsConfirm", "确认新名单"))}</button></div>
    </div>`;
  }

  function renderDeptsSheet(dlg) {
    const deptDraft = sheetState.deptDraft;
    const dirty = deptDirty(deptDraft);
    const changes = diffCount(normDepts(deptDraft.baseItems), normDepts(deptDraft.items));
    const pasteLines = splitLines(deptDraft.pasteDraft);
    const locked = deptDraft.saving;
    const canSave = !locked && (dirty || Boolean(deptDraft.baseProblem)) && normDepts(deptDraft.items).length > 0;
    dlg.innerHTML = `<div class="sheet-handle"></div>
      <div class="sheet-head">
        <h3>${esc(tt("kb.groupDepartments", "可提问部门"))} <span class="sheet-head-count" id="kb-grp-dept-count">${deptDraft.items.length}</span></h3>
        <button type="button" class="icon-btn" data-kb-grp-act="close" aria-label="${esc(tt("kb.close", "关闭"))}">${ico("x")}</button>
      </div>
      <div class="sheet-body">
        ${proposalBannerHTML()}
        ${deptDraft.error ? `<div class="kb-grp-alert is-err" role="alert"><div class="kb-grp-alert-main">${ico("triangle-alert")}<span class="kb-grp-alert-text">${esc(deptDraft.error())}</span></div></div>` : ""}
        <div class="kb-grp-toolbar">
          <div class="input-group">
            ${ico("search")}
            <input type="search" id="kb-grp-dept-search" value="${esc(deptDraft.filter)}" placeholder="${esc(tt("kb.groupSearchDeptPh", "搜索部门名…"))}" aria-label="${esc(tt("kb.groupSearchDeptPh", "搜索部门名…"))}"${locked ? " disabled" : ""}>
          </div>
          <div class="kb-grp-acts">
            <button type="button" class="btn small" id="kb-grp-dept-paste-toggle" data-kb-grp-act="dept-toggle-paste"${locked ? " disabled" : ""}>${esc(deptDraft.pasteOpen ? tt("kb.groupClosePaste", "收起粘贴") : tt("kb.groupBulkPaste", "批量粘贴"))}</button>
          </div>
        </div>
        ${deptDraft.pasteOpen ? `<div class="kb-grp-paste">
          <div class="kb-grp-paste-head"><b>${esc(tt("kb.groupPasteDeptTitle", "批量粘贴部门名"))}</b></div>
          <textarea id="kb-grp-dept-paste" rows="3" spellcheck="false" placeholder="${esc(tt("kb.groupPasteDeptPh", "每行一个完整部门名…"))}"${locked ? " disabled" : ""}>${esc(deptDraft.pasteDraft)}</textarea>
          <div class="kb-grp-paste-foot">
            <span class="tnum" id="kb-grp-paste-ready">${pasteLines.length ? esc(tt("kb.groupPasteReady", "{n} 行待加入", { n: pasteLines.length })) : ""}</span>
            <div class="kb-grp-acts">
              <button type="button" class="btn small ghost" data-kb-grp-act="dept-toggle-paste"${locked ? " disabled" : ""}>${esc(tt("kb.groupCancel", "取消"))}</button>
              <button type="button" class="btn small primary" id="kb-grp-dept-paste-apply" data-kb-grp-act="dept-apply-paste"${locked || !pasteLines.length ? " disabled" : ""}>${esc(tt("kb.groupPasteAdd", "加入名单（{n} 行）", { n: pasteLines.length }))}</button>
            </div>
          </div>
        </div>` : ""}
        <div class="kb-grp-list-box" id="kb-grp-dept-list">${deptListInnerHTML()}</div>
      </div>
      <div class="sheet-foot">
        <div class="kb-grp-foot-row">
          <span class="kb-grp-foot-status">${esc(locked ? tt("kb.groupSaving", "保存中…") : dirty ? tt("kb.groupDirtyCount", "已改 {n} 处", { n: changes }) : tt("kb.groupSynced", "已同步"))}</span>
          <div class="kb-grp-foot-btns">
            <button type="button" class="btn small ghost" data-kb-grp-act="close">${esc(tt("kb.groupCancel", "取消"))}</button>
            <button type="button" class="btn small primary" id="kb-grp-dept-save" data-kb-grp-act="dept-save"${canSave ? "" : " disabled"}>${esc(locked ? tt("kb.groupSaving", "保存中…") : tt("kb.groupSave", "保存名单"))}</button>
          </div>
        </div>
      </div>`;
    bindDeptsSheet(dlg);
  }

  function bindDeptsSheet(dlg) {
    const deptDraft = sheetState.deptDraft;
    const search = dlg.querySelector("#kb-grp-dept-search");
    search?.addEventListener("input", () => {
      if (deptDraft.saving) return;
      deptDraft.filter = search.value;
      deptDraft.limit = LIST_PAGE;
      const box = dlg.querySelector("#kb-grp-dept-list");
      if (box) {
        box.innerHTML = deptListInnerHTML();
        bindDeptListButtons(dlg, box);
      }
    });
    const paste = dlg.querySelector("#kb-grp-dept-paste");
    paste?.addEventListener("input", () => {
      if (deptDraft.saving) return;
      deptDraft.pasteDraft = paste.value;
      const n = splitLines(paste.value).length;
      const ready = dlg.querySelector("#kb-grp-paste-ready");
      const apply = dlg.querySelector("#kb-grp-dept-paste-apply");
      const confirmBtn = dlg.querySelector("#kb-group-departments-confirm");
      if (ready) ready.textContent = n ? tt("kb.groupPasteReady", "{n} 行待加入", { n }) : "";
      if (apply) {
        apply.disabled = !n;
        apply.textContent = tt("kb.groupPasteAdd", "加入名单（{n} 行）", { n });
      }
      if (confirmBtn) confirmBtn.disabled = deptDraft.saving || deptDirty(deptDraft) || n > 0;
    });
    paste?.addEventListener("keydown", (ev) => {
      if (deptDraft.saving) return;
      if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter") {
        ev.preventDefault();
        applyDeptPaste(dlg);
      }
    });
    dlg.querySelector("#kb-group-departments-confirm")?.addEventListener("click", () => void confirmProposed(dlg));
    for (const btn of dlg.querySelectorAll("[data-kb-grp-act]")) {
      btn.addEventListener("click", () => {
        const act = btn.dataset.kbGrpAct;
        if (act === "close") { closeSheet(); return; }
        if (deptDraft.saving) return;
        if (act === "dept-toggle-paste") { deptDraft.pasteOpen = !deptDraft.pasteOpen; renderDeptsSheet(dlg); }
        else if (act === "dept-apply-paste") applyDeptPaste(dlg);
        else if (act === "dept-save") void saveDepts(dlg);
      });
    }
    bindDeptListButtons(dlg, dlg.querySelector("#kb-grp-dept-list") || dlg);
  }

  function bindDeptListButtons(dlg, scope) {
    const deptDraft = sheetState.deptDraft;
    for (const btn of scope.querySelectorAll("[data-kb-grp-rm-dept]")) {
      btn.addEventListener("click", () => {
        if (deptDraft.saving) return;
        const idx = Number(btn.dataset.kbGrpRmDept);
        if (Number.isInteger(idx) && idx >= 0 && idx < deptDraft.items.length) {
          deptDraft.items.splice(idx, 1);
          deptDraft.error = null;
          renderDeptsSheet(dlg);
        }
      });
    }
    scope.querySelector('[data-kb-grp-act="dept-more"]')?.addEventListener("click", () => {
      if (deptDraft.saving) return;
      deptDraft.limit += LIST_PAGE;
      const box = dlg.querySelector("#kb-grp-dept-list");
      if (box) {
        box.innerHTML = deptListInnerHTML();
        bindDeptListButtons(dlg, box);
      }
    });
  }

  function applyDeptPaste(dlg) {
    const deptDraft = sheetState.deptDraft;
    if (deptDraft.saving) return;
    const added = splitLines(deptDraft.pasteDraft);
    if (!added.length) return;
    const have = new Set(deptDraft.items);
    for (let i = added.length - 1; i >= 0; i--) {
      if (!have.has(added[i])) {
        have.add(added[i]);
        deptDraft.items.unshift(added[i]);
      }
    }
    deptDraft.pasteDraft = "";
    deptDraft.pasteOpen = false;
    deptDraft.error = null;
    renderDeptsSheet(dlg);
  }

  async function confirmProposed(dlg) {
    const myDraft = sheetState.deptDraft;
    const myDlg = dlg;
    if (!myDraft || myDraft.saving || !state.deptView?.proposed) return;
    if (deptDirty(myDraft) || splitLines(myDraft.pasteDraft).length > 0) return;
    const stillMine = () => activeSheet === myDlg && sheetState.kind === "depts" && sheetState.deptDraft === myDraft;
    const req = ++state.reqSeq;
    myDraft.saving = true;
    myDraft.error = null;
    renderDeptsSheet(myDlg);
    try {
      const fresh = await shared.api(DEPARTMENTS, { body: { digest: state.deptView.proposed.digest } });
      const applied = applyResponse("dept", fresh, req, "write");
      myDraft.saving = false;
      const wasMine = stillMine();
      if (wasMine) {
        shared.toast?.(tt("kb.saved", "已保存"));
        closeSheet();
      }
      if (applied) drawCard();
      else if (live()) void loadAll();
      return;
    } catch (err) {
      if (!stillMine()) {
        myDraft.saving = false;
        return;
      }
      myDraft.error = () => failureText(err, null, saveFailed());
      if (err?.status === 409) {
        const refreshReq = ++state.reqSeq;
        const fresh = await shared.api(DEPARTMENTS).catch(() => null);
        applyResponse("dept", fresh, refreshReq, "get");
      }
    }
    myDraft.saving = false;
    drawCard();
    if (stillMine()) renderDeptsSheet(myDlg);
  }

  async function saveDepts(dlg) {
    const myDraft = sheetState.deptDraft;
    const myDlg = dlg;
    if (!myDraft || myDraft.saving) return;
    const stillMine = () => activeSheet === myDlg && sheetState.kind === "depts" && sheetState.deptDraft === myDraft;
    const unapplied = splitLines(myDraft.pasteDraft).length;
    if (unapplied > 0) {
      myDraft.pasteOpen = true;
      myDraft.error = () => tt("kb.groupUnappliedPaste", "粘贴框里还有 {n} 行未加入名单，请先点「加入名单」或清空后再保存", { n: unapplied });
      renderDeptsSheet(myDlg);
      myDlg.querySelector("#kb-grp-dept-paste")?.focus?.();
      return;
    }
    const next = normDepts(myDraft.items);
    if (!next.length) {
      myDraft.error = () => say(errors.get("empty_departments"));
      renderDeptsSheet(myDlg);
      return;
    }
    if (!deptDirty(myDraft) && !myDraft.baseProblem) return;
    const req = ++state.reqSeq;
    myDraft.saving = true;
    myDraft.error = null;
    renderDeptsSheet(myDlg);
    try {
      const fresh = await shared.api(DEPARTMENTS, {
        body: { digest: myDraft.baseDigest, departments: next },
      });
      const applied = applyResponse("dept", fresh, req, "write");
      myDraft.saving = false;
      const wasMine = stillMine();
      if (wasMine) {
        shared.toast?.(tt("kb.saved", "已保存"));
        closeSheet();
      }
      if (applied) drawCard();
      else if (live()) void loadAll();
      return;
    } catch (err) {
      if (!stillMine()) {
        myDraft.saving = false;
        return;
      }
      if (err?.status === 409) {
        const refreshReq = ++state.reqSeq;
        const fresh = await shared.api(DEPARTMENTS).catch(() => null);
        if (fresh) {
          const latest = Array.isArray(fresh.departments) ? fresh.departments : [];
          myDraft.items = mergeList(myDraft.baseItems, myDraft.items, latest);
          myDraft.baseItems = [...latest];
          myDraft.baseDigest = fresh.digest ?? "";
          myDraft.baseProblem = fresh.problem || "";
          applyResponse("dept", fresh, refreshReq, "get");
          const q = myDraft.filter.trim().toLowerCase();
          if (q && myDraft.items.some((x) => !x.toLowerCase().includes(q))) {
            myDraft.filter = "";
          }
          const needsSave = deptDirty(myDraft) || Boolean(myDraft.baseProblem);
          myDraft.error = () => needsSave
            ? tt("kb.groupErrorMerged", "名单刚在别处改过，已按最新名单合并你的增删。核对后再点保存")
            : tt("kb.groupErrorMergedSynced", "名单刚在别处改过，改动与最新名单一致，已同步，无需再保存");
        } else {
          myDraft.error = () => failureText(err, next, saveFailed());
        }
      } else {
        myDraft.error = () => failureText(err, next, saveFailed());
      }
    }
    myDraft.saving = false;
    drawCard();
    if (stillMine()) renderDeptsSheet(myDlg);
  }

  // === Withheld Content Sheet ===
  function currentBlockList(draft = sheetState.blockDraft) {
    return draft.tab === "mentions" ? draft.mentions : draft.names;
  }

  function blockListInnerHTML() {
    const blockDraft = sheetState.blockDraft;
    const list = currentBlockList(blockDraft);
    const q = blockDraft.filter.trim().toLowerCase();
    const filtered = [];
    for (let i = 0; i < list.length; i++) {
      const text = list[i];
      if (!q || text.toLowerCase().includes(q)) filtered.push({ text, idx: i });
    }
    const shown = filtered.slice(0, blockDraft.limit);
    const more = filtered.length - shown.length;
    const isNames = blockDraft.tab === "names";
    const rows = shown.length
      ? shown.map((it) => {
          const kind = isNames ? blockItemKind(it.text) : "mention";
          const tag = kind === "chat"
            ? `<span class="kb-grp-kind-tag">${esc(tt("kb.groupTagChatId", "群 ID"))}</span>`
            : kind === "doc"
              ? `<span class="kb-grp-kind-tag">${esc(tt("kb.groupTagDocLink", "文档链接"))}</span>`
              : "";
          return `<div class="kb-grp-item">
            <span class="kb-grp-item-name" title="${esc(it.text)}">${esc(it.text)}</span>
            <span class="kb-grp-item-acts">
              ${tag}
              <button type="button" class="icon-btn kb-grp-rm" data-kb-grp-rm-block="${it.idx}" aria-label="${esc(tt("kb.remove", "移除"))}"${blockDraft.saving ? " disabled" : ""}>${ico("x")}</button>
            </span>
          </div>`;
        }).join("")
      : `<div class="kb-grp-list-empty">${esc(q ? tt("kb.groupFilterEmpty", "没有匹配项") : tt("kb.groupListEmpty", "暂无条目"))}</div>`;
    return `<div class="kb-grp-list-scroll${blockDraft.pasteOpen ? " has-paste" : ""}">${rows}</div>
      <div class="kb-grp-list-foot">
        <span>${esc(tt("kb.groupShowing", "显示 {shown} / {total}", { shown: shown.length, total: filtered.length }))}</span>
        ${more > 0 ? `<button type="button" class="btn ghost small" data-kb-grp-act="block-more"${blockDraft.saving ? " disabled" : ""}>${esc(tt("kb.groupShowMore", "再显示 {n} 条", { n: Math.min(LIST_PAGE, more) }))}</button>` : ""}
      </div>`;
  }

  function blockDraftItems(draft = sheetState.blockDraft) {
    return normBlock(draft.mentions, draft.names);
  }

  function blockDirty(draft = sheetState.blockDraft) {
    return Boolean(draft) && !sameBlock(blockDraftItems(draft), draft.baseBlock);
  }

  function blockMentionsDirty(draft = sheetState.blockDraft) {
    return Boolean(draft) && !sameTextSet(draft.mentions, draft.baseMentions);
  }

  function blockDiffCount(draft = sheetState.blockDraft) {
    const toKeys = (arr) => arr.map((x) => (x.mention ? "m:" : "n:") + x.text);
    return diffCount(toKeys(draft.baseBlock), toKeys(blockDraftItems(draft)));
  }

  function blockSaveNoteText(blockDraft, mentionsDirty) {
    if (mentionsDirty && blockDraft.baseEnabled) {
      return tt("kb.groupRecheckTurnsOffNote", "先关搜索并用付费小模型重判，需手动再开");
    }
    if (mentionsDirty) {
      return tt("kb.groupRecheckPaidNote", "保存将用付费小模型重判");
    }
    if (blockDraft.baseEnabled) {
      return tt("kb.groupTurnsOffManualNote", "保存先关搜索，需手动再开");
    }
    return "";
  }

  function renderBlockSheet(dlg) {
    const blockDraft = sheetState.blockDraft;
    const dirty = blockDirty(blockDraft);
    const mentionsDirty = blockMentionsDirty(blockDraft);
    const changes = blockDiffCount(blockDraft);
    const pasteLines = splitLines(blockDraft.pasteDraft);
    const locked = blockDraft.saving;
    const unseenDept = !blockDraft.hasDeptDigest && !state.deptView;
    const canSave = !locked && !unseenDept && (dirty || Boolean(blockDraft.baseProblem));
    const saveNote = blockSaveNoteText(blockDraft, mentionsDirty);
    const saveBtnTxt = locked
      ? tt("kb.groupSaving", "保存中…")
      : mentionsDirty
        ? tt("kb.groupSaveRecheck", "保存并重判")
        : tt("kb.groupSave", "保存名单");
    const statusTxt = locked
      ? tt("kb.groupSaving", "保存中…")
      : dirty
        ? tt("kb.groupDirtyCount", "已改 {n} 处", { n: changes })
        : blockDraft.baseVersion
          ? tt("kb.groupSyncedVersion", "已同步 · v{v}", { v: blockDraft.baseVersion })
          : tt("kb.groupSynced", "已同步");
    dlg.innerHTML = `<div class="sheet-handle"></div>
      <div class="sheet-head">
        <h3>${esc(tt("kb.groupBlockTitle", "不给的内容"))}</h3>
        <button type="button" class="icon-btn" data-kb-grp-act="close" aria-label="${esc(tt("kb.close", "关闭"))}">${ico("x")}</button>
      </div>
      <div class="sheet-body">
        ${blockDraft.error ? `<div class="kb-grp-alert is-err" role="alert"><div class="kb-grp-alert-main">${ico("triangle-alert")}<span class="kb-grp-alert-text">${esc(blockDraft.error())}</span></div></div>` : ""}
        <div class="seg" role="tablist">
          <button type="button" role="tab" aria-selected="${blockDraft.tab === "mentions"}" class="${blockDraft.tab === "mentions" ? "on" : ""}" data-kb-grp-tab="mentions"${locked ? " disabled" : ""}>${esc(tt("kb.groupMentions", "提到就挡"))} (${blockDraft.mentions.length})</button>
          <button type="button" role="tab" aria-selected="${blockDraft.tab === "names"}" class="${blockDraft.tab === "names" ? "on" : ""}" data-kb-grp-tab="names"${locked ? " disabled" : ""}>${esc(tt("kb.groupNames", "只挡此名"))} (${blockDraft.names.length})</button>
        </div>
        <div class="kb-grp-toolbar">
          <div class="input-group">
            ${ico("search")}
            <input type="search" id="kb-grp-block-search" value="${esc(blockDraft.filter)}" placeholder="${esc(tt("kb.groupSearchBlockPh", "搜索关键词或名字…"))}" aria-label="${esc(tt("kb.groupSearchBlockPh", "搜索关键词或名字…"))}"${locked ? " disabled" : ""}>
          </div>
          <div class="kb-grp-acts">
            <button type="button" class="btn small" id="kb-grp-block-paste-toggle" data-kb-grp-act="block-toggle-paste"${locked ? " disabled" : ""}>${esc(blockDraft.pasteOpen ? tt("kb.groupClosePaste", "收起粘贴") : tt("kb.groupBulkPaste", "批量粘贴"))}</button>
          </div>
        </div>
        ${blockDraft.pasteOpen ? `<div class="kb-grp-paste">
          <div class="kb-grp-paste-head">
            <b>${esc(tt("kb.groupPasteBlockTitle", "批量粘贴屏蔽项"))}</b>
          </div>
          <textarea id="kb-grp-block-paste" rows="3" spellcheck="false" placeholder="${esc(tt("kb.groupPasteBlockPh", "每行一条；群 ID 或飞书文档链接放行首"))}"${locked ? " disabled" : ""}>${esc(blockDraft.pasteDraft)}</textarea>
          <div class="kb-grp-paste-foot">
            <span class="tnum" id="kb-grp-paste-ready">${pasteLines.length ? esc(tt("kb.groupPasteReady", "{n} 行待加入", { n: pasteLines.length })) : ""}</span>
            <div class="kb-grp-acts">
              <button type="button" class="btn small ghost" data-kb-grp-act="block-toggle-paste"${locked ? " disabled" : ""}>${esc(tt("kb.groupCancel", "取消"))}</button>
              <button type="button" class="btn small primary" id="kb-grp-block-paste-apply" data-kb-grp-act="block-apply-paste"${locked || !pasteLines.length ? " disabled" : ""}>${esc(tt("kb.groupPasteAdd", "加入名单（{n} 行）", { n: pasteLines.length }))}</button>
            </div>
          </div>
        </div>` : ""}
        <div class="kb-grp-list-box" id="kb-grp-block-list">${blockListInnerHTML()}</div>
      </div>
      <div class="sheet-foot">
        ${saveNote ? `<p class="kb-grp-recheck-note" id="kb-grp-recheck-note">${esc(saveNote)}</p>` : ""}
        <div class="kb-grp-foot-row">
          <span class="kb-grp-foot-status">${esc(statusTxt)}</span>
          <div class="kb-grp-foot-btns">
            <button type="button" class="btn small ghost" data-kb-grp-act="close">${esc(tt("kb.groupCancel", "取消"))}</button>
            <button type="button" class="btn small primary" id="kb-grp-block-save" data-kb-grp-act="block-save"${canSave ? "" : " disabled"}>${esc(saveBtnTxt)}</button>
          </div>
        </div>
      </div>`;
    bindBlockSheet(dlg);
  }

  function bindBlockSheet(dlg) {
    const blockDraft = sheetState.blockDraft;
    for (const tab of dlg.querySelectorAll("[data-kb-grp-tab]")) {
      tab.addEventListener("click", () => {
        if (blockDraft.saving) return;
        blockDraft.tab = tab.dataset.kbGrpTab;
        blockDraft.limit = LIST_PAGE;
        renderBlockSheet(dlg);
      });
    }
    const search = dlg.querySelector("#kb-grp-block-search");
    search?.addEventListener("input", () => {
      if (blockDraft.saving) return;
      blockDraft.filter = search.value;
      blockDraft.limit = LIST_PAGE;
      const box = dlg.querySelector("#kb-grp-block-list");
      if (box) {
        box.innerHTML = blockListInnerHTML();
        bindBlockListButtons(dlg, box);
      }
    });
    const paste = dlg.querySelector("#kb-grp-block-paste");
    paste?.addEventListener("input", () => {
      if (blockDraft.saving) return;
      blockDraft.pasteDraft = paste.value;
      const n = splitLines(paste.value).length;
      const ready = dlg.querySelector("#kb-grp-paste-ready");
      const apply = dlg.querySelector("#kb-grp-block-paste-apply");
      if (ready) ready.textContent = n ? tt("kb.groupPasteReady", "{n} 行待加入", { n }) : "";
      if (apply) {
        apply.disabled = !n;
        apply.textContent = tt("kb.groupPasteAdd", "加入名单（{n} 行）", { n });
      }
    });
    paste?.addEventListener("keydown", (ev) => {
      if (blockDraft.saving) return;
      if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter") {
        ev.preventDefault();
        applyBlockPaste(dlg);
      }
    });
    for (const btn of dlg.querySelectorAll("[data-kb-grp-act]")) {
      btn.addEventListener("click", () => {
        const act = btn.dataset.kbGrpAct;
        if (act === "close") { closeSheet(); return; }
        if (blockDraft.saving) return;
        if (act === "block-toggle-paste") { blockDraft.pasteOpen = !blockDraft.pasteOpen; renderBlockSheet(dlg); }
        else if (act === "block-apply-paste") applyBlockPaste(dlg);
        else if (act === "block-save") void saveBlock(dlg);
      });
    }
    bindBlockListButtons(dlg, dlg.querySelector("#kb-grp-block-list") || dlg);
  }

  function bindBlockListButtons(dlg, scope) {
    const blockDraft = sheetState.blockDraft;
    for (const btn of scope.querySelectorAll("[data-kb-grp-rm-block]")) {
      btn.addEventListener("click", () => {
        if (blockDraft.saving) return;
        const list = currentBlockList(blockDraft);
        const idx = Number(btn.dataset.kbGrpRmBlock);
        if (Number.isInteger(idx) && idx >= 0 && idx < list.length) {
          list.splice(idx, 1);
          blockDraft.error = null;
          renderBlockSheet(dlg);
        }
      });
    }
    scope.querySelector('[data-kb-grp-act="block-more"]')?.addEventListener("click", () => {
      if (blockDraft.saving) return;
      blockDraft.limit += LIST_PAGE;
      const box = dlg.querySelector("#kb-grp-block-list");
      if (box) {
        box.innerHTML = blockListInnerHTML();
        bindBlockListButtons(dlg, box);
      }
    });
  }

  function applyBlockPaste(dlg) {
    const blockDraft = sheetState.blockDraft;
    if (blockDraft.saving) return;
    const added = splitLines(blockDraft.pasteDraft);
    if (!added.length) return;
    const list = currentBlockList(blockDraft);
    const have = new Set(list);
    for (let i = added.length - 1; i >= 0; i--) {
      if (!have.has(added[i])) {
        have.add(added[i]);
        list.unshift(added[i]);
      }
    }
    blockDraft.pasteDraft = "";
    blockDraft.pasteOpen = false;
    blockDraft.error = null;
    renderBlockSheet(dlg);
  }

  async function mergeBlockOnConflict(myDraft) {
    const refreshReq = ++state.reqSeq;
    const [freshCfg, freshDept] = await Promise.all([
      shared.api(PATH).catch(() => null),
      shared.api(DEPARTMENTS).catch(() => null),
    ]);
    if (freshCfg) {
      const latestMentions = (freshCfg.block || []).filter((b) => Boolean(b.mention)).map((b) => b.text);
      const latestNames = (freshCfg.block || []).filter((b) => !b.mention).map((b) => b.text);
      myDraft.mentions = mergeList(myDraft.baseMentions, myDraft.mentions, latestMentions);
      myDraft.names = mergeList(myDraft.baseNames, myDraft.names, latestNames);
      myDraft.baseMentions = [...latestMentions];
      myDraft.baseNames = [...latestNames];
      myDraft.baseBlock = (freshCfg.block || []).map((b) => (b.mention ? { text: b.text, mention: true } : { text: b.text }));
      myDraft.baseVersion = freshCfg.version;
      myDraft.baseTakeover = freshCfg.takeover;
      myDraft.baseEnabled = Boolean(freshCfg.enabled);
      myDraft.baseProblem = freshCfg.problem || "";
      applyResponse("cfg", freshCfg, refreshReq, "get");
      const q = myDraft.filter.trim().toLowerCase();
      if (q && (myDraft.mentions.some((x) => !x.toLowerCase().includes(q)) || myDraft.names.some((x) => !x.toLowerCase().includes(q)))) {
        myDraft.filter = "";
      }
    }
    if (freshDept) {
      myDraft.baseDeptDigest = freshDept.digest ?? "";
      myDraft.hasDeptDigest = true;
      applyResponse("dept", freshDept, refreshReq, "get");
    }
    return { cfgRead: Boolean(freshCfg), deptRead: Boolean(freshDept), enabled: freshCfg ? Boolean(freshCfg.enabled) : null };
  }

  async function saveBlock(dlg) {
    const myDraft = sheetState.blockDraft;
    const myDlg = dlg;
    if (!myDraft || myDraft.saving) return;
    const stillMine = () => activeSheet === myDlg && sheetState.kind === "block" && sheetState.blockDraft === myDraft;
    const unapplied = splitLines(myDraft.pasteDraft).length;
    if (unapplied > 0) {
      myDraft.pasteOpen = true;
      myDraft.error = () => tt("kb.groupUnappliedPaste", "粘贴框里还有 {n} 行未加入名单，请先点「加入名单」或清空后再保存", { n: unapplied });
      renderBlockSheet(myDlg);
      myDlg.querySelector("#kb-grp-block-paste")?.focus?.();
      return;
    }
    const dirty = blockDirty(myDraft);
    if (!dirty && !myDraft.baseProblem) return;
    const nextBlock = blockDraftItems(myDraft);
    myDraft.saving = true;
    myDraft.error = null;
    renderBlockSheet(myDlg);
    let step = 2;
    let turnedOffInThisSave = false;
    try {
      // Always send the version/digest the draft was opened from so polling never hides a concurrent edit.
      // Whenever there is a problem ("damaged" or "takeover"), save directly with enabled=false to clear it.
      if (myDraft.baseEnabled && dirty && !myDraft.baseProblem) {
        step = 1;
        const req1 = ++state.reqSeq;
        const turnedOff = await shared.api(PATH, {
          body: {
            enabled: false,
            block: myDraft.baseBlock,
            version: myDraft.baseVersion,
            takeover: myDraft.baseTakeover,
            departments: myDraft.baseDeptDigest,
          },
        });
        const applied1 = applyResponse("cfg", turnedOff, req1, "write");
        myDraft.baseVersion = turnedOff.version;
        myDraft.baseTakeover = turnedOff.takeover;
        myDraft.baseEnabled = false;
        myDraft.baseProblem = turnedOff.problem || "";
        turnedOffInThisSave = true;
        if (applied1) {
          drawCard();
          schedulePoll();
        }
        if (!stillMine()) {
          myDraft.saving = false;
          if (!applied1 && live() && (!state.cfg || compareCfgVersion(turnedOff, state.cfg) > 0)) void loadAll();
          return;
        }
        step = 2;
      }
      const req2 = ++state.reqSeq;
      const savedCfg = await shared.api(PATH, {
        body: {
          enabled: (dirty || Boolean(myDraft.baseProblem)) ? false : myDraft.baseEnabled,
          block: nextBlock,
          version: myDraft.baseVersion,
          takeover: myDraft.baseTakeover,
          departments: myDraft.baseDeptDigest,
        },
      });
      const applied2 = applyResponse("cfg", savedCfg, req2, "write");
      myDraft.saving = false;
      const wasMine = stillMine();
      if (wasMine) {
        shared.toast?.(tt("kb.saved", "已保存"));
        closeSheet();
      }
      if (applied2) {
        drawCard();
        schedulePoll();
      } else if (live()) {
        void loadAll();
      }
      return;
    } catch (err) {
      if (!stillMine()) {
        myDraft.saving = false;
        if (turnedOffInThisSave && live()) void loadAll();
        return;
      }
      const errCode = err?.code || err?.data?.code || "";
      if (err?.status === 409 && errCode !== "pending") {
        const merged = await mergeBlockOnConflict(myDraft);
        const needsSave = blockDirty(myDraft) || Boolean(myDraft.baseProblem);
        if (!merged.cfgRead) {
          myDraft.error = () => tt("kb.groupErrorConflictUnknown", "名单刚在别处改过，当前开关状态未知（暂时读不到最新设置）。已保留你的编辑，稍后重试");
        } else if (merged.enabled) {
          myDraft.error = () => needsSave
            ? tt("kb.groupErrorMergedStillOn", "名单刚在别处改过，搜索当前仍开着。已合并你的增删，核对后再点保存")
            : tt("kb.groupErrorMergedSyncedStillOn", "名单刚在别处改过，搜索当前仍开着。改动与最新名单一致，已同步，无需再保存");
        } else {
          myDraft.error = () => needsSave
            ? tt("kb.groupErrorMergedNowOff", "名单刚在别处改过，搜索当前已关闭。已合并你的增删，核对后再点保存")
            : tt("kb.groupErrorMergedSyncedNowOff", "名单刚在别处改过，搜索当前已关闭。改动与最新名单一致，已同步，无需再保存");
        }
      } else if (step === 1) {
        // Turning off failed before step 2: search stays on with the old list (or unknown while offline); never show it as off.
        myDraft.error = () => isOfflineError(err)
          ? tt("kb.groupErrorTurnOffOffline", "网络已断开，搜索仍开着且沿用旧名单（状态待恢复连接后核实）；已保留你的编辑")
          : tt("kb.groupErrorTurnOffFailed", "没关掉搜索也没保存，搜索仍开着且沿用旧名单；已保留你的编辑，稍后再试");
      } else if (turnedOffInThisSave) {
        myDraft.error = () => isOfflineError(err)
          ? tt("kb.groupErrorSaveAfterOffOffline", "网络已断开，搜索已先关闭，新名单未保存；已保留你的编辑，恢复连接后再保存")
          : tt("kb.groupErrorSaveAfterOff", "搜索已先关闭，但新名单未保存：{reason}", { reason: failureText(err, nextBlock, saveFailed()) });
        if (live()) void loadAll();
      } else {
        myDraft.error = () => failureText(err, nextBlock, saveFailed());
        if (err?.status === 409) {
          await mergeBlockOnConflict(myDraft);
        }
      }
    }
    myDraft.saving = false;
    drawCard();
    schedulePoll();
    if (stillMine()) renderBlockSheet(myDlg);
  }

  // === Inspect ("查原因") Sheet ===
  function kindLabel(kind) {
    if (kind === "project") return tt("kb.kindProject", "项目");
    if (kind === "topic") return tt("kb.kindTopic", "主题");
    if (kind === "doc") return tt("kb.kindDoc", "文档");
    return "";
  }

  function whyHitsHTML() {
    const whyState = sheetState.whyState;
    if (whyState.error) {
      return `<div class="kb-grp-alert is-err" role="alert"><div class="kb-grp-alert-main">${ico("triangle-alert")}<span class="kb-grp-alert-text">${esc(whyState.error())}</span></div></div>`;
    }
    if (whyState.loading) {
      return `<div class="kb-grp-list-empty">${esc(tt("kb.groupInspectLoading", "查询中…"))}</div>`;
    }
    if (!whyState.items.length) {
      return `<div class="kb-grp-list-empty">${esc(tt("kb.groupInspectEmpty", "没有匹配条目"))}</div>`;
    }
    return `<div class="kb-grp-hits">${whyState.items.map((it) => {
      const pillCls = it.status === "allowed" ? "ok" : it.status === "pending" ? "info" : "off";
      const pillTxt = it.status === "allowed"
        ? tt("kb.groupStatAllowed", "可给")
        : it.status === "pending"
          ? tt("kb.groupStatPending", "待判")
          : tt("kb.groupStatBlocked", "已挡");
      const reason = it.status === "allowed"
        ? tt("kb.groupInspectPassed", "规则与模型均放行")
        : it.status === "pending"
          ? tt("kb.groupInspectPendingReason", "待判断（检查完才会给）")
          : it.reason;
      const meta = [kindLabel(it.kind), it.source, reason].filter(Boolean).join(" · ");
      return `<div class="kb-grp-hit-row${it.status === "blocked" ? " is-blocked" : ""}">
        <div class="kb-grp-hit-body">
          <div class="kb-grp-hit-top">
            <span class="pill ${pillCls}">${esc(pillTxt)}</span>
            <span class="kb-grp-hit-title" title="${esc(it.title)}">${esc(it.title)}</span>
          </div>
          <span class="kb-grp-hit-reason" title="${esc(meta)}">${esc(meta)}</span>
        </div>
      </div>`;
    }).join("")}</div>`;
  }

  function whyTotalText() {
    const whyState = sheetState.whyState;
    if (!whyState || whyState.pending === null) {
      return tt("kb.groupInspectNotCounted", "待判：未统计");
    }
    if (whyState.allowed !== null && whyState.blocked !== null) {
      return tt("kb.groupInspectTotal", "可给 {a} · 已挡 {b} · 待判 {p}", {
        a: fmtNum(whyState.allowed), b: fmtNum(whyState.blocked), p: fmtNum(whyState.pending),
      });
    }
    return tt("kb.groupCheckingPendingOnly", "待判 {n}", { n: fmtNum(whyState.pending) });
  }

  function renderWhySheet(dlg) {
    const whyState = sheetState.whyState;
    dlg.innerHTML = `<div class="sheet-handle"></div>
      <div class="sheet-head">
        <h3>${esc(tt("kb.groupInspect", "查原因"))}</h3>
        <button type="button" class="icon-btn" data-kb-grp-act="close" aria-label="${esc(tt("kb.close", "关闭"))}">${ico("x")}</button>
      </div>
      <div class="sheet-body">
        <div class="input-group">
          ${ico("search")}
          <input type="search" id="kb-grp-why-search" value="${esc(whyState.query)}" placeholder="${esc(tt("kb.groupInspectSearchPh", "输入标题查为什么没给…"))}" aria-label="${esc(tt("kb.groupInspectSearchPh", "输入标题查为什么没给…"))}">
        </div>
        <div id="kb-grp-why-results">${whyHitsHTML()}</div>
      </div>
      <div class="sheet-foot">
        <div class="kb-grp-foot-row">
          <span class="kb-grp-foot-status" id="kb-grp-why-total">${esc(whyTotalText())}</span>
          <div class="kb-grp-foot-btns">
            <button type="button" class="btn small" data-kb-grp-act="close">${esc(tt("kb.close", "关闭"))}</button>
          </div>
        </div>
      </div>`;
    const search = dlg.querySelector("#kb-grp-why-search");
    search?.addEventListener("input", () => {
      whyState.query = search.value;
      clearTimeout(whyState.timer);
      whyState.timer = setTimeout(() => void runInspect(whyState.query), 200);
    });
    for (const btn of dlg.querySelectorAll('[data-kb-grp-act="close"]')) {
      btn.addEventListener("click", () => closeSheet());
    }
  }

  async function runInspect(query) {
    const whyState = sheetState.whyState;
    if (!whyState || sheetState.kind !== "why") return;
    const seq = ++whyState.seq;
    whyState.loading = true;
    whyState.error = null;
    const updateResults = () => {
      if (!activeSheet || sheetState.kind !== "why") return;
      const box = activeSheet.querySelector("#kb-grp-why-results");
      if (box) box.innerHTML = whyHitsHTML();
      const tot = activeSheet.querySelector("#kb-grp-why-total");
      if (tot) tot.textContent = whyTotalText();
    };
    updateResults();
    try {
      const qs = query.trim() ? `?q=${encodeURIComponent(query.trim())}` : "";
      const res = await shared.api(INSPECT_PATH + qs);
      if (sheetState.whyState !== whyState || seq !== whyState.seq) return;
      whyState.items = Array.isArray(res?.items) ? res.items : [];
      whyState.allowed = nonNegInt(res?.allowed);
      whyState.blocked = nonNegInt(res?.blocked);
      whyState.pending = nonNegInt(res?.pending);
    } catch (err) {
      if (sheetState.whyState !== whyState || seq !== whyState.seq) return;
      whyState.error = () => isOfflineError(err)
        ? tt("kb.groupInspectOffline", "网络已断开，暂无法查询")
        : tt("kb.groupInspectFailed", "查不到条目状态，稍后再试");
    }
    whyState.loading = false;
    updateResults();
  }

  function renderSheet(dlg) {
    if (sheetState.kind === "depts" && sheetState.deptDraft) renderDeptsSheet(dlg);
    else if (sheetState.kind === "block" && sheetState.blockDraft) renderBlockSheet(dlg);
    else if (sheetState.kind === "why" && sheetState.whyState) renderWhySheet(dlg);
  }

  async function loadAll() {
    const mount = activeMount;
    if (!mount) return;
    const req = ++state.reqSeq;
    state.cfgLoadErr = state.deptLoadErr = state.cardErr = null;
    drawCard();
    await Promise.all([
      shared.api(PATH)
        .then((fresh) => { applyResponse("cfg", fresh, req, "get"); })
        .catch(() => {
          if (req >= state.entryReq && req >= state.cfgWriteReq && req >= state.cfgReq) {
            state.cfgLoadErr = loadFailed;
          }
        }),
      shared.api(DEPARTMENTS)
        .then((fresh) => { applyResponse("dept", fresh, req, "get"); })
        .catch(() => {
          if (req >= state.entryReq && req >= state.deptWriteReq && req >= state.deptReq) {
            state.deptLoadErr = loadFailed;
          }
        }),
    ]);
    if (activeMount !== mount || !live() || req < state.entryReq) return;
    drawCard();
    schedulePoll();
  }

  async function hydrateKBGroupCard(root) {
    if (!root) return;
    activeMount?.pollCtrl.stop();
    const pollCtrl = { active: true, timer: 0, stop() { this.active = false; clearTimeout(this.timer); } };
    activeMount = { root, pollCtrl };

    // If a sheet was already open when the page re-mounted (e.g. language switch),
    // re-render it in the active language without touching its draft.
    if (activeSheet && sheetState.kind) {
      renderSheet(activeSheet);
    }

    await loadAll();
  }
});
