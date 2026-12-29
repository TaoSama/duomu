duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get syncSideSelect() { return syncSideSelect; },
  };

  // Multi-select: pick sessions in the sidebar, then mark them read or unread,
  // pin them or archive them together. Each action runs the same single-row
  // operation the row menu uses, once per picked row.
  const t = (key, zh, vars) => globalThis.DuomuI18n?.t(key, vars, zh) ?? zh;
  const picked = new Set();
  let selecting = false;
  // One batch at a time: each finished request re-renders the bar, replacing
  // the busy button with a fresh clickable one.
  let acting = false;

  const btn = (0, shared.$)("#side-select-btn");
  const bar = (0, shared.$)("#side-select-bar");
  const scroller = (0, shared.$)(".side-scroll");
  const groups = (0, shared.$)("#side-groups");

  // Rows a batch can act on: a real session with a mark key, not a terminal,
  // not an offline computer's cached copy, and on screen now: a row inside a
  // folded group or a hidden tree is never picked without being seen.
  const rowItems = () => [...(groups?.querySelectorAll(".item[data-row]") || [])];
  const selectable = (items = rowItems()) => {
    const shown = new Set(items.filter((el) => !el.closest("details:not([open]), [hidden]")).map((el) => el.dataset.row));
    return new Map((shared.sideVisibleRows || [])
      .filter((r) => r.key && !r.term && r.bucket !== "term" && !r.offlineCache && shown.has(r.id))
      .map((r) => [r.id, r]));
  };
  const pickedRows = (rows = selectable()) => [...picked].map((id) => rows.get(id)).filter(Boolean);

  function setSelecting(on) {
    selecting = on;
    picked.clear();
    shared.syncBackLayer?.(bar, on, () => setSelecting(false));
    (0, shared.renderSessions)();
  }

  function syncSideSelect() {
    const label = selecting ? t("side.selectStop", "退出多选") : t("side.select", "多选会话");
    const tip = (0, shared.$)("#side-select-tip > strong");
    if (tip) tip.textContent = label;
    btn?.setAttribute("aria-label", label);
    if (!selecting && !bar?.innerHTML) return;
    const items = rowItems();
    const rows = selectable(items);
    for (const id of [...picked]) if (!rows.has(id)) picked.delete(id);
    const side = groups?.closest(".side") || (0, shared.$)("#session-sidebar");
    side?.classList.toggle("selecting", selecting);
    if (btn) btn.setAttribute("aria-pressed", String(selecting));
    for (const item of items) {
      const id = item.dataset.row;
      if (selecting && rows.has(id)) {
        const wantPick = picked.has(id) ? "1" : "0";
        const wantChecked = String(picked.has(id));
        if (item.dataset.pick !== wantPick) item.dataset.pick = wantPick;
        if (typeof item.getAttribute !== "function" || item.getAttribute("aria-checked") !== wantChecked) item.setAttribute("aria-checked", wantChecked);
        if (typeof item.getAttribute !== "function" || item.getAttribute("role") !== "checkbox") item.setAttribute("role", "checkbox");
      } else {
        if ("pick" in item.dataset) delete item.dataset.pick;
        if (typeof item.hasAttribute !== "function" || item.hasAttribute("aria-checked")) item.removeAttribute("aria-checked");
        if (typeof item.hasAttribute !== "function" || item.hasAttribute("role")) item.removeAttribute("role");
      }
    }
    renderBar(rows);
  }

  const ICON = { read: "check-check", unread: "message-square-dot", pin: "pin", archive: "archive" };
  const actBtn = (act, label, disabled) =>
    `<button type="button" class="btn small ssb-act" data-sel-act="${act}"${disabled || acting ? " disabled" : ""}>${(0, shared.ico)(ICON[act])}<span>${(0, shared.esc)(label)}</span></button>`;
  function renderBar(rows) {
    if (!bar) return;
    const hadFocus = !!(document.activeElement && bar.contains?.(document.activeElement));
    const restore = selecting ? globalThis.duomuViewState?.captureViewState(bar, { focusAttrs: ["data-sel", "data-sel-act"] }) : null;
    bar.hidden = !selecting;
    if (!selecting) {
      bar.innerHTML = "";
      if (hadFocus) (0, shared.$)("#side-select-btn")?.focus?.({ preventScroll: true });
      return;
    }
    const list = pickedRows(rows), n = list.length;
    const allPinned = n > 0 && list.every((r) => r.pinned);
    const allPicked = rows.size > 0 && n === rows.size;
    bar.innerHTML = `<div class="ssb-head">
        <span class="ssb-count">${(0, shared.esc)(t("side.selectedN", `已选 ${n}`, { n }))}</span>
        <button type="button" class="btn small ghost" data-sel="all"${rows.size ? "" : " disabled"}>${(0, shared.esc)(allPicked ? t("side.selectNone", "全不选") : t("side.selectAll", "全选当前"))}</button>
        <button type="button" class="btn small ghost" data-sel="exit">${(0, shared.esc)(t("side.selectExit", "退出"))}</button>
      </div>
      <div class="ssb-acts">${[
        actBtn("read", t("side.selRead", "已读"), !list.some((r) => (0, shared.isRowUnread)(r))),
        actBtn("unread", t("side.selUnread", "未读"), !list.some((r) => !(0, shared.isRowUnread)(r))),
        actBtn("pin", allPinned ? t("side.unpin", "取消置顶") : t("side.pin", "置顶"), !n),
        actBtn("archive", t("side.archive", "归档"), !n),
      ].join("")}</div>`;
    restore?.();
  }

  const undoAction = (onClick) => ({ action: { label: t("ctx.undo", "撤销"), onClick } });
  const markRead = (list) => shared.markRowsRead(list.filter((r) => (0, shared.isRowUnread)(r)));
  async function markUnread(list) {
    const keys = list.filter((r) => !(0, shared.isRowUnread)(r)).map((r) => r.key);
    if (!keys.length) return;
    for (const key of keys) await shared.setMark(key, { unread: true });
    (0, shared.toast)(t("side.markedUnreadN", `已将 ${keys.length} 个会话标为未读`, { n: keys.length }), "", undoAction(async () => {
      for (const key of keys) await shared.setMark(key, { unread: false });
    }));
  }
  async function pin(list) {
    const pinned = !list.every((r) => r.pinned);
    const changed = list.filter((r) => !!r.pinned !== pinned);
    if (!changed.length) return;
    for (const r of changed) await shared.pinRow(r, pinned, { quiet: true });
    const msg = pinned ? t("side.pinnedN", `已置顶 ${changed.length} 个会话`, { n: changed.length })
      : t("side.unpinnedN", `已取消置顶 ${changed.length} 个会话`, { n: changed.length });
    (0, shared.toast)(msg, "", undoAction(async () => {
      for (const r of changed) await shared.pinRow(r, !pinned, { quiet: true });
    }));
  }
  async function archive(list) {
    const { results } = await shared.archiveProjectSessions("", list, {
      title: t("side.archiveSelectedTitle", `归档选中的 ${list.length} 个会话？`, { n: list.length }),
    });
    if (results.length) picked.clear();
  }
  const ACTIONS = { read: markRead, unread: markUnread, pin, archive };

  btn?.addEventListener("click", () => setSelecting(!selecting));
  bar?.addEventListener("click", async (event) => {
    const ctl = event.target.closest("button");
    if (!ctl || ctl.disabled) return;
    if (ctl.dataset.sel === "exit") return setSelecting(false);
    if (ctl.dataset.sel === "all") {
      const rows = selectable();
      const all = rows.size > 0 && [...rows.keys()].every((id) => picked.has(id));
      picked.clear();
      if (!all) for (const id of rows.keys()) picked.add(id);
      return syncSideSelect();
    }
    const run = ACTIONS[ctl.dataset.selAct];
    if (!run || acting) return;
    acting = true;
    (0, shared.busy)(ctl, true);
    try {
      await run(pickedRows());
    } catch (err) {
      (0, shared.toast)(err.message || String(err), "attn");
    } finally {
      acting = false;
      (0, shared.busy)(ctl, false);
      (0, shared.renderSessions)();
    }
  });
  // While selecting, a click on a row picks it instead of opening it. The
  // capture phase on the scroller runs before the sidebar's own row handlers.
  scroller?.addEventListener("click", (event) => {
    if (!selecting) return;
    const item = event.target.closest("#side-groups .item[data-row]");
    if (!item) return;
    event.preventDefault();
    event.stopPropagation();
    if (!item.dataset.pick) return;
    const id = item.dataset.row;
    if (picked.has(id)) picked.delete(id); else picked.add(id);
    syncSideSelect();
  }, true);
  addEventListener("keydown", (event) => {
    if (selecting && event.key === "Escape" && !event.defaultPrevented && !document.querySelector("dialog[open]")) setSelecting(false);
  });
});
