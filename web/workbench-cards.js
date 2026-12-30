// What a workbench module's card says beside its figures, and the reads behind
// both (/api/wb/cards, workbench_cards.go). workbench-reading.js draws the
// figures themselves.
(() => {
  "use strict";
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const R = window.duomuWorkbenchReading, { ago } = R;

  // When the figures last changed at their source, where it tells for one of
  // them or for all; otherwise when they were read.
  const newestAt = (card) => (card.metrics || []).map((m) => m.at).filter(Boolean)
    .sort((a, b) => Date.parse(b) - Date.parse(a))[0] || card.source_at || card.at;

  // What a card says beside its name, and the button that helps. Each act
  // names an existing way in: data-wb-edit opens the module's settings,
  // data-wb-link one of Duomu's pages, data-wb-card-retry reads again.
  // here: it is said on the module's own page, so no link to it.
  function cardState(m, card, { now = Date.now(), here = false } = {}) {
    const id = m.id;
    const retry = { label: tx("common.retry", "重试"), attr: "data-wb-card-retry", value: id };
    const hooks = (label) => ({ label, attr: "data-wb-link", value: "auto:hooks" });
    const settings = (label, field) => ({ label, attr: "data-wb-edit", value: id, field });
    const old = card?.at && card.metrics?.length ? ago(newestAt(card), now) : "";
    const showing = old ? tx("wb.cardShowing", "，数据是{ago}的", { ago: old }) : "";
    const viaExtension = m.kind === "extension" || !m.feed;
    switch (card?.state) {
      case "ready":
        return { text: tx("wb.cardUpdated", "{ago}更新", { ago: ago(newestAt(card), now) }) };
      case "empty":
        return m.kind === "web"
          ? { text: tx("wb.cardEmpty", "还没有记录"), act: here ? null : { label: tx("wb.cardAdd", "去添加"), href: "#/wb/" + encodeURIComponent(id) } }
          : { text: tx("wb.cardNoData", "还没有数据"), act: hooks(tx("wb.cardSetup", "去设置")) };
      case "unset":
        return { text: tx("wb.cardUnset", "还没连接数据"), act: settings(tx("wb.cardConnect", "去连接"), "feed") };
      case "signin":
        if (viaExtension) return { bad: true, text: tx("wb.cardSignedOut", "登录已失效") + showing, act: hooks(tx("wb.cardSignIn", "重新登录")) };
        return m.has_token
          ? { bad: true, text: tx("wb.cardKeyBad", "密钥已失效") + showing, act: settings(tx("wb.cardKeyRenew", "更换密钥"), "token") }
          : { bad: true, text: tx("wb.cardKeyNeeded", "需要密钥才能读取") + showing, act: settings(tx("wb.cardKeyFill", "填写密钥"), "token") };
      case "offline": {
        const machine = m.ext_view?.machine;
        return { bad: true, text: (machine ? tx("wb.cardOffline", "{machine} 不在线", { machine }) : tx("wb.cardOfflineAny", "所在电脑不在线")) + showing,
          act: { label: tx("wb.cardSeeMachine", "查看电脑"), attr: "data-wb-link", value: "devices:machines" } };
      }
      case "disabled":
        return { bad: true, text: tx("wb.cardOff", "已关闭"), act: hooks(tx("wb.cardTurnOn", "去开启")) };
      case "incompatible":
        return { bad: true, text: tx("wb.extIncompat", "更新 Duomu 后就能看"), act: { label: tx("wb.cardUpdate", "去更新"), attr: "data-wb-link", value: "devices:machines" } };
      case "failed":
      case "unavailable":
        return { bad: true, text: tx("wb.cardFailed", "暂时连不上") + showing, act: retry };
      default:
        return { busy: true, text: tx("wb.cardReading", "正在读取…") };
    }
  }

  function stateHTML(state, esc) {
    const { act } = state;
    const button = !act ? "" : act.href
      ? `<a class="wb-card-act" href="${esc(act.href)}">${esc(act.label)}</a>`
      : `<button type="button" class="wb-card-act" ${act.attr}="${esc(act.value)}"${act.field ? ` data-wb-field="${act.field}"` : ""}>${esc(act.label)}</button>`;
    return `<div class="wb-card-state${state.bad ? " is-bad" : ""}">${state.busy ? '<span class="spinner small" aria-hidden="true"></span>' : ""}<span title="${esc(state.text)}">${esc(state.text)}</span>${button}</div>`;
  }

  // An overview card stands for a web page and an extension view together when
  // the hub found them to be one site (open_web_id): the view has the figures,
  // the page is one tap away. A page with a data address keeps its own card.
  const companions = (modules) => new Map(modules
    .filter((view) => modules.some((m) => m.id === view.open_web_id && !m.feed))
    .map((view) => [view.id, view.open_web_id]));

  const POLL_MS = 60_000;
  const READING_MS = [400, 800, 1500, 3000, 5000, 5000];

  function mount({ api, onChange }) {
    let cards = null, failed = false, active = null, timer;

    const pause = (request, ms) => new Promise((resolve) => {
      timer = setTimeout(resolve, ms);
      request.signal.addEventListener("abort", resolve, { once: true });
    });

    // Nobody looks at a hidden page: it asks once it shows again.
    const shown = (request) => new Promise((resolve) => {
      if (!document.hidden) { resolve(); return; }
      const done = () => {
        if (document.hidden && !request.signal.aborted) return;
        document.removeEventListener("visibilitychange", done);
        resolve();
      };
      document.addEventListener("visibilitychange", done);
      request.signal.addEventListener("abort", done, { once: true });
    });

    // The hub answers with what it has. Ask again while it is still reading,
    // then once a minute.
    async function read(request, refresh) {
      for (let step = 0; active === request; step++) {
        let next;
        try {
          next = await api("/api/wb/cards" + (refresh ? "?refresh=" + encodeURIComponent(refresh) : ""), { signal: request.signal });
        } catch (err) {
          if (active === request) console.warn("读取工作台卡片失败", err);
        }
        if (active !== request) return;
        refresh = "";
        failed = !next;
        if (next) cards = next.cards || {};
        onChange?.(); // the same figures too: "3 min ago" and "Yesterday" move on
        if (!next?.reading?.length || step >= READING_MS.length) break;
        await pause(request, READING_MS[step]);
        await shown(request);
      }
      if (active === request) schedule(request);
    }
    async function schedule(request) {
      await pause(request, POLL_MS);
      await shown(request);
      if (active === request) void read(request);
    }

    // Without an answer from the hub the last figures stay, and say so.
    const SETTLED = new Set(["unset", "signin", "offline", "disabled", "incompatible", "unavailable"]);
    function get(id) {
      const card = cards?.[id];
      return failed && !SETTLED.has(card?.state) ? { ...card, state: "failed" } : card;
    }

    function start(refresh) {
      stop();
      const controller = new AbortController();
      const request = active = { signal: controller.signal, abort: () => controller.abort() };
      return read(request, refresh);
    }
    function stop() {
      clearTimeout(timer);
      active?.abort();
      active = null;
    }
    return {
      open: () => start(),
      refresh: (id = "all") => start(id),
      stop,
      reset() { stop(); cards = null; failed = false; },
      get,
      all: () => ({ failed, cards }), // what a drawing depends on
    };
  }

  window.duomuWorkbenchCards = { mount, cardState, stateHTML, companions };
})();
