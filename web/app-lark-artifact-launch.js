/* Independent Feishu open targets and the unconfirmed desktop-launch dialog.
 * This module owns only navigation UI; reader tabs and positions stay untouched. */
(() => {
  "use strict";
  const C = globalThis.collieLarkCore;
  if (!C) return;

  function create({ tx, narrow }) {
    const dialog = document.createElement("dialog");
    dialog.className = "lk-launch";
    dialog.setAttribute("aria-labelledby", "lk-launch-title");
    document.body.appendChild(dialog);

    function openURL(url) {
      if (!url || !C.isLarkURL(url) && !/^https?:\/\//i.test(url)) return false;
      const a = document.createElement("a");
      a.href = url;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      document.body.appendChild(a);
      a.click();
      a.remove();
      return true;
    }

    function openBrowser(urls) {
      openURL(urls.browser || C.browserJumpURL(urls.url) || urls.url);
    }

    function showLaunchDialog(title, message, urls) {
      dialog.innerHTML = `<h2 id="lk-launch-title">${C.esc(title)}</h2><p>${C.esc(message)}</p>
        <div class="lk-launch-actions">
          <button type="button" class="btn" data-lk-launch-close>${C.esc(tx("common.close", "关闭"))}</button>
          <button type="button" class="btn primary" data-lk-launch-browser>${C.esc(tx("larkReader.openBrowser", "在浏览器中打开"))}</button>
        </div>`;
      dialog.querySelector("[data-lk-launch-close]").onclick = () => dialog.close();
      dialog.querySelector("[data-lk-launch-browser]").onclick = () => {
        dialog.close();
        openBrowser(urls);
      };
      if (!dialog.open) dialog.showModal();
    }

    function app(tab) {
      if (!tab) return;
      const urls = C.resolveShareURLs(tab.response, tab.shareMeta);
      const plan = C.launchPlan(urls, narrow());
      if (plan.mode === "open") {
        openURL(plan.url);
        if (plan.confirm) {
          showLaunchDialog(tx("larkReader.launchRequested", "已请求打开飞书"),
            tx("larkReader.launchCannotConfirm", "已发出唤起请求，无法确认是否成功。若窗口没有切换，请用浏览器打开。"), urls);
        }
        return;
      }
      if (plan.mode === "browser") { openURL(plan.url); return; }
      // Desktop HTTPS is only a best-effort web request, never proof that the
      // Feishu app launched. Keep an independent browser choice with the anchor.
      openURL(urls.desktop || urls.url);
      showLaunchDialog(tx("larkReader.launchWebOnlyTitle", "无法确认已唤起飞书"),
        tx("larkReader.launchWebOnlyBody", "已请求打开，但当前只有网页链接，无法确认飞书 APP 是否已唤起。可改用浏览器打开，当前位置会保留。"), urls);
    }

    function browser(tab) {
      if (tab) openBrowser(C.resolveShareURLs(tab.response, tab.shareMeta));
    }

    return { app, browser, isOpen: () => !!dialog.open };
  }

  globalThis.collieLarkLauncher = { create };
})();
