duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openExt() { return openExt; },
  };

  let extViewSeq = 0;

  async function openExt(id, restore = null) {
    const seq = ++extViewSeq;
    (0, shared.closeExt)();
    shared.extCur = id;
    typeof shared.promptExternalEvent === "function" && shared.promptExternalEvent("send");
    (0, shared.$)("#x-composer")._selectDraft();
    if (id.startsWith("h:")) return (0, shared.openHist)(id.slice(2), restore);
    const el = (0, shared.$)("#x-thread");
    el._historyWorker = false;
    el._extGone = false;
    el._extStatus = "";
    const opening = (0, shared.resetEarlier)(el, (c) => `/api/external/${encodeURIComponent(id)}/earlier?before=${c}`);
    el._msgs = null;
    el._sourceUpdated = "";
    el._restore = restore && !restore.atBottom ? restore : null;
    (0, shared.primeThread)(el, "x:" + id, shared.ext.find((e) => e.id === id)?.machine || (0, shared.paneMachine)(id) || (0, shared.hubOf)(id)?.name);
    shared.extSoonN = 0;
    if (!shared.ext.some((e) => e.id === id)) await (0, shared.loadExternal)();
    const mine = () => shared.view === "ext" && shared.extCur === id && extViewSeq === seq;
    if (!mine() || el._earlier !== opening) return;
    const render = (msgs) => {
      if (!mine()) return;
      (0, shared.drawThread)((0, shared.withSending)("x:" + id, msgs), el, globalThis.DuomuI18n?.t("ext.noMessages") ?? "这个会话还没有消息。");
      (0, shared.extWorking)(!!el._extGone, { redraw: false });
      if (typeof shared.revealExternalResultInThread === "function") (0, shared.revealExternalResultInThread)(id, el);
    };
    el._redraw = () => {
      if (!mine()) return;
      const msgs = el._msgs || el._older ? (0, shared.threadMsgs)(el) : el._renderedMsgs;
      if (msgs) render(msgs);
    };
    (0, shared.renderExtHead)();
    // The stream drops when the hub restarts or the computer reconnects:
    // try again in a moment, keeping what is on screen.
    let tries = 0;
    const connect = () => {
      const es = shared.extStream = (0, shared.openES)(`/api/external/${encodeURIComponent(id)}/chat?patch=append&delegated=1`);
      const active = () => shared.extStream === es && mine();
      let reconnecting = !!el._msgs, missing = false;
      es.addEventListener("meta", (ev) => {
        if (!active()) return;
        tries = 0; shared.extSoonN = 0;
        const structured = JSON.parse(ev.data).structured;
        if ((missing && structured) || !shared.ext.some((e) => e.id === id)) (0, shared.loadExternal)();
        missing = !structured;
        if (missing && !el.querySelector(".msg")) el.innerHTML = `<div class="thread-empty">${globalThis.DuomuI18n?.t("ext.noTranscript") ?? "还没有找到这个会话的记录。"}</div>`;
      });
      const show = (msgs, sourceUpdated = "") => {
        (0, shared.keepThread)("x:" + id, msgs);
        if (!active()) return;
        if (sourceUpdated) el._sourceUpdated = sourceUpdated;
        render(msgs);
      };
      es.addEventListener("live", (ev) => { if (active()) typeof shared.delegated !== "undefined" && shared.delegated.signal(id, JSON.parse(ev.data).delegated_sig); });
      es.addEventListener("replay-progress", (ev) => active() && (0, shared.setThreadProgress)(el, JSON.parse(ev.data)));
      es.addEventListener("load-error", (ev) => {
        if (!active()) return;
        const detail = JSON.parse(ev.data);
        typeof shared.promptExternalEvent === "function" && shared.promptExternalEvent("load-error", detail);
        if (!detail.retrying) (0, shared.closeExt)();
        if (!el.querySelector(".msg")) (0, shared.threadLoadError)(el, ev);
      });
      es.addEventListener("patch", (ev) => {
        if (!active()) return;
        const patch = JSON.parse(ev.data);
        typeof shared.promptExternalEvent === "function" && shared.promptExternalEvent("messages");
        show((0, shared.applyPatch)(el, patch, reconnecting), patch.source_updated || "");
        reconnecting = false;
      });
      es.addEventListener("messages", (ev) => { // an older computer
        if (!active()) return;
        const data = JSON.parse(ev.data);
        const msgs = (0, shared.sameMessages)(el._renderedMsgs || [], Array.isArray(data) ? data : data.msgs || []);
        (0, shared.resetEarlier)(el, el._earlier?.url);
        // Persist the full snapshot before drawing: an active selection can make
        // drawThread defer, and the redraw after it ends must rebuild from this
        // snapshot rather than a nulled _msgs that would blank the transcript.
        el._msgs = msgs;
        typeof shared.promptExternalEvent === "function" && shared.promptExternalEvent("messages");
        show(msgs, data.source_updated || "");
      });
      es.addEventListener("run-error", (ev) => {
        if (!active()) return;
        const d = JSON.parse(ev.data);
        typeof shared.promptExternalEvent === "function" && shared.promptExternalEvent("run-error");
        if (d.error) (0, shared.toast)(d.error, "attn");
        (0, shared.loadExternal)();
      });
      es.addEventListener("gone", () => {
        if (!active()) return;
        const snapshot = el._msgs || el._older ? (0, shared.threadMsgs)(el) : (el._renderedMsgs || []);
        el._extGone = true;
        (0, shared.closeExt)();
        if (snapshot.length) el._msgs = snapshot;
        (0, shared.renderExtHead)(true);
        el._redraw?.();
      });
      es.onerror = () => {
        if (!active()) return;
        typeof shared.delegated !== "undefined" && shared.delegated.disconnected(id);
        if (es.readyState !== EventSource.CLOSED) return;
        if (++tries > 20) { typeof shared.promptExternalEvent === "function" && shared.promptExternalEvent("disconnected"); (0, shared.renderExtHead)(true, true); return; }
        if (!el.querySelector(".msg")) el.innerHTML = `<div class="thread-empty">${globalThis.DuomuI18n?.t("ext.retrying") ?? "连不上那台电脑，正在重试…"}</div>`;
        setTimeout(() => { if (active()) connect(); }, Math.min(1000 * tries, 5000));
      };
    };
    connect();
  }
  (0, shared.$)("#x-stop").addEventListener("click", async () => {
    const e = shared.ext.find((x) => x.id === shared.extCur);
    if (!e) return;
    const b = (0, shared.$)("#x-stop");
    b.disabled = true; b.textContent = globalThis.DuomuI18n?.t("ext.stopping") ?? "停止中…";
    try {
      await (0, shared.api)(`/api/external/${encodeURIComponent(e.id)}/stop`, { body: {} });
      (0, shared.toast)(globalThis.DuomuI18n?.t("ext.stopped") ?? "已停止");
      (0, shared.loadExternal)();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      b.disabled = false; b.textContent = globalThis.DuomuI18n?.t("ext.stop") ?? "停止";
    }
  });
  (0, shared.$)("#x-takeover").addEventListener("click", async () => {
    if (shared.extCur?.startsWith("h:")) {
      const id = shared.extCur.slice(2), entry = (0, shared.historyEntry)(id);
      return (0, shared.lifecycleID)(id) && entry?.archived_at ? (0, shared.unarchiveLifecycle)(entry) : (0, shared.continueHist)(id);
    }
    const e = shared.ext.find((x) => x.id === shared.extCur);
    if (!e) return;
    const app = e.app || (globalThis.DuomuI18n?.t("ext.otherTerm") ?? "另一个终端");
    const kind = shared.KIND_LABEL[e.kind] || e.kind, via = e.alias ? (globalThis.DuomuI18n?.t("ext.viaAlias", { alias: e.alias }) ?? `用 alias ${e.alias} `) : "";
    const body = {};
    if (e.live) {
      // Started through one of several aliases that fit it equally: which one.
      const pick = e.alias_choices?.length > 1;
      const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
      const text = (globalThis.DuomuI18n?.t("ext.takeoverPrompt", { app, kind, via: pick ? "" : via }) ?? `会先结束 ${app} 里的这个 ${kind} 进程（相当于按 Ctrl-C），然后在 herdr 里${pick ? "" : via}用同一个会话继续。${app} 那边会回到命令行。`)
        + (pick ? (globalThis.DuomuI18n?.t("ext.takeoverAliasPick", { choices: e.alias_choices.join(sep), kind: e.kind }) ?? `\n\n它可能是用 ${e.alias_choices.join("、")} 中的一个 alias 启动的，填要用的那个（留空就直接用 ${e.kind}）：`) : "");
      const ok = await (0, shared.ask)({ title: globalThis.DuomuI18n?.t("ext.takeoverTitle", { name: (0, shared.extName)(e) }) ?? `接管「${(0, shared.extName)(e)}」？`, ok: globalThis.DuomuI18n?.t("ext.takeoverOk") ?? "接管", text, value: pick ? e.alias : undefined });
      if (ok === null) return;
      if (pick) body.alias = ok.trim();
    }
    const b = (0, shared.$)("#x-takeover");
    b.disabled = true; b.textContent = globalThis.DuomuI18n?.t("ext.takingOver") ?? "接管中…";
    try {
      const r = await (0, shared.api)(`/api/external/${encodeURIComponent(e.id)}/takeover`, { body });
      (0, shared.toast)(r.alias ? (globalThis.DuomuI18n?.t("ext.tookOverAlias", { alias: r.alias }) ?? `已在 herdr 里用 ${r.alias} 接管`) : (globalThis.DuomuI18n?.t("ext.tookOver") ?? "已在 herdr 里接管"));
      shared.ext = shared.ext.filter((x) => x.id !== e.id);
      (0, shared.renderExt)();
      (0, shared.replaceHash)("#/p/" + encodeURIComponent(r.pane_id));
      (0, shared.route)();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      b.disabled = false;
    } finally { b.textContent = globalThis.DuomuI18n?.t("ext.takeover") ?? "在 herdr 里接管"; }
  });

});
