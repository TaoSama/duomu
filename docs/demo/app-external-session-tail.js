collieApp.register(function* (shared) {
  "use strict";
  yield {
    get resetTailView() { return resetTailView; },
  };

  // History entries are immutable per stop, but reopening a session replaces
  // the record, so the cache is cleared alongside every view reset.
  const tails = new Map(); // history id -> tail payload, or null when none exists
  let tailMode = "chat";
  const modeScroll = { chat: 0, screen: 0 };
  const extViewer = () => (0, shared.$)("#v-ext > .viewer");

  const isHistoryView = () => shared.view === "ext" && shared.extCur?.startsWith("h:");
  const historyID = () => (shared.extCur?.startsWith("h:") ? shared.extCur.slice(2) : "");

  function reasonLabel(reason) {
    const key = reason === "hibernated" ? "hist.tailReasonHibernated" : "hist.tailReasonStopped";
    return globalThis.CollieI18n?.t(key) ?? (reason === "hibernated" ? "自动休眠回收前留存" : "停止会话前留存");
  }

  function syncTailSeg() {
    const seg = (0, shared.$)("#x-mode-seg");
    if (!seg) return;
    seg.hidden = !isHistoryView();
    (0, shared.$$)("#x-mode-seg button").forEach((b) => {
      const on = b.dataset.xMode === tailMode;
      b.classList.toggle("on", on);
      b.setAttribute("aria-selected", String(on));
    });
  }

  function applyTailMode() {
    const screen = tailMode === "screen";
    (0, shared.$)("#x-thread").hidden = screen;
    (0, shared.$)("#x-tail").hidden = !screen;
    syncTailSeg();
  }

  function renderTail(id) {
    const data = tails.get(id);
    const meta = (0, shared.$)("#x-tail-meta");
    const pre = (0, shared.$)("#x-tail-pre");
    const empty = (0, shared.$)("#x-tail-empty");
    if (!data) {
      meta.hidden = true;
      pre.hidden = true;
      empty.hidden = false;
      return;
    }
    empty.hidden = true;
    meta.hidden = false;
    pre.hidden = false;
    pre.textContent = data.text;
    (0, shared.$)("#x-tail-reason").textContent = reasonLabel(data.reason);
    const time = (0, shared.fullTime)(data.captured_at);
    (0, shared.$)("#x-tail-time").textContent = globalThis.CollieI18n?.t("hist.tailCapturedAt", { time }) ?? `留存于 ${time}`;
    (0, shared.$)("#x-tail-lines").textContent = globalThis.CollieI18n?.t("hist.tailLines", { n: data.lines }) ?? `最后 ${data.lines} 行`;
  }

  async function ensureTail(id) {
    if (tails.has(id)) {
      renderTail(id);
      return;
    }
    try {
      const data = await (0, shared.api)("/api/history/" + encodeURIComponent(id) + "/tail");
      if (historyID() !== id) return;
      tails.set(id, data);
    } catch (err) {
      if (historyID() !== id) return;
      if (err.status === 404) {
        tails.set(id, null);
      } else {
        (0, shared.toast)(err.message, "attn");
        tailMode = "chat";
        applyTailMode();
        return;
      }
    }
    if (historyID() === id) renderTail(id);
  }

  async function setTailMode(mode) {
    if (!isHistoryView() || mode === tailMode) return;
    const viewer = extViewer();
    if (viewer) modeScroll[tailMode] = viewer.scrollTop;
    tailMode = mode;
    applyTailMode();
    if (mode === "screen") {
      const id = historyID();
      if (id) await ensureTail(id);
    }
    if (viewer && tailMode === mode) viewer.scrollTop = modeScroll[mode] || 0;
  }

  function resetTailView() {
    tails.clear();
    tailMode = "chat";
    modeScroll.chat = 0;
    modeScroll.screen = 0;
    const pre = (0, shared.$)("#x-tail-pre");
    if (pre) pre.textContent = "";
    // Hide stale tail pieces so switching to another history record cannot
    // flash the previous reason/timestamp/empty state before data arrives.
    for (const sel of ["#x-tail-meta", "#x-tail-empty", "#x-tail-pre"]) {
      const el = (0, shared.$)(sel);
      if (el) el.hidden = true;
    }
    applyTailMode();
  }

  (0, shared.$$)("#x-mode-seg button").forEach((b) => {
    b.addEventListener("click", () => { void setTailMode(b.dataset.xMode); });
  });
  (0, shared.$)("#x-tail-back").addEventListener("click", () => {
    void setTailMode("chat").then(() => (0, shared.$)('#x-mode-seg [data-x-mode="chat"]')?.focus?.({ preventScroll: true }));
  });
});
