(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const path = "#/auto/hooks/ext/lark-bot";
  const href = (id) => id ? path + "/" + encodeURIComponent(id) : path;
  const nameOf = (bot) => bot.name || bot.account || tx("bot.defaultName", "飞书机器人");
  const modeOf = (bot) => bot?.login_method === "manual" ? "manual" : "create";
  const stateOf = (bot, v) => {
    if (!v.setting.enabled) return ["off", tx("bot.stPaused", "已暂停")];
    if (v.proc?.state !== "running") return ["off", tx("bot.stOffline", "未连接")];
    if (bot.state === "ok") return bot.detail?.connected === false ? ["info busy", tx("bot.stConnecting", "连接中")] : ["ok", tx("bot.stConnected", "已连接")];
    if (bot.state === "starting") return ["info busy", tx("bot.stConnecting", "连接中")];
    if (bot.state === "not_signed_in") return ["off", tx("bot.stNotSignedIn", "未登录")];
    return ["attn", tx("bot.stReconnect", "需重连")];
  };
  const chatsOf = (bot, convs) => bot.binding?.id ? convs.filter((c) => c.chat?.startsWith(bot.binding.id + "/")) : [];

  function page(v, machines, qr, convs, state, ui) {
    const { esc, ico, pageHead, extIcon, st, machineName, machine, machineNote, proxy, notes, logs, management, actionsHTML, updateBarHTML } = ui;
    const m = globalThis.DuomuI18n?.localizeExtManifest?.(v.manifest) || v.manifest;
    const bots = v.status?.bots || [], requested = state.botID;
    const selected = bots.find((b) => b.id === requested) || bots[0];
    const openDetail = !!requested && selected?.id === requested;
    const on = !!v.setting.enabled;
    const connected = bots.filter((b) => stateOf(b, v)[0] === "ok").length;
    const avatar = (b) => `<span class="inbox-ava lark-bot-avatar" aria-hidden="true">${esc(Array.from(nameOf(b))[0])}${b.avatar_url?.startsWith("/api/ext/lark-bot/bot-avatar/") ? `<img class="inbox-pic" src="${esc(b.avatar_url)}" alt="" loading="lazy" decoding="async">` : ""}</span>`;
    const pill = (b) => {
      const [tone, label] = stateOf(b, v);
      return `<span class="pill ${tone}">${label}</span>`;
    };
    const rows = bots.map((b) => `<a class="row ext-row lark-bot-row${selected === b ? " selected" : ""}" href="${href(b.id)}"${selected === b ? ' aria-current="location"' : ""}>
      ${avatar(b)}<span><b>${esc(nameOf(b))}</b><small>${modeOf(b) === "create" ? tx("bot.modeCreate", "扫码创建") : tx("bot.modeManual", "已有应用")} · ${tx("ext.convsCount", "{n} 个会话", { n: chatsOf(b, convs).length })}</small></span><span class="right">${pill(b)}<span class="chev" aria-hidden="true">›</span></span></a>`).join("");
    const menu = `<section class="card lark-bot-list"><div class="card-h">${tx("bot.listTitle", "机器人")} <span class="muted">${tx("bot.connectedCount", "{n} 个已连接", { n: connected })}</span></div><div class="rows">${rows || `<div class="empty-row">${on && st.busy ? esc(st.text) : tx("bot.emptyList", "新增机器人后，可在收件箱打开私聊。")}</div>`}</div></section>`;
    const status = state.alertReason || v.problem || v.status?.error;
    const settings = `<section class="card lark-bot-runtime"><div class="card-h">${ui.cardTitle("settings-2", tx("bot.settingsTitle", "扩展设置"))}</div>
      <details class="lark-bot-settings-section" data-bot-section="runtime"><summary>${tx("bot.runtimeSec", "运行与网络")} <small>${esc(st.label)} · ${esc(machineName(machines, v.setting.machine))}</small></summary>
        <div class="form">${status ? `<p class="ext-warn">${esc(status)}</p>` : ""}${machine}${machineNote}${proxy}
          <div class="form-actions" data-ext-proxy-action hidden><button type="button" class="btn small primary" data-ext-proxy-apply>${tx("ext.proxyApply", "应用网络代理")}</button></div></div></details>
      <details class="lark-bot-settings-section" data-bot-section="personal"><summary>${tx("bot.personalSec", "飞书个人号")} <small>${state.personalAvailable ? tx("bot.stConnected", "已连接") : tx("bot.stOffline", "未连接")}</small></summary><div class="form"><p class="ext-desc">${tx("bot.personalDesc", "开启并登录飞书个人号后，可为各机器人绑定本人私聊。")}</p><a href="#/auto/hooks/ext/larkx">${tx("bot.personalLink", "前往飞书个人号设置")}</a></div></details>
      <details class="lark-bot-settings-section" data-bot-section="notes" open><summary>${tx("bot.notesSec", "说明与最近日志")}</summary>${notes}${logs}</details>
      <details class="lark-bot-settings-section" data-bot-section="management"><summary>${tx("bot.manageSec", "停用或卸载")}</summary>${management}</details>
    </section>`;
    const src = m.market ? tx("ext.srcMarket", "市场") : m.local ? tx("ext.srcLocal", "本地") : tx("ext.srcBuiltin", "内置");
    const title = pageHead(esc(m.name), `<span class="muted">${esc(m.version)} · ${src}</span>`, extIcon(m, st, true));
    const updateBar = typeof updateBarHTML === "function" ? updateBarHTML("lark-bot", state) : "";
    return `<div class="lark-bot-page${openDetail ? " detail-open" : ""}" data-ext="lark-bot">
      <div class="lark-bot-head">${title}<button type="button" class="btn primary" data-bot-add>${ico("plus")} ${tx("bot.add", "新增机器人")}</button></div>
      ${updateBar ? `<section class="card ext-update-card">${updateBar}</section>` : ""}
      <div class="lark-bot-layout">${menu}${selected ? detail(selected, v, chatsOf(selected, convs), state.personal?.[selected.id], { ...ui, avatar, pill, botAgentHTML: state.botAgentHTML }) : ""}</div>
      <div class="lark-bot-shared">${settings}${actionsHTML(v)}</div>${state.botWizard ? wizard(v, state.botWizard, qr, state, ui) : ""}</div>`;
  }

  function detail(bot, v, convs, personal, ui) {
    const { esc, ico, avatar, pill, botProfile, detailLine } = ui;
    const id = esc(bot.id), on = v.setting.enabled && v.proc?.state === "running";
    const connected = on && bot.state === "ok";
    const portal = `<a href="https://open.feishu.cn/app" target="_blank" rel="noopener noreferrer">${tx("bot.portal", "飞书开放平台")}</a>`;
    const profile = bot.detail?.profile_editable !== false ? botProfile(v, bot) : "";
    const profileHelp = modeOf(bot) === "create"
      ? tx("bot.profileReadonly", "扫码应用的名称和头像可在创建时预填。已创建的应用请在{portal}查看是否可编辑。", { portal })
      : tx("bot.profileManualHelp", "该应用的资料可在{portal}查看。开通「修改应用信息」后可在这里编辑。", { portal });
    const convLinks = convs.map((c) => `<a href="#/inbox/lark-bot/${esc(encodeURIComponent(c.chat))}">${esc(c.name || c.chat)}${c.on ? ` <small class="muted">${tx("ext.aiHandled", "已交给 AI")}</small>` : ""}</a>`).join("");
    return `<section class="card lark-bot-detail" aria-label="${esc(nameOf(bot))}">
      <header class="lark-bot-detail-head"><a class="btn ghost lark-bot-back" href="${path}">${ico("chevron-left")} ${tx("bot.backList", "机器人列表")}</a>
        <div class="card-h">${avatar(bot)}<div><b>${esc(nameOf(bot))}</b>${detailLine(bot)}</div>${pill(bot)}</div>
      </header>
      ${ui.botAgentHTML?.() || ""}
      <div class="form lark-bot-bio"><strong>${tx("bot.profileTitle", "机器人资料")}</strong><p class="ext-desc">${profileHelp}</p>
        ${bot.error ? `<p class="ext-warn">${esc(bot.error)}</p>` : ""}
        <div class="lark-bot-actions">
          <details class="lark-bot-convs" data-bot-section="convs"><summary class="btn small">${tx("bot.viewConvs", "查看会话")}</summary><div class="lark-bot-conv-links">${convLinks || `<span class="muted">${tx("bot.noConvs", "暂无会话")}</span>`}<a href="#/auto" data-auto-tab="inbox">${tx("bot.openInbox", "打开收件箱")}</a></div></details>
          ${connected ? `<button type="button" class="btn small danger" data-ext-logout data-bot-id="${id}">${tx("ext.logout", "退出登录")}</button>` : `<button type="button" class="btn small" data-bot-reconnect="${id}">${tx("bot.reconnect", "重新连接")}</button>`}
          <button type="button" class="btn small danger" data-bot-remove="${id}" ${on ? "" : "disabled"}>${tx("bot.remove", "移除机器人")}</button>
        </div>
        ${profile ? `<details data-bot-section="profile"><summary class="btn small">${tx("bot.editProfile", "编辑资料")}</summary>${profile}</details>` : ""}
      </div>
      ${personalPanel(bot, connected && bot.detail?.connected !== false, personal, esc)}
    </section>`;
  }

  function personalPanel(bot, connected, p, esc) {
    const id = esc(bot.id);
    let state, body = "";
    if (!connected) state = tx("bot.personalNeedConn", "机器人连接后可绑定");
    else if (!p) state = tx("bot.personalChecking", "正在检查飞书个人号…");
    else if (p.error) {
      state = p.error;
      body = `<button type="button" class="btn small" data-bot-personal="retry" data-bot-id="${id}">${tx("common.retry", "重试")}</button>`;
    } else if (!p.available) {
      state = tx("bot.personalUnavailable", "飞书个人号未连接");
      body = `<a href="#/auto/hooks/ext/larkx">${tx("bot.personalCheckLink", "查看个人号")}</a>`;
    } else if (p.linked) {
      state = tx("bot.personalLinked", "已绑定本人和该机器人的私聊");
      body = `<button type="button" class="switch" role="switch" aria-label="${esc(tx("bot.personalTitle", "私聊时以本人发送"))}" aria-checked="${!!p.enabled}" data-bot-personal="${p.enabled ? "disable" : "enable"}" data-bot-id="${id}"></button>`;
    } else if (p.challenge) {
      state = tx("bot.personalChallenge", "在所选飞书私聊中发送下方验证码后，回到这里验证");
      body = `<div class="lark-bot-verify"><code>${esc(p.challenge)}</code><button type="button" class="btn small" data-bot-personal="verify" data-bot-id="${id}">${tx("bot.personalVerify", "验证")}</button></div>`;
    } else if (p.conversations?.length) {
      state = tx("bot.personalUnlinked", "尚未绑定本人私聊");
      body = `<form class="lark-bot-verify" data-bot-personal-form="${id}"><label>${tx("bot.personalPickLabel", "选择本人和它的私聊")}<select name="conversation" required><option value="" disabled selected>${tx("bot.personalPickPh", "选择机器人私聊")}</option>${p.conversations.map((c) => `<option value="${esc(c.id)}">${esc(c.name)}</option>`).join("")}</select></label><button class="btn small">${tx("bot.personalBind", "绑定")}</button></form>`;
    } else state = tx("bot.personalNoChat", "尚无可绑定的聊天，请先在飞书给这只机器人发条消息");
    return `<div class="form lark-bot-personal${p?.linked && p.available && connected ? " linked" : ""}">
      <div><strong>${tx("bot.personalTitle", "私聊时以本人发送")}</strong><p class="ext-desc">${esc(state)}</p></div>
      ${body}<small class="muted">${tx("bot.personalGroupNote", "群聊以机器人身份发送。")}</small></div>`;
  }

  function wizard(v, w, qr, state, { esc, loginPanel }) {
    const manual = w.config.login_method === "manual", active = qr?.botID === w.id;
    const knownApp = w.reconnect && !!w.config.app_id;
    const method = `<div class="lark-bot-method">
      <button type="button" class="btn" data-bot-method="create" aria-pressed="${!manual}">${tx("bot.modeCreate", "扫码创建")}</button>
      <button type="button" class="btn" data-bot-method="manual" aria-pressed="${manual}">${tx("bot.wizardManualTab", "手填已有应用")}</button></div>`;
    const fields = manual
      ? `<label>${tx("bot.wizardAppId", "飞书 App ID")}<input name="app_id" value="${esc(w.config.app_id)}" required autocomplete="off" spellcheck="false"><small>${tx("bot.wizardAppIdHint", "下一步输入 App Secret。已有应用需开启机器人能力和消息事件。")}</small></label>`
      : `<label>${tx("bot.profileName", "机器人名称")}<input name="signup_name" maxlength="64" value="${esc(w.config.signup_name)}" autocomplete="off"><small>${tx("bot.wizardNameHint", "预填到飞书扫码确认页，可留空。")}</small></label>${duomuExt.signupAvatarField(w.config.signup_avatar, { preview: state.signupAvatarPreview })}`;
    const form = `<form data-bot-wizard-form>
      <div class="sheet-body form">${knownApp
        ? `<p class="ext-desc">${tx("bot.wizardKnownApp", "使用原有应用重新连接。")}<code>${esc(w.config.app_id)}</code></p>`
        : method + fields}</div>
      <div class="sheet-foot"><button type="button" class="btn" data-ext-login-cancel>${tx("common.cancel", "取消")}</button><button class="btn primary">${knownApp || manual ? tx("bot.wizardContinue", "继续连接") : tx("bot.wizardGenQr", "生成二维码")}</button></div>
    </form>`;
    return `<dialog class="sheet lark-bot-wizard" aria-labelledby="lark-bot-wizard-title">
      <div class="sheet-head"><h3 id="lark-bot-wizard-title">${w.reconnect ? tx("bot.wizardReconnectTitle", "重新连接机器人") : tx("bot.add", "新增机器人")}</h3></div>
      ${active ? `<div class="sheet-body form">${loginPanel(v, qr)}${qr.error && !qr.kind ? `<button type="button" class="btn small" data-bot-edit>${tx("bot.wizardBackEdit", "返回编辑")}</button>` : ""}</div>` : form}
    </dialog>`;
  }

  window.duomuLarkBotSettings = { href, nameOf, modeOf, page };
})();
