// The conversation placeholder offers a way to the terminal when startup
// needs a person. Only a category crosses the stream; terminal text stays out.
(() => {
  "use strict";

  const WAIT_MS = 20000;
  const KINDS = new Set(["login", "trust", "error", "timeout"]);
  const esc = (value) => window.duomuMarkdown.esc(value ?? "");
  const tx = (key, zh) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(key, undefined, zh) : zh;
  const noop = { update() {}, messages() {}, render() {} };

  function reset(el) {
    const state = el._startupWatch;
    if (state?.timer) clearTimeout(state.timer);
    el._startupWatch = null;
  }

  function watch(el, { active, hasMessages, redraw, screen }) {
    reset(el);
    if (!active) return noop;
    const state = { kind: "", timer: null, screen };
    el._startupWatch = state;
    const draw = () => {
      if (el._startupWatch === state) redraw();
    };
    const arm = () => {
      if (state.timer || hasMessages()) return;
      state.timer = setTimeout(() => {
        state.timer = null;
        if (el._startupWatch !== state || hasMessages()) return;
        state.kind = "timeout";
        draw();
      }, WAIT_MS);
    };
    arm();
    const stop = () => {
      if (state.timer) clearTimeout(state.timer);
      state.timer = null;
    };
    return {
      update(kind) {
        if (el._startupWatch !== state || !KINDS.has(kind) && kind !== "") return;
        const previous = state.kind;
        if (previous === kind) return;
        if (kind) stop();
        state.kind = kind;
        if (!kind && previous) arm();
        draw();
      },
      messages(msgs) {
        if (el._startupWatch !== state || !msgs.length) return;
        stop();
        state.kind = "";
      },
      render() {
        if (el._startupWatch !== state || !state.kind) return;
        const empty = el.querySelector(".thread-empty");
        if (!empty) return;
        const messages = {
          login: tx("pane.startupLogin", "会话需要登录后才能继续。请切到「屏幕」完成登录。"),
          trust: tx("pane.startupTrust", "会话正在等待目录信任确认。请切到「屏幕」处理。"),
          error: tx("pane.startupError", "启动命令报错了。请切到「屏幕」查看原因。"),
          timeout: tx("pane.startupTimeout", "等了 20 秒还没有会话记录，可以切到「屏幕」查看启动状态。"),
        };
        const html = `<div class="startup-hint"><span class="startup-hint-text">${esc(messages[state.kind])}</span><button type="button" class="btn small" data-startup-screen>${esc(tx("pane.startupScreen", "切到屏幕"))}</button></div>`;
        empty.innerHTML = html;
      },
    };
  }

  document.addEventListener("click", (ev) => {
    const button = ev.target?.closest?.("[data-startup-screen]");
    const thread = button?.closest(".thread");
    thread?._startupWatch?.screen();
  });

  window.duomuPaneStartup = { watch, reset, WAIT_MS };
})();
