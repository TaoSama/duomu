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
      case "unsupported": return tx("ext.badgeUnsupported", "这台电脑暂不支持，扩展在 Linux 上运行时可用");
      case "reader": return unread(found.reading || {}, machine);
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

  // The computer's usual lark-cli tells who you are and which chat a message goes to.
  function unread(lacks, machine) {
    const vars = { machine, profile: lacks.profile || "", login: lacks.login || "", missing: (lacks.missing || []).join(" "), error: lacks.error || "" };
    const why = {
      no_cli: () => tx("ext.badgeReadNoCLI", "{machine} 上没有平时用的 lark-cli，请安装并授权读取消息", vars),
      no_bot: () => tx("ext.badgeReadNoBot", "{machine} 上平时用的 lark-cli 没有配置应用，请配置并授权读取消息", vars),
      not_authorized: () => tx("ext.badgeReadNotAuthorized", "lark-cli 的 {profile} 没有登录，请在 {machine} 上运行 {login}", vars),
      expired: () => tx("ext.badgeReadExpired", "lark-cli 的 {profile} 登录已过期，请在 {machine} 上运行 {login}", vars),
      other_account: () => tx("ext.badgeReadOtherAccount", "lark-cli 的 {profile} 登录的是别的账号，请在 {machine} 上运行 {login}", vars),
      scope: () => tx("ext.badgeReadScope", "lark-cli 的 {profile} 缺少权限 {missing}，请在 {machine} 上运行 {login}", vars),
    }[lacks.code] || (() => tx("ext.badgeReadFailed", "{machine} 上的 lark-cli 读不了你的消息：{error}", vars));
    return tx("ext.badgeRead", "还要用平时的 lark-cli 认出本人和会话：{why}", { why: why() });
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
    on._badgeChecking = () => on.checked && !found;
    const say = (text, bad = false) => { state.textContent = text; state.classList.toggle("bad", bad); };
    const show = () => {
      state.hidden = !on.checked;
      bot.hidden = !on.checked || !select.options.length;
      if (!on.checked || !found) return;
      const chosen = found.bots?.find((one) => one.app === select.value);
      const lacks = found.code ? found : chosen || { ...found, code: "no_bot" };
      if (!lacks.code) {
        say(tx("ext.badgeWorks", "消息下方会显示「由{name}发送」", { name: chosen.name }));
        return;
      }
      const now = saved && saved === select.value ? tx("ext.badgeNow", "；现在发出的消息都不带角标") : "";
      say(problem({ ...lacks, reading: found.reading }, machine) + now, true);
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
    on.addEventListener("change", () => {
      if (on.checked) void look();
      else { turn++; show(); }
    });
    select.addEventListener("change", show);
    // A redraw puts an unsaved draft back right after this, without a change event.
    queueMicrotask(() => { if (on.checked) void look(); });
  }

  const checking = (form) => !!form.badge_on?._badgeChecking?.();

  // What a save says: a switch that is on without an app must not pass for on.
  // While the apps are still being looked up it is left as saved, and only that.
  function value(form) {
    if (!form.badge_on || checking(form)) return {};
    if (form.badge_on.checked && !form.badge_app.value) throw new Error(tx("ext.badgePick", "没有可用的机器人，角标发送还不能打开"));
    return { badge_app: form.badge_on.checked ? form.badge_app.value : "" };
  }

  globalThis.duomuExtBadge = { field, bind, value, checking };
})();
