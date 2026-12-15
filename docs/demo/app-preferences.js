collieApp.register(function* (shared) {
  "use strict";
  yield {
    get prefs() { return prefs; },
    get sendShortcut() { return sendShortcut; },
    get applySendShortcut() { return applySendShortcut; },
    get isSendKey() { return isSendKey; },
    get renderPrefs() { return renderPrefs; },
  };

  // ───────────────────────────── preferences (per device, in localStorage)
  const prefs = {
    theme: () => shared.store.get("theme", "system"),
    skin: () => shared.store.get("skin", "default"),
    text: () => shared.store.get("text", "normal"),
    sendKey: () => shared.store.get("sendKey", "enter"),
    notify: () => shared.store.get("notify", true),
    fold: () => shared.store.get("fold", true),
    leaderAutoPin: () => shared.store.get("leaderAutoPin", true),
    readOnly: () => shared.store.get("showReadOnly", false),
  };
  const modEnterLabel = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ Enter" : "Ctrl Enter";
  const sendShortcut = () => prefs.sendKey() === "mod" ? modEnterLabel : "Enter";
  function applySendShortcut() {
    const title = shared.touchMQ.matches
      ? (globalThis.CollieI18n?.t("common.send") ?? "发送")
      : (globalThis.CollieI18n?.t("common.sendWithKey", { key: sendShortcut() }) ?? `发送 (${sendShortcut()})`);
    (0, shared.$$)(".composer button.send").forEach((button) => { button.title = title; });
  }
  shared.touchMQ.addEventListener("change", applySendShortcut);
  function isSendKey(e) {
    if (e.key !== "Enter" || e.shiftKey || (0, shared.composing)(e) || shared.touchMQ.matches) return false;
    const mod = e.metaKey || e.ctrlKey;
    return prefs.sendKey() === "mod" ? mod : !mod;
  }
  const darkMQ = matchMedia("(prefers-color-scheme: dark)");
  // Skins (skins.css) restyle the whole app in both themes; 默认 sets none.
  const skinIds = ["default", "codex", "linear", "kami"];
  const skinOptions = () => [
    ["default", globalThis.CollieI18n?.t("prefs.skinDefault") ?? "默认"],
    ["codex", "Codex"],
    ["linear", "Linear"],
    ["kami", "Kami"],
  ];
  function syncBrandIcons() {
    const dark = document.documentElement.dataset.theme === "dark";
    (0, shared.$$)("img[src]").forEach((img) => {
      const cur = img.getAttribute("src") || "";
      if (!/^\/?icon(?:-dark)?\.svg$/.test(cur)) return;
      const next = (cur.startsWith("/") ? "/" : "") + (dark ? "icon-dark.svg" : "icon.svg");
      if (next !== cur) img.setAttribute("src", next);
    });
  }
  function applyLook() {
    const root = document.documentElement;
    const t = prefs.theme(), x = prefs.text(), sk = prefs.skin();
    root.dataset.theme = t === "light" || t === "dark" ? t : darkMQ.matches ? "dark" : "light";
    if (sk === "default" || !skinIds.includes(sk)) delete root.dataset.skin; else root.dataset.skin = sk;
    if (x === "normal") delete root.dataset.text; else root.dataset.text = x;
    const bg = getComputedStyle(root).getPropertyValue("--bg").trim();
    (0, shared.$$)('meta[name="theme-color"]').forEach((m) => { m.removeAttribute("media"); m.content = bg; });
    syncBrandIcons();
    dispatchEvent(new Event("collie:theme"));
  }
  darkMQ.addEventListener("change", applyLook);
  addEventListener("storage", (ev) => {
    if (!ev.key || ["collie.theme", "collie.skin", "collie.text"].includes(ev.key)) applyLook();
  });
  applyLook();

  const cssEsc = (s) => (typeof CSS !== "undefined" && CSS.escape ? CSS.escape(s) : String(s).replace(/["\\]/g, "\\$&"));
  function renderPrefs(restore = null) {
    // Warm the skins' web font so picking one doesn't swap fonts mid-view.
    document.fonts?.load('400 14px "Inter Variable"').catch(() => { /* falls back to the system stack */ });
    const body = (0, shared.$)("#prefs-body");
    const prevScroll = !restore ? body.scrollTop : 0;
    const active = document.activeElement;
    let focusSel = "";
    if (active && body.contains?.(active)) {
      const pref = active.closest?.("[data-pref]")?.dataset.pref;
      const val = active.dataset?.v;
      const act = active.dataset?.act;
      if (pref && val !== undefined) focusSel = `[data-pref="${cssEsc(pref)}"] button[data-v="${cssEsc(val)}"]`;
      else if (pref && active.classList?.contains("switch")) focusSel = `button.switch[data-pref="${cssEsc(pref)}"]`;
      else if (act) focusSel = `button[data-act="${cssEsc(act)}"]`;
      else if (active.dataset?.autoTab) focusSel = `a[data-auto-tab="${cssEsc(active.dataset.autoTab)}"]`;
      else if (active.getAttribute?.("href")) focusSel = `a[href="${cssEsc(active.getAttribute("href"))}"]`;
    }
    const L = (k, zh, v) => globalThis.CollieI18n?.t(k, v) ?? zh;
    const seg = (key, cur, opts) => `<div class="seg" data-pref="${key}">${opts.map(([v, label]) =>
      `<button type="button" data-v="${v}" class="${v === cur ? "on" : ""}">${label}</button>`).join("")}</div>`;
    const langPref = globalThis.CollieI18n ? globalThis.CollieI18n.getPref() : "auto";
    const langSeg = `<div class="seg" data-pref="lang" role="radiogroup" aria-label="${(0, shared.esc)(L("prefs.lang", "语言"))}">${[
      ["auto", L("prefs.langAuto", "自动"), ""],
      ["zh", L("prefs.langZh", "简体中文"), "zh-CN"],
      ["en", L("prefs.langEn", "English"), "en"],
    ].map(([v, label, lang]) => {
      const on = v === langPref;
      return `<button type="button" role="radio" data-v="${v}"${lang ? ` lang="${lang}"` : ""} aria-checked="${on}" tabindex="${on ? 0 : -1}" class="${on ? "on" : ""}">${label}</button>`;
    }).join("")}</div>`;
    const sw = (key, on) => `<button type="button" class="switch" role="switch" aria-checked="${on}" data-pref="${key}"></button>`;
    const row = (title, sub, ctl) => `<div class="pref"><div class="pl"><b>${title}</b>${sub ? `<small>${sub}</small>` : ""}</div>${ctl}</div>`;
    const perm = !("Notification" in window) ? L("prefs.notifyUnsupported", "这个浏览器不支持通知（手机上通常要先添加到主屏幕）")
      : Notification.permission === "denied" ? L("prefs.notifyDenied", "浏览器已拒绝通知，需要在浏览器的网站设置里打开")
      : L("prefs.notifyDesc", "页面在后台时，agent 需要你确认或完成任务会弹通知");
    body.innerHTML = `<div class="prefs">
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("palette", L("prefs.appearance", "外观"))}</div>
        ${row(L("prefs.lang", "语言"), L("prefs.langDesc", "默认跟随浏览器或系统语言，切换后立即生效"), langSeg)}
        ${row(L("prefs.theme", "主题"), L("prefs.themeDesc", "跟随系统时，设备切到深色模式这里也跟着变"), seg("theme", prefs.theme(), [["system", `<span class="theme-swatch system"></span>${L("prefs.themeSystem", "跟随系统")}`], ["light", `<span class="theme-swatch light"></span>${L("prefs.themeLight", "浅色")}`], ["dark", `<span class="theme-swatch dark"></span>${L("prefs.themeDark", "深色")}`]]))}
        ${row(L("prefs.skin", "皮肤"), L("prefs.skinDesc", "整套界面的配色和形状，浅色和深色都有"), seg("skin", prefs.skin(), skinOptions().map(([v, label]) => [v, `<span class="skin-swatch ${v}"></span>${label}`])))}
        ${row(L("prefs.textSize", "对话文字"), "", seg("text", prefs.text(), [["small", L("prefs.textSmall", "小")], ["normal", L("prefs.textNormal", "标准")], ["large", L("prefs.textLarge", "大")]]))}
      </div>
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("messages-square", L("prefs.chat", "对话"))}</div>
        ${row(L("prefs.openMode", "打开 agent 时显示"), L("prefs.openModeDesc", "对话：从会话记录整理的消息；屏幕：终端原样；日志：自动换行的滚动输出"), seg("mode2", (0, shared.defaultMode)(), [["chat", L("pane.modeChat", "对话")], ["screen", L("pane.modeScreen", "屏幕")], ["log", L("pane.modeLog", "日志")]]))}
        ${row(L("prefs.sendKey", "发送消息"), L("prefs.sendKeyDesc", "另一种按法用来换行；Shift+Enter 总是换行"), seg("sendKey", prefs.sendKey(), [["enter", "Enter"], ["mod", modEnterLabel]]))}
        ${row(L("prefs.foldTools", "折叠连续的工具步骤"), L("prefs.foldToolsDesc", "超过 3 步时收成一行，只露出最后一步"), sw("fold", prefs.fold()))}
        ${row(L("prefs.leaderAutoPin", "长任务自动钉住进度卡"), L("prefs.leaderAutoPinDesc", "长任务运行时自动置顶进度卡；任一设备关闭后，已自动钉住的内容会在所有设备保留为手动钉住"), sw("leaderAutoPin", prefs.leaderAutoPin()))}
      </div>
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("panel-left", L("prefs.sidebar", "侧边栏"))}</div>
        ${row(L("prefs.showReadOnly", "显示其他终端里的只读会话"), L("prefs.showReadOnlyDesc", "在 iTerm、VS Code、tmux 或桌面版里开的会话，Duomu 发不了消息、只能看的那些"), sw("showReadOnly", prefs.readOnly()))}
      </div>
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("bell", L("prefs.notify", "通知"))}</div>
        ${row(L("prefs.browserNotify", "浏览器通知"), (0, shared.esc)(perm), sw("notify", prefs.notify() && (!("Notification" in window) || Notification.permission !== "denied")))}
        ${prefs.notify() ? row(L("prefs.bgPush", "后台推送"), (0, shared.esc)(shared.pushSub ? L("prefs.pushOn", "已开：需要你选或确认的事由 hub 推送，页面关掉、锁屏也能收到") + (0, shared.pushLastLine)()
          : shared.pushWhy ? L("prefs.pushErr", `没开成：${shared.pushWhy}`, { why: shared.pushWhy }) : L("prefs.pushConnecting", "正在连接…")), shared.pushSub ? `<button type="button" class="btn small" data-act="push-test">${L("prefs.pushTest", "发一条试试")}</button>`
          : shared.pushWhy ? `<button type="button" class="btn small" data-act="push-retry">${L("common.retry", "重试")}</button>` : "") : ""}
      </div>
      <p class="panel-intro">${L("prefs.footer", 'Collie 本身的设置（它自己用哪个 agent、派活默认在哪台电脑、通知机器人）在 <a href="#/auto" data-auto-tab="settings">自动化 → 设置</a>；电脑和手机的连接在 <a href="#/devices">设备</a>。')}</p>
    </div>`;
    if (restore) (0, shared.restoreSimpleScroll)(body, restore);
    else if (prevScroll) { (0, shared.markProgrammaticScroll)(); body.scrollTop = prevScroll; }
    if (focusSel) body.querySelector?.(focusSel)?.focus?.({ preventScroll: true });
  }
  (0, shared.$)("#prefs-body").addEventListener("keydown", (e) => {
    const group = e.target.closest?.('.seg[data-pref="lang"][role="radiogroup"]');
    if (!group || !["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"].includes(e.key)) return;
    const btns = [...group.querySelectorAll('button[role="radio"]')];
    const idx = btns.indexOf(e.target.closest('button[role="radio"]'));
    if (idx < 0 || !btns.length) return;
    e.preventDefault();
    const step = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : -1;
    const next = btns[(idx + step + btns.length) % btns.length];
    const v = next.dataset.v;
    if (globalThis.CollieI18n) globalThis.CollieI18n.setLang(v);
    renderPrefs();
    (0, shared.$)(`.seg[data-pref="lang"] button[data-v="${v}"]`)?.focus({ preventScroll: true });
  });
  (0, shared.$)("#prefs-body").addEventListener("click", async (e) => {
    const link = e.target.closest("a[data-auto-tab]");
    if (link) shared.autoTab = link.dataset.autoTab;
    const act = e.target.closest("button[data-act]")?.dataset.act;
    if (act === "push-test") {
      (0, shared.toast)(globalThis.CollieI18n?.t("prefs.pushTestQueued") ?? "5 秒后推送，可以先锁屏或切到别的 app");
      try {
        const r = await (0, shared.api)("/api/push/test", { body: { endpoint: shared.pushSub?.endpoint || "" } });
        shared.pushLast = r.last || null;
        (0, shared.toast)(globalThis.CollieI18n?.t("prefs.pushTestOk") ?? "推送服务已收下，看看通知栏");
      } catch (err) { (0, shared.toast)(globalThis.CollieI18n?.t("prefs.pushTestFail", { err: err.message }) ?? ("推送失败：" + err.message), "attn"); await (0, shared.syncPush)(); }
      if (shared.view === "prefs") renderPrefs();
      return;
    }
    if (act === "push-retry") { await (0, shared.syncPush)(); return; }
    const b = e.target.closest(".seg[data-pref] button, button.switch[data-pref]");
    if (!b) return;
    if (b.classList.contains("switch")) {
      const key = b.dataset.pref, on = b.getAttribute("aria-checked") !== "true";
      if (key === "notify" && on && "Notification" in window && Notification.permission !== "granted") {
        const p = await Notification.requestPermission();
        if (p !== "granted") { (0, shared.toast)(globalThis.CollieI18n?.t("prefs.notifyNotAllowed") ?? "浏览器没有允许通知", "attn"); renderPrefs(); return; }
      }
      shared.store.set(key, on);
      if (key === "showReadOnly") (0, shared.renderSessions)();
      if (key === "leaderAutoPin") shared.setLeaderPinPref?.(on);
      if (key === "notify") {
        renderPrefs();
        await (on ? (0, shared.syncPush)() : (0, shared.dropPush)());
      }
    } else {
      const key = b.closest("[data-pref]").dataset.pref, v = b.dataset.v;
      if (key === "lang") {
        const hadFocus = document.activeElement === b;
        if (globalThis.CollieI18n) globalThis.CollieI18n.setLang(v);
        else shared.store.set("lang", v);
        renderPrefs();
        if (hadFocus) (0, shared.$)(`.seg[data-pref="lang"] button[data-v="${cssEsc(v)}"]`)?.focus({ preventScroll: true });
        return;
      }
      shared.store.set(key, v);
      if (key === "theme" || key === "skin" || key === "text") applyLook();
      if (key === "sendKey") applySendShortcut();
    }
    renderPrefs();
  });

});
