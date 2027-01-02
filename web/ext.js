// Extensions (extensions/README.md): the Integrations page cards, detail pages,
// marketplaces, and shared helpers. Inbox rendering lives in ext-inbox.js.
(() => {
  const tx = (key, vars, zh) => globalThis.DuomuI18n?.t(key, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh);
  const locManifest = (m) => globalThis.DuomuI18n?.localizeExtManifest ? globalThis.DuomuI18n.localizeExtManifest(m) : m;
  const extLabel = (id, fb) => globalThis.DuomuI18n?.localizeExtLabel ? globalThis.DuomuI18n.localizeExtLabel(id, fb) : (fb || id || "");
  let esc = (s) => String(s ?? "");
  let hhmm, calendarDate, fullTime;
  let md = (s) => esc(s);
  let workerHref = () => "";
  let ago = defaultAgo;

  const { svg: ico, title: cardTitle } = window.duomuIcons;
  const symTile = (name) => `<span class="ext-icon sym" aria-hidden="true">${ico(name)}</span>`;

  function init(h) {
    ({ esc, hhmm, calendarDate, fullTime, md, workerHref } = h);
    if (typeof h.ago === "function") ago = h.ago;
  }

  function defaultAgo(t) {
    const ms = typeof t === "number" ? t : Date.parse(t);
    if (!Number.isFinite(ms) || ms <= 0) return "";
    const s = (Date.now() - ms) / 1000;
    if (s < 90) return tx("hist.agoNow", null, "刚刚");
    if (s < 3600) return tx("hist.agoMin", { n: Math.round(s / 60) }, Math.round(s / 60) + " 分钟前");
    if (s < 86400) return tx("hist.agoHour", { n: Math.round(s / 3600) }, Math.round(s / 3600) + " 小时前");
    return tx("hist.agoDay", { n: Math.round(s / 86400) }, Math.round(s / 86400) + " 天前");
  }

  // Numeric segment compare; the backend's marketView.upgradable map is
  // authoritative when present, this is only the fallback for stale data.
  function versionLess(a, b) {
    const pa = String(a || "").split(".").map((n) => parseInt(n, 10) || 0);
    const pb = String(b || "").split(".").map((n) => parseInt(n, 10) || 0);
    const len = Math.max(pa.length, pb.length);
    for (let i = 0; i < len; i++) {
      const x = pa[i] || 0, y = pb[i] || 0;
      if (x !== y) return x < y;
    }
    return false;
  }

  function marketUpgradable(m, e) {
    const have = m?.installed?.[e.id];
    if (!have) return false;
    const up = m?.upgradable;
    if (up && typeof up === "object") return !!up[e.id];
    return versionLess(have, e.version);
  }

  // Flatten the markets bundle into rows, jobs and records used by every
  // update surface (market page, integrations list, detail bars). `overlay`
  // holds request-scoped optimistic jobs (id -> job) shown before the first
  // poll lands; server jobs always win for the same id.
  function marketModel(mr, overlay) {
    const markets = mr?.markets || [];
    const auto = mr?.auto_update && typeof mr.auto_update === "object" ? mr.auto_update : {};
    const jobs = Array.isArray(mr?.active_jobs) ? mr.active_jobs : [];
    const logs = Array.isArray(mr?.recent_updates) ? mr.recent_updates : [];
    const jobById = new Map(jobs.map((j) => [String(j.id), j]));
    if (overlay) {
      const addOverlayJob = (id, job) => { const key = String(id); if (!jobById.has(key)) jobById.set(key, job); };
      if (typeof overlay.forEach === "function") overlay.forEach((job, id) => addOverlayJob(id, job));
      else for (const [id, job] of Object.entries(overlay)) addOverlayJob(id, job);
    }
    const byId = new Map();
    const rows = [];
    for (const m of markets) {
      for (const e of m.index || []) {
        const have = m.installed?.[e.id] || "";
        const newer = !!have && marketUpgradable(m, e);
        const actionable = !m.disabled && !m.error;
        const row = { m, e, have, target: e.version || "", newer, actionable };
        const previous = byId.get(e.id);
        if (!previous || (!previous.have && have)) byId.set(e.id, row);
        if (newer && actionable) rows.push(row);
      }
    }
    return { markets, auto, jobs, logs, jobById, byId, rows, count: rows.length };
  }

  // A rolled-back/failed row is current only while its versions still match
  // the installed version and the market target; a later success changes
  // installed and stops the match.
  function failureFor(logs, id, have, target) {
    for (const r of logs || []) {
      if (r?.id !== id) continue;
      if (r.status === "ok") return null;
      if ((r.status === "rolled_back" || r.status === "failed")
        && String(r.from ?? "") === String(have ?? "")
        && String(r.to ?? "") === String(target ?? "")) return r;
    }
    return null;
  }

  function jobPhaseLabel(job) {
    const key = {
      downloading: ["ext.upPhaseDownloading", "下载校验中"],
      restarting: ["ext.upPhaseRestarting", "平滑重启中"],
      checking: ["ext.upPhaseChecking", "健康验证中"],
      deferred: ["ext.upPhaseDeferred", "等待空闲窗口"],
    }[job?.phase] || ["ext.marketUpdating", "更新中"];
    return tx(key[0], null, key[1]) + "…";
  }

  function autoOffIds(extBundle) {
    const off = new Set();
    for (const v of extBundle?.extensions || []) {
      if (v?.setting?.auto_update === "off" && v.manifest?.id) off.add(v.manifest.id);
    }
    return off;
  }

  function entryDisplayName(e) {
    return locManifest(e)?.name || e?.name || e?.id || "";
  }

  function extUpdateInfo(id, state) {
    const model = marketModel(state?.markets, state?.phaseOverlay);
    const row = model.byId.get(id);
    if (!row) return null;
    const job = model.jobById.get(String(id)) || null;
    const failure = job ? null : failureFor(model.logs, id, row.have, row.target);
    return { ...row, model, job, failure };
  }

  // Shared update strip for ordinary extension pages and the lark-bot page.
  function updateBarHTML(id, state) {
    const info = extUpdateInfo(id, state);
    if (!info) return "";
    const { target, job, failure } = info;
    const dis = info.actionable ? "" : " disabled";
    const notice = globalThis.duomuInlineNotice?.("ext-update:" + id, job || failure || info.newer
      ? [target, job?.phase, failure?.status, failure?.reason, failure?.error] : null);
    if (notice?.hidden) return "";
    if (job) {
      return `<div class="ext-update-bar" data-inline-notice data-update-bar="${esc(id)}">
        <div class="ext-update-bar-t"><span class="pill info busy">${esc(jobPhaseLabel(job))}</span><span>${esc(tx("ext.upDetailJob", { ver: target }, "正在升级到 " + target + "，配置与登录态会保留"))}</span>${job.reason ? `<span class="muted ext-update-reason">${esc(job.reason)}</span>` : ""}</div>
        <button type="button" class="btn small" aria-busy="true" disabled>${esc(tx("ext.marketUpdating", null, "更新中…"))}</button>${notice?.button || ""}</div>`;
    }
    if (failure) {
      const rolledBack = failure.status === "rolled_back";
      const pill = rolledBack
        ? tx("ext.upPillRolledBack", { ver: info.have }, "已回滚 " + info.have)
        : tx("ext.upPillFailed", null, "更新失败");
      const reason = failure.reason || failure.error || "";
      return `<div class="ext-update-bar is-bad" data-inline-notice data-update-bar="${esc(id)}">
        <div class="ext-update-bar-t"><span class="pill bad">${esc(pill)}</span>${reason ? `<span class="ext-update-err">${esc(reason)}</span>` : ""}</div>
        <button type="button" class="btn small" data-market-retry="${esc(id)}"${dis}>${esc(tx("common.retry", null, "重试"))}</button>${notice?.button || ""}</div>`;
    }
    if (info.newer) {
      return `<div class="ext-update-bar" data-inline-notice data-update-bar="${esc(id)}">
        <div class="ext-update-bar-t"><span class="pill info">${esc(tx("ext.upPillUpdatable", null, "可更新"))}</span><b class="narrow-hide">${esc(tx("ext.upDetailNew", { ver: target }, "发现新版本 " + target))}</b><span class="narrow-hide muted mono">${esc(tx("ext.upDetailCurrent", { ver: info.have }, "当前 " + info.have))}</span><span class="narrow-only ver-diff">${esc(info.have)} → <span class="ver-new">${esc(target)}</span></span></div>
        <button type="button" class="btn small primary" data-market-install="${esc(id)}"${dis}>${esc(tx("ext.marketUpdateTo", { ver: target }, "更新到 " + target))}</button>${notice?.button || ""}</div>`;
    }
    return "";
  }

  // Per-extension auto-update exception switch (marketplace extensions only).
  function autoPrefHTML(id, v, state) {
    if (!v?.manifest?.market) return "";
    const globalOn = marketModel(state?.markets).auto.enabled !== false;
    const paused = v.setting?.auto_update === "off";
    const hint = paused
      ? tx("ext.upAutoThisHintOff", null, "已对此扩展单独暂停自动更新，仍可手动点击更新。")
      : globalOn
        ? tx("ext.upAutoThisHintOn", null, "跟随全局设置：检测到新版本并在空闲时自动平滑升级。")
        : tx("ext.upAutoGlobalOff", null, "全局自动更新当前已关闭，可在扩展市场页重新开启。");
    const label = tx("ext.upAutoThisTitle", null, "此扩展自动更新");
    return `<label class="pref ext-auto-pref"><span class="pl"><b>${esc(label)}</b><small>${esc(hint)}</small></span>
      <input type="checkbox" class="switch" role="switch" aria-label="${esc(label)}" data-ext-auto="${esc(id)}"${paused ? "" : " checked"}></label>`;
  }


  const declarative = (m) => !!m.runtime?.feature || (!m.runtime?.command && !m.runtime?.builtin && !m.contributes?.connector?.id);
  const needsLogin = (m) => !!m.contributes?.connector?.login;
  function connectionIssue(key, text) {
    if (key === "login") return { key, dot: "blocked", label: tx("ext.stNotSignedIn", null, "未登录"), text: tx("ext.stNotSignedIn", null, "未登录"), login: true };
    if (key === "error") return { key, dot: "blocked", label: tx("ext.stError", null, "出错"), text: text || tx("ext.stError", null, "出错") };
    return null;
  }
  function stateOf(v) {
    const m = v.manifest;
    const phase = v.status?.detail?.phase;
    if (m.id === "kb" && (phase === "moving" || phase === "stopping")) {
      const label = phase === "moving" ? tx("kb.placementMovingStatus", null, "正在迁移知识库") : tx("kb.statusStopping", null, "关闭中");
      return { key: "starting", dot: "starting", label, text: label, busy: true };
    }
    if (!v.setting.enabled) return { key: "off", dot: "asleep", label: tx("ext.stOff", null, "未开启"), text: tx("ext.stOff", null, "未开启") };
    if (declarative(m)) {
      if (v.status?.state === "starting") {
        return { key: "starting", dot: "starting", label: tx("ext.procStarting", null, "启动中"), text: tx("ext.stStarting", null, "正在启动…"), busy: true };
      }
      if (v.status?.state === "error") {
        if (m.id === "kb" && phase === "offline") {
          return { ...connectionIssue("error", tx("kb.placementOffline", null, "知识库所在电脑离线")), label: tx("kb.extOffline", null, "离线") };
        }
        return connectionIssue("error", v.status.error);
      }
      if (v.status?.state === "ok") {
        return { key: "on", dot: "online", label: tx("ext.stRunning", null, "运行中"), text: v.status.account ? tx("ext.stEnabledAccount", { account: v.status.account }, "已开启 · " + v.status.account) : tx("ext.stEnabled", null, "已开启"), ok: true };
      }
      return { key: "on", dot: "online", label: tx("ext.stEnabled", null, "已开启"), text: tx("ext.stEnabledNoProc", null, "已开启（不需要运行程序）"), ok: true };
    }
    if (v.problem && !v.proc) return connectionIssue("error", tx("ext.stUnreachable", { problem: v.problem }, "连不上它所在的电脑：" + v.problem));
    const p = v.proc || { state: "starting" };
    if (p.state === "error") return connectionIssue("error", p.error || tx("ext.stStartFailed", null, "启动失败"));
    if (p.state !== "running") {
      const busyText = p.state === "installing" ? tx("ext.stInstalling", null, "正在安装，第一次大约要 1–2 分钟…") : tx("ext.stStarting", null, "正在启动…");
      return { key: needsLogin(m) ? "login" : "starting", dot: "starting", label: needsLogin(m) ? tx("ext.stNotSignedIn", null, "未登录") : tx("ext.procStarting", null, "启动中"), text: busyText, busy: true };
    }
    const s = v.status;
    if (!s) return { key: "starting", dot: "starting", label: tx("ext.procStarting", null, "启动中"), text: tx("ext.stReadingStatus", null, "正在读取状态…"), busy: true };
    if (s.state === "ok") return { key: "on", dot: "online", label: tx("ext.stRunning", null, "运行中"), text: needsLogin(m) ? (s.account ? tx("ext.stSignedInAccount", { account: s.account }, "已登录 · " + s.account) : tx("ext.stSignedIn", null, "已登录")) : tx("ext.stRunning", null, "运行中"), title: s.account_id || "", ok: true };
    if (s.state === "not_signed_in") return connectionIssue("login");
    if (p.since && Date.now() - Date.parse(p.since) < 5 * 60e3) return { key: needsLogin(m) ? "login" : "starting", dot: "starting", label: needsLogin(m) ? tx("ext.stNotSignedIn", null, "未登录") : tx("ext.procStarting", null, "启动中"), text: s.error || tx("ext.stStarting", null, "正在启动…"), busy: true };
    return connectionIssue("error", s.error);
  }
  const TONE_OF = { on: "ok", login: "attn", error: "bad", starting: "info busy", off: "off" };
  const statePill = (st) => `<span class="pill ${TONE_OF[st.key] || "off"}">${esc(st.label)}</span>`;
  const TONE = { asleep: "off", blocked: "bad" };
  const extIcon = (m, st, big) => `<span class="ext-icon ${TONE[st?.dot] || ""}${m.icon_url ? " logo" : ""}${big ? " big" : ""}" aria-hidden="true">${m.icon_url ? `<img src="${esc(m.icon_url)}" alt="">` : esc((m.label || m.name || m.id).slice(0, 1))}</span>`;
  function usesSecretLogin(v) {
    const m = v.manifest, config = v.setting.config;
    return m.contributes?.connector?.login === "secret" || (m.id === "lark-bot" && (config?.login_method === "manual" || !!config?.app_id?.trim()));
  }
  const loginWord = (v) => {
    if (usesSecretLogin(v)) return tx("ext.enterSecret", null, "填写密钥");
    const m = locManifest(v.manifest);
    return m.label ? tx("ext.signInWith", { label: m.label }, "登录" + m.label) : tx("ext.signIn", null, "登录");
  };

  function machineOptions(ms, cur, pick) {
    const M = window.duomuMachines;
    return (pick ? `<option value="" disabled selected>${esc(tx("ext.pickMachine", null, "选一台电脑"))}</option>` : "") + M.options(M.choices(ms, { keep: cur }), { cur: pick ? undefined : cur });
  }
  function runtimeMachineSelect(attrs, options = "", label = tx("ext.runOn", null, "运行在")) {
    return `<label class="ext-field set-row-field"><span class="set-row-key">${esc(label)}</span><span class="set-row-val"><select ${attrs} data-pick="compact" data-title="${esc(tx("ext.runOnTitle", null, "在哪台电脑上运行"))}">${options}</select></span></label>`;
  }

  const machineName = (ms, id) => { const x = ms.find((x) => x.id === (id || "")); return x?.local ? "hub" : x?.name || id || "hub"; };
  const sourceLabel = (m) => m.market ? tx("ext.srcMarket", null, "市场") : m.local ? tx("ext.srcLocal", null, "本地") : tx("ext.srcBuiltin", null, "内置");

  function actionTags(a) {
    const tags = [];
    if (!a.readonly) {
      tags.push([tx("ext.tagWrites", null, "会改动"), "attn"]);
      if (a.destructive === true) tags.push([tx("ext.tagDestructive", null, "破坏性"), "bad"]);
      else if (a.destructive == null) tags.push([tx("ext.tagPossiblyDestructive", null, "可能破坏"), "attn"]);
    }
    if (a.open_world) tags.push([tx("ext.tagOpenWorld", null, "触达他人"), ""]);
    if (a.untrusted) tags.push([tx("ext.tagUntrusted", null, "第三方内容"), ""]);
    if (a.slow) tags.push([tx("ext.tagSlow", null, "慢"), ""]);
    return tags.map(([label, tone]) => ` <span class="tag${tone ? " " + tone : ""}">${esc(label)}</span>`).join("");
  }

  function actionsHTML(v) {
    const m = locManifest(v.manifest);
    const acts = m.contributes?.connector?.actions || [];
    if (!acts.length) return "";
    const writes = acts.some((a) => !a.readonly);
    const allowLabel = tx("ext.allowWrites", null, "允许会改动的动作");
    return `<div class="card"><div class="card-h">${cardTitle("zap", tx("ext.actionsTitle", null, "给 agent 的动作"))}</div><div class="form">
      <p class="ext-desc">${tx("ext.actionsHint", { id: esc(m.id) }, `agent 用 <code>duomu ext do ${esc(m.id)} &lt;动作&gt;</code> 调用。`)}</p>
      <ul class="ext-actions">${acts.map((a) => `<li><code>${esc(a.name)}</code>${actionTags(a)} <span class="muted">${esc(a.description)}</span></li>`).join("")}</ul>
      ${writes ? `<div class="conv-rule"><button type="button" class="switch" role="switch" aria-checked="${!v.setting.no_writes}" aria-label="${esc(allowLabel)}" data-ext-writes></button><span>${esc(allowLabel)}</span></div>` : ""}</div></div>`;
  }

  function configFields(v, entry) {
    const m = locManifest(v.manifest);
    const props = m.configuration?.properties || {};
    // x-ui-hidden properties are owned by a dedicated settings page, not this generic form.
    return Object.entries(props).filter(([, p]) => !p["x-ui-hidden"]).map(([k, p]) => {
      const val = v.setting.config?.[k] ?? p.default;
      if (k === "signup_avatar" && m.contributes?.connector?.capabilities?.includes("signup_avatar")) {
        return signupAvatarField(val, entry);
      }
      if (p["x-secret"]) {
        const isSet = (v.secrets || []).includes(k);
        return `<label>${esc(p.title || k)}<input type="password" autocomplete="off" data-ext-config="${esc(k)}" placeholder="${esc(isSet ? tx("ext.secretSet", null, "已设置，留空不改") : tx("ext.secretUnset", null, "未设置"))}">${p.description ? `<small>${esc(p.description)}</small>` : ""}</label>`;
      }
      if (p.type === "boolean") return `<label class="check"><input type="checkbox" class="switch" role="switch" data-ext-config="${esc(k)}" ${val ? "checked" : ""}><span>${esc(p.title)}${p.description ? `<small>${esc(p.description)}</small>` : ""}</span></label>`;
      if (p.enum) return `<div class="set-row-field-wrap"><label class="ext-field set-row-field"><span class="set-row-key">${esc(p.title)}</span><span class="set-row-val"><select data-ext-config="${esc(k)}" data-pick="compact">${p.enum.map((e, i) => `<option value="${esc(e)}" ${e === val ? "selected" : ""}>${esc(p["x-labels"]?.[i] || e)}</option>`).join("")}</select></span></label>${p.description ? `<small class="set-row-desc">${esc(p.description)}</small>` : ""}</div>`;
      if (p.type === "integer") return `<label>${esc(p.title)}<input type="number" step="1" data-ext-config="${esc(k)}" data-ext-type="integer" value="${esc(val ?? "")}">${p.description ? `<small>${esc(p.description)}</small>` : ""}</label>`;
      if (p["x-multiline"]) return `<label class="span2 ext-textarea">${esc(p.title)}<textarea data-ext-config="${esc(k)}" rows="3"${p["x-placeholder"] ? ` placeholder="${esc(p["x-placeholder"])}"` : ""}>${esc(val ?? "")}</textarea>${p.description ? `<small>${esc(p.description)}</small>` : ""}</label>`;
      return `<label>${esc(p.title)}<input data-ext-config="${esc(k)}" value="${esc(val ?? "")}"${p["x-placeholder"] ? ` placeholder="${esc(p["x-placeholder"])}"` : ""}>${p.description ? `<small>${esc(p.description)}</small>` : ""}</label>`;
    });
  }
  function wechatAvatarField(v) {
    if (v?.manifest?.runtime?.builtin !== "wechat") return "";
    const pic = v.avatar_url ? `<img class="inbox-pic" src="${esc(v.avatar_url)}" alt="">` : "";
    return `<div class="ext-avatar"><span>${esc(tx("ext.avatar", null, "头像"))}</span><div class="ext-avatar-row">
      <span class="inbox-ava sq">${ico("user")}${pic}${logo(v.manifest.id)}</span>
      <input type="file" accept="image/png,image/jpeg,image/gif,image/webp" hidden data-ext-avatar-input>
      <button type="button" class="btn small" data-ext-avatar-pick>${esc(v.avatar_url ? tx("ext.avatarChange", null, "更换") : tx("ext.avatarUpload", null, "上传"))}</button>
      ${v.avatar_url ? `<button type="button" class="btn small danger" data-ext-avatar-clear>${esc(tx("ext.avatarReset", null, "恢复默认"))}</button>` : ""}
    </div><small>${esc(tx("ext.avatarWechatHint", null, "显示在 Duomu 的微信会话中。"))}</small></div>`;
  }
  function signupAvatarField(link, { preview, scanning }) {
    return `<div class="ext-avatar" data-signup-avatar><span>${esc(tx("ext.signupAvatar", null, "创建时的头像"))}</span><div class="ext-avatar-row">
      <span class="inbox-ava sq">${ico("user")}<img class="inbox-pic" alt="${esc(tx("ext.signupAvatarAlt", null, "头像预览"))}" ${preview ? `src="${esc(preview)}"` : "hidden"}></span>
      <input type="file" accept="image/png,image/jpeg" hidden data-signup-avatar-input>
      <button type="button" class="btn small" data-signup-avatar-pick ${scanning ? "disabled" : ""}>${esc(preview ? tx("ext.avatarChange", null, "更换") : tx("ext.avatarUpload", null, "上传"))}</button>
      <button type="button" class="btn small ghost" data-signup-avatar-clear ${preview ? "" : "hidden"} ${scanning ? "disabled" : ""}>${esc(tx("common.remove", null, "移除"))}</button>
    </div><small>${esc(tx("ext.signupAvatarHint", null, "选图后裁成正方形，点登录时上传。"))}</small>
    <details class="signup-avatar-advanced"><summary>${esc(link ? tx("ext.signupAvatarAdvSet", null, "高级选项 · 已设链接") : tx("ext.signupAvatarAdv", null, "高级选项"))}</summary>
      <label>${esc(tx("ext.signupAvatarUrl", null, "HTTPS 头像链接"))}<input type="url" data-ext-config="signup_avatar" value="${esc(link ?? "")}"><small>${esc(tx("ext.signupAvatarUrlHint", null, "可使用飞书能访问的图片链接。已选图片优先。"))}</small></label>
    </details></div>`;
  }
  function configGrid(v, entry) {
    const props = Object.entries(v.manifest.configuration?.properties || {}).filter(([, p]) => !p["x-ui-hidden"]);
    const fields = configFields(v, entry), hides = props.map(([, p]) => p.type === "boolean" && !!p["x-hide"]);
    const pick = (f) => fields.filter((_, i) => f(props[i][1], hides[i])).join("");
    const choices = pick((p) => p.type !== "boolean") + wechatAvatarField(v), switches = pick((p, h) => p.type === "boolean" && !h), hidden = pick((_, h) => h);
    return (choices ? `<div class="set-grid">${choices}</div>` : "") + (switches ? `<div class="ext-switches">${switches}</div>` : "")
      + (hidden ? `<div class="set-sub">${esc(tx("ext.hiddenInInbox", null, "收件箱里不显示"))}</div><div class="ext-switches">${hidden}</div>` : "");
  }

  function detailLine(s) {
    const d = s?.detail;
    if (!d) return "";
    const parts = [];
    if (d.window_left) parts.push(tx("ext.windowLeft", { time: d.window_left }, "回复窗口还剩 " + d.window_left));
    if (d.sends_left != null) parts.push(tx("ext.sendsLeft", { n: d.sends_left }, "可发 " + d.sends_left + " 条"));
    if (d.phase) parts.push(d.phase);
    return parts.length ? `<div class="ext-detail">${esc(parts.join(" · "))}</div>` : "";
  }

  function loginPanel(v, qr) {
    const m = locManifest(v.manifest);
    if (!qr || qr.id !== m.id) return "";
    const secretLogin = qr.botID ? qr.config?.login_method === "manual" || !!qr.config?.app_id : usesSecretLogin(v);
    if (qr.waiting) return `<div class="ext-login"><span class="spinner" aria-hidden="true"></span><div><b>${esc(tx("ext.loginPrep", null, "正在准备登录"))}</b><p class="muted">${esc(secretLogin ? tx("ext.loginPrepSecret", null, "扩展装好、启动后会自动出现密钥输入框。第一次大约要 1–2 分钟。") : tx("ext.loginPrepQr", null, "扩展装好、启动后会自动出现二维码。第一次大约要 1–2 分钟。"))}</p></div><button type="button" class="btn small ghost" data-ext-login-cancel>${esc(tx("common.cancel", null, "取消"))}</button></div>`;
    if (qr.error && !qr.kind) return `<div class="ext-login"><p class="ext-warn" role="alert">${esc(qr.error)}</p><button type="button" class="btn small ghost" data-ext-login-cancel>${esc(tx("common.close", null, "关闭"))}</button></div>`;
    if (qr.kind === "secret") return `<form class="ext-login ext-secret" data-ext-secret="${esc(qr.step || "")}"><label>${esc(qr.label || tx("ext.loginSecretLabel", null, "密钥"))}<input type="password" name="secret" autocomplete="off" required><small>${esc(qr.hint || "")} ${esc(tx("ext.loginSecretNote", null, "提交后由扩展自己保存，Duomu 不显示也不记录。"))}</small></label>${qr.error ? `<p class="ext-warn">${esc(qr.error)}</p>` : ""}<div class="form-actions"><button type="button" class="btn small ghost" data-ext-login-cancel>${esc(tx("common.cancel", null, "取消"))}</button><button class="btn primary small">${esc(tx("ext.loginSubmit", null, "提交"))}</button></div></form>`;
    if (qr.registrationComplete && !qr.done) return `<div class="ext-login"><span class="spinner" aria-hidden="true"></span><div><b>${esc(tx("ext.loginAppCreated", null, "应用已创建"))}</b>${qr.error ? `<p class="ext-warn">${esc(qr.error)}</p>` : ""}</div><button type="button" class="btn small ghost" data-ext-login-cancel>${esc(tx("common.close", null, "关闭"))}</button></div>`;
    const open = !qr.done && /^https:\/\//i.test(qr.url || "") ? `<a class="btn small" href="${esc(qr.url)}" target="_blank" rel="noopener noreferrer">${esc(tx("ext.loginOpenHere", null, "在此设备打开"))}</a>` : "";
    const appName = m.id === "lark-bot" ? extLabel("larkx", "飞书") : m.label || tx("ext.loginPhone", null, "手机");
    return `<div class="ext-login ext-qr">${qr.img ? `<img src="${esc(qr.img)}" alt="${esc(tx("ext.loginQrAlt", null, "登录二维码"))}">` : `<span class="spinner" aria-hidden="true"></span>`}<div><b>${qr.done ? esc(tx("ext.loginSuccess", null, "登录成功")) : esc(qr.label || tx("ext.loginScanPrompt", { app: appName }, `用${appName} App 扫码并确认`))}</b><p class="muted">${esc(qr.hint || (qr.done ? "" : tx("ext.loginQrHint", null, "确认后这里会自动继续，二维码过期会自动刷新。")))}</p>${qr.error ? `<p class="ext-warn">${esc(qr.error)}</p>` : ""}${open}${qr.done ? "" : `<button type="button" class="btn small ghost" data-ext-login-cancel>${esc(tx("common.cancel", null, "取消"))}</button>`}</div></div>`;
  }

  const extRank = (m) => (m?.id === "usage" ? -1 : m?.market ? 1 : m?.local ? 2 : 0);
  const skelRow = (small = false) => `<div class="row skel-row" aria-hidden="true"><span class="skel-box${small ? " sm" : ""}"></span><div class="skel-lines"><span class="skel-line"></span><span class="skel-line short"></span></div><span class="right"><span class="skel-pill"></span></span></div>`;
  const loadStatus = (text) => `<div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${esc(text)}</span></div>`;
  const errBox = (msg, src) => `<div class="skel-err"><p class="ext-warn bad">${esc(msg)}</p><button type="button" class="btn small" data-auto-retry="${esc(src)}">${esc(tx("common.retry", null, "重试"))}</button></div>`;
  function githubHookCleanup(failures) {
    if (!failures?.length) return "";
    return `<div class="card"><div class="form"><details><summary>${esc(tx("ext.ghCleanupSummary", { n: failures.length }, `GitHub 有 ${failures.length} 个仓库的 Webhook 待清理`))}</summary>
      <p class="ext-warn">${esc(tx("ext.ghCleanupHint", null, "请先列出仓库的 Hook，确认是 Duomu 管理的地址，再用对应 ID 删除。"))}</p>
      <ul class="ext-actions">${failures.map((entry) => `<li><b>${esc(entry.repo)}</b> ${esc(entry.reason || tx("ext.ghCleanupUnconfirmed", null, "未确认删除"))}
        <div><code>${esc(entry.list_command)}</code></div><div><code>${esc(entry.delete_command)}</code></div></li>`).join("")}</ul>
      </details></div></div>`;
  }
  function convCountText(total, on) {
    return on ? tx("ext.convsCountOn", { n: total, on }, `${total} 个会话，${on} 个已交给 AI`) : tx("ext.convsCount", { n: total }, `${total} 个会话`);
  }
  const EXT_SKEL_ROWS = 8;

  function hooksList(r, inbox, markets, state = {}) {
    const list = [...(r?.extensions || [])].sort((a, b) => extRank(a.manifest) - extRank(b.manifest) || String(a.manifest?.id || "").localeCompare(String(b.manifest?.id || "")));
    const ms = r?.machines || [], convs = inbox?.convs || [];
    const updateModel = marketModel(markets);
    const updateVer = new Map(updateModel.rows.map((row) => [row.e.id, row.target]));
    const row = (v) => {
      const m = locManifest(v.manifest), st = stateOf(v);
      const n = convs.filter((c) => c.ext === m.id), on = n.filter((c) => c.on).length;
      const sub = [sourceLabel(m), n.length ? convCountText(n.length, on) : "",
        (m.contributes?.connector?.capabilities || []).includes("header_status") ? tx("ext.headerStatus", null, "标题栏状态") : "",
        (m.contributes?.connector?.actions || []).length ? tx("ext.actionsCount", { n: m.contributes.connector.actions.length }, `${m.contributes.connector.actions.length} 个动作`) : "",
        updateVer.has(m.id) ? tx("ext.upAvailableTo", { ver: updateVer.get(m.id) }, "可更新至 " + updateVer.get(m.id)) : ""].filter(Boolean).join(" · ");
      return `<a class="row ext-row" href="#/auto/hooks/ext/${encodeURIComponent(m.id)}">${extIcon(m, st)}
        <div><div class="meta"><b title="${esc(m.name)}">${esc(m.name)}</b></div><div class="text">${esc(sub)}</div></div>
        <span class="right ext-row-state"><span class="ext-st">${statePill(st)}${v.setting.enabled && (!declarative(m) || m.id === "kb") ? `<span class="ext-st-on" title="${esc(machineName(ms, v.setting.machine))}">${esc(machineName(ms, v.setting.machine))}</span>` : ""}</span><span class="chev" aria-hidden="true">›</span></span></a>`;
    };
    const nav = (href, title, sub, iconURL) => extNavRow(href, title, extIcon({ label: title, icon_url: iconURL }), sub);
    const updates = updateModel.count;
    const extLoading = !r && !state.extErr;
    const extBody = r
      ? (list.map(row).join("") || `<div class="empty-row with-ico">${ico("package")}<div>${esc(tx("ext.emptyList", null, "没有可用的扩展"))}</div></div>`)
      : state.extErr ? errBox(tx("ext.loadListFail", { err: state.extErr }, "读取扩展列表失败：" + state.extErr), "ext") : skelRow().repeat(EXT_SKEL_ROWS);
    const marketsSub = markets
      ? (updates ? tx("ext.marketsCountUp", { n: (markets.markets || []).length, u: updates }, `${(markets.markets || []).length} 个市场 · ${updates} 个可更新`)
        : tx("ext.marketsCountLatest", { n: (markets.markets || []).length }, `${(markets.markets || []).length} 个市场 · 均为最新`))
      : state.marketsErr ? tx("ext.marketsLoadFail", null, "读取市场失败，点进去重试") : tx("ext.marketsLoading", null, "正在读取市场…");
    return `<p class="panel-intro">${esc(tx("ext.hooksIntro", null, "接上飞书、微信，就能在那边和 Duomu 对话；有的扩展还能让 agent 多做些事。扩展默认都关着，点进去开启、登录后才生效。"))}</p>
      ${githubHookCleanup(r?.webhook_cleanup)}
      <div class="card"${extLoading ? ' aria-busy="true"' : ""}><div class="card-h">${cardTitle("package", tx("ext.sectionTitle", null, "扩展"))}${extLoading ? `<span class="ext-detail" role="status">${esc(tx("ext.loadingList", null, "正在读取扩展…"))}</span>` : ""}</div><div class="rows${extLoading ? " ext-list-loading" : ""}">${extBody}</div></div>
      <div class="card"><div class="rows">
        ${nav("#/auto/hooks/reply", tx("ext.replyNav", null, "唤起与回复"), tx("ext.replyNavSub", { trigger: r?.trigger || r?.default_trigger || "/ai" }, `触发词 ${r?.trigger || r?.default_trigger || "/ai"} · 回复尾标`), "/nav-reply.svg")}
        ${nav("#/auto/hooks/markets", tx("ext.marketsNav", null, "扩展市场"), marketsSub, "/nav-market.svg")}
      </div></div>`;
  }

  const pageHead = (title, sub = "", icon = "") => `<div class="sub-head"><a class="sub-back touch-hit" href="#/auto" data-sub-back aria-label="${esc(tx("ext.backHooks", null, "返回接入"))}">${esc(tx("ext.backHooksShort", null, "‹ 接入"))}</a>${icon ? `<div class="ext-head">${icon}<div><h3>${title}</h3>${sub}</div></div>` : `<h3>${title}</h3>${sub}`}</div>`;

  function botProfile(v, bot = v.status) {
    const m = v.manifest;
    if (!v.setting.enabled || bot?.state !== "ok" || !m.contributes?.connector?.capabilities?.includes("bot_profile")) return "";
    const portal = `<a href="https://open.feishu.cn/app" target="_blank" rel="noopener noreferrer">${esc(tx("bot.portal", null, "飞书开放平台"))}</a>`;
    const heading = `<div class="card-h">${cardTitle("bot", tx("bot.profileTitle", null, "机器人资料"))}</div>`;
    if (bot.detail?.profile_editable === false) {
      return `<section class="card">${heading}<div class="form"><p class="ext-desc">${tx("bot.profileReadonly", { portal }, `扫码应用的名称和头像可在创建时预填。已创建的应用请在${portal}查看是否可编辑。`)}</p></div></section>`;
    }
    return `<section class="card" data-ext="${esc(m.id)}">${heading}
      <form class="form" data-bot-profile>
        ${bot.id ? `<input type="hidden" name="bot_id" value="${esc(bot.id)}">` : ""}
        <div class="set-grid">
          <label>${esc(tx("bot.profileName", null, "机器人名称"))}<input name="name" maxlength="64" autocomplete="off" placeholder="${esc(tx("bot.profileNamePh", null, "留空保留现有名称"))}"><small>${esc(tx("bot.profileNameHint", null, "更新飞书应用的简体中文名称。"))}</small></label>
          <label>${esc(tx("ext.avatar", null, "头像"))}<input name="avatar" type="file" accept="image/png,image/jpeg"><small>${esc(tx("bot.profileAvatarHint", null, "PNG 或 JPEG，宽高均大于 240 像素，最多 2 MiB。"))}</small></label>
        </div>
        <p class="ext-desc">${tx("bot.profilePermNote", { portal }, `支持开发者后台创建并已开通「修改应用信息」权限的自建应用。保存后在${portal}提交发布，审核通过后生效。`)}</p>
        <div class="form-actions"><button class="btn small">${esc(tx("bot.profileSave", null, "保存资料"))}</button></div>
      </form>
    </section>`;
  }

  function extRuntime(v, r, manualProxy = false) {
    const m = v.manifest, ms = r?.machines || [], ask = m.defaults?.machine === "ask" && !v.setting.chosen;
    const runOn = esc(tx("ext.runOn", null, "运行在"));
    const machine = declarative(m) ? "" : m.contributes?.connector?.capabilities?.includes("inbox_items") ? `<span class="ext-field">${runOn}<b>hub</b></span>` : m.local
      ? `<span class="ext-field">${runOn}<b>${esc(machineName(ms, m.local_on))}</b></span>`
      : runtimeMachineSelect("data-ext-machine", machineOptions(ms, v.setting.machine || "", ask));
    const machineNote = declarative(m) || m.contributes?.connector?.capabilities?.includes("inbox_items") ? "" : `<small class="muted ext-field-note">${esc(m.local ? tx("ext.localRunNote", null, "本地扩展，只在装了它的那台电脑上运行") : (ask ? tx("ext.askRunPrefix", null, "它只能在一台电脑上运行，先选好再开启。") : "") + tx("ext.switchRunNote", null, "换电脑会停掉原来那台上的；登录状态留在原来那台，新电脑上可能要重新登录。"))}</small>`;
    const proxy = declarative(m) ? "" : `<label class="ext-field ext-proxy">${esc(tx("ext.proxyLabel", null, "网络代理"))}<input type="text" data-ext-proxy ${manualProxy ? "data-ext-proxy-manual" : ""} inputmode="url" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="${esc(tx("ext.proxyPh", null, "跟随这台电脑"))}" value="${esc(v.setting.proxy || "")}"><small class="muted">${esc(tx("ext.proxyHint", null, "留空沿用所在电脑的代理设置；填 direct 直连；填 http://主机:端口 时，它的网络请求都走这个代理（本机地址除外）。改了会重启扩展。"))}</small></label>`;
    return { machine, machineNote, proxy };
  }

  function marketRefOf(mk) {
    if (!mk) return "";
    if (mk.package) return mk.package.replace(/^release:/, "Release ");
    return (mk.commit || "").slice(0, 7);
  }

  const extNavRow = (href, label, tile, sub = "", attrs = "") =>
    `<a class="row ext-row" href="${esc(href)}"${attrs}>${tile}<div><div class="meta"><b>${esc(label)}</b></div>${sub ? `<div class="text">${esc(sub)}</div>` : ""}</div><span class="right"><span class="chev" aria-hidden="true">›</span></span></a>`;
  const kbDisableNote = () => tx("kb.disableExtension", null, "关闭后暂停采集和整理，已有档案与规则会保留。");

  function extPageSections(v, st, autoPref = "") {
    const m = locManifest(v.manifest), on = v.setting.enabled;
    const kbBusy = m.id === "kb" && st.busy;
    const danger = (attr, label, note, disabled = false) => `<button type="button" class="btn small danger" ${attr}${disabled ? " disabled" : ""}>${esc(label)}</button><small class="muted">${esc(note)}</small>`;
    const hostSep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    const marketRef = marketRefOf(m.market);
    const marketSource = m.market
      ? (marketRef
        ? tx("ext.fromMarket", { repo: m.market.repo, ref: marketRef }, `从市场 ${m.market.repo}（${marketRef}）安装`)
        : tx("ext.fromMarketPlain", { repo: m.market.repo }, `从市场 ${m.market.repo} 安装`))
      : "";
    const notes = `<div class="card"><div class="card-h">${cardTitle("info", tx("ext.notesTitle", null, "说明"))}</div><div class="form">
        <p class="ext-desc">${esc(m.description)}</p>
        ${m.warning ? `<p class="ext-warn">${esc(m.warning)}</p>` : ""}
        ${m.market ? `<p class="ext-desc">${esc(marketSource)}</p>` : ""}
        ${m.local ? `<p class="ext-warn">${esc(tx("ext.fromLocal", { id: m.id, ver: m.version }, `从本地目录（${m.id}/pkg/${m.version}）加载，Duomu 不检查它的内容，请确认来源可信。`))}</p>` : ""}
        ${(m.permissions?.network || []).length ? `<p class="ext-desc">${esc(tx("ext.networkHosts", { hosts: m.permissions.network.join(hostSep) }, `会连接这些网站：${m.permissions.network.join("、")}`))}</p>` : ""}
      </div>${autoPref}</div>`;
    const logs = v.proc?.logs?.length ? `<div class="card"><details class="ext-logs"><summary class="card-h">${cardTitle("scroll-text", tx("ext.recentLogs", null, "最近日志"))}</summary><pre>${esc(v.proc.logs.join("\n"))}</pre></details></div>` : "";
    const management = `<div class="card" data-ext="${esc(m.id)}"><div class="form ext-danger">
        ${on ? danger("data-ext-disable", tx("ext.disableExt", null, "关闭扩展"), m.id === "kb" ? kbDisableNote() : m.runtime?.feature ? tx("ext.disableFeatureNote", null, "关闭后立即停用该功能，配置会保留。") : tx("ext.disableConnectorNote", null, "只是暂停收发，数据和登录都还在。"), kbBusy) : `<button type="button" class="btn small" data-ext-enable${kbBusy ? " disabled" : ""}>${esc(tx("ext.enable", null, "开启"))}</button>${m.id === "kb" ? "" : `<small class="muted">${esc(m.runtime?.feature ? tx("ext.enableFeatureNote", null, "开启后立即生效。") : tx("ext.enableConnectorNote", null, "开启后开始收发。"))}</small>`}`}
        ${on && st.ok && needsLogin(m) ? danger("data-ext-logout", tx("ext.logout", null, "退出登录"), tx("ext.logoutNote", null, "会清掉登录状态，之后要重新登录。")) : ""}
        ${m.market ? danger("data-ext-uninstall", tx("ext.uninstall", null, "卸载"), tx("ext.uninstallNote", null, "停掉它，删掉它的设置和安装包。")) : ""}
      </div></div>`;
    return { notes, logs, management };
  }

  function extPage(v, r, qr, inbox, state = {}) {
    if (!v) {
      const h = esc(tx("ext.extTitle", null, "扩展"));
      if (!r && state.extErr) return pageHead(h) + `<div class="card">${errBox(tx("ext.loadOneFail", { err: state.extErr }, "读取扩展信息失败：" + state.extErr), "ext")}</div>`;
      if (!r && state.extLoading) return pageHead(h) + `<div class="card" aria-busy="true"><div class="rows">${skelRow()}</div>${loadStatus(tx("ext.loadingOne", null, "正在读取扩展信息…"))}</div>`;
      return pageHead(h) + `<div class="card"><div class="empty-row">${esc(tx("ext.notFound", null, "没有这个扩展"))}</div></div>` + githubHookCleanup(r?.webhook_cleanup);
    }
    const m = locManifest(v.manifest), st = stateOf(v);
    const kb = m.id === "kb";
    const kbPhase = kb && v.status?.detail?.phase;
    const failing = !st.ok || v.status?.sync_state === "disconnected" || v.status?.error;
    const alertReason = v.setting.enabled && failing && kbPhase !== "moving" && kbPhase !== "stopping" && state.alertReason;
    if (alertReason) {
      if (st.busy || st.ok) Object.assign(st, connectionIssue("error"), { busy: false, title: "" });
      st.text = alertReason;
    }
    const ms = r?.machines || [];
    const stateText = kbPhase === "moving" && v.status.detail.target != null
      ? tx("kb.placementMoving", { name: machineName(ms, v.status.detail.target) }, "正在迁移到 {name}")
      : kb && st.ok ? machineName(ms, v.setting.machine) : st.text;
    const kbRetry = kbPhase === "error" && v.status.detail.target == null;
    const primary = st.key === "off" ? (needsLogin(m) ? `<button class="btn primary" data-ext-login>${esc(loginWord(v))}</button>` : `<button class="btn primary" data-ext-enable>${esc(tx("ext.enable", null, "开启"))}</button>`)
      : kbRetry ? `<button type="button" class="btn small" id="kb-retry" data-ext-kb-retry>${esc(tx("common.retry", null, "重试"))}</button>`
      : st.login && needsLogin(m) && !(qr && qr.id === m.id) ? `<button class="btn primary" data-ext-login>${esc(loginWord(v))}</button>` : "";
    const convs = (inbox?.convs || []).filter((c) => c.ext === m.id);
    const multiBot = m.id === "lark-bot" && m.contributes?.connector?.capabilities?.includes("multi_bot");
    const { machine, machineNote, proxy } = extRuntime(v, r, multiBot);
    const autoPref = autoPrefHTML(m.id, v, state);
    const updateBar = updateBarHTML(m.id, state);
    // The per-ext switch is embedded once, at the bottom of the shared notes
    // section; the multi-bot page injects that same notes block into its fold.
    const { notes, logs, management } = extPageSections(v, st, autoPref);
    if (multiBot) return duomuLarkBotSettings.page(v, r?.machines || [], qr, convs, state, {
      esc, ico, cardTitle, pageHead, extIcon, st, alertReason, machineName, machine, machineNote, proxy, notes, logs, management, botProfile, actionsHTML, loginPanel, detailLine, updateBarHTML,
    });
    const convCount = convCountText(convs.length, convs.filter((c) => c.on).length);
    return `${pageHead(esc(m.name), `<span class="muted">${esc(m.version)} · ${esc(sourceLabel(m))}</span>`, extIcon(m, st, true))}
      <div class="card ext-card" data-ext="${esc(m.id)}">${updateBar}<div class="form">
        <div class="ext-status">${statePill(st)}<div>${kb && stateText === st.label ? "" : `<b${st.title ? ` title="${esc(st.title)}"` : ""}>${esc(stateText)}</b>`}${st.busy ? `<span class="spinner small" aria-hidden="true"></span>` : ""}${kb ? "" : detailLine(v.status)}</div>${machine}${primary}</div>
        ${machineNote}${proxy}${loginPanel(v, qr)}
      </div></div>
      ${botProfile(v)}
      ${m.id === "github" ? githubHookCleanup(r?.webhook_cleanup) + duomuGitHubInbox.connection(inbox?.channels?.github, esc) : ""}
      ${m.configuration ? `<div class="card" data-ext="${esc(m.id)}"><div class="card-h">${cardTitle("settings-2", tx("ext.settingsTitle", null, "设置"))}</div><div class="form ext-config">${configGrid(v, { preview: state.signupAvatarPreview, scanning: qr?.id === m.id && !qr.done && (!qr.error || !!qr.kind) })}<div class="form-actions"><span class="ext-dirty muted">${esc(tx("ext.dirtyHint", null, "有改动，保存后生效"))}</span><button class="btn small" data-ext-save>${esc(tx("ext.saveSettings", null, "保存设置"))}</button></div></div></div>` : ""}
      ${kb && st.ok ? `<div class="card"><div class="rows">
        ${extNavRow("#/auto/kb", tx("kb.extLibrary", null, "档案库"), symTile("library"))}
        ${extNavRow("#/auto/kb/map", tx("kb.mapTitle", null, "知识导图"), symTile("network"))}
      </div></div>` : ""}
      ${kb && !v.setting.enabled ? `<p class="kb-sets-off">${esc(tx("kb.offBanner", null, "关闭时也可编辑和保存采集规则。"))}</p>` : ""}
      ${kb ? `<div id="kb-panel-mount" data-ext-custom="kb"></div>` : ""}
      ${m.id === "small-model" ? `<div id="sm-panel-mount" data-ext-custom="small-model"></div><div id="sm-failover-mount" data-ext-custom="small-model"></div>` : ""}
      ${m.id === "larkx" ? `<div id="mt-panel-mount" data-ext-custom="larkx"></div>` : ""}
      ${m.id === "prompt-buttons" ? `<div id="pb-panel-mount" data-ext-custom="prompt-buttons"></div>` : ""}
      <div data-ext="${esc(m.id)}">${actionsHTML(v)}</div>
      ${m.contributes?.connector?.capabilities?.some((c) => c === "archive" || c === "receive") ? `<div class="card"><div class="rows">${extNavRow("#/auto", tx("ext.convsCardTitle", null, "会话"), symTile("inbox"), tx("ext.convsCardSub", { count: convCount }, `${convCount}，在收件箱里打开要处理的`), ' data-auto-tab="inbox"')}</div></div>` : ""}
      ${notes}${logs}${management}`;
  }

  function replyPage(r, state = {}) {
    const h = esc(tx("ext.replyNav", null, "唤起与回复"));
    if (!r && state.extErr) return pageHead(h) + `<div class="card">${errBox(tx("ext.replyLoadFail", { err: state.extErr }, "读取设置失败：" + state.extErr), "ext")}</div>`;
    if (!r && state.extLoading) return pageHead(h) + `<div class="card" aria-busy="true"><div class="rows">${skelRow()}</div>${loadStatus(tx("ext.replyLoading", null, "正在读取设置…"))}</div>`;
    const larkx = (r?.extensions || []).find((v) => v?.manifest?.id === "larkx");
    const emoji = larkx && globalThis.duomuFeishuEmoji ? globalThis.duomuFeishuEmoji.field({
      value: r?.working_reaction || r?.default_working_reaction,
      esc, chevron: ico("chevron-down"),
      label: tx("ext.workingReactionLabel", null, "回应表情"),
      hint: tx("ext.workingReactionHint", null, "Duomu 开始处理时加到飞书消息上；默认 OnIt（在做了）"),
      gridLabel: tx("ext.workingReactionGrid", null, "飞书回应表情"),
    }) : "";
    // The manifest default is on; a stored explicit false is the only off state.
    const selfMentionOn = larkx ? larkx.setting?.config?.self_mention !== false : true;
    const selfMentionRow = larkx ? `
          <label class="check span2"><input type="checkbox" class="switch" role="switch" name="self_mention" ${selfMentionOn ? "checked" : ""}><span>${esc(tx("ext.selfMentionLabel", null, "@自己唤起"))}<small>${esc(tx("ext.selfMentionHint", null, "你在消息里 @ 自己，也算唤起 agent。"))}</small></span></label>` : "";
    const footerColorLabel = tx("ext.footerColorLabel", null, "回复尾标颜色");
    const footerColors = [["default", tx("ext.footerColorDefault", null, "默认")], ["rainbow", tx("ext.footerColorRainbow", null, "七彩")]];
    return `${pageHead(h)}
      <div class="card reply-settings-card"><form class="form" id="ext-settings-form">
        <div class="set-grid">
          <label>${esc(tx("ext.triggerLabel", null, "触发词"))}<input name="trigger" value="${esc(r?.trigger || "")}" placeholder="${esc(r?.default_trigger)}" autocorrect="off" autocapitalize="off" spellcheck="false"><small>${esc(tx("ext.triggerHint", { def: r?.default_trigger || "/ai" }, `打开处理的会话里，以它开头的消息才交给 agent；留空用 ${r?.default_trigger}。微信的绑定人不需要`))}</small></label>
          <label>${esc(tx("ext.otherTriggerLabel", null, "他人唤起词"))}<input name="other_trigger" value="${esc(r?.other_trigger || "")}" placeholder="${esc(r?.default_other_trigger || "/aiq")}" autocorrect="off" autocapitalize="off" spellcheck="false"><small>${esc(tx("ext.otherTriggerHint", { def: r?.default_other_trigger || "/aiq" }, `留空用 ${r?.default_other_trigger || "/aiq"}。不能含空白，最长 16 字；不能与触发词相同，或以触发词加冒号开头`))}</small></label>
          <label class="check span2"><input type="checkbox" class="switch" role="switch" name="other_trigger_enabled" ${r?.other_trigger_enabled ? "checked" : ""}><span>${esc(tx("ext.otherTriggerEnabled", null, "他人定向唤起"))}<small>${esc(tx("ext.otherTriggerEnabledHint", null, "开启后，他人的裸触发词不再唤起你：使用他人唤起词（群聊/文档 @我 + /aiq 或 /aiq + @我、私聊 /aiq）无需先开单会话权限，仍按非本人受限规则执行；普通 /ai（群聊/文档需真 @你）仍需先开会话处理与任何人；自己的触发方式不变"))}</small></span></label>
          ${emoji}
          ${selfMentionRow}
          <div class="span2 reply-footer-fields">
            <label>${esc(tx("ext.footerLabel", null, "回复尾标"))}<input name="footer" value="${esc(r?.footer || "")}" placeholder="${esc(r?.default_footer)}" autocorrect="off" autocapitalize="off" spellcheck="false"></label>
            <label>${esc(footerColorLabel)}<select name="footer_color" data-pick="compact" data-title="${esc(footerColorLabel)}">${footerColors.map(([v, text]) => `<option value="${v}" ${v === r?.footer_color ? "selected" : ""}>${esc(text)}</option>`).join("")}</select></label>
            <small>${esc(tx("ext.footerHint", null, "留空用默认。可用：{agent} {model} {effort} {elapsed} 耗时 {machine} 电脑 {worker} {ctx} 上下文 {time} {by} 谁唤起的。尾标也用来认出 Duomu 自己发的消息"))}</small>
          </div>
        </div>
        <div class="form-actions"><button class="btn primary small">${esc(tx("common.save", null, "保存"))}</button></div>
      </form></div>`;
  }

  function logStatusText(r) {
    if (r.status === "ok") return tx("ext.upStatusOk", null, "成功");
    if (r.status === "rolled_back") return tx("ext.upStatusRolledBack", null, "已回滚");
    if (r.status === "failed") return tx("ext.upStatusFailed", null, "失败");
    if (r.status === "deferred") return tx("ext.upStatusDeferred", null, "已延后");
    return String(r.status || "");
  }

  function updateLogCard(model) {
    const logs = model.logs.slice(0, 20);
    const latest = logs[0];
    let summary;
    if (!latest) {
      summary = tx("ext.upLogNone", null, "暂无更新记录");
    } else {
      const name = latest.name || entryDisplayName({ id: latest.id }) || latest.id || "";
      const from = latest.from || tx("ext.upFromNew", null, "新装");
      const when = ago(latest.at);
      if (latest.status === "rolled_back") {
        summary = tx("ext.upLogLastRollback", { name, from, to: latest.to || "", time: when }, `上次记录：${name} ${from} → ${latest.to || ""} 失败已回滚（${when}）`);
      } else if (latest.status === "failed") {
        summary = tx("ext.upLogLastFailed", { name, from, to: latest.to || "", time: when }, `上次记录：${name} ${from} → ${latest.to || ""} 更新失败（${when}）`);
      } else if (latest.status === "deferred") {
        summary = tx("ext.upLogLastDeferred", { name, from, to: latest.to || "", time: when }, `上次记录：${name} ${from} → ${latest.to || ""} 已延后（${when}）`);
      } else {
        const trigger = latest.trigger === "manual" ? tx("ext.upTriggerManual", null, "手动") : tx("ext.upTriggerAuto", null, "自动");
        summary = tx("ext.upLogLastOk", { trigger, name, from, to: latest.to || "", time: when }, `上次${trigger}更新：${name} ${from} → ${latest.to || ""}（${when}）`);
      }
    }
    const defaultOpen = !!latest && (latest.status === "rolled_back" || latest.status === "failed");
    const rows = logs.map((r) => {
      const trigger = r.trigger === "manual" ? tx("ext.upTriggerManual", null, "手动") : tx("ext.upTriggerAuto", null, "自动");
      const statusCls = r.status === "ok" ? "ok" : (r.status === "rolled_back" || r.status === "failed") ? "bad" : "attn";
      const name = r.name || entryDisplayName({ id: r.id }) || r.id || "";
      const from = r.from || tx("ext.upFromNew", null, "新装");
      return `<li class="update-log-item"><div class="update-log-item-l"><b>${esc(name)}</b><span class="mono">${esc(from)} → ${esc(r.to || "")}</span><span class="status-txt ${statusCls}">${esc(trigger)} · ${esc(logStatusText(r))}</span>${r.reason ? `<span class="muted">${esc(r.reason)}</span>` : ""}</div><time datetime="${esc(r.at || "")}" title="${esc(fullTime ? fullTime(r.at) : (r.at || ""))}">${esc(ago(r.at))}</time></li>`;
    }).join("");
    const autoOn = model.auto.enabled !== false;
    return `<div class="card market-auto-card"><label class="pref"><span class="pl"><b>${esc(tx("ext.upAutoTitle", null, "自动更新已装扩展"))}</b><small>${esc(autoOn
      ? tx("ext.upAutoHintOn", { n: model.auto.interval_minutes || 30 }, `已开启：每 ${model.auto.interval_minutes || 30} 分钟检查公开与私有市场，空闲时自动升级并验证，异常自动回滚且保留全部配置。`)
      : tx("ext.upAutoHintOff", null, "已关闭：仍会提示可用新版本，由你手动点击更新。"))}</small></span>
      <input type="checkbox" class="switch" role="switch" aria-label="${esc(tx("ext.upAutoTitle", null, "自动更新已装扩展"))}" data-market-auto${autoOn ? " checked" : ""}></label>
      <details class="update-log-fold" data-update-log-fold${defaultOpen ? " open" : ""}>
        <summary><span class="update-log-summary-l">${ico("clock")}<span>${esc(summary)}</span></span>
        <span class="update-log-summary-r"><span>${esc(tx("ext.upLogCount", { n: logs.length }, `最近 ${logs.length} 条`))}</span>${ico("chevron-down")}</span></summary>
        <ul class="update-log-list">${rows || `<li class="update-log-item"><span class="muted">${esc(tx("ext.upLogNone", null, "暂无更新记录"))}</span></li>`}</ul>
      </details></div>`;
  }

  function marketsHTML(mr, state = {}) {
    const ms = mr?.markets || [];
    const fetchMachines = mr?.fetch_machines || [];
    const model = marketModel(mr, state.phaseOverlay);
    const offIds = autoOffIds(state.ext);
    const hasBatch = model.count >= 2;
    const entryTile = (e, have) => { const u = have && icons[e.id]; return u ? `<span class="ext-icon logo" aria-hidden="true"><img src="${esc(u)}" alt=""></span>` : symTile("package"); };
    const entry = (m, e) => {
      const loc = locManifest(e);
      const have = m.installed?.[e.id] || "";
      const newer = !!have && marketUpgradable(m, e);
      const job = model.jobById.get(e.id) || null;
      const failure = job ? null : failureFor(model.logs, e.id, have, e.version);
      const dis = m.disabled || m.error ? " disabled" : "";
      const paused = !!have && offIds.has(e.id);
      let verMeta = `<span class="mono">${esc(e.id)} ${esc(e.version)}</span>`;
      if (have && newer) verMeta = `<span class="mono">${esc(e.id)}</span><span class="ver-diff">${esc(have)} → <span class="ver-new">${esc(e.version)}</span></span>`;
      else if (have) verMeta = `<span class="mono">${esc(e.id)} ${esc(have)}</span>`;
      let pill = "";
      let act = "";
      if (job) {
        pill = `<span class="pill info busy"${job.reason ? ` title="${esc(job.reason)}"` : ""}>${esc(jobPhaseLabel(job))}</span>`;
        act = `<button type="button" class="btn small" aria-busy="true" disabled>${esc(tx("ext.marketUpdating", null, "更新中…"))}</button>`;
      } else if (failure) {
        const rolledBack = failure.status === "rolled_back";
        pill = `<span class="pill bad">${esc(rolledBack ? tx("ext.upPillRolledBack", { ver: have }, `已回滚 ${have}`) : tx("ext.upPillFailed", null, "更新失败"))}</span>`;
        act = `<button type="button" class="btn small" data-market-retry="${esc(e.id)}"${dis}>${esc(tx("common.retry", null, "重试"))}</button>`;
      } else if (!have) {
        act = `<button type="button" class="btn small" data-market-install="${esc(e.id)}"${dis}>${esc(tx("ext.marketInstall", null, "安装"))}</button>`;
      } else if (newer) {
        pill = `<span class="pill info">${esc(tx("ext.upPillUpdatable", null, "可更新"))}</span>`;
        const btnCls = hasBatch ? "btn small" : "btn small primary";
        act = `<button type="button" class="${btnCls}" data-market-install="${esc(e.id)}"${dis}>${esc(tx("ext.marketUpdateTo", { ver: e.version }, `更新到 ${e.version}`))}</button>`;
      } else {
        pill = `<span class="pill ok">${esc(tx("ext.marketInstalled", null, "已安装"))}</span>`;
      }
      const errLine = failure ? `<div class="entry-err" role="alert">${esc(failure.reason || failure.error || "")}</div>` : "";
      return `<li class="row market-entry">${entryTile(e, have)}<div><div class="meta"><b>${esc(loc.name || e.id)}</b>${verMeta}${paused ? `<span class="entry-auto-off">· ${esc(tx("ext.upPausedHint", null, "已暂停自动更新"))}</span>` : ""}</div><div class="text">${esc(loc.description || "")}</div>${errLine}</div><span class="right market-act">${pill}${act}</span></li>`;
    };
    const market = (m) => `<div class="card market" data-market="${esc(m.repo)}">
        <div class="card-h market-h">${symTile("folder-git-2")}<div class="market-t"><b>${esc(m.name || m.repo)}</b><span class="muted mono" title="${esc(m.repo)}">${esc(m.repo)}${m.ref ? "@" + esc(m.ref) : ""}${m.commit ? " · " + esc(m.commit.slice(0, 7)) : ""}</span>${/[:@]/.test(m.repo) ? `<span class="muted">${esc(tx("ext.marketFetchedOn", { machine: machineName(fetchMachines, m.fetch_machine) }, "拉取电脑 " + machineName(fetchMachines, m.fetch_machine)))}</span>` : ""}</div>
          ${m.disabled ? `<span class="pill off">${esc(tx("ext.marketDisabled", null, "已停用"))}</span>` : m.error ? `<span class="pill bad">${esc(tx("ext.stError", null, "出错"))}</span>` : `<span class="pill ok">${esc(tx("ext.marketAvail", null, "可用"))}</span>`}<span class="market-h-acts">${m.has_token ? `<span class="pill plain off">${esc(tx("ext.marketHasToken", null, "有 token"))}</span>` : ""}
          <button class="btn small" data-market-disable="${!m.disabled}">${esc(m.disabled ? tx("ext.marketEnable", null, "启用") : tx("ext.marketDisable", null, "停用"))}</button>
          <button class="btn small danger" data-market-remove>${esc(tx("common.remove", null, "移除"))}</button></span></div>
        ${!m.disabled && m.error ? `<p class="ext-warn bad market-err">${esc(m.error)}</p>` : ""}
        <ul class="rows">${(m.index || []).map((e) => entry(m, e)).join("") || (m.disabled || m.error ? "" : `<li class="empty-row">${esc(tx("ext.marketEmpty", null, "这个市场里还没有扩展"))}</li>`)}</ul></div>`;
    const checkAt = model.auto.last_check_at || ms.map((m) => m.checked).filter(Boolean).sort().pop() || "";
    const checkWhen = checkAt ? (ago(checkAt) || String(checkAt).slice(0, 16)) : tx("ext.upNever", null, "尚未检查");
    const checkedLine = tx("ext.upLastCheck", { time: checkWhen }, "上次检查：" + checkWhen)
      + " · " + (model.count ? tx("ext.upFound", { n: model.count }, `发现 ${model.count} 个可更新`) : tx("ext.upAllLatest", null, "已装扩展均为最新"));
    const bar = mr && ms.length ? `<div class="market-bar">
        <div class="market-bar-text"><p class="ext-desc">${esc(tx("ext.marketIntro", null, "订阅用量、飞书、微信和工作台是自带的，其他扩展从市场安装。扩展升级会自动校验安装包并保留原有配置与登录状态。"))}</p>
        <div class="market-checked">${esc(checkedLine)}</div>
        ${model.auto.last_check_error ? `<p class="ext-warn bad market-check-err">${esc(tx("ext.upCheckError", { err: model.auto.last_check_error }, "自动检查失败：" + model.auto.last_check_error))}</p>` : ""}</div>
        <div class="market-bar-acts">
          <button type="button" class="btn small" data-market-check${state.checking ? ' aria-busy="true" disabled' : ""}>${state.checking ? "" : ico("refresh-cw")}${esc(state.checking ? tx("ext.upChecking", null, "检查中…") : tx("ext.upCheck", null, "检查更新"))}</button>
          ${hasBatch ? `<button type="button" class="btn small primary" data-market-update-all${state.updatingAll ? ' aria-busy="true" disabled' : ""}>${esc(state.updatingAll ? tx("ext.upUpdatingAll", null, "更新中…") : tx("ext.upUpdateAll", { n: model.count }, `全部更新（${model.count}）`))}</button>` : ""}
        </div></div>` : "";
    const body = mr
      ? `${state.error ? `<div class="card">${errBox(tx("ext.marketRefreshFail", { err: state.error }, "刷新扩展市场失败：" + state.error), "markets")}</div>` : ""}${bar}${updateLogCard(model)}${ms.map(market).join("") || `<div class="card"><div class="empty-row with-ico">${ico("store")}<div>${esc(tx("ext.marketNone", null, "还没有市场，在下面添加一个"))}</div></div></div>`}`
      : state.error ? `<div class="card">${errBox(tx("ext.marketReadFail", { err: state.error }, "读取扩展市场失败：" + state.error), "markets")}</div>`
      : `<div class="card market" aria-busy="true"><div class="card-h market-h"><span class="skel-box sm" aria-hidden="true"></span><div class="market-t skel-lines"><span class="skel-line"></span><span class="skel-line short"></span></div></div><div class="rows">${skelRow(true)}${skelRow(true)}</div>${loadStatus(tx("ext.marketLoading", null, "正在读取扩展市场…"))}</div>`;
    return `${pageHead(esc(tx("ext.marketsNav", null, "扩展市场")))}
      ${body}
      <div class="card"><div class="card-h">${cardTitle("plus", tx("ext.marketAddTitle", null, "添加市场"))}</div>
        <form class="form" id="market-form"><div class="set-grid">
          <label>${esc(tx("ext.marketKind", null, "来源"))}<select name="source_kind"><option value="github">GitHub</option><option value="git">${esc(tx("ext.marketGit", null, "自定义 Git"))}</option></select></label>
          <label>${esc(tx("ext.marketRepo", null, "仓库"))}<input name="repo" placeholder="owner/name" autocorrect="off" autocapitalize="off" spellcheck="false" required></label>
          <label>${esc(tx("ext.marketRef", null, "分支或标签"))}<input name="ref" placeholder="${esc(tx("ext.marketRefPh", null, "默认分支"))}" autocorrect="off" autocapitalize="off" spellcheck="false"></label>
          <label data-market-fetch-field hidden>${esc(tx("ext.marketFetch", null, "拉取电脑"))}<select name="fetch_machine"><option value="">hub</option>${fetchMachines.map((m) => `<option value="${esc(m.id)}">${esc(m.name)}</option>`).join("")}</select><small>${esc(tx("ext.marketFetchHint", null, "使用这台电脑上的 Git 认证。安装后可另选运行电脑。"))}</small></label>
          <label data-market-token-field class="span2">${esc(tx("ext.marketToken", null, "Token（私有仓库需要）"))}<input name="token" type="password" autocomplete="off" placeholder="${esc(tx("ext.marketTokenPh", null, "留空不改"))}"><small>${esc(tx("ext.marketTokenHint", null, "只存在 hub 上，填完不再显示。填已有市场的仓库就是更新它的分支或 token。"))}</small></label>
        </div><div class="form-actions"><button class="btn primary small">${esc(tx("ext.marketAddBtn", null, "添加或更新"))}</button></div></form></div>`;
  }

  const labels = {}, icons = {};
  function learn(r) {
    for (const v of r?.extensions || []) { labels[v.manifest.id] = v.manifest.label || v.manifest.name; icons[v.manifest.id] = v.manifest.icon_url || ""; }
    for (const c of r?.convs || []) labels[c.ext] = c.label;
    Object.assign(icons, r?.icon_urls);
    for (const [id, ch] of Object.entries(r?.channels || {})) { labels[id] = ch.label; if (ch.icon_url) icons[id] = ch.icon_url; }
  }
  // Names and icons are drawn into rows without being part of the inbox answer.
  const learned = () => JSON.stringify([labels, icons]);
  const label = (source) => {
    if (!source?.startsWith("ext:")) return "";
    const id = source.slice(4);
    return extLabel(id, labels[id] || id);
  };
  function logo(id) { const u = icons[id]; return u ? `<img class="src-logo" src="${esc(u)}" alt="">` : ""; }

  const inboxApi = window.duomuExtInbox ? window.duomuExtInbox.create({
    getEnv: () => ({ esc, hhmm, calendarDate, fullTime, md, workerHref }),
    ico, logo, connectionIssue, statePill,
  }) : {};

  window.duomuExt = {
    usesSecretLogin, signupAvatarField, init, machineOptions, runtimeMachineSelect,
    hooksList, extPage, replyPage, marketsHTML, pageHead,
    wechatAvatarField, label, logo, learn, learned, stateOf,
    versionLess, marketModel, marketUpgradable, failureFor, jobPhaseLabel,
    updateBarHTML, autoPrefHTML, extUpdateInfo, entryDisplayName, autoOffIds,
    ...inboxApi,
  };
})();
