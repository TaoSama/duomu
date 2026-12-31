/* 角标发送 in 唤起与回复: which Feishu app the messages you confirmed go out
 * through, and what that app still lacks on the computer that sends them. */
(() => {
  "use strict";
  const tx = (key, zh, vars) => globalThis.DuomuI18n?.tx(key, zh, vars) ?? zh;

  // What keeps an app from sending, and where to put it right.
  function problem(found, machine) {
    const vars = { machine, version: found.version, oldest: found.oldest, missing: (found.missing || []).join(" "),
      program: found.program || "", setup: found.setup || "", login: found.login || "", error: found.error || "" };
    switch (found.code) {
      case "no_cli": return tx("ext.badgeNoCLI", "{machine} 上还没有角标专用的 lark-cli，请把 {oldest} 或更新的版本放到 {program}", vars);
      case "old_cli": return tx("ext.badgeOldCLI", "{machine} 上角标专用的 lark-cli 是 {version}，请把 {program} 换成 {oldest} 或更新的版本", vars);
      case "no_bot": return tx("ext.badgeNoBot", "还没有配置机器人，请在 {machine} 上运行 {setup}", vars);
      case "not_authorized": return tx("ext.badgeNotAuthorized", "还没有授权，请在 {machine} 上运行 {login}", vars);
      case "expired": return tx("ext.badgeExpired", "授权已过期，请在 {machine} 上运行 {login}", vars);
      case "scope": return tx("ext.badgeScope", "缺少权限 {missing}，请在飞书开放平台给它开通，再到 {machine} 上运行 {login}", vars);
      case "other_account": return tx("ext.badgeOtherAccount", "授权的不是飞书扩展登录的账号，请在 {machine} 上运行 {login}", vars);
      default: return tx("ext.badgeUnreachable", "没查到能不能用：{error}", vars);
    }
  }

  function field({ app, name, esc }) {
    const label = tx("ext.badgeBot", "机器人");
    return `<div class="span2 reply-badge-fields">
      <label class="check"><input type="checkbox" class="switch" role="switch" name="badge_on" ${app ? "checked" : ""}><span>${esc(tx("ext.badgeLabel", "角标发送"))}<small>${esc(tx("ext.badgeHint", "只有你确认过的消息会带角标，其余照常发"))}</small></span></label>
      <label class="reply-badge-bot"${app ? "" : " hidden"}><select name="badge_app" aria-label="${esc(label)}" data-pick="compact" data-title="${esc(label)}">${app ? `<option value="${esc(app)}" selected>${esc(name || app)}</option>` : ""}</select></label>
      <small class="reply-badge-state" role="status"${app ? "" : " hidden"}></small>
    </div>`;
  }

  // read() asks the hub for the apps; machine is the computer larkx runs on.
  function bind(form, { read, machine, esc, sync }) {
    const on = form.badge_on, select = form.badge_app;
    if (!on || on._badgeBound) return;
    on._badgeBound = true;
    const saved = select.value, savedName = select.selectedOptions[0]?.textContent || "";
    const bot = form.querySelector(".reply-badge-bot"), state = form.querySelector(".reply-badge-state");
    let found = null, turn = 0;
    const say = (text, bad = false) => { state.textContent = text; state.classList.toggle("bad", bad); };
    const show = () => {
      state.hidden = !on.checked;
      bot.hidden = !on.checked || !select.options.length;
      if (!on.checked || !found) return;
      const chosen = found.bots?.find((one) => one.app === select.value);
      const lacks = found.code ? found : chosen || { ...found, code: "no_bot" };
      if (!lacks.code) { say(tx("ext.badgeWorks", "消息下方会显示「由{name}发送」", { name: chosen.name })); return; }
      const now = saved && saved === select.value ? tx("ext.badgeNow", "；现在发出的消息都不带角标") : "";
      say(problem(lacks, machine) + now, true);
    };
    const look = async () => {
      const mine = ++turn;
      found = null;
      say(tx("ext.badgeChecking", "正在检查能不能用…"));
      show();
      let got;
      try { got = await read(); }
      catch (err) { got = { code: "unreachable", error: err.message, bots: [] }; }
      if (mine !== turn || !form.isConnected) return;
      found = got;
      const bots = [...(got.bots || [])], want = select.value || bots.find((one) => !one.code)?.app || bots[0]?.app;
      if (saved && !bots.some((one) => one.app === saved)) bots.unshift({ app: saved, name: savedName });
      select.innerHTML = bots.map((one) => `<option value="${esc(one.app)}"${one.app === want ? " selected" : ""}>${esc(one.name)}</option>`).join("");
      sync(select);
      show();
    };
    on.addEventListener("change", () => { show(); if (on.checked) void look(); });
    select.addEventListener("change", show);
    if (on.checked) void look();
  }

  // What a save says: a switch that is on without an app must not pass for on.
  function value(form) {
    if (!form.badge_on) return {};
    if (form.badge_on.checked && !form.badge_app.value) throw new Error(tx("ext.badgePick", "没有可用的机器人，角标发送还不能打开"));
    return { badge_app: form.badge_on.checked ? form.badge_app.value : "" };
  }

  globalThis.duomuExtBadge = { field, bind, value };
})();
