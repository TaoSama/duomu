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
  const fmtNum = (n) => Number(n).toLocaleString();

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

  function diffCount(before, after) {
    const sb = new Set(before);
    const sa = new Set(after);
    let n = 0;
    for (const v of sa) if (!sb.has(v)) n++;
    for (const v of sb) if (!sa.has(v)) n++;
    return n;
  }

  const problems = new Map([
    ["damaged", ["kb.groupProblemDamaged", "名单有误，现在搜什么都不给。改好后保存"]],
    ["takeover", ["kb.groupProblemTakeover", "主备切换过，两份名单都可能不是最新的，现在搜什么都不给。核对后保存名单"]],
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

  let activePoll = null;
  let activeSheet = null;
  let relabel = () => {};

  function stopKBGroupPoll() {
    activePoll?.stop();
    activePoll = null;
    if (activeSheet?.open) {
      try { activeSheet.close(); } catch {}
    }
    activeSheet?.remove?.();
    activeSheet = null;
  }

  globalThis.DuomuI18n?.onChange?.(() => relabel());

  async function hydrateKBGroupCard(root) {
    if (!root) return;
    stopKBGroupPoll();

    const pollCtrl = { active: true, timer: 0, stop() { this.active = false; clearTimeout(this.timer); } };
    activePoll = pollCtrl;
    const live = () => pollCtrl.active && root.isConnected;

    let cfg = null;
    let deptView = null;
    let cfgLoadErr = null;
    let deptLoadErr = null;
    let cardErr = null;
    let busy = false;

    // Open sheet state (kept intact across language switches & save errors)
    let sheetKind = null; // null | "depts" | "block" | "why"
    let deptDraft = null; // { items: string[], filter: string, pasteOpen: boolean, pasteDraft: string, limit: number, saving: boolean, error: fn|null }
    let blockDraft = null; // { mentions: string[], names: string[], tab: "mentions"|"names", filter: string, pasteOpen: boolean, pasteDraft: string, limit: number, saving: boolean, error: fn|null }
    let whyState = null; // { query: string, loading: boolean, items: [], allowed: 0, blocked: 0, pending: 0, error: fn|null, seq: number, timer: 0 }

    const savedMentions = () => (cfg?.block || []).filter((b) => Boolean(b.mention)).map((b) => b.text);
    const savedNames = () => (cfg?.block || []).filter((b) => !b.mention).map((b) => b.text);
    const savedDepts = () => Array.isArray(deptView?.departments) ? deptView.departments : [];
    const nonNegInt = (v) => (typeof v === "number" && Number.isFinite(v) && v >= 0 ? Math.trunc(v) : null);
    const pendingCount = () => nonNegInt(cfg?.pending);
    const allowedCount = () => nonNegInt(cfg?.allowed);
    const blockedCount = () => nonNegInt(cfg?.blocked);
    const hasBlockList = () => Boolean(cfg?.block?.length);
    const isUncounted = () => hasBlockList() && pendingCount() === null;
    const isChecking = () => hasBlockList() && (pendingCount() === null || pendingCount() > 0);
    const pendingIsRealZero = () => hasBlockList() && pendingCount() === 0;

    function schedulePoll() {
      clearTimeout(pollCtrl.timer);
      if (!live() || !isChecking()) return;
      pollCtrl.timer = setTimeout(async () => {
        if (!live() || !isChecking()) return;
        try {
          const fresh = await shared.api(PATH);
          if (!live()) return;
          cfg = fresh;
          drawCard();
        } catch {
          // Keep last known counts; retry next tick while checking.
        }
        schedulePoll();
      }, POLL_MS);
    }

    function statusPillHTML() {
      const hasProblem = Boolean(cfg?.problem) || deptView?.problem === "damaged" || (cfg?.enabled && deptView?.problem === "none");
      if (hasProblem) return `<span class="pill attn">${esc(tt("kb.groupStatusReview", "需核对"))}</span>`;
      if (deptView?.proposed) return `<span class="pill attn">${esc(tt("kb.groupStatusProposed", "有新名单"))}</span>`;
      if (isUncounted()) return `<span class="pill info busy">${esc(tt("kb.groupStatusCounting", "统计中"))}</span>`;
      if (isChecking()) return `<span class="pill info busy">${esc(tt("kb.groupStatusChecking", "重判中"))}</span>`;
      if (cfg?.enabled) return `<span class="pill ok">${esc(tt("kb.groupStatusOn", "已开启"))}</span>`;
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
      if (cardErr) parts.push(cardErr());
      if (cfgLoadErr) parts.push(cfgLoadErr());
      if (cfg?.problem && problems.has(cfg.problem)) parts.push(say(problems.get(cfg.problem)));
      if (deptLoadErr) parts.push(tt("kb.groupDepartmentsUnread", "部门名单没读到，现在不能保存，稍后再打开看看"));
      else if (deptView?.problem && departmentProblems.has(deptView.problem) && (cfg?.enabled || deptView.problem === "damaged")) {
        parts.push(say(departmentProblems.get(deptView.problem)));
      }
      if (parts.length) {
        const isErr = Boolean(cardErr || cfgLoadErr || deptLoadErr || cfg?.problem === "damaged" || deptView?.problem === "damaged");
        const retryBtn = (cfgLoadErr || deptLoadErr)
          ? `<button type="button" class="btn small" data-kb-grp-act="reload">${esc(tt("kb.retry", "重试"))}</button>`
          : cfg?.problem
            ? `<button type="button" class="btn small" data-kb-grp-open="block">${esc(tt("kb.groupDepartmentsReview", "去核对"))}</button>`
            : "";
        return `<div class="kb-grp-alert${isErr ? " is-err" : ""}" role="alert">
          <div class="kb-grp-alert-main">${ico("triangle-alert")}<span class="kb-grp-alert-text">${esc(parts.join(tt("kb.groupAnd", "。")))}</span></div>
          ${retryBtn}
        </div>`;
      }
      if (deptView?.proposed) {
        const p = deptView.proposed;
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
      if (!live()) return;
      const title = tt("kb.groupTitle", "同事搜知识库");
      const deptCount = deptView ? (deptView.count ?? savedDepts().length) : 0;
      const deptAttn = Boolean(deptView?.problem === "damaged" || deptView?.proposed || (cfg?.enabled && deptView?.problem === "none"));
      const mCount = savedMentions().length;
      const eCount = savedNames().length;
      const unseen = !deptView;
      // Keep the switch unavailable to turn on until pending is a real 0.
      // When already on, turning it off stays available as an immediate stop.
      const toggleDisabled = busy || !cfg || unseen || Boolean(cfg.problem) || (!cfg.enabled && !pendingIsRealZero());

      root.innerHTML = `<div class="kb-grp-head set-row-field">
          <div class="kb-grp-head-left">
            <h4>${ico("users")}${esc(title)}</h4>
            ${statusPillHTML()}
          </div>
          <div class="kb-grp-head-ctrl">
            <span class="kb-grp-switch-lab">${esc(tt("kb.groupEnabled", "允许搜索"))}</span>
            <button type="button" id="kb-group-enabled" class="switch" role="switch"
              aria-checked="${cfg?.enabled === true}"${toggleDisabled ? " disabled" : ""}
              aria-label="${esc(title)}"></button>
          </div>
        </div>
        ${progressHTML()}
        ${cardAlertHTML()}
        <div class="kb-grp-nav-list">
          <button type="button" class="kb-grp-nav-row${deptAttn ? " is-attn" : ""}" id="kb-group-open-depts" data-kb-grp-open="depts"${deptView ? "" : " disabled"}>
            <span class="kb-grp-nav-l">
              <span class="kb-grp-nav-title">${esc(tt("kb.groupDepartments", "可提问部门"))}</span>
              <span class="kb-grp-nav-sub">${esc(deptView ? deptPreview() : tt("kb.groupDepartmentsLoading", "正在读部门名单，读到后才能保存"))}</span>
            </span>
            <span class="kb-grp-nav-r${deptAttn ? " is-attn" : ""}">
              <span>${esc(deptCount > 0 ? tt("kb.groupDepartmentsCount", "{n} 个", { n: deptCount }) : tt("kb.groupDepartmentsCountEmpty", "未设置"))}</span>
              ${ico("chevron-right")}
            </span>
          </button>
          <button type="button" class="kb-grp-nav-row${cfg?.problem ? " is-attn" : ""}" id="kb-group-open-block" data-kb-grp-open="block"${cfg ? "" : " disabled"}>
            <span class="kb-grp-nav-l">
              <span class="kb-grp-nav-title">${esc(tt("kb.groupBlockTitle", "不给的内容"))}</span>
              <span class="kb-grp-nav-sub">${esc(cfg ? blockPreview() : "")}</span>
            </span>
            <span class="kb-grp-nav-r${cfg?.problem ? " is-attn" : ""}">
              <span>${esc(tt("kb.groupBlockCount", "提到 {m} · 按名 {e}", { m: mCount, e: eCount }))}</span>
              ${ico("chevron-right")}
            </span>
          </button>
        </div>
        ${statsHTML()}`;

      root.querySelector("#kb-group-enabled")?.addEventListener("click", () => void toggleEnabled());
      root.querySelector('[data-kb-grp-act="reload"]')?.addEventListener("click", () => void loadAll());
      for (const btn of root.querySelectorAll("[data-kb-grp-open]")) {
        btn.addEventListener("click", () => openSheet(btn.dataset.kbGrpOpen));
      }
    }

    async function toggleEnabled() {
      if (busy || !cfg || !deptView || cfg.problem) return;
      if (!cfg.enabled && !pendingIsRealZero()) return;
      busy = true;
      cardErr = null;
      drawCard();
      const next = { enabled: !cfg.enabled, block: cfg.block };
      try {
        cfg = await shared.api(PATH, {
          body: { ...next, version: cfg.version, takeover: cfg.takeover, departments: deptView.digest ?? "" },
        });
        shared.toast?.(tt("kb.saved", "已保存"));
      } catch (err) {
        cardErr = () => failureText(err, next.block, saveFailed());
        if (err?.status === 409) {
          await Promise.all([
            shared.api(PATH).then((fresh) => { cfg = fresh; }).catch(() => {}),
            shared.api(DEPARTMENTS).then((fresh) => { deptView = fresh; }).catch(() => {}),
          ]);
        }
      }
      busy = false;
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
        if (whyState) clearTimeout(whyState.timer);
        sheetKind = null;
        if (activeSheet === dlg) activeSheet = null;
        dlg.remove();
      });
      document.body.append(dlg);
      activeSheet = dlg;
      return dlg;
    }

    function closeSheet() {
      if (whyState) clearTimeout(whyState.timer);
      const dlg = activeSheet;
      sheetKind = null;
      if (!dlg) return;
      shared.resetSheetEdits?.(dlg);
      if (dlg.open && typeof dlg.close === "function") dlg.close();
      else dlg.remove();
    }

    function openSheet(kind) {
      if (kind === "depts" && !deptView) return;
      if ((kind === "block" || kind === "why") && !cfg) return;
      sheetKind = kind;
      if (kind === "depts") {
        const items = [...savedDepts()];
        deptDraft = {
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
        blockDraft = {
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
        whyState = { query: "", loading: true, items: [], allowed: allowedCount(), blocked: blockedCount(), pending: pendingCount(), error: null, seq: 0, timer: 0 };
      }
      const dlg = ensureDialog();
      renderSheet(dlg);
      if (!dlg.open && typeof dlg.showModal === "function") dlg.showModal();
      if (kind === "why") void runInspect("");
    }

    // === Departments Sheet ===
    function deptListInnerHTML() {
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
              <button type="button" class="icon-btn kb-grp-rm" data-kb-grp-rm-dept="${it.idx}" aria-label="${esc(tt("kb.remove", "移除"))}">${ico("x")}</button>
            </span>
          </div>`).join("")
        : `<div class="kb-grp-list-empty">${esc(q ? tt("kb.groupFilterEmpty", "没有匹配项") : tt("kb.groupListEmpty", "暂无条目"))}</div>`;
      return `<div class="kb-grp-list-scroll${deptDraft.pasteOpen ? " has-paste" : ""}">${rows}</div>
        <div class="kb-grp-list-foot">
          <span>${esc(tt("kb.groupShowing", "显示 {shown} / {total}", { shown: shown.length, total: filtered.length }))}</span>
          ${more > 0 ? `<button type="button" class="btn ghost small" data-kb-grp-act="dept-more">${esc(tt("kb.groupShowMore", "再显示 {n} 条", { n: Math.min(LIST_PAGE, more) }))}</button>` : ""}
        </div>`;
    }

    function proposalBannerHTML() {
      const p = deptView?.proposed;
      if (!p) return "";
      const day = (when) => new Date(when).toLocaleDateString("sv-SE");
      const nameList = (title, list) => list?.length
        ? `<details class="kb-grp-changes"><summary>${esc(title)}</summary><ul>${list.map((name) => `<li>${esc(name)}</li>`).join("")}</ul></details>`
        : "";
      return `<div class="kb-grp-proposal">
        <div>${esc(tt("kb.groupDepartmentsProposed", "有一份新名单等你确认：共 {count} 个部门，{day} 提交。确认后替换现在的。", { count: p.count, day: day(p.at) }))}</div>
        ${nameList(tt("kb.groupDepartmentsAdded", "新增 {n} 个", { n: p.added?.length ?? 0 }), p.added)}
        ${nameList(tt("kb.groupDepartmentsRemoved", "去掉 {n} 个", { n: p.removed?.length ?? 0 }), p.removed)}
        <div><button type="button" class="btn small primary" id="kb-group-departments-confirm"${deptDraft.saving ? " disabled" : ""}>${esc(tt("kb.groupDepartmentsConfirm", "确认新名单"))}</button></div>
      </div>`;
    }

    function deptDirty() {
      return !sameDepts(deptDraft.items, savedDepts());
    }

    function renderDeptsSheet(dlg) {
      const dirty = deptDirty();
      const changes = diffCount(normDepts(savedDepts()), normDepts(deptDraft.items));
      const pasteLines = splitLines(deptDraft.pasteDraft);
      const canSave = !deptDraft.saving && (dirty || Boolean(deptView?.problem)) && normDepts(deptDraft.items).length > 0;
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
              <input type="search" id="kb-grp-dept-search" value="${esc(deptDraft.filter)}" placeholder="${esc(tt("kb.groupSearchDeptPh", "搜索部门名…"))}" aria-label="${esc(tt("kb.groupSearchDeptPh", "搜索部门名…"))}">
            </div>
            <div class="kb-grp-acts">
              <button type="button" class="btn small" id="kb-grp-dept-paste-toggle" data-kb-grp-act="dept-toggle-paste">${esc(deptDraft.pasteOpen ? tt("kb.groupClosePaste", "收起粘贴") : tt("kb.groupBulkPaste", "批量粘贴"))}</button>
            </div>
          </div>
          ${deptDraft.pasteOpen ? `<div class="kb-grp-paste">
            <div class="kb-grp-paste-head"><b>${esc(tt("kb.groupPasteDeptTitle", "批量粘贴部门名"))}</b></div>
            <textarea id="kb-grp-dept-paste" rows="3" spellcheck="false" placeholder="${esc(tt("kb.groupPasteDeptPh", "每行一个完整部门名…"))}">${esc(deptDraft.pasteDraft)}</textarea>
            <div class="kb-grp-paste-foot">
              <span class="tnum" id="kb-grp-paste-ready">${pasteLines.length ? esc(tt("kb.groupPasteReady", "{n} 行待加入", { n: pasteLines.length })) : ""}</span>
              <div class="kb-grp-acts">
                <button type="button" class="btn small ghost" data-kb-grp-act="dept-toggle-paste">${esc(tt("kb.groupCancel", "取消"))}</button>
                <button type="button" class="btn small primary" id="kb-grp-dept-paste-apply" data-kb-grp-act="dept-apply-paste"${pasteLines.length ? "" : " disabled"}>${esc(tt("kb.groupPasteAdd", "加入名单（{n} 行）", { n: pasteLines.length }))}</button>
              </div>
            </div>
          </div>` : ""}
          <div class="kb-grp-list-box" id="kb-grp-dept-list">${deptListInnerHTML()}</div>
        </div>
        <div class="sheet-foot">
          <span class="kb-grp-foot-status">${esc(dirty ? tt("kb.groupDirtyCount", "已改 {n} 处", { n: changes }) : tt("kb.groupSynced", "已同步"))}</span>
          <div class="kb-grp-foot-btns">
            <button type="button" class="btn small ghost" data-kb-grp-act="close">${esc(tt("kb.groupCancel", "取消"))}</button>
            <button type="button" class="btn small primary" id="kb-grp-dept-save" data-kb-grp-act="dept-save"${canSave ? "" : " disabled"}>${esc(tt("kb.groupSave", "保存名单"))}</button>
          </div>
        </div>`;
      bindDeptsSheet(dlg);
    }

    function bindDeptsSheet(dlg) {
      const search = dlg.querySelector("#kb-grp-dept-search");
      search?.addEventListener("input", () => {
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
        deptDraft.pasteDraft = paste.value;
        const n = splitLines(paste.value).length;
        const ready = dlg.querySelector("#kb-grp-paste-ready");
        const apply = dlg.querySelector("#kb-grp-dept-paste-apply");
        if (ready) ready.textContent = n ? tt("kb.groupPasteReady", "{n} 行待加入", { n }) : "";
        if (apply) {
          apply.disabled = !n;
          apply.textContent = tt("kb.groupPasteAdd", "加入名单（{n} 行）", { n });
        }
      });
      paste?.addEventListener("keydown", (ev) => {
        if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter") {
          ev.preventDefault();
          applyDeptPaste(dlg);
        }
      });
      dlg.querySelector("#kb-group-departments-confirm")?.addEventListener("click", () => void confirmProposed(dlg));
      for (const btn of dlg.querySelectorAll("[data-kb-grp-act]")) {
        btn.addEventListener("click", () => {
          const act = btn.dataset.kbGrpAct;
          if (act === "close") closeSheet();
          else if (act === "dept-toggle-paste") { deptDraft.pasteOpen = !deptDraft.pasteOpen; renderDeptsSheet(dlg); }
          else if (act === "dept-apply-paste") applyDeptPaste(dlg);
          else if (act === "dept-save") void saveDepts(dlg);
        });
      }
      bindDeptListButtons(dlg, dlg.querySelector("#kb-grp-dept-list") || dlg);
    }

    function bindDeptListButtons(dlg, scope) {
      for (const btn of scope.querySelectorAll("[data-kb-grp-rm-dept]")) {
        btn.addEventListener("click", () => {
          const idx = Number(btn.dataset.kbGrpRmDept);
          if (Number.isInteger(idx) && idx >= 0 && idx < deptDraft.items.length) {
            deptDraft.items.splice(idx, 1);
            deptDraft.error = null;
            renderDeptsSheet(dlg);
          }
        });
      }
      scope.querySelector('[data-kb-grp-act="dept-more"]')?.addEventListener("click", () => {
        deptDraft.limit += LIST_PAGE;
        const box = dlg.querySelector("#kb-grp-dept-list");
        if (box) {
          box.innerHTML = deptListInnerHTML();
          bindDeptListButtons(dlg, box);
        }
      });
    }

    function applyDeptPaste(dlg) {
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
      if (deptDraft.saving || !deptView?.proposed) return;
      deptDraft.saving = true;
      deptDraft.error = null;
      renderDeptsSheet(dlg);
      try {
        deptView = await shared.api(DEPARTMENTS, { body: { digest: deptView.proposed.digest } });
        shared.toast?.(tt("kb.saved", "已保存"));
        deptDraft.saving = false;
        drawCard();
        closeSheet();
        return;
      } catch (err) {
        deptDraft.error = () => failureText(err, null, saveFailed());
        if (err?.status === 409) {
          deptView = await shared.api(DEPARTMENTS).catch(() => deptView);
        }
      }
      deptDraft.saving = false;
      drawCard();
      if (sheetKind === "depts" && activeSheet === dlg) renderDeptsSheet(dlg);
    }

    async function saveDepts(dlg) {
      if (deptDraft.saving || !deptView) return;
      const next = normDepts(deptDraft.items);
      if (!next.length) {
        deptDraft.error = () => say(errors.get("empty_departments"));
        renderDeptsSheet(dlg);
        return;
      }
      if (!deptDirty() && !deptView.problem) return;
      deptDraft.saving = true;
      deptDraft.error = null;
      renderDeptsSheet(dlg);
      try {
        deptView = await shared.api(DEPARTMENTS, {
          body: { digest: deptView.digest ?? "", departments: next },
        });
        shared.toast?.(tt("kb.saved", "已保存"));
        deptDraft.saving = false;
        drawCard();
        closeSheet();
        return;
      } catch (err) {
        deptDraft.error = () => failureText(err, next, saveFailed());
        if (err?.status === 409) {
          // Keep user's typed draft & pasteDraft intact on top of the latest digest.
          deptView = await shared.api(DEPARTMENTS).catch(() => deptView);
        }
      }
      deptDraft.saving = false;
      drawCard();
      if (sheetKind === "depts" && activeSheet === dlg) renderDeptsSheet(dlg);
    }

    // === Withheld Content Sheet ===
    function currentBlockList() {
      return blockDraft.tab === "mentions" ? blockDraft.mentions : blockDraft.names;
    }

    function blockListInnerHTML() {
      const list = currentBlockList();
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
                <button type="button" class="icon-btn kb-grp-rm" data-kb-grp-rm-block="${it.idx}" aria-label="${esc(tt("kb.remove", "移除"))}">${ico("x")}</button>
              </span>
            </div>`;
          }).join("")
        : `<div class="kb-grp-list-empty">${esc(q ? tt("kb.groupFilterEmpty", "没有匹配项") : tt("kb.groupListEmpty", "暂无条目"))}</div>`;
      return `<div class="kb-grp-list-scroll${blockDraft.pasteOpen ? " has-paste" : ""}">${rows}</div>
        <div class="kb-grp-list-foot">
          <span>${esc(tt("kb.groupShowing", "显示 {shown} / {total}", { shown: shown.length, total: filtered.length }))}</span>
          ${more > 0 ? `<button type="button" class="btn ghost small" data-kb-grp-act="block-more">${esc(tt("kb.groupShowMore", "再显示 {n} 条", { n: Math.min(LIST_PAGE, more) }))}</button>` : ""}
        </div>`;
    }

    function blockDraftItems() {
      return normBlock(blockDraft.mentions, blockDraft.names);
    }

    function blockDirty() {
      return !sameBlock(blockDraftItems(), cfg?.block || []);
    }

    function blockDiffCount() {
      const toKeys = (arr) => arr.map((x) => (x.mention ? "m:" : "n:") + x.text);
      return diffCount(toKeys(cfg?.block || []), toKeys(blockDraftItems()));
    }

    function renderBlockSheet(dlg) {
      const dirty = blockDirty();
      const changes = blockDiffCount();
      const pasteLines = splitLines(blockDraft.pasteDraft);
      const unseenDept = !deptView;
      const canSave = !blockDraft.saving && !unseenDept && (dirty || Boolean(cfg?.problem));
      const statusTxt = dirty
        ? tt("kb.groupDirtyCount", "已改 {n} 处", { n: changes })
        : cfg?.version
          ? tt("kb.groupSyncedVersion", "已同步 · v{v}", { v: cfg.version })
          : tt("kb.groupSynced", "已同步");
      dlg.innerHTML = `<div class="sheet-handle"></div>
        <div class="sheet-head">
          <h3>${esc(tt("kb.groupBlockTitle", "不给的内容"))}</h3>
          <button type="button" class="icon-btn" data-kb-grp-act="close" aria-label="${esc(tt("kb.close", "关闭"))}">${ico("x")}</button>
        </div>
        <div class="sheet-body">
          ${blockDraft.error ? `<div class="kb-grp-alert is-err" role="alert"><div class="kb-grp-alert-main">${ico("triangle-alert")}<span class="kb-grp-alert-text">${esc(blockDraft.error())}</span></div></div>` : ""}
          <div class="seg" role="tablist">
            <button type="button" role="tab" aria-selected="${blockDraft.tab === "mentions"}" class="${blockDraft.tab === "mentions" ? "on" : ""}" data-kb-grp-tab="mentions">${esc(tt("kb.groupMentions", "提到就挡"))} (${blockDraft.mentions.length})</button>
            <button type="button" role="tab" aria-selected="${blockDraft.tab === "names"}" class="${blockDraft.tab === "names" ? "on" : ""}" data-kb-grp-tab="names">${esc(tt("kb.groupNames", "只挡此名"))} (${blockDraft.names.length})</button>
          </div>
          <div class="kb-grp-toolbar">
            <div class="input-group">
              ${ico("search")}
              <input type="search" id="kb-grp-block-search" value="${esc(blockDraft.filter)}" placeholder="${esc(tt("kb.groupSearchBlockPh", "搜索关键词或名字…"))}" aria-label="${esc(tt("kb.groupSearchBlockPh", "搜索关键词或名字…"))}">
            </div>
            <div class="kb-grp-acts">
              <button type="button" class="btn small" id="kb-grp-block-paste-toggle" data-kb-grp-act="block-toggle-paste">${esc(blockDraft.pasteOpen ? tt("kb.groupClosePaste", "收起粘贴") : tt("kb.groupBulkPaste", "批量粘贴"))}</button>
            </div>
          </div>
          ${blockDraft.pasteOpen ? `<div class="kb-grp-paste">
            <div class="kb-grp-paste-head">
              <b>${esc(tt("kb.groupPasteBlockTitle", "批量粘贴屏蔽项"))}</b>
              <span class="kb-grp-paste-hint">${esc(tt("kb.groupPasteFormatHint", "每行一条；群 ID 或飞书文档链接放行首"))}</span>
            </div>
            <textarea id="kb-grp-block-paste" rows="3" spellcheck="false" placeholder="${esc(tt("kb.groupPasteBlockPh", "每行一条；群 ID 或飞书文档链接放行首"))}">${esc(blockDraft.pasteDraft)}</textarea>
            <div class="kb-grp-paste-foot">
              <span class="tnum" id="kb-grp-paste-ready">${pasteLines.length ? esc(tt("kb.groupPasteReady", "{n} 行待加入", { n: pasteLines.length })) : ""}</span>
              <div class="kb-grp-acts">
                <button type="button" class="btn small ghost" data-kb-grp-act="block-toggle-paste">${esc(tt("kb.groupCancel", "取消"))}</button>
                <button type="button" class="btn small primary" id="kb-grp-block-paste-apply" data-kb-grp-act="block-apply-paste"${pasteLines.length ? "" : " disabled"}>${esc(tt("kb.groupPasteAdd", "加入名单（{n} 行）", { n: pasteLines.length }))}</button>
              </div>
            </div>
          </div>` : ""}
          <div class="kb-grp-list-box" id="kb-grp-block-list">${blockListInnerHTML()}</div>
          <p class="kb-grp-recheck-note" id="kb-grp-recheck-note">${esc(cfg?.enabled
            ? tt("kb.groupRecheckTurnsOffNote", "保存改动会先关闭搜索，并用付费小模型重判全库，判完前保持关闭。")
            : tt("kb.groupRecheckPaidNote", "保存改动会调用付费小模型重判全库。"))}</p>
        </div>
        <div class="sheet-foot">
          <span class="kb-grp-foot-status">${esc(statusTxt)}</span>
          <div class="kb-grp-foot-btns">
            <button type="button" class="btn small ghost" data-kb-grp-act="close">${esc(tt("kb.groupCancel", "取消"))}</button>
            <button type="button" class="btn small primary" id="kb-grp-block-save" data-kb-grp-act="block-save"${canSave ? "" : " disabled"}>${esc(tt("kb.groupSaveRecheck", "保存并重判"))}</button>
          </div>
        </div>`;
      bindBlockSheet(dlg);
    }

    function bindBlockSheet(dlg) {
      for (const tab of dlg.querySelectorAll("[data-kb-grp-tab]")) {
        tab.addEventListener("click", () => {
          blockDraft.tab = tab.dataset.kbGrpTab;
          blockDraft.limit = LIST_PAGE;
          renderBlockSheet(dlg);
        });
      }
      const search = dlg.querySelector("#kb-grp-block-search");
      search?.addEventListener("input", () => {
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
        if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter") {
          ev.preventDefault();
          applyBlockPaste(dlg);
        }
      });
      for (const btn of dlg.querySelectorAll("[data-kb-grp-act]")) {
        btn.addEventListener("click", () => {
          const act = btn.dataset.kbGrpAct;
          if (act === "close") closeSheet();
          else if (act === "block-toggle-paste") { blockDraft.pasteOpen = !blockDraft.pasteOpen; renderBlockSheet(dlg); }
          else if (act === "block-apply-paste") applyBlockPaste(dlg);
          else if (act === "block-save") void saveBlock(dlg);
        });
      }
      bindBlockListButtons(dlg, dlg.querySelector("#kb-grp-block-list") || dlg);
    }

    function bindBlockListButtons(dlg, scope) {
      for (const btn of scope.querySelectorAll("[data-kb-grp-rm-block]")) {
        btn.addEventListener("click", () => {
          const list = currentBlockList();
          const idx = Number(btn.dataset.kbGrpRmBlock);
          if (Number.isInteger(idx) && idx >= 0 && idx < list.length) {
            list.splice(idx, 1);
            blockDraft.error = null;
            renderBlockSheet(dlg);
          }
        });
      }
      scope.querySelector('[data-kb-grp-act="block-more"]')?.addEventListener("click", () => {
        blockDraft.limit += LIST_PAGE;
        const box = dlg.querySelector("#kb-grp-block-list");
        if (box) {
          box.innerHTML = blockListInnerHTML();
          bindBlockListButtons(dlg, box);
        }
      });
    }

    function applyBlockPaste(dlg) {
      const added = splitLines(blockDraft.pasteDraft);
      if (!added.length) return;
      const list = currentBlockList();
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

    async function saveBlock(dlg) {
      if (blockDraft.saving || !cfg || !deptView) return;
      const dirty = blockDirty();
      if (!dirty && !cfg.problem) return;
      const nextBlock = blockDraftItems();
      blockDraft.saving = true;
      blockDraft.error = null;
      renderBlockSheet(dlg);
      try {
        // Server refuses changing the withheld list while search is on:
        // turn off first, then save the new list; stay off if the second step fails and never re-enable automatically.
        if (cfg.enabled && dirty && cfg.problem !== "damaged") {
          cfg = await shared.api(PATH, {
            body: {
              enabled: false,
              block: cfg.block,
              version: cfg.version,
              takeover: cfg.takeover,
              departments: deptView.digest ?? "",
            },
          });
          drawCard();
        }
        cfg = await shared.api(PATH, {
          body: {
            enabled: dirty ? false : cfg.enabled,
            block: nextBlock,
            version: cfg.version,
            takeover: cfg.takeover,
            departments: deptView.digest ?? "",
          },
        });
        shared.toast?.(tt("kb.saved", "已保存"));
        blockDraft.saving = false;
        drawCard();
        schedulePoll();
        closeSheet();
        return;
      } catch (err) {
        blockDraft.error = () => failureText(err, nextBlock, saveFailed());
        if (err?.status === 409) {
          // Refresh latest server versions while keeping all user edits intact.
          await Promise.all([
            shared.api(PATH).then((fresh) => { cfg = fresh; }).catch(() => {}),
            shared.api(DEPARTMENTS).then((fresh) => { deptView = fresh; }).catch(() => {}),
          ]);
        }
      }
      blockDraft.saving = false;
      drawCard();
      if (sheetKind === "block" && activeSheet === dlg) renderBlockSheet(dlg);
    }

    // === Inspect ("查原因") Sheet ===
    function kindLabel(kind) {
      if (kind === "project") return tt("kb.kindProject", "项目");
      if (kind === "topic") return tt("kb.kindTopic", "主题");
      if (kind === "doc") return tt("kb.kindDoc", "文档");
      return "";
    }

    function whyHitsHTML() {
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
          <span class="kb-grp-foot-status" id="kb-grp-why-total">${esc(whyTotalText())}</span>
          <div class="kb-grp-foot-btns">
            <button type="button" class="btn small" data-kb-grp-act="close">${esc(tt("kb.close", "关闭"))}</button>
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
      if (!whyState || sheetKind !== "why") return;
      const seq = ++whyState.seq;
      whyState.loading = true;
      whyState.error = null;
      const updateResults = () => {
        if (!activeSheet || sheetKind !== "why") return;
        const box = activeSheet.querySelector("#kb-grp-why-results");
        if (box) box.innerHTML = whyHitsHTML();
        const tot = activeSheet.querySelector("#kb-grp-why-total");
        if (tot) tot.textContent = whyTotalText();
      };
      updateResults();
      try {
        const qs = query.trim() ? `?q=${encodeURIComponent(query.trim())}` : "";
        const res = await shared.api(INSPECT_PATH + qs);
        if (!whyState || seq !== whyState.seq) return;
        whyState.items = Array.isArray(res?.items) ? res.items : [];
        whyState.allowed = nonNegInt(res?.allowed);
        whyState.blocked = nonNegInt(res?.blocked);
        whyState.pending = nonNegInt(res?.pending);
      } catch (err) {
        if (!whyState || seq !== whyState.seq) return;
        whyState.error = () => isOfflineError(err)
          ? tt("kb.groupInspectOffline", "网络已断开，暂无法查询")
          : tt("kb.groupInspectFailed", "查不到条目状态，稍后再试");
      }
      whyState.loading = false;
      updateResults();
    }

    function renderSheet(dlg) {
      if (sheetKind === "depts") renderDeptsSheet(dlg);
      else if (sheetKind === "block") renderBlockSheet(dlg);
      else if (sheetKind === "why") renderWhySheet(dlg);
    }

    async function loadAll() {
      cfgLoadErr = deptLoadErr = cardErr = null;
      drawCard();
      await Promise.all([
        shared.api(PATH).then((fresh) => { cfg = fresh; }).catch(() => { cfgLoadErr = loadFailed; }),
        shared.api(DEPARTMENTS).then((fresh) => { deptView = fresh; }).catch(() => { deptLoadErr = loadFailed; }),
      ]);
      if (!live()) return;
      drawCard();
      schedulePoll();
    }

    relabel = () => {
      if (!live()) return;
      drawCard();
      if (activeSheet && sheetKind) renderSheet(activeSheet);
    };

    await loadAll();
  }
});
