duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get decidedAt() { return decidedAt; }, set decidedAt(value) { decidedAt = value; },
    get openDecision() { return openDecision; },
    get followDecision() { return followDecision; },
    get flashAsk() { return flashAsk; },
    get hideDecided() { return hideDecided; },
    get answerCard() { return answerCard; },
  };

  // ───────────────────────────── decisions (a notification's link)
  // #/d/<entry id> is a decision Duomu recorded (a worker's dialog, a
  // --opt or --check message); #/d/pane/<pane id> any session's dialog. The
  // link lands on the card itself, flashed, or says how it was settled. The
  // pane link can draw from the launch snapshot. An entry link waits for
  // live history at startup and opens the destination after lookup.
  // Signed out, the link stays in the address bar until sign-in.
  let focusAsk = null; // { pane, until }: the dialog to flash when its card shows
  let decidedAt = null; // where the "已处理" bar was shown: { view, id }
  let decidedTimer = null;
  let pendingDecision;
  let closeDecisionToast = null;
  const sameChatDecision = (spec) => location.hash === "#/collie" && !spec.startsWith("pane/");
  function showDecisionError(msg) {
    closeDecisionToast?.();
    closeDecisionToast = (0, shared.toast)(msg, "attn");
  }
  function followDecision(spec) {
    if (sameChatDecision(spec)) return openDecision(spec, true);
    (0, shared.followHash)("#/d/" + spec);
  }
  async function openDecision(spec, inPlace = false) {
    const deep = "#/d/" + spec;
    const byPane = spec.startsWith("pane/");
    const key = decodeURIComponent(byPane ? spec.slice(5) : spec);
    if (byPane && typeof shared.clearTopicFilterForPane === "function") shared.clearTopicFilterForPane(key);
    const entryLink = !inPlace && !byPane && /^e\d+$/.test(key);
    // A hash navigation can raise both popstate and hashchange.
    if (!inPlace && pendingDecision?.hash === deep && pendingDecision.idx === shared.navCur) return;
    const paneHash = (id) => "#/p/" + encodeURIComponent(id);
    const go = (hash) => {
      if (location.hash === hash) return;
      if (inPlace) {
        if (history.state?.leaderChat) (0, shared.replaceHash)(hash);
        else history.pushState(null, "", hash); // A real change from the current chat.
      } else (0, shared.replaceHash)(hash);
      (0, shared.route)();
    };
    hideDecided();
    const request = pendingDecision = { hash: location.hash, idx: shared.navCur };
    const current = () => pendingDecision === request && request.hash === location.hash && request.idx === shared.navCur;
    const lookupFailed = (err) => {
      if (err.message === "unauthorized") {
        if (location.hash !== deep) history.replaceState(history.state, "", deep);
      } else showDecisionError(globalThis.DuomuI18n?.t("dec.lookupFailed") ?? "暂时无法核对这个决策，请稍后重试");
    };
    try {
      let d = null;
      try {
        d = await (0, shared.api)("/api/super/decision?" + new URLSearchParams(byPane ? { pane: key } : { id: key }));
      } catch (err) {
        if (!current()) return;
        if (err.status !== 404) { lookupFailed(err); return; }
        if (!byPane) { go("#/collie"); showDecisionError(globalThis.DuomuI18n?.t("dec.notFound") ?? "找不到这个决策"); return; }
      }
      if (!current()) return;
      const pane = d?.pane || (byPane ? key : "");
      let asking = false, paneMissing = false;
      if (pane && (!d || d.status === "open")) {
        try {
          asking = !!(await (0, shared.api)((0, shared.paneURL)(pane, "ask"))).asking;
        } catch (err) {
          if (!current()) return;
          if (err.status !== 404) { lookupFailed(err); return; }
          paneMissing = true;
        }
      }
      if (!current()) return;
      if (asking) {
        focusAsk = { pane, until: Date.now() + 15e3 };
        go(paneHash(pane));
        flashAsk(); // already on screen: the stream won't redraw an unchanged card
        return;
      }
      if (d && d.kind !== "dialog") {
        // Open directly at the message and keep the target for Forward.
        const alreadyOpen = shared.view === "collie" && shared.current === d.id;
        go(entryLink ? "#/collie?entry=" + encodeURIComponent(d.id) : "#/collie");
        if (d.status !== "open") showDecided(d);
        if (!entryLink || alreadyOpen) (0, shared.jumpToEntry)(d.id);
        return;
      }
      // A dialog no longer on screen: its session if still there, else the chat.
      const session = pane && (0, shared.find)(pane);
      if (session && !paneMissing) go(paneHash(pane));
      else go("#/collie");
      const dialog = d || { kind: "dialog", task: session ? (0, shared.title)(session) : "", status: "done" };
      showDecided(paneMissing ? { ...dialog, status: "gone" } : dialog);
    } finally {
      if (pendingDecision === request) pendingDecision = null;
    }
  }
  function flashAsk() {
    if (!focusAsk) return;
    if (Date.now() >= focusAsk.until) { focusAsk = null; return; }
    const card = (0, shared.$)("#live").hidden ? null : (0, shared.$)("#live .ask");
    if (!card || shared.view !== "pane" || focusAsk.pane !== shared.current) return;
    (0, shared.replayClass)(card, "flash");
    card.scrollIntoView({ block: "nearest" });
    focusAsk = null;
  }
  function decidedText(d) {
    const a = d.answer, c = a?.choice || "";
    if (d.status === "gone") return globalThis.DuomuI18n?.t("dec.gone") ?? "已处理：它已经结束了";
    if (d.status === "expired") return globalThis.DuomuI18n?.t("dec.expired") ?? "已过期：一周没有回答，Duomu 不再等它";
    if (d.status === "open") return globalThis.DuomuI18n?.t("dec.openGone") ?? "已处理：它已经不在等确认了";
    if (a?.dismissed) return d.kind === "check" ? (globalThis.DuomuI18n?.t("dec.ack") ?? "已处理：已看") : (globalThis.DuomuI18n?.t("dec.dismissed") ?? "已处理：不用回答");
    if (!c) return d.kind === "dialog" ? (globalThis.DuomuI18n?.t("dec.answeredInTerm") ?? "已处理：在终端里答过了") : (globalThis.DuomuI18n?.t("dec.done") ?? "已处理");
    if (d.kind !== "dialog" && !(d.options || []).includes(c)) return globalThis.DuomuI18n?.t("dec.replied", { choice: c }) ?? `已处理：你回复了「${c}」`;
    const byDuomu = globalThis.duomuActor ? globalThis.duomuActor.isDuomu(a.by) : /^(?:collie|router|duomu)$/i.test(String(a.by || "").trim());
    return (globalThis.DuomuI18n?.t("dec.picked", { choice: c }) ?? `已处理：选了「${c}」`) + (byDuomu ? (globalThis.DuomuI18n?.t("dec.pickedByDuomu") ?? "（Duomu 替你选的）") : "");
  }
  function showDecided(d) {
    const bar = (0, shared.$)("#decided");
    const rawTask = String(d.task || "").trim();
    const task = globalThis.duomuActor ? globalThis.duomuActor.display(rawTask) : (/^(?:collie|router|duomu)$/i.test(rawTask) ? "Duomu" : rawTask);
    (0, shared.$)(".t", bar).textContent = (task ? task + " · " : "") + decidedText(d);
    bar.hidden = false;
    document.body?.classList?.toggle?.("has-decided", true);
    decidedAt = { view:shared.view, id: shared.view === "ext" ? shared.extCur : shared.current };
    decidedTimer = setTimeout(hideDecided, 5000);
  }
  function hideDecided() {
    clearTimeout(decidedTimer);
    (0, shared.$)("#decided").hidden = true;
    document.body?.classList?.toggle?.("has-decided", false);
    decidedAt = null;
  }
  (0, shared.$)("#decided button").addEventListener("click", hideDecided);
  async function answerCard(pane, sig, choice, refresh) {
    if (sig) {
      try {
        await (0, shared.api)("/api/super/decide", { body: { pane, sig, choice } });
        await (0, shared.sleep)(350);
      } catch (err) {
        if (err.status !== 409) throw err;
        (0, shared.toast)(globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message, "attn");
      }
    }
    await refresh();
  }
  document.addEventListener("click", (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const link = e.target.closest('a[href^="#/d/"]');
    if (!link || (link.target && link.target !== "_self") || link.hasAttribute("download")) return;
    const spec = link.hash.slice(4);
    if (!sameChatDecision(spec)) return;
    e.preventDefault();
    void followDecision(spec);
  });
  addEventListener("resize", () => { if (shared.booted && !shared.view && !(0, shared.narrow)()) (0, shared.route)(); });

});
